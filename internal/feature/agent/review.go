package agent

import (
	"context"
	"log"
	"strings"
	"time"
)

const (
	// reviewRepeatWindow ignores the same PR shared again shortly after it was queued.
	// The agent also skips a head SHA it already reviewed, which covers later reposts.
	reviewRepeatWindow = time.Hour
	// maxPendingReviews keeps automatic reviews from crowding out mention requests.
	maxPendingReviews = 3
	// reviewMarker identifies automatic reviews so the agent can skip a reviewed head SHA.
	reviewMarker = "<!-- dicoco-auto-review -->"
)

// SetModel names the model in automatic review footers. Empty omits it.
func (h *Handler) SetModel(model string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.model = model
}

// QueueReview queues an automatic GitHub-only review of a wafflestudio PR URL
// shared in Discord. id must be unique per shared URL (for example, the Discord
// message ID plus an index). Mention requests always run before queued reviews.
// It reports whether the review was queued.
func (h *Handler) QueueReview(id, prURL string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unavailable {
		return false
	}
	now := h.now()
	for url, at := range h.reviewedAt {
		if now.Sub(at) >= reviewRepeatWindow {
			delete(h.reviewedAt, url)
		}
	}
	if _, recent := h.reviewedAt[prURL]; recent {
		return false
	}
	pending, reviews := 0, 0
	for _, r := range h.state.Requests {
		if r.ID == id {
			return false
		}
		if r.Status == "queued" || r.Status == "running" {
			pending++
			if r.Review != "" {
				reviews++
			}
		}
	}
	if pending >= 32 || reviews >= maxPendingReviews {
		log.Printf("[agent] skip automatic review of %s: queue is full", prURL)
		return false
	}
	h.reviewedAt[prURL] = now
	h.state.Requests = append(h.state.Requests, Request{ID: id, Review: prURL, Status: "queued"})
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return true
}

// processReview runs one automatic review in a fresh session. The agent posts
// to GitHub itself; its final answer is only logged, never sent to Discord.
func (h *Handler) processReview(ctx context.Context, r Request) bool {
	h.mu.Lock()
	model := h.model
	h.mu.Unlock()
	workCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	sessionID, err := h.engine.Create(workCtx, "PR review "+r.Review)
	var answer string
	if err == nil {
		answer, err = h.engine.Ask(workCtx, sessionID, r.ID, reviewPrompt(r.Review, model))
	}
	if err != nil {
		log.Printf("[agent] automatic review %s of %s failed: %v", r.ID, r.Review, err)
		if sessionID != "" {
			stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			stopErr := h.engine.Interrupt(stopCtx, sessionID)
			stop()
			if stopErr != nil {
				log.Printf("[agent] interrupt failed; stopping the agent queue: %v", stopErr)
				return false
			}
		}
		h.setStatus(r.ID, "failed")
		return ctx.Err() == nil
	}
	result := []rune(strings.Join(strings.Fields(answer), " "))
	if len(result) > 300 {
		result = append(result[:300], '…')
	}
	log.Printf("[agent] automatic review %s of %s finished: %s", r.ID, r.Review, string(result))
	h.setStatus(r.ID, "completed")
	return true
}

func reviewPrompt(prURL, model string) string {
	footer := "_참고용 자동 리뷰 · 리뷰 커밋: SHA_"
	if model != "" {
		footer = "_참고용 자동 리뷰 · 모델: " + model + " · 리뷰 커밋: SHA_"
	}
	return "[Automatic PR review] Review the PR shared in Discord: " + prURL + `

No person requested this; sharing the link started it. Your final answer is only logged, never posted to Discord, so leave results on GitHub only. Write anything you post to GitHub in Korean.

1. Check the state with ` + "`gh pr view URL --json state,isDraft,headRefOid`" + `. If state is not OPEN or isDraft is true, stop immediately without doing anything else.
2. In ` + "`gh api --method GET repos/wafflestudio/REPO/pulls/NUMBER/reviews`" + `, if a review body contains ` + "`" + reviewMarker + "`" + ` and its commit_id equals the current headRefOid, stop immediately without doing anything else.
3. Before reading the diff, learn the author's intent from ` + "`gh pr view URL --json title,body,commits`" + ` (the description and every commit message). A tradeoff or limitation the description or commits state on purpose, such as a relaxed check, a delayed revocation or a kept TTL, is a design decision, not a finding. Do not report it, or its direct consequences, unless the code fails to do what was stated or the effect is clearly larger than stated. If a statement in an earlier commit message was reverted by a later commit, follow the final code and the description.
4. CodeRabbit and other review bots also run on this PR. Do not summarize or describe the PR, praise it, or suggest style, naming or preference changes. Look only for issues that must be fixed before merge: real bugs, regressions, security problems or data loss the author did not intend, and changes that silently break existing callers or clients, such as a removed or moved endpoint, a changed request or response shape, or a changed config default. Report several symptoms of one cause as one issue. Drop any suspicion you could not confirm from the code and its callers.
5. If you found no such issue, post nothing to GitHub and stop immediately without doing anything else. Never post "no issues", "LGTM" or similar reviews or comments.
6. Only when at least one confirmed issue exists, post one COMMENT review with ` + "`gh pr review URL --comment --body '...'`" + `. The first line of the body is ` + "`" + reviewMarker + "`" + `. Then, for each issue, give ` + "`path:line`" + ` evidence, what is wrong and why, and a fix direction in 1-3 sentences. List at most 3 issues, most important first. The last line is exactly "` + footer + `" with SHA replaced by the reviewed head SHA.
7. Do not approve, request changes or leave line comments. Recheck headRefOid right before posting; if it changed, review the new changes before posting.`
}
