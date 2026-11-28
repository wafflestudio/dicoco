# Repository Guide

## Overview

This repository contains the Wafflestudio Go Discord bot built with `discordgo`.
Besides regular Discord features, it can run an OpenCode-based research agent
(`AGENT_ENABLED=true`) and ships a separate operations TODO reminder executable
that runs as a CronJob.

## Structure

- `cmd/bot/main.go`: Discord bot entry point.
- `cmd/ops-reminder/main.go`: operations TODO reminder entry point, run by a CronJob.
- `cmd/gh/main.go`: `gh` wrapper installed in the agent image; rejects unsupported argv before calling the real CLI.
- `internal/app`: application lifecycle and feature registration.
- `internal/config`: environment and secret-file configuration.
- `internal/discord`: Discord session wrapper and gateway intents.
- `internal/feature/...`: independent bot features and event handlers. Features may be grouped (for example `admin/notion`, `reference/github_pr`); `reference` and `deprecated` keep sources that are not all registered.
- `internal/feature/opsreminder`: reminder logic used only by `cmd/ops-reminder`, not registered in the bot.
- `internal/opencode`: OpenCode server process and HTTP client; `agent.md` is the embedded agent system prompt.
- `internal/githubauth`: GitHub App installation tokens for the agent's `gh`.
- `internal/ghguard`: `gh` argument allowlist shared by `cmd/gh`.
- `internal/monitor`: process memory monitoring.
- `docs/`: operating guides (`agent.md`, `ops-todo-reminder.md`).

## Commands

- Run tests with `go test ./...`.
- Run static checks with `go vet ./...`.
- Check that all executables compile with `go build ./cmd/...` (multiple packages produce no binaries; build one, such as `go build ./cmd/bot`, to get an executable).
- Format changed Go files with `gofmt`.

## Conventions

- Add new bot behavior as a package under `internal/feature` and register it in `internal/app/app.go`. Standalone jobs get their own `cmd/<name>` instead.
- Update the matching guide in `docs/` when changing deployment, secrets, or environment variables.
- Prefer the Go standard library and do not add third-party dependencies only for convenience.
- Add an external dependency only when implementing the same behavior with the standard library would be substantially more complex or error-prone, as is the case with `discordgo`.
