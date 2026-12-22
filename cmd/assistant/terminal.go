package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/config"
)

// tmuxRunner runs claude sessions on tasks in tmux, the rest with print; nil
// when the config turns tmux off.
func tmuxRunner(cfg config.Config, print agent.Runner) (*agent.TmuxRunner, error) {
	if cfg.Tmux == "" {
		return nil, nil
	}
	bin, err := exec.LookPath(cfg.Tmux)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &agent.TmuxRunner{
		Print:     print,
		Mux:       agent.Tmux{Command: bin, Socket: tmuxSocket(cfg.DB)},
		Command:   cfg.Claude,
		ExtraArgs: strings.Fields(cfg.ClaudeArgs),
		Dir:       filepath.Join(filepath.Dir(cfg.DB), "tmux"),
		Hook:      []string{exe, "hook"},
	}, nil
}

// tmuxSocket names the tmux server of the instance on db, so that another
// instance (a test copy on its own database) neither sees nor kills its
// sessions: the scheduler kills every asst-t*-s* session its database doesn't
// know.
func tmuxSocket(db string) string {
	if abs, err := filepath.Abs(db); err == nil {
		db = abs
	}
	sum := sha256.Sum256([]byte(filepath.Clean(db)))
	return "asst-" + hex.EncodeToString(sum[:])[:10]
}

// terminalArgs is the command that opens a window of the terminal app
// running command in a login shell, so tmux is on its PATH.
func terminalArgs(app, command string) ([]string, error) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	switch strings.ToLower(app) {
	case "", "terminal":
		return []string{"osascript", "-e", `tell application "Terminal"`, "-e", "activate",
			"-e", "do script " + appleString(command), "-e", "end tell"}, nil
	case "iterm", "iterm2":
		return []string{"osascript", "-e", `tell application "iTerm"`, "-e", "activate",
			"-e", "create window with default profile command " + appleString(shell+" -lc "+shellQuote(command)), "-e", "end tell"}, nil
	case "ghostty":
		return []string{"open", "-na", "Ghostty", "--args", "-e", shell, "-lc", command}, nil
	}
	return nil, fmt.Errorf("unknown terminal %q: want Terminal, iTerm or Ghostty", app)
}

// terminalOpener opens commands in the terminal app.
func terminalOpener(app string) func(string) error {
	return func(command string) error {
		args, err := terminalArgs(app, command)
		if err != nil {
			return err
		}
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

// showPathArgs is the command that shows a path in Finder: opens the folder, or
// with reveal only selects it in the folder it is in.
func showPathArgs(path string, reveal bool) []string {
	if reveal {
		return []string{"open", "-R", path}
	}
	return []string{"open", "-a", "Finder", path}
}

func showPath(path string, reveal bool) error {
	args := showPathArgs(path, reveal)
	if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func appleString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
