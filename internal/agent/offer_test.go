package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func hookOut(t *testing.T, events, in string) string {
	t.Helper()
	var out bytes.Buffer
	if err := RunHook(events, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var x struct {
		Out struct{ HookEventName, AdditionalContext string } `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &x); err != nil || !strings.HasPrefix(in, `{"hook_event_name":"`+x.Out.HookEventName+`"`) {
		t.Fatalf("hook answered %q, %v", out.String(), err)
	}
	return x.Out.AdditionalContext
}

// The hook after a tool call brings what was offered, once and in order,
// and notes it in the events; not to a subagent, nor what was withdrawn.
// Tool calls leave no events of their own.
func TestHookDeliversOffers(t *testing.T) {
	r, _ := newFakeRunner(t)
	const name = "asst-t1-s1"
	events := r.EventsPath(name)
	tool := `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_response":{"stdout":"x"}}`
	if got := hookOut(t, events, tool); got != "" {
		t.Fatalf("nothing offered: %q", got)
	}
	for id, text := range map[int64]string{9: "first", 10: "second", 11: "gone"} {
		if err := r.Offer(name, id, text); err != nil {
			t.Fatal(err)
		}
	}
	r.Withdraw(name, 11)
	r.Withdraw(name, 99)
	if got := hookOut(t, events, `{"hook_event_name":"PostToolUse","agent_id":"a1"}`); got != "" {
		t.Fatalf("a subagent got %q", got)
	}
	if got := hookOut(t, events, `{"hook_event_name":"PostToolUseFailure"}`); got != OfferIntro+"first\n\n---\n\nsecond" {
		t.Fatalf("got %q", got)
	}
	if got := hookOut(t, events, tool); got != "" {
		t.Fatalf("again: %q", got)
	}
	evs, _ := readEvents(events, 0)
	if len(evs) != 2 || evs[0].Event != "Delivered" || evs[0].Offer != 9 || evs[1].Prompt != "second" {
		t.Fatalf("events = %+v", evs)
	}
	// Any other event goes to the events file.
	hookOut(t, events, `{"hook_event_name":"Stop"}`)
	if evs, _ := readEvents(events, 0); len(evs) != 3 || evs[2].Event != "Stop" {
		t.Fatalf("events = %+v", evs)
	}
	// Too long for a hook's answer: not offered. Withdrawing all clears the rest.
	r.Offer(name, 12, strings.Repeat("x", MaxOffer+1))
	r.Offer(name, 13, "late")
	r.Withdraw(name, 0)
	if got := hookOut(t, events, tool); got != "" {
		t.Fatalf("after withdrawing all: %q", got)
	}
	if _, err := os.Stat(offersDir(events)); !os.IsNotExist(err) {
		t.Fatal("the offers' directory stayed")
	}
}

// A turn tells of the messages it took in.
func TestTmuxTurnTellsOfDelivered(t *testing.T) {
	r, m := newFakeRunner(t)
	const name = "asst-t1-s1"
	m.beforeStop = func(p *fakePane) {
		r.Offer(name, 7, "use the other table")
		hookOut(t, r.EventsPath(name), `{"hook_event_name":"PostToolUse"}`)
	}
	evs := runTurn(t, r, Request{Prompt: "build", Tmux: name})
	i := slices.IndexFunc(evs, func(e Event) bool { return e.Kind == "delivered" })
	if i < 0 || evs[i].Offer != 7 || evs[i].Content != "use the other table" {
		t.Fatalf("events = %+v", evs)
	}
}

// A guarded session's edits are refused, with the reason, until it is let.
func TestHookGuardsEdits(t *testing.T) {
	r, _ := newFakeRunner(t)
	const name = "asst-t1-s1"
	events := r.EventsPath(name)
	run := func() string {
		var out bytes.Buffer
		if err := RunHook(events, strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"Edit","agent_id":"a1"}`), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if err := r.Guard(name, ""); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "" {
		t.Fatalf("not guarded: %s", got)
	}
	if err := r.Guard(name, "no go yet"); err != nil {
		t.Fatal(err)
	}
	if got := run(); !strings.Contains(got, `"permissionDecision":"deny"`) || !strings.Contains(got, "no go yet") {
		t.Fatalf("guarded: %s", got)
	}
	if err := r.Guard(name, ""); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "" {
		t.Fatalf("let again: %s", got)
	}
	if s := r.hookSettings(events); !strings.Contains(s, `"matcher":"Edit|Write|MultiEdit|NotebookEdit"`) {
		t.Fatalf("settings = %s", s)
	}
}
