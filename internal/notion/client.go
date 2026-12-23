// Package notion reads and edits Notion pages for the operations agent. It has
// no operation that deletes, archives or moves content.
package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Client struct {
	url, token string
	http       *http.Client
	backoff    time.Duration
	// slots keeps bursts under Notion's average of three requests per second.
	slots chan struct{}

	mu    sync.Mutex
	cache map[string]*Document
	order []string
}

func New(token string) *Client {
	return &Client{url: "https://api.notion.com", token: token, backoff: time.Second,
		http: &http.Client{Timeout: 60 * time.Second}, slots: make(chan struct{}, 3), cache: make(map[string]*Document)}
}

// Error is a Notion API error. Message is Notion's own explanation.
type Error struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e.Code == "object_not_found" {
		return "Notion에서 찾을 수 없습니다. ID가 틀렸거나 연동에 공유되지 않은 페이지입니다."
	}
	return fmt.Sprintf("Notion HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// wrongKind reports an ID that exists as another object type or not at all.
func wrongKind(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && (failure.Status == http.StatusNotFound || failure.Code == "validation_error")
}

func (c *Client) request(ctx context.Context, method, path string, input, output any) error {
	var body []byte
	if input != nil {
		var err error
		if body, err = json.Marshal(input); err != nil {
			return err
		}
	}
	// Queries are POST but change nothing, so they may be retried like GETs.
	safe := method == http.MethodGet || strings.HasSuffix(path, "/query") || path == "/v1/search"
	for attempt := 0; ; attempt++ {
		delay, err := c.once(ctx, method, path, body, output)
		if err == nil || ctx.Err() != nil || attempt == 3 {
			return err
		}
		var failure *Error
		isAPI := errors.As(err, &failure)
		// Only a rate limit proves that a write was not applied.
		if limited := isAPI && failure.Status == http.StatusTooManyRequests; !limited && (!safe || (isAPI && failure.Status < 500)) {
			return err
		}
		timer := time.NewTimer(max(delay, c.backoff*time.Duration(attempt+1)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, output any) (time.Duration, error) {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Notion-Version", "2025-09-03")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("Notion request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		failure := &Error{}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(failure)
		failure.Status = resp.StatusCode
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return min(time.Duration(seconds)*time.Second, 30*time.Second), failure
	}
	if output == nil {
		return 0, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(output); err != nil {
		return 0, fmt.Errorf("Notion response: %w", err)
	}
	return 0, nil
}

// The ID ends a URL slug, and a title before it may also end in hex digits.
var hexID = regexp.MustCompile(`(?i)[0-9a-f]{32}$`)

// ParseID accepts a Notion URL, a UUID or a bare 32-digit ID.
func ParseID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil {
			return "", fmt.Errorf("올바른 Notion 링크가 아닙니다: %s", value)
		}
		// A page opened over a database view is in ?p=; ?v= is only the view.
		if peek := u.Query().Get("p"); peek != "" {
			value = peek
		} else {
			value = u.Path
		}
		value = value[strings.LastIndex(value, "/")+1:]
	}
	id := strings.ToLower(hexID.FindString(strings.ReplaceAll(value, "-", "")))
	if id == "" {
		return "", fmt.Errorf("Notion ID나 링크가 아닙니다: %s", value)
	}
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:], nil
}

type richText struct {
	PlainText string `json:"plain_text"`
	Href      string `json:"href"`
}

func plain(parts []richText) string {
	var s strings.Builder
	for _, part := range parts {
		s.WriteString(part.PlainText)
		if part.Href != "" && !strings.Contains(part.PlainText, part.Href) {
			href := part.Href
			if strings.HasPrefix(href, "/") {
				href = "https://www.notion.so" + href
			}
			s.WriteString(" (" + href + ")")
		}
	}
	return strings.TrimSpace(s.String())
}

type person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type option struct {
	Name string `json:"name"`
}

type property struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"`
	Title    []richText `json:"title"`
	RichText []richText `json:"rich_text"`
	Number   *float64   `json:"number"`
	Select   *option    `json:"select"`
	Status   *option    `json:"status"`
	Multi    []option   `json:"multi_select"`
	Date     *struct {
		Start string `json:"start"`
		End   string `json:"end"`
	} `json:"date"`
	Checkbox bool     `json:"checkbox"`
	URL      string   `json:"url"`
	Email    string   `json:"email"`
	Phone    string   `json:"phone_number"`
	People   []person `json:"people"`
	Relation []struct {
		ID string `json:"id"`
	} `json:"relation"`
	Formula *struct {
		Type    string   `json:"type"`
		String  string   `json:"string"`
		Number  *float64 `json:"number"`
		Boolean bool     `json:"boolean"`
	} `json:"formula"`
}

