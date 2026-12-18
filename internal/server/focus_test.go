package server

import (
	"bytes"
	"testing"
)

// The task dialog opens at the end of the linked session, or else of the newest
// open one, so a long transcript needs no scrolling down, with the cursor in that
// session's reply box (not in the title), unless the session is read-only here. With no open session the cursor goes
// to the new session's prompt, at the top: a task opened over another starts scrolled to its top, not where the other was.
func TestTaskDialogOpensAtSessionEnd(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"const c = sessionId ? components.get(sessionId) : [...components.values()].reverse().find(c => !c.el.classList.contains('collapsed'));",
		"c.el.scrollIntoView({ block: 'end' });",
		"dlg.scrollTop = 0;\n  page.focus(focusSession);",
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

// A task scrolled down shows a ↑ button in the dialog's bottom left corner that
// stays there while scrolling and takes the dialog back to its top; at the top it is hidden.
func TestTaskDialogToTopButton(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	css, err := webFS.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"if (top) top.hidden = dlg.scrollTop < 200;",
		"h('button', { class: 'to-top', hidden: true, title: 'Back to the top of the task', onclick: () => dlg.scrollTo({ top: 0, behavior: 'smooth' }) }, '↑')",
		"dlg.querySelector('.to-top').hidden = dlg.scrollTop < 200;",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
	for _, want := range []string{
		".task-dialog .to-top-dock { position: sticky; bottom: 0; height: 0;",
		".task-dialog .to-top[hidden] { display: none; }",
	} {
		if !bytes.Contains(css, []byte(want)) {
			t.Fatalf("style.css lacks %q", want)
		}
	}
}
