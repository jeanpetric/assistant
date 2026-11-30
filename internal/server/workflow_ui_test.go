package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The board card shows a workflow under way (phase n/m and how it goes);
// Settings lists the kinds with their workflows; the task's pipeline shows
// the phases and steps with their controls: Start without a run, Approve,
// Reject and Skip on a waiting gate of the current phase, Continue on a run
// that needs the user, and a command's output folded. Runs under node with a
// fake DOM.
func TestWorkflowUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start, end := bytes.Index(js, []byte("// ---------- workflows ----------")), bytes.Index(js, []byte("// ---------- skills ----------"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks the workflows section")
	}
	for _, want := range []string{
		"workflowBadge((state.board.workflows || {})[t.id])",
		"workflowsPanel(workflows, kinds, skills, b, rerender), rulesPanel",
		"api('GET', '/api/workflows')",
		"const main = h('div', {}, workflow.el,",
		"workflow.reload();",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
	if bytes.Contains(js[start:end], []byte("innerHTML")) {
		t.Fatal("the workflows UI uses innerHTML")
	}
	src := filepath.Join(t.TempDir(), "wf.js")
	if err := os.WriteFile(src, js[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const fail = msg => { console.log(msg); process.exitCode = 1; };
function h(tag, attrs, ...children) {
  attrs = attrs || {};
  const on = {};
  for (const [k, v] of Object.entries(attrs)) if (k.startsWith('on')) on[k.slice(2)] = v;
  const classes = new Set();
  return {
    tag, attrs, value: attrs.value || '', children: children.flat(Infinity).filter(c => c != null && c !== false),
    classList: { add: c => classes.add(c), remove: c => classes.delete(c), has: c => classes.has(c) },
    replaceChildren(...c) { this.children = c.flat(Infinity).filter(x => x != null && x !== false); },
    addEventListener(ev, fn) { on[ev] = fn; },
    fire(ev, e) { return on[ev]({ preventDefault() {}, stopPropagation() {}, target: this, ...e }); },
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
const kindBadge = k => h('span', {}, k);
const laneName = id => ({ 3: 'In progress', 4: 'Review' })[id];
const select = (opts, value, attrs) => h('select', { ...attrs, value });
const confirm = () => true;
const prompt = () => 'not yet';
const calls = [];
let next = null;
const api = async (method, path, body) => { calls.push([method, path, body]); return next; };
const ui = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; ({ badge: workflowBadge, panel: workflowsPanel, pipeline: workflowPanel })');

(async () => {
  if (ui.badge(undefined) !== null) fail('a badge without a workflow');
  const b = ui.badge({ status: 'needs_you', phase: 1, phases: 5, name: 'Coding', reason: 'x' });
  if (b.text !== '⛓ phase 2/5 · ✋ needs you' || !b.attrs.class.includes('needs-input')) fail('badge ' + b.text);
  if (ui.badge({ status: 'running', phase: 0, phases: 2 }).text !== '⛓ phase 1/2 · running') fail('running badge');

  const skills = [{ id: 1, name: 'Spec guard' }, { id: 2, name: 'Spec refine' }];
  const wf = { kind: 'coding', name: 'Coding', start_lane_id: 3, done_lane_id: 4, phases: [
    { name: 'Spec', steps: [{ id: 's1', name: 'Guard', type: 'skill', skill_id: 1, fixer_skill_id: 2, max_rounds: 3 }] },
    { name: 'Gate', steps: [{ id: 's2', name: 'OK?', type: 'gate' }] }] };
  const panel = ui.panel([wf], [{ name: 'task' }, { name: 'coding' }], skills, { all_lanes: [] }, () => {});
  const rows = findAll(panel, e => e.tag === 'tr');
  if (!rows[0].text.includes('No workflow') || !button(rows[0], '+ Add workflow')) fail('task row ' + rows[0].text);
  if (!rows[1].text.includes('start → In progress, done → Review') || !rows[1].text.includes('Guard (skill Spec guard · fixer Spec refine, 3 rounds)')) fail('coding row ' + rows[1].text);
  await button(rows[1], 'Delete').fire('click');
  if (JSON.stringify(calls.at(-1)) !== '["DELETE","/api/workflows/coding",null]') fail('delete ' + JSON.stringify(calls));

  // No run yet: Start.
  let p = ui.pipeline(7, { run: null, available: true }, { openSession: () => {} });
  next = { run: null, available: true };
  await button(p.el, 'Start workflow').fire('click');
  if (JSON.stringify(calls.at(-2)) !== JSON.stringify(['POST', '/api/tasks/7/workflow/start', undefined])) fail('start ' + JSON.stringify(calls));
  if (ui.pipeline(7, { run: null, available: false }, { openSession: () => {} }).el.classList.has('hidden') !== true) fail('shown without a workflow');

  // At a waiting gate, the command step's output is folded.
  const run = { status: 'needs_you', phase: 1, round: 0, reason: 'Factory failed', workflow: { name: 'Coding', phases: [
    { name: 'Checks', steps: [{ id: 'c', name: 'Factory', type: 'command' }] },
    { name: 'Gate', steps: [{ id: 's2', name: 'OK?', type: 'gate' }, { id: 'k', name: 'Lint', type: 'skill', fixer_skill_id: 2, max_rounds: 3 }] }] },
    steps: [{ id: 10, phase: 0, step_id: 'c', status: 'pass', output: 'all good', exit_code: 0 },
      { id: 11, phase: 1, step_id: 's2', status: 'pending' }, { id: 12, phase: 1, step_id: 'k', status: 'needs_you', session_id: 40, summary: 'asked' }] };
  let opened = 0;
  p = ui.pipeline(7, { run, available: true }, { openSession: id => { opened = id; } });
  const steps = findAll(p.el, e => e.attrs.class && e.attrs.class.startsWith('wf-run-step'));
  if (steps.length !== 3) fail('steps ' + steps.length);
  if (button(steps[0], 'Skip') || button(steps[0], 'Approve')) fail('controls on a past step');
  if (!findAll(steps[0], e => e.tag === 'details')[0]?.text.includes('Output (exit 0)all good')) fail('output ' + steps[0].text);
  if (!button(steps[1], 'Approve') || !button(steps[1], 'Reject') || !button(steps[1], 'Skip')) fail('gate controls ' + steps[1].text);
  if (!button(steps[2], 'Skip') || button(steps[2], 'Approve') || !steps[2].text.includes('rounds 0/3')) fail('step controls ' + steps[2].text);
  if (!button(p.el, 'Continue') || !button(p.el, 'Stop') || button(p.el, 'Start again')) fail('run controls');
  if (!p.el.text.includes('phase 2/2 · ✋ needs you') || !p.el.text.includes('Factory failed')) fail('head ' + p.el.text);
  next = { run, available: true };
  await button(steps[1], 'Approve').fire('click');
  if (JSON.stringify(calls.at(-2)) !== JSON.stringify(['POST', '/api/workflow-steps/11/approve', {}])) fail('approve ' + JSON.stringify(calls.at(-2)));
  await button(steps[1], 'Reject').fire('click');
  if (JSON.stringify(calls.at(-2)) !== JSON.stringify(['POST', '/api/workflow-steps/11/reject', { comment: 'not yet' }])) fail('reject ' + JSON.stringify(calls.at(-2)));
  await button(p.el, 'Continue').fire('click');
  if (calls.at(-2)[1] !== '/api/tasks/7/workflow/resume') fail('continue ' + calls.at(-2));
  findAll(steps[2], e => e.tag === 'a' && e.text === 'session')[0].fire('click');
  if (opened !== 40) fail('session link opened ' + opened);
})();
`
	out, err := exec.Command(node, "-e", script, src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
