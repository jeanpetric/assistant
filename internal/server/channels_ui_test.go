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
    setAttribute(k, v) { this.attrs[k] = String(v); }, removeAttribute(k) { delete this.attrs[k]; },
    replaceWith() {}, remove() { this.removed = true; }, focus() { doc.activeElement = e; }, blur() {}, scrollIntoView() {},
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
const doc = { documentElement: el('html'), activeElement: null, getElementById: id => ids[id] || null, hasFocus: () => focused };
let focused = true;
global.document = doc;
global.location = { hash: '', replace(h) { this.hash = h; } };
global.history = { back() {}, forward() {} };
const badges = [], notes = [];
Object.defineProperty(global, 'navigator', { configurable: true, value: { setAppBadge: n => { badges.push(n === undefined ? 'dot' : n); return Promise.resolve(); }, clearAppBadge: () => { badges.push('clear'); return Promise.resolve(); } } });
global.Notification = function (title, opts) { notes.push({ title, ...opts, click: () => this.onclick() }); };
Notification.permission = 'granted';
global.window = { focus() {}, addEventListener() {}, Notification };

// app.js's helpers, as stubs.
const toasts = [], calls = [];
const toast = m => toasts.push(m), ago = () => '1m ago', fmtTime = () => '', trunc = s => s, markdown = (s, o) => o && o.text ? o.text(String(s)) : [String(s)];
const hint = k => h('span', { class: 'kbd-hint' }, k), kindBadge = k => k && k !== 'task' ? h('span', {}, k) : null;
const statusText = { needs_you: 'Needs you', review: 'For review', running: 'Running', backlog: 'Backlog', done: 'Done' };
const select = (options, value, attrs) => { const e = h('select', attrs, options.map(([v, l]) => h('option', { value: v }, l))); e.value = String(value); return e; };
const stored = {}, recall = k => stored[k] ?? null, remember = (k, v) => { if (k === 'chat.theme') stored[k] = v; }, flag = () => false, showHints = () => {}, onShortcut = () => {}, shortcutsDialog = () => {};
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

// The status bar: last in the sidebar, how many agent sessions run.
const bar = running => { chat.data = { ...data, running }; drawSidebar(); const b = side.children.at(-1); return [b.classList.contains('chat-statusbar'), b.text, b.querySelector('.chat-running').classList.contains('on')]; };
eq(bar(3), [true, '3 active agents', true], 'agents at work');
eq(bar(1), [true, '1 active agent', true], 'one agent');
eq(bar(0), [true, 'No active agents', false], 'nobody at work');
chat.data = data;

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

// A mention of you (@jean) pings with sound, once (the board app's tag), not on the first poll nor
// for what is being looked at; its thread's silent notification is left out.
notes.length = 0;
chat.lastNoteId = null; chat.seenHard = null;
chat.data = data;
const mention = (id, task, who = '@coder') => ({ id, task_id: task, task_title: 'Task ' + task, message: who + ' mentioned you: @jean look' });
announceHard(announceMentions([mention(5, 22)]));
eq(notes.length, 0, 'first poll pings nothing');
chat.data = { ...data, threads: [...data.threads, { task_id: 30, title: 'Pinged', channel: 'delta', parent_id: 13, unread: 1, hard: 1, status: 'review' }] };
chat.cur = { view: 'channel', id: 10, thread: 0 };
announceHard(announceMentions([mention(7, 30), { id: 6, task_id: 30, message: 'Agent needs your input in "x": it asked a question' }, mention(5, 22)]));
eq(notes.map(n => [n.title, n.body, !!n.silent, n.tag]), [['@coder mentioned you: @jean look', 'Task 30', false, 'assistant-7']], 'mention pings, its thread not again');
announceHard(announceMentions([mention(7, 30)]));
eq(notes.length, 1, 'no repeat ping');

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
eq([authorName(msgs[0]), authorName(msgs[1]), authorName(msgs[4]), authorName({ author: 'Workflow' }), authorName({ author: 'Channels' })],
  ['You', 'Agent', 'Ana (Slack)', 'Workflow', 'Channels'], 'authors');
const av = m => { const a = avatar(m); return [a.text, a.cls || (a.hue >= 0 && a.hue < 360 ? 'hue' : 'none')]; };
eq([av(msgs[0]), av(msgs[1]), av(msgs[4]), av({ author: 'Workflow' }), av({ author: 'Channels' }), av({ session_id: 9, session_title: '@coder' })],
  [['Y', 'me'], ['A', 'hue'], ['A', 'hue'], ['⚙', 'system'], ['⚙', 'system'], ['C', 'hue']], 'avatars: initial, the app gets a gear');
eq(avatar({ session_id: 9, session_title: '@coder' }).hue, avatar({ session_id: 12, session_title: '@coder' }).hue, 'an author keeps its colour');
eq(avatar({ session_id: 9, session_title: '@coder' }).hue !== avatar({ session_id: 9, session_title: '@lead' }).hue, true, 'authors differ in colour');
const listed = messageList(msgs, { lastRead: 2, onThread: () => {} });
const kinds = listed.map(e => e.classList.contains('chat-day') ? 'day' : e.classList.contains('chat-new-line') ? 'NEW' : e.attrs['data-id']);
eq(kinds, ['day', 1, 2, 'NEW', 3, 'day', 4, 5, 6], 'list with the New line');
eq(listed.filter(e => e.classList?.contains('first')).map(e => e.attrs['data-id']), [1, 2, 3, 4, 5, 6], 'names start a run, a day or the new part');
eq(listed.filter(e => e.querySelector?.('.chat-avatar')).map(e => e.attrs['data-id']), [1, 2, 3, 4, 5, 6], 'an avatar starts each run');
const root = listed.at(-1);
const sum = root.querySelector('.chat-thread-sum');
eq([sum.text.includes('3 replies'), sum.text.includes('Needs you'), sum.classList.contains('unread')], [true, false, true], 'thread summary: the status is in the header');
eq(root.querySelector('.chat-msg-head').children.map(c => c.classList.contains('chat-status') ? 'status' : c.tag), ['strong', 'status', 'span'], 'header: name, status, time');
eq(root.querySelector('.chat-msg-head').querySelector('.chat-status')?.text, 'Needs you', 'header status');
const cont = chatMessageEl({ id: 70, body: 'x', created_at: '2026-12-21T10:04:00', thread: { task_id: 7, reply_count: 1, status: 'running' } }, { onThread: () => {} });
eq(cont.querySelector('.chat-thread-sum').querySelector('.chat-status')?.text, 'Running', 'no header: the status stays in the summary');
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

// The Agents page's addresses.
eq(parseChatHash('#/agents'), { view: 'agents', id: '', thread: 0 }, 'agents');
eq(parseChatHash('#/agents/5'), { view: 'agents', id: '5', thread: 0 }, 'an agent');
eq(parseChatHash('#/agents/team/new'), { view: 'agents', id: 'team/new', thread: 0 }, 'new team');
eq(parseChatHash('#/agents/bogus'), { view: 'agents', id: '', thread: 0 }, 'unknown agent address');
eq(chatHashOf({ view: 'agents', id: 'team/3' }), '#/agents/team/3', 'team hash');
for (const [hash, id] of [['#/skills', ''], ['#/skills/12', '12'], ['#/skills/new', 'new']]) {
  eq(parseChatHash(hash), { view: 'skills', id, thread: 0 }, hash);
  eq(chatHashOf(parseChatHash(hash)), hash, hash + ' back');
}
eq(parseChatHash('#/skills/bogus').id, '', 'unknown skill address');

