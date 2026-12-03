package agent

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

type Engine interface {
	Create(context.Context, string) (string, error)
	Ask(context.Context, string, string, string) (string, error)
	Interrupt(context.Context, string) error
}

type discordAPI interface {
	Channel(string, ...discordgo.RequestOption) (*discordgo.Channel, error)
	ChannelMessage(string, string, ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelMessages(string, int, string, string, string, ...discordgo.RequestOption) ([]*discordgo.Message, error)
	MessageReactionAdd(string, string, string, ...discordgo.RequestOption) error
	ChannelTyping(string, ...discordgo.RequestOption) error
	ChannelMessageSendComplex(string, *discordgo.MessageSend, ...discordgo.RequestOption) (*discordgo.Message, error)
}

type Conversation struct {
	GuildID          string `json:"guild_id"`
	SessionID        string `json:"session_id"`
	ContextMessageID string
	// LastActive is when a request was last admitted or answered.
	LastActive time.Time `json:"last_active"`
	Location   Location  `json:"location"`
}

// Location names the server channel and thread where the agent was invoked. Names are a snapshot from the
// first request in a conversation; a later rename does not update them.
type Location struct {
	Kind    string `json:"kind"`
	Channel string `json:"channel,omitempty"`
	Thread  string `json:"thread,omitempty"`
}

type Request struct {
	ID         string   `json:"id"`
	ThreadID   string   `json:"thread_id"`
	AuthorID   string   `json:"author_id"`
	AuthorName string   `json:"author_name"`
	Text       string   `json:"text"`
	Context    string   `json:"context"`
	Location   Location `json:"location"`
	Reset      bool     `json:"reset,omitempty"`
	// Review is the PR URL of an automatic review; such requests have no Discord thread.
	Review string `json:"review,omitempty"`
	Status string `json:"status"`
}

type state struct {
	Threads  map[string]Conversation `json:"threads"`
	Requests []Request               `json:"requests"`
}

type Handler struct {
	mu          sync.Mutex
	engine      Engine
	discord     discordAPI
	state       state
	wake        chan struct{}
	timeout     time.Duration
	now         func() time.Time
	unavailable bool
	// reviewedAt records when each PR URL was last queued for automatic review.
	reviewedAt map[string]time.Time
	// model is the configured model ID shown in automatic review footers.
	model string
}

func New(engine Engine) *Handler {
	h := &Handler{engine: engine, wake: make(chan struct{}, 1), timeout: 10 * time.Minute, now: time.Now}
	h.state.Threads = make(map[string]Conversation)
	h.reviewedAt = make(map[string]time.Time)
	return h
}

func (h *Handler) Register(s *discordgo.Session) {
	h.discord = s
	s.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		if s.State == nil || s.State.User == nil {
			return
		}
		h.handle(s, s.State.User.ID, m)
	})
}

