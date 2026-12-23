// Package harness runs a model in a loop with tools until it finishes.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/wafflestudio/dicoco/internal/llm"
)

// ErrLimit means the model used up its steps or time without finishing.
var ErrLimit = errors.New("agent reached its step or time limit")

type Completer interface {
	Complete(context.Context, llm.Request) (llm.Message, llm.Usage, error)
}

type Result struct {
	Text string
	// End finishes the turn after this step.
	End bool
}

type Tool struct {
	llm.Tool
	// Serial tools change something and run one at a time, in call order.
	// Other tools in the same step run concurrently.
	Serial bool
	// Final tools stay available after the step or time limit is reached.
	Final bool
	Run   func(context.Context, json.RawMessage) (Result, error)
}

// Session is a conversation that continues across turns. It always holds
// complete steps: every tool call is followed by its result. System and
// Messages should only grow while the session holds replies: an edit loses the
// prompt cache, and signed reasoning after it is rejected.
type Session struct {
	ID       string
	System   string
	Messages []llm.Message
	// PromptTokens is the size of the last request, and CachedTokens the part
	// of it that was read from the provider's prompt cache.
	PromptTokens int
	CachedTokens int
	Cost         float64
}

type Loop struct {
	Model    Completer
	Tools    []Tool
	MaxSteps int
	// Reserve is the time kept before the context deadline for a last answer.
	Reserve time.Duration
	// ElideTokens drops old tool results inside a turn beyond this prompt size.
	ElideTokens int
}

// Hooks connect a running turn to its caller. All fields are optional.
type Hooks struct {
	// Inbox returns input that arrived since the last model call, or "".
	Inbox func() string
	// OnTools is called with the tool names of a step before they run.
	OnTools func([]string)
	// Idle is called when the model stops without a tool call. A non-empty
	// return value is sent back as input; an empty one ends the turn.
	Idle func(text string) string
}

const (
	limitNote  = "[시스템] 조사 한도에 도달했습니다. 더 조회하지 말고 지금까지 확인한 내용으로 마무리하세요. 확인하지 못한 부분은 그렇게 밝히세요."
	limitError = "오류: 조사 한도에 도달해 실행하지 않았습니다. 지금까지 확인한 내용으로 마무리하세요."
	elided     = "[오래된 조회 결과는 생략했습니다. 필요하면 다시 조회하세요.]"
	// graceSteps is how many model calls remain after the limit note.
	graceSteps = 2
	// keepResults is how many recent tool results are never elided.
	keepResults = 6
)