// /invite and /kick in a message box.
eq(parseSlash('/invite @qa, coding'), { cmd: 'invite', handles: ['@qa', '@coding'] }, 'invite');
eq(parseSlash('/kick @Review-Platform'), { cmd: 'kick', handles: ['@review-platform'] }, 'kick');
eq(parseSlash('/remove @qa').cmd, 'kick', 'remove is kick');
eq(!!parseSlash('/invite').error, true, 'invite needs a handle');
eq(!!parseSlash('/deploy now').error, true, 'unknown command');
eq(parseSlash('hello /invite @qa'), null, 'not a command');
replies['POST /api/tasks/10/members'] = b => ({ agents: b.handle === '@coding' ? ['@dev', '@review-correctness'] : [] });
replies['DELETE /api/tasks/10/members/%40qa'] = { agents: ['@qa'] };
calls.length = 0; toasts.length = 0;
eq(await slashCommand(10, '/invite @coding @dev'), true, 'command handled');
eq(await slashCommand(10, 'just text'), false, 'text is a message');
await slashCommand(10, '/kick @qa');
eq(calls.map(c => [c[0], c[1], c[2]]), [['POST', '/api/tasks/10/members', { handle: '@coding' }], ['POST', '/api/tasks/10/members', { handle: '@dev' }],
  ['DELETE', '/api/tasks/10/members/%40qa', undefined]], 'member calls');
eq(toasts, ['@dev, @review-correctness joined', '@dev is here already', '@qa left'], 'member toasts');
// The composer runs it instead of posting it.
replies['GET /api/tasks/10/members'] = [{ agent_id: 0, handle: '@jean', name: 'Jean', user: true }, { agent_id: 3, handle: '@dev', role: 'builds', team_handle: '@coding', paused: false },
  { agent_id: 4, handle: '@qa', role: 'tests', team_handle: '', paused: true }];
p = await channelPage(10);
const box = find(p.el, x => x.tag === 'textarea');
calls.length = 0;
box.value = '/invite @coding';
await box.fire('keydown', { key: 'Enter' });
eq(calls.filter(c => c[0] === 'POST' && !c[1].endsWith('/read')).map(c => c[1]), ['/api/tasks/10/members'], 'composer runs the command, posts no message');

// The member list: you (@jean, no Remove), @lead, the agents with their team; Remove kicks one.
const membersBtn = find(p.el, x => x.classList.contains('chat-members-btn'));
eq(membersBtn.text, '👤 4', 'members count');
const pop = find(p.el, x => x.classList.contains('chat-members'));
replies['GET /api/agents'] = [{ id: 1, handle: '@lead' }, { id: 3, handle: '@dev' }];
replies['GET /api/teams'] = [{ id: 7, handle: '@coding' }];
await membersBtn.fire('click');
eq(pop.classList.contains('hidden'), false, 'popover open');
const rows = pop.querySelectorAll('.chat-member');
eq(rows.map(r => r.text.replace('Remove', '').trim()), ["@jeanyou (Jean): agents tag you with @jean", "@leadthe channel's router, in every channel", '@devwith @coding', '@qapaused'], 'member rows');
eq(rows[0].querySelectorAll('button').length, 0, '@jean has no Remove');
// The invite box's picker: agents and teams not yet in the channel (nor @lead), filtered as you type.
const inviteBox = find(pop, x => x.tag === 'input');
const invitePick = find(pop, x => x.classList.contains('chat-mention'));
const picked = l => l.querySelectorAll('.chat-mention-item').map(x => x.children[0].text);
await new Promise(r => setTimeout(r));
eq([invitePick.classList.contains('hidden'), picked(invitePick)], [false, ['@coding']], 'invite picker on open');
inviteBox.value = 'zz'; await inviteBox.fire('input');
eq(invitePick.classList.contains('hidden'), true, 'no match hides it');
inviteBox.value = '@cod'; await inviteBox.fire('input');
await inviteBox.fire('keydown', { key: 'Enter' });
eq([inviteBox.value, invitePick.classList.contains('hidden')], ['@coding ', true], 'Enter picks the handle');
inviteBox.value = '';
replies['DELETE /api/tasks/10/members/%40dev'] = { agents: ['@dev'] };
calls.length = 0;
await find(rows[2], x => x.tag === 'button').fire('click');
eq(calls[0].slice(0, 2), ['DELETE', '/api/tasks/10/members/%40dev'], 'Remove kicks');
const inviteInput = find(pop, x => x.tag === 'input');
inviteInput.value = '@qa';
calls.length = 0;
await find(pop, x => x.tag === 'button' && x.text === 'Invite').fire('click');
eq(calls[0], ['POST', '/api/tasks/10/members', { handle: '@qa' }], 'Invite');
// Esc closes the popover: in its invite box, and anywhere else, without marking read.
await pop.fire('keydown', { key: 'Escape' });
eq(pop.classList.contains('hidden'), true, 'Esc in the popover closes it');
await membersBtn.fire('click');
chat.page = p;
calls.length = 0;
await chatEscape();
eq([pop.classList.contains('hidden'), calls.length], [true, 0], 'Esc elsewhere closes the popover first');
await membersBtn.fire('click');
await membersBtn.fire('click');
eq([pop.classList.contains('hidden'), chat.closePopover], [true, null], 'the button closes it too');

// @-mentions in the message box.
eq(mentionAt('hi @co', 6), { start: 3, query: 'co' }, 'mention at caret');
eq(mentionAt('@', 1), { start: 0, query: '' }, 'bare @');
eq(mentionAt('mail a@b', 8), null, 'email is no mention');
eq(mentionAt('@dev done', 9), null, 'closed mention');
const roster = [{ handle: '@lead', name: 'Lead' }, { handle: '@coder', name: 'Coder' }, { handle: '@qa', name: 'Quality' }, { handle: '@review-code', name: 'Code reviewer' }];
eq(agentMatches(roster, 'co').map(x => x.handle), ['@coder', '@review-code'], 'matches by handle, prefix first');
eq(agentMatches(roster, 'qual').map(x => x.handle), ['@qa'], 'matches by name');
eq(agentMatches(roster, '').length, 4, 'empty query lists all');
const ta = box, menu = find(p.el, x => x.classList.contains('chat-mention') && x.classList.contains('up'));
ta.value = 'ask @'; ta.selectionStart = 5;
await ta.fire('input');
eq([menu.classList.contains('hidden'), picked(menu)], [false, ['@jean', '@lead', '@dev', '@coding']], 'composer dropdown');
await ta.fire('keydown', { key: 'ArrowDown' });
await ta.fire('keydown', { key: 'ArrowDown' });
eq(menu.querySelectorAll('.selected').map(x => x.children[0].text), ['@dev'], 'arrow moves');
calls.length = 0;
await ta.fire('keydown', { key: 'Tab' });
eq([ta.value, menu.classList.contains('hidden'), calls.length], ['ask @dev ', true, 0], 'Tab inserts, sends nothing');
ta.value = 'x @'; ta.selectionStart = 3;
await ta.fire('input');
await ta.fire('keydown', { key: 'Escape' });
eq(menu.classList.contains('hidden'), true, 'Esc closes');
ta.value = 'x @l'; ta.selectionStart = 4;
await ta.fire('input');
find(menu, x => x.classList.contains('chat-mention-item')).fire('mousedown');
eq(ta.value, 'x @lead ', 'click picks');
ta.value = '';

