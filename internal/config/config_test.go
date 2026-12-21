package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCreatesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	c, err := Load(path, "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	if c != Defaults("/home/me") || c.Port != 6767 {
		t.Fatalf("got %+v", c)
	}
	again, err := Load(path, "/home/me")
	if err != nil || again != c {
		t.Fatalf("reload: %+v %v", again, err)
	}
}

func TestLoadOverridesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"port": 7000, "mode": "plan"}`), 0o600)
	c, err := Load(path, "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 7000 || c.Mode != "plan" || c.Claude != "claude" {
		t.Fatalf("got %+v", c)
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"bad.json": `{"port":`, "range.json": `{"port": 70000}`} {
		path := filepath.Join(dir, name)
		os.WriteFile(path, []byte(body), 0o600)
		if _, err := Load(path, "/h"); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLoadSyncServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"sync_server": "https://assistant.example.com"}`), 0o600)
	c, err := Load(path, "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	if c.SyncServer != "https://assistant.example.com" || c.SyncKey != "/home/me/.assistant/sync_ed25519" || c.SyncListen != "" {
		t.Fatalf("got %+v", c)
	}
}

func TestSetKeepsTheOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"port": 7000, "agent": "gemini"}`), 0o600)
	if err := Set(path, "sync_server", "https://hub.example.com"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 7000 || c.Agent != "gemini" || c.SyncServer != "https://hub.example.com" || c.Mode != "bypassPermissions" {
		t.Fatalf("got %+v", c)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
}

func TestLoadSlackTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c, err := Load(path, "/home/me")
	if err != nil || c.SlackTokenFile != "/home/me/.assistant/slack_token" {
		t.Fatalf("default: %+v %v", c, err)
	}
	if c.SlackAppTokenFile != "/home/me/.assistant/slack_app_token" {
		t.Fatalf("default app token: %+v", c)
	}
	os.WriteFile(path, []byte(`{"slack_token_file": "/etc/slack", "slack_app_token_file": "/etc/slack-app"}`), 0o600)
	if c, err := Load(path, "/home/me"); err != nil || c.SlackTokenFile != "/etc/slack" || c.SlackAppTokenFile != "/etc/slack-app" {
		t.Fatalf("got %+v %v", c, err)
	}
}

func TestLoadAgentsDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if c, err := Load(path, "/home/me"); err != nil || c.AgentsDir != "" {
		t.Fatalf("default: %q %v", c.AgentsDir, err)
	}
	os.WriteFile(path, []byte(`{"agents_dir": "~/workspace/assistant/agents"}`), 0o600)
	if c, err := Load(path, "/home/me"); err != nil || c.AgentsDir != "/home/me/workspace/assistant/agents" {
		t.Fatalf("got %q %v", c.AgentsDir, err)
	}
	if got := ExpandHome("/abs/agents", "/home/me"); got != "/abs/agents" {
		t.Fatalf("absolute: %q", got)
	}
}