func (p property) text() string {
	names := func(options []option) string {
		var all []string
		for _, o := range options {
			all = append(all, o.Name)
		}
		return strings.Join(all, ", ")
	}
	number := func(n *float64) string {
		if n == nil {
			return ""
		}
		return strconv.FormatFloat(*n, 'f', -1, 64)
	}
	switch p.Type {
	case "title":
		return plain(p.Title)
	case "rich_text":
		return plain(p.RichText)
	case "number":
		return number(p.Number)
	case "select":
		if p.Select != nil {
			return p.Select.Name
		}
	case "status":
		if p.Status != nil {
			return p.Status.Name
		}
	case "multi_select":
		return names(p.Multi)
	case "date":
		if p.Date != nil {
			if p.Date.End != "" {
				return p.Date.Start + " ~ " + p.Date.End
			}
			return p.Date.Start
		}
	case "checkbox":
		return strconv.FormatBool(p.Checkbox)
	case "url":
		return p.URL
	case "email":
		return p.Email
	case "phone_number":
		return p.Phone
	case "people":
		var all []option
		for _, person := range p.People {
			all = append(all, option{person.Name})
		}
		return names(all)
	case "relation":
		if len(p.Relation) > 0 {
			return fmt.Sprintf("연결된 페이지 %d개", len(p.Relation))
		}
	case "formula":
		if p.Formula != nil {
			switch p.Formula.Type {
			case "string":
				return p.Formula.String
			case "number":
				return number(p.Formula.Number)
			case "boolean":
				return strconv.FormatBool(p.Formula.Boolean)
			}
		}
	}
	return ""
}

// Page is a Notion page's metadata without its body.
type Page struct {
	ID         string              `json:"id"`
	URL        string              `json:"url"`
	LastEdited time.Time           `json:"last_edited_time"`
	Properties map[string]property `json:"properties"`
	Parent     struct {
		Type         string `json:"type"`
		DataSourceID string `json:"data_source_id"`
	} `json:"parent"`
}

func (p Page) Title() string {
	for _, property := range p.Properties {
		if property.Type == "title" {
			if title := plain(property.Title); title != "" {
				return title
			}
		}
	}
	return "(제목 없음)"
}

// Property returns the readable value of one property, or "".
func (p Page) Property(name string) string { return p.Properties[name].text() }

// Database is one Notion data source: a table of pages with a schema.
type Database struct {
	ID         string            `json:"id"`
	URL        string            `json:"url"`
	Title      []richText        `json:"title"`
	Properties map[string]Schema `json:"properties"`
}

// Schema is the definition of one database property.
type Schema struct {
	Type   string `json:"type"`
	Select struct {
		Options []option `json:"options"`
	} `json:"select"`
	Status struct {
		Options []option `json:"options"`
	} `json:"status"`
}

// Describe names the type and, for choices, the allowed values.
func (s Schema) Describe() string {
	var names []string
	for _, o := range append(s.Select.Options, s.Status.Options...) {
		names = append(names, o.Name)
	}
	if len(names) == 0 {
		return s.Type
	}
	return s.Type + ": " + strings.Join(names, "/")
}

func (d Database) Name() string {
	if name := plain(d.Title); name != "" {
		return name
	}
	return "(제목 없음)"
}

// DateProperty picks the property that says when a row takes place.
func (d Database) DateProperty() string {
	found := ""
	for name, property := range d.Properties {
		if property.Type != "date" {
			continue
		}
		if name == "Date" || name == "날짜" || name == "일시" {
			return name
		}
		if found == "" || name < found {
			found = name
		}
	}
	return found
}

// Match is one search result, a page or a database.
type Match struct {
	Kind, ID, Title, URL string
	LastEdited           time.Time
}

