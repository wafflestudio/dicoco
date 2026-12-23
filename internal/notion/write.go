package notion

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var inline = regexp.MustCompile(`\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\((https?://[^\s)]+)\)`)

func textPart(text, href string, bold bool) []any {
	var parts []any
	// Notion limits one text object to 2000 UTF-16 code units.
	runes := []rune(text)
	for len(runes) > 0 {
		n := min(len(runes), 1000)
		content := map[string]any{"content": string(runes[:n])}
		if href != "" {
			content["link"] = map[string]string{"url": href}
		}
		part := map[string]any{"type": "text", "text": content}
		if bold {
			part["annotations"] = map[string]bool{"bold": true}
		}
		parts = append(parts, part)
		runes = runes[n:]
	}
	return parts
}

func markup(text string) []any {
	parts := []any{}
	last := 0
	for _, m := range inline.FindAllStringSubmatchIndex(text, -1) {
		parts = append(parts, textPart(text[last:m[0]], "", false)...)
		if m[2] >= 0 {
			parts = append(parts, textPart(text[m[2]:m[3]], "", true)...)
		} else {
			parts = append(parts, textPart(text[m[4]:m[5]], text[m[6]:m[7]], false)...)
		}
		last = m[1]
	}
	return append(parts, textPart(text[last:], "", false)...)
}

var numbered = regexp.MustCompile(`^\d+[.)] +`)

type node struct {
	kind     string
	data     map[string]any
	children []*node
}

func (n *node) wire() map[string]any {
	if len(n.children) > 0 {
		var children []any
		for _, child := range n.children {
			children = append(children, child.wire())
		}
		n.data["children"] = children
	}
	return map[string]any{"object": "block", "type": n.kind, n.kind: n.data}
}

// blocks converts simple Markdown: headings, lists with up to two nested
// levels, to-dos, quotes, code fences, dividers and paragraphs.
func blocks(markdown string) []any {
	var roots []*node
	type level struct {
		indent int
		node   *node
	}
	var stack []level
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		raw := strings.ReplaceAll(lines[i], "\t", "  ")
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		n := &node{kind: "paragraph"}
		list := false
		cut := func(prefix, kind string) bool {
			if rest, ok := strings.CutPrefix(text, prefix); ok {
				n.kind, text = kind, strings.TrimSpace(rest)
				return true
			}
			return false
		}
		switch {
		case strings.HasPrefix(text, "```"):
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			n.kind = "code"
			n.data = map[string]any{"language": "plain text", "rich_text": textPart(strings.Join(code, "\n"), "", false)}
		case text == "---":
			n.kind, n.data = "divider", map[string]any{}
		case cut("### ", "heading_3"), cut("## ", "heading_2"), cut("# ", "heading_1"), cut("> ", "quote"):
		case cut("- [ ] ", "to_do"):
			list, n.data = true, map[string]any{"checked": false}
		case cut("- [x] ", "to_do"), cut("- [X] ", "to_do"):
			list, n.data = true, map[string]any{"checked": true}
		case cut("- ", "bulleted_list_item"), cut("* ", "bulleted_list_item"):
			list = true
		case numbered.MatchString(text):
			n.kind, text, list = "numbered_list_item", numbered.ReplaceAllString(text, ""), true
		}
		if n.data == nil {
			n.data = map[string]any{}
		}
		if n.kind != "code" && n.kind != "divider" {
			n.data["rich_text"] = markup(text)
		}
		for len(stack) > 0 && (!list || stack[len(stack)-1].indent >= indent) {
			stack = stack[:len(stack)-1]
		}
		// The API accepts two levels of children in one request; deeper items
		// stay at the deepest allowed level instead of failing the write.
		if len(stack) > 2 {
			stack = stack[:2]
		}
		if len(stack) > 0 {
			parent := stack[len(stack)-1].node
			parent.children = append(parent.children, n)
		} else {
			roots = append(roots, n)
		}
		if list {
			stack = append(stack, level{indent, n})
		}
	}
	wire := []any{}
	for _, n := range roots {
		wire = append(wire, n.wire())
	}
	return wire
}