// A proposal card: a new agent, Create / Edit… / Dismiss; an edit shows what it was.
const prop = { id: 9, status: 'pending', reason: 'Jean asked', agent: { handle: '@qa', role: 'tests PRs', instructions: 'test it', skills: [] } };
let card = proposalCard(prop);
eq(card.text.includes('New agent @qa') && card.text.includes('tests PRs') && card.text.includes('Jean asked'), true, 'new agent card');
eq(card.querySelectorAll('.chat-proposal-actions')[0].children.map(b => b.text), ['Create', 'Edit…', 'Dismiss'], 'card buttons');
replies['POST /api/proposals/9'] = { id: 9, status: 'applied' };
calls.length = 0;
await card.querySelectorAll('.chat-proposal-actions')[0].children[0].fire('click');
eq(calls[0], ['POST', '/api/proposals/9', { apply: true }], 'Create confirms');
calls.length = 0;
await card.querySelectorAll('.chat-proposal-actions')[0].children[2].fire('click');
eq(calls[0], ['POST', '/api/proposals/9', { apply: false }], 'Dismiss');
card = proposalCard({ ...prop, agent_id: 4, current: { handle: '@qa', role: 'tests', instructions: 'old' } });
eq([card.text.includes('Change @qa'), card.text.includes('(was tests)'), card.text.includes('New instructions')], [true, true, true], 'edit card');
eq(proposalCard({ ...prop, status: 'applied' }).querySelectorAll('.chat-proposal-actions').length, 0, 'decided card has no buttons');
const withCard = chatMessageEl({ id: 50, session_id: 2, session_title: '@lead', body: 'Create it?', created_at: '2026-12-21T09:00:00', proposal: prop }, { first: true });
if (!withCard.querySelector('.chat-proposal')) fail('message lacks its card');

// The Agents page: the lists, an agent's form saved, a new one from a template, a team.
global.confirm = () => true;
replies['GET /api/agents'] = [{ id: 1, handle: '@lead', role: 'router', skills: [], channels: 0, sessions: 2, cost_usd: 1.5 },
  { id: 3, handle: '@dev', role: 'builds', instructions: 'build', skills: [12], can_start_work: false, channels: 1, sessions: 0, cost_usd: 0 }];
replies['GET /api/teams'] = [{ id: 7, handle: '@coding', name: 'Coding', playbook: 'p', max_rounds: 0, agents: [3] }];
replies['GET /api/skills'] = [{ id: 12, name: 'Implement' }, { id: 18, name: 'Review: correctness' }];
replies['GET /api/agent-templates'] = { agents: [{ handle: '@reviewer', role: 'reviews', instructions: 'review', skills: [] }], teams: [{ handle: '@coding', playbook: 'x' }, { handle: '@review', playbook: 'y' }] };
let ap = await agentsPage('');
eq(ap.el.querySelectorAll('.chat-item').map(x => x.text), ['@lead', '@dev', '+ New agent', '@coding', '+ New team'], 'agents page list');
eq(ap.el.querySelectorAll('.chat-make-team').map(x => x.text), ['Make @review from your skills'], 'only missing teams to make');
ap = await agentsPage('3');
const instr = find(ap.el, x => x.tag === 'textarea');
eq(instr.value, 'build', 'instructions shown');
instr.value = 'build with tests';
const skillBoxes = ap.el.querySelectorAll('.chat-skill').map(l => l.children[0]);
eq(skillBoxes.map(b => b.checked), [true, false], 'skills ticked');
skillBoxes[1].checked = true;
calls.length = 0;
await find(ap.el, x => x.tag === 'button' && x.text === 'Save').fire('click');
const saved = calls.find(c => c[0] === 'PATCH');
eq([saved[1], saved[2].instructions, saved[2].skills, saved[2].handle], ['/api/agents/3', 'build with tests', [12, 18], '@dev'], 'agent saved');
replies['POST /api/agents'] = { id: 44 };
ap = await agentsPage('new');
const tplSel = find(ap.el, x => x.tag === 'select');
tplSel.value = '0';
tplSel.fire('change', { target: tplSel });
calls.length = 0;
await find(ap.el, x => x.tag === 'button' && x.text === 'Create').fire('click');
const created = calls.find(c => c[0] === 'POST' && c[1] === '/api/agents');
eq([created[2].handle, created[2].instructions, location.hash], ['@reviewer', 'review', '#/agents/44'], 'new agent from a template');
replies['POST /api/teams'] = { id: 8 };
ap = await agentsPage('team/new');
find(ap.el, x => x.tag === 'input' && x.attrs.placeholder === '@coding').value = '@research';
const agentBoxes = ap.el.querySelectorAll('.chat-skill').map(l => l.children[0]);
agentBoxes[0].checked = true;
calls.length = 0;
await find(ap.el, x => x.tag === 'button' && x.text === 'Create').fire('click');
eq(calls.find(c => c[1] === '/api/teams')[2], { handle: '@research', name: '', playbook: '', max_rounds: 0, agents: [3] }, 'new team');

