package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const DefaultDiscordTokenFile = "/var/run/secrets/discord-bot/token"

// DefaultAgentOpenRouterKeyFile is the agent-only OpenRouter key. It is kept
// separate from the ops reminder's openrouter_key for billing and limits.
const DefaultAgentOpenRouterKeyFile = "/var/run/secrets/discord-bot/agent_openrouter_key"

type Config struct {
	DiscordToken     string
	DiscordTokenFile string
	AgentEnabled     bool
	AgentOnly        bool
	// AgentMentions answers mentions in server channels. Without it OpenCode
	// only serves the operations agent and automatic PR reviews.
	AgentMentions bool
	// AgentPRReview turns on automatic GitHub reviews of PR links shared in Discord.
	AgentPRReview     bool
	OpenCodeURL       string
	OpenCodePassword  string
	OpenCodeDirectory string
	OpenCodeBinary    string
	OpenCodeModel     string
	// AgentShell is the restricted shell OpenCode runs commands with. Empty
	// keeps the system shell, whose limits are only OpenCode's text patterns.
	AgentShell           string
	OpenRouterAPIKey     string
	GitHubAppID          string
	GitHubPrivateKeyFile string
}

func Load() (Config, error) {
	tokenFile := os.Getenv("DISCORD_TOKEN_FILE")
	if tokenFile == "" {
		tokenFile = DefaultDiscordTokenFile
	}

	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return Config{}, fmt.Errorf("read Discord token file %q: %w", tokenFile, err)
	}

	discordToken := strings.TrimSpace(string(token))
	if discordToken == "" {
		return Config{}, fmt.Errorf("Discord token file %q is empty", tokenFile)
	}

	cfg := Config{
		DiscordToken:      discordToken,
		DiscordTokenFile:  tokenFile,
		AgentEnabled:      false,
		AgentMentions:     true,
		AgentOnly:         os.Getenv("AGENT_ONLY") == "true",
		OpenCodeURL:       os.Getenv("OPENCODE_URL"),
		OpenCodeDirectory: os.Getenv("OPENCODE_DIRECTORY"),
		OpenCodeBinary:    os.Getenv("OPENCODE_BINARY"),
		AgentShell:        os.Getenv("AGENT_SHELL"),
		OpenCodeModel:     strings.TrimSpace(os.Getenv("OPENCODE_MODEL")),
	}
	if value := os.Getenv("AGENT_ENABLED"); value != "" {
		cfg.AgentEnabled, err = strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("parse AGENT_ENABLED: %w", err)
		}
	}
	if value := os.Getenv("AGENT_MENTIONS"); value != "" {
		cfg.AgentMentions, err = strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("parse AGENT_MENTIONS: %w", err)
		}
	}
	if value := os.Getenv("AGENT_PR_REVIEW"); value != "" {
		cfg.AgentPRReview, err = strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("parse AGENT_PR_REVIEW: %w", err)
		}
	}
	if cfg.AgentOnly && !cfg.AgentEnabled {
		return Config{}, fmt.Errorf("AGENT_ONLY requires AGENT_ENABLED")
	}
	if cfg.AgentEnabled {
		if err := cfg.LoadGitHubApp(); err != nil {
			return Config{}, err
		}
		if cfg.OpenCodeBinary == "" {
			cfg.OpenCodeBinary = "opencode"
		}
		if cfg.OpenCodeDirectory == "" {
			cfg.OpenCodeDirectory = "."
		}
		if cfg.OpenCodeURL == "" {
			cfg.OpenCodeDirectory, err = filepath.Abs(cfg.OpenCodeDirectory)
			if err != nil {
				return Config{}, err
			}
			if info, err := os.Stat(cfg.OpenCodeDirectory); err != nil || !info.IsDir() {
				return Config{}, fmt.Errorf("OPENCODE_DIRECTORY must be an existing directory")
			}
		} else if !filepath.IsAbs(cfg.OpenCodeDirectory) {
			return Config{}, fmt.Errorf("external OpenCode requires an absolute OPENCODE_DIRECTORY on that server")
		}
		keyFile := os.Getenv("OPENROUTER_API_KEY_FILE")
		explicit := keyFile != ""
		if !explicit {
			keyFile = DefaultAgentOpenRouterKeyFile
		}
		if key, err := os.ReadFile(keyFile); err == nil {
			cfg.OpenRouterAPIKey = strings.TrimSpace(string(key))
			if cfg.OpenRouterAPIKey == "" {
				return Config{}, fmt.Errorf("OpenRouter key file %q is empty", keyFile)
			}
		} else if explicit || !os.IsNotExist(err) {
			return Config{}, fmt.Errorf("read OpenRouter key file: %w", err)
		}
		if path := os.Getenv("OPENCODE_PASSWORD_FILE"); path != "" {
			password, err := os.ReadFile(path)
			if err != nil {
				return Config{}, fmt.Errorf("read OpenCode password: %w", err)
			}
			cfg.OpenCodePassword = strings.TrimSpace(string(password))
			if cfg.OpenCodePassword == "" {
				return Config{}, fmt.Errorf("OpenCode password file is empty")
			}
		}
	}
	return cfg, nil
}

// LoadGitHubApp leaves GitHubAppID empty when neither secret is mounted.
func (cfg *Config) LoadGitHubApp() error {
	idFile := os.Getenv("GITHUB_APP_ID_FILE")
	if idFile == "" {
		idFile = "/var/run/secrets/discord-bot/github_app_id"
	}
	cfg.GitHubPrivateKeyFile = os.Getenv("GITHUB_APP_PRIVATE_KEY_FILE")
	if cfg.GitHubPrivateKeyFile == "" {
		cfg.GitHubPrivateKeyFile = "/var/run/secrets/github-app/private-key.pem"
	}
	id, idErr := os.ReadFile(idFile)
	_, keyErr := os.Stat(cfg.GitHubPrivateKeyFile)
	if !os.IsNotExist(idErr) || !os.IsNotExist(keyErr) {
		if idErr != nil {
			return fmt.Errorf("read GitHub App ID file: %w", idErr)
		}
		if keyErr != nil {
			return fmt.Errorf("read GitHub App key file: %w", keyErr)
		}
		cfg.GitHubAppID = strings.TrimSpace(string(id))
		if cfg.GitHubAppID == "" {
			return fmt.Errorf("GitHub App ID file is empty")
		}
	}
	return nil
}
