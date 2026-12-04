package agent

import (
	"github.com/wafflestudio/dicoco/internal/ghguard"
	"strings"
	"testing"
	"time"
)

func TestQueueReviewDedupAndLimit(t *testing.T) {
	h, _, _ := testHandler(t)
	now := time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	url := "https://github.com/wafflestudio/dicoco/pull/1"
	if !h.QueueReview("m1_pr0", url) {
		t.Fatal("first review was not queued")
	}
	if h.QueueReview("m2_pr0", url) {
		t.Fatal("repeated PR within the window was queued")
	}
	for i := 2; i <= maxPendingReviews; i++ {
		if !h.QueueReview("m"+string(rune('0'+i))+"_pr", "https://github.com/wafflestudio/dicoco/pull/"+string(rune('0'+i))) {
			t.Fatalf("review %d was not queued", i)
		}
	}
	if h.QueueReview("over", "https://github.com/wafflestudio/dicoco/pull/9") {
		t.Fatal("reviews beyond the pending limit were queued")
	}
	now = now.Add(reviewRepeatWindow)
	h.mu.Lock()
	h.state.Requests = nil
	h.mu.Unlock()
	if !h.QueueReview("m9_pr0", url) {
		t.Fatal("PR was not queued again after the window")
	}
}

func TestMentionsRunBeforeReviewsAndReviewsStaySilent(t *testing.T) {
	h, d, e := testHandler(t)
	h.SetModel("test/model")
	e.started = make(chan string, 8)
	e.release = make(chan struct{})
	h.QueueReview("r1", "https://github.com/wafflestudio/dicoco/pull/1")
	h.QueueReview("r2", "https://github.com/wafflestudio/dicoco/pull/2")
	runWorker(t, h)
	if got := <-e.started; got != "r1" {
		t.Fatalf("first run=%s", got)
	}
	// A mention admitted while r1 runs must jump ahead of r2.
	h.handle(d, "bot", event("5", "channel", "guild", "<@bot> explain", true))
	e.release <- struct{}{}
	if got := <-e.started; got != "5" {
		t.Fatalf("second run=%s, want mention", got)
	}
	e.release <- struct{}{}
	if got := <-e.started; got != "r2" {
		t.Fatalf("third run=%s", got)
	}
	e.release <- struct{}{}
	awaitStatus(t, h, "r2", "completed")
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.sent) != 1 || !strings.HasPrefix(d.sent[0], "channel:answer 5") {
		t.Fatalf("reviews must not post to Discord: %v", d.sent)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.created != 3 || e.sessions[0] == e.sessions[2] {
		t.Fatalf("each review needs its own session: created=%d sessions=%v", e.created, e.sessions)
	}
	if !strings.Contains(e.texts[0], "https://github.com/wafflestudio/dicoco/pull/1") || !strings.Contains(e.texts[0], reviewMarker) || !strings.Contains(e.texts[0], "모델: test/model") {
		t.Fatal("review prompt lacks the PR URL or marker")
	}
}

func TestReviewCommandsPassGHGuard(t *testing.T) {
	url := "https://github.com/wafflestudio/dicoco/pull/1"
	for _, args := range [][]string{
		{"pr", "view", url, "--json", "state,isDraft,headRefOid"},
		{"pr", "view", url, "--json", "title,body,commits"},
		{"api", "--method", "GET", "repos/wafflestudio/dicoco/pulls/1/reviews"},
		{"pr", "review", url, "--comment", "--body", reviewMarker + "\n- `a.go:1` 문제\n_참고용 자동 리뷰 · 모델: openrouter/x · 리뷰 커밋: abc_"},
	} {
		if _, err := ghguard.Validate(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