// The Skills page: the list, a skill edited, deleted (after a confirm) and made.
replies['GET /api/skills'] = [{ id: 12, name: 'Implement', description: 'builds', body: 'do it', model: 'opus', artifact: false }, { id: 18, name: 'Review', body: 'r', model: '', artifact: true }];
const button = (root, text) => find(root, x => x.tag === 'button' && x.text === text);
let sp = await skillsPage('');
eq(sp.el.querySelectorAll('.chat-item').map(x => [x.text, x.attrs.href]), [['Implement', '#/skills/12'], ['Review', '#/skills/18'], ['+ New skill', '#/skills/new']], 'skills list');
sp = await skillsPage('99');
if (!sp.el.text.includes('No such skill.')) fail('an unknown skill says so');
sp = await skillsPage('12');
const skillBody = find(sp.el, x => x.tag === 'textarea');
eq(skillBody.value, 'do it', 'skill body shown');
skillBody.value = 'do it well';
replies['PATCH /api/skills/12'] = { id: 12 };
calls.length = 0;
await button(sp.el, 'Save').fire('click');
eq([calls[0], location.hash], [['PATCH', '/api/skills/12', { name: 'Implement', description: 'builds', body: 'do it well', model: 'opus', artifact: false }], '#/skills/12'], 'skill saved');
global.confirm = () => false;
calls.length = 0;
await button(sp.el, 'Delete').fire('click');
eq(calls.length, 0, 'delete not confirmed');
global.confirm = () => true;
replies['DELETE /api/skills/12'] = null;
await button(sp.el, 'Delete').fire('click');
eq([calls[0].slice(0, 2), location.hash], [['DELETE', '/api/skills/12'], '#/skills'], 'skill deleted');
sp = await skillsPage('new');
eq(button(sp.el, 'Delete'), null, 'nothing to delete yet');
find(sp.el, x => x.tag === 'input').value = ' Summary ';
find(sp.el, x => x.tag === 'textarea').value = 'sum up';
replies['POST /api/skills'] = { id: 21 };
calls.length = 0;
await button(sp.el, 'Create').fire('click');
eq([calls[0], location.hash], [['POST', '/api/skills', { name: 'Summary', description: '', body: 'sum up', model: '', artifact: true }], '#/skills/21'], 'skill made');
// Limits in the thread panel: held with Let go, pairs, decisions with overrides.
eq(limitsEl(10, { held: false, pairs: [], decisions: [] }, () => {}), null, 'no limits, nothing shown');
let reloaded = 0;
const buttons = root => { const out = []; walk(root, x => { if (x.tag === 'button') out.push(x); }); return out; };
const lim = limitsEl(10, { held: true, own: { held_reason: 'went 6 rounds' },
  pairs: [{ reviewer: '@rev', fixer: '@dev', rounds: 3, limit: 3, paused: false, asked: true }],
  decisions: [{ id: 5, decision: 'hold', rounds: 6, reviewer: '@rev', fixer: '@dev', reason: 'backstop', override: '' },
    { id: 4, decision: 'progress', more_rounds: 1, rounds: 3, reviewer: '@rev', fixer: '@dev', reason: 'converges', override: '' },
    { id: 3, decision: 'loop', rounds: 2, reason: 'x', override: 'progress +2' }] }, () => { reloaded++; });
eq(lim.querySelectorAll('.chat-pair').map(x => x.text), ['@rev ↔ @dev: 3/3 rounds · @lead decides'], 'pair line');
eq(lim.querySelectorAll('.chat-decision').map(x => buttons(x).map(b => b.text)), [['Let go'], ['More rounds', 'Pause'], []], 'override buttons');
calls.length = 0;
replies['PUT /api/tasks/10/limits'] = {};
replies['POST /api/lead-decisions/4/override'] = {};
await buttons(find(lim, x => x.classList.contains('chat-held')))[0].fire('click');
await buttons(lim.querySelectorAll('.chat-decision')[1])[1].fire('click');
eq(calls.map(c => [c[0], c[1], c[2]]), [['PUT', '/api/tasks/10/limits', { held: false }], ['POST', '/api/lead-decisions/4/override', { decision: 'loop', reason: 'paused by Jean' }]], 'limit calls');
eq(reloaded, 2, 'panel reloads');

// Reply in thread: the address, the action on a channel's messages (none in a thread or #inbox), the
// panel before the first reply, and sending it.
eq(parseChatHash('#/c/12/r/7'), { view: 'channel', id: 12, thread: 0, reply: 7 }, 'reply address');
eq(parseChatHash('#/c/inbox/r/7'), { view: 'channel', id: 'inbox', thread: 0 }, 'no reply in #inbox');
eq([panelKey({ thread: 5 }), panelKey({ thread: 0, reply: 7 }), panelKey({ thread: 0 })], ['t5', 'r7', ''], 'panel keys');
eq(chatHashOf({ view: 'channel', id: 12, thread: 0, reply: 7 }, 9), '#/c/12/t/9', 'reply → its thread');
const rmsgs = [
  { id: 70, author: '', body: 'mine', created_at: '2026-12-21T10:00:00' },
  { id: 71, session_id: 3, session_title: 'Lead', body: 'what now?', question: true, created_at: '2026-12-21T10:01:00' },
  { id: 72, author: 'Channels', body: '@qa joined', created_at: '2026-12-21T10:02:00', thread_task_id: 90, anchored: true,
    thread: { task_id: 90, title: '@qa joined', status: 'backlog', reply_count: 1 } },
];
replies = { 'GET /api/tasks/12': { task: { id: 12, title: 'ops', status: 'backlog' } }, 'GET /api/channels/12/messages': { last_read_id: 72, messages: rmsgs },
  'GET /api/tasks/12/members': [] };
chat.data = { channels: [{ id: 12, name: 'ops' }], inbox: {}, threads: [] };
chat.cur = { view: 'channel', id: 12, thread: 0 };
const rp = await channelPage(12);
chat.page = rp;
const replyBtns = rp.el.querySelectorAll('.chat-reply');
eq(replyBtns.length, 3, 'every channel message has Reply in thread');
eq(rp.el.querySelectorAll('.chat-edit').length, 1, 'Edit only on the own plain message');
eq([replyBtns[0].text, rp.el.querySelector('.chat-edit').text], ['💬', '✎'], 'icons, no words');
await replyBtns[2].fire('click');
eq(location.hash, '#/c/12/t/90', 'a message with a thread opens it');
await replyBtns[1].fire('click');
eq(location.hash, '#/c/12/r/71', 'a plain message opens a reply');
chat.cur = parseChatHash(location.hash);
const panel = await replyPanel(12, 71);
if (panel.el.querySelectorAll('.chat-reply').length) fail('a message in the panel has Reply in thread');
eq(panel.el.text.includes('what now?') && panel.el.text.includes('answers the open question'), true, 'panel shows the root and the hint');
eq(calls.some(c => c[1].includes('/thread')), false, 'nothing made before the first reply');
replies['POST /api/task-messages/71/thread'] = { task_id: 91, message: { id: 80, task_id: 91, answered_id: 71, queued: false } };
calls.length = 0; toasts.length = 0;
const pbox = find(panel.el, x => x.tag === 'textarea');
pbox.value = 'ship it';
await pbox.fire('keydown', { key: 'Enter' });
eq(calls.filter(c => c[0] === 'POST' && c[1].endsWith('/thread')).map(c => [c[1], c[2]]), [['/api/task-messages/71/thread', { body: 'ship it' }]], 'first reply posts');
eq([location.hash, toasts], ['#/c/12/t/91', ['Answer sent: the session continues']], 'opens the new thread');
// A message that has a thread by now opens it; one not shown goes back to the channel.
chat.cur = { view: 'channel', id: 12, thread: 0, reply: 72 };
eq(await replyPanel(12, 72), null, 'threaded message');
eq(location.hash, '#/c/12/t/90', 'replaced with its thread');
chat.cur = { view: 'channel', id: 12, thread: 0, reply: 5 };
eq(await replyPanel(12, 5), null, 'unknown message');
eq(location.hash, '#/c/12', 'back to the channel');
// The thread panel's messages get no Reply in thread.
replies['GET /api/threads/90'] = { task: { id: 90, title: '@qa joined', status: 'backlog', parent_id: 12 }, root: rmsgs[2], replies: [{ id: 81, author: '', body: 'hi', created_at: '2026-12-21T10:03:00' }], last_read_id: 81 };
replies['GET /api/sessions?task_id=90'] = [];
replies['GET /api/tasks/90/members'] = [];
const tp = await threadPanel(90);
eq(tp.el.querySelectorAll('.chat-reply').length, 0, 'no nesting');
// Its rarely used actions sit in the ⋯ menu, closed until asked for; picking one or Esc closes it.
const more = tp.el.querySelector('.chat-more'), moreList = tp.el.querySelector('.chat-more-menu');
eq([moreList.classList.contains('hidden'), moreList.children.map(x => x.text)], [true, ['Follow', 'Mute', 'Move to channel…', 'Open task ↗']], 'thread ⋯ menu');
eq(find(tp.el.querySelector('.chat-thread-meta'), x => x.tag === 'button'), null, 'no action buttons in the header');
await more.fire('click');
eq(moreList.classList.contains('hidden'), false, 'menu opens');
await moreList.fire('click');
eq(moreList.classList.contains('hidden'), true, 'picking closes it');
await more.fire('click');
await chatEscape();
eq([moreList.classList.contains('hidden'), chat.closePopover], [true, null], 'Esc closes the menu');

