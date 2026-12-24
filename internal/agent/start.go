package agent

import (
	"fmt"
	"strings"
	"time"
)

// StartError is a CLI that did not start in its tmux session: Reason says
// why in a short sentence for the user, Screen is what its terminal showed.
type StartError struct {
	Reason string
	Screen string
}

func (e *StartError) Error() string {
	if e.Screen == "" {
		return e.Reason
	}
	return e.Reason + ": " + e.Screen
}

// TrustPrompt is on the CLI's screen while it asks whether to trust a folder.
const TrustPrompt = "Yes, I trust this folder"

// trustAnswer answers the CLI's trust prompt for a new folder with Yes. The
// CLI draws the prompt anew some 200 ms after it first shows, with "No, exit"
// selected again, so an Enter soon after a Down can hit No: Enter is pressed
// only once Yes has stayed selected for a while.
type trustAnswer struct {
	settle time.Duration // how long Yes must stay selected
	yes    time.Time     // since when it is; zero: it isn't
	acted  time.Time     // the last key pressed
}

// key is the key to press on the screen now; "" for none.
func (t *trustAnswer) key(screen string, now time.Time) string {
	if !strings.Contains(screen, TrustPrompt) {
		t.yes = time.Time{}
		return ""
	}
	selected := ""
	for _, line := range strings.Split(screen, "\n") {
		if strings.Contains(line, "❯") {
			selected = line
		}
	}
	switch {
	case selected == "": // not drawn yet
		t.yes = time.Time{}
	case !strings.Contains(selected, TrustPrompt):
		t.yes = time.Time{}
		// The screen may be yet to show the last key.
		if now.Sub(t.acted) >= t.settle/4 {
			t.acted = now
			return "Down"
		}
	case t.yes.IsZero():
		t.yes = now
	case now.Sub(t.yes) >= t.settle && now.Sub(t.acted) >= t.settle:
		t.acted = now
		return "Enter"
	}
	return ""
}

// startError explains a CLI that exited (or, with waited, did not start in
// that time) in dir from its last screen.
func startError(dir, screen string, waited time.Duration) *StartError {
	e := &StartError{Screen: screen}
	switch line := lastLine(screen); {
	case strings.Contains(screen, TrustPrompt):
		e.Reason = fmt.Sprintf("Claude asks whether to trust the folder %s, and the app could not confirm it", dir)
	case waited > 0:
		e.Reason = fmt.Sprintf("Claude did not start within %s", waited)
	case line != "":
		e.Reason = "Claude exited on start (" + line + ")"
	default:
		e.Reason = "Claude exited on start"
	}
	return e
}

// lastLine is the last line of the screen with words of the CLI's: not
// tmux's on the dead pane, nor a ruler.
func lastLine(screen string) string {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.Trim(lines[i], " \t─│╭╮╰╯")
		if line == "" || strings.HasPrefix(line, "Pane is dead") {
			continue
		}
		if r := []rune(line); len(r) > 200 {
			line = string(r[:200]) + "…"
		}
		return line
	}
	return ""
}
