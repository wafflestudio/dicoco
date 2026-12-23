package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/harness"
	"github.com/wafflestudio/dicoco/internal/llm"
)

// define builds a tool whose arguments decode into A. properties is the body
// of the JSON schema's "properties" object.
func define[A any](name, description, properties, required string, run func(context.Context, A) (string, error)) harness.Tool {
	return harness.Tool{
		Tool: llm.Tool{Name: name, Description: description,
			Parameters: json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":[` + required + `],"additionalProperties":false}`)},
		Run: func(ctx context.Context, raw json.RawMessage) (harness.Result, error) {
			var arguments A
			if err := json.Unmarshal(raw, &arguments); err != nil {
				return harness.Result{}, fmt.Errorf("인자 형식이 맞지 않습니다: %w", err)
			}
			text, err := run(ctx, arguments)
			return harness.Result{Text: text}, err
		},
	}
}

func serial(tool harness.Tool) harness.Tool {
	tool.Serial = true
	return tool
}

// slow reports tools that take long enough to show a typing indicator.
func slow(name string) bool {
	switch name {
	case "say", "react", "pass", "remember", "forget":
		return false
	}
	return true
}

func (t *turn) tools() []harness.Tool {
	tools := []harness.Tool{t.say(), t.react(), t.pass()}
	if t.h.Notion != nil {
		tools = append(tools, t.h.notionTools()...)
	}
	tools = append(tools, t.discordRead(), t.remember(), t.forget())
	if t.h.Code != nil {
		tools = append(tools, t.askCode())
	}
	return tools
}

func (t *turn) say() harness.Tool {
	type arguments struct {
		Text    string `json:"text"`
		ReplyTo string `json:"reply_to"`
		Done    *bool  `json:"done"`
	}
	tool := define[arguments]("say", "Post a message to the channel. Ends your turn unless done is false.",
		`"text":{"type":"string","description":"Message in Discord Markdown"},
		"reply_to":{"type":"string","description":"ID of the message this answers. Omit when it is obvious."},
		"done":{"type":"boolean","description":"false to keep working after this message, such as after a short 찾아볼게요. Default true."}`, `"text"`, nil)
	tool.Serial, tool.Final = true, true
	tool.Run = func(ctx context.Context, raw json.RawMessage) (harness.Result, error) {
		var a arguments
		if err := json.Unmarshal(raw, &a); err != nil {
			return harness.Result{}, fmt.Errorf("인자 형식이 맞지 않습니다: %w", err)
		}
		if strings.TrimSpace(a.Text) == "" {
			return harness.Result{}, errors.New("보낼 내용이 없습니다. 말하지 않으려면 pass를 호출하세요")
		}
		t.h.mu.Lock()
		arrived := t.r.pending()
		t.h.mu.Unlock()
		// The answer may be outdated; let the model look once, not forever.
		if arrived && !t.reviewed {
			t.reviewed = true
			return harness.Result{Text: "아직 보내지 않았습니다. 그 사이 새 메시지가 왔습니다. 이어서 보이는 메시지를 확인하고, 그대로 또는 고쳐서 say를 다시 호출하거나, 필요 없어졌으면 pass 하세요."}, nil
		}
		replyTo := strings.TrimPrefix(a.ReplyTo, "#")
		if _, err := strconv.ParseUint(replyTo, 10, 64); err != nil {
			replyTo = ""
		}
		t.stopTyping()
		if _, err := t.h.send(ctx, t.r, a.Text, replyTo); err != nil {
			return harness.Result{}, err
		}
		t.spoke = true
		return harness.Result{Text: "보냈습니다.", End: a.Done == nil || *a.Done}, nil
	}
	return tool
}

func (t *turn) react() harness.Tool {
	tool := serial(define("react", "Add an emoji reaction to a message instead of writing.",
		`"message_id":{"type":"string"},"emoji":{"type":"string","description":"One Unicode emoji"}`, `"message_id","emoji"`,
		func(ctx context.Context, a struct {
			MessageID string `json:"message_id"`
			Emoji     string `json:"emoji"`
		}) (string, error) {
			err := t.h.discord.MessageReactionAdd(t.r.id, strings.TrimPrefix(a.MessageID, "#"), strings.TrimSpace(a.Emoji), discordgo.WithContext(ctx))
			if err != nil {
				return "", fmt.Errorf("리액션 실패: %w", err)
			}
			return "리액션을 달았습니다.", nil
		}))
	tool.Final = true
	return tool
}

func (t *turn) pass() harness.Tool {
	tool := define[struct{}]("pass", "End your turn without posting anything.",
		`"reason":{"type":"string","description":"A few words, for the log only"}`, "", nil)
	tool.Serial, tool.Final = true, true
	tool.Run = func(_ context.Context, raw json.RawMessage) (harness.Result, error) {
		if t.called && !t.spoke && !t.refused {
			t.refused = true
			return harness.Result{}, errors.New("나를 직접 부른 메시지가 있어 답해야 합니다. 못 찾았으면 어디까지 봤는지 say로 알려 주세요")
		}
		return harness.Result{Text: "말하지 않았습니다.", End: true}, nil
	}
	return tool
}

var discordLink = regexp.MustCompile(`discord(?:app)?\.com/channels/(\d+)/(\d+)(?:/(\d+))?`)

func (t *turn) discordRead() harness.Tool {
	return define("discord_read", "Read messages of a Discord channel or thread of this server, oldest first. Without a link it reads this conversation's earlier messages.",
		`"link":{"type":"string","description":"Discord channel, thread or message link, or a channel ID"},
		"before":{"type":"string","description":"Only messages before this message ID, to page backwards"},
		"limit":{"type":"integer","description":"1-100, default 50"}`, "",
		func(ctx context.Context, a struct {
			Link   string `json:"link"`
			Before string `json:"before"`
			Limit  int    `json:"limit"`
		}) (string, error) {
			channelID, around := t.r.id, ""
			if link := strings.TrimSpace(a.Link); link != "" {
				channelID = link
				if m := discordLink.FindStringSubmatch(link); m != nil {
					channelID, around = m[2], m[3]
				} else if _, err := strconv.ParseUint(link, 10, 64); err != nil {
					return "", errors.New("Discord 링크나 채널 ID가 아닙니다")
				}
			}
			channel, err := t.h.discord.Channel(channelID, discordgo.WithContext(ctx))
			if err != nil {
				return "", fmt.Errorf("채널을 열 수 없습니다(권한이 없거나 삭제됨): %w", err)
			}
			if channel.GuildID != t.r.guildID {
				return "", errors.New("이 서버의 채널이 아닙니다")
			}
			limit := 50
			if a.Limit > 0 {
				limit = min(a.Limit, 100)
			}
			before := strings.TrimPrefix(a.Before, "#")
			if before != "" {
				around = ""
			}
			messages, err := t.h.discord.ChannelMessages(channelID, limit, before, "", around, discordgo.WithContext(ctx))
			if err != nil {
				return "", fmt.Errorf("메시지를 읽지 못했습니다: %w", err)
			}
			if len(messages) == 0 {
				return "#" + channel.Name + ": 메시지가 없습니다.", nil
			}
			var s strings.Builder
			fmt.Fprintf(&s, "#%s, 메시지 %d개. 더 이전은 before=%s\n", channel.Name, len(messages), messages[len(messages)-1].ID)
			for i := len(messages) - 1; i >= 0; i-- {
				if m := messages[i]; m != nil && m.Author != nil {
					s.WriteString(renderMessage(m, t.r.botID))
					if m.Thread != nil {
						fmt.Fprintf(&s, " [스레드: https://discord.com/channels/%s/%s]", t.r.guildID, m.Thread.ID)
					}
					s.WriteString("\n")
				}
			}
			return s.String(), nil
		})
}

func (t *turn) remember() harness.Tool {
	return serial(define("remember", "Save one short fact for future conversations: where something is in Notion, who is in charge, a decision, how people want you to behave. Not for things that expire within days.",
		`"text":{"type":"string","description":"One self-contained sentence in Korean, with a link if there is one"}`, `"text"`,
		func(ctx context.Context, a struct {
			Text string `json:"text"`
		}) (string, error) {
			id, err := t.h.memory.add(ctx, a.Text, false)
			if err != nil {
				return "", err
			}
			if t.h.forgetful {
				return fmt.Sprintf("%d번으로 기억했습니다. 저장소가 연결되지 않아 봇이 재시작하면 사라집니다. 기억해 달라는 요청이었다면 이 점도 알리세요.", id), nil
			}
			return fmt.Sprintf("%d번으로 기억했습니다.", id), nil
		}))
}

func (t *turn) forget() harness.Tool {
	return serial(define("forget", "Delete a saved memory that is wrong, outdated or unwanted.",
		`"id":{"type":"integer"}`, `"id"`,
		func(ctx context.Context, a struct {
			ID int `json:"id"`
		}) (string, error) {
			if err := t.h.memory.remove(ctx, a.ID); err != nil {
				return "", err
			}
			return "지웠습니다.", nil
		}))
}

func (t *turn) askCode() harness.Tool {
	return serial(define("ask_code_agent", "Ask the code agent about Wafflestudio GitHub repositories, pull requests or commits. It investigates on its own and returns an answer; this can take minutes.",
		`"request":{"type":"string","description":"Self-contained question or task, with repository names and links"},
		"publish":{"type":"boolean","description":"true only when a person who called you asked to post a PR comment, review or approval"}`, `"request"`,
		func(ctx context.Context, a struct {
			Request string `json:"request"`
			Publish bool   `json:"publish"`
		}) (string, error) {
			if a.Publish && !t.called {
				return "", errors.New("GitHub 게시는 나를 직접 불러 요청했을 때만 할 수 있습니다")
			}
			create := t.h.Code.CreateReadOnly
			if a.Publish {
				create = t.h.Code.Create
			}
			sessionID, err := create(ctx, "Ops agent request")
			if err != nil {
				return "", fmt.Errorf("코드 에이전트를 시작하지 못했습니다: %w", err)
			}
			answer, err := t.h.Code.Ask(ctx, sessionID, fmt.Sprintf("ops_%d", time.Now().UnixNano()), a.Request)
			if err != nil {
				stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if stopErr := t.h.Code.Interrupt(stop, sessionID); stopErr != nil {
					log.Printf("[opsagent] interrupt code agent: %v", stopErr)
				}
				return "", fmt.Errorf("코드 에이전트가 답하지 못했습니다: %w", err)
			}
			return clip(answer, 12000), nil
		}))
}