// The channel's ⋯ menu: the folder its agents start in, where it comes from, and a change of it.
chat.data = { ...data, projects: [{ id: 3, name: 'Private' }] };
const folderTask = { id: 10, title: 'alpha', description: '', status: 'backlog', project_id: 3 };
replies['GET /api/tasks/10'] = { task: folderTask, folder: { dir: '/home', from: 'project' }, default_folder: { dir: '/home', from: 'project' } };
replies['GET /api/channels/10/messages'] = page;
replies['GET /api/settings'] = { workdirs: ['/w/a', '/w/b'] };
const fp = await channelPage(10), fmenu = fp.el.querySelector('.chat-more-menu');
eq(fmenu.children.map(x => x.text), ['Agents start in /home (from the project Private)', 'Change folder…'], 'channel ⋯ menu');
await fmenu.children[1].fire('click');
const dirInput = find(dialog, x => x.tag === 'input');
eq([dirInput.value, find(dialog, x => x.tag === 'datalist').children.map(o => o.value), !!find(dialog, x => x.tag === 'button' && x.text.startsWith('Use '))], ['', ['/w/a', '/w/b'], false], 'folder dialog');
dirInput.value = ' /w/a ';
replies['GET /api/tasks/10'] = { task: folderTask, folder: { dir: '/w/a', from: 'channel' }, default_folder: { dir: '/home', from: 'project' } };
calls.length = 0;
await dirInput.fire('keydown', { key: 'Enter' });
await new Promise(r => setTimeout(r));
eq(calls.filter(c => c[0] === 'PATCH'), [['PATCH', '/api/tasks/10', { workdir: '/w/a' }]], 'folder saved');
eq(fmenu.children[0].text, 'Agents start in /w/a (set for this channel)', 'menu shows the new folder');
await fmenu.children[1].fire('click');
calls.length = 0;
await find(dialog, x => x.tag === 'button' && x.text === 'Use /home').fire('click');
eq(calls.filter(c => c[0] === 'PATCH').map(c => c[2]), [{ workdir: '' }], 'folder cleared');
chat.data = data;

// Reactions: chips under the message, with a count and who on hover; ✅ retires the task and says so,
// taking it off brings it back.
const rm = { id: 60, task_id: 90, author: '', body: 'done here', created_at: '2026-12-21T10:04:00',
  reactions: [{ emoji: '👀', by: ['@lead', '@coder'] }, { emoji: '👍', by: [''] }] };
const rel = chatMessageEl(rm, { first: true });
const chips = () => rel.querySelectorAll('.chat-reaction').map(c => [c.text, c.attrs.title, c.className.includes('mine')]);
eq(chips(), [['👀2', '@lead, @coder', false], ['👍', 'You', true]], 'reaction chips');
if (!rel.querySelector('.chat-react')) fail('no React button');
eq(rel.querySelector('.chat-actions').children.map(b => b.text), ['✅', '👀', '👍', '☺', '⏰', '✎'], 'hover toolbar: quick reactions, more, remind, edit');
calls.length = 0;
replies['POST /api/task-messages/60/reactions'] = { message: { ...rm, reactions: [...rm.reactions, { emoji: '👀', by: ['@lead', '@coder', ''] }] } };
await rel.querySelectorAll('.chat-quick')[1].fire('click');
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/task-messages/60/reactions', { emoji: '👀' }]], 'a quick reaction toggles it');
rm.reactions = [{ emoji: '👀', by: ['@lead', '@coder'] }, { emoji: '👍', by: [''] }];
rel.querySelector('.chat-reactions').draw();
eq(chatMessageEl({ body: 'local', created_at: '2026-12-21T10:04:00' }, {}).querySelectorAll('.chat-react').length, 0, 'no React without an id');
eq(chatMessageEl({ id: 61, body: 'x', created_at: '2026-12-21T10:04:00', reactions: [] }, {}).querySelector('.chat-reactions').className.includes('hidden'), true, 'no reactions: hidden');
replies['POST /api/task-messages/60/reactions'] = { message: { ...rm, reactions: [...rm.reactions, { emoji: '✅', by: [''] }] }, retired: 90 };
calls.length = 0; toasts.length = 0;
await toggleReaction(rm, '✅', rel.querySelector('.chat-reactions'));
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/task-messages/60/reactions', { emoji: '✅' }]], 'react posts');
eq([chips().map(c => c[0]), chips()[2][1], toasts], [['👀2', '👍', '✅'], 'You — take it off to bring the task back', ['#90 is done and archived']], 'retired');
replies['POST /api/task-messages/60/reactions'] = { message: { ...rm, reactions: rm.reactions.slice(0, 2) }, restored: 90 };
toasts.length = 0;
await rel.querySelectorAll('.chat-reaction')[2].fire('click');
eq([chips().map(c => c[0]), toasts], [['👀2', '👍'], ['#90 is back on the board']], 'restored');
// Archiving a channel: its header's Archive (confirmed) archives it and opens #inbox; an archived
// channel and its threads have Unarchive in place of the composer; the sidebar lists archived ones.
global.confirm = () => true;
replies['GET /api/tasks/10'] = { task: { id: 10, title: 'alpha', description: 'topic', status: 'backlog' } };
replies['GET /api/channels/10/messages'] = page;
let chp = await channelPage(10);
calls.length = 0;
await find(chp.el, x => x.tag === 'button' && x.text === 'Archive').fire('click');
eq([calls.filter(c => c[0] === 'POST').map(c => c[1]), location.hash], [['/api/channels/10/archive'], '#/c/inbox'], 'archive');
replies['GET /api/tasks/10'] = { task: { id: 10, title: 'alpha', description: 'topic', status: 'backlog', archived_at: '2026-12-21T12:00:00' } };
chp = await channelPage(10);
eq([!!find(chp.el, x => x.tag === 'textarea'), !!find(chp.el, x => x.tag === 'button' && x.text === 'Archive'), chp.el.querySelectorAll('.chat-archived').length], [false, false, 1], 'archived channel is read-only');
calls.length = 0;
await find(chp.el, x => x.tag === 'button' && x.text === 'Unarchive').fire('click');
eq(calls.filter(c => c[0] === 'POST').map(c => c[1]), ['/api/channels/10/unarchive'], 'unarchive');
replies['GET /api/threads/92'] = { task: { id: 92, title: 'old work', status: 'done', parent_id: 10, archived_at: '2026-12-21T12:00:00' }, root: null, replies: [], last_read_id: 0 };
replies['GET /api/sessions?task_id=92'] = [];
replies['GET /api/tasks/92/members'] = [];
const atp = await threadPanel(92);
eq([!!find(atp.el, x => x.tag === 'textarea'), atp.el.querySelectorAll('.chat-archived').length], [false, 1], 'thread of an archived channel is read-only');
replies['GET /api/channels?all=1'] = { channels: [{ id: 10, name: 'alpha', archived: true, topic: 't' }, { id: 11, name: 'beta', archived: false }], inbox: {} };
picker = null;
await archivedChannelsDialog();
eq(picker.items.map(c => c.name), ['alpha'], 'archived channels');
picker.onPick(picker.items[0]);
eq(location.hash, '#/c/10', 'opens an archived channel');
// Theme: follows the system until chosen; the sidebar's button goes System → Light → Dark → System,
// kept in the browser and set on the page's root.
const themeBtn = () => find(ids['chat-sidebar'], x => x.classList.contains('chat-theme'));
drawSidebar();
eq([themeBtn().text, themeBtn().attrs.title, doc.documentElement.attrs['data-theme']], ['◐', 'Theme: System (click for Light)', undefined], 'theme follows the system');
await themeBtn().fire('click');
eq([themeBtn().text, stored['chat.theme'], doc.documentElement.attrs['data-theme']], ['☀', 'light', 'light'], 'light');
await themeBtn().fire('click');
eq([themeBtn().text, stored['chat.theme'], doc.documentElement.attrs['data-theme']], ['☾', 'dark', 'dark'], 'dark');
await themeBtn().fire('click');
eq([themeBtn().text, stored['chat.theme'], 'data-theme' in doc.documentElement.attrs], ['◐', '', false], 'back to the system');
stored['chat.theme'] = 'bogus';
eq(chatTheme(), '', 'an unknown theme is the system');

