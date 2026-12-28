package opsagent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/llm"
)

// remindAt plays a call that schedules a reminder from message id.
func remindAt(at, id string) step {
	return call("remind", `{"at":"`+at+`","text":"카드 받았는지 확인","message_id":"#`+id+`"}`)
}

func (f *fixture) at(value string) {
	at, err := time.ParseInLocation(reminderInput, value, kst)
	if err != nil {
		panic(err)
	}
	f.now = func() time.Time { return at }
}

func (f *fixture) tick() {
	f.remindDue(bot)
	f.Wait()
}

func TestReminderRepliesAndPings(t *testing.T) {
	store := &volatile{}
	f := setup(t, Config{Store: store}, remindAt("2026-12-25 10:00", "1001"), say("12월 25일(금) 10시에 알려드릴게요"))
	f.receive("금요일에 카드 받았는지 다시 물어봐줘", mention)
	if got := f.model.input(1); !strings.Contains(got, "1번으로 예약했습니다: 2026-12-25(금) 10:00") {
		t.Fatal(got)
	}
	f.tick()
	if len(f.discord.sent) != 1 {
		t.Fatal("sent before its time")
	}

	// It survives a restart and is sent once.
	g := setup(t, Config{Store: store}, say("<@1> 카드 받으셨어요?"))
	g.at("2026-12-25 10:00")
	g.tick()
	g.tick()
	if len(g.discord.sent) != 1 {
		t.Fatalf("%q", g.discord.texts())
	}
	m := g.discord.sent[0]
	if m.Content != "<@1> 카드 받으셨어요?" || m.Reference == nil || m.Reference.MessageID != "1001" || len(m.AllowedMentions.Users) != 1 || m.AllowedMentions.Users[0] != "1" || len(m.AllowedMentions.Parse) != 0 {
		t.Fatalf("%+v", m)
	}
	if got := g.model.input(0); !strings.Contains(got, "알릴 내용: 카드 받았는지 확인") || !strings.Contains(got, "봇이 한 말") {
		t.Fatal(got)
	}
	if data, _ := store.Get(context.Background(), remindersKey); string(data) != "[]" {
		t.Fatalf("left in the store: %s", data)
	}
}

func TestReminderIsSentWithoutTheModel(t *testing.T) {
	for name, steps := range map[string][]step{
		"model down": {fail, fail, fail, fail, fail, fail},
		"silent":     {call("pass", `{}`)},
		"plain text": {write("음"), write("음")},
	} {
		f := setup(t, Config{})
		if _, err := f.reminders.add(context.Background(), reminder{At: f.now(), Guild: "g", Channel: "200", Message: "5", User: "1", Text: "예약금 입금"}); err != nil {
			t.Fatal(err)
		}
		f.model.steps = steps
		f.tick()
		if got := f.discord.texts(); got != "<@1> 부탁하신 알림이에요: 예약금 입금" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestReminderRetriesUnsentAndRemovesSent(t *testing.T) {
	store := &faulty{}
	f := setup(t, Config{Store: store}, say("알림"))
	if _, err := f.reminders.add(context.Background(), reminder{At: f.now(), Guild: "g", Channel: channel, Message: "5", User: "1", Text: "입금"}); err != nil {
		t.Fatal(err)
	}
	f.discord.sendErr = errors.New("discord down")
	f.tick()
	calls := len(f.model.requests)
	f.discord.sendErr, store.err = nil, errors.New("kv down")
	f.tick()
	f.tick()
	if len(f.discord.sent) != 1 || len(f.model.requests) != calls {
		t.Fatalf("%q, %d more model calls", f.discord.texts(), len(f.model.requests)-calls)
	}
	store.err = nil
	f.tick()
	if items, err := f.reminders.list(context.Background()); err != nil || len(items) != 0 || len(f.discord.sent) != 1 {
		t.Fatalf("%v %v %q", items, err, f.discord.texts())
	}
	// One that can never be sent is given up a day later.
	if _, err := f.reminders.add(context.Background(), reminder{At: f.now(), Guild: "g", Channel: channel, Message: "5", User: "1", Text: "입금"}); err != nil {
		t.Fatal(err)
	}
	f.discord.sendErr = errors.New("no such channel")
	f.at("2026-12-25 10:00")
	f.tick()
	if items, _ := f.reminders.list(context.Background()); len(items) != 0 {
		t.Fatalf("%v", items)
	}
}

func TestReminderLimits(t *testing.T) {
	f := setup(t, Config{DMUserID: "1"},
		remindAt("2026-12-25 10:00", "1001"), call("reminders", `{"cancel":1}`), call("pass", `{}`), // not called
		remindAt("2026-12-22 10:00", "1002"), remindAt("금요일", "1002"), remindAt("2026-12-25 10:00", "1002"), say("네"), // called
		remindAt("2026-12-26 10:00", "1003"), say("네"), // in a DM
		call("reminders", `{}`), call("reminders", `{"cancel":2}`), call("reminders", `{"cancel":1}`), say("취소했어요"))
	f.receive("금요일에 봐요")
	f.receive("다시 알려줘", mention)
	f.receive("다시 알려줘", func(m *discordgo.Message) { m.ChannelID, m.GuildID = "500", "" })
	f.receive("예약 취소해줘", mention)
	for i, want := range map[int]string{1: "직접 부른", 2: "직접 불러", 4: "지난 시간", 5: "형식이어야", 6: "1번으로", 8: "2번으로", 10: "1번, 2026-12-25(금) 10:00", 11: "2번 예약이 없습니다", 12: "취소했습니다"} {
		if got := f.model.input(i); !strings.Contains(got, want) {
			t.Errorf("request %d: %q, want %q", i, got, want)
		}
	}
	if strings.Contains(f.model.input(10), "2번") {
		t.Error("the channel sees a reminder asked for in a DM")
	}
	if items, err := f.reminders.list(context.Background()); err != nil || len(items) != 1 || items[0].Guild != "" {
		t.Fatalf("%+v %v", items, err)
	}
}

func TestMessagesDuringReminderGetTheirOwnTurn(t *testing.T) {
	var f *fixture
	f = setup(t, Config{}, func(r llm.Request) (llm.Message, error) {
		f.onMessage(bot, f.message("총무 누구야", mention))
		return say("입금하셨어요?")(r)
	}, say("홍길동님이요"))
	if _, err := f.reminders.add(context.Background(), reminder{At: f.now(), Guild: "g", Channel: channel, Message: "5", User: "1", Text: "입금"}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if got := f.discord.texts(); got != "<@1> 입금하셨어요?\n홍길동님이요" || !strings.Contains(f.model.input(1), "총무 누구야") {
		t.Fatalf("%q", got)
	}
}

// faulty is a store whose writes can fail.
type faulty struct {
	volatile
	err error
}

func (s *faulty) Put(ctx context.Context, key string, value []byte) error {
	if s.err != nil {
		return s.err
	}
	return s.volatile.Put(ctx, key, value)
}
