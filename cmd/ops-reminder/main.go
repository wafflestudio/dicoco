package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/wafflestudio/dicoco/internal/feature/opsreminder"
)

// Leave time for the terminal log before Kubernetes enforces the 30-minute deadline.
const runTimeout = 25 * time.Minute

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	send := flag.Bool("send", false, "write verified Notion state and post eligible reminders; default is read-only dry run")
	testLimit := flag.Int("test-limit", 0, "analyze only this many recent candidates and label any post as a limited test (1-10)")
	mode := flag.String("mode", "daily", "run mode: daily, notion-sync, d1, or meeting-followup")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	cfg, err := opsreminder.LoadConfig(time.Now(), !*send)
	if err != nil {
		slog.Error("operations reminder configuration failed", "stage", "config", "error", err)
		os.Exit(1)
	}
	if *testLimit < 0 || *testLimit > 10 {
		fmt.Fprintln(os.Stderr, "-test-limit must be between 0 and 10")
		os.Exit(2)
	}
	cfg.TestLimit = *testLimit
	if (*mode == "daily" || *mode == "notion-sync") && *send && *testLimit > 0 {
		fmt.Fprintln(os.Stderr, "daily mode does not allow partial Notion writes with -test-limit")
		os.Exit(2)
	}
	if *mode != "daily" && *mode != "notion-sync" && *mode != "d1" && *mode != "meeting-followup" {
		fmt.Fprintln(os.Stderr, "-mode must be daily, notion-sync, d1, or meeting-followup")
		os.Exit(2)
	}
	cfg.Mode = *mode
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	result, err := opsreminder.Run(ctx, cfg)
	// Dry-run output includes task metadata, not raw source text or credentials.
	if !*send {
		b, _ := json.MarshalIndent(result, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("source=%s target=%s collected=%d created_tasks=%d checked_tasks=%d model_failures=%d eligible=%d already_sent=%d sent=%d\n", result.SourceMeetingDate, result.NextMeetingDate, result.Collected, result.CreatedTasks, result.CheckedTasks, result.ModelFailures, result.Eligible, result.AlreadySent, result.Sent)
	}
	if err != nil {
		stage, elapsed := "run", time.Since(started)
		var failure *opsreminder.StageError
		if errors.As(err, &failure) {
			stage, elapsed, err = failure.Stage, failure.Elapsed, failure.Err
		}
		slog.Error("operations reminder failed", "stage", stage, "mode", cfg.Mode, "elapsed_ms", elapsed.Milliseconds(), "error", err)
		os.Exit(1)
	}
}