// Search looks up pages and databases by title. Notion's API does not search
// page bodies. An empty query lists the most recently edited items.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]Match, error) {
	body := map[string]any{"page_size": min(max(limit, 1), 50)}
	if query != "" {
		body["query"] = query
	} else {
		body["sort"] = map[string]string{"timestamp": "last_edited_time", "direction": "descending"}
	}
	var response struct {
		Results []json.RawMessage `json:"results"`
	}
	if err := c.request(ctx, http.MethodPost, "/v1/search", body, &response); err != nil {
		return nil, err
	}
	var matches []Match
	for _, raw := range response.Results {
		var head struct {
			Object     string    `json:"object"`
			LastEdited time.Time `json:"last_edited_time"`
		}
		if json.Unmarshal(raw, &head) != nil {
			continue
		}
		if head.Object == "page" {
			var page Page
			if json.Unmarshal(raw, &page) == nil {
				matches = append(matches, Match{"page", page.ID, page.Title(), page.URL, page.LastEdited})
			}
			continue
		}
		var database Database
		if json.Unmarshal(raw, &database) == nil {
			matches = append(matches, Match{"database", database.ID, database.Name(), database.URL, head.LastEdited})
		}
	}
	return matches, nil
}

// Database resolves a database link, database ID or data source ID.
func (c *Client) Database(ctx context.Context, ref string) (Database, error) {
	id, err := ParseID(ref)
	if err != nil {
		return Database{}, err
	}
	var database Database
	err = c.request(ctx, http.MethodGet, "/v1/data_sources/"+id, nil, &database)
	if err == nil || !wrongKind(err) {
		return database, err
	}
	var container struct {
		URL     string `json:"url"`
		Sources []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data_sources"`
	}
	if err := c.request(ctx, http.MethodGet, "/v1/databases/"+id, nil, &container); err != nil {
		return Database{}, err
	}
	if len(container.Sources) == 0 {
		return Database{}, errors.New("접근할 수 있는 데이터가 없는 데이터베이스입니다")
	}
	if len(container.Sources) > 1 {
		var all []string
		for _, source := range container.Sources {
			all = append(all, source.Name+" = "+source.ID)
		}
		return Database{}, fmt.Errorf("표가 여러 개인 데이터베이스입니다. 이 중 하나의 ID를 지정하세요: %s", strings.Join(all, "; "))
	}
	err = c.request(ctx, http.MethodGet, "/v1/data_sources/"+container.Sources[0].ID, nil, &database)
	return database, err
}

// Rows lists database rows between two YYYY-MM-DD dates, newest first. Empty
// bounds are open. more reports that rows beyond limit were left out.
func (c *Client) Rows(ctx context.Context, database Database, dateProperty, from, to string, limit int) (rows []Page, more bool, err error) {
	body := map[string]any{"page_size": 100}
	if dateProperty == "" {
		if from != "" || to != "" {
			return nil, false, fmt.Errorf("'%s'에는 날짜 속성이 없어 기간으로 볼 수 없습니다", database.Name())
		}
		body["sorts"] = []any{map[string]string{"timestamp": "last_edited_time", "direction": "descending"}}
	} else {
		if database.Properties[dateProperty].Type != "date" {
			return nil, false, fmt.Errorf("'%s'은(는) 날짜 속성이 아닙니다", dateProperty)
		}
		body["sorts"] = []any{map[string]string{"property": dateProperty, "direction": "descending"}}
		var filters []any
		for operator, value := range map[string]string{"on_or_after": from, "on_or_before": to} {
			if value == "" {
				continue
			}
			if _, err := time.Parse(time.DateOnly, value); err != nil {
				return nil, false, fmt.Errorf("날짜는 YYYY-MM-DD 형식이어야 합니다: %s", value)
			}
			filters = append(filters, map[string]any{"property": dateProperty, "date": map[string]string{operator: value}})
		}
		if len(filters) > 0 {
			body["filter"] = map[string]any{"and": filters}
		}
	}
	for {
		var response struct {
			Results    []Page `json:"results"`
			HasMore    bool   `json:"has_more"`
			NextCursor string `json:"next_cursor"`
		}
		if err := c.request(ctx, http.MethodPost, "/v1/data_sources/"+database.ID+"/query", body, &response); err != nil {
			return nil, false, err
		}
		rows = append(rows, response.Results...)
		if len(rows) >= limit {
			return rows[:limit], len(rows) > limit || response.HasMore, nil
		}
		if !response.HasMore {
			return rows, false, nil
		}
		if response.NextCursor == "" {
			return nil, false, errors.New("Notion query cursor missing")
		}
		body["start_cursor"] = response.NextCursor
	}
}