// Run continues the session until a tool ends the turn, the model goes idle,
// or a limit is hit. The caller appends the first input or supplies it by Inbox.
func (l *Loop) Run(ctx context.Context, s *Session, hooks Hooks) error {
	definitions := make([]llm.Tool, 0, len(l.Tools))
	for _, tool := range l.Tools {
		definitions = append(definitions, tool.Tool)
	}
	toolCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		toolCtx, cancel = context.WithDeadline(ctx, deadline.Add(-l.Reserve))
		defer cancel()
	}
	limited, grace := false, graceSteps
	for step := 0; ; step++ {
		if hooks.Inbox != nil {
			if input := hooks.Inbox(); input != "" {
				s.Messages = append(s.Messages, llm.Message{Role: "user", Content: input})
			}
		}
		if !limited && (step >= l.MaxSteps || toolCtx.Err() != nil) {
			limited = true
			s.Messages = append(s.Messages, llm.Message{Role: "user", Content: limitNote})
		}
		if limited {
			if grace == 0 {
				return ErrLimit
			}
			grace--
		}
		if l.ElideTokens > 0 && s.PromptTokens > l.ElideTokens {
			s.elide()
		}
		messages := append([]llm.Message{{Role: "system", Content: s.System}}, s.Messages...)
		reply, usage, err := l.Model.Complete(ctx, llm.Request{Messages: messages, Tools: definitions, SessionID: s.ID})
		if err != nil {
			return err
		}
		s.PromptTokens, s.CachedTokens = usage.PromptTokens, usage.PromptDetails.CachedTokens
		s.Cost += usage.Cost
		if len(reply.ToolCalls) == 0 {
			if reply.Content != "" { // Some providers reject empty messages.
				s.Messages = append(s.Messages, reply)
			}
			note := ""
			if hooks.Idle != nil {
				note = hooks.Idle(reply.Content)
			}
			if note == "" {
				return nil
			}
			s.Messages = append(s.Messages, llm.Message{Role: "user", Content: note})
			continue
		}
		results, end := l.runTools(ctx, toolCtx, &reply, limited, hooks.OnTools)
		s.Messages = append(append(s.Messages, reply), results...)
		if end {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (l *Loop) runTools(ctx, toolCtx context.Context, reply *llm.Message, limited bool, onTools func([]string)) ([]llm.Message, bool) {
	calls := reply.ToolCalls
	results := make([]llm.Message, len(calls))
	ends := make([]bool, len(calls))
	names := make([]string, len(calls))
	tools := make([]*Tool, len(calls))
	for i := range calls {
		names[i] = calls[i].Function.Name
		for j := range l.Tools {
			if l.Tools[j].Name == names[i] {
				tools[i] = &l.Tools[j]
			}
		}
	}
	if onTools != nil {
		onTools(names)
	}
	run := func(i int) {
		text := ""
		arguments := json.RawMessage(calls[i].Function.Arguments)
		if len(arguments) == 0 {
			arguments = json.RawMessage("{}")
			calls[i].Function.Arguments = "{}"
		}
		switch tool := tools[i]; {
		case tool == nil:
			text = "오류: 없는 도구입니다: " + names[i]
		case !json.Valid(arguments):
			// Some providers reject a history with malformed arguments.
			calls[i].Function.Arguments = "{}"
			text = "오류: 인자가 올바른 JSON이 아닙니다."
		case limited && !tool.Final:
			text = limitError
		default:
			callCtx := toolCtx
			if tool.Final {
				callCtx = ctx
			}
			result, err := call(callCtx, tool, arguments)
			text, ends[i] = result.Text, result.End && err == nil
			if err != nil {
				text = "오류: " + err.Error()
			}
		}
		if text == "" {
			text = "(결과 없음)"
		}
		results[i] = llm.Message{Role: "tool", ToolCallID: calls[i].ID, Content: text}
	}
	var wait sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i := range calls {
		if tools[i] != nil && tools[i].Serial {
			continue
		}
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			run(i)
		})
	}
	wait.Wait()
	end := false
	for i := range calls {
		if tools[i] != nil && tools[i].Serial {
			run(i)
		}
		end = end || ends[i]
	}
	return results, end
}

// call turns a tool panic into an error so one bad input cannot stop the bot.
func call(ctx context.Context, tool *Tool, arguments json.RawMessage) (result Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[harness] tool %s panic: %v", tool.Name, r)
			result, err = Result{}, fmt.Errorf("도구 내부 오류")
		}
	}()
	return tool.Run(ctx, arguments)
}

func (s *Session) elide() {
	kept, first := 0, len(s.Messages)
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role != "tool" {
			continue
		}
		if kept++; kept > keepResults && len(s.Messages[i].Content) > 500 {
			s.Messages[i].Content = elided
			first = i
		}
	}
	for i := first; i < len(s.Messages); i++ {
		s.Messages[i].DropSignedReasoning()
	}
}

const summaryRequest = "[시스템] 대화가 길어져 여기까지를 요약으로 바꿉니다. 이후 대화를 이어 가는 데 필요한 내용만 한국어로 정리하세요: 오간 논의와 결정, 누가 무엇을 맡았는지, 아직 답하지 않은 질문, 조사해서 확인한 사실과 그 링크, 내가 한 말. 요약 본문만 쓰세요."

// Compact replaces the history with a summary written by the model.
func (l *Loop) Compact(ctx context.Context, s *Session) (string, error) {
	definitions := make([]llm.Tool, 0, len(l.Tools))
	for _, tool := range l.Tools {
		definitions = append(definitions, tool.Tool)
	}
	messages := append([]llm.Message{{Role: "system", Content: s.System}}, s.Messages...)
	messages = append(messages, llm.Message{Role: "user", Content: summaryRequest})
	reply, usage, err := l.Model.Complete(ctx, llm.Request{Messages: messages, Tools: definitions, NoToolCalls: true, SessionID: s.ID})
	if err != nil {
		return "", err
	}
	s.Cost += usage.Cost
	if reply.Content == "" || len(reply.ToolCalls) > 0 {
		return "", errors.New("model returned no summary")
	}
	s.Messages, s.PromptTokens = nil, 0
	return reply.Content, nil
}