// value converts readable text to a property value for its schema type.
func value(kind, text string) (any, error) {
	text = strings.TrimSpace(text)
	switch kind {
	case "title", "rich_text":
		return map[string]any{kind: textPart(text, "", false)}, nil
	case "number":
		n, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("숫자가 아닙니다: %s", text)
		}
		return map[string]any{kind: n}, nil
	case "select", "status":
		if text == "" {
			return map[string]any{kind: nil}, nil
		}
		return map[string]any{kind: option{text}}, nil
	case "multi_select":
		options := []option{}
		for _, name := range strings.Split(text, ",") {
			if name = strings.TrimSpace(name); name != "" {
				options = append(options, option{name})
			}
		}
		return map[string]any{kind: options}, nil
	case "date":
		if text == "" {
			return map[string]any{kind: nil}, nil
		}
		start, end, ranged := strings.Cut(text, "~")
		date := map[string]string{"start": strings.TrimSpace(start)}
		if ranged {
			date["end"] = strings.TrimSpace(end)
		}
		for _, value := range date {
			if _, err := time.Parse(time.DateOnly, value); err != nil {
				if _, err := time.Parse(time.RFC3339, value); err != nil {
					return nil, fmt.Errorf("날짜는 YYYY-MM-DD 또는 RFC3339 형식이어야 합니다: %s", value)
				}
			}
		}
		return map[string]any{kind: date}, nil
	case "checkbox":
		checked, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("체크박스는 true 또는 false여야 합니다: %s", text)
		}
		return map[string]any{kind: checked}, nil
	case "url", "email", "phone_number":
		if text == "" {
			return map[string]any{kind: nil}, nil
		}
		return map[string]any{kind: text}, nil
	}
	return nil, fmt.Errorf("%s 형식의 속성은 수정할 수 없습니다", kind)
}

