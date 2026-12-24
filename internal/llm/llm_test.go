package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testClient(t *testing.T, replies ...string) (*Client, *[]map[string]any) {
	t.Helper()
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header; h.Get("HTTP-Referer") == "" || h.Get("X-OpenRouter-Title") != "dicoco" || h.Get("X-OpenRouter-App-Visibility") != "hidden" {
			t.Errorf("app headers: %v", h)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests = append(requests, body)
		status, reply, _ := strings.Cut(replies[min(len(requests), len(replies))-1], " ")
		if status != "200" {
			w.WriteHeader(map[string]int{"400": 400, "429": 429, "503": 503}[status])
		}
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(server.Close)
	c := New("key", "model")
	c.url, c.backoff = server.URL, time.Millisecond
	return c, &requests
}

const done = `200 {"choices":[{"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":7,"cost":0.5}}`

func TestCompleteToolCallsAndReasoningReplay(t *testing.T) {
	c, requests := testClient(t, `200 {"choices":[{"finish_reason":"tool_calls","message":{"content":null,"reasoning":"r","reasoning_details":[{"type":"reasoning.text","text":"r"}],"tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`)
	message, _, err := c.Complete(context.Background(), Request{SessionID: "s", Tools: []Tool{{Name: "f", Parameters: json.RawMessage(`{}`)}}, NoToolCalls: true})
	if err != nil || len(message.ToolCalls) != 1 || message.Role != "assistant" || message.Reasoning != "" {
		t.Fatalf("%+v %v", message, err)
	}
	if data, _ := json.Marshal(message); !strings.Contains(string(data), `"reasoning_details":[{"type":"reasoning.text","text":"r"}]`) {
		t.Fatalf("reasoning is not replayed: %s", data)
	}
	request := (*requests)[0]
	if request["session_id"] != "s" || request["tool_choice"] != "none" || request["model"] != "model" {
		t.Fatalf("request %v", request)
	}
}

func TestCompleteRetriesTemporaryFailures(t *testing.T) {
	c, requests := testClient(t, `503 {}`, `200 {"error":{"code":429,"message":"slow down"}}`, done)
	message, usage, err := c.Complete(context.Background(), Request{})
	if err != nil || message.Content != "ok" || usage.PromptTokens != 7 || usage.Cost != 0.5 || len(*requests) != 3 {
		t.Fatalf("%+v %+v %v requests=%d", message, usage, err, len(*requests))
	}
}

func TestCompleteRejectsPartialAndInvalid(t *testing.T) {
	for _, reply := range []string{
		`400 {"error":{"code":400,"message":"bad"}}`,
		`200 {"choices":[{"finish_reason":"length","message":{"content":"half"}}]}`,
	} {
		c, requests := testClient(t, reply)
		if message, _, err := c.Complete(context.Background(), Request{}); err == nil || message.Content != "" || len(*requests) != 1 {
			t.Fatalf("%s: %+v %v requests=%d", reply, message, err, len(*requests))
		}
	}
}

func TestCacheControlOnlyForAnthropic(t *testing.T) {
	for model, want := range map[string]bool{"~anthropic/claude-haiku-latest": true, "anthropic/x": true, "deepseek/x": false} {
		c, requests := testClient(t, `200 {"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens_details":{"cached_tokens":5}}}`)
		c.model = model
		_, usage, err := c.Complete(context.Background(), Request{})
		if _, got := (*requests)[0]["cache_control"]; err != nil || got != want || usage.PromptDetails.CachedTokens != 5 {
			t.Errorf("%s: cache_control=%t usage=%+v err=%v", model, got, usage, err)
		}
	}
}

func TestDropSignedReasoning(t *testing.T) {
	for details, dropped := range map[string]bool{
		`[{"type":"reasoning.text","text":"","signature":"s"}]`:                      true,
		`[{"type":"reasoning.encrypted","data":"d","format":"anthropic-claude-v1"}]`: true,
		`[{"type":"reasoning.text","text":"r","signature":null}]`:                    false,
	} {
		m := Message{ReasoningDetails: json.RawMessage(details)}
		if m.DropSignedReasoning(); (m.ReasoningDetails == nil) != dropped {
			t.Errorf("%s: %s", details, m.ReasoningDetails)
		}
	}
}
