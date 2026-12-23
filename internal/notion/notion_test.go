package notion

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	idA = "11111111-1111-1111-1111-111111111111"
	idB = "22222222-2222-2222-2222-222222222222"
)

type fake struct {
	routes map[string]string
	log    []string
	bodies []string
}

func (f *fake) client(t *testing.T) *Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Notion-Version") != "2025-09-03" || r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("headers %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.RequestURI()
		f.log, f.bodies = append(f.log, key), append(f.bodies, string(body))
		reply, ok := f.routes[key]
		if !ok {
			w.WriteHeader(404)
			reply = `{"code":"object_not_found","message":"no"}`
		} else if status, rest, _ := strings.Cut(reply, "|"); status == "429" || status == "502" {
			f.routes[key] = rest
			w.WriteHeader(map[string]int{"429": 429, "502": 502}[status])
			reply = `{}`
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(server.Close)
	c := New("t")
	c.url, c.backoff = server.URL, time.Millisecond
	return c
}

func TestParseID(t *testing.T) {
	compact := strings.ReplaceAll(idA, "-", "")
	for _, value := range []string{idA, compact, " " + strings.ToUpper(idA) + " ",
		"https://www.notion.so/team/" + compact + "?v=" + strings.ReplaceAll(idB, "-", ""),
		"https://www.notion.so/team/회의-abc-" + compact + "#block",
		"https://www.notion.so/" + strings.ReplaceAll(idB, "-", "") + "?v=1&p=" + compact,
	} {
		if got, err := ParseID(value); err != nil || got != idA {
			t.Errorf("%s: %s %v", value, got, err)
		}
	}
	for _, value := range []string{"", "회의록", "https://notion.so/"} {
		if _, err := ParseID(value); err == nil {
			t.Errorf("%q: want error", value)
		}
	}
}

func TestDocumentRendersNestedBlocksAndCaches(t *testing.T) {
	page := `{"id":"` + idA + `","url":"u","last_edited_time":"2026-01-01T00:00:00Z","properties":{"이름":{"type":"title","title":[{"plain_text":"회의"}]},"Date":{"type":"date","date":{"start":"2026-01-01"}}}}`
	f := &fake{routes: map[string]string{
		"GET /v1/pages/" + idA: "502|" + page,
		"GET /v1/blocks/" + idA + "/children?page_size=100": `{"has_more":true,"next_cursor":"n","results":[
			{"id":"h","type":"heading_2","heading_2":{"rich_text":[{"plain_text":"안건"}]}},
			{"id":"e","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[]}},
			{"id":"l","type":"bulleted_list_item","has_children":true,"bulleted_list_item":{"rich_text":[{"plain_text":"엠티","href":"https://x.y"}]}}]}`,
		"GET /v1/blocks/l/children?page_size=100": `{"results":[{"id":"c","type":"to_do","to_do":{"checked":true,"rich_text":[{"plain_text":"예약"}]}}]}`,
		"GET /v1/blocks/" + idA + "/children?page_size=100&start_cursor=n": `{"results":[
			{"id":"n1","type":"numbered_list_item","numbered_list_item":{"rich_text":[{"plain_text":"하나"}]}},
			{"id":"n2","type":"numbered_list_item","numbered_list_item":{"rich_text":[{"plain_text":"둘"}]}},
			{"id":"t","type":"table_row","table_row":{"cells":[[{"plain_text":"a"}],[{"plain_text":"b"}]]}},
			{"id":"` + idB + `","type":"child_page","has_children":true,"child_page":{"title":"하위"}},
			{"id":"z","type":"unsupported","unsupported":{}}]}`,
	}}
	c := f.client(t)
	d, err := c.Document(context.Background(), idA)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range d.Lines {
		got = append(got, line.Text)
	}
	want := "## 안건\n- 엠티 (https://x.y)\n  - [x] 예약\n1. 하나\n2. 둘\n| a | b |\n[하위 페이지: 하위] https://www.notion.so/" + strings.ReplaceAll(idB, "-", "")
	if strings.Join(got, "\n") != want || d.Page.Title() != "회의" || d.Page.Property("Date") != "2026-01-01" || d.Truncated {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}
	before := len(f.log)
	if _, err := c.Document(context.Background(), idA); err != nil || len(f.log) != before+1 {
		t.Fatalf("unchanged page was read again: %v", f.log[before:])
	}
}

