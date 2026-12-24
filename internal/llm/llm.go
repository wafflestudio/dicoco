// Package llm calls OpenRouter's chat completions API with tool calling.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultURL = "https://openrouter.ai/api/v1"
	// OpenRouter tells apps apart by URL, which need not resolve, and shows
	// the title in the account's usage.
	appURL   = "https://dicoco.wafflestudio.com"
	appTitle = "dicoco"
)

// Message is one chat message in OpenRouter's wire format.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Reasoning must be replayed unchanged so a reasoning model can continue
	// its own thinking between tool calls.
	Reasoning        string          `json:"reasoning,omitempty"`
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool describes a callable function; Parameters is a JSON schema.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

type Request struct {
	Messages []Message
	Tools    []Tool
	// NoToolCalls keeps the tool list (history refers to it) but forbids calls.
	NoToolCalls bool
	// SessionID keeps a conversation on one provider so its prompt cache is reused.
	SessionID string
}

type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
	PromptDetails    struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// DropSignedReasoning removes reasoning that its provider only accepts after
// the exact history it was written for. Call it for messages that follow an
// edited one. Unsigned reasoning is kept, since some models require it back.
func (m *Message) DropSignedReasoning() {
	var details []struct {
		Format    string `json:"format"`
		Signature string `json:"signature"`
	}
	if json.Unmarshal(m.ReasoningDetails, &details) != nil {
		return
	}
	for _, detail := range details {
		if detail.Signature != "" || strings.HasPrefix(detail.Format, "anthropic") {
			m.ReasoningDetails = nil
			return
		}
	}
}

type Client struct {
	url, key, model string
	http            *http.Client
	backoff         time.Duration
}

func New(key, model string) *Client {
	return &Client{url: defaultURL, key: key, model: model, backoff: time.Second, http: &http.Client{Timeout: 3 * time.Minute}}
}

type apiError struct {
	Status     int
	Message    string
	retryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("OpenRouter status=%d message=%q", e.Status, e.Message)
}

func (e *apiError) retryable() bool {
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// Complete returns one complete assistant message. Truncated and failed
// generations are errors, never partial answers.
func (c *Client) Complete(ctx context.Context, request Request) (Message, Usage, error) {
	body := map[string]any{"model": c.model, "messages": request.Messages, "max_completion_tokens": 16000}
	if strings.HasPrefix(strings.TrimPrefix(c.model, "~"), "anthropic/") {
		// Unlike most providers, Anthropic caches prompts only on request.
		body["cache_control"] = map[string]string{"type": "ephemeral"}
	}
	if request.SessionID != "" {
		body["session_id"] = request.SessionID
	}
	if len(request.Tools) > 0 {
		tools := make([]map[string]any, 0, len(request.Tools))
		for _, tool := range request.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": tool.Name, "description": tool.Description, "parameters": tool.Parameters}})
		}
		body["tools"] = tools
		if request.NoToolCalls {
			body["tool_choice"] = "none"
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return Message{}, Usage{}, err
	}
	for attempt := 0; ; attempt++ {
		message, usage, err := c.complete(ctx, data)
		if err == nil || ctx.Err() != nil || attempt == 2 {
			return message, usage, err
		}
		delay := c.backoff * time.Duration(1+2*attempt)
		var failure *apiError
		if errors.As(err, &failure) {
			if !failure.retryable() {
				return Message{}, Usage{}, err
			}
			delay = max(delay, min(failure.retryAfter, 20*time.Second))
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Message{}, Usage{}, ctx.Err()
		case <-timer.C:
		}
	}
}

type wireError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

func (e *wireError) toError(status int, header http.Header) *apiError {
	if code, err := strconv.Atoi(strings.Trim(string(e.Code), `"`)); err == nil && code >= 400 {
		status = code
	}
	if status < 400 {
		status = http.StatusBadGateway // The provider failed inside an HTTP 200.
	}
	message := []rune(e.Message)
	if len(message) > 500 {
		message = message[:500]
	}
	seconds, _ := strconv.Atoi(header.Get("Retry-After"))
	return &apiError{Status: status, Message: string(message), retryAfter: time.Duration(seconds) * time.Second}
}

func (c *Client) complete(ctx context.Context, data []byte) (Message, Usage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return Message{}, Usage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", appURL)
	req.Header.Set("X-OpenRouter-Title", appTitle)
	// Read only when a request creates the app; keeps it out of public rankings.
	req.Header.Set("X-OpenRouter-App-Visibility", "hidden")
	resp, err := c.http.Do(req)
	if err != nil {
		return Message{}, Usage{}, fmt.Errorf("OpenRouter request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return Message{}, Usage{}, fmt.Errorf("OpenRouter response: %w", err)
	}
	var response struct {
		Error   *wireError `json:"error"`
		Usage   Usage      `json:"usage"`
		Choices []struct {
			FinishReason string     `json:"finish_reason"`
			Error        *wireError `json:"error"`
			Message      Message    `json:"message"`
		} `json:"choices"`
	}
	decodeErr := json.Unmarshal(raw, &response)
	if response.Error != nil {
		return Message{}, Usage{}, response.Error.toError(resp.StatusCode, resp.Header)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Message{}, Usage{}, (&wireError{Message: "no error detail"}).toError(resp.StatusCode, resp.Header)
	}
	if decodeErr != nil {
		return Message{}, Usage{}, fmt.Errorf("OpenRouter response: %w", decodeErr)
	}
	if len(response.Choices) == 0 {
		return Message{}, Usage{}, &apiError{Status: http.StatusBadGateway, Message: "no choices"}
	}
	choice := response.Choices[0]
	if choice.Error != nil {
		return Message{}, Usage{}, choice.Error.toError(resp.StatusCode, resp.Header)
	}
	switch choice.FinishReason {
	case "error":
		return Message{}, Usage{}, &apiError{Status: http.StatusBadGateway, Message: "generation failed"}
	case "length", "content_filter":
		return Message{}, Usage{}, &apiError{Status: http.StatusUnprocessableEntity, Message: "generation stopped: " + choice.FinishReason}
	}
	message := choice.Message
	message.Role = "assistant"
	if len(message.ReasoningDetails) > 0 && string(message.ReasoningDetails) != "null" {
		message.Reasoning = "" // The details already contain it.
	} else {
		message.ReasoningDetails = nil
	}
	for i := range message.ToolCalls {
		message.ToolCalls[i].Type = "function"
	}
	return message, response.Usage, nil
}
