package opsagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wafflestudio/dicoco/internal/harness"
	"github.com/wafflestudio/dicoco/internal/notion"
)

const (
	partRunes     = 12_000
	maxReadPages  = 5
	maxFindPages  = 40
	maxFindOutput = 20_000
	// emptyBody is the body size below which a page is likely an unused template.
	emptyBody = 30
)

const period = `"database":{"type":"string","description":"Database link or ID. Omit for the operations meeting notes."},
	"from":{"type":"string","description":"First date, YYYY-MM-DD"},
	"to":{"type":"string","description":"Last date, YYYY-MM-DD"},
	"date_property":{"type":"string","description":"Only if the detected date property is wrong"}`

type periodArguments struct {
	Database     string `json:"database"`
	From         string `json:"from"`
	To           string `json:"to"`
	DateProperty string `json:"date_property"`
}

// rows resolves the database and lists its pages in the period.
func (h *Handler) rows(ctx context.Context, a periodArguments, limit int) (notion.Database, string, []notion.Page, bool, error) {
	ref := a.Database
	if ref == "" {
		ref = h.MeetingDatabase
	}
	if ref == "" {
		return notion.Database{}, "", nil, false, errors.New("기본 회의록 데이터베이스가 설정되지 않았습니다. notion_search로 회의록 데이터베이스를 찾아 database에 넣고, 찾으면 remember로 기억하세요")
	}
	database, err := h.Notion.Database(ctx, ref)
	if err != nil {
		return database, "", nil, false, err
	}
	date := a.DateProperty
	if date == "" {
		date = database.DateProperty()
	}
	rows, more, err := h.Notion.Rows(ctx, database, date, a.From, a.To, limit)
	return database, date, rows, more, err
}

func (h *Handler) notionTools() []harness.Tool {
	tools := []harness.Tool{h.notionSearch(), h.notionList(), h.notionFind(), h.notionRead()}
	if h.NotionWrite {
		tools = append(tools, h.notionCreate(), h.notionAppend(), h.notionUpdateBlock(), h.notionUpdateProperties())
	}
	return tools
}

func (h *Handler) notionSearch() harness.Tool {
	return define("notion_search", "Find Notion pages and databases by title. Does not look inside pages. Give several wordings at once.",
		`"queries":{"type":"array","items":{"type":"string"},"description":"1-5 title words. An empty string lists recently edited items."},
		"limit":{"type":"integer","description":"Results per query, default 10"}`, `"queries"`,
		func(ctx context.Context, a struct {
			Queries []string `json:"queries"`
			Limit   int      `json:"limit"`
		}) (string, error) {
			if len(a.Queries) == 0 {
				a.Queries = []string{""}
			}
			if a.Limit <= 0 {
				a.Limit = 10
			}
			var s strings.Builder
			for _, query := range a.Queries[:min(len(a.Queries), 5)] {
				matches, err := h.Notion.Search(ctx, strings.TrimSpace(query), a.Limit)
				if err != nil {
					fmt.Fprintf(&s, "\"%s\": 검색 실패: %v\n", query, err)
					continue
				}
				fmt.Fprintf(&s, "\"%s\": 제목 검색 결과 %d개\n", query, len(matches))
				for _, m := range matches {
					kind := "페이지"
					if m.Kind == "database" {
						kind = "데이터베이스, ID " + m.ID
					}
					fmt.Fprintf(&s, "- %s (%s, 수정 %s) %s\n", m.Title, kind, m.LastEdited.In(kst).Format(time.DateOnly), m.URL)
				}
			}
			return s.String(), nil
		})
}