func (d Database) values(properties map[string]string) (map[string]any, error) {
	values := map[string]any{}
	for name, text := range properties {
		schema, ok := d.Properties[name]
		if !ok {
			var names []string
			for known, p := range d.Properties {
				names = append(names, known+"("+p.Type+")")
			}
			sort.Strings(names)
			return nil, fmt.Errorf("'%s' 속성이 없습니다. 있는 속성: %s", name, strings.Join(names, ", "))
		}
		v, err := value(schema.Type, text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		values[name] = v
	}
	return values, nil
}

// CreatePage creates a page under a page or as a database row. If only part of
// a long body could be written, the page is returned together with an error.
func (c *Client) CreatePage(ctx context.Context, parent, title string, properties map[string]string, markdown string) (Page, error) {
	if strings.TrimSpace(title) == "" {
		return Page{}, errors.New("제목이 필요합니다")
	}
	body := map[string]any{}
	page, err := c.Page(ctx, parent)
	if err == nil {
		if len(properties) > 0 {
			return Page{}, errors.New("일반 페이지의 하위 페이지에는 속성을 넣을 수 없습니다")
		}
		body["parent"] = map[string]string{"type": "page_id", "page_id": page.ID}
		body["properties"] = map[string]any{"title": map[string]any{"title": textPart(title, "", false)}}
	} else if !wrongKind(err) {
		return Page{}, err
	} else {
		database, err := c.Database(ctx, parent)
		if err != nil {
			return Page{}, err
		}
		values, err := database.values(properties)
		if err != nil {
			return Page{}, err
		}
		for name, p := range database.Properties {
			if p.Type == "title" {
				values[name] = map[string]any{"title": textPart(title, "", false)}
			}
		}
		body["parent"] = map[string]string{"type": "data_source_id", "data_source_id": database.ID}
		body["properties"] = values
	}
	all := blocks(markdown)
	first := min(len(all), 100)
	if first > 0 {
		body["children"] = all[:first]
	}
	var created Page
	if err := c.request(ctx, http.MethodPost, "/v1/pages", body, &created); err != nil {
		return Page{}, err
	}
	if _, err := c.append(ctx, created.ID, "", all[first:]); err != nil {
		return created, fmt.Errorf("페이지는 만들었지만 본문 일부를 쓰지 못했습니다: %w", err)
	}
	return created, nil
}

// Append adds Markdown to the end of a page or block, or after one of its
// child blocks. It returns how many top-level blocks were written.
func (c *Client) Append(ctx context.Context, target, after, markdown string) (int, error) {
	id, err := ParseID(target)
	if err != nil {
		return 0, err
	}
	if after != "" {
		if after, err = ParseID(after); err != nil {
			return 0, err
		}
	}
	all := blocks(markdown)
	if len(all) == 0 {
		return 0, errors.New("추가할 내용이 없습니다")
	}
	written, err := c.append(ctx, id, after, all)
	if err != nil && written > 0 {
		err = fmt.Errorf("블록 %d개 중 %d개까지만 썼습니다: %w", len(all), written, err)
	}
	return written, err
}

func (c *Client) append(ctx context.Context, id, after string, all []any) (int, error) {
	written := 0
	for written < len(all) {
		batch := all[written:min(written+100, len(all))]
		body := map[string]any{"children": batch}
		if after != "" {
			body["after"] = after
		}
		var response struct {
			Results []block `json:"results"`
		}
		if err := c.request(ctx, http.MethodPatch, "/v1/blocks/"+id+"/children", body, &response); err != nil {
			return written, err
		}
		written += len(batch)
		if after != "" && written < len(all) {
			// Results start with the new blocks; continue after the last one.
			if len(response.Results) < len(batch) {
				return written, errors.New("이어 쓸 위치를 확인하지 못했습니다")
			}
			after = response.Results[len(batch)-1].ID
		}
	}
	return written, nil
}

// UpdateBlock replaces a block's text, its checkbox, or both. nil keeps a value.
func (c *Client) UpdateBlock(ctx context.Context, ref string, text *string, checked *bool) error {
	id, err := ParseID(ref)
	if err != nil {
		return err
	}
	var current block
	if err := c.request(ctx, http.MethodGet, "/v1/blocks/"+id, nil, &current); err != nil {
		return err
	}
	data := map[string]any{}
	if text != nil {
		if strings.TrimSpace(*text) == "" {
			return errors.New("내용을 비우는 수정은 할 수 없습니다")
		}
		switch current.Type {
		case "paragraph", "heading_1", "heading_2", "heading_3", "bulleted_list_item", "numbered_list_item", "to_do", "toggle", "quote", "callout":
			data["rich_text"] = markup(*text)
		default:
			return fmt.Errorf("%s 블록의 글은 수정할 수 없습니다", current.Type)
		}
	}
	if checked != nil {
		if current.Type != "to_do" {
			return errors.New("체크박스 블록이 아닙니다")
		}
		data["checked"] = *checked
	}
	if len(data) == 0 {
		return errors.New("바꿀 내용이 없습니다")
	}
	return c.request(ctx, http.MethodPatch, "/v1/blocks/"+id, map[string]any{current.Type: data}, nil)
}

// UpdateProperties changes properties of a database row, or a page's title.
func (c *Client) UpdateProperties(ctx context.Context, ref string, properties map[string]string) (Page, error) {
	if len(properties) == 0 {
		return Page{}, errors.New("바꿀 속성이 없습니다")
	}
	page, err := c.Page(ctx, ref)
	if err != nil {
		return Page{}, err
	}
	// The page itself carries each property's type, so no schema read is needed.
	schema := Database{Properties: map[string]Schema{}}
	for name, p := range page.Properties {
		schema.Properties[name] = Schema{Type: p.Type}
	}
	values, err := schema.values(properties)
	if err != nil {
		return Page{}, err
	}
	err = c.request(ctx, http.MethodPatch, "/v1/pages/"+page.ID, map[string]any{"properties": values}, &page)
	return page, err
}
