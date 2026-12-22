package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// A message for a session that works is offered to it: a file next to the
// tmux session's events. The CLI's hook after each tool call (RunHook)
// takes what is offered into the running turn, and notes it in the events,
// so the runner tells the app ("delivered"). What no tool call took is
// withdrawn when the turn ends and stays the app's to send.

// OfferIntro opens a message given to an agent in the middle of its turn.
const OfferIntro = "A new message for you came while you work. Take it into account now, before you go on: it may change, add to or stop what you are doing.\n\n"

// MaxOffer is the longest message offered, in bytes: the CLI cuts what a hook
// adds at 10,000 characters. A longer one waits for the next turn.
const MaxOffer = 8000

func offersDir(events string) string { return events + ".offers" }

// Offer gives the running turn of the tmux session a message, id naming it.
func (r *TmuxRunner) Offer(name string, id int64, text string) error {
	if len(text) > MaxOffer {
		return nil
	}
	dir := offersDir(r.EventsPath(name))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%020d", id))
	if err := os.WriteFile(path+".tmp", []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Withdraw takes back the offered message id, or with 0 all of them.
func (r *TmuxRunner) Withdraw(name string, id int64) error {
	dir := offersDir(r.EventsPath(name))
	if id == 0 {
		return os.RemoveAll(dir)
	}
	err := os.Remove(filepath.Join(dir, fmt.Sprintf("%020d", id)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type offer struct {
	id   int64
	text string
}

// takeOffers claims the messages offered, oldest first: removing the file is
// the claim, so of two hooks at once only one has it. At most MaxOffer of
// text at a time; the rest goes with the next tool call.
func takeOffers(events string) []offer {
	dir := offersDir(events)
	files, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return nil
	}
	var out []offer
	size := 0
	for _, f := range files {
		id, err := strconv.ParseInt(f.Name(), 10, 64)
		if err != nil {
			continue
		}
		path := filepath.Join(dir, f.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if size += len(raw); size > MaxOffer && len(out) > 0 {
			break
		}
		if os.Remove(path) == nil {
			out = append(out, offer{id, string(raw)})
		}
	}
	return out
}

// EditTools are the CLI's tools that change files: what a guarded turn may
// not use. Bash is not among them, though it can write files as well.
var EditTools = []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}

func guardPath(events string) string { return events + ".guard" }

// Guard keeps the turns in the tmux session from EditTools, at once, telling
// the agent why; an empty reason lets them again.
func (r *TmuxRunner) Guard(name, reason string) error {
	path := guardPath(r.EventsPath(name))
	if reason == "" {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(reason), 0o600)
}

// RunHook is a CLI hook of a tmux session (see TmuxRunner.Hook): after a
// tool call it answers on w with the messages offered to the session, not to
// a subagent's call; before one of EditTools, which it is installed for, it
// refuses the call while the session is guarded; any other event is appended to the events file.
func RunHook(events string, in io.Reader, w io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	var ev struct {
		Event   string `json:"hook_event_name"`
		AgentID string `json:"agent_id"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return fmt.Errorf("hook input: %w", err)
	}
	if ev.Event == "PreToolUse" {
		reason, err := os.ReadFile(guardPath(events))
		if err != nil {
			return nil
		}
		return json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": ev.Event, "permissionDecision": "deny", "permissionDecisionReason": string(reason)}})
	}
	if ev.Event != "PostToolUse" && ev.Event != "PostToolUseFailure" {
		return AppendHook(events, strings.NewReader(string(raw)))
	}
	if ev.AgentID != "" {
		return nil
	}
	offers := takeOffers(events)
	if len(offers) == 0 {
		return nil
	}
	var texts []string
	for _, o := range offers {
		texts = append(texts, o.text)
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": ev.Event, "additionalContext": OfferIntro + strings.Join(texts, "\n\n---\n\n")}}); err != nil {
		return err
	}
	for _, o := range offers {
		line, _ := json.Marshal(hookEvent{Event: "Delivered", Prompt: o.text, Offer: o.id})
		if err := AppendHook(events, strings.NewReader(string(line))); err != nil {
			return err
		}
	}
	return nil
}