func (h *Handler) notionList() harness.Tool {
	return define("notion_list", "List a Notion database's pages in a date range, newest first, such as the meetings of a month. Shows properties, not bodies.",
		period+`,"limit":{"type":"integer","description":"1-100, default 20"}`, "",
		func(ctx context.Context, a struct {
			periodArguments
			Limit int `json:"limit"`
		}) (string, error) {
			if a.Limit <= 0 {
				a.Limit = 20
			}
			database, date, rows, more, err := h.rows(ctx, a.periodArguments, min(a.Limit, 100))
			if err != nil {
				return "", err
			}
			var s strings.Builder
			fmt.Fprintf(&s, "%s (데이터베이스 ID %s)\n속성: %s\n", database.Name(), database.ID, schemaText(database))
			fmt.Fprintf(&s, "%d개", len(rows))
			if more {
				s.WriteString(", 더 있음(기간을 좁히거나 limit을 늘리세요)")
			}
			s.WriteString("\n")
			today := h.now().In(kst).Format(time.DateOnly)
			for _, page := range rows {
				s.WriteString("- ")
				if day := page.Property(date); day != "" {
					s.WriteString(day)
					if day > today {
						s.WriteString("(아직 안 지난 날짜)")
					}
					s.WriteString(" | ")
				}
				s.WriteString(page.Title())
				for _, line := range properties(page, date) {
					s.WriteString(" | " + line)
				}
				fmt.Fprintf(&s, " | 수정 %s | %s\n", page.LastEdited.In(kst).Format(time.DateOnly), page.URL)
			}
			return s.String(), nil
		})
}

func schemaText(database notion.Database) string {
	var all []string
	for name, schema := range database.Properties {
		all = append(all, name+"("+schema.Describe()+")")
	}
	sort.Strings(all)
	return clip(strings.Join(all, ", "), 1500)
}

func properties(page notion.Page, skip string) []string {
	var all []string
	for name, property := range page.Properties {
		if value := page.Property(name); value != "" && name != skip && property.Type != "title" {
			all = append(all, name+": "+clip(value, 200))
		}
	}
	sort.Strings(all)
	return all
}

type loaded struct {
	page     notion.Page
	document *notion.Document
	err      error
}

// load reads page bodies concurrently, keeping the order.
func (h *Handler) load(ctx context.Context, pages []notion.Page) []loaded {
	results := make([]loaded, len(pages))
	var wait sync.WaitGroup
	slots := make(chan struct{}, 3)
	for i, page := range pages {
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			document, err := h.Notion.Load(ctx, page)
			results[i] = loaded{page, document, err}
		})
	}
	wait.Wait()
	return results
}

func (h *Handler) notionFind() harness.Tool {
	return define("notion_find", "Search the full text of Notion pages for words: either every page of a database in a date range, or the given pages. Reports how many pages were read, empty or failed.",
		`"words":{"type":"array","items":{"type":"string"},"description":"Lines containing any of these match. Case-insensitive. Prefer short stems and several spellings."},
		"pages":{"type":"array","items":{"type":"string"},"description":"Page links or IDs, instead of a database"},`+period, `"words"`,
		func(ctx context.Context, a struct {
			periodArguments
			Words []string `json:"words"`
			Pages []string `json:"pages"`
		}) (string, error) {
			var words []string
			for _, word := range a.Words {
				if word = strings.ToLower(strings.TrimSpace(word)); word != "" {
					words = append(words, word)
				}
			}
			if len(words) == 0 {
				return "", errors.New("찾을 단어가 없습니다")
			}
			var pages []notion.Page
			var failed []string
			date, more, total := "", false, 0
			if len(a.Pages) > 0 {
				more = len(a.Pages) > maxFindPages
				total = min(len(a.Pages), maxFindPages)
				for _, ref := range a.Pages[:min(len(a.Pages), maxFindPages)] {
					page, err := h.Notion.Page(ctx, ref)
					if err != nil {
						failed = append(failed, ref+": "+err.Error())
						continue
					}
					pages = append(pages, page)
				}
			} else {
				var err error
				if _, date, pages, more, err = h.rows(ctx, a.periodArguments, maxFindPages); err != nil {
					return "", err
				}
				total = len(pages)
			}
			var hits strings.Builder
			var empty, partial []string
			matched, cut := 0, false
			for _, result := range h.load(ctx, pages) {
				name := result.page.Title()
				if day := result.page.Property(date); day != "" {
					name = day + " " + name
				}
				if result.err != nil {
					failed = append(failed, name+": "+result.err.Error())
					continue
				}
				if result.document.BodySize() < emptyBody {
					empty = append(empty, name)
				}
				if result.document.Truncated {
					partial = append(partial, name)
				}
				found := matches(result, words)
				if found == "" {
					continue
				}
				matched++
				if hits.Len() > maxFindOutput {
					cut = true
					continue
				}
				fmt.Fprintf(&hits, "\n%s %s\n%s", name, result.page.URL, found)
			}
			var s strings.Builder
			fmt.Fprintf(&s, "페이지 %d개 중 %d개를 읽었고, %d개에서 찾았습니다.\n", total, total-len(failed), matched)
			list := func(label string, names []string) {
				if len(names) > 0 {
					fmt.Fprintf(&s, "%s: %s\n", label, strings.Join(names, "; "))
				}
			}
			list("읽지 못함", failed)
			list("본문이 거의 없음(아직 안 쓴 템플릿일 수 있음)", empty)
			list("너무 길어 앞부분만 읽음", partial)
			if more {
				fmt.Fprintf(&s, "페이지가 더 있지만 %d개까지만 봤습니다. 기간을 나눠 다시 찾으세요.\n", maxFindPages)
			}
			if cut {
				s.WriteString("결과가 많아 일부 페이지의 내용은 생략했습니다. 단어나 기간을 좁히세요.\n")
			}
			return s.String() + hits.String(), nil
		})
}

