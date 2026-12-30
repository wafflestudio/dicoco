package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/githubauth"
	"github.com/wafflestudio/dicoco/internal/llm"
	"github.com/wafflestudio/dicoco/internal/notion"
)

const (
	channel = "100"
	bot     = "999"
)

type fakeDiscord struct {
	mu        sync.Mutex
	sent      []*discordgo.MessageSend
	sendErr   error
	reactions []string
	// shown are the reactions already on every message.
	shown    []*discordgo.MessageReactions
	typing   int
	history  []*discordgo.Message
	guild    string
	searched string
	limit    int
}

func (f *fakeDiscord) Channel(id string, _ ...discordgo.RequestOption) (*discordgo.Channel, error) {
	return &discordgo.Channel{ID: id, GuildID: f.guild, Name: "ch" + id}, nil
}
func (f *fakeDiscord) ChannelMessage(_, id string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	return &discordgo.Message{ID: id, Content: "봇이 한 말", Author: &discordgo.User{ID: bot, Bot: true}, Reactions: f.shown}, nil
}
func (f *fakeDiscord) ChannelMessages(_ string, limit int, _, _, _ string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	f.limit = limit
	return f.history, nil
}
func (f *fakeDiscord) ChannelMessageSendComplex(_ string, m *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.sent = append(f.sent, m)
	return &discordgo.Message{ID: "s1"}, nil
}
func (f *fakeDiscord) MessageReactionAdd(_, id, emoji string, _ ...discordgo.RequestOption) error {
	f.reactions = append(f.reactions, id+emoji)
	return nil
}
func (f *fakeDiscord) GuildEmojis(string, ...discordgo.RequestOption) ([]*discordgo.Emoji, error) {
	return []*discordgo.Emoji{{ID: "1", Name: "Done"}, {ID: "2", Name: "thx"}}, nil
}
func (f *fakeDiscord) ChannelTyping(string, ...discordgo.RequestOption) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.typing++
	return nil
}

func (f *fakeDiscord) GuildChannels(string, ...discordgo.RequestOption) ([]*discordgo.Channel, error) {
	return []*discordgo.Channel{{ID: "300", Name: "비밀"}, {ID: "301", Name: "행사"}, {ID: "302", Name: "음성", Type: discordgo.ChannelTypeGuildVoice}}, nil
}
func (f *fakeDiscord) GuildThreadsActive(string, ...discordgo.RequestOption) (*discordgo.ThreadsList, error) {
	return &discordgo.ThreadsList{Threads: []*discordgo.Channel{{ID: "400", Name: "숨은스레드", ParentID: "300"}, {ID: "401", Name: "엠티", ParentID: "301"}}}, nil
}
func (f *fakeDiscord) UserChannelPermissions(_, id string, _ ...discordgo.RequestOption) (int64, error) {
	if id == "300" {
		return discordgo.PermissionViewChannel, nil
	}
	return discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory, nil
}
func (f *fakeDiscord) RequestWithBucketID(_, url string, _ any, _ string, _ ...discordgo.RequestOption) ([]byte, error) {
	f.searched = url
	return []byte(`{"total_results":30,"messages":[[{"id":"7","channel_id":"401","content":"가평으로 정했어요","author":{"id":"1","username":"kim"},"timestamp":"2026-12-20T00:00:00Z"}]],"threads":[{"id":"401","name":"엠티","parent_id":"301"}]}`), nil
}

func (f *fakeDiscord) texts() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, m := range f.sent {
		all = append(all, m.Content)
	}
	return strings.Join(all, "\n")
}

type step func(request llm.Request) (llm.Message, error)

// fakeModel plays one step per call and passes silently when it runs out.
type fakeModel struct {
	mu       sync.Mutex
	steps    []step
	requests []llm.Request
	tokens   int
}

func (f *fakeModel) Complete(_ context.Context, request llm.Request) (llm.Message, llm.Usage, error) {
	f.mu.Lock()
	next := call("pass", `{}`)
	f.requests = append(f.requests, request)
	if len(f.steps) > 0 {
		next, f.steps = f.steps[0], f.steps[1:]
	}
	f.mu.Unlock()
	m, err := next(request)
	return m, llm.Usage{PromptTokens: f.tokens}, err
}

// input returns the last message of request i.
func (f *fakeModel) input(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[i].Messages[len(f.requests[i].Messages)-1].Content
}

func call(pairs ...string) step {
	return func(llm.Request) (llm.Message, error) {
		m := llm.Message{Role: "assistant"}
		for i := 0; i < len(pairs); i += 2 {
			m.ToolCalls = append(m.ToolCalls, llm.ToolCall{ID: fmt.Sprint(i), Type: "function", Function: llm.FunctionCall{Name: pairs[i], Arguments: pairs[i+1]}})
		}
		return m, nil
	}
}

