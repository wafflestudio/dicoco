package notion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maxBlocks    = 2000
	maxDepth     = 8
	maxDocuments = 100
)

// Line is one rendered block. BlockID addresses it for edits.
type Line struct {
	BlockID, Text string
	// Body is false for headings, dividers and other lines without content, so
	// an unfilled meeting template can be told apart from real notes.
	Body bool
}

// Document is a page with its rendered body.
type Document struct {
	Page  Page
	Lines []Line
	// Truncated means the page is longer than what was read.
	Truncated bool
}

// BodySize counts characters outside headings and empty blocks.
func (d *Document) BodySize() int {
	size := 0
	for _, line := range d.Lines {
		if line.Body {
			size += len([]rune(strings.TrimSpace(line.Text)))
		}
	}
	return size
}

type block struct {
	ID          string
	Type        string
	HasChildren bool
	Data        json.RawMessage
}

func (b *block) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	_ = json.Unmarshal(raw["id"], &b.ID)
	_ = json.Unmarshal(raw["type"], &b.Type)
	_ = json.Unmarshal(raw["has_children"], &b.HasChildren)
	b.Data = raw[b.Type]
	return nil
}

// Page reads page metadata.
func (c *Client) Page(ctx context.Context, ref string) (Page, error) {
	id, err := ParseID(ref)
	if err != nil {
		return Page{}, err
	}
	var page Page
	err = c.request(ctx, http.MethodGet, "/v1/pages/"+id, nil, &page)
	return page, err
}

// Document reads a page with its whole body.
func (c *Client) Document(ctx context.Context, ref string) (*Document, error) {
	page, err := c.Page(ctx, ref)
	if err != nil {
		return nil, err
	}
	return c.Load(ctx, page)
}

// Load reads the body of a page whose current metadata is already known.
func (c *Client) Load(ctx context.Context, page Page) (*Document, error) {
	c.mu.Lock()
	cached := c.cache[page.ID]
	c.mu.Unlock()
	if cached != nil && cached.Page.LastEdited.Equal(page.LastEdited) {
		return &Document{Page: page, Lines: cached.Lines}, nil
	}
	document := &Document{Page: page}
	started := time.Now()
	if err := c.children(ctx, page.ID, 0, document); err != nil {
		return nil, err
	}
	// last_edited_time has minute precision, so a recent edit may still change
	// the body without changing the timestamp.
	if !document.Truncated && started.Sub(page.LastEdited) > 2*time.Minute {
		c.mu.Lock()
		if c.cache[page.ID] == nil {
			c.order = append(c.order, page.ID)
		}
		c.cache[page.ID] = document
		if len(c.order) > maxDocuments {
			delete(c.cache, c.order[0])
			c.order = c.order[1:]
		}
		c.mu.Unlock()
	}
	return document, nil
}

func (c *Client) children(ctx context.Context, id string, depth int, document *Document) error {
	cursor := ""
	number := 0
	for {
		path := "/v1/blocks/" + id + "/children?page_size=100"
		if cursor != "" {
			path += "&start_cursor=" + url.QueryEscape(cursor)
		}
		var response struct {
			Results    []block `json:"results"`
			HasMore    bool    `json:"has_more"`
			NextCursor string  `json:"next_cursor"`
		}
		if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
			return err
		}
		for _, b := range response.Results {
			if len(document.Lines) >= maxBlocks {
				document.Truncated = true
				return nil
			}
			if b.Type == "numbered_list_item" {
				number++
			} else {
				number = 0
			}
			text, body := render(b, number)
			next := depth
			if text != "" {
				document.Lines = append(document.Lines, Line{b.ID, strings.Repeat("  ", depth) + text, body})
				next++
			}
			// Child pages and databases are separate documents, listed by link.
			if !b.HasChildren || b.Type == "child_page" || b.Type == "child_database" {
				continue
			}
			if next > maxDepth {
				document.Truncated = true
				continue
			}
			if err := c.children(ctx, b.ID, next, document); err != nil {
				return err
			}
		}
		if !response.HasMore {
			return nil
		}
		if response.NextCursor == "" {
			return errors.New("Notion block cursor missing")
		}
		cursor = response.NextCursor
	}
}

func link(id string) string { return "https://www.notion.so/" + strings.ReplaceAll(id, "-", "") }

// render returns one line of Markdown-like text and whether it is body content.
func render(b block, number int) (string, bool) {
	var v struct {
		RichText   []richText   `json:"rich_text"`
		Caption    []richText   `json:"caption"`
		Checked    bool         `json:"checked"`
		Title      string       `json:"title"`
		URL        string       `json:"url"`
		Name       string       `json:"name"`
		Expression string       `json:"expression"`
		Cells      [][]richText `json:"cells"`
		PageID     string       `json:"page_id"`
		DatabaseID string       `json:"database_id"`
	}
	_ = json.Unmarshal(b.Data, &v)
	text := plain(v.RichText)
	prefixed := func(prefix string) (string, bool) {
		if text == "" {
			return "", false
		}
		return prefix + text, true
	}
	switch b.Type {
	case "heading_1", "heading_2", "heading_3", "heading_4":
		if text == "" {
			return "", false
		}
		return strings.Repeat("#", int(b.Type[len(b.Type)-1]-'0')) + " " + text, false
	case "bulleted_list_item", "toggle":
		return prefixed("- ")
	case "numbered_list_item":
		return prefixed(fmt.Sprintf("%d. ", number))
	case "to_do":
		if v.Checked {
			return prefixed("- [x] ")
		}
		return prefixed("- [ ] ")
	case "quote", "callout":
		return prefixed("> ")
	case "code":
		return prefixed("```\n") // The closing fence is not needed for reading.
	case "divider":
		return "---", false
	case "equation":
		return v.Expression, v.Expression != ""
	case "table_row":
		var cells []string
		for _, cell := range v.Cells {
			cells = append(cells, plain(cell))
		}
		row := strings.Join(cells, " | ")
		if strings.Trim(row, " |") == "" {
			return "", false
		}
		return "| " + row + " |", true
	case "child_page":
		return "[하위 페이지: " + v.Title + "] " + link(b.ID), true
	case "child_database":
		return "[데이터베이스: " + v.Title + "] " + link(b.ID), true
	case "link_to_page":
		if id := v.PageID + v.DatabaseID; id != "" {
			return "[페이지 링크] " + link(id), true
		}
	case "bookmark", "embed", "link_preview":
		return strings.TrimSpace(v.URL + " " + plain(v.Caption)), v.URL != ""
	case "image", "file", "pdf", "video", "audio":
		// Hosted file URLs are signed and expire, so only the name is shown.
		return strings.TrimSpace("[첨부 " + b.Type + "] " + v.Name + " " + plain(v.Caption)), true
	}
	return text, text != ""
}
