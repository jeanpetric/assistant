package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The Bots page lists the bots (name, cron, enabled, last run, error) with
// Run now and Delete, edits one in its form and shows its runs with a link to
// each run's session; it builds its DOM with h(), never innerHTML. The task
// panel has no schedules any more. Runs under node with a fake DOM.
func TestBotsPage(t *testing.T) {
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	html, _ := webFS.ReadFile("web/index.html")
	start, end := bytes.Index(js, []byte("// ---------- bots ----------")), bytes.Index(js, []byte("// ---------- sessions overview ----------"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks the bots section")
	}
	code := js[start:end]
	// The page uses fmtDuration from the shared helpers.
	fs := bytes.Index(js, []byte("function fmtDuration("))
	if fs < 0 {
		t.Fatal("app.js lacks fmtDuration")
	}
	fe := fs + bytes.Index(js[fs:], []byte("\n}\n")) + 3
	code = append(append([]byte{}, js[fs:fe]...), code...)
	if bytes.Contains(code, []byte("innerHTML")) {
		t.Fatal("the bots page uses innerHTML")
	}
	for _, x := range [][]byte{[]byte("/schedules"), []byte("schedulesPanel"), []byte("Recurring")} {
		if bytes.Contains(js, x) {
			t.Fatalf("app.js still has %s", x)
		}
	}
	if !bytes.Contains(js, []byte("bots: () => renderBots(),")) || !bytes.Contains(html, []byte(`<a href="#/bots" data-nav="bots">Bots</a>`)) {
		t.Fatal("no route or nav link to #/bots")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	src := filepath.Join(t.TempDir(), "bots.js")
	if err := os.WriteFile(src, code, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
const fail = msg => { console.log(msg); process.exitCode = 1; };
function h(tag, attrs, ...children) {
  attrs = attrs || {};
  const on = {};
  for (const [k, v] of Object.entries(attrs)) if (k.startsWith('on')) on[k.slice(2)] = v;
  return {
    tag, attrs, value: attrs.value == null ? '' : String(attrs.value), checked: !!attrs.checked,
    children: children.flat(Infinity).filter(c => c != null && c !== false),
    addEventListener(ev, fn) { on[ev] = fn; },
    fire(ev, e) { return on[ev]({ preventDefault() {}, stopPropagation() {}, ...e }); },
    get text() { return this.children.map(c => typeof c === 'object' ? c.text : String(c)).join(''); },
  };
}
const findAll = (el, pred, out = []) => {
  if (typeof el !== 'object') return out;
  if (pred(el)) out.push(el);
  for (const c of el.children) findAll(c, pred, out);
  return out;
};
const select = (options, value, attrs) => h('select', { ...attrs, value: value }, options.map(([v, l]) => h('option', { value: v }, l)));
const modelInput = v => [h('input', { value: v || '' }), h('datalist', {})];
const ago = ts => 'ago(' + ts + ')';
const fmtTime = ts => 'time(' + ts + ')';
const toast = () => {};
let confirmed = [];
const confirm = msg => { confirmed.push(msg); return true; };
const calls = [];
const api = async (method, path, body) => { calls.push([method, path, body]); return { id: 9 }; };
const ui = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; ({ botsTable, botForm, botRunsPanel })');

(async () => {
  const bots = [
    { id: 1, name: 'Budgeting', cron: '0 8 * * 1-5', enabled: true, next_run_at: 'N', last_error: 'timeout after 30 min',
      last_run: { status: 'failed', started_at: 'S' } },
    { id: 2, name: 'Quiet', cron: '@daily', enabled: false, last_error: '', last_run: { status: 'running', started_at: 'S2' } },
    { id: 3, name: 'New', cron: '@hourly', enabled: true, last_error: '', last_run: null },
  ];
  const did = [];
  const actions = { open: b => did.push('open ' + b.id), toggle: (b, on) => did.push('toggle ' + b.id + ' ' + on),
    run: b => did.push('run ' + b.id), remove: b => did.push('remove ' + b.id) };
  const table = ui.botsTable(bots, actions);
  const rows = findAll(table, e => e.tag === 'tr').slice(1);
  if (rows.map(r => r.children[0].text).join('|') !== 'BudgetingNext: time(N)|Quiet|New') fail('names ' + rows.map(r => r.children[0].text));
  if (rows[0].children[1].text !== '0 8 * * 1-5') fail('cron ' + rows[0].children[1].text);
  if (rows[0].children[3].text !== 'failed · ago(S)' || rows[1].children[3].text !== 'running…' || rows[2].children[3].text !== 'never')
    fail('last runs ' + rows.map(r => r.children[3].text));
  if (rows[0].children[4].text !== 'timeout after 30 min') fail('error ' + rows[0].children[4].text);
  const runBtns = rows.map(r => findAll(r, e => e.tag === 'button' && e.text === 'Run now')[0]);
  if (!runBtns[1].attrs.disabled || runBtns[0].attrs.disabled) fail('Run now while running');
  await runBtns[0].fire('click');
  findAll(rows[0], e => e.tag === 'input')[0].fire('change', { target: { checked: false } });
  findAll(rows[2], e => e.tag === 'button' && e.text === '✕')[0].fire('click');
  rows[1].fire('click');
  if (did.join() !== 'run 1,toggle 1 false,remove 3,open 2') fail('actions ' + did);
  if (ui.botsTable([], actions).text !== 'No bots yet.') fail('empty');

  // The form saves a prompt bot, or a skill bot without its prompt.
  let saved = null;
  const form = ui.botForm({ enabled: true, timeout_minutes: 30, kind: 'task', project_id: 1 }, [{ id: 4, name: 'Digest' }],
    [{ id: 1, name: 'Assistant' }, { id: 2, name: 'Next' }], ['task', 'support'], b => { saved = b; }, () => {});
  const inputs = findAll(form, e => e.tag === 'input' || e.tag === 'textarea' || e.tag === 'select');
  const [name, skill, prompt, cron, model, workdir, project, kind, ready, allowed, closeTasks, timeout, enabled] = inputs;
  name.value = 'Budgeting'; prompt.value = 'Read {{.Bot.Name}}'; cron.value = '0 8 * * 1-5'; project.value = '2'; kind.value = 'support';
  ready.checked = true; timeout.value = '15'; allowed.value = ' Bash(gh pr view:*)\n\nmcp__assistant__get_board '; closeTasks.checked = true;
  await findAll(form, e => e.tag === 'button' && e.text === 'Save')[0].fire('click');
  const want = { name: 'Budgeting', prompt: 'Read {{.Bot.Name}}', skill_id: null, cron: '0 8 * * 1-5', model: '', workdir: '',
    project_id: 2, kind: 'support', ready: true, timeout_minutes: 15, enabled: true,
    allowed_tools: ['Bash(gh pr view:*)', 'mcp__assistant__get_board'], close_tasks: true };
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['POST', '/api/bots', want])) fail('create ' + JSON.stringify(calls.at(-1)));
  if (!saved || saved.id !== 9) fail('saved ' + JSON.stringify(saved));
  const edit = ui.botForm({ id: 7, name: 'B', prompt: 'old', cron: '@daily', enabled: true, project_id: 1, kind: 'task', allowed_tools: ['Read', 'Bash(gh pr view:*)'], close_tasks: true }, [{ id: 4, name: 'Digest' }],
    [{ id: 1, name: 'Assistant' }], ['task'], () => {}, () => {});
  const e = findAll(edit, e => e.tag === 'input' || e.tag === 'textarea' || e.tag === 'select');
  e[1].value = '4';
  await findAll(edit, e => e.tag === 'button' && e.text === 'Save')[0].fire('click');
  const [m, p, body] = calls.at(-1);
  if (m !== 'PATCH' || p !== '/api/bots/7' || body.skill_id !== 4 || body.prompt !== '' || body.allowed_tools.join() !== 'Read,Bash(gh pr view:*)' || !body.close_tasks)
    fail('edit ' + JSON.stringify(calls.at(-1)));

  // Runs: newest first as given, with duration, cost, counts, the error and the session link.
  const runs = ui.botRunsPanel([
    { status: 'failed', error: 'no report_findings', started_at: '2026-12-03T08:00:00Z', finished_at: '2026-12-03T08:01:05Z', cost_usd: 0.25,
      new_count: 0, resolved_count: 0, done_count: 0, session_id: 12 },
    { status: 'ok', started_at: '2026-12-02T08:00:00Z', finished_at: '2026-12-02T08:00:30Z', cost_usd: 0.1, new_count: 2, resolved_count: 1, done_count: 3, session_id: 11 },
    { status: 'running', started_at: '2026-12-04T08:00:00Z', cost_usd: 0, new_count: 0, resolved_count: 0, session_id: null },
  ]);
  const runRows = findAll(runs, e => e.tag === 'tr').slice(1).map(r => r.children.map(c => c.text).join('|'));
  const wantRows = [
    'time(2026-12-03T08:00:00Z)|1m 5s|$0.25|0|0|0|failed: no report_findings|#12',
    'time(2026-12-02T08:00:00Z)|30s|$0.10|2|1|3|ok|#11',
    'time(2026-12-04T08:00:00Z)|running…|$0.00|0|0|0|running|',
  ];
  if (runRows.join('\n') !== wantRows.join('\n')) fail('runs\n' + runRows.join('\n'));
  const link = findAll(runs, e => e.tag === 'a')[0];
  if (link.attrs.href !== '#/session/12') fail('link ' + link.attrs.href);
  if (ui.botRunsPanel([]).text !== 'RunsNo runs yet.') fail('no runs ' + ui.botRunsPanel([]).text);
})();
`
	out, err := exec.Command(node, "-e", script, src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