func (h *Handler) handle(s discordAPI, botID string, m *discordgo.MessageCreate) {
	if m == nil || m.Message == nil || m.Author == nil || m.Author.Bot || m.WebhookID != "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	conversation, followup := h.state.Threads[m.ChannelID]
	// A channel hosts unrelated topics over time, so a quiet channel starts a
	// fresh session instead of making people remember /new. Threads keep theirs.
	if followup && conversation.Location.Kind == "channel" && h.now().Sub(conversation.LastActive) > channelIdleReset {
		delete(h.state.Threads, m.ChannelID)
		conversation, followup = Conversation{}, false
	}
	isThread := followup
	var parentID string
	var location Location
	mentioned := false
	for _, user := range m.Mentions {
		if user != nil && user.ID == botID {
			mentioned = true
			break
		}
	}
	if !mentioned {
		return
	}
	if m.GuildID == "" {
		// The agent is server-only. Replies can mention the bot implicitly, so
		// only an explicit tag gets a notice; other DMs go to the DM receipt handler.
		if strings.Contains(m.Content, "<@"+botID+">") || strings.Contains(m.Content, "<@!"+botID+">") {
			h.send(s, m.ChannelID, dmNotice)
		}
		return
	}
	if followup {
		if conversation.GuildID != m.GuildID {
			return
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		channel, err := s.Channel(m.ChannelID, discordgo.WithContext(ctx))
		if err != nil {
			cancel()
			log.Printf("[agent] inspect channel for request %s: %v", m.ID, err)
			return
		}
		if channel.GuildID != m.GuildID {
			cancel()
			return
		}
		isThread = channel.IsThread()
		parentID = channel.ParentID
		location = Location{Kind: "channel", Channel: channel.Name}
		if isThread {
			location = Location{Kind: "thread", Thread: channel.Name}
			parent, err := s.Channel(parentID, discordgo.WithContext(ctx))
			if err != nil {
				log.Printf("[agent] inspect parent channel for request %s: %v", m.ID, err)
			} else if parent != nil {
				location.Channel = parent.Name
			}
		}
		cancel()
	}
	for _, r := range h.state.Requests {
		if r.ID == m.ID {
			return
		}
	}
	if h.unavailable {
		h.send(s, m.ChannelID, "에이전트 대기열이 중단된 상태예요. 봇 로그를 확인하고 재시작해 주세요.")
		return
	}
	pending := 0
	for _, r := range h.state.Requests {
		if r.Status == "queued" || r.Status == "running" {
			pending++
		}
	}
	if pending >= 32 {
		h.send(s, m.ChannelID, "대기 요청이 가득 찼어요. 잠시 후 다시 요청해 주세요.")
		return
	}
	text := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(m.Content, "<@"+botID+">", ""), "<@!"+botID+">", ""))
	// Requests are answered where they were made. Outside threads, the
	// conversation is keyed by the channel itself (text, voice, or stage chat).
	inChannel := (followup && conversation.Location.Kind == "channel") || (!followup && !isThread)
	threadID := m.ChannelID
	var priorContext string
	if text != "/new" {
		limit := channelContextLimit
		if !inChannel {
			limit = threadContextLimit
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		messages, err := s.ChannelMessages(m.ChannelID, limit, m.ID, "", "", discordgo.WithContext(ctx))
		if err != nil {
			cancel()
			log.Printf("[agent] read conversation context for request %s: %v", m.ID, err)
			h.send(s, m.ChannelID, "오류가 발생해 앞선 대화를 확인하지 못했어요. 잠시 후 다시 요청해 주세요.")
			return
		}
		// Message-created threads share their ID with the parent message. That
		// original post may contain the PR link and is not always in thread history.
		if isThread && !followup {
			root, rootErr := s.ChannelMessage(parentID, m.ChannelID, discordgo.WithContext(ctx))
			if rootErr == nil && root != nil && root.Content != "" {
				messages = appendMissing(messages, root)
			}
		}
		cancel()
		if followup {
			var recent []*discordgo.Message
			for _, prior := range messages {
				if prior == nil || prior.Author == nil || prior.Author.ID == botID {
					continue
				}
				if snowflakeAfter(prior.ID, conversation.ContextMessageID) {
					recent = append(recent, prior)
				}
			}
			messages = recent
		}
		// A reply names the message it is about, even when it is outside the window.
		if m.ReferencedMessage != nil && m.ReferencedMessage.Content != "" {
			messages = appendMissing(messages, m.ReferencedMessage)
		}
		priorContext = threadContext(messages)
	}
	if text == "" {
		if priorContext == "" {
			h.send(s, m.ChannelID, "조사할 내용을 멘션 뒤에 적어 주세요. 지금은 텍스트 요청을 받습니다.")
			return
		}
		text = mentionOnlyRequest
	}
	if !followup {
		conversation = Conversation{GuildID: m.GuildID, Location: location}
	}
	conversation.ContextMessageID = m.ID
	conversation.LastActive = h.now()
	h.state.Threads[threadID] = conversation
	h.state.Requests = append(h.state.Requests, Request{ID: m.ID, ThreadID: threadID, AuthorID: m.Author.ID, AuthorName: m.Author.Username, Text: text, Context: priorContext, Location: conversation.Location, Reset: text == "/new", Status: "queued"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := s.MessageReactionAdd(m.ChannelID, m.ID, "✅", discordgo.WithContext(ctx)); err != nil {
		log.Printf("[agent] acknowledge request %s: %v", m.ID, err)
	}
	cancel()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// Run is the only worker, so analyses never overlap, including across threads.
func (h *Handler) Run(ctx context.Context) {
	s := h.discord
	defer func() { h.mu.Lock(); h.unavailable = true; h.mu.Unlock() }()
	for {
		if ctx.Err() != nil {
			return
		}
		r, ok := h.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-h.wake:
				continue
			}
		}
		if !h.process(ctx, s, r) {
			return
		}
	}
}

// next prefers mention requests so automatic reviews never delay people.
func (h *Handler) next() (Request, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, review := range []bool{false, true} {
		for i := range h.state.Requests {
			if h.state.Requests[i].Status != "queued" || (h.state.Requests[i].Review != "") != review {
				continue
			}
			h.state.Requests[i].Status = "running"
			return h.state.Requests[i], true
		}
	}
	return Request{}, false
}

func (h *Handler) process(ctx context.Context, s discordAPI, r Request) bool {
	if r.Review != "" {
		return h.processReview(ctx, r)
	}
	// Measure idleness from the answer, not the question, so a long analysis
	// does not expire its own conversation.
	defer h.touch(r.ThreadID)
	if r.Reset {
		h.mu.Lock()
		conversation := h.state.Threads[r.ThreadID]
		conversation.SessionID = ""
		// Keep the cursor, including any later requests already admitted after
		// /new. They must not import history from before this reset boundary.
		h.state.Threads[r.ThreadID] = conversation
		h.mu.Unlock()
		if err := h.reply(s, r.ThreadID, r.ID, "새 대화를 시작했어요."); err != nil {
			h.setStatus(r.ID, "delivery_failed")
		} else {
			h.setStatus(r.ID, "completed")
		}
		return true
	}
	workCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	stopTyping := startTyping(workCtx, s, r.ThreadID)
	defer stopTyping()
	h.mu.Lock()
	conversation := h.state.Threads[r.ThreadID]
	h.mu.Unlock()
	sessionID := conversation.SessionID
	var err error
	if sessionID == "" {
		sessionID, err = h.engine.Create(workCtx, "Discord "+r.ThreadID)
		if err == nil {
			h.mu.Lock()
			// Preserve the context cursor advanced by requests queued while Create ran.
			current := h.state.Threads[r.ThreadID]
			current.SessionID = sessionID
			h.state.Threads[r.ThreadID] = current
			h.mu.Unlock()
		}
	}
	var answer string
	if err == nil {
		author, _ := json.Marshal(map[string]string{"id": r.AuthorID, "name": r.AuthorName})
		location, _ := json.Marshal(r.Location)
		answer, err = h.engine.Ask(workCtx, sessionID, r.ID, r.Context+"현재 요청의 Discord 위치: "+string(location)+"\n현재 요청의 Discord 작성자: "+string(author)+"\n\n"+r.Text)
	}
	stopTyping()
	if err != nil {
		log.Printf("[agent] request %s failed: %v", r.ID, err)
		// A disconnected HTTP client does not stop server-side execution.
		if sessionID != "" {
			stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			stopErr := h.engine.Interrupt(stopCtx, sessionID)
			stop()
			if stopErr != nil {
				log.Printf("[agent] interrupt failed: %v", stopErr)
				h.reply(s, r.ThreadID, r.ID, "분석에 실패했고 OpenCode 작업의 중단 여부도 확인하지 못했어요. 추가 실행을 멈춥니다. 연결 확인 후 봇을 재시작해 주세요.")
				return false
			}
		}
		h.reply(s, r.ThreadID, r.ID, "오류가 발생해 분석을 완료하지 못했어요. 잠시 후 다시 요청해 주세요.")
		h.setStatus(r.ID, "failed")
		return ctx.Err() == nil
	}
	if err := h.reply(s, r.ThreadID, r.ID, answer); err != nil {
		log.Printf("[agent] deliver request %s: %v", r.ID, err)
		h.setStatus(r.ID, "delivery_failed")
		return true
	}
	h.setStatus(r.ID, "completed")
	return true
}

// Discord typing expires, so refresh it while the engine is working. Stop and
// join before sending a reply so a late refresh cannot appear after the answer.
func startTyping(ctx context.Context, s discordAPI, channelID string) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(7 * time.Second)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			requestCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			err := s.ChannelTyping(channelID, discordgo.WithContext(requestCtx))
			stop()
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("[agent] typing indicator in channel %s: %v", channelID, err)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// Discord snowflakes are unsigned decimal strings. Compare without float loss.
func snowflakeAfter(id, previous string) bool {
	if id == "" {
		return false
	}
	if len(id) != len(previous) {
		return len(id) > len(previous)
	}
	return id > previous
}

func (h *Handler) touch(threadID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if conversation, ok := h.state.Threads[threadID]; ok {
		conversation.LastActive = h.now()
		h.state.Threads[threadID] = conversation
	}
}

func (h *Handler) setStatus(id, status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.state.Requests {
		if h.state.Requests[i].ID == id {
			h.state.Requests[i].Status = status
			h.state.Requests[i].Text = ""
			h.state.Requests[i].Context = ""
			break
		}
	}
	// Keep a bounded recent-event deduplication window without retaining all prompts.
	for len(h.state.Requests) > 256 {
		index := -1
		for i, r := range h.state.Requests {
			if r.Status != "running" && r.Status != "queued" {
				index = i
				break
			}
		}
		if index < 0 {
			break
		}
		h.state.Requests = append(h.state.Requests[:index], h.state.Requests[index+1:]...)
	}
}

func threadContext(messages []*discordgo.Message) string {
	type entry struct {
		AuthorID string `json:"author_id"`
		Name     string `json:"name"`
		Text     string `json:"text"`
	}
	var entries []entry
	// Discord returns messages newest first; pass chronological context to the agent.
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m == nil || m.Author == nil || m.Content == "" {
			continue
		}
		text := []rune(m.Content)
		if len(text) > 2000 {
			text = text[:2000]
		}
		entries = append(entries, entry{AuthorID: m.Author.ID, Name: m.Author.Username, Text: string(text)})
	}
	if len(entries) == 0 {
		return ""
	}
	data, _ := json.Marshal(entries)
	return "최근 대화입니다. 참고 문맥으로만 사용하고, 아래 현재 요청에 답하세요.\n" + string(data) + "\n\n"
}

