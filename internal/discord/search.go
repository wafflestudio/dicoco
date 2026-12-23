package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
)

// SearchLimit is the largest page Discord returns for one search.
const SearchLimit = 25

// Requester is the part of a session that sends authenticated REST requests.
type Requester interface {
	RequestWithBucketID(method, url string, data any, bucketID string, options ...discordgo.RequestOption) ([]byte, error)
}

// Search selects messages of a server. Zero fields do not filter.
type Search struct {
	Content   string
	ChannelID string
	// After is inclusive and Before exclusive.
	After, Before time.Time
	Offset        int
}

type SearchResult struct {
	Total int
	// Indexing means Discord is still indexing old messages, so some may be missing.
	Indexing bool
	Messages []*discordgo.Message // newest first
	Threads  []*discordgo.Channel // the threads that contain them
}

// SearchMessages searches the channels of a server that the bot can read.
// discordgo has no method for this endpoint yet.
func SearchMessages(ctx context.Context, r Requester, guildID string, search Search) (SearchResult, error) {
	query := url.Values{"limit": {strconv.Itoa(SearchLimit)}}
	if search.Content != "" {
		query.Set("content", search.Content)
	}
	if search.ChannelID != "" {
		query.Set("channel_id", search.ChannelID)
	}
	if !search.After.IsZero() {
		query.Set("min_id", snowflake(search.After))
	}
	if !search.Before.IsZero() {
		query.Set("max_id", snowflake(search.Before))
	}
	if search.Offset > 0 {
		query.Set("offset", strconv.Itoa(search.Offset))
	}
	endpoint := discordgo.EndpointGuild(guildID) + "/messages/search"
	for attempt := 0; ; attempt++ {
		data, err := r.RequestWithBucketID(http.MethodGet, endpoint+"?"+query.Encode(), nil, endpoint, discordgo.WithContext(ctx))
		var failure *discordgo.RESTError
		if errors.As(err, &failure) && failure.Response != nil && failure.Response.StatusCode == http.StatusAccepted {
			// The server is not indexed yet. discordgo reports this 202 as an error.
			var notReady struct {
				RetryAfter float64 `json:"retry_after"`
			}
			_ = json.Unmarshal(failure.ResponseBody, &notReady)
			if notReady.RetryAfter <= 0 {
				notReady.RetryAfter = 1 // Discord asks for a short delay here.
			}
			if attempt == 2 {
				return SearchResult{}, errors.New("Discord가 아직 검색을 준비하고 있습니다. 잠시 뒤 다시 시도하세요")
			}
			select {
			case <-ctx.Done():
				return SearchResult{}, ctx.Err()
			case <-time.After(time.Duration(min(notReady.RetryAfter, 10) * float64(time.Second))):
			}
			continue
		}
		if err != nil {
			return SearchResult{}, err
		}
		var response struct {
			Total    int                    `json:"total_results"`
			Indexing bool                   `json:"doing_deep_historical_index"`
			Messages [][]*discordgo.Message `json:"messages"`
			Threads  []*discordgo.Channel   `json:"threads"`
		}
		if err := json.Unmarshal(data, &response); err != nil {
			return SearchResult{}, fmt.Errorf("decode Discord search: %w", err)
		}
		result := SearchResult{Total: response.Total, Indexing: response.Indexing, Threads: response.Threads}
		for _, group := range response.Messages {
			for _, m := range group {
				if m != nil && m.Author != nil {
					result.Messages = append(result.Messages, m)
				}
			}
		}
		return result, nil
	}
}

// snowflake returns the smallest message ID that Discord could create at a time.
func snowflake(at time.Time) string {
	const discordEpoch = 1_420_070_400_000
	return strconv.FormatInt(max(0, at.UnixMilli()-discordEpoch)<<22, 10)
}