// Reminders about messages (task #593). The presets, from a Wednesday and from a Monday afternoon.
const wed = new Date(2026, 11, 23, 14, 10);
eq(reminderPresets(wed).map(p => [p.label, p.at.getTime()]), [
  ['In 30 minutes', new Date(2026, 11, 23, 14, 40).getTime()], ['In 1 hour', new Date(2026, 11, 23, 15, 10).getTime()],
  ['In 3 hours', new Date(2026, 11, 23, 17, 10).getTime()], ['Tomorrow at 9:00', new Date(2026, 11, 24, 9).getTime()],
  ['Next Monday at 9:00', new Date(2026, 11, 28, 9).getTime()]], 'presets on a Wednesday');
eq(reminderPresets(new Date(2026, 11, 21, 16)).at(-1).at.getTime(), new Date(2026, 11, 28, 9).getTime(), 'next Monday from a Monday is a week on');
eq(reminderPresets(new Date(2026, 11, 27, 16)).at(-1).at.getTime(), new Date(2026, 11, 28, 9).getTime(), 'next Monday from a Sunday is tomorrow');
eq(reminderPresets(new Date(2026, 11, 31, 20)).at(3).at.getTime(), new Date(2027, 0, 1, 9).getTime(), 'tomorrow across the year');
eq([reminderWhen(new Date(2026, 11, 23, 15, 5), wed), reminderWhen(new Date(2026, 11, 24, 9), wed), reminderWhen(new Date(2026, 11, 28, 9), wed),
  reminderWhen(new Date(2027, 0, 4, 9), wed)], ['today at 15:05', 'tomorrow at 9:00', 'Mon, Dec 28 at 9:00', 'Mon, Jan 4, 2027 at 9:00'], 'when, in words');
