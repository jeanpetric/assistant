package server

import (
	"bytes"
	"testing"
)

// The task dialog opens at the end of the linked session, or else of the newest
// open one, so a long transcript needs no scrolling down, with the cursor in that
// session's reply box (not in the title), unless the session is read-only here. With no open session the cursor goes
// to the new session's prompt.
func TestTaskDialogOpensAtSessionEnd(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"const c = sessionId ? components.get(sessionId) : [...components.values()].reverse().find(c => !c.el.classList.contains('collapsed'));",
		"c.el.scrollIntoView({ block: 'end' });",
		"page.focus(focusSession);",
		"c.el.scrollIntoView({ block: 'end' });\n    c.focusReply();",
		"if (!c) { if (!sessionId) { showTab('sessions'); sessionPanel.focus(); } return; }",
		"return { el, drawContextLabel, focus: () => prompt.focus({ preventScroll: true }) };",
		"c.focusReply = () => { if (readOnly.hidden) input.focus({ preventScroll: true }); };",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
}