func say(text string) step {
	data, _ := json.Marshal(map[string]string{"text": text})
	return call("say", string(data))
}

func write(text string) step {
	return func(llm.Request) (llm.Message, error) { return llm.Message{Role: "assistant", Content: text}, nil }
}

func fail(llm.Request) (llm.Message, error) { return llm.Message{}, errors.New("down") }

type fixture struct {
	*Handler
	discord *fakeDiscord
	model   *fakeModel
	next    int
}

func setup(t *testing.T, config Config, steps ...step) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	model := &fakeModel{steps: steps}
	config.ChannelID, config.Model = channel, model
	h := New(ctx, config)
	d := &fakeDiscord{guild: "g"}
	h.discord = d
	h.inScope = func(id string) bool { return id == channel || id == "200" }
	h.now = func() time.Time { return time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC) }
	h.pace = pace{}
	t.Cleanup(func() { cancel(); h.Wait() })
	return &fixture{Handler: h, discord: d, model: model, next: 1000}
}

func (f *fixture) message(text string, change ...func(*discordgo.Message)) *discordgo.Message {
	f.next++
	m := &discordgo.Message{ID: fmt.Sprint(f.next), ChannelID: channel, GuildID: "g", Content: text, Timestamp: f.now(),
		Author: &discordgo.User{ID: "1", Username: "hong", GlobalName: "홍길동"}}
	for _, c := range change {
		c(m)
	}
	return m
}

func mention(m *discordgo.Message) {
	m.Content = "<@" + bot + "> " + m.Content
	m.Mentions = []*discordgo.User{{ID: bot, Username: "dicoco"}}
}

func (f *fixture) receive(text string, change ...func(*discordgo.Message)) {
	f.onMessage(bot, f.message(text, change...))
	f.Wait()
}

func TestAnswersWithoutMentionOrStaysSilent(t *testing.T) {
	f := setup(t, Config{}, say("12월 28일이에요."), call("pass", `{"reason":"잡담"}`))
	f.discord.history = []*discordgo.Message{f.message("둘째"), f.message("첫째")}
	f.receive("MT 언제였죠?")
	f.receive("ㅋㅋㅋ")
	if f.discord.texts() != "12월 28일이에요." || f.discord.typing != 0 {
		t.Fatalf("%q typing=%d", f.discord.texts(), f.discord.typing)
	}
	if f.discord.sent[0].AllowedMentions == nil || len(f.discord.sent[0].AllowedMentions.Parse) != 0 {
		t.Fatal("messages must not ping")
	}
	first := f.model.input(0)
	if !strings.Contains(first, "2026-12-23(수) 12:00") || !strings.Contains(first, "홍길동 #1003: MT 언제였죠?") || strings.Index(first, "첫째") > strings.Index(first, "둘째") || strings.Contains(first, "직접 불렀") {
		t.Fatalf("input:\n%s", first)
	}
	if second := f.model.input(1); strings.Contains(second, "첫째") || !strings.Contains(second, "ㅋㅋㅋ") {
		t.Fatalf("second turn repeats history:\n%s", second)
	}
}

func TestIgnoresOutOfScopeCommandsAndBots(t *testing.T) {
	f := setup(t, Config{})
	f.receive("x", func(m *discordgo.Message) { m.ChannelID = "300" })
	f.receive("x", func(m *discordgo.Message) { m.GuildID = "" })
	f.receive("!사다리")
	f.receive("입장", func(m *discordgo.Message) { m.Type = discordgo.MessageTypeGuildMemberJoin })
	f.receive("리마인더: 예약", func(m *discordgo.Message) { m.Author.Bot = true })
	if len(f.model.requests) != 0 {
		t.Fatalf("%d model calls", len(f.model.requests))
	}
	f.receive("이거 누가 하죠?")
	if input := f.model.input(0); !strings.Contains(input, "홍길동(봇) #1005: 리마인더: 예약") {
		t.Fatalf("bot message is missing as context:\n%s", input)
	}
}

func TestMentionMustBeAnswered(t *testing.T) {
	f := setup(t, Config{}, call("pass", `{}`), say("못 찾았어요."))
	f.receive("총무 누구야", mention)
	if f.discord.texts() != "못 찾았어요." || !strings.Contains(f.model.input(1), "답해야 합니다") || !strings.Contains(f.model.input(0), "@디코코 총무 누구야") {
		t.Fatalf("%q", f.discord.texts())
	}
	// A reply to the agent counts as calling it.
	f = setup(t, Config{}, write("plain"), write("그냥 답"))
	f.receive("왜?", func(m *discordgo.Message) {
		m.Type = discordgo.MessageTypeReply
		m.ReferencedMessage = &discordgo.Message{Content: "예산은 30만원", Author: &discordgo.User{ID: bot}}
	})
	if f.discord.texts() != "그냥 답" || !strings.Contains(f.model.input(0), `(↪ 디코코(나): "예산은 30만원"에 답장) 왜?`) {
		t.Fatalf("%q\n%s", f.discord.texts(), f.model.input(0))
	}
}

