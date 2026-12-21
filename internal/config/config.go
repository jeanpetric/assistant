// Package config loads settings from a JSON file. Command-line flags override it.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Port       int    `json:"port"`
	DB         string `json:"db"`
	Claude     string `json:"claude"`
	ClaudeArgs string `json:"claude_args"`
	Gemini     string `json:"gemini"`
	GeminiArgs string `json:"gemini_args"`
	Workdir    string `json:"workdir"`
	// Agent runs sessions that name none: claude or gemini.
	Agent string `json:"agent"`
	Mode  string `json:"mode"`
	// SyncListen, when set (e.g. 127.0.0.1:6768), makes this node the sync
	// hub: /sync/* is served there, and only there, to signed requests.
	SyncListen string `json:"sync_listen"`
	// SyncServer, when set (e.g. https://assistant.example.com), keeps this
	// node in sync with the hub there, signing with the key at SyncKey.
	SyncServer string `json:"sync_server"`
	SyncKey    string `json:"sync_key"`
	// SlackTokenFile holds the Slack bot token (xoxb-…); a missing or empty
	// file leaves Slack off.
	SlackTokenFile string `json:"slack_token_file"`
	// SlackAppTokenFile holds the Slack app-level token (xapp-…, scope
	// connections:write) for Socket Mode; a missing or empty file leaves the
	// app polling the channels instead (and without auto-join).
	SlackAppTokenFile string `json:"slack_app_token_file"`
	// Tmux is the tmux binary that runs claude sessions on tasks, each in its
	// own tmux session; empty runs them in print mode (claude -p).
	Tmux string `json:"tmux"`
	// IdleMinutes stops a tmux session's claude after that long without a
	// turn (the session stays; the next message resumes it); 0 never does.
	IdleMinutes int `json:"idle_minutes"`
	// Terminal is the app "Open in terminal" opens a tmux session in:
	// Terminal, iTerm or Ghostty.
	Terminal string `json:"terminal"`
	// PushCheck is a command run after every push to the PR of a channel's
	// thread with members, its result posted there (a template: {{.Task.ID}},
	// {{.Fields.pull_request}}); empty: off.
	PushCheck string `json:"push_check"`
	// AgentsDir keeps Channels' agents and teams as files there, read in
	// and written out as they change, and commits and pushes their changes
	// when it is in a git repository (docs/channels.md); empty: in the
	// database only. A leading ~/ is the home directory.
	AgentsDir string `json:"agents_dir"`
}

func Defaults(home string) Config {
	return Config{
		Port:              6767,
		DB:                filepath.Join(home, ".assistant", "assistant.db"),
		Claude:            "claude",
		Gemini:            "gemini",
		Workdir:           home,
		Agent:             "claude",
		Mode:              "bypassPermissions",
		SyncKey:           filepath.Join(home, ".assistant", "sync_ed25519"),
		SlackTokenFile:    filepath.Join(home, ".assistant", "slack_token"),
		SlackAppTokenFile: filepath.Join(home, ".assistant", "slack_app_token"),
		Tmux:              "tmux",
		IdleMinutes:       30,
		Terminal:          "Terminal",
	}
}

// Load reads path over the defaults. A missing file is created with the defaults
// so there is always something to edit.
func Load(path, home string) (Config, error) {
	c := Defaults(home)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, write(path, c)
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.Port < 1 || c.Port > 65535 {
		return c, fmt.Errorf("%s: port %d out of range", path, c.Port)
	}
	c.AgentsDir = ExpandHome(c.AgentsDir, home)
	return c, nil
}

func write(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// Set writes one setting into the file at path, keeping the others as they
// are; value goes in as JSON.
func Set(path, key string, value any) error {
	m := map[string]json.RawMessage{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	v, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m[key] = v
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	out, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(path, append(out, '\n'), 0o600)
}

// ExpandHome makes a leading ~/ of p the home directory.
func ExpandHome(p, home string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}