func TestBodySizeIgnoresTemplate(t *testing.T) {
	d := Document{Lines: []Line{{"1", "# 긴 제목이 있는 템플릿", false}, {"2", "내용", true}}}
	if d.BodySize() != 2 {
		t.Fatal(d.BodySize())
	}
}

func TestRowsFiltersPeriodAndPages(t *testing.T) {
	path := "POST /v1/data_sources/" + idA + "/query"
	f := &fake{routes: map[string]string{path: `{"has_more":true,"next_cursor":"n","results":[{"id":"1"},{"id":"2"}]}`}}
	c := f.client(t)
	d := Database{ID: idA, Properties: map[string]Schema{"마감": {Type: "date"}, "Date": {Type: "date"}}}
	rows, more, err := c.Rows(context.Background(), d, d.DateProperty(), "2026-12-01", "2026-12-31", 3)
	if err != nil || len(rows) != 3 || !more {
		t.Fatalf("%d %v %v", len(rows), more, err)
	}
	for _, want := range []string{`"on_or_after":"2026-12-01"`, `"on_or_before":"2026-12-31"`, `"property":"Date"`, `"direction":"descending"`} {
		if !strings.Contains(f.bodies[0], want) {
			t.Errorf("%s missing in %s", want, f.bodies[0])
		}
	}
	if !strings.Contains(f.bodies[1], `"start_cursor":"n"`) {
		t.Error("second page was not requested")
	}
	if _, _, err := c.Rows(context.Background(), d, "Date", "12월", "", 3); err == nil {
		t.Error("invalid date accepted")
	}
	if _, _, err := c.Rows(context.Background(), Database{}, "", "2026-12-01", "", 3); err == nil {
		t.Error("a period without a date property must fail, not list everything")
	}
}

func TestDatabaseResolvesContainer(t *testing.T) {
	f := &fake{routes: map[string]string{
		"GET /v1/databases/" + idA:    `{"data_sources":[{"id":"` + idB + `","name":"회의록"}]}`,
		"GET /v1/data_sources/" + idB: `{"id":"` + idB + `","title":[{"plain_text":"회의록"}]}`,
	}}
	c := f.client(t)
	if d, err := c.Database(context.Background(), idA); err != nil || d.ID != idB || d.Name() != "회의록" {
		t.Fatalf("%+v %v", d, err)
	}
	f.routes["GET /v1/databases/"+idA] = `{"data_sources":[{"id":"x","name":"가"},{"id":"y","name":"나"}]}`
	if _, err := c.Database(context.Background(), idA); err == nil || !strings.Contains(err.Error(), "나 = y") {
		t.Fatalf("ambiguous database: %v", err)
	}
}

func TestBlocksFromMarkdown(t *testing.T) {
	data, _ := json.Marshal(blocks("## 제목\n- 하나 **굵게** [링크](https://a.b)\n  - [ ] 둘\n    - 셋\n      - 넷\n1. 다섯\n```\ncode - x\n```\n---\n끝"))
	var got []map[string]any
	_ = json.Unmarshal(data, &got)
	var kinds []string
	for _, b := range got {
		kinds = append(kinds, b["type"].(string))
	}
	if strings.Join(kinds, " ") != "heading_2 bulleted_list_item numbered_list_item code divider paragraph" {
		t.Fatal(kinds)
	}
	text := string(data)
	for _, want := range []string{`"bold":true`, `"url":"https://a.b"`, `"checked":false`, `code - x`} {
		if !strings.Contains(text, want) {
			t.Errorf("%s missing in %s", want, text)
		}
	}
	// Notion rejects more than two nested levels in one request.
	if depth := nesting(got); depth != 3 {
		t.Fatalf("depth %d", depth)
	}
}

