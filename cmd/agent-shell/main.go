// agent-shell is the shell OpenCode runs commands with. It interprets scripts
// under the restrictions of internal/shellguard instead of starting a shell.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/wafflestudio/dicoco/internal/shellguard"
)

func main() {
	root := os.Getenv("DICOCO_SHELL_ROOT")
	if len(os.Args) != 3 || os.Args[1] != "-c" || root == "" {
		fmt.Fprintln(os.Stderr, "usage: DICOCO_SHELL_ROOT=directory agent-shell -c script")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	status, err := shellguard.Shell{Root: root, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}.Run(ctx, os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-shell:", err)
	}
	os.Exit(status)
}