const rOwn = { id: 1, message_id: 70, channel_id: 12, channel: 'ops', thread_id: null, title: 'ops', body: 'look\nat this', remind_at: '2026-12-21T09:00:00', fired_at: '2026-12-21T09:00:00' };
const rThread = { id: 2, message_id: 81, channel_id: 12, channel: 'ops', thread_id: 90, title: 'Fix it', body: 'in a thread', remind_at: '2026-12-29T09:00:00', fired_at: null };
const rInbox = { id: 3, message_id: 82, channel_id: null, channel: 'inbox', thread_id: 40, title: 'Loose', body: 'in inbox', remind_at: '2026-12-30T09:00:00', fired_at: null };
eq([reminderHash(rOwn), reminderHash(rThread), reminderHash(rInbox)], ['#/c/12/m/70', '#/c/12/t/90', '#/c/inbox/t/40'], 'a reminder links to its message');
eq([reminderWhere(rOwn), reminderWhere(rThread)], ['#ops', '#90 Fix it'], 'where, in words');
// The sidebar shows Reminders while there are any, the fired counted; the badge and a notification
// for one that fires.
const rdata = { channels: [{ id: 12, name: 'ops', unread: 0, hard: 0 }], inbox: { unread: 0, hard: 0 }, threads: [], reminders: [rThread] };
eq(sidebarEntries(rdata).map(e => [e.name, e.hard]), [['All unreads', 0], ['Threads', 0], ['Reminders', 0], ['inbox', 0], ['ops', 0]], 'Reminders in the sidebar');
eq(sidebarEntries({ ...rdata, reminders: [] }).map(e => e.name), ['All unreads', 'Threads', 'inbox', 'ops'], 'none: no entry');
eq(badgeState(rdata), { hard: 0, soft: false }, 'a pending reminder does not notify');
chat.data = rdata; chat.cur = { view: 'channel', id: 12, thread: 0 }; chat.seenHard = null;
announceHard();
const fired = { ...rdata, reminders: [rOwn, rThread] };
eq(badgeState(fired), { hard: 1, soft: true }, 'a fired one counts');
eq(sidebarEntries(fired)[2].hard, 1, 'and in the sidebar');
drawSidebar();
eq(ids['chat-sidebar'].querySelectorAll('.chat-item').map(i => i.attrs.href).slice(0, 4), ['#/unreads', '#/threads', '#/reminders', '#/c/inbox'], 'drawn above the channels');
chat.data = fired; notes.length = 0;
announceHard();
eq(notes.map(n => [n.title, n.body, n.tag]), [['Reminder: #ops', 'look at this', 'channels-r1']], 'notified once it fires');
calls.length = 0;
replies['POST /api/reminders/1/done'] = null;
replies['GET /api/channels'] = { channels: [], inbox: { unread: 0, hard: 0 }, projects: [], reminders: [] };
replies['GET /api/threads'] = [];
await notes[0].click();
eq([location.hash, calls.filter(c => c[0] !== 'GET').map(c => [c[0], c[1]])], ['#/c/12/m/70', [['POST', '/api/reminders/1/done']]], 'its click opens the message and takes it off');
eq(chat.data.reminders, [], 'off the sidebar and the badge at once');
eq(parseChatHash('#/reminders'), { view: 'reminders', id: 0, thread: 0 }, 'reminders address');
// ⏰ on every message; a preset sets the reminder.
const listeners = [];
doc.querySelector = () => null;
doc.addEventListener = (ev, fn) => listeners.push(fn);
const rmsg = chatMessageEl({ id: 70, author: 'Ana', body: 'look', created_at: '2026-12-21T10:00:00', reactions: [] }, { first: true });
const remindBtn = rmsg.querySelector('.chat-remind');
eq(remindBtn?.text, '⏰', 'remind button');
await remindBtn.fire('click');
const rmenu = rmsg.querySelector('.chat-remind-menu');
eq(rmenu.children.filter(x => x.tag === 'button').map(x => x.text), ['In 30 minutes', 'In 1 hour', 'In 3 hours', 'Tomorrow at 9:00', 'Next Monday at 9:00', 'Custom…'], 'menu');
calls.length = 0; toasts.length = 0;
replies['POST /api/task-messages/70/reminders'] = { id: 5 };
await rmenu.children.find(x => x.text === 'Tomorrow at 9:00').fire('click');
await new Promise(r => setTimeout(r, 0));
const tomorrow9 = new Date(); tomorrow9.setDate(tomorrow9.getDate() + 1); tomorrow9.setHours(9, 0, 0, 0);
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/task-messages/70/reminders', { remind_at: tomorrow9.toISOString() }]], 'sets the reminder');
eq(toasts, ["I'll remind you tomorrow at 9:00"], 'says when');
// The Reminders page: the fired under Due (Snooze), the pending under Upcoming (Change, Cancel).
chat.data = { ...fired, reminders: [rOwn, rThread, rInbox] };
const remp = remindersPage();
eq(remp.el.querySelectorAll('.chat-day').map(x => x.text), ['Due', 'Upcoming'], 'sections');
const rrows = remp.el.querySelectorAll('.chat-reminder');
eq(rrows.map(r => find(r, x => x.tag === 'a').attrs.href), ['#/c/12/m/70', '#/c/12/t/90', '#/c/inbox/t/40'], 'rows link to the messages');
eq(rrows.map(r => buttons(r).map(b => b.text)), [['Snooze'], ['Change', 'Cancel'], ['Change', 'Cancel']], 'row actions');
calls.length = 0;
replies['POST /api/reminders/1/done'] = null; replies['DELETE /api/reminders/2'] = null; replies['PATCH /api/reminders/1'] = {};
replies['GET /api/channels'] = { channels: [], inbox: { unread: 0, hard: 0 }, projects: [], reminders: [] };
replies['GET /api/threads'] = [];
await find(rrows[1], x => x.tag === 'a').fire('click');
eq(calls, [], 'opening a pending one keeps it');
await find(rrows[0], x => x.tag === 'a').fire('click');
await buttons(rrows[1])[1].fire('click');
await buttons(rrows[0])[0].fire('click');
await rrows[0].querySelector('.chat-remind-menu').children.find(x => x.text === 'In 1 hour').fire('click');
await new Promise(r => setTimeout(r, 0));
eq(calls.filter(c => c[0] !== 'GET').map(c => [c[0], c[1]]), [['POST', '/api/reminders/1/done'], ['DELETE', '/api/reminders/2'], ['PATCH', '/api/reminders/1']], 'opened, cancel, snooze');
eq(remp.el.querySelector('.chat-empty')?.text, 'No reminders. Hover a message and click ⏰ to be reminded of it.', 'empty once all are off');

// Names: @agents and @teams open their page on Agents, #channels (and #inbox) the channel; unknown
// ones, emails, a word's middle, a URL's fragment stay text.
const names = namesOf([{ kind: 'user', handle: '@jean' }, { kind: 'agent', id: 3, handle: '@qa' }, { kind: 'team', id: 2, handle: '@coding' }], [{ id: 10, name: 'impl-channels' }]);
eq(nameRefs('ask @QA and @coding in #impl-channels, #inbox.', names),
  ['ask ', { text: '@QA', href: '#/agents/3' }, ' and ', { text: '@coding', href: '#/agents/team/2' }, ' in ', { text: '#impl-channels', href: '#/c/10' }, ', ', { text: '#inbox', href: '#/c/inbox' }, '.'], 'name refs');
eq(nameRefs('@jean, @nobody, a@qa.io, x#impl-channels, /#impl-channels, #impl, @qa-', names), ['@jean, @nobody, a@qa.io, x#impl-channels, /#impl-channels, #impl, ', { text: '@qa', href: '#/agents/3' }, '-'], 'not names');
eq(nameRefs('', names), [], 'empty');

// Absolute local paths: links once the server says they exist.
eq(pathRefs('see /Users/j/a_b/x.go:12, (/tmp/c/) and/or https://x.io/y // 1/2 / „/tmp/d”.'),
  ['see ', { path: '/Users/j/a_b/x.go:12' }, ', (', { path: '/tmp/c/' }, ') and/or https://x.io/y // 1/2 / „', { path: '/tmp/d' }, '”.'], 'paths');
