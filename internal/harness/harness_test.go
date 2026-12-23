package harness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wafflestudio/dicoco/internal/llm"
)

type script struct {
	replies  []llm.Message
	requests []llm.Request
	tokens   int
}

func (s *script) Complete(_ context.Context, request llm.Request) (llm.Message, llm.Usage, error) {
	s.requests = append(s.requests, request)
	reply := s.replies[min(len(s.requests), len(s.replies))-1]
	reply.ToolCalls = append([]llm.ToolCall(nil), reply.ToolCalls...)
	return reply, llm.Usage{PromptTokens: s.tokens, Cost: 1}, nil
}

func calls(names ...string) llm.Message {
	m := llm.Message{Role: "assistant"}
	for _, name := range names {
		name, arguments, _ := strings.Cut(name, " ")
		m.ToolCalls = append(m.ToolCalls, llm.ToolCall{ID: name, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: arguments}})
	}
	return m
}

func tool(name string, serial, final bool, run func() (Result, error)) Tool {
	return Tool{Tool: llm.Tool{Name: name}, Serial: serial, Final: final,
		Run: func(context.Context, json.RawMessage) (Result, error) { return run() }}
}

func last(s *Session, id string) string {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].ToolCallID == id {
			return s.Messages[i].Content
		}
	}
	return ""
}

func TestRunConcurrentReadsThenSerialWrites(t *testing.T) {
	var order []string
	other := make(chan struct{})
	model := &script{replies: []llm.Message{calls("write", "a", "b", "missing", "broken {", "panics"), calls("end")}}
	l := Loop{Model: model, MaxSteps: 5, Tools: []Tool{
		tool("write", true, false, func() (Result, error) { order = append(order, "write"); return Result{Text: "w"}, nil }),
		// a and b wait for each other, so they only finish when run together.
		tool("a", false, false, func() (Result, error) { other <- struct{}{}; return Result{Text: "a"}, nil }),
		tool("b", false, false, func() (Result, error) { <-other; return Result{}, errors.New("nope") }),
		tool("broken", false, false, func() (Result, error) { t.Error("ran with invalid arguments"); return Result{}, nil }),
		tool("panics", false, false, func() (Result, error) { panic("x") }),
		tool("end", true, true, func() (Result, error) { return Result{Text: "bye", End: true}, nil }),
	}}
	s := &Session{}
	inbox := []string{"first", "second"}
	err := l.Run(context.Background(), s, Hooks{Inbox: func() string { next := inbox[0]; inbox = inbox[1:]; return next }})
	if err != nil || len(order) != 1 || s.Cost != 2 {
		t.Fatalf("%v %v %+v", err, order, s)
	}
	for id, want := range map[string]string{"write": "w", "a": "a", "b": "오류: nope", "missing": "없는 도구", "broken": "JSON", "panics": "내부 오류", "end": "bye"} {
		if got := last(s, id); !strings.Contains(got, want) {
			t.Errorf("%s: %q", id, got)
		}
	}
	if got := model.requests[1].Messages; got[len(got)-1].Content != "second" {
		t.Fatal("input that arrived during a step was not shown before the next model call")
	}
}

func TestRunLimits(t *testing.T) {
	reads := 0
	read := tool("read", false, false, func() (Result, error) { reads++; return Result{Text: "r"}, nil })
	l := Loop{Model: &script{replies: []llm.Message{calls("read")}}, MaxSteps: 3, Tools: []Tool{read}}
	s := &Session{}
	if err := l.Run(context.Background(), s, Hooks{}); !errors.Is(err, ErrLimit) || reads != 3 || last(s, "read") != limitError {
		t.Fatalf("%v reads=%d %q", err, reads, last(s, "read"))
	}
	// Past the time limit, a final tool still works.
	said := false
	l = Loop{Model: &script{replies: []llm.Message{calls("say")}}, MaxSteps: 3, Reserve: time.Hour, Tools: []Tool{
		{Tool: llm.Tool{Name: "say"}, Final: true, Run: func(ctx context.Context, _ json.RawMessage) (Result, error) {
			said = ctx.Err() == nil
			return Result{End: true}, nil
		}}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := l.Run(ctx, &Session{}, Hooks{}); err != nil || !said {
		t.Fatalf("%v said=%v", err, said)
	}
}

func TestElideAndCompact(t *testing.T) {
	model := &script{tokens: 100, replies: []llm.Message{{Role: "assistant", Content: "요약"}}}
	l := Loop{Model: model, MaxSteps: 1, ElideTokens: 10}
	s := &Session{PromptTokens: 11}
	for range keepResults + 1 {
		s.Messages = append(s.Messages, llm.Message{Role: "assistant", ReasoningDetails: json.RawMessage(`[{"signature":"s"}]`)},
			llm.Message{Role: "tool", Content: strings.Repeat("x", 600)})
	}
	if err := l.Run(context.Background(), s, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if s.Messages[1].Content != elided || s.Messages[3].Content == elided {
		t.Fatal("only the oldest result should be elided")
	}
	if s.Messages[0].ReasoningDetails == nil || s.Messages[2].ReasoningDetails != nil {
		t.Fatal("signed reasoning must be dropped exactly after the edited result")
	}
	summary, err := l.Compact(context.Background(), s)
	if err != nil || summary != "요약" || len(s.Messages) != 0 || s.PromptTokens != 0 || !model.requests[1].NoToolCalls {
		t.Fatalf("%q %v %+v", summary, err, s)
	}
}