func matches(result loaded, words []string) string {
	contains := func(text string) bool {
		text = strings.ToLower(text)
		return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) })
	}
	var s strings.Builder
	if contains(result.page.Title()) {
		s.WriteString("  (제목이 일치)\n")
	}
	for _, line := range properties(result.page, "") {
		if contains(line) {
			s.WriteString("  속성 " + line + "\n")
		}
	}
	lines := result.document.Lines
	last := -1
	count := 0
	for i, line := range lines {
		if !contains(line.Text) {
			continue
		}
		if count++; count > 12 {
			s.WriteString("  … 더 있음, notion_read로 확인\n")
			break
		}
		// Neighbours give the item its topic and outcome.
		for j := max(last+1, i-1); j <= min(i+2, len(lines)-1); j++ {
			if j > last+1 && last >= 0 {
				s.WriteString("  …\n")
			}
			s.WriteString("  " + clip(lines[j].Text, 400) + "\n")
			last = j
		}
	}
	return s.String()
}

func (h *Handler) notionRead() harness.Tool {
	return define("notion_read", "Read whole Notion pages: properties and body.",
		`"pages":{"type":"array","items":{"type":"string"},"description":"1-5 page links or IDs"},
		"part":{"type":"integer","description":"For a long page read in parts, default 1"},
		"with_ids":{"type":"boolean","description":"Show block IDs, needed before editing"}`, `"pages"`,
		func(ctx context.Context, a struct {
			Pages   []string `json:"pages"`
			Part    int      `json:"part"`
			WithIDs bool     `json:"with_ids"`
		}) (string, error) {
			if len(a.Pages) == 0 || len(a.Pages) > maxReadPages {
				return "", fmt.Errorf("페이지는 한 번에 1~%d개까지 읽을 수 있습니다", maxReadPages)
			}
			var s strings.Builder
			for _, ref := range a.Pages {
				document, err := h.Notion.Document(ctx, ref)
				if err != nil {
					fmt.Fprintf(&s, "%s: 읽지 못했습니다. %v 데이터베이스라면 notion_list를 쓰세요.\n\n", ref, err)
					continue
				}
				page := document.Page
				fmt.Fprintf(&s, "=== %s\n%s (수정 %s)\n", page.Title(), page.URL, stamp(page.LastEdited))
				for _, line := range properties(page, "") {
					s.WriteString(line + "\n")
				}
				s.WriteString("\n" + body(document, max(a.Part, 1), a.WithIDs) + "\n")
			}
			return s.String(), nil
		})
}

func body(document *notion.Document, part int, ids bool) string {
	var parts []string
	var s strings.Builder
	size := 0
	for _, line := range document.Lines {
		text := line.Text
		if ids {
			text = "{" + line.BlockID + "} " + text
		}
		n := len([]rune(text))
		if size > 0 && size+n > partRunes {
			parts = append(parts, s.String())
			s.Reset()
			size = 0
		}
		s.WriteString(text + "\n")
		size += n
	}
	parts = append(parts, s.String())
	if len(document.Lines) == 0 {
		return "(본문이 비어 있습니다)\n"
	}
	if part > len(parts) {
		return fmt.Sprintf("(%d부분까지만 있습니다)\n", len(parts))
	}
	text := parts[part-1]
	if len(parts) > 1 {
		text += fmt.Sprintf("(%d/%d 부분. 나머지는 part로 읽으세요)\n", part, len(parts))
	}
	if document.Truncated && part == len(parts) {
		text += "(페이지가 너무 길어 이 뒤는 읽지 못했습니다)\n"
	}
	if document.BodySize() < emptyBody {
		text += "(본문이 거의 없습니다. 아직 작성되지 않은 템플릿일 수 있습니다)\n"
	}
	return text
}

