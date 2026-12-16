package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The board is the tasks grouped by status, in the server's order of
// statuses: a row shows the task's number before its title; a group folds (Done and a backlog of more than 20 by default,
// else as left), the backlog takes new tasks and has ↑ ↓ and Ready, a task
// for review Approve, one that needs you Open with the reason; a row shows the
// workflow's phase. Runs under node with a fake DOM.
func TestStatusListUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start, end := bytes.Index(js, []byte("// ---------- board ----------")), bytes.Index(js, []byte("// ---------- archive ----------"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks the board section")
	}
	for _, want := range []string{
		"const groups = boardFilter(b.tasks, b.statuses || statusOrder, q);",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
	for _, gone := range []string{"draggable: 'true'", "function wireDrop(", "b.lanes", "function renderList(", "'#/list'"} {
		if bytes.Contains(js, []byte(gone)) {
			t.Fatalf("app.js still has %q", gone)
		}
	}
	if bytes.Contains(js[start:end], []byte("innerHTML")) {
		t.Fatal("the board uses innerHTML")
	}
	src := filepath.Join(t.TempDir(), "board.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const fail = msg => { console.log(msg); process.exitCode = 1; };
function h(tag, attrs, ...children) {
  attrs = attrs || {};
  const on = {};
  for (const [k, v] of Object.entries(attrs)) if (k.startsWith('on')) on[k.slice(2)] = v;
  return {
    tag, attrs, dataset: {}, value: attrs.value || '', children: children.flat(Infinity).filter(c => c != null && c !== false),
    addEventListener(ev, fn) { on[ev] = fn; },
    replaceChildren(...c) { this.children = c; },
    fire(ev, e) { return on[ev]({ preventDefault() {}, stopPropagation() {}, target: this, key: 'Enter', ...e }); },
    get text() { return this.children.map(c => typeof c === 'object' ? c.text : String(c)).join(''); },
  };
}
const findAll = (el, pred, out = []) => {
  if (typeof el !== 'object') return out;
  if (pred(el)) out.push(el);
  for (const c of el.children) findAll(c, pred, out);
  return out;
};
const button = (el, text) => findAll(el, e => e.tag === 'button' && e.text === text)[0];
const nil = () => null;
const watchedBadge = nil, dueBadge = nil, buildsOnBadge = nil, needsInputBadge = nil, runningBadge = nil, outcomeBadge = nil, slackBadge = nil,
  contextEl = nil, limitsEl = nil, fieldLinks = () => [];
const kindBadge = k => k === 'task' ? null : h('span', {}, k);
const saved = {};
const remember = (k, v) => { saved[k] = v; }, recall = k => saved[k] || '';
const toast = () => {};
let opened = 0;
const openTaskDialog = id => { opened = id; };
const calls = [];
const api = async (method, path, body) => { calls.push([method, path, body]); return {}; };
const state = { projectId: 1, timers: [] };
const view = { replaceChildren() {}, querySelector: () => null };
const window = { scrollY: 0, scrollTo() {} };
const document = { activeElement: null };
const every = () => {};
const hint = () => null, pickerMatches = xs => xs;
const loadBoard = async () => ({ tasks: [], statuses: [], ...b });
const ui = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; ({ group: statusGroup, folded: groupFolded, phase: phaseBadge })');

const b = { needs_input: {}, running: {}, agent_status: {}, running_context: {}, running_limits: {},
  workflows: { 3: { status: 'needs_you', phase: 2, phases: 6, name: 'Coding', phase_name: 'Review', reason: 'your turn in the conversation' } } };
const task = (id, status, stored = status) => ({ id, title: 'T' + id, kind: id === 3 ? 'coding' : 'task', status, stored_status: stored });
(async () => {
  if (ui.phase(undefined) !== null || ui.phase(b.workflows[3]).text !== '⛓ Review 3/6') fail('phase badge');
  if (!ui.folded('done', 1) || ui.folded('backlog', 20) || !ui.folded('backlog', 21) || ui.folded('review', 50)) fail('default folding');
  remember('group.folded.done', '0');
  if (ui.folded('done', 1)) fail('a group left open folds');

  // The backlog: an add box, ↑ ↓ and Ready on its own tasks; a task a session runs on shows elsewhere.
  const backlog = [task(1, 'backlog'), task(2, 'backlog')];
  const g = ui.group(b, 'backlog', backlog);
  if (!g.text.includes('Backlog') || !g.text.includes('2')) fail('backlog head ' + g.text);
  const rows = findAll(g, e => e.tag === 'article');
  if (!rows[0].text.startsWith('#1 T1') || !rows[1].text.startsWith('#2 T2')) fail('a row shows the task number before its title ' + rows[0].text);
  if (rows.length !== 2 || !button(rows[0], 'Ready') || !button(rows[0], '↑').attrs.disabled || button(rows[0], '↓').attrs.disabled || !button(rows[1], '↓').attrs.disabled) fail('backlog rows');
  await button(rows[1], '↑').fire('click');
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['POST', '/api/tasks/2/move', { index: 0 }])) fail('move ' + JSON.stringify(calls.at(-1)));
  await button(rows[0], 'Ready').fire('click');
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['POST', '/api/tasks/1/ready', {}])) fail('ready ' + JSON.stringify(calls.at(-1)));
  const add = findAll(g, e => e.tag === 'input')[0];
  add.value = 'New idea';
  await add.fire('keydown', { target: add });
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['POST', '/api/tasks', { title: 'New idea', project_id: 1 }])) fail('add ' + JSON.stringify(calls.at(-1)));

  // While the board filter is on, a group shows its matches open even if folded, without the add box.
  const many = Array.from({ length: 21 }, (_, i) => task(100 + i, 'backlog'));
  if (findAll(ui.group(b, 'backlog', many), e => e.tag === 'article').length) fail('a long backlog should start folded');
  const filtered = ui.group(b, 'backlog', many, true);
  if (findAll(filtered, e => e.tag === 'article').length !== 21 || findAll(filtered, e => e.tag === 'input').length) fail('filtered group');

  // For review: Approve. Needs you: Open, the phase and why.
  const review = findAll(ui.group(b, 'review', [task(4, 'review')]), e => e.tag === 'article')[0];
  if (button(review, 'Ready') || !button(review, 'Approve')) fail('review row ' + review.text);
  await button(review, 'Approve').fire('click');
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['POST', '/api/tasks/4/approve', undefined])) fail('approve ' + JSON.stringify(calls.at(-1)));
  const needs = findAll(ui.group(b, 'needs_you', [task(3, 'needs_you')]), e => e.tag === 'article')[0];
  if (!needs.text.includes('⛓ Review 3/6') || !needs.text.includes('your turn in the conversation') || !needs.text.includes('coding')) fail('needs row ' + needs.text);
  await button(needs, 'Open').fire('click');
  if (opened !== 3) fail('open ' + opened);

  // Running, a backlog task a session runs on among them: no buttons.
  const running = findAll(ui.group(b, 'running', [task(5, 'running', 'backlog')]), e => e.tag === 'article')[0];
  if (findAll(running, e => e.tag === 'button').length) fail('running row has buttons');

  // A folded group shows its head only; a click on it remembers the choice.
  const done = ui.group(b, 'backlog', Array.from({ length: 21 }, (_, i) => task(10 + i, 'backlog')));
  if (findAll(done, e => e.tag === 'article').length) fail('a long backlog is not folded');
  await findAll(done, e => e.tag === 'button')[0].fire('click');
  if (saved['group.folded.backlog'] !== '0') fail('unfold not remembered ' + JSON.stringify(saved));
})();
`
	out, err := exec.Command(node, "-e", script, src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
