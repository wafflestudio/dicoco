package githubpr

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
)

var wafflestudioPRRegex = regexp.MustCompile(`github\.com/wafflestudio/([A-Za-z0-9_.-]+)/pull/([0-9]+)`)

// Reviewer queues an automatic GitHub review of a PR URL and reports whether it was queued.
type Reviewer interface {
	QueueReview(id, prURL string) bool
}

type Handler struct {
	reviewer Reviewer
}

// New returns a handler that detects wafflestudio PR URLs in server messages.
// With a nil reviewer it only logs them.
func New(reviewer Reviewer) *Handler {
	return &Handler{reviewer: reviewer}
}

func (h *Handler) Register(session *discordgo.Session) {
	session.AddHandler(h.onMessageCreate)
}

type reactor interface {
	MessageReactionAdd(string, string, string, ...discordgo.RequestOption) error
}

func (h *Handler) onMessageCreate(session *discordgo.Session, message *discordgo.MessageCreate) {
	botID := ""
	if session.State != nil && session.State.User != nil {
		botID = session.State.User.ID
	}
	h.handle(session, botID, message)
}

func (h *Handler) handle(s reactor, botID string, message *discordgo.MessageCreate) {
	if message == nil || message.Message == nil || message.Author == nil || message.Author.Bot || message.WebhookID != "" {
		return
	}
	urls := extractPRURLs(message.Content)
	for _, url := range urls {
		log.Printf("[github_pr] detected PR URL: %s", url)
	}
	// Reviews are for links shared in the server. A message that mentions the
	// bot is already an explicit agent request, so do not review it twice.
	if h.reviewer == nil || len(urls) == 0 || message.GuildID == "" || mentions(message, botID) {
		return
	}
	queued := false
	for i, url := range urls {
		if h.reviewer.QueueReview(message.ID+"_pr"+strconv.Itoa(i), "https://"+url) {
			log.Printf("[github_pr] queued automatic review: %s", url)
			queued = true
		}
	}
	if queued {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.MessageReactionAdd(message.ChannelID, message.ID, "👀", discordgo.WithContext(ctx)); err != nil {
			log.Printf("[github_pr] acknowledge automatic review for message %s: %v", message.ID, err)
		}
	}
}

func mentions(message *discordgo.MessageCreate, botID string) bool {
	if botID == "" {
		return false
	}
	for _, user := range message.Mentions {
		if user != nil && user.ID == botID {
			return true
		}
	}
	return false
}

func extractPRURLs(content string) []string {
	matches := wafflestudioPRRegex.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(matches))
	urls := make([]string, 0, len(matches))
	for _, match := range matches {
		if len(match) < 3 {
			continue
		}
		canonicalURL := fmt.Sprintf("github.com/wafflestudio/%s/pull/%s", match[1], match[2])
		if _, ok := seen[canonicalURL]; ok {
			continue
		}
		seen[canonicalURL] = struct{}{}
		urls = append(urls, canonicalURL)
	}
	return urls
}