const markdownHelp = "Markdown: headings, - lists (indent by 2 spaces, up to 2 levels), 1. lists, - [ ] to-dos, > quotes, code fences, **bold**, [text](url). No tables."

func (h *Handler) notionCreate() harness.Tool {
	return serial(define("notion_create_page", "Create a Notion page under a page, or as a row of a database. Only when a person asked or agreed.",
		`"parent":{"type":"string","description":"Parent page or database link or ID"},
		"title":{"type":"string"},
		"content":{"type":"string","description":"`+markdownHelp+`"},
		"properties":{"type":"object","additionalProperties":{"type":"string"},"description":"Database properties by exact name. Dates as YYYY-MM-DD, multi-select separated by commas."}`, `"parent","title"`,
		func(ctx context.Context, a struct {
			Parent     string            `json:"parent"`
			Title      string            `json:"title"`
			Content    string            `json:"content"`
			Properties map[string]string `json:"properties"`
		}) (string, error) {
			page, err := h.Notion.CreatePage(ctx, a.Parent, a.Title, a.Properties, a.Content)
			if err != nil && page.URL != "" {
				return "", fmt.Errorf("%w (만들어진 페이지: %s)", err, page.URL)
			}
			if err != nil {
				return "", err
			}
			return "만들었습니다: " + page.URL, nil
		}))
}

func (h *Handler) notionAppend() harness.Tool {
	return serial(define("notion_append", "Add content to a Notion page. Only when a person asked or agreed.",
		`"target":{"type":"string","description":"Page link or ID, or the ID of a block to nest under"},
		"after":{"type":"string","description":"ID of the block directly inside target to insert after. Omit to add at the end."},
		"content":{"type":"string","description":"`+markdownHelp+`"}`, `"target","content"`,
		func(ctx context.Context, a struct {
			Target  string `json:"target"`
			After   string `json:"after"`
			Content string `json:"content"`
		}) (string, error) {
			written, err := h.Notion.Append(ctx, a.Target, a.After, a.Content)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("블록 %d개를 추가했습니다.", written), nil
		}))
}

func (h *Handler) notionUpdateBlock() harness.Tool {
	return serial(define("notion_update_block", "Replace one block's text or check a to-do. Get the ID from notion_read with with_ids. Only when a person asked or agreed.",
		`"block":{"type":"string"},"text":{"type":"string","description":"New text without the list marker. Omit to keep."},
		"checked":{"type":"boolean","description":"To-do state. Omit to keep."}`, `"block"`,
		func(ctx context.Context, a struct {
			Block   string  `json:"block"`
			Text    *string `json:"text"`
			Checked *bool   `json:"checked"`
		}) (string, error) {
			if err := h.Notion.UpdateBlock(ctx, a.Block, a.Text, a.Checked); err != nil {
				return "", err
			}
			return "수정했습니다.", nil
		}))
}

func (h *Handler) notionUpdateProperties() harness.Tool {
	return serial(define("notion_update_properties", "Change properties of a Notion database page, or a page title. Only when a person asked or agreed.",
		`"page":{"type":"string"},
		"properties":{"type":"object","additionalProperties":{"type":"string"},"description":"New values by exact property name. Dates as YYYY-MM-DD, checkboxes as true or false, multi-select separated by commas."}`, `"page","properties"`,
		func(ctx context.Context, a struct {
			Page       string            `json:"page"`
			Properties map[string]string `json:"properties"`
		}) (string, error) {
			page, err := h.Notion.UpdateProperties(ctx, a.Page, a.Properties)
			if err != nil {
				return "", err
			}
			return "수정했습니다: " + page.URL, nil
		}))
}
