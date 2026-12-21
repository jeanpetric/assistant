package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Channels app (web/channels/channels.js) under node with a fake DOM:
// addresses, the sidebar (unread bold, notifying count, muted, Slack mark,
// the open one), stepping through it, grouping by day and author with the
// "New" line, the badge and silent notifications, marking read (opening a
// channel, Esc, ⇧Esc), mute, move to channel and a new channel.
func TestChannelsApp(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	js, err := webFS.ReadFile("web/channels/channels.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "channels.js")
	if err := os.WriteFile(src, js, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "-e", channelsAppScript, "--", src).CombinedOutput()
	if err != nil || len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("channels.js: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

const channelsAppScript = `
const src = require('fs').readFileSync(process.argv.at(-1), 'utf8');
const fail = msg => { console.log(msg); process.exitCode = 1; };
const eq = (got, want, what) => { if (JSON.stringify(got) !== JSON.stringify(want)) fail(what + ': got ' + JSON.stringify(got) + ', want ' + JSON.stringify(want)); };

// A fake DOM: enough of an element for channels.js.
function el(tag, attrs) {
  const on = {};
  const e = {
    tag, attrs: attrs || {}, children: [], style: {}, value: '', scrollTop: 0, scrollHeight: 0, clientHeight: 0, dataset: {},
    get className() { return this.attrs.class || ''; }, set className(v) { this.attrs.class = v; },
    classList: {
      contains: c => e.className.split(' ').includes(c),
      add: c => { if (!e.classList.contains(c)) e.className = (e.className + ' ' + c).trim(); },
      remove: c => { e.className = e.className.split(' ').filter(x => x !== c).join(' '); },
      toggle: (c, on) => { (on ?? !e.classList.contains(c)) ? e.classList.add(c) : e.classList.remove(c); },
    },
    replaceChildren(...k) { if (k.some(c => c == null || Array.isArray(c))) fail('replaceChildren with ' + k); this.children = k; },
    append(...k) { this.children.push(...k); },
    replaceWith() {}, focus() { doc.activeElement = e; }, blur() {}, scrollIntoView() {},
    addEventListener(ev, fn) { on[ev] = fn; },
    fire(ev, x) { return on[ev] && on[ev]({ preventDefault() {}, stopPropagation() {}, ...x }); },
    querySelector(sel) { return all(e, sel)[0] || null; },
    querySelectorAll(sel) { return all(e, sel); },
    get text() { return this.children.map(c => typeof c === 'object' ? c.text : String(c)).join(''); },
    set textContent(v) { this.children = [String(v)]; }, get textContent() { return this.text; },
  };
  return e;
}
const walk = (e, f) => { if (typeof e !== 'object') return; f(e); e.children.forEach(c => walk(c, f)); };
const all = (root, sel) => { const out = []; const cls = sel.replace(/^\./, ''); walk(root, x => { if (x !== root && x.classList.contains(cls)) out.push(x); }); return out; };
const find = (root, pred) => { let f = null; walk(root, x => { if (!f && pred(x)) f = x; }); return f; };
function h(tag, attrs, ...children) {
  const e = el(tag, {});
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v); else if (k === 'value') e.value = v; else e.attrs[k] = v;
  }
  e.children = children.flat(Infinity).filter(c => c != null && c !== false);
  return e;
}
const dialog = el('dialog');
dialog.showModal = () => {}; dialog.close = () => {};
const ids = { 'chat-sidebar': el('aside'), 'chat-main': el('main'), 'chat-thread': el('section', { class: 'chat-thread hidden' }), dialog, favicon: el('link') };
const doc = { activeElement: null, getElementById: id => ids[id] || null, hasFocus: () => focused };
let focused = true;
global.document = doc;
global.location = { hash: '', replace(h) { this.hash = h; } };
global.history = { back() {}, forward() {} };
const badges = [], notes = [];
Object.defineProperty(global, 'navigator', { configurable: true, value: { setAppBadge: n => { badges.push(n === undefined ? 'dot' : n); return Promise.resolve(); }, clearAppBadge: () => { badges.push('clear'); return Promise.resolve(); } } });
global.Notification = function (title, opts) { notes.push({ title, ...opts }); };
Notification.permission = 'granted';
global.window = { focus() {}, addEventListener() {}, Notification };

// app.js's helpers, as stubs.
const toasts = [], calls = [];
const toast = m => toasts.push(m), ago = () => '1m ago', fmtTime = () => '', trunc = s => s, markdown = s => [String(s)];
const hint = k => h('span', { class: 'kbd-hint' }, k), kindBadge = k => k && k !== 'task' ? h('span', {}, k) : null;
const statusText = { needs_you: 'Needs you', review: 'For review', running: 'Running', backlog: 'Backlog', done: 'Done' };
const select = (options, value, attrs) => { const e = h('select', attrs, options.map(([v, l]) => h('option', { value: v }, l))); e.value = String(value); return e; };
const recall = () => null, remember = () => {}, flag = () => false, showHints = () => {}, onShortcut = () => {}, shortcutsDialog = () => {};
const appName = () => 'board'; // keeps channels.js from booting
const submitOnCmdEnter = () => {}, cancelButton = () => h('button', {}, 'Cancel'), openTerminal = () => {}, taskSearch = () => ({ el: h('div'), input: el('input') });
let picker = null;
const pickerDialog = o => { picker = o; };
const go = hash => { location.hash = hash; };
let replies = {};
const api = async (method, path, body) => {
  calls.push([method, path, body]);
  const r = replies[method + ' ' + path];
  return typeof r === 'function' ? r(body) : r === undefined ? null : JSON.parse(JSON.stringify(r));
};

// Sloppy direct eval: channels.js's functions land here; its consts come back from it.
const { chat } = eval(src.replace("'use strict';", '') + '\n;({ chat })');

(async () => {
// Addresses.
eq(parseChatHash('#/c/12'), { view: 'channel', id: 12, thread: 0 }, 'channel');
eq(parseChatHash('#/c/inbox/t/5'), { view: 'channel', id: 'inbox', thread: 5 }, 'inbox thread');
eq(parseChatHash('#/threads/t/9'), { view: 'threads', id: 0, thread: 9 }, 'threads');
eq(parseChatHash('#/unreads'), { view: 'unreads', id: 0, thread: 0 }, 'unreads');
eq(parseChatHash('#/task/7'), { view: 'task', id: 0, thread: 7 }, 'task link');
for (const x of ['', '#/board', '#/c/x', '#/c/', undefined]) eq(parseChatHash(x), null, 'not chat: ' + x);
eq(chatHashOf({ view: 'channel', id: 12, thread: 5 }), '#/c/12/t/5', 'hash of thread');
eq(chatHashOf({ view: 'channel', id: 12, thread: 5 }, 0), '#/c/12', 'hash without thread');
eq(chatHashOf({ view: 'threads', id: 0 }, 3), '#/threads/t/3', 'threads hash');
eq(threadHash(4, null), '#/c/inbox/t/4', 'inbox thread hash');
eq(channelSlug('  Budget  Forecast_x '), 'budget-forecast-x', 'slug');

// The sidebar.
const data = {
  channels: [
    { id: 10, name: 'alpha', notify: 'default', unread: 2, hard: 1, slack: '' },
    { id: 11, name: 'beta', notify: 'muted', unread: 0, hard: 0, slack: '' },
    { id: 12, name: 'gamma', notify: 'default', unread: 0, hard: 0, slack: 'https://acme.slack.com/archives/C1' },
    { id: 13, name: 'delta', notify: 'all', unread: 3, hard: 3, slack: '' },
  ],
  inbox: { unread: 1, hard: 1 },
  threads: [
    { task_id: 20, title: 'Split it', channel: 'alpha', parent_id: 10, unread: 2, hard: 2, open_question: true, status: 'running' },
    { task_id: 21, title: 'Loose', channel: 'inbox', parent_id: null, unread: 1, hard: 1, open_question: false, status: 'backlog' },
  ],
};
chat.data = data;
chat.cur = { view: 'channel', id: 12, thread: 0 };
drawSidebar();
const side = ids['chat-sidebar'];
const items = side.querySelectorAll('.chat-item');
eq(items.map(i => i.attrs.href), ['#/unreads', '#/threads', '#/c/inbox', '#/c/10', '#/c/11', '#/c/12', '#/c/13'], 'sidebar order');
eq(items.map(i => i.classList.contains('unread')), [true, true, true, true, false, false, true], 'bold when unread');
eq(items.map(i => i.querySelector('.chat-count')?.text || ''), ['', '3', '1', '1', '', '', '3'], 'notifying counts');
eq(items.map(i => i.classList.contains('muted')), [false, false, false, false, true, false, false], 'muted greyed');
eq(items.map(i => !!i.querySelector('.chat-slack')), [false, false, false, false, false, true, false], 'Slack mark');
eq(items.map(i => i.classList.contains('active')), [false, false, false, false, false, true, false], 'open channel');

// ⌥↑ / ⌥↓ and the unread ones.
const entries = sidebarEntries(data);
eq(stepEntry(entries, chat.cur, 1, false).id, 13, 'next');
eq(stepEntry(entries, chat.cur, -1, false).id, 11, 'previous');
eq(stepEntry(entries, { view: 'channel', id: 13 }, 1, false).view, 'unreads', 'wraps');
eq(stepEntry(entries, chat.cur, 1, true).id, 13, 'next unread');
eq(stepEntry(entries, { view: 'channel', id: 13 }, 1, true).id, 'inbox', 'next unread wraps past Unreads and Threads');
eq(stepEntry(entries, chat.cur, -1, true).id, 10, 'previous unread');
eq(stepEntry(sidebarEntries({ ...data, channels: [], inbox: { unread: 0, hard: 0 } }), chat.cur, 1, true), null, 'nothing unread');
location.hash = '#/c/12';
stepChat(1, false);
eq(location.hash, '#/c/13', 'stepChat moves');

// The badge: channels' and #inbox's notifying messages and channel threads' (#inbox's are in its count).
eq(badgeState(data), { hard: 1 + 3 + 1 + 2, soft: true }, 'badge');
drawBadge();
eq([document.title, badges.at(-1)], ['(7) Channels', 7], 'number');
chat.data = { channels: [{ ...data.channels[1], unread: 1 }], inbox: { unread: 0, hard: 0 }, threads: [] };
drawBadge();
eq([document.title, badges.at(-1)], ['• Channels', 'dot'], 'dot');
chat.data = { channels: [], inbox: { unread: 0, hard: 0 }, threads: [] };
drawBadge();
eq([document.title, badges.at(-1)], ['Channels', 'clear'], 'nothing');
if (!ids.favicon.href.startsWith('data:image/svg+xml,')) fail('favicon not drawn');

// Silent notifications for what newly notifies, not on the first poll nor for what is being looked at.
chat.seenHard = null;
chat.data = data;
chat.cur = { view: 'channel', id: 10, thread: 0 };
announceHard();
eq(notes.length, 0, 'first poll is quiet');
chat.data = { ...data, channels: data.channels.map(c => c.id === 13 ? { ...c, hard: 4 } : c.id === 10 ? { ...c, hard: 5 } : c),
  threads: [...data.threads, { task_id: 22, title: 'New one', channel: 'delta', parent_id: 13, unread: 1, hard: 1, status: 'review' }] };
announceHard();
eq(notes.map(n => [n.title, n.body, n.silent, n.tag]), [['#delta', '4 new', true, 'channels-c13'], ['New one', '#delta', true, 'channels-t22']], 'notifications');
announceHard();
eq(notes.length, 2, 'no repeat');
eq(freshHard({ c1: { n: 2 } }, { c1: { n: 1 } }, ''), [], 'fewer is not new');

// Grouping by day and author, the "New" line before the first new message not the user's.
const msgs = [
  { id: 1, session_id: null, author: '', body: 'mine', created_at: '2026-12-20T09:00:00' },
  { id: 2, session_id: 7, session_title: 'Agent', author: '', body: 'a', created_at: '2026-12-20T09:01:00' },
  { id: 3, session_id: 7, session_title: 'Agent', author: '', body: 'b', created_at: '2026-12-20T09:02:00' },
  { id: 4, session_id: 7, session_title: 'Agent', author: '', body: 'c', created_at: '2026-12-21T09:00:00' },
  { id: 5, session_id: null, author: 'Ana', body: 'slack', created_at: '2026-12-21T09:01:00', question: false },
  { id: 6, session_id: null, author: '', body: 'mine again', created_at: '2026-12-21T09:02:00', thread_task_id: 20,
    thread: { task_id: 20, title: 'Split it', status: 'needs_you', reply_count: 3, last_reply_at: '2026-12-21T10:00:00', unread: 1, hard: 1 } },
];
eq(groupMessages(msgs).map(d => [d.day, d.groups.map(g => [g.key, g.msgs.map(m => m.id)])]),
  [['2026-12-20', [['me', [1]], ['s7', [2, 3]]]], ['2026-12-21', [['s7', [4]], ['a:Ana', [5]], ['me', [6]]]]], 'groups');
eq(firstNew(msgs, 1), 2, 'first new');
eq(firstNew([msgs[0], msgs[5]], 0), 0, 'own messages are never new');
eq([authorName(msgs[0]), authorName(msgs[1]), authorName(msgs[4]), authorName({ author: 'Workflow' })], ['You', 'Agent', 'Ana (Slack)', 'Workflow'], 'authors');
const listed = messageList(msgs, { lastRead: 2, onThread: () => {} });
const kinds = listed.map(e => e.classList.contains('chat-day') ? 'day' : e.classList.contains('chat-new-line') ? 'NEW' : e.attrs['data-id']);
eq(kinds, ['day', 1, 2, 'NEW', 3, 'day', 4, 5, 6], 'list with the New line');
eq(listed.filter(e => e.classList?.contains('first')).map(e => e.attrs['data-id']), [1, 2, 3, 4, 5, 6], 'names start a run, a day or the new part');
const root = listed.at(-1);
const sum = root.querySelector('.chat-thread-sum');
eq([sum.text.includes('3 replies'), sum.text.includes('Needs you'), sum.classList.contains('unread')], [true, true, true], 'thread summary');
eq(listed.map(e => !!e.querySelector?.('.chat-edit')), [false, true, false, false, false, false, false, false, false], 'only own plain messages are editable');

// Opening a channel draws it and marks it read while the window has the focus; not without it.
const page = { last_read_id: 2, messages: msgs.slice(0, 4) };
replies = { 'GET /api/tasks/10': { task: { id: 10, title: 'alpha', description: 'topic', status: 'backlog' } }, 'GET /api/channels/10/messages': page };
chat.data = data;
calls.length = 0;
focused = false;
let p = await channelPage(10);
eq(calls.filter(c => c[0] === 'POST').length, 0, 'not read without focus');
focused = true;
await p.reload();
eq(calls.filter(c => c[0] === 'POST').map(c => c[1]), ['/api/tasks/10/read'], 'read on view');
if (!find(p.el, x => x.classList.contains('chat-new-line'))) fail('channel lacks the New line');
eq(find(p.el, x => x.tag === 'select').value, 'default', 'notify shown');
// Sending: the message goes on the channel's thread.
const input = find(p.el, x => x.tag === 'textarea');
input.value = 'hello';
await input.fire('keydown', { key: 'Enter' });
eq(calls.filter(c => c[0] === 'POST' && c[1] === '/api/tasks/10/messages').map(c => c[2]), [{ body: 'hello' }], 'composer posts');
// Esc: marks the channel read and closes the thread panel; ⇧Esc: everything.
chat.page = p; chat.panel = { id: 20 }; chat.cur = { view: 'channel', id: 10, thread: 20 };
calls.length = 0;
await chatEscape();
eq([location.hash, calls.filter(c => c[0] === 'POST').map(c => c[1])], ['#/c/10', ['/api/tasks/10/read']], 'Esc');
chat.panel = null;
calls.length = 0;
await markEverythingRead();
eq(calls[0], ['POST', '/api/channels/read-all', undefined], '⇧Esc');
// #inbox: Esc marks all its tasks read.
replies['GET /api/channels/inbox/messages'] = { last_read_id: 0, messages: [{ id: 0, body: '#21 Loose', created_at: '2026-12-21T09:00:00', thread_task_id: 21,
  thread: { task_id: 21, title: 'Loose', kind: 'task', status: 'backlog', reply_count: 1, unread: 1, hard: 1 } }] };
p = await channelPage('inbox');
chat.page = p;
calls.length = 0;
await chatEscape();
eq(calls.filter(c => c[0] === 'POST').map(c => c[1]), ['/api/channels/inbox/read'], 'Esc in #inbox');
if (find(p.el, x => x.tag === 'textarea')) fail('#inbox has a composer');

// ⌥⇧U: the open thread, else the channel; #inbox can't be muted.
chat.panel = { id: 20, notify: () => 'default', reload() {} };
calls.length = 0;
await toggleMute();
eq(calls[0], ['PUT', '/api/tasks/20/notify', { notify: 'muted' }], 'mute thread');
chat.panel = null; chat.cur = { view: 'channel', id: 11, thread: 0 };
calls.length = 0;
await toggleMute();
eq(calls[0], ['PUT', '/api/tasks/11/notify', { notify: 'default' }], 'unmute channel');
chat.cur = { view: 'channel', id: 'inbox', thread: 0 };
calls.length = 0;
await toggleMute();
eq([calls.length, toasts.at(-1)], [0, 'Open a channel or a thread to mute it'], 'inbox');

// Where the router passed a message on: news only when a session was started or could not take it.
toasts.length = 0;
routedToast({ routed: { session_id: 7 } });
routedToast({});
routedToast({ routed: { session_id: 8, started: true } });
routedToast({ routed: { error: 'session runs on mini; open it there' } });
eq(toasts, ['Started session #8 for it', 'Not passed on: session runs on mini; open it there'], 'routed toasts');

// ⌥⇧M: another channel, back to #inbox or a new channel.
chat.cur = { view: 'channel', id: 'inbox', thread: 0 };
await moveToChannelDialog();
eq(toasts.at(-1), 'Open a thread to move it', 'needs a thread');
chat.cur = { view: 'channel', id: 10, thread: 20 };
replies['GET /api/tasks/20'] = { task: { id: 20, title: 'Split it', kind: 'task', parent_id: 10 } };
await moveToChannelDialog();
eq(picker.items.map(x => x.new ? '+' : x.inbox ? 'inbox' : x.id), ['+', 'inbox', 11, 12, 13], 'targets');
calls.length = 0;
await picker.onPick(picker.items.find(x => x.id === 12));
eq([calls[0], location.hash], [['POST', '/api/tasks/20/channel', { channel_id: 12 }], '#/c/12/t/20'], 'moved');
await picker.onPick(picker.items.find(x => x.inbox));
eq([calls.filter(c => c[1] === '/api/tasks/20/channel').at(-1)[2], location.hash], [{ channel_id: null }, '#/c/inbox/t/20'], 'back to inbox');
picker.onPick(picker.items[0]);
const dlg = ids.dialog;
const nameInput = find(dlg, x => x.tag === 'input');
nameInput.value = 'New Place';
replies['POST /api/tasks/20/channel'] = {};
replies['GET /api/tasks/20'] = { task: { id: 20, parent_id: 30 } };
dlg.close = () => {};
await find(dlg, x => x.tag === 'button' && x.text.startsWith('Create and move')).fire('click');
eq([calls.filter(c => c[1] === '/api/tasks/20/channel').at(-1)[2], location.hash], [{ new_channel: { name: 'New Place', topic: '' } }, '#/c/30/t/20'], 'new channel');

// ⌥N: a channel with a first message.
dlg.showModal = () => {};
newChannelDialog();
find(dlg, x => x.tag === 'input').value = 'ideas';
find(dlg, x => x.tag === 'textarea').value = 'first!';
replies['POST /api/channels'] = { id: 40 };
calls.length = 0;
await find(dlg, x => x.tag === 'button' && x.text.startsWith('Create')).fire('click');
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/channels', { name: 'ideas', topic: '' }], ['/api/tasks/40/messages', { body: 'first!' }]], 'new channel posts');
eq(location.hash, '#/c/40', 'opens it');
})().catch(e => fail(e.stack));
`
