package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wafflestudio/dicoco/internal/cloudkv"
	"github.com/wafflestudio/dicoco/internal/config"
	"github.com/wafflestudio/dicoco/internal/discord"
	"github.com/wafflestudio/dicoco/internal/feature/admin/notion"
	"github.com/wafflestudio/dicoco/internal/feature/agent"
	"github.com/wafflestudio/dicoco/internal/feature/emoji/tada"
	"github.com/wafflestudio/dicoco/internal/feature/ladder"
	"github.com/wafflestudio/dicoco/internal/feature/opsagent"
	"github.com/wafflestudio/dicoco/internal/feature/reference/dm"
	githubpr "github.com/wafflestudio/dicoco/internal/feature/reference/github_pr"
	"github.com/wafflestudio/dicoco/internal/feature/reference/onreaction"
	"github.com/wafflestudio/dicoco/internal/feature/scratch"
	"github.com/wafflestudio/dicoco/internal/feature/waffle"
	"github.com/wafflestudio/dicoco/internal/githubauth"
	"github.com/wafflestudio/dicoco/internal/llm"
	"github.com/wafflestudio/dicoco/internal/monitor"
	notionapi "github.com/wafflestudio/dicoco/internal/notion"
	"github.com/wafflestudio/dicoco/internal/opencode"
)

const waffleEnabled = false

func Run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go monitor.Run(ctx)

	discordClient, err := discord.NewClient(cfg.DiscordToken)
	if err != nil {
		return err
	}

	// Feature registration starts here.
	dmHandler := dm.New()
	discordClient.Register(dmHandler)
	var agentHandler *agent.Handler
	var engine *opencode.Client
	if cfg.AgentEnabled {
		var engineEnvironment []string
		if cfg.GitHubAppID != "" {
			if cfg.OpenCodeURL != "" {
				return fmt.Errorf("managed GitHub App auth requires local OpenCode; leave OPENCODE_URL unset")
			}
			gitHubApp, err := githubauth.New(cfg.GitHubAppID, cfg.GitHubPrivateKeyFile)
			if err != nil {
				return err
			}
			dir, closeAuth, err := gitHubApp.Start(ctx)
			if err != nil {
				return err
			}
			defer closeAuth()
			engineEnvironment = []string{"GH_CONFIG_DIR=" + dir, "GH_PROMPT_DISABLED=1", "GH_PAGER=cat", "GH_NO_UPDATE_NOTIFIER=1"}
		}
		if cfg.OpenRouterAPIKey != "" {
			if cfg.OpenCodeURL != "" {
				return fmt.Errorf("the agent OpenRouter key requires local OpenCode; leave OPENCODE_URL unset")
			}
			engineEnvironment = append(engineEnvironment, "OPENROUTER_API_KEY="+cfg.OpenRouterAPIKey)
		}
		if cfg.AgentShell != "" {
			engineEnvironment = append(engineEnvironment, "SHELL="+cfg.AgentShell, "DICOCO_SHELL_ROOT="+cfg.OpenCodeDirectory)
		}
		if cfg.OpenCodeURL == "" {
			var closeEngine func()
			engine, closeEngine, err = opencode.Start(ctx, cfg.OpenCodeBinary, cfg.OpenCodeDirectory, engineEnvironment...)
			if err != nil {
				return err
			}
			defer closeEngine()
		} else {
			engine, err = opencode.New(cfg.OpenCodeURL, cfg.OpenCodePassword, cfg.OpenCodeDirectory)
			if err != nil {
				return err
			}
		}
		healthCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = engine.Health(healthCtx)
		cancel()
		if err != nil {
			return err
		}
		if cfg.OpenCodeModel != "" {
			modelCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err = engine.SelectModel(modelCtx, cfg.OpenCodeModel)
			cancel()
			if err != nil {
				return fmt.Errorf("select OPENCODE_MODEL %q: %w", cfg.OpenCodeModel, err)
			}
		}
		if cfg.AgentMentions || cfg.AgentPRReview {
			agentHandler = agent.New(engine)
			agentHandler.SetModel(cfg.OpenCodeModel)
		}
		if cfg.AgentMentions {
			discordClient.Register(agentHandler)
		} else {
			log.Print("[agent] not answering mentions: AGENT_MENTIONS=false")
		}
	}
	// The operations agent must not keep the other features from starting.
	opsConfig, err := config.LoadOpsAgent()
	if err != nil {
		log.Printf("[opsagent] disabled, configuration is incomplete: %v", err)
	}
	if opsConfig != nil {
		opsHandler, stopOps := newOpsAgent(ctx, opsConfig, engine)
		// Runs before the OpenCode shutdown registered above.
		defer stopOps()
		discordClient.Register(opsHandler)
		if agentHandler != nil {
			agentHandler.Exclude(opsHandler.Handles)
		}
		dmHandler.Exclude(opsHandler.Handles)
	}
	var scratchHandler *scratch.Handler
	var waffleHandler *waffle.Handler
	if !cfg.AgentOnly {
		notionHandler, err := notion.New()
		if err != nil {
			return err
		}
		discordClient.Register(notionHandler)

		discordClient.Register(onreaction.New())
		// A nil *agent.Handler must not become a non-nil interface.
		var reviewer githubpr.Reviewer
		if agentHandler != nil && cfg.AgentPRReview {
			reviewer = agentHandler
		}
		discordClient.Register(githubpr.New(reviewer))
		discordClient.Register(tada.New())
		scratchHandler = scratch.New()
		discordClient.Register(scratchHandler)
		discordClient.Register(ladder.New(scratchHandler.Mine))
		if waffleEnabled {
			waffleHandler, err = waffle.New()
			if err != nil {
				return err
			}
			discordClient.Register(waffleHandler)
		}
	}
	// Feature registration ends here.

	if err := discordClient.Open(); err != nil {
		return err
	}

	userID, username := discordClient.User()
	log.Printf("bot connected as %s (%s)", username, userID)
	if agentHandler != nil {
		agentCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); agentHandler.Run(agentCtx) }()
		defer func() { cancel(); <-done }()
	}
	if scratchHandler != nil {
		go scratchHandler.Run(ctx)
	}
	if waffleHandler != nil {
		go waffleHandler.Run(ctx)
	}
	<-ctx.Done()
	log.Println("stopping bot")

	return discordClient.Close()
}