func TestReactsInsteadOfSpeaking(t *testing.T) {
	react := func(emoji string) step { return call("react", `{"message_id":"#7","emoji":"`+emoji+`"}`) }
	// A thank-you can end with an emoji alone.
	f := setup(t, Config{}, call("react", `{"message_id":"#7","emoji":"thx"}`, "pass", `{}`))
	f.receive("고마워", mention)
	if got := strings.Join(f.discord.reactions, ","); got != "7thx:2" || f.discord.texts() != "" || len(f.model.requests) != 1 {
		t.Fatalf("%q %q requests=%d", got, f.discord.texts(), len(f.model.requests))
	}
	// Text written after a reaction is not an answer.
	f = setup(t, Config{}, react("🎉"), write("달았어요"), write("끝"))
	f.receive("우리 해냈다", mention)
	if got := strings.Join(f.discord.reactions, ","); got != "7🎉" || f.discord.texts() != "" {
		t.Fatalf("%q %q", got, f.discord.texts())
	}
	// Any default emoji works, but not votes, counts, done marks, numbers,
	// other server emojis, or ones the server lacks.
	refused := []string{"👍", "👍🏻", "👎", "✅", "Done", "blobqq", "1️⃣", "🔟", "3", "", "jjang"}
	steps := []step{react("😂"), react(":thx:")}
	for _, emoji := range refused {
		steps = append(steps, react(emoji))
	}
	f = setup(t, Config{}, steps...)
	f.receive("참석하면 눌러주세요")
	if got := strings.Join(f.discord.reactions, ","); got != "7😂,7thx:2" {
		t.Fatal(got)
	}
	for i, emoji := range refused {
		want := "쓸 수 없는 이모지"
		if emoji == "jjang" {
			want = "서버에 jjang"
		}
		if got := f.model.input(i + 3); !strings.Contains(got, want) {
			t.Errorf("%q: %s", emoji, got)
		}
	}
}

func TestPlainTextIsNotPostedUninvited(t *testing.T) {
	f := setup(t, Config{}, write("음 이건 잡담이군"), write("침묵하겠습니다"))
	f.receive("점심 뭐먹지")
	if f.discord.texts() != "" || len(f.model.requests) != 2 {
		t.Fatalf("%q", f.discord.texts())
	}
}

func TestNewMessageDuringWorkIsSeenBeforeSpeaking(t *testing.T) {
	var f *fixture
	f = setup(t, Config{}, func(r llm.Request) (llm.Message, error) {
		f.onMessage(bot, f.message("아 찾았어요 28일이네요"))
		return say("28일이에요")(r)
	}, call("pass", `{}`))
	f.receive("MT 언제죠")
	if f.discord.texts() != "" || !strings.Contains(f.model.input(1), "아 찾았어요") || len(f.model.requests) != 2 {
		t.Fatalf("sent %q after it was already answered", f.discord.texts())
	}
}

func TestWaitsForAPauseUnlessCalled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t, Config{}, call("pass", `{}`), say("네"))
		f.pace = defaultPace
		calls := func() int {
			synctest.Wait()
			f.model.mu.Lock()
			defer f.model.mu.Unlock()
			return len(f.model.requests)
		}
		f.onMessage(bot, f.message("MT 언제죠"))
		time.Sleep(15 * time.Second)
		f.onMessage(bot, f.message("28일이요"))
		time.Sleep(15 * time.Second)
		if n := calls(); n != 0 {
			t.Fatalf("%d calls while people are talking", n)
		}
		time.Sleep(6 * time.Second)
		if calls() != 1 || !strings.Contains(f.model.input(0), "MT 언제죠") || !strings.Contains(f.model.input(0), "28일이요") {
			t.Fatal("both messages belong in one turn after the pause")
		}
		// A call ends the wait at once, and the talk that follows needs none.
		f.onMessage(bot, f.message("음"))
		f.onMessage(bot, f.message("맞아?", mention))
		if n := calls(); n != 2 {
			t.Fatalf("%d calls after a mention", n)
		}
		f.onMessage(bot, f.message("그럼 장소는?"))
		if n := calls(); n != 3 {
			t.Fatalf("%d calls in a running conversation", n)
		}
		// Without a pause it still gets its turn.
		time.Sleep(defaultPace.talking)
		for range 7 {
			f.onMessage(bot, f.message("계속"))
			time.Sleep(10 * time.Second)
		}
		if n := calls(); n != 4 {
			t.Fatalf("%d calls in a busy conversation", n)
		}
		f.Wait()
	})
}

