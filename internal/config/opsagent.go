package config

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	secretDirectory = "/var/run/secrets/discord-bot"
	// DefaultOpsAgentModel is an OpenRouter alias for the newest DeepSeek Flash.
	DefaultOpsAgentModel = "~deepseek/deepseek-flash-latest"
)

// OpsAgent configures the always-on assistant of the operations channel.
type OpsAgent struct {
	ChannelID string
	// DMUserID, when set, is the one person also served in direct messages.
	DMUserID string
	// DMOnly is trial mode: the agent stays out of the channel.
	DMOnly          bool
	Model           string
	OpenRouterKey   string
	NotionToken     string
	NotionWrite     bool
	MeetingDatabase string
	// The Cloudflare fields are all set or all empty.
	CloudflareAccountID   string
	CloudflareNamespaceID string
	CloudflareToken       string
}

// LoadOpsAgent returns nil when the feature is off. An error means that it is
// on but cannot run; the caller may start the rest of the bot without it.
func LoadOpsAgent() (*OpsAgent, error) {
	enabled, err := strconv.ParseBool(cmp.Or(os.Getenv("OPS_AGENT_ENABLED"), "false"))
	if err != nil {
		return nil, fmt.Errorf("parse OPS_AGENT_ENABLED: %w", err)
	}
	if !enabled {
		return nil, nil
	}
	directory := cmp.Or(os.Getenv("OPS_AGENT_SECRET_DIRECTORY"), secretDirectory)
	var problems []error
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil && !os.IsNotExist(err) {
			problems = append(problems, fmt.Errorf("read %s: %w", name, err))
		}
		return strings.TrimSpace(string(data))
	}
	c := &OpsAgent{
		ChannelID:     cmp.Or(strings.TrimSpace(os.Getenv("OPS_AGENT_CHANNEL_ID")), read("admin_2026_channel_id")),
		Model:         cmp.Or(strings.TrimSpace(os.Getenv("OPS_AGENT_MODEL")), DefaultOpsAgentModel),
		OpenRouterKey: read("agent_openrouter_key"),
		// A separate integration can limit what this agent may read and edit.
		NotionToken:           cmp.Or(read("agent_notion_token"), read("notion_token")),
		MeetingDatabase:       strings.TrimSpace(os.Getenv("NOTION_MEETING_DATA_SOURCE_ID")),
		CloudflareAccountID:   read("cloudflare_account_id"),
		CloudflareNamespaceID: read("cloudflare_kv_namespace_id"),
		CloudflareToken:       read("cloudflare_kv_token"),
	}
	if c.NotionWrite, err = strconv.ParseBool(cmp.Or(os.Getenv("OPS_AGENT_NOTION_WRITE"), "false")); err != nil {
		problems = append(problems, fmt.Errorf("parse OPS_AGENT_NOTION_WRITE: %w", err))
	}
	if c.DMOnly, err = strconv.ParseBool(cmp.Or(os.Getenv("OPS_AGENT_DM_ONLY"), "false")); err != nil {
		problems = append(problems, fmt.Errorf("parse OPS_AGENT_DM_ONLY: %w", err))
	}
	c.DMUserID = cmp.Or(strings.TrimSpace(os.Getenv("OPS_AGENT_DM_USER_ID")), read("discord_test_user"))
	// Every Discord ID has at least 17 digits; a shorter one was cut off.
	if _, err := strconv.ParseUint(c.DMUserID, 10, 64); err != nil || len(c.DMUserID) < 17 {
		if c.DMOnly {
			// Trial mode must not fall back to the operations channel without its user.
			problems = append(problems, fmt.Errorf("OPS_AGENT_DM_ONLY needs a complete numeric Discord user ID in discord_test_user in %s", directory))
		} else if c.DMUserID != "" {
			log.Printf("[opsagent] direct messages are off: discord_test_user in %s is not a complete numeric Discord user ID", directory)
		}
		c.DMUserID = ""
	}
	// OpenCode writes the same aliases with a provider prefix.
	if name, ok := strings.CutPrefix(c.Model, "openrouter/"); ok && strings.Contains(name, "/") {
		c.Model = name
	}
	for name, value := range map[string]string{
		"admin_2026_channel_id": c.ChannelID, "agent_openrouter_key": c.OpenRouterKey, "notion_token": c.NotionToken,
	} {
		if value == "" {
			problems = append(problems, fmt.Errorf("%s is missing in %s", name, directory))
		}
	}
	// A half-configured store would lose memory without anyone noticing.
	set := 0
	for _, value := range []string{c.CloudflareAccountID, c.CloudflareNamespaceID, c.CloudflareToken} {
		if value != "" {
			set++
		}
	}
	if set != 0 && set != 3 {
		problems = append(problems, errors.New("cloudflare_account_id, cloudflare_kv_namespace_id and cloudflare_kv_token must be set together"))
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return c, nil
}
