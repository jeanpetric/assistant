package agent

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Mux is the terminal multiplexer TmuxRunner drives: one session per
// assistant session, each with a single pane. Tests use a fake.
type Mux interface {
	// Has reports whether the session exists.
	Has(name string) bool
	// Start runs argv in the session's pane in dir, creating the session if
	// needed and replacing whatever the pane ran before. The pane stays after
	// its process exits (see Info's Dead).
	Start(name, dir string, argv []string) error
	// Paste types text into the pane as one paste, then presses Enter.
	Paste(name, text string) error
	// Keys sends keys to the pane, e.g. "Escape".
	Keys(name string, keys ...string) error
	Kill(name string) error
	// List names the sessions, nil without a server.
	List() ([]string, error)
	// Set and Get keep a value on the session, e.g. which CLI session its pane runs.
	Set(name, key, value string) error
	Info(name string) (PaneInfo, error)
	// Screen is the pane's last lines, for errors.
	Screen(name string) string
}

// PaneInfo is a session's state; Opts holds the values Set keeps.
type PaneInfo struct {
	Dead     bool // the pane's process exited
	Attached bool // a terminal shows the session
	Opts     map[string]string
}

// Tmux is Mux on the tmux CLI, on its default server unless Socket names
// another (tmux -L).
type Tmux struct {
	Command string // defaults to "tmux"
	Socket  string
}

// tmuxOpts are the session options Tmux keeps values in: "@asst_" + key.
var tmuxOpts = []string{"claude", "events", "offset", "transcript", "active", "dir"}

func (t Tmux) cmd(stdin string, args ...string) (string, error) {
	command := t.Command
	if command == "" {
		command = "tmux"
	}
	if t.Socket != "" {
		args = append([]string{"-L", t.Socket}, args...)
	}
	c := exec.Command(command, args...)
	c.Env = cleanEnv(c.Environ())
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// session and pane are exact targets: a bare name could match a longer one.
func session(name string) string { return "=" + name }
func pane(name string) string    { return "=" + name + ":" }

func (t Tmux) Has(name string) bool {
	_, err := t.cmd("", "has-session", "-t", session(name))
	return err == nil
}

func (t Tmux) Start(name, dir string, argv []string) error {
	// tmux would quietly start in the home folder instead.
	if fi, err := os.Stat(dir); dir != "" && (err != nil || !fi.IsDir()) {
		return &StartError{Reason: fmt.Sprintf("the folder %s does not exist on this computer", dir)}
	}
	if !t.Has(name) {
		// A placeholder that exits at once, kept by remain-on-exit (set in the
		// same command list, so before tmux sees it exit): the real process
		// then respawns a dead pane. Respawning a live one (-k) fails now and
		// then on macOS with "fork failed: Device not configured": the new pty
		// comes up while the killed process still holds the old one.
		if _, err := t.cmd("", "new-session", "-d", "-s", name, "-c", dir, "-x", "200", "-y", "50", "true",
			";", "set-option", "-t", pane(name), "remain-on-exit", "on"); err != nil {
			return err
		}
		t.waitDead(name, 2*time.Second)
	}
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 250 * time.Millisecond)
		}
		args := []string{"respawn-pane", "-t", pane(name), "-c", dir}
		if info, ierr := t.Info(name); ierr == nil && !info.Dead {
			args = append(args, "-k")
		}
		if _, err = t.cmd("", append(args, argv...)...); err == nil || !strings.Contains(err.Error(), "fork failed") {
			return err
		}
	}
	return err
}

// waitDead waits up to d for the pane's process to exit.
func (t Tmux) waitDead(name string, d time.Duration) {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if info, err := t.Info(name); err != nil || info.Dead {
			return
		}
	}
}

func (t Tmux) Paste(name, text string) error {
	buf := "asst-" + name
	if _, err := t.cmd(text, "load-buffer", "-b", buf, "-"); err != nil {
		return err
	}
	if _, err := t.cmd("", "paste-buffer", "-p", "-d", "-b", buf, "-t", pane(name)); err != nil {
		return err
	}
	// Enter apart from the paste, so it submits rather than adds a line.
	time.Sleep(150 * time.Millisecond)
	return t.Keys(name, "Enter")
}

func (t Tmux) Keys(name string, keys ...string) error {
	_, err := t.cmd("", append([]string{"send-keys", "-t", pane(name)}, keys...)...)
	return err
}

func (t Tmux) Kill(name string) error {
	_, err := t.cmd("", "kill-session", "-t", session(name))
	return err
}

func (t Tmux) List() ([]string, error) {
	out, err := t.cmd("", "list-sessions", "-F", "#{session_name}")
	if err != nil {
		if strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "error connecting") {
			return nil, nil
		}
		return nil, err
	}
	return strings.Fields(out), nil
}

func (t Tmux) Set(name, key, value string) error {
	_, err := t.cmd("", "set-option", "-t", pane(name), "@asst_"+key, value)
	return err
}

func (t Tmux) Info(name string) (PaneInfo, error) {
	format := "#{pane_dead}\t#{session_attached}"
	for _, k := range tmuxOpts {
		format += "\t#{@asst_" + k + "}"
	}
	out, err := t.cmd("", "display-message", "-p", "-t", pane(name), format)
	if err != nil {
		return PaneInfo{}, err
	}
	f := strings.Split(strings.TrimRight(out, "\n"), "\t")
	if len(f) != 2+len(tmuxOpts) {
		return PaneInfo{}, fmt.Errorf("tmux: unexpected pane info %q", out)
	}
	info := PaneInfo{Dead: f[0] == "1", Attached: f[1] != "" && f[1] != "0", Opts: map[string]string{}}
	for i, k := range tmuxOpts {
		info.Opts[k] = f[2+i]
	}
	return info, nil
}

func (t Tmux) Screen(name string) string {
	out, _ := t.cmd("", "capture-pane", "-p", "-t", pane(name), "-S", "-15")
	return strings.TrimSpace(out)
}
