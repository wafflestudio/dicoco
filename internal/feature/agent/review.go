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
	workCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	sessionID, err := h.engine.Create(workCtx, "PR review "+r.Review)
	var answer string
	if err == nil {
		answer, err = h.engine.Ask(workCtx, sessionID, r.ID, reviewPrompt(r.Review))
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

func reviewPrompt(prURL string) string {
	return "[자동 PR 리뷰] Discord에 공유된 PR을 리뷰하세요. 대상: " + prURL + `

이 요청은 사람이 직접 한 것이 아니라 PR 링크 공유로 자동 시작되었습니다. 최종 답변은 Discord에 게시되지 않고 로그에만 남으므로, 결과는 GitHub에만 남기세요.

1. ` + "`gh pr view URL --json state,isDraft,headRefOid`" + `로 상태를 확인하세요. state가 OPEN이 아니거나 isDraft가 true면 아무것도 게시하지 말고 "skip: 상태"로 끝내세요.
2. ` + "`gh api --method GET repos/wafflestudio/REPO/pulls/NUMBER/reviews`" + `에서 본문에 ` + "`" + reviewMarker + "`" + `가 있고 commit_id가 현재 headRefOid인 리뷰가 있으면 "skip: 이미 리뷰함"으로 끝내세요.
3. 이 PR에는 CodeRabbit 등 다른 리뷰 봇도 동작합니다. PR 요약, 변경 설명, 칭찬, 스타일·네이밍·취향 제안은 쓰지 마세요. 실제 버그, 회귀, 보안 문제, 데이터 손실처럼 머지 전에 고쳐야 할 문제만 다루고, 코드와 관련 호출부로 확인하지 못한 추측은 빼세요.
4. 그런 문제가 없으면 아무것도 게시하지 말고 "no findings"로 끝내세요.
5. 있으면 ` + "`gh pr review URL --comment --body '...'`" + `로 COMMENT 리뷰를 한 번만 게시하세요. 본문 첫 줄은 ` + "`" + reviewMarker + "`" + `, 이어서 문제마다 ` + "`path:line`" + ` 근거와 무엇이 왜 문제인지, 수정 방향을 1~3문장으로 쓰세요. 문제는 중요한 순서로 최대 3개, 마지막 줄은 "리뷰 커밋: SHA"입니다.
6. 승인, 변경 요청, 줄 댓글은 하지 마세요. 게시 직전에 headRefOid를 다시 확인하고, 바뀌었으면 새 변경을 확인한 뒤 게시하세요.

마지막 답변은 skip 사유, "no findings", 또는 게시한 리뷰 링크 한 줄만 쓰세요.`
}
