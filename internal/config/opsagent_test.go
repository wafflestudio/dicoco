package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOpsAgent(t *testing.T) {
	directory := t.TempDir()
	write := func(name, value string) {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"OPS_AGENT_ENABLED", "OPS_AGENT_CHANNEL_ID", "OPS_AGENT_MODEL", "OPS_AGENT_NOTION_WRITE", "OPS_AGENT_DM_ONLY", "OPS_AGENT_DM_USER_ID", "NOTION_MEETING_DATA_SOURCE_ID"} {
		t.Setenv(name, "")
	}
	t.Setenv("OPS_AGENT_SECRET_DIRECTORY", directory)
	if c, err := LoadOpsAgent(); c != nil || err != nil {
		t.Fatalf("must be off by default: %+v %v", c, err)
	}
	t.Setenv("OPS_AGENT_ENABLED", "true")
	write("admin_2026_channel_id", "123")
	write("notion_token", "shared")
	if _, err := LoadOpsAgent(); err == nil || !strings.Contains(err.Error(), "agent_openrouter_key") {
		t.Fatalf("missing key: %v", err)
	}
	write("agent_openrouter_key", "key")
	c, err := LoadOpsAgent()
	if err != nil || c.ChannelID != "123" || c.NotionToken != "shared" || c.Model != DefaultOpsAgentModel || c.CloudflareToken != "" || c.NotionWrite || c.DMUserID != "" {
		t.Fatalf("%+v %v", c, err)
	}
	write("discord_test_user", "397121")
	if c, err := LoadOpsAgent(); err != nil || c.DMUserID != "" {
		t.Fatalf("a bad DM user must not stop the channel: %+v %v", c, err)
	}
	t.Setenv("OPS_AGENT_DM_ONLY", "true")
	for _, id := range []string{"", "@someone", "397121"} {
		write("discord_test_user", id)
		if c, err := LoadOpsAgent(); c != nil || err == nil || !strings.Contains(err.Error(), "discord_test_user") {
			t.Fatalf("user %q: must stay off instead of using the channel: %+v %v", id, c, err)
		}
	}
	write("discord_test_user", "123456789012345678")
	for _, dmOnly := range []string{"true", "false"} {
		t.Setenv("OPS_AGENT_DM_ONLY", dmOnly)
		if c, err := LoadOpsAgent(); err != nil || c.DMUserID != "123456789012345678" || c.DMOnly != (dmOnly == "true") {
			t.Fatalf("%+v %v", c, err)
		}
	}
	write("agent_notion_token", "own")
	write("cloudflare_kv_token", "cf")
	if _, err := LoadOpsAgent(); err == nil {
		t.Fatal("partial Cloudflare settings must be reported")
	}
	write("cloudflare_account_id", "a")
	write("cloudflare_kv_namespace_id", "n")
	t.Setenv("OPS_AGENT_MODEL", "openrouter/deepseek/x")
	t.Setenv("OPS_AGENT_CHANNEL_ID", "456")
	t.Setenv("OPS_AGENT_NOTION_WRITE", "true")
	if c, err = LoadOpsAgent(); err != nil || c.NotionToken != "own" || !c.NotionWrite || c.Model != "deepseek/x" || c.ChannelID != "456" || c.CloudflareNamespaceID != "n" {
		t.Fatalf("%+v %v", c, err)
	}
}
