package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Search in the UI under node with channels_ui_test's fake DOM: app.js's search helpers and panel
// (the board's ⌥S, the Channels app's search page), the Channels app's search address, opening a hit
// (a thread next to the results, a channel's message lit up in its channel, the board for a memory),
// and the ⌘K switcher (fuzzy on names: places first, then recent threads).
func TestSearchUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	app, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(app, []byte("// ---------- search (Slack's syntax"))
	end := bytes.Index(app, []byte("// ⌥S: search everything"))
	if start < 0 || end < start {
		t.Fatal("app.js lacks its search section")
	}
	if !bytes.Contains(app, []byte("run: searchDialog")) || !bytes.Contains(app, []byte("match ? match(input.value)")) {
		t.Fatal("⌥S or the picker's match is missing")
	}
	js, err := webFS.ReadFile("web/channels/channels.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	appSrc, chatSrc := filepath.Join(dir, "search.js"), filepath.Join(dir, "channels.js")
	if err := os.WriteFile(appSrc, app[start:end], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chatSrc, js, 0o600); err != nil {
		t.Fatal(err)
	}
	prelude := channelsAppScript[:strings.Index(channelsAppScript, "// Sloppy direct eval")]
	out, err := exec.Command(node, "-e", prelude+searchUIScript, "--", appSrc, chatSrc).CombinedOutput()
	if err != nil || len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("search UI: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

const searchUIScript = `
const fs = require('fs');
const opened = [];
window.open = (u, name) => opened.push([u, name]);
eval(fs.readFileSync(process.argv.at(-2), 'utf8'));
const { chat } = eval(src.replace("'use strict';", '') + '\n;({ chat })');
const textOf = xs => xs.map(x => typeof x === 'object' ? '[' + x.text + ']' : x).join('');

(async () => {
// Snippets, where a hit is, where the board and the Channels app open it.
eq(textOf(markedSnippet('a čok b', [[2, 5]])), 'a [čok] b', 'marked');
eq(textOf(markedSnippet('xy', [[0, 1], [1, 2]])), '[x][y]', 'marks side by side');
const hits = {
  top: { type: 'message', id: 3, task_id: 10, channel_id: 10, channel: 'alpha', thread_id: null, title: 'alpha', kind: 'channel', author: 'Ana' },
  root: { type: 'message', id: 4, task_id: 10, channel_id: 10, channel: 'alpha', thread_id: 20, title: 'alpha', kind: 'channel' },
  reply: { type: 'message', id: 5, task_id: 20, channel_id: 10, channel: 'alpha', thread_id: 20, title: 'Split it', session_id: 7 },
  task: { type: 'task', id: 21, task_id: 21, channel_id: null, channel: 'inbox', thread_id: 21, title: 'Loose', status: 'running' },
  chan: { type: 'channel', id: 10, task_id: 10, channel_id: 10, channel: 'alpha', title: 'alpha', status: 'done' },
  sum: { type: 'summary', id: 7, task_id: 20, channel_id: 10, channel: 'alpha', title: 'Worker', kind: 'task' },
  loneSum: { type: 'summary', id: 8, task_id: null, title: '' },
  mem: { type: 'memory', id: 2, task_id: null, title: 'Deploy' },
};
eq(Object.values(hits).map(hitWhere), ['#alpha › Ana (Slack)', '#alpha › You', '#alpha › #20 Split it › Session #7', '#inbox · Running',
  'channel · Done', '#alpha · #20 · summary', 'summary', 'memory'], 'where');
eq(Object.values(hits).map(hitTitle), ['', '', '', '#21 Loose', '# alpha', 'Worker', 'Session #8', 'Deploy'], 'titles');
eq(Object.values(hits).map(boardHitHash), ['#/task/10', '#/task/10', '#/task/20', '#/task/21', '#/task/10', '#/task/20/s/7', '#/session/8', '#/memory/2'], 'board');
const s = { view: 'search', id: 0, q: 'a b/c', thread: 0 };
eq(Object.values(hits).map(x => chatHitHash(x, s)), ['#/c/10/m/3', '#/search/a%20b%2Fc/t/20', '#/search/a%20b%2Fc/t/20', '#/search/a%20b%2Fc/t/21',
  '#/c/10', '#/search/a%20b%2Fc/t/20', null, null], 'channels');

// Addresses: a search and its query, a thread next to it, a channel's message.
eq(parseChatHash(chatHashOf(s, 20)), { view: 'search', id: 0, q: 'a b/c', thread: 20 }, 'search address round trip');
eq(parseChatHash('#/search/'), { view: 'search', id: 0, q: '', thread: 0 }, 'empty search');
eq(parseChatHash('#/search/%E0'), { view: 'search', id: 0, q: '%E0', thread: 0 }, 'broken escape');
eq(parseChatHash('#/c/10/m/3'), { view: 'channel', id: 10, thread: 0, msg: 3 }, 'a message');
eq(chatHashOf(parseChatHash('#/c/10/m/3'), 0), '#/c/10', 'a message leaves the address');

// Fuzzy ranks and the ⌘K switcher.
eq(['budget-forecast', 'my-budget', 'xbudgetx', 'b-u-d-g', 'nope'].map(n => fuzzyRank(n, 'budg')), [0, 1, 2, 3, -1], 'ranks');
eq([fuzzyRank('budget-forecast', 'bf'), fuzzyRank('Čokolada', 'cok'), fuzzyRank('x', ' ')], [3, 0, 0], 'subsequence, accents, empty');
const data = {
  channels: [{ id: 10, name: 'alpha', notify: 'default', unread: 1, hard: 0, slack: '' }, { id: 12, name: 'budget-forecast', notify: 'default', unread: 0, hard: 0, slack: '' }],
  inbox: { unread: 0, hard: 0 }, threads: [],
};
chat.data = data;
const allChannels = [...data.channels, { id: 13, name: 'old-budget', status: 'done' }];
const recent = [{ id: 20, title: 'Budget split', kind: 'task', parent_id: 12, status: 'running' }, { id: 21, title: 'Loose end', kind: 'coding', parent_id: null, status: 'backlog' },
  { id: 12, title: 'budget-forecast', kind: 'channel' }, { id: 22, title: 'Gone budget', kind: 'task', archived_at: '2026-01-01T00:00:00Z' }];
const items = switcherItems(data, allChannels, recent);
eq(items.places.map(e => [e.view, e.id, !!e.done]), [['unreads', 0, false], ['threads', 0, false], ['channel', 'inbox', false], ['channel', 10, false], ['channel', 12, false], ['channel', 13, true]], 'places');
eq(items.threads.map(e => [e.id, e.where]), [[20, '#budget-forecast'], [21, '#inbox']], 'recent threads, not channels nor archived');
eq(switcherMatches(items, 'budg').map(e => e.id), [12, 13, 20], 'channels first, then threads');
eq(switcherMatches(items, 'bf').map(e => e.id), [12], 'initials');
eq(switcherMatches(items, '#21').map(e => e.id), [21], 'a thread by id');
eq(switcherMatches(items, '').length, 8, 'everything without a query');
replies = { 'GET /api/channels?all=1': { channels: allChannels }, 'GET /api/tasks?limit=100&q=': recent };
chat.cur = { view: 'channel', id: 12, thread: 0 };
await chatSwitcher();
eq([picker.start, picker.match('loose').map(e => e.id)], [4, [21]], 'switcher opens on the current channel');
picker.onPick(picker.match('split')[0]);
eq(location.hash, '#/c/12/t/20', 'a thread opens in its channel');
picker.onPick(picker.match('old')[0]);
eq(location.hash, '#/c/13', 'a done channel');
eq(picker.label(items.places[5]).filter(Boolean).map(x => typeof x === 'object' ? x.text : x), ['# old-budget', ' · done'], 'done mark');

// ⌘G: the search page with the last query.
chat.cur = { view: 'channel', id: 10, thread: 0 };
chatSearch();
eq(location.hash, '#/search/', 'search page');

// The search page: the hits by group, ↑/↓ and Enter open them; a changed box searches first.
const res = { query: {}, messages: [hits.top, hits.reply], tasks: [hits.task], channels: [hits.chan], summaries: [], memories: [hits.mem] };
replies['GET /api/search?q=cake'] = res;
replies['GET /api/search?q=pie'] = { query: {}, messages: [], tasks: [], channels: [], summaries: [], memories: [] };
chat.cur = { view: 'search', id: 0, q: 'cake', thread: 0 };
const page = searchPage('cake');
chat.page = page;
await page.panel.done;
const groups = page.el.querySelectorAll('.search-group');
eq(groups.map(g => g.children[0].text), ['Messages 2', 'Threads and tasks 1', 'Channels 1', 'Memories 1'], 'groups');
const box = find(page.el, x => x.tag === 'input');
eq(page.el.querySelectorAll('.search-hit').map(r => r.classList.contains('selected')), [true, false, false, false, false], 'first chosen');
await box.fire('keydown', { key: 'Enter' });
eq(location.hash, '#/c/10/m/3', 'a channel message opens in its channel');
location.hash = '';
await box.fire('keydown', { key: 'ArrowDown' });
await box.fire('keydown', { key: 'Enter' });
eq(location.hash, '#/search/cake/t/20', 'a reply opens its thread next to the results');
await box.fire('keydown', { key: 'ArrowUp' });
await box.fire('keydown', { key: 'ArrowUp' });
await box.fire('keydown', { key: 'Enter' });
eq(opened, [['/#/memory/2', 'assistant-board']], 'a memory opens in the board');
box.value = 'pie';
calls.length = 0;
await box.fire('keydown', { key: 'Enter' });
await new Promise(r => setTimeout(r, 0));
eq([calls.map(c => c[1]), location.hash], [['/api/search?q=pie'], '#/search/pie'], 'Enter on a changed box searches and keeps the address');
eq(find(page.el, x => x.tag === 'p')?.text, 'Nothing found.', 'nothing found');
box.value = '';
await box.fire('keydown', { key: 'Enter' });
if (!find(page.el, x => x.tag === 'p')?.text.includes('in:#channel')) fail('empty box shows the syntax');
// A bad query says why.
replies['GET /api/search?q=is%3Ax'] = () => { throw new Error('is:x: use is:thread, is:open or is:done'); };
box.value = 'is:x';
await box.fire('keydown', { key: 'Enter' });
await new Promise(r => setTimeout(r, 0));
eq(find(page.el, x => x.tag === 'p')?.text, 'is:x: use is:thread, is:open or is:done', 'error shown');

// A channel's message from a hit: scrolled to and lit up; one not loaded says so.
replies['GET /api/tasks/10'] = { task: { id: 10, title: 'alpha', description: '', status: 'backlog' } };
replies['GET /api/channels/10/messages'] = { last_read_id: 9, messages: [{ id: 3, session_id: null, author: 'Ana', body: 'cake', created_at: '2026-12-21T09:00:00' }] };
chat.pageKey = '';
location.hash = '#/c/10/m/3';
await chatRoute();
const lit = ids['chat-main'].querySelectorAll('.chat-msg').find(e => e.msgId === 3);
if (!lit || !lit.classList.contains('flash')) fail('message not lit up');
location.hash = '#/c/10/m/99';
await chatRoute();
eq(toasts.at(-1), 'That message is older than the latest 100 shown here', 'not loaded');
process.exit(process.exitCode || 0); // the flash's timer
})().catch(e => fail(e.stack));
`
