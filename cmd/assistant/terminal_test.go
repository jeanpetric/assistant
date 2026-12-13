package main

import (
	"slices"
	"strings"
	"testing"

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
