// Package opsagent is an always-on assistant for the operations channel. It
// reads every message, investigates with tools, and decides whether to speak.
package opsagent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/discord"
	"github.com/wafflestudio/dicoco/internal/githubauth"
	"github.com/wafflestudio/dicoco/internal/harness"
	"github.com/wafflestudio/dicoco/internal/llm"
	"github.com/wafflestudio/dicoco/internal/notion"
)

//go:embed prompt.md
var prompt string

// promptWrite is added when the agent may change Notion.
//
//go:embed prompt_write.md
var promptWrite string

const promptReadOnly = "# Changing Notion\n\nYou can read Notion but not change it. Do not offer to write or fix anything there. If someone asks you to, say you only have read access and give them the text to paste in.\n"

var kst = time.FixedZone("KST", 9*60*60)

const (
	turnTimeout = 8 * time.Minute
	// turnReserve is kept for a last answer when an investigation runs long.
	turnReserve  = 45 * time.Second
	maxSteps     = 30
	historyLimit = 50
	// keepMessages is how many recent messages stay verbatim next to a summary.
	keepMessages = 20
	// compactTokens starts a summary after a turn; elideTokens protects a
	// single long investigation.
	compactTokens = 40_000
	elideTokens   = 90_000
	maxPassive    = 20
	roomIdle      = 7 * 24 * time.Hour
)

// pace keeps the agent from jumping into a conversation it was not called to.
type pace struct {
	// quiet is how long people must have stopped writing; limit bounds the
	// whole wait in a busy conversation.
	quiet, limit time.Duration
	// talking is how long after its own message the agent answers without waiting.
	talking time.Duration
}

var defaultPace = pace{quiet: 20 * time.Second, limit: time.Minute, talking: 3 * time.Minute}

