package githubpr

import (
	"reflect"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type fakeReviewer struct{ queued []string }

func (r *fakeReviewer) QueueReview(id, url string) bool {
	r.queued = append(r.queued, id+" "+url)
	return true
}

type fakeReactor struct{ reactions []string }

func (r *fakeReactor) MessageReactionAdd(channel, message, emoji string, opts ...discordgo.RequestOption) error {
	r.reactions = append(r.reactions, message+emoji)
	return nil
}

func message(guild, content string, mentionBot bool) *discordgo.MessageCreate {
	m := &discordgo.MessageCreate{Message: &discordgo.Message{ID: "m", ChannelID: "c", GuildID: guild, Content: content, Author: &discordgo.User{ID: "u"}}}
	if mentionBot {
		m.Mentions = []*discordgo.User{{ID: "bot"}}
	}
	return m
}

func TestHandleQueuesReviews(t *testing.T) {
	reviewer, reactor := &fakeReviewer{}, &fakeReactor{}
	h := New(reviewer)
	h.handle(reactor, "bot", message("g", "https://github.com/wafflestudio/a/pull/1 https://github.com/wafflestudio/b/pull/2", false))
	want := []string{"m_pr0 https://github.com/wafflestudio/a/pull/1", "m_pr1 https://github.com/wafflestudio/b/pull/2"}
	if !reflect.DeepEqual(reviewer.queued, want) || !reflect.DeepEqual(reactor.reactions, []string{"m👀"}) {
		t.Fatalf("queued=%v reactions=%v", reviewer.queued, reactor.reactions)
	}
}

func TestHandleSkipsMentionsDMsAndBots(t *testing.T) {
	reviewer, reactor := &fakeReviewer{}, &fakeReactor{}
	h := New(reviewer)
	url := "https://github.com/wafflestudio/a/pull/1"
	h.handle(reactor, "bot", message("g", "<@bot> "+url, true))
	h.handle(reactor, "bot", message("", url, false))
	bot := message("g", url, false)
	bot.Author.Bot = true
	h.handle(reactor, "bot", bot)
	h.handle(reactor, "bot", message("g", "no link", false))
	New(nil).handle(reactor, "bot", message("g", url, false))
	if len(reviewer.queued) != 0 || len(reactor.reactions) != 0 {
		t.Fatalf("queued=%v reactions=%v", reviewer.queued, reactor.reactions)
	}
}