func newOpsAgent(ctx context.Context, cfg *config.OpsAgent, engine *opencode.Client) (*opsagent.Handler, func()) {
	options := opsagent.Config{
		ChannelID:       cfg.ChannelID,
		DMUserID:        cfg.DMUserID,
		DMOnly:          cfg.DMOnly,
		Model:           llm.New(cfg.OpenRouterKey, cfg.Model),
		Notion:          notionapi.New(cfg.NotionToken),
		NotionWrite:     cfg.NotionWrite,
		MeetingDatabase: cfg.MeetingDatabase,
	}
	var githubConfig config.Config
	if err := githubConfig.LoadGitHubApp(); err != nil {
		log.Printf("[opsagent] GitHub disabled: %v", err)
	} else if githubConfig.GitHubAppID != "" {
		app, err := githubauth.New(githubConfig.GitHubAppID, githubConfig.GitHubPrivateKeyFile)
		if err != nil {
			log.Printf("[opsagent] GitHub disabled: %v", err)
		} else {
			options.GitHub = app.Reader()
		}
	}
	// Nil pointers must not become non-nil interfaces.
	if engine != nil {
		options.Code = engine
	}
	if cfg.CloudflareToken != "" {
		options.Store = cloudkv.New(cfg.CloudflareAccountID, cfg.CloudflareNamespaceID, cfg.CloudflareToken)
	} else {
		log.Print("[opsagent] no Cloudflare KV secrets: memory is lost on restart")
	}
	ctx, cancel := context.WithCancel(ctx)
	handler := opsagent.New(ctx, options)
	log.Printf("[opsagent] enabled channel=%s dm=%t dm_only=%t model=%s notion_write=%t", cfg.ChannelID, cfg.DMUserID != "", cfg.DMOnly, cfg.Model, cfg.NotionWrite)
	return handler, func() { cancel(); handler.Wait() }
}
