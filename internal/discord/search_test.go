package discord

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type requester func(string) ([]byte, error)

func (f requester) RequestWithBucketID(_, url string, _ any, _ string, _ ...discordgo.RequestOption) ([]byte, error) {
	return f(url)
}

func TestSearchMessagesWaitsForIndex(t *testing.T) {
	var urls []string
	r := requester(func(url string) ([]byte, error) {
		urls = append(urls, url)
		if len(urls) == 1 {
			return nil, &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusAccepted}, ResponseBody: []byte(`{"code":110000,"retry_after":0.01}`)}
		}
		return []byte(`{"total_results":7,"messages":[[{"id":"1","content":"엠티","author":{"id":"2"}}],[{"id":"3"}]],"threads":[{"id":"4","name":"t"}]}`), nil
	})
	after := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	result, err := SearchMessages(context.Background(), r, "9", Search{Content: "엠티 장소", ChannelID: "5", After: after, Offset: 25})
	if err != nil || len(urls) != 2 || result.Total != 7 || len(result.Messages) != 1 || result.Threads[0].Name != "t" {
		t.Fatalf("%+v %v %v", result, err, urls)
	}
	u, err := url.Parse(urls[1])
	if err != nil || !strings.HasSuffix(u.Path, "/guilds/9/messages/search") {
		t.Fatal(urls[1], err)
	}
	q := u.Query()
	created, err := discordgo.SnowflakeTimestamp(q.Get("min_id"))
	if err != nil || !created.Equal(after) || q.Get("content") != "엠티 장소" || q.Get("channel_id") != "5" || q.Get("offset") != "25" || q.Has("max_id") {
		t.Fatal(q, created, err)
	}
}
