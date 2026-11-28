package opsreminder

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWafficeLayoutAndAssigneeGroups(t *testing.T) {
	api := newAPIClient()
	api.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/data_sources/waffice/query":
			body, _ := io.ReadAll(req.Body)
			if !strings.Contains(string(body), `"property":"날짜"`) {
				t.Fatalf("expected Waffice date filter, got %s", body)
			}
			return response(`{"results":[{"id":"previous","url":"https://notion.so/previous","properties":{"날짜":{"date":{"start":"2026-11-22"}}}},{"id":"upcoming","properties":{"날짜":{"date":{"start":"2026-11-29"}}}}]}`), nil
		case "/v1/blocks/previous/children":
			return response(`{"results":[
				{"id":"agenda","type":"heading_1","heading_1":{"rich_text":[{"plain_text":"2. 이번 회의 안건"}]}},
				{"id":"discussion","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[{"plain_text":"기능 개발 논의"}]}},
				{"id":"followups","type":"heading_1","heading_1":{"rich_text":[{"plain_text":"3. 다음 회의까지의 To Do"}]}},
				{"id":"label-1","type":"paragraph","has_children":true,"paragraph":{"rich_text":[{"plain_text":"찬우:"}]}},
				{"id":"label-2","type":"paragraph","paragraph":{"rich_text":[{"plain_text":"소은:"}]}},
				{"id":"design","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[{"plain_text":"UI 반영"}]}},
				{"id":"label-3","type":"paragraph","paragraph":{"rich_text":[{"plain_text":"새 멤버:"}]}},
				{"id":"unknown-owner","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[{"plain_text":"새 문서 준비"}]}},
				{"id":"done","type":"to_do","to_do":{"rich_text":[{"plain_text":"완료한 일"}],"checked":true}},
				{"id":"managed","type":"heading_2","heading_2":{"rich_text":[{"plain_text":"TODO"}]}},
				{"id":"excluded","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[{"plain_text":"관리 목록 복제 금지"}]}}
			]}`), nil
		case "/v1/blocks/label-1/children":
			return response(`{"results":[{"id":"backend","type":"bulleted_list_item","has_children":true,"bulleted_list_item":{"rich_text":[{"plain_text":"활동회원 등록 기능 개발"}]}}]}`), nil
		case "/v1/blocks/backend/children":
			return response(`{"results":[{"id":"details","type":"bulleted_list_item","bulleted_list_item":{"rich_text":[{"plain_text":"parent details"}]}}]}`), nil
		case "/v1/blocks/upcoming/children":
			if req.Method == http.MethodGet {
				return response(`{"results":[{"id":"followups","type":"heading_1","heading_1":{"rich_text":[{"plain_text":"3. 다음 회의까지의 To Do"}]}},{"id":"manual","type":"to_do"},{"id":"later-heading","type":"heading_1","heading_1":{"rich_text":[{"plain_text":"메모"}]}}]}`), nil
			}
			body, _ := io.ReadAll(req.Body)
			if !strings.Contains(string(body), `"after_block":{"id":"manual"}`) {
				t.Fatalf("managed TODO should follow the manual checklist, got %s", body)
			}
			return response(`{"results":[{"id":"new-todo","type":"heading_2","heading_2":{"rich_text":[{"plain_text":"TODO"}]}}]}`), nil
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
			return nil, nil
		}
	})
	ctx := context.Background()
	notion := notionCollector{api: api, profile: wafficeProfile, meetingID: "waffice", now: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC), members: map[string]string{"김찬우": "known", "박소은": "known"}}
	previous, next, err := notion.meetingPair(ctx)
	if err != nil || previous == nil || next == nil || previous.Date != "2026-11-22" || next.Date != "2026-11-29" {
		t.Fatalf("incorrect meeting pair previous=%+v next=%+v err=%v", previous, next, err)
	}
	notion.meetingDate = previous.Date
	got, err := notion.collect(ctx)
	if err != nil || len(got) != 4 {
		t.Fatalf("expected four candidates in the hand-written To Do, got %+v err=%v", got, err)
	}
	owners := map[string][]string{"backend": {"김찬우"}, "design": {"박소은"}, "unknown-owner": {}, "done": {}}
	for _, c := range got {
		want, exists := owners[c.ID]
		if !exists || !slices.Equal(want, c.AssigneeKeys) || c.Checked != (c.ID == "done") {
			t.Fatalf("incorrect candidate %+v", c)
		}
		delete(owners, c.ID)
	}
	id, err := notion.todoHeading(ctx, next.Page, true)
	if err != nil || id != "new-todo" {
		t.Fatalf("incorrect TODO insertion result id=%s err=%v", id, err)
	}
}
