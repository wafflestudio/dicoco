package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestChannelMentionReadsRecentChannelMessages(t *testing.T) {
	h, d, _ := testHandler(t)
	d.history = []*discordgo.Message{{ID: "9", Content: "배포가 왜 실패했지", Author: &discordgo.User{ID: "human", Username: "민수"}}}
	h.handle(d, "bot", event("10", "channel", "guild", "<@bot> 이거 봐줘", true))
	if len(d.limits) != 1 || d.limits[0] != channelContextLimit {
		t.Fatalf("channel context limit: %v", d.limits)
	}
	if len(h.state.Requests) != 1 || !strings.Contains(h.state.Requests[0].Context, "배포가 왜 실패했지") || h.state.Requests[0].ThreadID != "channel" {
		t.Fatalf("channel context missing: %+v", h.state.Requests)
	}
}

func TestMentionOnlyUsesContextOrAsksForText(t *testing.T) {
	h, d, _ := testHandler(t)
	h.handle(d, "bot", event("1", "channel", "guild", "<@bot>", true))
	if len(h.state.Requests) != 0 || len(d.sent) != 1 || !strings.Contains(d.sent[0], "멘션 뒤에") {
		t.Fatalf("mention without context must ask for text: %v", d.sent)
	}
	d.history = []*discordgo.Message{{ID: "2", Content: "PR 리뷰 좀", Author: &discordgo.User{ID: "human"}}}
	h.handle(d, "bot", event("3", "channel", "guild", "<@bot>", true))
	if len(h.state.Requests) != 1 || h.state.Requests[0].Text != mentionOnlyRequest || !strings.Contains(h.state.Requests[0].Context, "PR 리뷰 좀") {
		t.Fatalf("mention-only request: %+v", h.state.Requests)
	}
}

func TestReplyIncludesReferencedMessage(t *testing.T) {
	h, d, _ := testHandler(t)
	m := event("5", "channel", "guild", "<@bot> 이 링크 확인", true)
	m.ReferencedMessage = &discordgo.Message{ID: "1", Content: "https://github.com/wafflestudio/x/pull/1", Author: &discordgo.User{ID: "human"}}
	h.handle(d, "bot", m)
	if !strings.Contains(h.state.Requests[0].Context, "wafflestudio/x/pull/1") {
		t.Fatal("referenced message missing from context")
	}
}

func TestVoiceChannelContinuesInPlace(t *testing.T) {
	h, d, e := testHandler(t)
	d.channels = map[string]*discordgo.Channel{"voice": {ID: "voice", Name: "회의실", Type: discordgo.ChannelTypeGuildVoice, GuildID: "guild"}}
	d.history = []*discordgo.Message{{ID: "1", Content: "earlier", Author: &discordgo.User{ID: "human"}}}
	h.handle(d, "bot", event("2", "voice", "guild", "<@bot> first", true))
	d.history = []*discordgo.Message{
		{ID: "3", Content: "new chat", Author: &discordgo.User{ID: "human"}},
		{ID: "2", Content: "<@bot> first", Author: &discordgo.User{ID: "author"}},
	}
	h.handle(d, "bot", event("4", "voice", "guild", "<@bot> again", true))
	if len(h.state.Requests) != 2 {
		t.Fatalf("voice requests: %+v", h.state.Requests)
	}
	for _, r := range h.state.Requests {
		if r.ThreadID != "voice" || r.Location != (Location{Kind: "channel", Channel: "회의실"}) {
			t.Fatalf("voice request routing: %+v", r)
		}
	}
	if d.limits[1] != channelContextLimit || !strings.Contains(h.state.Requests[1].Context, "new chat") || strings.Contains(h.state.Requests[1].Context, "first") {
		t.Fatalf("voice followup context: limits=%v context=%s", d.limits, h.state.Requests[1].Context)
	}
	runWorker(t, h)
	awaitStatus(t, h, "4", "completed")
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.created != 1 || e.sessions[0] != e.sessions[1] {
		t.Fatalf("voice followups must share a session: %v", e.sessions)
	}
	if !strings.HasPrefix(d.sent[len(d.sent)-1], "voice:") {
		t.Fatalf("answer must go to the voice chat: %v", d.sent)
	}
}

func TestQuietChannelStartsFreshSession(t *testing.T) {
	h, d, e := testHandler(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	d.channels = map[string]*discordgo.Channel{"existing": {ID: "existing", Type: discordgo.ChannelTypeGuildPublicThread, ParentID: "channel", GuildID: "guild"}}
	runWorker(t, h)
	advance := func(d time.Duration) {
		// The worker reads the clock under h.mu after marking a request done.
		h.mu.Lock()
		now = now.Add(d)
		h.mu.Unlock()
	}
	ask := func(id, channel string) {
		t.Helper()
		h.handle(d, "bot", event(id, channel, "guild", "<@bot> question", true))
		awaitStatus(t, h, id, "completed")
	}
	ask("1", "channel")
	ask("2", "existing")
	advance(29 * time.Minute)
	ask("3", "channel")
	advance(31 * time.Minute)
	ask("4", "channel")
	ask("5", "existing")
	e.mu.Lock()
	defer e.mu.Unlock()
	want := []string{"ses_1", "ses_2", "ses_1", "ses_3", "ses_2"}
	if strings.Join(e.sessions, ",") != strings.Join(want, ",") {
		t.Fatalf("sessions = %v, want %v", e.sessions, want)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state.Threads["channel"].Location.Kind != "channel" {
		t.Fatal("fresh channel conversation lost its location")
	}
}
