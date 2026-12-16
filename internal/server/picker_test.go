package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The ⌥K project picker shows each project's watched tasks in brackets, counted afresh.
func TestProjectPickerShowsWatched(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"await loadBoard(); // fresh watched counts", "pickerLabel(p)"} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("projectPicker lacks %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	start := bytes.Index(js, []byte("function pickerLabel("))
	end := bytes.Index(js, []byte("// ⌥K: a list of the projects"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks pickerLabel")
	}
	src := filepath.Join(t.TempDir(), "picker.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const f = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; pickerLabel');
for (const [p, want] of [[{ id: 1, name: 'Work', watched: 2 }, 'Work (2)'], [{ id: 3, name: 'Idle', watched: 0 }, 'Idle (0)']]) {
  if (f(p) !== want) { console.log(f(p), 'want', want); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("pickerLabel: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// The ⌥J picker names a watched task by id and title, then its project and status.
func TestWatchedPickerLabel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(js, []byte("function watchedLabel("))
	end := bytes.Index(js, []byte("// ⌥J: the watched tasks"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks watchedLabel")
	}
	src := filepath.Join(t.TempDir(), "watched.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const statusText = { running: 'Running', review: 'For review' };
const f = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; watchedLabel');
const ps = [{ id: 1, name: 'Work' }];
for (const [t, want] of [
  [{ id: 7, title: 'Fix it', project_id: 1, status: 'running' }, '#7 Fix it| · Work · Running'],
  [{ id: 8, title: 'Gone', project_id: 9, status: 'review' }, '#8 Gone| · For review'],
  [{ id: 9, title: 'Nowhere', project_id: 9, status: 'odd' }, '#9 Nowhere|'],
]) {
  const got = f(t, ps).join('|');
  if (got !== want) { console.log(got, 'want', want); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("watchedLabel: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// The ⌥J picker puts a dot before each watched task: green running, orange needs you, grey otherwise.
func TestWatchedPickerAgentDot(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(js, []byte("agentDot(t.agent_status), name")) {
		t.Fatal("watchedPicker lacks the agent dot")
	}
	start := bytes.Index(js, []byte("function agentDot("))
	end := bytes.Index(js, []byte("// ⌥J: the watched tasks"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks agentDot")
	}
	src := filepath.Join(t.TempDir(), "dot.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const h = (tag, attrs) => attrs;
const f = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; agentDot');
for (const [st, want] of [
  [{ status: 'running' }, 'agent-dot running'],
  [{ status: 'needs_you', reason: 'asked' }, 'agent-dot needs-you'],
  [{ status: 'finished' }, 'agent-dot idle'],
  [undefined, 'agent-dot idle'],
]) {
  if (f(st).class !== want) { console.log(JSON.stringify(st), f(st).class, 'want', want); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("agentDot: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// The ⌥S search notes each found task's project, then its status or that it is archived.
func TestSearchNote(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(js, []byte("run: searchDialog")) || !bytes.Contains(js, []byte("searchNote(t, state.board.projects)")) {
		t.Fatal("⌥S does not open the task search")
	}
	start := bytes.Index(js, []byte("function searchNote("))
	end := bytes.Index(js, []byte("// ⌥S: a search over every task"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks searchNote")
	}
	src := filepath.Join(t.TempDir(), "search.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const statusText = { running: 'Running' };
const f = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; searchNote');
const ps = [{ id: 1, name: 'Work' }];
for (const [t, want] of [
  [{ id: 7, project_id: 1, status: 'running' }, ['Work', 'Running']],
  [{ id: 8, project_id: 1, status: 'running', archived_at: '2026-01-01T00:00:00Z' }, ['Work', 'archived']],
  [{ id: 9, project_id: 9, status: 'odd' }, [undefined, undefined]],
]) {
  const got = f(t, ps);
  if (JSON.stringify(got) !== JSON.stringify(want)) { console.log(JSON.stringify(got), 'want', JSON.stringify(want)); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("searchNote: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// The ⌥K and ⌥J pickers filter as you type: names starting with the query first, then a word
// starting with it, then holding it anywhere; case and accents ignored, an empty query keeps all.
func TestPickerMatches(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"filter: p => p.name,", "filter: t => `#${t.id} ${t.title}`,", "shown = pickerMatches(xs, filter, input.value); i = 0;"} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("pickers lack %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	start := bytes.Index(js, []byte("function pickerMatches("))
	end := bytes.Index(js, []byte("// A dialog listing items"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks pickerMatches")
	}
	src := filepath.Join(t.TempDir(), "matches.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const f = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; pickerMatches');
const ps = ['Productive API', 'Assistant', 'Home', 'Šuma', 'AI agent', 'Prod notes'];
for (const [q, want] of [
  ['', ps.join('|')],
  ['  ', ps.join('|')],
  ['pro', 'Productive API|Prod notes'],
  ['A', 'Assistant|AI agent|Productive API|Šuma'],
  ['api', 'Productive API'],
  ['sum', 'Šuma'],
  ['tant', 'Assistant'],
  ['zzz', ''],
]) {
  const got = f(ps, x => x, q).join('|');
  if (got !== want) { console.log(JSON.stringify(q), got, 'want', want); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("pickerMatches: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// The board's filter box finds a task by #id or title: only the statuses with a match show, best
// matches first in each; ↑/↓ move the choice round the shown tasks, and a choice no longer shown
// falls back to the first; an exact #id is chosen first. Closing a task opened from it gives the box
// the keys back.
func TestBoardFilter(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"typeIntoBoardFilter(e)) e.preventDefault();", "renderBoardInPlace(); refocusBoardFilter();", "input.value = e.key;", "openTaskDialog(state.boardPick)", "statusGroup(b, st, ts, true)"} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("board filter lacks %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	cut := func(from, to string) []byte {
		start, end := bytes.Index(js, []byte(from)), bytes.Index(js, []byte(to))
		if start < 0 || end < start {
			t.Fatalf("app.js lacks %s", from)
		}
		return js[start:end]
	}
	src := filepath.Join(t.TempDir(), "board.js")
	code := append(cut("function pickerMatches(", "// A dialog listing items"), cut("function boardFilter(", "function boardFilterInput(")...)
	if err := os.WriteFile(src, code, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const fns = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; ({ boardFilter, boardChoice, boardExact })');
const [filter, choice, exact] = [fns.boardFilter, fns.boardChoice, fns.boardExact];
const tasks = [
  { id: 530, title: 'otvaranje taska pomocu tipkovnice', status: 'running' },
  { id: 12, title: 'Slack threads', status: 'review' },
  { id: 53, title: 'Tipke za navigaciju', status: 'backlog' },
  { id: 7, title: 'Open tasks faster', status: 'backlog' },
];
const order = ['review', 'running', 'backlog'];
const show = q => filter(tasks, order, q).map(([st, ts]) => st + ':' + ts.map(t => t.id).join(',')).join(' ');
for (const [q, want] of [
  ['', 'review:12 running:530 backlog:53,7'],
  ['tip', 'running:530 backlog:53'],
  ['#53', 'running:530 backlog:53'],
  ['53', 'running:530 backlog:53'],
  ['#7', 'backlog:7'],
  ['open', 'backlog:7'],
  ['zzz', ''],
]) {
  if (show(q) !== want) { console.log(JSON.stringify(q), show(q), 'want', want); process.exitCode = 1; }
}
for (const [q, want] of [['53', 53], [' #53 ', 53], ['#5', 0], ['tip', 0], ['#', 0]]) {
  if (exact(tasks, q) !== want) { console.log(JSON.stringify(q), exact(tasks, q), 'want', want); process.exitCode = 1; }
}
for (const [ids, pick, by, want] of [
  [[], 5, 0, 0], [[3, 4, 5], 0, 0, 3], [[3, 4, 5], 9, 0, 3], [[3, 4, 5], 4, 1, 5],
  [[3, 4, 5], 5, 1, 3], [[3, 4, 5], 3, -1, 5], [[3, 4, 5], 9, 1, 4],
]) {
  const got = choice(ids, pick, by);
  if (got !== want) { console.log(ids, pick, by, got, 'want', want); process.exitCode = 1; }
}
`
	out, err := exec.Command(node, "-e", script, "--", src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("boardFilter: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