func TestLearnsFromDislikeInSilence(t *testing.T) {
	lesson := "인원 공유 글에는 끼어들지 않기 (👎 보고 짐작)"
	f := setup(t, Config{}, say("12명 확인했어요. 그리고 …"),
		say("죄송해요"), call("react", `{"message_id":"5","emoji":"🎉"}`), call("remember", `{"text":"`+lesson+`"}`, "pass", `{}`))
	f.receive("참여 인원 12명이에요")
	dislike := func(id string) {
		f.onReaction(bot, &discordgo.MessageReaction{UserID: "1", MessageID: id, ChannelID: channel, GuildID: "g", Emoji: discordgo.Emoji{Name: "👎"}})
		f.Wait()
	}
	dislike("5")
	if got := f.model.input(1); !strings.Contains(got, "👎를 받았습니다") || !strings.Contains(got, "디코코(나) #5: 봇이 한 말") {
		t.Fatalf("input:\n%s", got)
	}
	if len(f.discord.sent) != 1 || len(f.discord.reactions) != 0 || !strings.Contains(f.model.input(2), "채널에 반응하지 말고") {
		t.Fatalf("spoke about the 👎: %q %v", f.discord.texts(), f.discord.reactions)
	}
	if notes, err := f.memory.render(context.Background()); err != nil || !strings.Contains(notes, lesson) || strings.Contains(notes, "봇이 한 말") {
		t.Fatalf("%q %v", notes, err)
	}
	// More people disliking the same message add nothing.
	calls := len(f.model.requests)
	dislike("5")
	if len(f.model.requests) != calls {
		t.Fatal("learned twice from one message")
	}
	dislike("6")
	if len(f.model.requests) == calls {
		t.Fatal("another message was ignored")
	}
	// The next message is an ordinary turn again.
	f.model.steps = []step{say("네")}
	f.receive("이제 알겠죠?")
	if len(f.discord.sent) != 2 {
		t.Fatalf("%q", f.discord.texts())
	}
}

