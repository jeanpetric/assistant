package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/config"
)

func TestTerminalArgs(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	cmd := "tmux attach -t asst-t1-s2"
	args, err := terminalArgs("Terminal", cmd)
	if err != nil || args[0] != "osascript" || !slices.Contains(args, `do script "tmux attach -t asst-t1-s2"`) {
		t.Errorf("Terminal: %q %v", args, err)
	}
	args, _ = terminalArgs("iTerm", cmd)
	if !slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, `command "/bin/zsh -lc 'tmux attach -t asst-t1-s2'"`) }) {
		t.Errorf("iTerm: %q", args)
	}
	args, _ = terminalArgs("ghostty", cmd)
	if !slices.Equal(args, []string{"open", "-na", "Ghostty", "--args", "-e", "/bin/zsh", "-lc", cmd}) {
		t.Errorf("Ghostty: %q", args)
	}
	if _, err := terminalArgs("xterm", cmd); err == nil {
		t.Error("unknown terminal accepted")
	}
	if got := appleString(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Errorf("appleString %s", got)
	}
}

func TestTmuxRunnerConfig(t *testing.T) {
	r, err := tmuxRunner(config.Config{}, nil)
	if r != nil || err != nil {
		t.Errorf("tmux off: %v %v", r, err)
	}
	if _, err := tmuxRunner(config.Config{Tmux: "no-such-tmux-binary"}, nil); err == nil {
		t.Error("a missing tmux binary is accepted")
	}
}

// Instances on different databases run on different tmux servers, so a test
// copy's scheduler can't kill the real one's sessions; one database always
// gets the same server, so a restart finds its sessions again.
func TestTmuxSocketPerDatabase(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "assistant.db")
	a, b := tmuxSocket(db), tmuxSocket(filepath.Join(dir, "a.db"))
	if a == b || !strings.HasPrefix(a, "asst-") {
		t.Errorf("sockets %q %q", a, b)
	}
	if got := tmuxSocket(filepath.Join(dir, ".", "x", "..", "assistant.db")); got != a {
		t.Errorf("same database, socket %q != %q", got, a)
	}
	t.Chdir(dir)
	if got := tmuxSocket("assistant.db"); got != a {
		t.Errorf("relative path, socket %q != %q", got, a)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	r, err := tmuxRunner(config.Config{Tmux: sh, DB: db}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := r.Mux.(agent.Tmux); m.Socket != a {
		t.Errorf("runner socket %q, want %q", m.Socket, a)
	}
	if cmd := r.AttachCommand("asst-t1-s2"); !strings.Contains(cmd, "-L "+a) {
		t.Errorf("attach command %q", cmd)
	}
}

func TestShowPathArgs(t *testing.T) {
	if got := strings.Join(showPathArgs("/tmp/a b", false), "|"); got != "open|-a|Finder|/tmp/a b" {
		t.Errorf("folder: %s", got)
	}
	if got := strings.Join(showPathArgs("/tmp/x.sh", true), "|"); got != "open|-R|/tmp/x.sh" {
		t.Errorf("file: %s", got)
	}
}