eq(pathRefs('/tmp - bilo'), [{ path: '/tmp' }, ' - bilo'], 'path first');
{
  const swapped = [];
  const label = t => h('code', {}, t);
  replies['POST /api/local-paths/check'] = { existing: ['/tmp/here'] };
  const here = pathLink('/tmp/here', label('/tmp/here')), gone = pathLink('/tmp/gone', label('/tmp/gone'));
  here.replaceWith = x => swapped.push(x);
  gone.replaceWith = () => fail('a missing path became a link');
  eq([here.tag, gone.tag], ['span', 'span'], 'text until checked');
  calls.length = 0;
  await new Promise(r => setTimeout(r, 5));
  eq(calls, [['POST', '/api/local-paths/check', { paths: ['/tmp/here', '/tmp/gone'] }]], 'one check for both');
  eq(swapped.map(x => [x.tag, x.text]), [['a', '/tmp/here']], 'the existing one is a link');
  const again = pathLink('/tmp/here', label('/tmp/here'));
  eq(again.tag, 'a', 'a known path is a link at once');
  calls.length = 0;
  again.fire('click');
  eq(calls, [['POST', '/api/local-paths/open', { path: '/tmp/here' }]], 'a click opens it');
}
chat.agents = [{ kind: 'user', handle: '@jean' }, { kind: 'agent', id: 3, handle: '@qa' }];
chat.data = { ...data, channels: [{ id: 10, name: 'alpha' }] };
const nm = chatMessageEl({ id: 50, session_id: 9, session_title: '@qa', body: 'done in #alpha, @qa', created_at: '2026-12-21T09:00:00', reactions: [] }, { first: true });
const refs = [];
walk(nm, x => { if (x.tag === 'a' && x.classList.contains('chat-ref')) refs.push([x.text, x.attrs.href]); });
eq(refs, [['@qa', '#/agents/3'], ['#alpha', '#/c/10'], ['@qa', '#/agents/3']], 'author and names in a message link');
const other = chatMessageEl({ id: 51, session_id: 8, session_title: 'Session #8', body: 'x', created_at: '2026-12-21T09:00:00' }, { first: true });
eq(find(other, x => x.tag === 'a' && x.classList.contains('chat-ref')), null, 'a session that is no agent is text');
replies['GET /api/threads/93'] = { task: { id: 93, title: 'work', status: 'running', parent_id: 10 }, root: null, replies: [], last_read_id: 0 };
replies['GET /api/sessions?task_id=93'] = [];
replies['GET /api/tasks/93/members'] = [{ handle: '@jean', user: true }, { handle: '@qa', agent_id: 3, role: 'tests' }];
replies['GET /api/tasks/93/limits'] = null;
const ntp = await threadPanel(93);
const prefs = [];
walk(ntp.el, x => { if (x.tag === 'a' && x.classList.contains('chat-ref')) prefs.push([x.text, x.attrs.href]); });
eq(prefs, [['# alpha', '#/c/10'], ['@qa', '#/agents/3']], 'thread panel links its channel and members');
eq(find(ntp.el, x => x.classList.contains('chat-thread-members')).text, 'Members: @jean, @qa', 'members text');
// Who works on the thread shows with a Stop button; a thread without a go says so.
eq([ntp.el.querySelector('.chat-stop'), ntp.el.text.includes('no go yet')], [null, false], 'nobody works');
replies['GET /api/threads/93'] = { ...replies['GET /api/threads/93'], working: ['@qa'], go: null };
await ntp.reload(true);
eq([ntp.el.querySelector('.chat-working').text, ntp.el.text.includes('no go yet')], ['@qa is working', true], 'who works, no go');
replies['POST /api/tasks/93/stop'] = { stopped: ['@qa'] };
calls.length = 0; toasts.length = 0;
await ntp.el.querySelector('.chat-stop').fire('click');
eq([calls.filter(c => c[0] === 'POST').map(c => c[1]), toasts], [['/api/tasks/93/stop'], ['Stopped @qa']], 'stop');
// Typing is told to the app, once in a while, and its end when the message is sent.
const typed = find(ntp.el, x => x.tag === 'textarea');
calls.length = 0; toasts.length = 0;
typed.value = 'cekaj';
await typed.fire('input');
await typed.fire('input');
replies['POST /api/tasks/93/messages'] = { id: 91, task_id: 93, stop: true, stopped: [] };
await typed.fire('keydown', { key: 'Enter' });
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/tasks/93/typing', { typing: true }], ['/api/tasks/93/messages', { body: 'cekaj' }], ['/api/tasks/93/typing', { typing: false }]], 'typing');
eq(toasts, ['Nobody was working here'], 'čekaj with nobody working');
// The Threads view, as Slack's: read threads too; each its root, latest replies, "Show N more replies".
chat.data = { ...data, workspace: '' };
chat.cur = { view: 'threads', id: 0, thread: 0 };
const reply = (id, body) => ({ id, task_id: 20, session_id: 5, session_title: '@coder', body, created_at: '2026-12-21T09:0' + (id % 10) + ':00' });
replies['GET /api/threads?view=1'] = [
  { task_id: 20, title: 'Split it', channel: 'alpha', parent_id: 10, unread: 1, hard: 0, status: 'running', reply_count: 5, last_read_id: 73,
    root: { id: 60, task_id: 10, body: 'split it please', created_at: '2026-12-21T08:00:00', thread_task_id: 20 },
    latest: [reply(73, 'half'), reply(74, 'more'), reply(75, 'done')] },
  { task_id: 21, title: 'Quiet', channel: 'alpha', parent_id: 10, unread: 0, hard: 0, status: 'done', reply_count: 1, last_read_id: 80,
    root: null, latest: [{ ...reply(80, 'old news'), task_id: 21 }] },
];
const thp = await threadsPage();
const tcards = () => thp.el.querySelectorAll('.chat-thread-card');
eq(tcards().map(c => [c.attrs['data-id'], c.classList.contains('unread')]), [[20, true], [21, false]], 'read threads stay, shown read');
const texts = c => c.querySelectorAll('.chat-msg').map(m => m.querySelector('.chat-text').text);
eq(texts(tcards()[0]), ['split it please', 'half', 'more', 'done'], 'root and latest replies');
eq(tcards()[0].querySelectorAll('.chat-new-line').length, 1, 'a New line before the unread replies');
eq(tcards()[1].querySelectorAll('.chat-new-line').length, 0, 'none in a read thread');
const moreBtn = tcards()[0].querySelector('.chat-more-replies');
eq(moreBtn.text, 'Show 2 more replies', 'how many more');
eq(tcards()[1].querySelector('.chat-more-replies'), null, 'nothing more to show');
replies['GET /api/threads/20'] = { task: { id: 20 }, root: null, replies: [reply(71, 'start'), reply(72, 'go'), reply(73, 'half'), reply(74, 'more'), reply(75, 'done')], last_read_id: 73 };
await moreBtn.fire('click');
eq([texts(tcards()[0]), tcards()[0].querySelector('.chat-more-replies')], [['split it please', 'start', 'go', 'half', 'more', 'done'], null], 'the whole conversation');
// Each thread has its reply box: Enter posts in the thread; a poll doesn't redraw under typing.
eq(tcards().map(c => !!c.querySelector('.chat-card-composer')), [true, true], 'a reply box per thread');
const tbox = find(tcards()[0], x => x.tag === 'textarea');
tbox.value = 'thanks';
replies['POST /api/tasks/20/messages'] = { id: 90, task_id: 20 };
calls.length = 0;
await tbox.fire('keydown', { key: 'Enter' });
eq(calls.filter(c => c[0] === 'POST').map(c => [c[1], c[2]]), [['/api/tasks/20/messages', { body: 'thanks' }], ['/api/tasks/20/read', { last_read_id: 90 }]], 'reply posts in the thread and marks it read');
eq(calls.filter(c => c[1] === '/api/threads').length, 1, 'the sidebar count refreshes');
eq([tbox.value, doc.activeElement === tbox, find(tcards()[0], x => x.tag === 'textarea') === tbox], ['', true, true], 'the box stays, focused, emptied');
tbox.value = 'draft';
replies['GET /api/threads?view=1'] = replies['GET /api/threads?view=1'].map(t => ({ ...t, reply_count: t.reply_count + 1 }));
await thp.reload();
eq([find(tcards()[0], x => x.tag === 'textarea').value, tcards()[0].querySelector('.chat-more-replies')], ['draft', null], 'no redraw while typing');
doc.activeElement = null;
await thp.reload();
eq(tcards()[0].querySelector('.chat-thread-title').attrs.href, '#/threads/t/20', 'the title opens the thread');
find(thp.el, x => x.classList.contains('chat-ref')).fire('click');
eq(location.hash, '#/c/10', 'a thread\'s channel opens the channel');
})().catch(e => fail(e.stack));
`