func nesting(blocks []map[string]any) int {
	deepest := 0
	for _, b := range blocks {
		data := b[b["type"].(string)].(map[string]any)
		var children []map[string]any
		raw, _ := json.Marshal(data["children"])
		_ = json.Unmarshal(raw, &children)
		deepest = max(deepest, 1+nesting(children))
	}
	return deepest
}

func TestWritesAreNotRepeatedAfterUnknownOutcome(t *testing.T) {
	path := "PATCH /v1/blocks/" + idA + "/children"
	f := &fake{routes: map[string]string{path: `502|{}`}}
	if _, err := f.client(t).Append(context.Background(), idA, "", "x"); err == nil || len(f.log) != 1 {
		t.Fatalf("%v %v", err, f.log)
	}
	f = &fake{routes: map[string]string{path: `429|{}`}}
	if _, err := f.client(t).Append(context.Background(), idA, "", "x"); err != nil || len(f.log) != 2 {
		t.Fatalf("a rate-limited write was not applied and must be retried: %v %v", err, f.log)
	}
}

func TestAppendAfterContinuesInOrder(t *testing.T) {
	var ids []string
	for i := range 100 {
		ids = append(ids, fmt.Sprintf(`{"id":"b%d"}`, i))
	}
	f := &fake{routes: map[string]string{"PATCH /v1/blocks/" + idA + "/children": `{"results":[` + strings.Join(ids, ",") + `,{"id":"old"}]}`}}
	n, err := f.client(t).Append(context.Background(), idA, idB, strings.Repeat("x\n", 150))
	if err != nil || n != 150 || !strings.Contains(f.bodies[0], `"after":"`+idB) || !strings.Contains(f.bodies[1], `"after":"b99"`) {
		t.Fatalf("%d %v", n, err)
	}
}

func TestCreatePageInDatabase(t *testing.T) {
	f := &fake{routes: map[string]string{
		"GET /v1/data_sources/" + idA: `{"id":"` + idA + `","properties":{"이름":{"type":"title"},"Date":{"type":"date"},"상태":{"type":"status"}}}`,
		"POST /v1/pages":              `{"id":"` + idB + `","url":"new"}`,
	}}
	c := f.client(t)
	page, err := c.CreatePage(context.Background(), idA, "새 회의", map[string]string{"Date": "2026-12-30", "상태": "예정"}, "본문")
	if err != nil || page.URL != "new" {
		t.Fatalf("%+v %v", page, err)
	}
	body := f.bodies[len(f.bodies)-1]
	for _, want := range []string{`"data_source_id":"` + idA, `"start":"2026-12-30"`, `"status":{"name":"예정"}`, `"content":"새 회의"`, `"content":"본문"`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing in %s", want, body)
		}
	}
	if _, err := c.CreatePage(context.Background(), idA, "x", map[string]string{"없음": "1"}, ""); err == nil || !strings.Contains(err.Error(), "Date(date)") {
		t.Fatalf("unknown property: %v", err)
	}
}

func TestUpdateBlock(t *testing.T) {
	f := &fake{routes: map[string]string{
		"GET /v1/blocks/" + idA:   `{"id":"` + idA + `","type":"to_do","to_do":{}}`,
		"PATCH /v1/blocks/" + idA: `{}`,
	}}
	c := f.client(t)
	checked, empty := true, " "
	if err := c.UpdateBlock(context.Background(), idA, nil, &checked); err != nil || f.bodies[1] != `{"to_do":{"checked":true}}` {
		t.Fatalf("%v %v", err, f.bodies)
	}
	if err := c.UpdateBlock(context.Background(), idA, &empty, nil); err == nil {
		t.Fatal("emptying a block is a deletion")
	}
}
