package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The task dialog's Slack section lists the task's connections, each a link
// with its scope, sync status, session, Open in terminal and Disconnect, and
// connects more: a thread (a link or a new one) or the whole channel, with a
// new session or one of the task's not connected yet; a card shows a badge
// per connection. Runs under node with a fake DOM.
func TestSlackEditor(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	cut := func(from, to string) []byte {
		start, end := bytes.Index(js, []byte(from)), bytes.Index(js, []byte(to))
		if start < 0 || end < start {
			t.Fatalf("app.js lacks %q … %q", from, to)
		}
		return js[start:end]
	}
	code := append(cut("// slackLabel names a Slack connection", "// Kinds with a colour of their own"), cut("function slackEditor(", "// The tasks this one builds on, editable")...)
	for _, want := range []string{
		"slackBadge(t), fieldLinks(t)),\n      wf && wf.status === 'needs_you'",
		"    buildsOn.el,\n    slack.el,\n",
		"every(5000, () => slack.reload());",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js lacks %q", want)
		}
	}
	src := filepath.Join(t.TempDir(), "slack.js")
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
    tag, attrs, value: attrs.value || '', children: children.flat(Infinity).filter(c => c != null && c !== false),
    // As the DOM's: nodes and strings only, no arrays or null.
    replaceChildren(...k) { if (k.some(c => c == null || Array.isArray(c))) fail('replaceChildren with ' + k); this.children = k; },
    addEventListener(ev, fn) { on[ev] = fn; },
    fire(ev) { return on[ev]({ preventDefault() {}, stopPropagation() {} }); },
    get text() { return this.children.map(c => typeof c === 'object' ? c.text : String(c)).join(''); },
  };
}
function select(options, value, attrs) {
  const el = h('select', attrs, options.map(([v, label]) => h('option', { value: v }, label)));
  el.value = String(value);
  return el;
}
const find = (el, pred) => {
  if (typeof el !== 'object') return null;
  if (pred(el)) return el;
  for (const c of el.children) { const f = find(c, pred); if (f) return f; }
  return null;
};
const ago = () => '1m ago', toast = () => {}, confirm = () => true;
global.document = { activeElement: null };
const calls = [], opened = [];
const openTerminal = s => opened.push(s.id);
const channelConn = { id: 1, channel_id: 'C1', channel_name: 'help', scope: 'channel', thread_ts: '', session_id: 41, url: 'https://acme.slack.com/archives/C1', last_sync_at: 'now', error: '' };
const threadConn = { id: 2, channel_id: 'C1', channel_name: 'help', scope: 'thread', thread_ts: '5.0', session_id: 50, url: 'https://acme.slack.com/archives/C1/p50', last_sync_at: null, error: '' };
let conns = [];
const api = async (method, path, body) => {
  calls.push([method, path, body]);
  if (method === 'POST') {
    const c = body.scope === 'channel' ? { ...channelConn, session_id: body.session_id || 41 } : threadConn;
    conns = [...conns, c];
    return { connection: c, slack: conns };
  }
  if (method === 'DELETE') {
    conns = conns.filter(c => '/api/slack/' + c.id !== path);
    return { task_id: 7, slack: conns };
  }
  return { slack: conns };
};
const ui = eval(require('fs').readFileSync(process.argv.at(-1), 'utf8') + '; ({ badge: slackBadge, editor: slackEditor })');
const button = (el, text) => find(el, e => e.tag === 'button' && e.text === text);

(async () => {
  if (ui.badge({ slack: [] }) !== null) fail('a badge without a connection');
  const badges = ui.badge({ slack: [channelConn, { ...threadConn, error: 'ratelimited' }] });
  if (badges.length !== 2 || badges[0].tag !== 'a' || badges[0].text !== '#help' || badges[0].attrs.href !== channelConn.url || badges[0].attrs.class !== 'badge slack') fail('badge ' + JSON.stringify(badges[0].attrs));
  if (badges[1].text !== '#help 🧵' || badges[1].attrs.class !== 'badge slack failed') fail('a failing thread badge');

  const task = { id: 7, slack: [] };
  const sessions = [{ id: 41, title: 'Older', owned: true }, { id: 43, title: 'Elsewhere', owned: false }, { id: 42, title: 'Helper', owned: true }];
  const ed = ui.editor(task, sessions);
  const inputs = () => [];
  const scope = find(ed.el, e => e.tag === 'select');
  if (!scope || scope.value !== 'thread') fail('scope select, thread by default');
  const fields = () => { const out = []; const walk = e => { if (typeof e !== 'object') return; if (e.tag === 'input') out.push(e); e.children.forEach(walk); }; walk(ed.el); return out; };
  if (fields().length !== 2) fail('channel and thread fields ' + fields().length);
  if (!ed.el.text.includes('New sessionHelperOlder')) fail('sessions ' + ed.el.text);
  await ed.reload();
  if (calls.length) fail('polled while not connected');

  // A new thread with a new session.
  fields()[0].value = 'C1';
  await button(ed.el, 'Connect').fire('click');
  if (JSON.stringify(calls[0]) !== JSON.stringify(['POST', '/api/tasks/7/slack', { channel: 'C1', scope: 'thread' }])) fail('connect ' + JSON.stringify(calls[0]));
  if (task.slack.length !== 1 || !ed.el.text.includes('#help 🧵') || !ed.el.text.includes('Not synced yet')) fail('connected ' + ed.el.text);

  // The whole channel with a session of the task.
  find(ed.el, e => e.tag === 'select').value = 'channel';
  find(ed.el, e => e.tag === 'select').fire('change');
  if (fields().length !== 1) fail('a thread field for the channel');
  fields()[0].value = 'https://acme.slack.com/archives/C1';
  const selects = []; (function walk(e) { if (typeof e !== 'object') return; if (e.tag === 'select') selects.push(e); e.children.forEach(walk); })(ed.el);
  selects[1].value = '41';
  await button(ed.el, 'Connect').fire('click');
  if (JSON.stringify(calls.at(-1)[2]) !== JSON.stringify({ channel: 'https://acme.slack.com/archives/C1', scope: 'channel', session_id: 41 })) fail('channel ' + JSON.stringify(calls.at(-1)));
  if (!ed.el.text.includes('Synced 1m ago') || !ed.el.text.includes('Older') || ed.el.text.includes('New sessionHelperOlder')) fail('two connections ' + ed.el.text);
  const link = find(ed.el, e => e.tag === 'a' && e.text === '#help');
  if (!link || link.attrs.href !== channelConn.url) fail('channel link');

  await button(ed.el, 'Open in terminal').fire('click');
  if (JSON.stringify(opened) !== '[50]') fail('opened ' + opened);

  conns = [channelConn, { ...threadConn, error: 'channel_not_found' }];
  await ed.reload();
  if (!ed.el.text.includes('Sync failed: channel_not_found')) fail('after reload ' + ed.el.text);

  await button(ed.el, 'Disconnect').fire('click');
  if (JSON.stringify(calls.at(-1)) !== JSON.stringify(['DELETE', '/api/slack/1', undefined])) fail('disconnect ' + JSON.stringify(calls.at(-1)));
  if (task.slack.length !== 1 || task.slack[0].id !== 2) fail('left ' + JSON.stringify(task.slack));
})();
`
	out, err := exec.Command(node, "-e", script, src).CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