type discordAPI interface {
	Channel(string, ...discordgo.RequestOption) (*discordgo.Channel, error)
	ChannelMessage(string, string, ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelMessages(string, int, string, string, string, ...discordgo.RequestOption) ([]*discordgo.Message, error)
	ChannelMessageSendComplex(string, *discordgo.MessageSend, ...discordgo.RequestOption) (*discordgo.Message, error)
	MessageReactionAdd(string, string, string, ...discordgo.RequestOption) error
	GuildEmojis(string, ...discordgo.RequestOption) ([]*discordgo.Emoji, error)
	ChannelTyping(string, ...discordgo.RequestOption) error
	GuildChannels(string, ...discordgo.RequestOption) ([]*discordgo.Channel, error)
	GuildThreadsActive(string, ...discordgo.RequestOption) (*discordgo.ThreadsList, error)
	UserChannelPermissions(string, string, ...discordgo.RequestOption) (int64, error)
	discord.Requester
}

// CodeEngine answers questions about repositories and pull requests.
type CodeEngine interface {
	Create(context.Context, string) (string, error)
	CreateReadOnly(context.Context, string) (string, error)
	Ask(context.Context, string, string, string) (string, error)
	Interrupt(context.Context, string) error
}

type Config struct {
	ChannelID string
	// DMUserID is the one person also served in direct messages, or "".
	DMUserID string
	// DMOnly is trial mode: the agent stays out of the channel.
	DMOnly bool
	Model  harness.Completer
	Notion *notion.Client
	// NotionWrite adds the tools that create and edit pages.
	NotionWrite bool
	// MeetingDatabase is the default Notion database, or "".
	MeetingDatabase string
	// Store may be nil; memory then lasts only until a restart.
	Store  Store
	GitHub *githubauth.Reader
	// Code may be nil.
	Code CodeEngine
}

type Handler struct {
	Config
	ctx     context.Context
	discord discordAPI
	inScope func(channelID string) bool
	memory  *memory
	// reminders are checked by watchReminders.
	reminders *reminders
	// forgetful means there is no store that survives a restart.
	forgetful bool
	now       func() time.Time
	pace      pace

	mu    sync.Mutex
	rooms map[string]*room
	wait  sync.WaitGroup
	// slots bounds concurrent turns across the channel and its threads.
	slots chan struct{}
}

// room is one conversation: the operations channel, one of its threads, or a DM.
type room struct {
	id, guildID, botID string
	dm                 bool
	// The fields below are guarded by Handler.mu.
	inbox      []entry
	due        []*delivery
	running    bool
	reset      bool
	lastActive time.Time
	sent       []string  // recent own messages, to recognize their echoes
	disliked   []string  // recent own messages whose 👎 was already handled
	heard      time.Time // when a person last wrote
	spokeAt    time.Time

	// wake interrupts settle when something arrives.
	wake chan struct{}

	// The fields below belong to the room's single worker.
	session  *harness.Session
	notes    string // the memory the session has been told about
	failures int
}

type entry struct {
	message *discordgo.Message
	// passive entries (messages of other bots) are context and start no turn.
	passive bool
	called  bool
	note    string
}

// New creates the handler. Canceling ctx stops running turns; then call Wait.
func New(ctx context.Context, config Config) *Handler {
	forgetful := config.Store == nil
	if forgetful {
		config.Store = &volatile{}
	}
	return &Handler{Config: config, forgetful: forgetful, ctx: ctx, memory: &memory{store: config.Store}, reminders: &reminders{store: config.Store}, now: time.Now, pace: defaultPace,
		rooms: make(map[string]*room), slots: make(chan struct{}, 2)}
}

// Wait blocks until all turns have stopped.
func (h *Handler) Wait() { h.wait.Wait() }

// Handles reports whether this agent, rather than another feature, answers a message.
func (h *Handler) Handles(m *discordgo.Message) bool {
	if m == nil || m.Author == nil {
		return false
	}
	if m.GuildID == "" {
		return h.DMUserID != "" && m.Author.ID == h.DMUserID
	}
	return !h.DMOnly && h.inScope != nil && h.inScope(m.ChannelID)
}

func (h *Handler) Register(s *discordgo.Session) {
	h.discord = s
	h.inScope = func(channelID string) bool { return discord.InChannelOrThread(s, channelID, h.ChannelID) }
	botID := func() string {
		if s.State == nil || s.State.User == nil {
			return ""
		}
		return s.State.User.ID
	}
	s.AddHandler(func(_ *discordgo.Session, m *discordgo.MessageCreate) {
		if id := botID(); id != "" && m != nil {
			h.onMessage(id, m.Message)
		}
	})
	s.AddHandler(func(_ *discordgo.Session, r *discordgo.MessageReactionAdd) {
		if id := botID(); id != "" && r != nil {
			h.onReaction(id, r.MessageReaction)
		}
	})
	h.wait.Go(func() { h.watchReminders(botID) })
}

func (h *Handler) onMessage(botID string, m *discordgo.Message) {
	if !h.Handles(m) {
		return
	}
	if m.Type != discordgo.MessageTypeDefault && m.Type != discordgo.MessageTypeReply {
		return
	}
	text := strings.TrimSpace(m.Content)
	// "!" starts commands of other bot features.
	if strings.HasPrefix(text, "!") || (text == "" && len(m.Attachments) == 0) {
		return
	}
	called := m.GuildID == ""
	for _, user := range m.Mentions {
		called = called || (user != nil && user.ID == botID)
	}
	if replied := m.ReferencedMessage; replied != nil && replied.Author != nil && replied.Author.ID == botID {
		called = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return
	}
	r := h.room(m.ChannelID, m.GuildID, botID)
	if m.Author.Bot || m.WebhookID != "" {
		if m.Author.ID != botID || !slices.Contains(r.sent, m.Content) {
			r.observe(entry{message: m, passive: true})
		}
		return
	}
	if called && strings.TrimSpace(strings.NewReplacer("<@"+botID+">", "", "<@!"+botID+">", "").Replace(text)) == "/new" {
		r.inbox, r.reset = nil, true
	} else {
		r.inbox = append(r.inbox, entry{message: m, called: called})
	}
	r.heard = time.Now()
	select {
	case r.wake <- struct{}{}:
	default:
	}
	h.start(r)
}

// joinedEmojis are the server emojis the agent adds too once joinCount have.
// Emojis that people count or that mark work as done do not belong here.
var joinedEmojis = []string{"jjang", "blobimfine", "blobqq", "thx"}

const joinCount = 2

// dislikeNote asks the model to learn from a 👎. The usual reason is stated
// because the reaction itself gives none.
const dislikeNote = `[시스템] 내가 한 아래 말에 👎를 받았습니다. 이유는 나오지 않았습니다.
%s
앞뒤 대화를 보고 이유를 짐작하세요. 나를 부르지 않은 대화였다면 보통은 굳이 필요 없는 끼어들기였다는 뜻입니다. 내용이 틀렸거나 말이 길었던 것이 분명할 때만 다르게 보세요. 누가 이유를 말했다면 그 말을 따르세요.
다음에 비슷한 상황에서 어떻게 할지를 어떤 상황인지 드러나게 한 문장으로 remember 하고, 짐작한 것이면 끝에 "(👎 보고 짐작)"을 붙이세요. 비슷한 기억이 있으면 forget으로 지우고 합쳐서 적으세요. 이 일에 대해서는 채널에 아무 말도 하지 마세요.`

// onReaction joins in with a shared reaction, without calling the model, and
// lets the agent learn from a 👎 on its own message.
func (h *Handler) onReaction(botID string, reaction *discordgo.MessageReaction) {
	if h.DMOnly || reaction == nil || reaction.UserID == botID || reaction.GuildID == "" || !h.inScope(reaction.ChannelID) {
		return
	}
	join := reaction.Emoji.ID != "" && slices.Contains(joinedEmojis, reaction.Emoji.Name)
	if !join && reaction.Emoji.Name != "👎" {
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	m, err := h.discord.ChannelMessage(reaction.ChannelID, reaction.MessageID, discordgo.WithContext(ctx))
	if err != nil {
		log.Printf("[opsagent] read message for a reaction: %v", err)
		return
	}
	if join {
		for _, r := range m.Reactions {
			if r.Emoji != nil && r.Emoji.ID == reaction.Emoji.ID && r.Count >= joinCount && !r.Me {
				if err := h.discord.MessageReactionAdd(reaction.ChannelID, reaction.MessageID, reaction.Emoji.APIName(), discordgo.WithContext(ctx)); err != nil {
					log.Printf("[opsagent] join a reaction: %v", err)
				}
			}
		}
		return
	}
	if m.Author == nil || m.Author.ID != botID {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.room(reaction.ChannelID, reaction.GuildID, botID)
	if h.ctx.Err() != nil || slices.Contains(r.disliked, m.ID) {
		return
	}
	r.disliked = append(r.disliked, m.ID)
	r.disliked = r.disliked[max(0, len(r.disliked)-20):]
	r.inbox = append(r.inbox, entry{note: fmt.Sprintf(dislikeNote, renderMessage(m, botID))})
	h.start(r)
}

// room returns the conversation of a channel. h.mu must be held.
func (h *Handler) room(id, guildID, botID string) *room {
	r := h.rooms[id]
	if r == nil {
		for key, old := range h.rooms {
			if !old.running && h.now().Sub(old.lastActive) > roomIdle {
				delete(h.rooms, key)
			}
		}
		r = &room{id: id, guildID: guildID, botID: botID, dm: guildID == "", wake: make(chan struct{}, 1)}
		h.rooms[id] = r
	}
	r.lastActive = h.now()
	return r
}

// observe adds context without starting a turn, keeping only recent items.
func (r *room) observe(e entry) {
	passive := 0
	for i := len(r.inbox) - 1; i >= 0; i-- {
		if r.inbox[i].passive {
			if passive++; passive >= maxPassive {
				r.inbox = slices.Delete(r.inbox, i, i+1)
			}
		}
	}
	r.inbox = append(r.inbox, e)
}

// pending reports unread messages from people. h.mu must be held.
func (r *room) pending() bool {
	return slices.ContainsFunc(r.inbox, func(e entry) bool { return !e.passive })
}

// start runs the room's worker unless it is already running. h.mu must be held.
func (h *Handler) start(r *room) {
	if r.running {
		return
	}
	r.running = true
	h.wait.Go(func() {
		for {
			h.mu.Lock()
			if h.ctx.Err() != nil || (!r.pending() && !r.reset && len(r.due) == 0) {
				r.running = false
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			h.settle(r)
			select {
			case h.slots <- struct{}{}:
			case <-h.ctx.Done():
				continue
			}
			h.mu.Lock()
			reset := r.reset
			r.reset = false
			var due *delivery
			if !reset && len(r.due) > 0 {
				due, r.due = r.due[0], r.due[1:]
			}
			h.mu.Unlock()
			switch {
			case reset:
				h.resetRoom(r)
			case due != nil:
				h.deliver(r, due)
			default:
				h.turn(r, nil)
			}
			<-h.slots
		}
	})
}

// settle lets people finish, and answer each other, before an uninvited turn.
// It returns at once when the agent is called or is already in the conversation.
func (h *Handler) settle(r *room) {
	started := time.Now()
	for {
		h.mu.Lock()
		urgent := r.reset || len(r.due) > 0 || slices.ContainsFunc(r.inbox, func(e entry) bool { return e.called }) ||
			(!r.spokeAt.IsZero() && time.Since(r.spokeAt) < h.pace.talking)
		wait := min(h.pace.quiet-time.Since(r.heard), h.pace.limit-time.Since(started))
		h.mu.Unlock()
		if urgent || wait <= 0 {
			return
		}
		select {
		case <-r.wake:
		case <-time.After(wait):
		case <-h.ctx.Done():
			return
		}
	}
}

func (h *Handler) resetRoom(r *room) {
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	// An empty session, unlike nil, does not reload earlier messages.
	r.session, r.failures = h.newSession(r), 0
	if err := h.Store.Put(ctx, summaryKey+r.id, []byte("{}")); err != nil {
		log.Printf("[opsagent] clear summary: %v", err)
	}
	if _, err := h.send(ctx, r, "대화 맥락을 비웠어요. 기억해 둔 메모는 그대로예요.", ""); err != nil {
		log.Printf("[opsagent] confirm reset: %v", err)
	}
}

func (h *Handler) newSession(r *room) *harness.Session {
	return &harness.Session{ID: fmt.Sprintf("dicoco-ops-%s-%d", r.id, h.now().Unix())}
}

// turn is the state of one run of the loop.
type turn struct {
	h *Handler
	r *room
	// called means a person addressed the agent, so it must answer.
	called bool
	// calls maps the messages that addressed the agent to their authors.
	calls map[string]string
	repos []string
	// due is the reminder this turn delivers. Such a turn leaves new messages
	// to the next one.
	due *delivery
	// heard means a person wrote something. Without it the turn only learns
	// from a 👎 and must stay silent.
	heard    bool
	spoke    bool
	reacted  bool
	reviewed bool
	nudged   bool
	refused  bool
	lastID   string
	stop     func()
}

// drain takes unread entries and renders them as model input.
func (t *turn) drain() string {
	if t.due != nil {
		return ""
	}
	t.h.mu.Lock()
	entries := t.r.inbox
	t.r.inbox = nil
	t.h.mu.Unlock()
	if len(entries) == 0 {
		return ""
	}
	var s strings.Builder
	fmt.Fprintf(&s, "현재 시각: %s\n", stamp(t.h.now()))
	called := false
	for _, e := range entries {
		if e.message == nil {
			s.WriteString(e.note + "\n")
			continue
		}
		s.WriteString(renderMessage(e.message, t.r.botID) + "\n")
		t.lastID = e.message.ID
		if e.called {
			called = true
			t.calls[e.message.ID] = e.message.Author.ID
			if t.h.GitHub != nil && !e.message.Author.Bot {
				t.repos = append(t.repos, namedRepos(e.message.Content)...)
			}
		}
		t.heard = t.heard || !e.passive
	}
	if called {
		t.called, t.reacted = true, false
		s.WriteString("(나를 직접 불렀습니다. say로 답하세요. 묻거나 부탁한 것이 없으면 react만 해도 됩니다.)\n")
	}
	return s.String()
}

// turn runs the model once over the new messages, or over a due reminder.
func (h *Handler) turn(r *room, due *delivery) {
	ctx, cancel := context.WithTimeout(h.ctx, turnTimeout)
	defer cancel()
	t := &turn{h: h, r: r, due: due, calls: make(map[string]string)}
	defer t.stopTyping()
	started := h.now()
	if r.guildID == "" {
		// A DM belongs to no server; look things up in the operations team's.
		if channel, err := h.discord.Channel(h.ChannelID, discordgo.WithContext(ctx)); err != nil {
			log.Printf("[opsagent] find the server: %v", err)
		} else {
			r.guildID = channel.GuildID
		}
	}
	first := ""
	notes, notesErr := h.memory.render(ctx)
	if notesErr != nil {
		log.Printf("[opsagent] load memory: %v", notesErr)
	}
	if r.session == nil {
		// Load history before draining so it can end where the inbox begins.
		first = h.background(ctx, r)
		r.session = h.newSession(r)
	}
	if !slices.ContainsFunc(r.session.Messages, func(m llm.Message) bool { return m.Role == "assistant" }) {
		r.session.System, r.notes = h.system(r, notes, notesErr), notes
	} else if notesErr == nil {
		// Changing the system prompt under earlier replies would break them.
		first += notesChange(r.notes, notes)
		r.notes = notes
	}
	input := t.drain()
	if due != nil {
		input = h.describe(ctx, r, due)
	}
	r.session.Messages = append(r.session.Messages, llm.Message{Role: "user", Content: first + input})
	loop := &harness.Loop{Model: h.Model, Tools: t.tools(), MaxSteps: maxSteps, Reserve: turnReserve, ElideTokens: elideTokens}
	steps, cost := 0, r.session.Cost
	err := loop.Run(ctx, r.session, harness.Hooks{
		Inbox: t.drain,
		OnTools: func(names []string) {
			steps++
			log.Printf("[opsagent] channel=%s step=%d tools=%s", r.id, steps, strings.Join(names, ","))
			if (t.called || t.spoke) && slices.ContainsFunc(names, slow) {
				t.startTyping(ctx)
			}
		},
		Idle: func(text string) string { return t.idle(ctx, text) },
	})
	t.stopTyping()
	log.Printf("[opsagent] channel=%s turn done: called=%t spoke=%t steps=%d prompt_tokens=%d cached_tokens=%d cost=$%.4f elapsed=%s err=%v",
		r.id, t.called, t.spoke, steps, r.session.PromptTokens, r.session.CachedTokens, r.session.Cost-cost, h.now().Sub(started).Round(time.Second), err)
	if err != nil {
		h.failed(r, t, err)
		return
	}
	r.failures = 0
	if r.session.PromptTokens > compactTokens {
		h.compact(r, loop)
	}
	h.tidyMemory()
}

func (h *Handler) tidyMemory() {
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Minute)
	defer cancel()
	if before, after, err := h.memory.tidy(ctx, h.Model); err != nil {
		log.Printf("[opsagent] tidy memory: %v", err)
	} else if before > 0 {
		log.Printf("[opsagent] tidied memory: %d -> %d notes", before, after)
	}
}

func (h *Handler) failed(r *room, t *turn, err error) {
	if h.ctx.Err() != nil {
		return
	}
	// A session the provider keeps rejecting would block the room forever.
	if r.failures++; r.failures >= 2 {
		r.session, r.failures = nil, 0
	}
	if !t.called || t.spoke {
		return
	}
	text := "오류가 나서 답을 못 했어요. 잠시 후 다시 불러 주세요."
	if errors.Is(err, harness.ErrLimit) || errors.Is(err, context.DeadlineExceeded) {
		text = "찾아보다가 시간이 다 됐어요. 범위를 조금 좁혀서 다시 물어봐 주세요."
	}
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	if _, err := h.send(ctx, r, text, t.lastID); err != nil {
		log.Printf("[opsagent] report failure: %v", err)
	}
}

// idle handles a model that stops without choosing say or pass.
func (t *turn) idle(ctx context.Context, text string) string {
	if t.spoke {
		return ""
	}
	if !t.nudged {
		t.nudged = true
		return "[시스템] 방금 쓴 글은 아무에게도 보이지 않습니다. 채널에 할 말이면 say를, 아니면 pass를 호출하세요."
	}
	if t.called && !t.reacted && strings.TrimSpace(text) != "" {
		if _, err := t.h.send(ctx, t.r, text, t.lastID); err != nil {
			log.Printf("[opsagent] send answer: %v", err)
		} else {
			t.spoke = true
		}
	}
	return ""
}

type savedSummary struct {
	Summary string `json:"summary"`
	Date    string `json:"date"`
}

func (h *Handler) compact(r *room, loop *harness.Loop) {
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Minute)
	defer cancel()
	summary, err := loop.Compact(ctx, r.session)
	if err != nil {
		log.Printf("[opsagent] compact channel=%s: %v", r.id, err)
		return
	}
	saved := savedSummary{Summary: summary, Date: stamp(h.now())}
	r.session.Messages = []llm.Message{{Role: "user", Content: saved.text() + h.history(ctx, r, keepMessages)}}
	data, _ := json.Marshal(saved)
	if err := h.Store.Put(ctx, summaryKey+r.id, data); err != nil {
		log.Printf("[opsagent] save summary: %v", err)
	}
}

func (s savedSummary) text() string {
	if s.Summary == "" {
		return ""
	}
	return "[시스템] " + s.Date + "까지의 대화 요약:\n" + s.Summary + "\n\n"
}

// background rebuilds context for a new session from the saved summary and
// the messages already in Discord.
func (h *Handler) background(ctx context.Context, r *room) string {
	var saved savedSummary
	if data, err := h.Store.Get(ctx, summaryKey+r.id); err != nil {
		log.Printf("[opsagent] load summary: %v", err)
	} else if len(data) > 0 {
		if err := json.Unmarshal(data, &saved); err != nil {
			log.Printf("[opsagent] decode summary: %v", err)
		}
	}
	return saved.text() + h.history(ctx, r, historyLimit)
}

// history renders the latest messages in Discord that are not in the inbox.
func (h *Handler) history(ctx context.Context, r *room, limit int) string {
	h.mu.Lock()
	before := ""
	for _, e := range r.inbox {
		if e.message != nil {
			before = e.message.ID
			break
		}
	}
	h.mu.Unlock()
	history, err := h.discord.ChannelMessages(r.id, limit, before, "", "", discordgo.WithContext(ctx))
	if err != nil {
		log.Printf("[opsagent] read history: %v", err)
		return ""
	}
	if len(history) < limit && r.id != h.ChannelID && !r.dm {
		// A thread made from a message shares its ID; that message holds the topic.
		if root, err := h.discord.ChannelMessage(h.ChannelID, r.id, discordgo.WithContext(ctx)); err == nil && root != nil {
			history = append(history, root)
		}
	}
	var s strings.Builder
	if len(history) > 0 {
		s.WriteString("[시스템] 앞선 대화입니다. 이미 지나간 내용이니 참고만 하세요.\n")
		for i := len(history) - 1; i >= 0; i-- {
			if m := history[i]; m != nil && m.Author != nil && (m.Content != "" || len(m.Attachments) > 0) {
				s.WriteString(renderMessage(m, r.botID) + "\n")
			}
		}
		s.WriteString("\n[시스템] 여기부터 새 메시지입니다.\n")
	}
	return s.String()
}

func (h *Handler) system(r *room, notes string, notesErr error) string {
	var s strings.Builder
	s.WriteString(prompt + "\n")
	if h.NotionWrite {
		s.WriteString(promptWrite)
	} else {
		s.WriteString(promptReadOnly)
	}
	if h.MeetingDatabase != "" {
		s.WriteString("\n`notion_list` and `notion_find` use the operations team's meeting notes database when `database` is omitted.\n")
	}
	if r.dm {
		s.WriteString("\nThis conversation is a private DM with one member of the operations team, not the channel. Every message is addressed to you, so always answer. Your memory is shared with the channel, so `remember` something private from here only if they ask you to.\n")
	} else if r.id != h.ChannelID {
		s.WriteString("\nThis conversation is a thread of the operations channel.\n")
	}
	if notesErr != nil {
		notes = "(지금은 기억을 불러올 수 없습니다.)\n"
	} else if notes == "" {
		notes = "(아직 없음)\n"
	}
	s.WriteString("\n# Your memory\n\nNotes you saved earlier, as `(id, date) text`. They may be outdated; fix wrong ones with `forget` and `remember`. Later changes to this list are announced in the conversation.\n\n" + notes)
	return s.String()
}

// notesChange describes how the rendered memory changed since the session saw it.
func notesChange(before, after string) string {
	old, current := strings.Split(before, "\n"), strings.Split(after, "\n")
	var added, removed strings.Builder
	for _, line := range current {
		if line != "" && !slices.Contains(old, line) {
			added.WriteString(line + "\n")
		}
	}
	for _, line := range old {
		if line != "" && !slices.Contains(current, line) {
			removed.WriteString(line + "\n")
		}
	}
	text := ""
	if added.Len() > 0 {
		text += "[시스템] 새로 저장된 기억:\n" + added.String()
	}
	if removed.Len() > 0 {
		text += "[시스템] 지워진 기억이니 더는 쓰지 마세요:\n" + removed.String()
	}
	if text != "" {
		text += "\n"
	}
	return text
}

// send posts text and returns the ID of its first message. It never pings.
func (h *Handler) send(ctx context.Context, r *room, text, replyTo string) (string, error) {
	return h.post(ctx, r, text, replyTo, "")
}

// post is send with one user who may be pinged, or "".
func (h *Handler) post(ctx context.Context, r *room, text, replyTo, ping string) (string, error) {
	first := ""
	for i, part := range discord.SplitMessage(text) {
		// Discord trims messages, and the echo must match what is recorded.
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		message := &discordgo.MessageSend{Content: part, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}
		if ping != "" {
			message.AllowedMentions.Users = []string{ping}
		}
		if i == 0 && replyTo != "" {
			failIfNotExists := false
			message.Reference = &discordgo.MessageReference{MessageID: replyTo, ChannelID: r.id, FailIfNotExists: &failIfNotExists}
		}
		h.mu.Lock()
		r.sent = append(r.sent, part)
		r.sent = r.sent[max(0, len(r.sent)-20):]
		r.spokeAt = time.Now()
		h.mu.Unlock()
		sent, err := h.discord.ChannelMessageSendComplex(r.id, message, discordgo.WithContext(ctx))
		if err != nil {
			return first, fmt.Errorf("Discord 전송 실패: %w", err)
		}
		if first == "" && sent != nil {
			first = sent.ID
		}
	}
	return first, nil
}

func (t *turn) startTyping(ctx context.Context) {
	if t.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	t.stop = func() { cancel(); <-done }
	go func() {
		defer close(done)
		ticker := time.NewTicker(7 * time.Second)
		defer ticker.Stop()
		for {
			if err := t.h.discord.ChannelTyping(t.r.id, discordgo.WithContext(ctx)); err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (t *turn) stopTyping() {
	if t.stop != nil {
		t.stop()
		t.stop = nil
	}
}

var weekdays = [...]string{"일", "월", "화", "수", "목", "금", "토"}

func stamp(at time.Time) string {
	at = at.In(kst)
	return at.Format("2006-01-02") + "(" + weekdays[at.Weekday()] + ") " + at.Format("15:04")
}

func displayName(m *discordgo.Message) string {
	if m.Member != nil && m.Member.Nick != "" {
		return m.Member.Nick
	}
	return userName(m.Author)
}

func userName(u *discordgo.User) string {
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

func renderMessage(m *discordgo.Message, botID string) string {
	name := displayName(m)
	if m.Author.ID == botID {
		name = "디코코(나)"
	} else if m.Author.Bot {
		name += "(봇)"
	}
	text := m.Content
	for _, user := range m.Mentions {
		if user != nil {
			mention := "@" + userName(user)
			if user.ID == botID {
				mention = "@디코코"
			}
			text = strings.NewReplacer("<@"+user.ID+">", mention, "<@!"+user.ID+">", mention).Replace(text)
		}
	}
	text = clip(text, 2000)
	for _, file := range m.Attachments {
		if file != nil {
			text += " [첨부: " + file.Filename + "]"
		}
	}
	if replied := m.ReferencedMessage; replied != nil && replied.Author != nil {
		who := displayName(replied)
		if replied.Author.ID == botID {
			who = "디코코(나)"
		}
		text = "(↪ " + who + ": \"" + clip(strings.Join(strings.Fields(replied.Content), " "), 200) + "\"에 답장) " + text
	}
	return fmt.Sprintf("[%s] %s #%s: %s", stamp(m.Timestamp), name, m.ID, text)
}