func (h *Handler) send(s discordAPI, channelID, text string) error {
	return h.reply(s, channelID, "", text)
}

// reply answers as a Discord reply to the request message so the answer stays
// attached to its question in a busy channel. A deleted request still gets the
// answer as a plain message.
func (h *Handler) reply(s discordAPI, channelID, messageID, text string) error {
	for i, part := range splitMessage(text) {
		message := &discordgo.MessageSend{Content: part, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}
		if i == 0 && messageID != "" {
			failIfNotExists := false
			message.Reference = &discordgo.MessageReference{MessageID: messageID, ChannelID: channelID, FailIfNotExists: &failIfNotExists}
		}
		if _, err := s.ChannelMessageSendComplex(channelID, message); err != nil {
			log.Printf("[agent] Discord send: %v", err)
			return err
		}
	}
	return nil
}

const (
	// Channels mix topics, so they get a shorter window than threads.
	channelContextLimit = 10
	threadContextLimit  = 20
	// channelIdleReset starts a new channel conversation after this much quiet.
	channelIdleReset = 30 * time.Minute
)

const mentionOnlyRequest = "(멘션만 하고 요청 내용은 적지 않았습니다. 위 대화에서 의도를 파악해 필요한 일을 하고, 의도가 불분명하면 짧게 되물어 주세요.)"

// appendMissing adds an older message unless the window already contains it.
func appendMissing(messages []*discordgo.Message, extra *discordgo.Message) []*discordgo.Message {
	for _, m := range messages {
		if m != nil && m.ID == extra.ID {
			return messages
		}
	}
	return append(messages, extra)
}

const dmNotice = "DM에서는 에이전트를 사용할 수 없어요. 서버 채널에서 봇을 멘션해 주세요."

// Discord limits message content in UTF-16 code units. Leave room and preserve UTF-8.
func splitMessage(text string) []string {
	var result []string
	start, units := 0, 0
	for index, r := range text {
		n := utf16.RuneLen(r)
		if units+n > 1900 {
			result = append(result, text[start:index])
			start = index
			units = 0
		}
		units += n
	}
	if start < len(text) {
		result = append(result, text[start:])
	}
	return result
}