func TestJoinsSharedReaction(t *testing.T) {
	f := setup(t, Config{})
	jjang, done := discordgo.Emoji{ID: "1", Name: "jjang"}, discordgo.Emoji{ID: "2", Name: "Done"}
	for _, c := range []struct {
		name    string
		emoji   discordgo.Emoji
		count   int
		me      bool
		user    string
		channel string
		want    string
	}{
		{"one person", jjang, 1, false, "1", channel, ""},
		{"two people", jjang, 2, false, "1", channel, "5jjang:1"},
		{"thread", jjang, 3, false, "1", "200", "5jjang:1"},
		{"already there", jjang, 3, true, "1", channel, ""},
		{"own reaction", jjang, 2, false, bot, channel, ""},
		{"other channel", jjang, 2, false, "1", "300", ""},
		{"other emoji", done, 5, false, "1", channel, ""},
		{"vote", discordgo.Emoji{Name: "👍"}, 5, false, "1", channel, ""},
	} {
		f.discord.reactions = nil
		f.discord.shown = []*discordgo.MessageReactions{{Count: 9, Emoji: &discordgo.Emoji{ID: "3", Name: "jjang"}, Me: true}, {Count: c.count, Me: c.me, Emoji: &c.emoji}}
		f.onReaction(bot, &discordgo.MessageReaction{UserID: c.user, MessageID: "5", ChannelID: c.channel, GuildID: "g", Emoji: c.emoji})
		if got := strings.Join(f.discord.reactions, ","); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if len(f.model.requests) != 0 {
		t.Error("a reaction must not call the model")
	}
}

func TestFailures(t *testing.T) {
	f := setup(t, Config{}, fail, fail, say("다시 됨"))
	f.receive("잡담")
	if f.discord.texts() != "" {
		t.Fatal("failure of an uninvited turn must stay silent")
	}
	f.receive("질문", mention)
	if !strings.Contains(f.discord.texts(), "오류가 나서") || f.rooms[channel].session != nil {
		t.Fatalf("%q", f.discord.texts())
	}
	f.receive("다시", mention)
	if !strings.HasSuffix(f.discord.texts(), "다시 됨") {
		t.Fatalf("%q", f.discord.texts())
	}
}

func TestMemorySummaryAndReset(t *testing.T) {
	store := &volatile{}
	f := setup(t, Config{Store: store}, call("remember", `{"text":"회의록은 2026 폴더"}`, "pass", `{}`), write("요약본"))
	f.model.tokens = compactTokens + 1
	f.receive("회의록 2026 폴더로 옮겼어요")
	// A restart keeps notes and the summary.
	g := setup(t, Config{Store: store}, call("forget", `{"id":1}`, "pass", `{}`))
	g.receive("안녕")
	system := g.model.requests[0].Messages[0].Content
	if !strings.Contains(system, "(1, ") || !strings.Contains(system, "회의록은 2026 폴더") || !strings.Contains(g.model.input(0), "요약본") {
		t.Fatalf("system:\n%s\ninput:\n%s", system[len(prompt):], g.model.input(0))
	}
	g.receive("/new", mention)
	g.receive("또 안녕")
	last := g.model.requests[len(g.model.requests)-1].Messages
	if len(last) != 2 || strings.Contains(last[1].Content, "요약본") || strings.Contains(last[0].Content, "회의록은 2026 폴더") {
		t.Fatalf("%+v", last[1:])
	}
}

func TestCompactionKeepsRecentMessages(t *testing.T) {
	f := setup(t, Config{}, call("pass", `{}`), write("요약본"))
	f.model.tokens = compactTokens + 1
	f.receive("가평으로 하죠", func(m *discordgo.Message) { f.discord.history = []*discordgo.Message{m} })
	f.model.tokens = 0
	f.receive("아까 그거 확정이죠")
	last := f.model.requests[len(f.model.requests)-1].Messages
	if len(last) != 3 || !strings.Contains(last[1].Content, "요약본") || !strings.Contains(last[1].Content, "가평으로 하죠") || !strings.Contains(last[2].Content, "아까 그거") {
		t.Fatalf("%+v", last[1:])
	}
	if f.discord.limit != keepMessages {
		t.Fatalf("read %d messages", f.discord.limit)
	}
}

func TestHistoryOnlyGrowsWhenMemoryChanges(t *testing.T) {
	f := setup(t, Config{}, call("remember", `{"text":"첫 기억"}`, "pass", `{}`), call("forget", `{"id":1}`, "pass", `{}`), call("pass", `{}`))
	for range 3 {
		f.receive("안녕")
	}
	for i := 1; i < 3; i++ {
		before, after := f.model.requests[i-1].Messages, f.model.requests[i].Messages
		for j := range before {
			if before[j].Content != after[j].Content {
				t.Fatalf("request %d changed message %d: %q -> %q", i, j, before[j].Content, after[j].Content)
			}
		}
	}
	if got := f.model.input(1); !strings.Contains(got, "새로 저장된 기억:\n- (1, ") {
		t.Fatal(got)
	}
	if got := f.model.input(2); !strings.Contains(got, "지워진 기억") || !strings.Contains(got, "첫 기억") {
		t.Fatal(got)
	}
}

func TestTrialModeServesOnlyOnePersonInDM(t *testing.T) {
	f := setup(t, Config{DMUserID: "1", DMOnly: true}, call("pass", `{}`), call("discord_channels", `{}`, "discord_read", `{}`), say("가평이요"))
	dm := func(m *discordgo.Message) { m.ChannelID, m.GuildID = "500", "" }
	f.receive("운영팀 채널에서 부름", mention)
	f.receive("다른 사람의 DM", dm, func(m *discordgo.Message) { m.Author.ID = "2" })
	f.onReaction(bot, &discordgo.MessageReaction{UserID: "1", MessageID: "5", ChannelID: channel, GuildID: "g", Emoji: discordgo.Emoji{Name: "👎"}})
	if len(f.model.requests) != 0 || len(f.rooms) != 0 {
		t.Fatalf("requests=%d rooms=%d", len(f.model.requests), len(f.rooms))
	}
	f.receive("엠티 어디죠", dm)
	if got := f.model.input(1); !strings.Contains(got, "직접 부른") {
		t.Fatalf("a DM must be answered: %q", got)
	}
	messages := f.model.requests[2].Messages
	if channels, read := messages[len(messages)-2].Content, messages[len(messages)-1].Content; !strings.Contains(channels, "#행사") || !strings.Contains(read, "메시지가 없습니다") {
		t.Fatalf("%q %q", channels, read)
	}
	if f.discord.texts() != "가평이요" {
		t.Fatal(f.discord.texts())
	}
}

func TestChannelAndDMTogether(t *testing.T) {
	f := setup(t, Config{DMUserID: "1"}, call("pass", `{}`), call("pass", `{}`), say("디엠 답"))
	dm := func(m *discordgo.Message) { m.ChannelID, m.GuildID = "500", "" }
	f.receive("다른 사람의 DM", dm, func(m *discordgo.Message) { m.Author.ID = "2" })
	if len(f.model.requests) != 0 {
		t.Fatal("answered someone else's DM")
	}
	// The same person may be ignored in the channel but not in the DM.
	f.receive("채널 잡담")
	if len(f.model.requests) != 1 || strings.Contains(f.model.requests[0].Messages[0].Content, "private DM") || f.discord.texts() != "" {
		t.Fatalf("requests=%d %q", len(f.model.requests), f.discord.texts())
	}
	f.receive("엠티 어디죠", dm)
	messages := f.model.requests[1].Messages
	if !strings.Contains(messages[0].Content, "private DM") || strings.Contains(messages[1].Content, "채널 잡담") || f.discord.texts() != "디엠 답" {
		t.Fatalf("%+v %q", messages, f.discord.texts())
	}
}

func TestLongMemoryIsTidied(t *testing.T) {
	ctx, store := context.Background(), &volatile{}
	seed := &memory{store: store}
	for i := range tidyAbove {
		if _, err := seed.add(ctx, fmt.Sprintf("사실 %d번", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	seed.notes[0].Feedback = true // Written by an older version.
	if err := seed.save(ctx, seed.notes); err != nil {
		t.Fatal(err)
	}
	saved := func() string {
		data, _ := store.Get(ctx, memoryKey)
		return string(data)
	}
	var f *fixture
	plan := func(llm.Request) (llm.Message, error) {
		// Changes made while the model works must survive.
		if _, err := f.memory.add(ctx, "그 사이 저장"); err != nil {
			t.Error(err)
		}
		if err := f.memory.remove(ctx, 9); err != nil {
			t.Error(err)
		}
		return write("```json\n{\"merge\":[{\"ids\":[1,2,3],\"text\":\"합친 기억\"},{\"ids\":[8,9],\"text\":\"잊은 기억\"},{\"ids\":[4],\"text\":\" \"}],\"drop\":[5,6,999]}\n```")(llm.Request{})
	}
	f = setup(t, Config{Store: store}, call("pass", `{}`), call("remember", `{"text":"새 사실"}`, "pass", `{}`), plan)
	f.receive("안녕")
	if len(f.model.requests) != 1 {
		t.Fatal("tidied a list within the limit")
	}
	f.receive("총무 바뀌었어요")
	if len(f.model.requests) != 3 || !strings.Contains(f.model.input(2), "[피드백] 사실 1번") {
		t.Fatalf("%d calls", len(f.model.requests))
	}
	notes := saved()
	for text, want := range map[string]bool{"합친 기억": true, "새 사실": true, "그 사이 저장": true, "사실 4번": true, "사실 8번": true,
		"사실 1번": false, "사실 3번": false, "사실 5번": false, "잊은 기억": false, "사실 9번": false} {
		if strings.Contains(notes, `"`+text+`"`) != want {
			t.Errorf("%s: want %t in %s", text, want, notes)
		}
	}
	if backup, _ := store.Get(ctx, backupKey); !strings.Contains(string(backup), `"사실 1번"`) {
		t.Error("no backup")
	}
}

func TestFailedTidyKeepsMemory(t *testing.T) {
	ctx, store := context.Background(), &volatile{}
	seed := &memory{store: store}
	for i := range tidyAbove + 1 {
		if _, err := seed.add(ctx, fmt.Sprint("사실 ", i)); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := store.Get(ctx, memoryKey)
	pass := call("pass", `{}`)
	for name, reply := range map[string]step{"error": fail, "text": write("못 하겠어요"), "nothing": write(`{"merge":[],"drop":[]}`)} {
		f := setup(t, Config{Store: store}, pass, reply, pass)
		f.receive("안녕")
		f.receive("또 안녕")
		// It is not retried on every message.
		if after, _ := store.Get(ctx, memoryKey); string(after) != string(before) || len(f.model.requests) != 3 {
			t.Errorf("%s: %d calls, changed=%t", name, len(f.model.requests), string(after) != string(before))
		}
	}
}

type brokenStore struct{ puts int }

func (b *brokenStore) Get(context.Context, string) ([]byte, error) { return nil, errors.New("down") }
func (b *brokenStore) Put(context.Context, string, []byte) error   { b.puts++; return nil }

func TestUnreadableMemoryIsNeverOverwritten(t *testing.T) {
	store := &brokenStore{}
	f := setup(t, Config{Store: store}, call("remember", `{"text":"x"}`))
	f.receive("기억해줘")
	if store.puts != 0 || !strings.Contains(f.model.input(1), "읽지 못했습니다") {
		t.Fatalf("puts=%d %q", store.puts, f.model.input(1))
	}
}

type fakeCode struct{ modes []string }

func (f *fakeCode) Create(context.Context, string) (string, error) {
	f.modes = append(f.modes, "write")
	return "s", nil
}
func (f *fakeCode) CreateReadOnly(context.Context, string) (string, error) {
	f.modes = append(f.modes, "read")
	return "s", nil
}
func (f *fakeCode) Ask(_ context.Context, _, _, text string) (string, error) {
	return "답:" + text, nil
}
func (f *fakeCode) Interrupt(context.Context, string) error { return nil }

func TestCodeAgentPublishesOnlyWhenCalled(t *testing.T) {
	code := &fakeCode{}
	publish := call("ask_code_agent", `{"request":"리뷰","publish":true}`)
	f := setup(t, Config{Code: code}, publish, call("ask_code_agent", `{"request":"q"}`), call("pass", `{}`), publish, say("끝"))
	f.receive("PR 봐야 하는데")
	if !strings.Contains(f.model.input(1), "직접 불러") || f.model.input(2) != "답:q" {
		t.Fatalf("%q %q", f.model.input(1), f.model.input(2))
	}
	f.receive("리뷰 달아줘", mention)
	if strings.Join(code.modes, ",") != "read,write" {
		t.Fatal(code.modes)
	}
	if f.discord.typing == 0 {
		t.Fatal("no typing indicator while working on a direct request")
	}
}

func TestLooksThroughDiscord(t *testing.T) {
	f := setup(t, Config{}, call("discord_channels", `{}`), call("discord_search", `{"words":"엠티","link":"401","from":"2026-12-01","to":"2026-12-23"}`), call("discord_search", `{}`))
	f.receive("엠티 어디로 정했죠")
	if got := f.model.input(1); !strings.Contains(got, "#행사") || !strings.Contains(got, "#엠티 (#행사)") || strings.Contains(got, "비밀") || strings.Contains(got, "숨은") || strings.Contains(got, "음성") {
		t.Fatal(got)
	}
	if got := f.model.input(2); !strings.Contains(got, "#행사 > 엠티") || !strings.Contains(got, "가평") || !strings.Contains(got, "/g/401/7") || !strings.Contains(got, "offset=25") {
		t.Fatal(got)
	}
	if !strings.Contains(f.discord.searched, "channel_id=401") || !strings.Contains(f.discord.searched, "min_id=") || !strings.Contains(f.discord.searched, "max_id=") {
		t.Fatal(f.discord.searched)
	}
	if got := f.model.input(3); !strings.Contains(got, "하나는 필요합니다") {
		t.Fatal(got)
	}
}

func TestDiscordReadStaysInServer(t *testing.T) {
	f := setup(t, Config{}, call("discord_read", `{"link":"https://discord.com/channels/42/555"}`))
	f.discord.guild = "other"
	f.receive("이 링크 뭐예요")
	if !strings.Contains(f.model.input(1), "이 서버의 채널이 아닙니다") {
		t.Fatal(f.model.input(1))
	}
}

type transport func(*http.Request) (int, string)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// fakeNotion serves a meeting database with one page per date and body.
func fakeNotion(t *testing.T, bodies map[string]string) *notion.Client {
	t.Helper()
	id := func(date string) string { return "00000000-0000-0000-0000-0000" + strings.ReplaceAll(date, "-", "") }
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = transport(func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/query") {
			var query struct {
				Filter struct {
					And []struct {
						Date map[string]string `json:"date"`
					} `json:"and"`
				} `json:"filter"`
			}
			_ = json.NewDecoder(r.Body).Decode(&query)
			var rows []string
			for _, date := range []string{"2026-12-30", "2026-12-16", "2026-12-09", "2026-11-25"} {
				inside := bodies[date] != ""
				for _, f := range query.Filter.And {
					inside = inside && (f.Date["on_or_after"] == "" || date >= f.Date["on_or_after"]) && (f.Date["on_or_before"] == "" || date <= f.Date["on_or_before"])
				}
				if inside {
					rows = append(rows, fmt.Sprintf(`{"id":%q,"url":"https://notion.so/%s","last_edited_time":"2026-12-01T00:00:00Z","properties":{"이름":{"type":"title","title":[{"plain_text":"정기회의"}]},"Date":{"type":"date","date":{"start":%q}}}}`, id(date), date, date))
				}
			}
			return 200, `{"results":[` + strings.Join(rows, ",") + `]}`
		}
		if strings.HasPrefix(r.URL.Path, "/v1/data_sources/") {
			return 200, `{"id":"db","title":[{"plain_text":"운영 회의록"}],"properties":{"이름":{"type":"title"},"Date":{"type":"date"}}}`
		}
		for date, body := range bodies {
			if strings.HasPrefix(r.URL.Path, "/v1/blocks/"+id(date)) {
				if body == "ERROR" {
					return 403, `{"code":"restricted_resource","message":"no access"}`
				}
				text, _ := json.Marshal(body)
				return 200, `{"results":[{"id":"h","type":"heading_1","heading_1":{"rich_text":[{"plain_text":"안건"}]}},{"id":"b","type":"paragraph","paragraph":{"rich_text":[{"plain_text":` + string(text) + `}]}}]}`
			}
		}
		return 404, `{"code":"object_not_found"}`
	})
	return notion.New("t")
}

func TestWalksMeetingNotesUntilAnswerIsFoundOrRuledOut(t *testing.T) {
	long := strings.Repeat("다른 안건 이야기. ", 5)
	client := fakeNotion(t, map[string]string{"2026-12-30": "-", "2026-12-16": "ERROR", "2026-12-09": long, "2026-11-25": "MT 숙소는 가평으로 결정, 담당은 홍길동. " + long})
	f := setup(t, Config{Notion: client, MeetingDatabase: "11111111111111111111111111111111"},
		call("notion_list", `{"from":"2026-12-01","to":"2026-12-31"}`),
		call("notion_find", `{"words":["mt","엠티"],"from":"2026-12-01","to":"2026-12-31"}`),
		call("notion_find", `{"words":["mt","엠티"],"from":"2026-11-01","to":"2026-11-30"}`),
		say("가평이에요"))
	f.receive("MT 숙소 어디로 했죠?")
	for i, wants := range map[int][]string{
		1: {"운영 회의록", "3개\n", "2026-12-30(아직 안 지난 날짜)", "2026-12-09 | 정기회의"},
		2: {"페이지 3개 중 2개를 읽었고, 0개에서", "읽지 못함: 2026-12-16 정기회의", "템플릿일 수 있음): 2026-12-30 정기회의\n"},
		3: {"페이지 1개 중 1개를 읽었고, 1개에서", "2026-11-25 정기회의 https://notion.so/2026-11-25", "가평으로 결정"},
	} {
		for _, want := range wants {
			if got := f.model.input(i); !strings.Contains(got, want) {
				t.Errorf("step %d: %q missing in\n%s", i, want, got)
			}
		}
	}
	if f.discord.texts() != "가평이에요" {
		t.Fatal(f.discord.texts())
	}
}

func TestNotionIsReadOnlyByDefault(t *testing.T) {
	for _, writable := range []bool{false, true} {
		f := setup(t, Config{Notion: notion.New("t"), NotionWrite: writable})
		f.receive("안녕")
		request := f.model.requests[0]
		offered := slices.ContainsFunc(request.Tools, func(tool llm.Tool) bool { return tool.Name == "notion_append" })
		if system := request.Messages[0].Content; offered != writable || strings.Contains(system, promptReadOnly) == writable || strings.Contains(system, promptWrite) != writable {
			t.Errorf("writable=%t offered=%t", writable, offered)
		}
	}
}

func TestGitHubToolRequiresDirectCall(t *testing.T) {
	// An empty resource is refused by the reader before any request is made.
	read := call("github_read", `{"resource":"","repo":"dicoco"}`)
	var f *fixture
	f = setup(t, Config{GitHub: &githubauth.Reader{}}, func(r llm.Request) (llm.Message, error) {
		if !slices.ContainsFunc(r.Tools, func(tool llm.Tool) bool { return tool.Name == "github_read" }) {
			t.Error("github_read is not offered before a call")
		}
		return read(r)
	}, func(r llm.Request) (llm.Message, error) {
		// Someone calls while the agent is already working.
		f.onMessage(bot, f.message("dicoco 커밋 몇 개야?", mention))
		return call("discord_channels", `{}`)(r)
	}, read, say("네"))
	f.receive("MT 언제죠")
	if got := f.model.input(1); !strings.Contains(got, "직접 불러 요청했을 때만") {
		t.Fatalf("read without being called: %q", got)
	}
	if got := f.model.input(3); strings.Contains(got, "직접 불러 요청했을 때만") || got == "" {
		t.Fatalf("refused after being called: %q", got)
	}
}

func TestToolSchemasAreValidJSON(t *testing.T) {
	f := setup(t, Config{Notion: notion.New("t"), NotionWrite: true, Code: &fakeCode{}, GitHub: &githubauth.Reader{}})
	names := map[string]bool{}
	for _, tool := range (&turn{h: f.Handler, r: &room{}, called: true}).tools() {
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil || names[tool.Name] || tool.Run == nil {
			t.Errorf("%s: %v", tool.Name, err)
		}
		names[tool.Name] = true
		for _, name := range schema.Required {
			if schema.Properties[name] == nil {
				t.Errorf("%s: required %s is not defined", tool.Name, name)
			}
		}
		// Writes must never run in parallel.
		if strings.Contains(tool.Description, "Only when a person") != (strings.HasPrefix(tool.Name, "notion_") && tool.Serial) {
			t.Errorf("%s: serial=%v", tool.Name, tool.Serial)
		}
	}
}
