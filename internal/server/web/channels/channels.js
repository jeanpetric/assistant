'use strict';

// The Channels app (/channels): channels, threads and #inbox over the tasks (docs/channels.md). It
// loads after markdown.js and app.js and uses their helpers (h, api, toast, ago, markdown,
// pickerDialog, taskSearch, openTerminal, the shortcuts table, …); everything is drawn with h(),
// never innerHTML.
//
// Addresses: #/c/<id> a channel, #/c/inbox #inbox, #/unreads All unreads, #/threads Threads,
// #/search/<query> search; any of them with /t/<task id> has that thread open in the panel on the
// right, a channel with /m/<message id> shows that message, with /r/<message id> a reply in thread to
// that message in the panel (nothing is made until the first reply is sent). #/task/<id> (a link in a message) opens
// the task's thread where it lives. #/reminders lists the reminders about messages. #/agents is the Agents page: #/agents/<id> an agent,
// #/agents/new a new one, #/agents/team/<id> or #/agents/team/new a team. #/skills is the Skills
// page: #/skills/<id> a skill, #/skills/new a new one.

const chat = {
  // workspace: the one the sidebar shows (remembered); projects give every workspace.
  data: { channels: [], inbox: { unread: 0, hard: 0 }, threads: [], projects: [], workspace: '' },
  cur: { view: 'channel', id: 'inbox', thread: 0 },
  pageKey: '', // the main page drawn: view and id
  page: null, // its controller: { el, reload, markRead, focus, editLast }
  panel: null, // the thread panel's controller: { id, reload, notify }
  panelHidden: false, // ⌘. hid the panel of the open thread
  seenHard: null, // what notified at the last poll (hardItems); null before the first
  seq: 0,
  agents: [], // the agents and teams that names in messages link to (loadNames)
};

// ---------- pure parts (tested under node) ----------

// What an address shows: '#/c/12/t/5' → { view: 'channel', id: 12, thread: 5 }; a search has its
// query (q), a channel showing a message its id (msg).
function parseChatHash(hash) {
  const parts = String(hash || '').replace(/^#\/?/, '').split('/');
  const n = s => /^\d+$/.test(s || '') ? Number(s) : 0;
  if (parts[0] === 'task' && n(parts[1])) return { view: 'task', id: 0, thread: n(parts[1]) };
  let r = null, rest = [];
  if (parts[0] === 'c' && (parts[1] === 'inbox' || n(parts[1]))) { r = { view: 'channel', id: parts[1] === 'inbox' ? 'inbox' : n(parts[1]) }; rest = parts.slice(2); }
  else if (parts[0] === 'unreads' || parts[0] === 'threads' || parts[0] === 'reminders') { r = { view: parts[0], id: 0 }; rest = parts.slice(1); }
  else if (parts[0] === 'agents') {
    const id = parts[1] === 'team' && (parts[2] === 'new' || n(parts[2])) ? 'team/' + parts[2] : parts[1] === 'new' || n(parts[1]) ? parts[1] : '';
    return { view: 'agents', id, thread: 0 };
  }
  else if (parts[0] === 'skills') return { view: 'skills', id: parts[1] === 'new' || n(parts[1]) ? parts[1] : '', thread: 0 };
  else if (parts[0] === 'search') {
    let q = '';
    try { q = decodeURIComponent(parts[1] || ''); } catch (_) { q = parts[1]; }
    r = { view: 'search', id: 0, q };
    rest = parts.slice(2);
  }
  if (!r) return null;
  r.thread = rest[0] === 't' ? n(rest[1]) : 0;
  if (r.view === 'channel' && rest[0] === 'm' && n(rest[1])) r.msg = n(rest[1]);
  if (r.view === 'channel' && r.id !== 'inbox' && rest[0] === 'r' && n(rest[1])) r.reply = n(rest[1]);
  return r;
}

// What the panel shows for an address: a thread ('t5'), a reply to a message ('r7'), nothing ('').
function panelKey(r) {
  return r.thread ? 't' + r.thread : r.reply ? 'r' + r.reply : '';
}

// The address of a reply in thread to a channel's message.
function replyHash(channelId, msgId) {
  return `#/c/${channelId}/r/${msgId}`;
}

// The address of a view, with a thread open in it or not.
function chatHashOf(r, thread = r.thread) {
  if (r.view === 'agents' || r.view === 'skills') return r.id ? `#/${r.view}/${r.id}` : '#/' + r.view;
  const base = r.view === 'channel' ? `#/c/${r.id}` : r.view === 'search' ? `#/search/${encodeURIComponent(r.q || '')}` : `#/${r.view}`;
  return thread ? `${base}/t/${thread}` : base;
}

// Where the Channels app opens a search hit: a thread in the panel next to the results, a channel's
// own message in its channel, a channel; null: in the board app (boardHitHash).
function chatHitHash(x, cur) {
  const here = cur.view === 'search' ? cur : { view: 'search', q: '' };
  switch (x.type) {
    case 'channel': return '#/c/' + x.id;
    case 'message': return x.thread_id ? chatHashOf(here, x.thread_id) : `#/c/${x.channel_id}/m/${x.id}`;
    case 'task': return chatHashOf(here, x.id);
    case 'summary': return !x.task_id ? null : x.kind === 'channel' ? '#/c/' + x.task_id : chatHashOf(here, x.task_id);
    default: return null;
  }
}

// How well q matches text, case and accents ignored: 0 it starts with q, 1 a word of it does, 2 it
// holds q, 3 it has q's letters in order (bf: budget-forecast); -1 not at all.
function fuzzyRank(text, q) {
  const norm = s => String(s).normalize('NFD').replace(/[\u0300-\u036f]/g, '').toLowerCase();
  const t = norm(text), w = norm(q).trim();
  if (!w) return 0;
  if (t.startsWith(w)) return 0;
  if (t.split(/[^\p{L}\p{N}]+/u).some(x => x.startsWith(w))) return 1;
  if (t.includes(w)) return 2;
  let at = 0;
  for (const c of w.replace(/\s+/g, '')) {
    at = t.indexOf(c, at);
    if (at < 0) return -1;
    at++;
  }
  return 3;
}

// The @-mention being typed at caret: '@co' right after the start, a space or '(' → { start, query: 'co' };
// none (an email, a handle already closed by a space) gives null.
function mentionAt(text, caret) {
  const before = String(text || '').slice(0, caret ?? String(text || '').length);
  const m = /(^|[\s(,])@([\w-]*)$/.exec(before);
  return m ? { start: before.length - m[2].length - 1, query: m[2] } : null;
}

// Agents (and teams) matching what is typed after @, the best first: by handle, then by name; at most limit.
function agentMatches(xs, q, limit = 8) {
  return (xs || []).map((x, i) => {
    const a = fuzzyRank(x.handle.replace(/^@/, ''), q), b = x.name ? fuzzyRank(x.name, q) : -1;
    const r = a < 0 ? (b < 0 ? -1 : b + 4) : a;
    return [r, i, x];
  }).filter(([r]) => r >= 0).sort((a, b) => a[0] - b[0] || a[1] - b[1]).slice(0, limit).map(([, , x]) => x);
}

// The workspaces, in the order of their projects, each with the new messages of its channels and
// threads: Slack's rail of workspaces.
function workspacesOf(d) {
  const out = [];
  for (const p of d.projects || []) if (!out.some(w => w.name === p.workspace)) out.push({ name: p.workspace, unread: 0, hard: 0 });
  for (const x of [...d.channels, ...d.threads]) {
    const w = out.find(w => w.name === x.workspace);
    if (w) { w.unread += x.unread; w.hard += x.hard; }
  }
  return out;
}

// The workspace to show: the one asked for if it still exists, else the first.
function pickWorkspace(d, want) {
  const ws = workspacesOf(d);
  return ws.some(w => w.name === want) ? want : ws[0]?.name || '';
}

// d narrowed to its workspace: the channels and threads of its projects. #inbox is every
// workspace's (the board's tasks).
function scoped(d) {
  if (!d.workspace) return d;
  return { ...d, channels: d.channels.filter(c => c.workspace === d.workspace), threads: d.threads.filter(t => t.workspace === d.workspace) };
}

// The ⌘K switcher's items: the sidebar's entries, the other workspaces' channels and the done
// channels, then the recent threads (tasks that are not channels nor archived, the latest first).
function switcherItems(d, allChannels, recent) {
  const shown = new Set(scoped(d).channels.map(c => c.id));
  const name = id => allChannels.find(c => c.id === id)?.name;
  return {
    places: [...sidebarEntries(d), ...allChannels.filter(c => !shown.has(c.id)).map(c => ({
      view: 'channel', id: c.id, name: c.name, channel: true, done: c.status === 'done' || c.archived, archived: c.archived,
      workspace: d.workspace && c.workspace !== d.workspace ? c.workspace : '', unread: 0, hard: 0,
    }))],
    threads: recent.filter(t => t.kind !== 'channel' && !t.archived_at).map(t => ({
      view: 'thread', id: t.id, parent_id: t.parent_id, name: t.title, status: t.status, where: '#' + (t.parent_id ? name(t.parent_id) || 'channel' : 'inbox'),
    })),
  };
}

// What the switcher shows for q: the places that match, best first, then the threads that do; with
// no q, every place and the 30 latest threads.
function switcherMatches({ places, threads }, q) {
  if (!q.trim()) return [...places, ...threads.slice(0, 30)];
  const ranked = xs => xs.map((x, i) => [fuzzyRank(x.view === 'thread' ? `#${x.id} ${x.name}` : x.name, q), i, x])
    .filter(([r]) => r >= 0).sort((a, b) => a[0] - b[0] || a[1] - b[1]).map(([, , x]) => x);
  return [...ranked(places), ...ranked(threads)];
}

// Where a thread lives: its channel, or #inbox.
function threadHash(taskId, parentId) {
  return `#/c/${parentId || 'inbox'}/t/${taskId}`;
}

// The sidebar's entries, top to bottom, which ⌥↑/⌥↓ step through.
function sidebarEntries(d) {
  d = scoped(d);
  return [
    { view: 'unreads', id: 0, name: 'All unreads', unread: d.channels.reduce((n, c) => n + c.unread, 0), hard: 0 },
    { view: 'threads', id: 0, name: 'Threads', unread: d.threads.reduce((n, t) => n + t.unread, 0), hard: d.threads.reduce((n, t) => n + t.hard, 0) },
    // Reminders, while there are any: the fired ones count, as a mention does.
    ...((d.reminders || []).length ? [{ view: 'reminders', id: 0, name: 'Reminders', unread: firedReminders(d).length, hard: firedReminders(d).length }] : []),
    { view: 'channel', id: 'inbox', name: 'inbox', unread: d.inbox.unread, hard: d.inbox.hard, channel: true },
    ...d.channels.map(c => ({ view: 'channel', id: c.id, name: c.name, unread: c.unread, hard: c.hard, muted: c.notify === 'muted', slack: c.slack, channel: true })),
  ];
}

// The entry by steps from the current view: all of them, or only the channels with something new.
function stepEntry(entries, cur, by, unreadOnly) {
  const at = entries.findIndex(e => e.view === cur.view && e.id === cur.id);
  for (let k = 1; k <= entries.length; k++) {
    const e = entries[((at < 0 ? (by > 0 ? -1 : 0) : at) + by * k + entries.length * k) % entries.length];
    if (!unreadOnly || e.channel && e.unread > 0) return e === entries[at] ? null : e;
  }
  return null;
}

// The app's badge: hard, the number of new messages that notify (channels', #inbox's tasks' and
// channel threads' (#inbox's tasks are in both its count and Threads), and the reminders that fired;
// soft, whether anything is new.
function badgeState(d) {
  const sum = (xs, f) => xs.reduce((n, x) => n + f(x), 0);
  const fired = firedReminders(d).length;
  const hard = sum(d.channels, c => c.hard) + d.inbox.hard + sum(d.threads.filter(t => t.parent_id), t => t.hard) + fired;
  const soft = d.channels.some(c => c.unread > 0) || d.inbox.unread > 0 || d.threads.some(t => t.unread > 0) || fired > 0;
  return { hard, soft };
}

// What notifies now, by key: each channel's own messages, each thread in Threads (#inbox's
// tasks among them) and each reminder that fired.
function hardItems(d) {
  const out = {};
  for (const c of d.channels) if (c.hard) out['c' + c.id] = { n: c.hard, title: '#' + c.name, body: `${c.hard} new`, hash: '#/c/' + c.id };
  for (const t of d.threads) if (t.hard) out['t' + t.task_id] = { n: t.hard, title: t.title, body: '#' + t.channel, hash: threadHash(t.task_id, t.parent_id) };
  for (const r of firedReminders(d)) out['r' + r.id] = { n: 1, title: 'Reminder: ' + reminderWhere(r), body: snippetOf(r.body), hash: reminderHash(r), reminder: r.id };
  return out;
}

// Those of now that grew since prev (null: the first poll, nothing is new), but for the one being
// looked at (key open).
function freshHard(prev, now, open) {
  if (!prev) return [];
  return Object.entries(now).filter(([k, x]) => k !== open && x.n > (prev[k]?.n || 0)).map(([key, x]) => ({ key, ...x }));
}

// A message the user wrote: no session, no Slack author.
const isMine = m => !m.session_id && !m.author;

function authorKey(m) {
  return m.session_id ? 's' + m.session_id : m.author ? 'a:' + m.author : 'me';
}

function authorName(m) {
  if (m.session_id) return m.session_title || `Session #${m.session_id}`;
  if (SYSTEM_AUTHORS.includes(m.author)) return m.author;
  return m.author ? `${m.author} (Slack)` : 'You';
}

// The app's own authors: the workflow's lines and the channel's (who joined, events).
const SYSTEM_AUTHORS = ['Workflow', 'Channels'];

// The square beside the first message of an author's run, as in Slack: the name's initial on a
// colour of its own (the same author always gets the same one); the app's lines get a gear.
function avatar(m) {
  if (!m.session_id && SYSTEM_AUTHORS.includes(m.author)) return { text: '⚙', cls: 'system' };
  if (isMine(m)) return { text: 'Y', cls: 'me' };
  const name = authorName(m).replace(/ \(Slack\)$/, '');
  let hash = 0;
  for (const c of name) hash = (hash * 31 + c.codePointAt(0)) >>> 0;
  const letter = [...name.replace(/^[@#]/, '')][0] || '?';
  return { text: letter.toUpperCase(), hue: hash % 360 };
}

function avatarEl(m) {
  const a = avatar(m);
  return h('div', { class: 'chat-avatar' + (a.cls ? ' ' + a.cls : ''), 'aria-hidden': 'true',
    style: a.hue == null ? null : `background: hsl(${a.hue} 55% 45%)` }, a.text);
}

function dayKey(ts) {
  const d = new Date(ts);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

// Messages (oldest first) by day, and in a day by runs of one author: [{ day, groups: [{ key, msgs }] }].
function groupMessages(msgs) {
  const days = [];
  for (const m of msgs) {
    const day = dayKey(m.created_at);
    let d = days[days.length - 1];
    if (!d || d.day !== day) days.push(d = { day, groups: [] });
    const key = authorKey(m);
    let g = d.groups[d.groups.length - 1];
    if (!g || g.key !== key) d.groups.push(g = { key, msgs: [] });
    g.msgs.push(m);
  }
  return days;
}

// The id of the first message new to the user (after lastRead, not theirs), or 0.
function firstNew(msgs, lastRead) {
  return msgs.find(m => m.id > lastRead && !isMine(m))?.id || 0;
}

// A channel name as the server keeps it: trimmed, lowercase, runs of spaces and _ as one -.
function channelSlug(s) {
  return String(s || '').trim().toLowerCase().replace(/[\s_]+/g, '-');
}

// ---------- reminders (pure) ----------

// The reminders that fired and wait for the user (not done).
function firedReminders(d) {
  return (d.reminders || []).filter(r => r.fired_at && !r.done_at);
}

// The times a message's ⏰ offers, as Slack's "Remind me about this", from now in local time.
function reminderPresets(now = new Date()) {
  const in_ = min => new Date(now.getTime() + min * 6e4);
  const at9 = days => { const d = new Date(now); d.setDate(d.getDate() + days); d.setHours(9, 0, 0, 0); return d; };
  return [
    { label: 'In 30 minutes', at: in_(30) },
    { label: 'In 1 hour', at: in_(60) },
    { label: 'In 3 hours', at: in_(180) },
    { label: 'Tomorrow at 9:00', at: at9(1) },
    // The coming Monday; on a Monday, the one a week on.
    { label: 'Next Monday at 9:00', at: at9((8 - now.getDay()) % 7 || 7) },
  ];
}

// When a reminder is, in words: 'today at 15:30', 'tomorrow at 9:00', else 'Mon, Dec 28 at 9:00'.
function reminderWhen(at, now = new Date()) {
  const d = new Date(at);
  const time = `${d.getHours()}:${String(d.getMinutes()).padStart(2, '0')}`;
  const tomorrow = new Date(now);
  tomorrow.setDate(tomorrow.getDate() + 1);
  if (dayKey(d) === dayKey(now)) return 'today at ' + time;
  if (dayKey(d) === dayKey(tomorrow)) return 'tomorrow at ' + time;
  const date = d.toLocaleDateString('en-US', { weekday: 'short', month: 'short', day: 'numeric', ...(d.getFullYear() !== now.getFullYear() ? { year: 'numeric' } : {}) });
  return `${date} at ${time}`;
}

// Where a reminder's message is: a channel's own message in its channel, else its thread.
function reminderHash(r) {
  return r.thread_id ? threadHash(r.thread_id, r.channel_id) : `#/c/${r.channel_id}/m/${r.message_id}`;
}

// The reminder's place in words: '#general', or the thread '#12 Title'.
function reminderWhere(r) {
  return r.thread_id ? `#${r.thread_id} ${r.title}` : '#' + r.channel;
}

// A message's text on one line, cut at n characters.
function snippetOf(body, n = 140) {
  const s = String(body || '').replace(/\s+/g, ' ').trim();
  return s.length > n ? s.slice(0, n - 1) + '…' : s;
}

// The @agents, @teams and #channels in a run of text, as links: 'ask @qa in #alpha' → ['ask ',
// { text: '@qa', href: '#/agents/3' }, ' in ', { text: '#alpha', href: '#/c/10' }]. names maps a
// lowercase @handle or #name to its address; an unknown one, an email or a word's middle stays text.
function nameRefs(text, names) {
  const out = [];
  const re = /(^|[^\w@#/&.-])([@#][A-Za-z0-9](?:[\w-]*\w)?)/g;
  let at = 0;
  for (let m; (m = re.exec(text));) {
    const href = names.get(m[2].toLowerCase());
    if (!href) continue;
    const start = m.index + m[1].length;
    if (start > at) out.push(text.slice(at, start));
    out.push({ text: m[2], href });
    at = start + m[2].length;
  }
  if (at < text.length) out.push(text.slice(at));
  return out;
}

// What nameRefs links: the agents and teams (to their page on Agents), every channel and #inbox.
function namesOf(mentionables, channels) {
  const names = new Map([['#inbox', '#/c/inbox']]);
  for (const c of channels || []) names.set('#' + c.name.toLowerCase(), '#/c/' + c.id);
  for (const x of mentionables || []) {
    if (x.kind === 'agent') names.set(x.handle.toLowerCase(), '#/agents/' + x.id);
    else if (x.kind === 'team') names.set(x.handle.toLowerCase(), '#/agents/team/' + x.id);
  }
  return names;
}

// The agents and teams, once loaded (loadNames), with the channels of the last poll.
function chatNames() {
  return namesOf(chat.agents, chat.data.channels);
}

// Loads (again) the agents and teams that names link to.
async function loadNames() {
  mentionablesP = null;
  try { chat.agents = await mentionables(); } catch (_) { /* the next load tries again */ }
}

// A run of a message's text with its names as links (markdown's opts.text).
function chatText(s) {
  const names = chatNames();
  return pathRefs(s).flatMap(p => typeof p !== 'string' ? pathLink(p.path, h('span', {}, p.path))
    : nameRefs(p, names).map(x => typeof x === 'string' ? x : h('a', { href: x.href, class: 'chat-ref' }, x.text)));
}

// A message's body, rendered.
function chatMarkdown(body) {
  return markdown(body, { text: chatText, path: pathLink });
}

// The absolute local paths in a run of text: 'see /tmp/a.' → ['see ', { path: '/tmp/a' }, '.']. Punctuation
// after a path isn't part of it; a slash inside a word (and/or) or an address starts none.
function pathRefs(text) {
  const out = [];
  const re = /(^|[\s("'„“”‘’«[])(\/[^\s/"'„“”‘’«»<>()[\]][^\s"'„“”‘’«»<>()[\]]*)/g;
  let at = 0;
  for (let m; (m = re.exec(text));) {
    const path = m[2].replace(/[.,;:!?…]+$/, '');
    const start = m.index + m[1].length;
    if (start > at) out.push(text.slice(at, start));
    out.push({ path });
    at = start + path.length;
  }
  if (at < text.length) out.push(text.slice(at));
  return out;
}

// The paths known to exist on this computer, and those to ask the server about, with their elements.
const localPaths = { existing: new Set(), asked: new Map() };

// A local path in a message, shown as label: once the server says it exists, a link that shows it in Finder.
function pathLink(path, label) {
  const link = () => h('a', { href: '#', class: 'chat-path', title: 'Show in Finder: ' + path,
    onclick: e => { e.preventDefault(); api('POST', '/api/local-paths/open', { path }).catch(() => {}); } }, label);
  if (localPaths.existing.has(path)) return link();
  const el = h('span', {}, label);
  if (!localPaths.asked.size) setTimeout(checkPaths); // one request for all the paths drawn together
  if (!localPaths.asked.has(path)) localPaths.asked.set(path, []);
  localPaths.asked.get(path).push(() => el.replaceWith(link()));
  return el;
}

async function checkPaths() {
  const asked = localPaths.asked;
  localPaths.asked = new Map();
  const res = await api('POST', '/api/local-paths/check', { paths: [...asked.keys()] }).catch(() => null);
  for (const path of res?.existing || []) {
    localPaths.existing.add(path);
    asked.get(path)?.forEach(toLink => toLink());
  }
}

// An @agent or #channel as a link when it is known, else as text.
function nameLink(name, attrs = {}) {
  const href = chatNames().get(String(name).toLowerCase());
  return href ? h('a', { href, class: 'chat-ref', ...attrs }, name) : name;
}

// ---------- drawing ----------

const notifyLabels = { default: 'Every new message', all: 'Notify on every message', mentions: 'Only mentions and questions', muted: 'Muted' };

function dayLabel(day) {
  const today = dayKey(Date.now()), yesterday = dayKey(Date.now() - 864e5);
  if (day === today) return 'Today';
  if (day === yesterday) return 'Yesterday';
  return new Date(day + 'T12:00').toLocaleDateString([], { weekday: 'long', month: 'long', day: 'numeric', year: 'numeric' });
}

function clock(ts) {
  return new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

function statusBadge(status) {
  return h('span', { class: 'badge chat-status status-' + status }, statusText[status] || status);
}

function countBadge(n) {
  return n ? h('span', { class: 'chat-count' }, String(n)) : null;
}

function drawSidebar() {
  const el = document.getElementById('chat-sidebar');
  const d = chat.data, cur = chat.cur;
  const entries = sidebarEntries(d);
  const item = e => {
    const active = cur.view === e.view && cur.id === e.id;
    const label = e.channel ? ['# ', e.name] : [e.name];
    return h('a', {
      href: chatHashOf(e, 0),
      class: ['chat-item', e.unread ? 'unread' : '', active ? 'active' : '', e.muted ? 'muted' : ''].filter(Boolean).join(' '),
      title: e.slack ? 'Connected to company Slack' : e.muted ? 'Muted' : null,
    }, h('span', { class: 'chat-item-name' }, ...label), e.slack ? h('span', { class: 'chat-slack', title: 'Company Slack channel' }, '⧉') : null, countBadge(e.hard));
  };
  const perm = 'Notification' in window && Notification.permission === 'default'
    ? h('button', { class: 'ghost small chat-perm', onclick: () => Notification.requestPermission().then(drawSidebar) }, 'Turn on notifications') : null;
  const workspaces = workspacesOf(d);
  const rail = workspaces.length > 1 ? h('div', { class: 'chat-workspaces' }, workspaces.map(w => h('button', {
    class: 'chat-ws' + (w.name === d.workspace ? ' active' : '') + (w.unread && w.name !== d.workspace ? ' unread' : ''),
    title: `${w.name} workspace` + (w.hard ? ` · ${w.hard} new` : w.unread ? ' · new messages' : ''),
    onclick: () => switchWorkspace(w.name),
  }, h('span', { class: 'chat-ws-tile' }, [...w.name][0]?.toUpperCase() || '?'), h('span', { class: 'chat-ws-name' }, w.name),
  w.name !== d.workspace ? countBadge(w.hard) : null))) : null;
  el.replaceChildren(
    ...(rail ? [rail] : []),
    h('div', { class: 'chat-side-head' },
      h('strong', {}, workspaces.length > 1 ? d.workspace : 'Channels'),
      h('a', { href: '/', target: 'assistant-board', class: 'small', title: 'The board, in its own window' }, 'Board ↗'),
      h('button', { class: 'ghost small', title: 'New channel (⌥N)', onclick: () => newChannelDialog() }, '+'),
      themeButton(),
      h('button', { class: 'ghost small', title: 'Keyboard shortcuts (?)', onclick: shortcutsDialog }, '?')),
    h('button', { class: 'chat-jump', onclick: () => chatSwitcher() }, 'Jump to…', hint('⌘K')),
    h('a', { href: '#/agents', class: 'chat-agents-link' + (cur.view === 'agents' ? ' active' : '') }, 'Agents', hint('⌥⇧P')),
    h('a', { href: '#/skills', class: 'chat-agents-link' + (cur.view === 'skills' ? ' active' : '') }, 'Skills'),
    h('nav', { class: 'chat-nav' }, entries.filter(e => !e.channel).map(item), h('div', { class: 'chat-sep' }, 'Channels'), entries.filter(e => e.channel).map(item),
      h('button', { class: 'ghost small chat-archived-link', title: 'Channels archived when their work was done', onclick: () => archivedChannelsDialog() }, 'Archived channels…')),
    ...(perm ? [perm] : []), statusBar(d));
}

// The bar at the bottom of the sidebar, always in view: a row of short items, for now how many
// agent sessions run a turn (in every workspace), refreshed with each poll.
function statusBar(d) {
  const n = d.running || 0;
  return h('div', { class: 'chat-statusbar' },
    h('span', { class: 'chat-statusbar-item chat-running' + (n ? ' on' : ''), title: 'Agent sessions working right now, in all workspaces' },
      h('span', { class: 'chat-statusbar-dot' }), n ? `${n} active agent${n === 1 ? '' : 's'}` : 'No active agents'));
}

// Themes: '' follows the system's light or dark, else the one chosen; kept in this browser.
const THEMES = [['', 'System', '◐'], ['light', 'Light', '☀'], ['dark', 'Dark', '☾']];

function chatTheme() {
  const t = recall('chat.theme');
  return THEMES.some(x => x[0] === t) ? t : '';
}

function applyTheme(t) {
  const root = document.documentElement;
  if (t) root.setAttribute('data-theme', t);
  else root.removeAttribute('data-theme');
}

// The sidebar's theme button: each click takes the next theme (System → Light → Dark).
function themeButton() {
  const i = THEMES.findIndex(x => x[0] === chatTheme());
  const [, name, icon] = THEMES[i], next = THEMES[(i + 1) % THEMES.length];
  return h('button', { class: 'ghost small chat-theme', title: `Theme: ${name} (click for ${next[1]})`, onclick: () => {
    remember('chat.theme', next[0]);
    applyTheme(next[0]);
    drawSidebar();
  } }, icon);
}

// The tab's and the installed app's marks: the number that notifies, else a dot for anything new.
function drawBadge() {
  const { hard, soft } = badgeState(chat.data);
  document.title = hard ? `(${hard}) Channels` : soft ? '• Channels' : 'Channels';
  if (navigator.setAppBadge) {
    if (hard) navigator.setAppBadge(hard).catch(() => {});
    else if (soft) navigator.setAppBadge().catch(() => {});
    else navigator.clearAppBadge().catch(() => {});
  }
  const fav = document.getElementById('favicon');
  if (!fav) return;
  const mark = hard ? `<circle cx="48" cy="16" r="16" fill="#e01e5a"/><text x="48" y="22" font-family="Helvetica,Arial" font-size="${hard > 9 ? 16 : 20}" font-weight="700" fill="#fff" text-anchor="middle">${hard > 99 ? '99' : Number(hard)}</text>`
    : soft ? '<circle cx="52" cy="12" r="10" fill="#fff" stroke="#4a154b" stroke-width="3"/>' : '';
  fav.href = 'data:image/svg+xml,' + encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#4a154b"/><text x="28" y="48" font-family="Helvetica,Arial" font-size="40" font-weight="700" fill="#fff" text-anchor="middle">#</text>${mark}</svg>`);
}

// The key (as hardItems') of what the user is looking at: nothing notifies of it.
const lookingKey = () => document.hasFocus() ? (chat.cur.thread ? 't' + chat.cur.thread : chat.cur.view === 'channel' ? 'c' + chat.cur.id : '') : '';

// What a notification of a mention of the user says (see App.pingJean): "@coder mentioned you: …".
const MENTIONED = ' mentioned you: ';

// A mention of the user (@jean) pings as a question used to: a system notification with sound for
// each new one since the last poll (none on the first), tagged as the board app's so the system
// shows it once with both open. It returns the keys of what they are about, which announceHard
// then leaves alone.
function announceMentions(notes) {
  const fresh = chat.lastNoteId == null ? [] : notes.filter(n => n.id > chat.lastNoteId && n.message.includes(MENTIONED) && n.task_id);
  chat.lastNoteId = notes.reduce((m, n) => Math.max(m, n.id), chat.lastNoteId ?? 0);
  const keys = new Set(fresh.flatMap(n => ['t' + n.task_id, 'c' + n.task_id]));
  if (!('Notification' in window) || Notification.permission !== 'granted') return keys;
  const looking = lookingKey();
  for (const n of fresh.reverse()) {
    if (looking === 't' + n.task_id || looking === 'c' + n.task_id) continue;
    const x = new Notification(n.message, { body: n.task_title || '', tag: 'assistant-' + n.id });
    x.onclick = () => { window.focus(); go('#/task/' + n.task_id); };
  }
  return keys;
}

// A silent system notification for each thing that newly notifies (a fired reminder's with sound),
// but what a mention announced already (the keys in pinged).
function announceHard(pinged = new Set()) {
  const now = hardItems(chat.data);
  const fresh = freshHard(chat.seenHard, now, lookingKey()).filter(x => !pinged.has(x.key));
  chat.seenHard = now;
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  for (const x of fresh) {
    // A reminder that fires pings with sound, as Slack's do.
    const n = new Notification(x.title, { body: x.body, silent: !x.key.startsWith('r'), tag: 'channels-' + x.key });
    n.onclick = () => { window.focus(); go(x.hash); if (x.reminder) return completeReminder(x.reminder); };
  }
}

// One message of a channel or a thread; first: it starts its author's run (name shown). onReply:
// the message is a channel's own and gets "Reply in thread" (its thread when it has one).
function chatMessageEl(m, { first, onThread, onReply, isNew }) {
  const body = h('div', { class: 'md chat-text' }, chatMarkdown(m.body));
  const open = m.question && !m.answered_at;
  const el = h('div', { class: 'chat-msg' + (first ? ' first' : '') + (open ? ' open' : '') + (isNew ? ' new' : ''), 'data-id': m.id || null },
    first ? avatarEl(m) : null,
    // The header: name, the thread's status, the time.
    first ? h('div', { class: 'chat-msg-head' }, h('strong', {}, m.session_id ? nameLink(authorName(m), { title: 'Open on Agents' }) : authorName(m)),
      m.thread ? statusBadge(m.thread.status) : null, h('span', { class: 'muted small', title: fmtTime(m.created_at) }, clock(m.created_at)))
      : h('span', { class: 'chat-msg-time muted small', title: fmtTime(m.created_at) }, clock(m.created_at)),
    body,
    m.question ? h('span', { class: 'badge' + (open ? ' needs-input' : '') }, open ? '✋ question' : 'answered') : null,
    m.thread ? threadSummaryEl(m.thread, onThread, !first) : null,
    m.proposal ? proposalCard(m.proposal) : null);
  el.msgId = m.id;
  el.startEdit = () => startEdit(m, el, body);
  const reactions = m.id ? reactionsEl(m) : null;
  if (reactions) el.append(reactions);
  // On hover, Slack's toolbar of icons: quick reactions, the rest of them, reply in thread, edit.
  const quick = m.id ? QUICK_REACTIONS.map(e => h('button', { class: 'chat-tool chat-quick', title: reactionTitle(e),
    onclick: ev => { ev.stopPropagation(); toggleReaction(m, e, reactions); } }, e)) : [];
  const react = m.id ? h('button', { class: 'chat-tool chat-react', title: 'More reactions',
    onclick: e => { e.stopPropagation(); reactionPicker(el, m, reactions); } }, '☺') : null;
  const reply = onReply && m.id ? h('button', { class: 'chat-tool chat-reply', title: m.thread_task_id ? 'Open the thread' : 'Reply in thread',
    onclick: () => m.thread_task_id ? onThread(m.thread_task_id) : onReply(m) }, '💬') : null;
  const edit = isMine(m) && m.id && !m.thread_task_id
    ? h('button', { class: 'chat-tool chat-edit', title: 'Edit (↑ in an empty message box)', onclick: () => el.startEdit() }, '✎') : null;
  const remind = m.id ? h('button', { class: 'chat-tool chat-remind', title: 'Remind me about this',
    onclick: e => { e.stopPropagation(); reminderMenu(el, at => setReminder(m.id, at)); } }, '⏰') : null;
  if (react || reply || edit || remind) el.append(h('div', { class: 'chat-actions' }, ...quick, react, reply, remind, edit));
  return el;
}

// The emoji offered to react with; ✅ marks the message's task done and retires it (archives it).
const REACTIONS = ['✅', '👍', '👀', '❤️', '🎉', '🙏'];
// The ones the hover toolbar offers at once.
const QUICK_REACTIONS = ['✅', '👀', '👍'];

function reactionTitle(e) {
  return e === '✅' ? 'Done: marks the task done and retires it' : 'React ' + e;
}

// Who put a reaction on, for its tooltip: "You" for the user, else the agent's name.
function reactorNames(by) {
  return by.map(b => b === '' ? 'You' : b).join(', ');
}

// The message's reactions as chips, each with how many put it on and, on hover, who; clicking one
// puts the user's on or takes it off.
function reactionsEl(m) {
  const row = h('div', { class: 'chat-reactions' });
  row.draw = () => {
    const rs = m.reactions || [];
    row.replaceChildren(...rs.map(r => {
      const mine = r.by.includes('');
      const what = r.emoji === '✅' ? (mine ? ' — take it off to bring the task back' : ' — marks the task done and retires it') : '';
      return h('button', {
        class: 'chat-reaction' + (mine ? ' mine' : '') + (r.emoji === '✅' ? ' done' : ''),
        title: reactorNames(r.by) + what,
        onclick: () => toggleReaction(m, r.emoji, row),
      }, r.emoji, r.by.length > 1 ? h('span', { class: 'chat-reaction-n' }, String(r.by.length)) : null);
    }));
    row.classList.toggle('hidden', !rs.length);
  };
  row.draw();
  return row;
}

// A small menu of emoji on the message; picking one toggles it there.
function reactionPicker(msgEl, m, row) {
  document.querySelector('.chat-react-menu')?.remove();
  const menu = h('div', { class: 'chat-react-menu' }, ...REACTIONS.map(e => h('button', {
    class: 'ghost', title: reactionTitle(e),
    onclick: ev => { ev.stopPropagation(); menu.remove(); toggleReaction(m, e, row); },
  }, e)));
  msgEl.append(menu);
  setTimeout(() => document.addEventListener('click', () => menu.remove(), { once: true }));
}

// The ⏰ menu on a message (or a reminder): the presets and Custom…; picking one calls onAt with the time.
function reminderMenu(anchor, onAt) {
  document.querySelector('.chat-react-menu')?.remove();
  const pick = at => { menu.remove(); onAt(at); };
  const menu = h('div', { class: 'chat-react-menu chat-remind-menu' },
    h('div', { class: 'muted small chat-remind-head' }, 'Remind me about this'),
    ...reminderPresets().map(p => h('button', { class: 'ghost', onclick: ev => { ev.stopPropagation(); pick(p.at); } }, p.label)),
    h('button', { class: 'ghost', onclick: ev => { ev.stopPropagation(); menu.remove(); customReminderDialog(onAt); } }, 'Custom…'));
  anchor.append(menu);
  setTimeout(() => document.addEventListener('click', () => menu.remove(), { once: true }));
}

// A date and time of the user's choosing.
function customReminderDialog(onAt) {
  const dlg = document.getElementById('dialog');
  const when = h('input', { type: 'datetime-local', value: toLocalInput(reminderPresets()[3].at) });
  const ok = () => {
    if (!when.value) { when.focus(); return; }
    const at = new Date(when.value);
    if (at <= new Date()) { toast('Pick a time that is still to come'); return; }
    dlg.close();
    onAt(at);
  };
  when.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); ok(); } });
  dlg.replaceChildren(h('h2', {}, 'Remind me about this'), h('label', {}, 'When', when),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg), h('button', { onclick: ok }, 'Remind me', hint('↵'))));
  dlg.showModal();
  when.focus();
}

// Takes a fired reminder off: opening its message does, as in Slack.
async function completeReminder(id) {
  try { await api('POST', `/api/reminders/${id}/done`); } catch (e) { toast(e.message); }
  await refreshChat();
}

async function setReminder(messageId, at) {
  await api('POST', `/api/task-messages/${messageId}/reminders`, { remind_at: at.toISOString() });
  toast(`I'll remind you ${reminderWhen(at)}`);
  refreshChat();
}

// Puts the emoji on the message or takes it off; a ✅ that retired or brought back a task says so.
async function toggleReaction(m, emoji, row) {
  let res;
  try { res = await api('POST', `/api/task-messages/${m.id}/reactions`, { emoji }); } catch (_) { return; }
  m.reactions = res.message.reactions;
  row.draw();
  if (res.retired) toast(`#${res.retired} is done and archived`);
  else if (res.restored) toast(`#${res.restored} is back on the board`);
  if (res.retired || res.restored) refreshChat();
}

// A message starting a thread shows it: replies, the last one's time and, unless the message's
// header shows it (withStatus false), its task's status.
function threadSummaryEl(t, onThread, withStatus = true) {
  return h('button', { class: 'chat-thread-sum' + (t.unread ? ' unread' : ''), onclick: () => onThread(t.task_id) },
    h('span', { class: 'chat-thread-replies' }, t.reply_count ? `${t.reply_count} ${t.reply_count === 1 ? 'reply' : 'replies'}` : 'No replies yet'),
    t.last_reply_at ? h('span', { class: 'muted small' }, 'last ' + ago(t.last_reply_at)) : null,
    withStatus ? statusBadge(t.status) : null, countBadge(t.hard));
}

// Turns a message of the user's into a box: Enter saves, Esc leaves it as it was.
function startEdit(m, el, body) {
  if (el.querySelector('.chat-edit-box')) return;
  const box = h('textarea', { class: 'chat-edit-box', rows: Math.min(10, m.body.split('\n').length + 1) });
  box.value = m.body;
  const done = () => { box.replaceWith(body); };
  box.addEventListener('keydown', async e => {
    if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); done(); }
    else if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      const text = box.value.trim();
      if (!text || text === m.body) { done(); return; }
      const saved = await api('PATCH', `/api/task-messages/${m.id}`, { body: text });
      m.body = saved.body;
      body.replaceChildren(...chatMarkdown(saved.body));
      done();
    }
  });
  body.replaceWith(box);
  box.focus();
}

// The messages of a channel or thread, by day and author, with a "New" line before the first new one.
function messageList(msgs, { lastRead, onThread, onReply }) {
  const firstNewId = firstNew(msgs, lastRead);
  const out = [];
  for (const d of groupMessages(msgs)) {
    out.push(h('div', { class: 'chat-day' }, h('span', {}, dayLabel(d.day))));
    for (const g of d.groups) {
      g.msgs.forEach((m, i) => {
        if (m.id && m.id === firstNewId) out.push(h('div', { class: 'chat-new-line' }, h('span', {}, 'New')));
        out.push(chatMessageEl(m, { first: i === 0 || m.id === firstNewId, onThread, onReply, isNew: !!firstNewId && m.id >= firstNewId && !isMine(m) }));
      });
    }
  }
  return out;
}

// #inbox: its tasks, each a thread, by last activity (the latest at the bottom, as in a channel).
function inboxList(msgs) {
  return msgs.map(m => h('div', { class: 'chat-msg first chat-inbox-row' + (m.thread.unread ? ' unread' : '') },
    h('div', { class: 'chat-msg-head' }, h('a', { href: chatHashOf(chat.cur, m.thread.task_id) }, `#${m.thread.task_id} ${m.thread.title}`),
      kindBadge(m.thread.kind), h('span', { class: 'muted small', title: fmtTime(m.created_at) }, ago(m.thread.last_reply_at || m.created_at))),
    threadSummaryEl(m.thread, onThreadOpen)));
}

// A message box: Enter sends, ⇧Enter a new line, ↑ in an empty one edits the last message of the
// user's; /invite and /kick are commands (slashCommand).
// routedToast says where a message went when that is news: a session it
// could not reach, or one started for it (the router, phase 4).
function routedToast(res) {
  const r = res && res.routed;
  if (res && res.stop) stoppedToast(res.stopped);
  if (!r) return;
  if (r.error) toast('Not passed on: ' + r.error);
  else if (r.started) toast(`Started session #${r.session_id} for it`);
}

// stoppedToast says whom "čekaj" or the Stop button stopped.
function stoppedToast(names) {
  toast(names && names.length ? 'Stopped ' + names.join(', ') : 'Nobody was working here');
}

// Agents, teams and you (@jean), for @-mentions and invites: loaded once per page load.
let mentionablesP = null;
// The user, a member of every channel as a user: tagging @jean notifies him, nothing waits on him.
const JEAN = { handle: '@jean', name: 'Jean', kind: 'user', role: 'you' };

function mentionables() {
  if (!mentionablesP) {
    mentionablesP = Promise.all([api('GET', '/api/agents'), api('GET', '/api/teams')])
      .then(([agents, teams]) => [JEAN, ...(agents || []).map(a => ({ ...a, kind: 'agent' })), ...(teams || []).map(t => ({ ...t, kind: 'team', role: t.name || 'team' }))])
      .catch(err => { mentionablesP = null; throw err; });
  }
  return mentionablesP;
}

// A dropdown of agents under (or above) an input, Slack-like: ↑↓ move, Enter or Tab picks, Esc
// closes, a click picks; the caller runs update on input. query(input) says what is being typed ({ start, query } or null), only
// filters the list (an agent invited, say), insert(x, at) puts the chosen one in.
function agentPicker(input, { query, only = () => true, insert, up = false }) {
  const list = h('ul', { class: 'chat-mention' + (up ? ' up' : '') + ' hidden', role: 'listbox' });
  let items = [], sel = 0, at = null, seq = 0;
  const open = () => !list.classList.contains('hidden');
  const close = () => { list.classList.add('hidden'); items = []; at = null; };
  const draw = () => list.replaceChildren(...items.map((x, i) => h('li', {
    class: 'chat-mention-item' + (i === sel ? ' selected' : '') + (x.paused ? ' muted' : ''), role: 'option',
    onmousedown: e => { e.preventDefault(); pick(i); },
  }, h('strong', {}, x.handle), x.kind === 'team' ? h('span', { class: 'badge' }, 'team') : null,
    x.name && x.name !== x.handle ? h('span', {}, x.name) : null,
    x.role ? h('span', { class: 'muted small' }, x.role) : null)));
  const pick = i => {
    const x = items[i];
    if (!x) return;
    const where = at;
    close();
    insert(x, where);
  };
  const update = async () => {
    const q = query(input);
    if (!q) { close(); return; }
    const my = ++seq;
    let xs;
    try { xs = await mentionables(); } catch { return; }
    if (my !== seq) return;
    at = q;
    items = agentMatches(xs.filter(only), q.query);
    sel = 0;
    if (!items.length) { list.classList.add('hidden'); return; }
    draw();
    list.classList.remove('hidden');
  };
  // Returns true when the key was the picker's.
  const key = e => {
    if (!open() || e.isComposing) return false;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      sel = (sel + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      draw();
    } else if (e.key === 'Enter' || e.key === 'Tab') pick(sel);
    else if (e.key === 'Escape') { close(); e.stopPropagation(); }
    else return false;
    e.preventDefault();
    return true;
  };
  input.addEventListener('blur', close);
  return { el: list, key, update, close, isOpen: open };
}

// Puts text in place of input's value from start to the caret, the caret after it.
function spliceInput(input, start, text) {
  const caret = input.selectionStart ?? input.value.length;
  input.value = input.value.slice(0, start) + text + input.value.slice(caret);
  const end = start + text.length;
  input.setSelectionRange?.(end, end);
  input.focus();
}

// typingOn: the channel or thread typed in; the app passes no message on there meanwhile.
const TYPING_EVERY = 3000; // ms between two notes that the user still types

function composer({ placeholder, send, editLast, typingOn }) {
  const input = h('textarea', { rows: 1, placeholder, class: 'chat-input' });
  const grow = () => { input.style.height = 'auto'; input.style.height = Math.min(input.scrollHeight, 240) + 'px'; };
  let busy = false;
  const mention = agentPicker(input, {
    up: true,
    query: i => mentionAt(i.value, i.selectionStart),
    insert: (x, at) => { spliceInput(input, at.start, x.handle + ' '); grow(); },
  });
  let typedAt = 0; // when the app was last told; 0: it thinks nobody types
  const typing = on => {
    if (!typingOn || (on ? Date.now() - typedAt < TYPING_EVERY : !typedAt)) return;
    typedAt = on ? Date.now() : 0;
    Promise.resolve(api('POST', `/api/tasks/${typingOn}/typing`, { typing: on })).catch(() => {});
  };
  input.addEventListener('input', () => { grow(); mention.update(); typing(!!input.value.trim()); });
  input.addEventListener('keydown', async e => {
    if (mention.key(e)) return;
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      const body = input.value.trim();
      if (!body || busy) return;
      busy = true;
      try {
        await send(body);
        input.value = '';
        grow();
        typing(false);
      } finally {
        busy = false;
      }
    } else if (e.key === 'ArrowUp' && !input.value && editLast) {
      e.preventDefault();
      editLast();
    }
  });
  return { el: h('div', { class: 'chat-composer' }, mention.el, input, h('div', { class: 'muted small chat-composer-hint' }, 'Enter sends, ⇧Enter a new line, ↑ edits your last message, @ mentions an agent or you (@jean), /invite @agent and /kick @agent')), input, mention };
}

// Keeps a list scrolled to its end when it was there before a redraw.
function redrawKeepingEnd(list, children, force) {
  const atEnd = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
  list.replaceChildren(...children);
  if (atEnd || force) list.scrollTop = list.scrollHeight;
}

function editLastIn(list) {
  const mine = [...list.querySelectorAll('.chat-msg')].filter(el => el.querySelector('.chat-edit'));
  if (mine.length) mine[mine.length - 1].startEdit();
  else toast('No message of yours to edit here');
}

// A channel's name in a row that is itself a link: a click opens the channel, not the row's target.
function channelRef(name, id) {
  return h('span', { class: 'muted small chat-ref', role: 'link', title: 'Open #' + name,
    onclick: e => { e.preventDefault(); e.stopPropagation(); location.hash = '#/c/' + (id || 'inbox'); } }, '# ' + name);
}

const onThreadOpen = taskId => { location.hash = chatHashOf(chat.cur, taskId); };

// ---------- pages ----------

async function channelPage(id) {
  const inbox = id === 'inbox';
  const detail = inbox ? null : await api('GET', `/api/tasks/${id}`);
  const task = inbox ? null : detail.task;
  const list = h('div', { class: 'chat-list' });
  let shown = '', lastRead = null, msgs = [];
  const notify = () => chat.data.channels.find(c => c.id === id)?.notify || 'default';
  const notifySel = inbox ? null : select(Object.entries(notifyLabels), notify(), {
    class: 'chat-notify', title: 'How this channel notifies (⌥⇧U mutes)',
    onchange: async e => { await api('PUT', `/api/tasks/${id}/notify`, { notify: e.target.value }); refreshChat(); },
  });
  const members = inbox ? null : memberList(id);
  const head = h('header', { class: 'chat-head' },
    h('div', { class: 'chat-head-title' }, h('h2', {}, '# ', inbox ? 'inbox' : task.title),
      h('span', { class: 'muted small chat-topic' }, inbox ? 'Tasks that are in no channel: each is a thread. ⌥⇧M moves the open one to a channel.' : trunc(task.description || '', 140)),
      task && (task.status === 'done' || task.archived_at) ? h('span', { class: 'badge' }, task.archived_at ? 'archived' : 'done') : null),
    notifySel,
    inbox ? null : h('button', { class: 'ghost small chat-members-btn', title: 'Who is in this channel', onclick: () => members.toggle() }, members.count),
    inbox ? null : h('a', { class: 'small', href: `/#/task/${id}`, target: 'assistant-board', title: 'The channel\'s task in the board app' }, 'Open in board ↗'),
    inbox || task.archived_at ? null : h('button', { class: 'ghost small', title: 'Archive the channel when its work is done: it leaves the sidebar with its threads, keeps every message, and can be unarchived', onclick: () => archiveChannel(task) }, 'Archive'),
    inbox || task.archived_at ? null : folderMenu(detail),
    members?.el);
  const archived = !inbox && !!task.archived_at;
  const box = inbox || archived ? null : composer({
    placeholder: `Message #${task.title}`,
    typingOn: id,
    send: async body => {
      if (await slashCommand(id, body)) { members.reload(); await reload(true); return; }
      routedToast(await api('POST', `/api/tasks/${id}/messages`, { body }));
      await reload(true);
    },
    editLast: () => editLastIn(list),
  });
  const reload = async force => {
    const page = await api('GET', `/api/channels/${id}/messages`);
    msgs = page.messages;
    if (lastRead === null) lastRead = page.last_read_id;
    const j = JSON.stringify(page.messages);
    if (j !== shown || force) {
      const first = !shown;
      shown = j;
      redrawKeepingEnd(list, page.messages.length ? (inbox ? inboxList(page.messages) : messageList(page.messages, { lastRead, onThread: onThreadOpen, onReply: m => { location.hash = replyHash(id, m.id); } }))
        : [h('p', { class: 'muted chat-empty' }, inbox ? 'Nothing in #inbox.' : 'No messages yet. Say what this channel is about.')], first || force);
    }
    if (!inbox && document.hasFocus() && firstNew(page.messages, page.last_read_id)) await markRead();
    members?.reload();
  };
  const markRead = async () => {
    if (inbox) await api('POST', '/api/channels/inbox/read');
    else await api('POST', `/api/tasks/${id}/read`);
    refreshChat();
  };
  // Shows a message (a search hit): scrolled to and lit up for a moment.
  const show = msgId => {
    const el = [...list.querySelectorAll('.chat-msg')].find(e => e.msgId === msgId);
    if (!el) { toast('That message is older than the latest 100 shown here'); return; }
    el.scrollIntoView({ block: 'center' });
    el.classList.add('flash');
    setTimeout(() => el.classList.remove('flash'), 2500);
  };
  await reload();
  return {
    el: h('div', { class: 'chat-page' }, head, list, box ? box.el : archived ? archivedBar(task) : h('div', { class: 'muted small chat-composer-hint' }, 'Open a task to reply in its thread.')),
    reload, markRead, show,
    message: msgId => msgs.find(m => m.id === msgId) || null,
    toEnd: () => { list.scrollTop = list.scrollHeight; },
    focus: () => box?.input.focus(),
    syncNotify: () => { if (notifySel && document.activeElement !== notifySel) notifySel.value = notify(); },
  };
}

// The search page: the box and its hits (searchPanel); a thread opens in the panel next to them. The
// address follows the query, without a step in history for each.
function searchPage(q) {
  const panel = searchPanel({
    q,
    onQuery: query => {
      remember('chat.search', query);
      if (chat.cur.view === 'search' && query !== chat.cur.q) location.replace(chatHashOf({ ...chat.cur, q: query }));
    },
    onOpen: x => {
      const hash = chatHitHash(x, chat.cur);
      if (hash) location.hash = hash;
      else window.open('/' + boardHitHash(x), 'assistant-board');
    },
  });
  return {
    el: h('div', { class: 'chat-page chat-search' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'Search'),
      h('span', { class: 'muted small chat-topic' }, '↑/↓ choose, Enter opens it; a thread opens on the right.'))), panel.el),
    panel, query: panel.ran, set: panel.set,
    reload: async () => {}, markRead: async () => {},
    focus: () => panel.input.focus(),
  };
}

async function unreadsPage() {
  const list = h('div', { class: 'chat-list' });
  let shown = '';
  const reload = async () => {
    const chans = scoped(chat.data).channels.filter(c => c.unread > 0);
    const pages = await Promise.all(chans.map(c => api('GET', `/api/channels/${c.id}/messages`)));
    const sections = chans.map((c, i) => ({ c, msgs: pages[i].messages.filter(m => m.id > pages[i].last_read_id && !isMine(m)) })).filter(s => s.msgs.length);
    const j = JSON.stringify(sections.map(s => s.msgs));
    if (j === shown) return;
    shown = j;
    const threads = scoped(chat.data).threads.filter(t => t.unread);
    list.replaceChildren(...(sections.length ? sections.map(s => h('section', { class: 'chat-unread-sec' },
      h('div', { class: 'chat-unread-head' }, h('a', { href: '#/c/' + s.c.id }, '# ' + s.c.name),
        h('button', { class: 'ghost small', onclick: async () => { await api('POST', `/api/tasks/${s.c.id}/read`); await refreshChat(); reload(); } }, 'Mark read')),
      messageList(s.msgs, { lastRead: 0, onThread: tid => { location.hash = '#/unreads/t/' + tid; } })))
      : [h('p', { class: 'muted chat-empty' }, 'You\'re all caught up.')]),
    ...(threads.length ? [h('p', { class: 'small chat-empty' }, h('a', { href: '#/threads' }, `${threads.length} thread${threads.length === 1 ? '' : 's'} with new replies →`))] : []));
  };
  const markRead = async () => {
    await Promise.all(scoped(chat.data).channels.filter(c => c.unread > 0).map(c => api('POST', `/api/tasks/${c.id}/read`)));
    await refreshChat();
    reload();
  };
  await reload();
  return {
    el: h('div', { class: 'chat-page' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'All unreads'),
      h('span', { class: 'muted small chat-topic' }, 'New messages of every channel of the workspace; Esc marks them all read.'))), list),
    reload, markRead,
  };
}

// The Threads view, as Slack's: the threads you wrote in, follow or that have new replies for you,
// read ones too (new ones bold, with their count). Each shows the message it started on and its
// latest replies; "Show N more replies" opens the whole conversation in place, and its reply box
// answers in the thread.
async function threadsPage() {
  const list = h('div', { class: 'chat-list chat-thread-cards' });
  const full = new Map(); // task id → all its replies, once shown
  const boxes = new Map(); // task id → its reply box, kept across redraws so a draft survives them
  let shown = '', cards = [];
  // A thread's reply box, as Slack's: Enter posts on the thread, as the thread panel does.
  const boxOf = t => {
    if (!boxes.has(t.task_id)) {
      const box = composer({
        placeholder: 'Reply…',
        typingOn: t.task_id,
        send: async body => {
          if (!(await slashCommand(t.task_id, body))) {
            const res = await api('POST', `/api/tasks/${t.task_id}/messages`, { body });
            if (res.answered_id) toast(res.queued ? 'Answer queued: the session is still working' : 'Answer sent: the session continues');
            else routedToast(res);
            // Answering is reading: up to the reply, so its count goes without opening the thread. Never
            // fails the send, which would leave the sent text in the box.
            await api('POST', `/api/tasks/${t.task_id}/read`, { last_read_id: res.id }).catch(() => {});
            refreshChat();
          }
          if (full.has(t.task_id)) full.set(t.task_id, (await api('GET', `/api/threads/${t.task_id}`)).replies);
          await reload(true);
          box.input.focus();
        },
      });
      box.el.classList.add('chat-card-composer');
      boxes.set(t.task_id, box);
    }
    return boxes.get(t.task_id).el;
  };
  const open = t => { location.hash = '#/threads/t/' + t.task_id; };
  const expand = async t => {
    const th = await api('GET', `/api/threads/${t.task_id}`);
    full.set(t.task_id, th.replies);
    draw(true);
  };
  const cardEl = t => {
    const replies = full.get(t.task_id) || t.latest || [];
    const more = t.reply_count - replies.length;
    return h('div', { class: 'chat-thread-card' + (t.unread ? ' unread' : '') + (chat.cur.thread === t.task_id ? ' active' : ''), 'data-id': t.task_id },
      h('div', { class: 'chat-thread-line' }, channelRef(t.channel, t.parent_id),
        h('a', { class: 'chat-thread-title', href: '#/threads/t/' + t.task_id, title: 'Open the thread' }, `#${t.task_id} ${t.title}`),
        t.open_question ? h('span', { class: 'badge needs-input' }, '✋ question') : null, statusBadge(t.status),
        t.last_reply_at ? h('span', { class: 'muted small' }, ago(t.last_reply_at)) : null, countBadge(t.unread ? t.hard || t.unread : 0)),
      h('div', { class: 'chat-thread-body' },
        t.root ? messageList([{ ...t.root, thread: null }], { lastRead: Infinity, onThread: () => open(t) }) : null,
        more > 0 ? h('button', { class: 'chat-more-replies', onclick: () => expand(t) }, `Show ${more} more ${more === 1 ? 'reply' : 'replies'}`) : null,
        replies.length ? messageList(replies, { lastRead: t.last_read_id, onThread: () => open(t) }) : null,
        boxOf(t)));
  };
  const draw = force => {
    const j = JSON.stringify([cards, [...full.keys()]]);
    if (j === shown && !force) return;
    // Not under the user's typing: a poll's redraw waits while a reply box has the focus.
    if (!force && [...boxes.values()].some(b => b.input === document.activeElement)) return;
    shown = j;
    list.replaceChildren(...(cards.length ? cards.map(cardEl)
      : [h('p', { class: 'muted chat-empty' }, 'No threads yet: the threads you write in or follow show here, and any thread with new replies for you.')]));
  };
  const reload = async force => {
    const ws = chat.data.workspace;
    cards = await api('GET', '/api/threads?view=1' + (ws ? '&workspace=' + encodeURIComponent(ws) : '')) || [];
    // An opened conversation stays open and follows new replies.
    for (const t of cards) {
      if (full.has(t.task_id) && full.get(t.task_id).length !== t.reply_count) full.set(t.task_id, (await api('GET', `/api/threads/${t.task_id}`)).replies);
    }
    draw(force);
  };
  await reload();
  return {
    el: h('div', { class: 'chat-page' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'Threads'),
      h('span', { class: 'muted small chat-topic' }, 'Threads you wrote in or follow, and those with new replies for you; the newest on top.'))), list),
    reload, markRead: async () => {},
  };
}

// Reminders, as Slack's: those that fired (Snooze), then the pending ones (Change, Cancel); each
// opens its message, which takes a fired one off.
function remindersPage() {
  const list = h('div', { class: 'chat-list' });
  let shown = '';
  const act = async (fn, r) => { try { await fn(r); } finally { await refreshChat(); reload(true); } };
  const cancel = r => api('DELETE', `/api/reminders/${r.id}`);
  const move = (r, at) => act(() => api('PATCH', `/api/reminders/${r.id}`, { remind_at: at.toISOString() }).then(() => toast(`I'll remind you ${reminderWhen(at)}`)));
  const row = r => {
    const fired = !!r.fired_at;
    const el = h('div', { class: 'chat-thread-row chat-reminder' + (fired ? ' unread' : '') },
      h('span', { class: 'chat-reminder-when ' + (fired ? 'fired' : 'muted small') }, (fired ? '⏰ ' : '') + reminderWhen(r.remind_at)),
      h('a', { href: reminderHash(r), class: 'chat-thread-title', title: r.body,
        onclick: fired ? () => completeReminder(r.id).then(() => reload()) : null }, h('span', { class: 'muted small' }, reminderWhere(r) + ' · '), snippetOf(r.body, 100)));
    el.append(h('span', { class: 'chat-reminder-actions' },
      h('button', { class: 'ghost small', title: fired ? 'Remind me again later' : 'Another time', onclick: e => { e.stopPropagation(); reminderMenu(el, at => move(r, at)); } }, fired ? 'Snooze' : 'Change'),
      fired ? null : h('button', { class: 'ghost small', title: 'Cancel the reminder', onclick: () => act(cancel, r) }, 'Cancel')));
    return el;
  };
  const reload = async force => {
    const xs = chat.data.reminders || [];
    const j = JSON.stringify(xs);
    if (j === shown && !force) return;
    shown = j;
    const fired = xs.filter(r => r.fired_at), pending = xs.filter(r => !r.fired_at);
    list.replaceChildren(...(xs.length ? [
      ...(fired.length ? [h('div', { class: 'chat-day' }, h('span', {}, 'Due')), ...fired.map(row)] : []),
      ...(pending.length ? [h('div', { class: 'chat-day' }, h('span', {}, 'Upcoming')), ...pending.map(row)] : []),
    ] : [h('p', { class: 'muted chat-empty' }, 'No reminders. Hover a message and click ⏰ to be reminded of it.')]));
  };
  reload();
  return {
    el: h('div', { class: 'chat-page' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'Reminders'),
      h('span', { class: 'muted small chat-topic' }, 'Messages you asked to be reminded of: opening a due one takes it off, Snooze brings it back later.'))), list),
    reload, markRead: async () => {},
  };
}

// The thread panel: the root message, the replies, the task's status and links, a reply box.
async function threadPanel(taskId) {
  const el = h('div', { class: 'chat-thread-in' });
  const list = h('div', { class: 'chat-list' });
  const head = h('div', { class: 'chat-thread-head' });
  let shown = '', lastRead = null, data = null, sessions = [], members = [], limits = null;
  const draw = () => {
    const t = data.task;
    const where = t.parent_id ? chat.data.channels.find(c => c.id === t.parent_id)?.name || 'channel' : t.kind === 'channel' ? null : 'inbox';
    const latest = sessions.reduce((a, s) => !a || s.id > a.id ? s : a, null);
    // Without members or limits: nothing (replaceChildren would write "null").
    head.replaceChildren(...[
      h('div', { class: 'chat-thread-top' }, h('strong', {}, 'Thread'), where ? h('a', { class: 'muted small chat-ref', href: '#/c/' + (t.parent_id || 'inbox') }, '# ' + where) : null,
        moreMenu([
          h('button', { onclick: async () => { await api('PUT', `/api/tasks/${t.id}/follow`, { followed: !data.followed }); reload(true); refreshChat(); } }, data.followed ? 'Unfollow' : 'Follow'),
          h('button', { title: '⌥⇧U', onclick: () => toggleMute() }, data.notify === 'muted' ? 'Unmute' : 'Mute'),
          h('button', { title: '⌥⇧M', onclick: () => moveToChannelDialog() }, 'Move to channel…'),
          h('a', { href: `/#/task/${t.id}`, target: 'assistant-board', title: 'The task in the board app' }, 'Open task ↗'),
          latest ? h('button', { title: `Open session #${latest.id} in the terminal`, onclick: () => openTerminal(latest) }, 'Terminal') : null]),
        h('button', { class: 'ghost small', title: 'Close (Esc)', onclick: () => { location.hash = chatHashOf(chat.cur, 0); } }, '✕')),
      h('div', { class: 'chat-thread-name' }, `#${t.id} ${t.title}`),
      h('div', { class: 'chat-thread-meta' }, statusBadge(t.status), kindBadge(t.kind),
        data.working?.length ? h('span', { class: 'muted small chat-working' }, data.working.join(', ') + (data.working.length > 1 ? ' are working' : ' is working')) : null,
        data.working?.length ? h('button', { class: 'ghost small chat-stop', title: 'Stop them until the next go (as writing "čekaj" does)', onclick: async () => {
          stoppedToast((await api('POST', `/api/tasks/${t.id}/stop`)).stopped);
          await reload(true);
        } }, '✋ Stop') : null,
        members.length && data.go === null ? h('span', { class: 'badge', title: 'The agents only read and discuss until @lead (or an agent you address yourself) gives the go' }, 'no go yet') : null),
      members.length ? h('div', { class: 'muted small chat-thread-members' }, 'Members: ', JEAN.handle,
        members.flatMap(m => [', ', h('a', { href: '#/agents/' + m.agent_id, class: 'chat-ref', title: m.role || null }, m.handle)])) : null,
      limitsEl(t.id, limits, () => reload(true))].filter(Boolean));
  };
  const reload = async force => {
    const [th, ss, ms] = await Promise.all([api('GET', `/api/threads/${taskId}`), force || !data ? api('GET', `/api/sessions?task_id=${taskId}`) : sessions,
      force || !data ? api('GET', `/api/tasks/${taskId}/members`).catch(() => []) : members]);
    members = (ms || []).filter(m => !m.user); // the agents: the user is in every thread
    if (force || !limits) limits = members.length ? await api('GET', `/api/tasks/${taskId}/limits`).catch(() => null) : null;
    data = th;
    sessions = ss || [];
    if (lastRead === null) lastRead = th.last_read_id;
    draw();
    const msgs = [...(th.root ? [{ ...th.root, thread: null }] : []), ...th.replies];
    const j = JSON.stringify(msgs);
    if (j !== shown || force) {
      const first = !shown;
      shown = j;
      redrawKeepingEnd(list, msgs.length ? messageList(msgs, { lastRead, onThread: () => {} }) : [h('p', { class: 'muted chat-empty' }, 'No replies yet.')], first);
    }
    const open = th.replies.some(m => m.question && !m.answered_at);
    hintEl.textContent = open ? 'Your reply answers the open question; the session that asked continues.' : 'Your reply stays on the thread (Enter sends).';
    if (document.hasFocus() && firstNew(th.replies, th.last_read_id)) {
      await api('POST', `/api/tasks/${taskId}/read`);
      refreshChat();
    }
  };
  const hintEl = h('div', { class: 'muted small chat-composer-hint' });
  const box = composer({
    placeholder: 'Reply…',
    typingOn: taskId,
    send: async body => {
      if (await slashCommand(taskId, body)) { await reload(true); return; }
      const res = await api('POST', `/api/tasks/${taskId}/messages`, { body });
      if (res.answered_id) toast(res.queued ? 'Answer queued: the session is still working' : 'Answer sent: the session continues');
      else routedToast(res);
      await reload(true);
    },
    editLast: () => editLastIn(list),
  });
  await reload();
  // A thread of an archived channel is read-only, as the channel is.
  const parent = data.task.archived_at && data.task.parent_id ? (await api('GET', `/api/tasks/${data.task.parent_id}`)).task : null;
  if (parent?.archived_at) el.append(head, list, archivedBar(parent));
  else el.append(head, list, box.el, hintEl);
  return { id: taskId, el, reload, toEnd: () => { list.scrollTop = list.scrollHeight; }, notify: () => data.notify, focus: () => box.input.focus() };
}

// The channel's ⋯ menu: the folder its agents start in, where that comes from, and a change of it.
function folderMenu(detail) {
  const now = h('div', { class: 'muted small chat-folder' });
  const draw = () => { now.textContent = `Agents start in ${detail.folder?.dir || '?'} (${folderSource(detail.folder, detail.task)})`; };
  draw();
  return moreMenu([now, h('button', { onclick: () => folderDialog(detail, draw) }, 'Change folder…')]);
}

function folderSource(f, task) {
  if (f?.from === 'channel') return 'set for this channel';
  if (f?.from === 'project') return 'from the project ' + ((chat.data.projects || []).find(p => p.id === task.project_id)?.name || '?');
  return 'the app default';
}

// Sets the channel's folder, or clears it. detail (GET /api/tasks/{id}) is brought up to date.
async function folderDialog(detail, saved) {
  const { task } = detail, own = detail.folder?.from === 'channel', def = detail.default_folder;
  const dirs = (await api('GET', '/api/settings').catch(() => null))?.workdirs || [];
  const dlg = document.getElementById('dialog');
  const dir = h('input', { type: 'text', list: 'chat-folders', value: own ? detail.folder.dir : '', placeholder: 'e.g. ~/workspace/assistant', autocomplete: 'off', spellcheck: 'false' });
  const save = async workdir => {
    await api('PATCH', `/api/tasks/${task.id}`, { workdir });
    Object.assign(detail, await api('GET', `/api/tasks/${task.id}`));
    dlg.close();
    saved();
    toast(`Agents of #${task.title} start in ${detail.folder.dir}`);
  };
  const set = () => dir.value.trim() ? save(dir.value.trim()) : dir.focus();
  dir.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); set(); } });
  dlg.replaceChildren(h('h2', {}, `Folder of #${task.title}`),
    h('p', { class: 'muted small' }, `Now ${detail.folder?.dir || '?'} (${folderSource(detail.folder, task)}).`),
    h('label', {}, 'Folder on this computer', dir), h('datalist', { id: 'chat-folders' }, dirs.map(d => h('option', { value: d }))),
    h('p', { class: 'muted small' }, 'Used by @lead, the members and new threads without a folder of their own. In the channel, the next message starts new sessions there; an agent at work finishes first, and threads already under way stay where they are.'),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg),
      own && def && def.dir !== detail.folder.dir ? h('button', { class: 'ghost', onclick: () => save('') }, `Use ${def.dir}`) : null,
      h('button', { onclick: set }, 'Save', hint('↵'))));
  dlg.showModal();
  dir.focus();
}

// A "⋯" button with a menu of the rarely used actions (buttons and links); picking one, the button
// again or Esc closes it.
function moreMenu(items) {
  const list = h('div', { class: 'chat-more-menu hidden' }, items.filter(Boolean));
  const hide = () => {
    list.classList.add('hidden');
    if (chat.closePopover === hide) chat.closePopover = null;
  };
  list.addEventListener('click', hide);
  list.addEventListener('keydown', e => { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); hide(); } });
  const button = h('button', { class: 'ghost small chat-more', title: 'More actions', 'aria-haspopup': 'menu',
    onclick: e => {
      e.stopPropagation();
      if (!list.classList.contains('hidden')) { hide(); return; }
      chat.closePopover?.();
      list.classList.remove('hidden');
      chat.closePopover = hide;
    } }, '⋯');
  return h('div', { class: 'chat-more-wrap' }, button, list);
}

// The panel of a reply in thread to a channel's message that has no thread yet: the message as its
// root and a reply box. Nothing is made until the first reply: sending it makes the thread (the
// message becomes its root) and opens it. A message that has a thread opens it instead; null: the
// panel has nothing to show.
async function replyPanel(channelId, msgId) {
  const m = chat.page?.message?.(msgId);
  if (!m) {
    toast('That message is older than the latest 100 shown here');
    location.replace(chatHashOf(chat.cur, 0));
    return null;
  }
  if (m.thread_task_id) {
    location.replace(chatHashOf(chat.cur, m.thread_task_id));
    return null;
  }
  const where = chat.data.channels.find(c => c.id === channelId)?.name || 'channel';
  const open = m.question && !m.answered_at;
  const head = h('div', { class: 'chat-thread-head' },
    h('div', { class: 'chat-thread-top' }, h('strong', {}, 'Thread'), h('a', { class: 'muted small chat-ref', href: '#/c/' + channelId }, '# ' + where),
      h('button', { class: 'ghost small', title: 'Close (Esc)', onclick: () => { location.hash = chatHashOf(chat.cur, 0); } }, '✕')),
    h('div', { class: 'chat-thread-name muted' }, 'Reply in thread'));
  const list = h('div', { class: 'chat-list' }, ...messageList([{ ...m, thread: null }], { lastRead: m.id, onThread: () => {} }));
  const box = composer({
    placeholder: 'Reply…',
    typingOn: channelId,
    send: async body => {
      const res = await api('POST', `/api/task-messages/${msgId}/thread`, { body });
      const x = res.message || {};
      if (x.answered_id) toast(x.queued ? 'Answer queued: the session is still working' : 'Answer sent: the session continues');
      else routedToast(x);
      await chat.page?.reload(true);
      refreshChat();
      location.replace(chatHashOf(chat.cur, res.task_id));
    },
  });
  const hintEl = h('div', { class: 'muted small chat-composer-hint' },
    open ? 'Your reply answers the open question; the session that asked continues.' : 'Your first reply starts the thread; @lead passes it to whoever it concerns.');
  const el = h('div', { class: 'chat-thread-in' }, head, list, box.el, hintEl);
  return { id: 0, reply: msgId, el, reload: async () => {}, toEnd: () => { list.scrollTop = list.scrollHeight; }, notify: () => 'default', focus: () => box.input.focus() };
}

// ---------- soft limits ----------

// limitsEl shows a thread's limits in its panel: held, its pairs' rounds
// and the decisions at limits with Jean's overrides; nothing when it has
// none of them.
function limitsEl(taskId, v, reload) {
  if (!v || (!v.held && !v.pairs.length && !v.decisions.length)) return null;
  const act = async (fn, msg) => { try { await fn(); toast(msg); reload(); } catch (e) { toast(e.message); } };
  const override = (d, body, msg) => act(() => api('POST', `/api/lead-decisions/${d.id}/override`, body), msg);
  return h('div', { class: 'chat-limits' },
    v.held ? h('div', { class: 'chat-held' }, h('strong', {}, 'Held: '), v.own.held_reason || 'by you', ' ',
      h('button', { class: 'small', onclick: () => act(() => api('PUT', `/api/tasks/${taskId}/limits`, { held: false }), 'Let go') }, 'Let go')) : null,
    v.pairs.map(p => h('div', { class: 'muted small chat-pair' },
      `${p.reviewer} ↔ ${p.fixer}: ${p.rounds}/${p.limit} rounds`, p.paused ? ' · paused' : p.asked ? ' · @lead decides' : '')),
    v.decisions.slice(0, 5).map(d => h('div', { class: 'small chat-decision' },
      h('span', {}, `#${d.id} ${d.decision === 'hold' ? 'held' : '@lead: ' + d.decision.replace(/_/g, ' ')}`, d.more_rounds ? ` +${d.more_rounds}` : '',
        d.reviewer ? ` (${d.reviewer} ↔ ${d.fixer}, ${d.rounds})` : '', d.reason ? ' — ' + d.reason : ''),
      d.override ? h('span', { class: 'muted' }, ' · you: ' + d.override)
        : h('span', {}, ' ',
          h('button', { class: 'ghost small', title: 'Let them go on: as many rounds again', onclick: () => override(d, { decision: 'progress' }, 'They go on') }, d.decision === 'hold' ? 'Let go' : 'More rounds'),
          d.decision !== 'hold' && d.decision !== 'loop' ? h('button', { class: 'ghost small', title: 'Pause the pair', onclick: () => override(d, { decision: 'loop', reason: 'paused by Jean' }, 'Paused') }, 'Pause') : null))));
}

// ---------- agents and members ----------

// A command typed in a message box: '/invite @qa @coding' → { cmd: 'invite', handles: ['@qa', '@coding'] };
// an unknown one has error; a message that is no command gives null.
function parseSlash(body) {
  const m = /^\/(\S+)\s*([\s\S]*)$/.exec(String(body || '').trim());
  if (!m) return null;
  const cmd = m[1].toLowerCase();
  if (cmd !== 'invite' && cmd !== 'kick' && cmd !== 'remove') return { error: `/${m[1]} is no command here: /invite @agent or /kick @agent` };
  const handles = m[2].split(/[\s,]+/).filter(Boolean).map(x => x.startsWith('@') ? x.toLowerCase() : '@' + x.toLowerCase());
  if (!handles.length) return { error: `/${cmd} needs an @agent or @team` };
  return { cmd: cmd === 'remove' ? 'kick' : cmd, handles };
}

// Runs a command typed in the message box of a channel or thread; false: the body is a message.
async function slashCommand(taskId, body) {
  const c = parseSlash(body);
  if (!c) return false;
  if (c.error) { toast(c.error); return true; }
  for (const handle of c.handles) {
    try {
      const res = c.cmd === 'invite'
        ? await api('POST', `/api/tasks/${taskId}/members`, { handle })
        : await api('DELETE', `/api/tasks/${taskId}/members/${encodeURIComponent(handle)}`);
      const who = (res && res.agents || []).join(', ');
      toast(c.cmd === 'invite' ? (who ? `${who} joined` : `${handle} is here already`) : `${who || handle} left`);
    } catch (err) {
      toast(`${handle}: ${err.message}`);
    }
  }
  return true;
}

// A channel's members, in a popover under its header: you (@jean), @lead, the agents (with their team) and a
// box to invite one; count is the header's button.
function memberList(taskId) {
  const el = h('div', { class: 'chat-members hidden' });
  const count = h('span', {}, '👤 2');
  let shown = '', members = new Set();
  const input = h('input', { type: 'text', placeholder: '@agent or @team', autocomplete: 'off', spellcheck: 'false' });
  // The last word typed, with or without @, is what the picker searches.
  const picker = agentPicker(input, {
    query: i => {
      const v = i.value.slice(0, i.selectionStart ?? i.value.length);
      if (/[\s,]$/.test(v) && v.trim()) return null; // a handle just finished: Enter invites
      const m = /@?([\w-]*)$/.exec(v);
      return { start: v.length - m[0].length, query: m[1] };
    },
    only: x => x.kind !== 'user' && !(x.kind === 'agent' && x.id === 1) && !members.has(x.handle),
    insert: (x, at) => spliceInput(input, at.start, x.handle + ' '),
  });
  const invite = async () => {
    if (!input.value.trim()) { input.focus(); return; }
    await slashCommand(taskId, '/invite ' + input.value.trim());
    input.value = '';
    await reload(true);
  };
  input.addEventListener('keydown', e => {
    if (picker.key(e)) return;
    if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); invite(); }
  });
  input.addEventListener('input', picker.update);
  input.addEventListener('focus', picker.update);
  const draw = ms => {
    const you = ms.find(m => m.user) || JEAN;
    ms = ms.filter(m => !m.user);
    count.textContent = '👤 ' + (ms.length + 2);
    el.replaceChildren(h('strong', {}, 'Members'),
      h('div', { class: 'chat-member' }, h('strong', {}, you.handle), h('span', { class: 'muted small' }, 'you (' + you.name + '): agents tag you with ' + you.handle)),
      h('div', { class: 'chat-member' }, h('a', { href: '#/agents/1' }, '@lead'), h('span', { class: 'muted small' }, 'the channel\'s router, in every channel')),
      ...ms.map(m => h('div', { class: 'chat-member' + (m.paused ? ' muted' : '') },
        h('a', { href: '#/agents/' + m.agent_id, title: m.role || null }, m.handle),
        m.team_handle ? h('span', { class: 'muted small' }, 'with ' + m.team_handle) : null,
        m.paused ? h('span', { class: 'badge' }, 'paused') : null,
        h('button', { class: 'ghost small', title: 'Remove from channel (/kick ' + m.handle + ')', onclick: async () => { await slashCommand(taskId, '/kick ' + m.handle); reload(true); } }, 'Remove'))),
      h('div', { class: 'chat-member-invite' }, h('div', { class: 'chat-member-pick' }, input, picker.el), h('button', { class: 'small', onclick: invite }, 'Invite')),
      h('p', { class: 'muted small' }, 'Also /invite @agent and /kick @agent in the message box; a team brings each of its agents.'));
  };
  const reload = async force => {
    const ms = await api('GET', `/api/tasks/${taskId}/members`) || [];
    const j = JSON.stringify(ms);
    members = new Set(ms.map(m => m.handle));
    if (j !== shown || force) { shown = j; draw(ms); }
  };
  const hide = () => {
    el.classList.add('hidden');
    if (chat.closePopover === hide) chat.closePopover = null;
  };
  // Esc closes it: in its own box, and anywhere else through chatEscape.
  el.addEventListener('keydown', e => { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); hide(); } });
  const toggle = async () => {
    if (!el.classList.contains('hidden')) { hide(); return; }
    el.classList.remove('hidden');
    chat.closePopover = hide;
    input.focus();
    picker.update();
  };
  draw([]);
  return { el, count, toggle, hide, reload };
}

// An agent proposal on a message: what would be made or changed, and Create / Edit / Dismiss.
function proposalCard(p) {
  const a = p.agent, cur = p.current;
  const fields = [['role', 'Role'], ['name', 'Name'], ['model', 'Model'], ['can_start_work', 'May start work'], ['max_rounds', 'Soft limit'], ['paused', 'Paused']];
  const changed = cur ? fields.filter(([k]) => JSON.stringify(a[k]) !== JSON.stringify(cur[k])) : fields.filter(([k]) => a[k] && k !== 'paused');
  const instrChanged = !cur || a.instructions !== cur.instructions;
  const decide = async (apply, agent) => {
    await api('POST', `/api/proposals/${p.id}`, agent ? { apply, agent } : { apply });
    toast(apply ? (cur ? `${a.handle} changed` : `${a.handle} created`) : 'Dismissed');
    chat.page?.reload(true);
    chat.panel?.reload(true);
  };
  return h('div', { class: 'chat-proposal' + (p.status !== 'pending' ? ' decided' : '') },
    h('div', { class: 'chat-proposal-head' }, h('strong', {}, cur ? ['Change ', nameLink(cur.handle)] : `New agent ${a.handle}`),
      p.status !== 'pending' ? h('span', { class: 'badge' }, p.status === 'applied' ? (cur ? 'applied' : 'created') : 'dismissed') : null),
    p.reason ? h('div', { class: 'muted small' }, p.reason) : null,
    ...changed.map(([k, label]) => h('div', { class: 'small' }, h('span', { class: 'muted' }, label + ': '), String(a[k]),
      cur ? h('span', { class: 'muted' }, ` (was ${String(cur[k])})`) : null)),
    instrChanged ? h('details', { open: !cur ? null : true }, h('summary', { class: 'small' }, cur ? 'New instructions' : 'Instructions'),
      h('div', { class: 'md small' }, markdown(a.instructions || '(none)'))) : null,
    p.status === 'pending' ? h('div', { class: 'chat-proposal-actions' },
      h('button', { class: 'small', onclick: () => decide(true) }, cur ? 'Apply' : 'Create'),
      h('button', { class: 'ghost small', onclick: () => agentDialog(a, { title: cur ? `Edit the change to ${cur.handle}` : `Edit ${a.handle}`, save: x => decide(true, x), saveLabel: cur ? 'Apply' : 'Create' }) }, 'Edit…'),
      h('button', { class: 'ghost small', onclick: () => decide(false) }, 'Dismiss')) : null);
}

// The fields of an agent as a form; value() gives them back.
function agentForm(a, skills) {
  const v = x => x == null ? '' : String(x);
  const f = {
    handle: h('input', { type: 'text', value: v(a.handle), placeholder: '@qa', autocomplete: 'off', spellcheck: 'false', disabled: a.id === 1 ? true : null }),
    name: h('input', { type: 'text', value: v(a.name), placeholder: 'Display name' }),
    role: h('input', { type: 'text', value: v(a.role), placeholder: 'One line: their job' }),
    instructions: h('textarea', { rows: 12, class: 'mono', placeholder: 'Markdown: how they work, when they step in and when not' }),
    model: h('input', { type: 'text', value: v(a.model), placeholder: 'Model — the default when empty' }),
    max_rounds: h('input', { type: 'number', min: 0, value: v(a.max_rounds || 0) }),
    daily_turns: h('input', { type: 'number', min: 0, value: v(a.daily_turns || 0) }),
    can_start_work: h('input', { type: 'checkbox' }),
    paused: h('input', { type: 'checkbox' }),
  };
  f.instructions.value = a.instructions || '';
  f.can_start_work.checked = !!a.can_start_work;
  f.paused.checked = !!a.paused;
  const picked = new Set(a.skills || []);
  const skillBoxes = (skills || []).map(sk => {
    const box = h('input', { type: 'checkbox' });
    box.checked = picked.has(sk.id);
    box.skillId = sk.id;
    return h('label', { class: 'chat-skill', title: sk.description || null }, box, ' ', sk.name);
  });
  const el = h('div', { class: 'chat-agent-form' },
    h('label', {}, 'Handle', f.handle), h('label', {}, 'Name', f.name), h('label', {}, 'Role', f.role),
    h('label', {}, 'Instructions', f.instructions),
    h('label', {}, 'Model', f.model),
    h('fieldset', { class: 'chat-skills' }, h('legend', {}, 'Skills it runs'), ...(skillBoxes.length ? skillBoxes : [h('span', { class: 'muted small' }, 'No skills yet')])),
    h('label', { class: 'chat-check' }, f.can_start_work, ' May start work (threads, workflows) on its own; off: it proposes, you confirm'),
    h('label', { class: 'chat-check' }, f.paused, ' Paused: woken nowhere'),
    h('label', {}, 'Soft limit of rounds a pair (0: the default, 3)', f.max_rounds),
    h('label', {}, 'Full turns a day (0: the default)', f.daily_turns));
  const value = () => ({
    handle: a.id === 1 ? '@lead' : f.handle.value.trim(), name: f.name.value.trim(), role: f.role.value.trim(), instructions: f.instructions.value,
    model: f.model.value.trim(), skills: skillBoxes.map(l => l.children[0]).filter(b => b.checked).map(b => b.skillId),
    can_start_work: f.can_start_work.checked, paused: f.paused.checked, max_rounds: Number(f.max_rounds.value) || 0, daily_turns: Number(f.daily_turns.value) || 0,
  });
  return { el, value, fields: f };
}

// An agent's form in a dialog (a proposal's Edit…).
async function agentDialog(a, { title, save, saveLabel }) {
  const dlg = document.getElementById('dialog');
  const form = agentForm(a, await api('GET', '/api/skills'));
  dlg.replaceChildren(h('h2', {}, title), form.el, h('div', { class: 'dialog-actions' }, cancelButton(dlg),
    h('button', { onclick: async () => { await save(form.value()); dlg.close(); } }, saveLabel || 'Save')));
  dlg.showModal();
}

// ⌥⇧P: the Agents page, like Slack's People: agents and teams on the left, the chosen one on the right.
async function agentsPage(id) {
  const [agents, teams, skills, tpls] = await Promise.all([api('GET', '/api/agents'), api('GET', '/api/teams'), api('GET', '/api/skills'), api('GET', '/api/agent-templates')]);
  const byId = new Map((agents || []).map(a => [a.id, a]));
  const madeTeams = new Set((teams || []).map(t => t.handle));
  const makeTeam = async handle => {
    const made = await api('POST', '/api/teams', { handle, template: true });
    toast(`${handle} made` + (made.created.length ? ` with ${made.created.map(a => a.handle).join(', ')}` : '') +
      (made.missing_skills.length ? `; no skill called ${made.missing_skills.join(', ')}` : ''));
    location.hash = '#/agents/team/' + made.team.id;
    chat.pageKey = '';
    chatRoute();
  };
  const reopen = hash => { loadNames(); chat.pageKey = ''; if (location.hash === hash) chatRoute(); else location.hash = hash; };
  const list = h('nav', { class: 'chat-agents-list' },
    h('div', { class: 'chat-sep' }, 'Agents'),
    ...(agents || []).map(a => h('a', { href: '#/agents/' + a.id, class: 'chat-item' + (String(a.id) === id ? ' active' : '') + (a.paused ? ' muted' : '') },
      h('span', { class: 'chat-item-name' }, a.handle), a.paused ? h('span', { class: 'badge' }, 'paused') : null)),
    h('a', { href: '#/agents/new', class: 'chat-item' + (id === 'new' ? ' active' : '') }, '+ New agent'),
    h('div', { class: 'chat-sep' }, 'Teams'),
    ...(teams || []).map(t => h('a', { href: '#/agents/team/' + t.id, class: 'chat-item' + (id === 'team/' + t.id ? ' active' : '') }, h('span', { class: 'chat-item-name' }, t.handle))),
    h('a', { href: '#/agents/team/new', class: 'chat-item' + (id === 'team/new' ? ' active' : '') }, '+ New team'),
    ...(tpls?.teams || []).filter(t => !madeTeams.has(t.handle)).map(t => h('button', { class: 'ghost small chat-make-team', title: t.playbook, onclick: () => makeTeam(t.handle) }, `Make ${t.handle} from your skills`)));

  let detail;
  if (id === 'new') {
    let form = agentForm({ skills: [] }, skills);
    const holder = h('div', {}, form.el);
    const tplSel = select([['', 'Blank'], ...(tpls?.agents || []).map((t, i) => [String(i), `${t.handle} — ${t.role}`])], '', {
      onchange: e => { form = agentForm(e.target.value === '' ? { skills: [] } : tpls.agents[Number(e.target.value)], skills); holder.replaceChildren(form.el); },
    });
    detail = h('div', { class: 'chat-agent-detail' }, h('h2', {}, 'New agent'), h('label', {}, 'Start from a template', tplSel), holder,
      h('div', { class: 'dialog-actions' }, h('button', { onclick: async () => { const a = await api('POST', '/api/agents', form.value()); await refreshChat(); reopen('#/agents/' + a.id); } }, 'Create')));
  } else if (/^\d+$/.test(id)) {
    const a = byId.get(Number(id)) || await api('GET', '/api/agents/' + id);
    const form = agentForm(a, skills);
    detail = h('div', { class: 'chat-agent-detail' },
      h('h2', {}, a.handle, ' ', h('span', { class: 'muted small' }, a.role)),
      h('div', { class: 'muted small' }, `In ${a.channels} channel${a.channels === 1 ? '' : 's'} or threads · ${a.sessions} session${a.sessions === 1 ? '' : 's'} · $${(a.cost_usd || 0).toFixed(2)}`),
      form.el,
      h('div', { class: 'dialog-actions' },
        a.id === 1 ? null : h('button', { class: 'ghost danger', onclick: async () => { if (!confirm(`Delete ${a.handle}? It leaves every channel.`)) return; await api('DELETE', '/api/agents/' + a.id); reopen('#/agents'); } }, 'Delete'),
        h('button', { onclick: async () => { await api('PATCH', '/api/agents/' + a.id, form.value()); toast('Saved'); reopen('#/agents/' + a.id); } }, 'Save')));
  } else if (id.startsWith('team/')) {
    const tid = id.slice(5);
    const t = tid === 'new' ? { handle: '', name: '', playbook: '', max_rounds: 0, agents: [] } : (teams || []).find(x => String(x.id) === tid);
    if (!t) detail = h('p', { class: 'muted' }, 'No such team.');
    else {
      const handle = h('input', { type: 'text', value: t.handle, placeholder: '@coding', autocomplete: 'off' });
      const name = h('input', { type: 'text', value: t.name, placeholder: 'Display name' });
      const playbook = h('textarea', { rows: 10, class: 'mono', placeholder: 'Markdown: who does what, in roughly which order' });
      playbook.value = t.playbook || '';
      const maxRounds = h('input', { type: 'number', min: 0, value: String(t.max_rounds || 0) });
      const order = [...t.agents, ...(agents || []).map(a => a.id).filter(x => x !== 1 && !t.agents.includes(x))];
      const boxes = order.map(aid => {
        const box = h('input', { type: 'checkbox' });
        box.checked = t.agents.includes(aid);
        box.agentId = aid;
        return h('label', { class: 'chat-skill' }, box, ' ', byId.get(aid)?.handle || '#' + aid);
      });
      const value = () => ({ handle: handle.value.trim(), name: name.value.trim(), playbook: playbook.value, max_rounds: Number(maxRounds.value) || 0,
        agents: boxes.map(l => l.children[0]).filter(b => b.checked).map(b => b.agentId) });
      detail = h('div', { class: 'chat-agent-detail' }, h('h2', {}, tid === 'new' ? 'New team' : t.handle),
        h('label', {}, 'Handle', handle), h('label', {}, 'Name', name), h('label', {}, 'Playbook', playbook),
        h('fieldset', { class: 'chat-skills' }, h('legend', {}, 'Agents'), ...boxes),
        h('label', {}, 'Soft limit of its pairs (0: the agents\' or the default)', maxRounds),
        h('div', { class: 'dialog-actions' },
          tid === 'new' ? null : h('button', { class: 'ghost danger', onclick: async () => { if (!confirm(`Delete ${t.handle}? Its agents stay where they are.`)) return; await api('DELETE', '/api/teams/' + t.id); reopen('#/agents'); } }, 'Delete'),
          h('button', { onclick: async () => {
            const x = tid === 'new' ? await api('POST', '/api/teams', value()) : await api('PUT', '/api/teams/' + t.id, value());
            toast('Saved'); reopen('#/agents/team/' + x.id);
          } }, tid === 'new' ? 'Create' : 'Save')));
    }
  } else {
    detail = h('div', { class: 'chat-agent-detail' }, h('h2', {}, 'Agents'),
      h('p', {}, 'Agents are members of channels and threads, described like employees: a role, instructions saying how they work and when they step in, and the skills they run. ' +
        'Invite one with /invite @handle in a channel, or a team with /invite @coding: each of its agents joins on its own and can be removed alone.'),
      h('p', { class: 'muted' }, 'Ask @lead in a channel for a new agent, or for a change to one ("@reviewer, from now on…"): it proposes a card, and nothing changes until you confirm. Every agent is a file; its history is in git.'));
  }
  return {
    el: h('div', { class: 'chat-page chat-agents' }, list, detail),
    reload: async () => {}, markRead: async () => {},
  };
}

// The fields of a skill as a form, like an agent's; value() gives them back.
function skillForm(sk) {
  const name = h('input', { type: 'text', value: sk.name || '', placeholder: 'e.g. Research summary', autocomplete: 'off' });
  const description = h('input', { type: 'text', value: sk.description || '', placeholder: 'One line: what it is for' });
  const body = h('textarea', { rows: 20, class: 'mono', placeholder: 'Markdown: what the agent does when it runs the skill' });
  body.value = sk.body || '';
  const model = h('input', { type: 'text', value: sk.model || '', placeholder: 'Model — the session\'s when empty' });
  const artifact = h('input', { type: 'checkbox' });
  artifact.checked = !!sk.artifact;
  const el = h('div', { class: 'chat-agent-form' },
    h('label', {}, 'Name', name), h('label', {}, 'Description', description),
    h('label', {}, 'Instructions', body),
    h('div', { class: 'muted small' }, 'Template vars: {{.Task.Title}}, {{.Task.ID}}, {{.Fields.pull_request}}, {{.Context}}'),
    h('label', {}, 'Model', model),
    h('label', { class: 'chat-check' }, artifact, ' Keep the agent\'s reply as an artifact on the task'));
  const value = () => ({ name: name.value.trim(), description: description.value.trim(), body: body.value, model: model.value.trim(), artifact: artifact.checked });
  return { el, value };
}

// The Skills page, laid out like Agents: the skills on the left, the chosen one's form on the right.
// They are the same skills as in the board's Settings.
async function skillsPage(id) {
  const skills = await api('GET', '/api/skills') || [];
  const reopen = hash => { chat.pageKey = ''; if (location.hash === hash) chatRoute(); else location.hash = hash; };
  const list = h('nav', { class: 'chat-agents-list' },
    h('div', { class: 'chat-sep' }, 'Skills'),
    ...skills.map(sk => h('a', { href: '#/skills/' + sk.id, class: 'chat-item' + (String(sk.id) === id ? ' active' : ''), title: sk.description || null },
      h('span', { class: 'chat-item-name' }, sk.name))),
    h('a', { href: '#/skills/new', class: 'chat-item' + (id === 'new' ? ' active' : '') }, '+ New skill'));

  let detail;
  const sk = id === 'new' ? { artifact: true } : skills.find(x => String(x.id) === id);
  if (sk) {
    const form = skillForm(sk);
    const save = async () => {
      const saved = sk.id ? await api('PATCH', '/api/skills/' + sk.id, form.value()) : await api('POST', '/api/skills', form.value());
      toast('Saved');
      reopen('#/skills/' + saved.id);
    };
    const remove = async () => {
      if (!confirm(`Delete skill ${sk.name}? Agents and workflows can no longer run it; artifacts it made stay.`)) return;
      await api('DELETE', '/api/skills/' + sk.id);
      reopen('#/skills');
    };
    detail = h('div', { class: 'chat-agent-detail' }, h('h2', {}, sk.id ? sk.name : 'New skill'), form.el,
      h('div', { class: 'dialog-actions' },
        sk.id ? h('button', { class: 'ghost danger', onclick: remove }, 'Delete') : null,
        h('button', { onclick: save }, sk.id ? 'Save' : 'Create')));
  } else {
    detail = h('div', { class: 'chat-agent-detail' }, h('h2', {}, 'Skills'),
      id ? h('p', { class: 'muted' }, 'No such skill.') : null,
      h('p', {}, 'Skills are instructions an agent applies to its work, such as how to review a PR or write a summary. ' +
        'Tick the ones an agent runs in its form on Agents; workflows run them as steps.'));
  }
  return {
    el: h('div', { class: 'chat-page chat-agents' }, list, detail),
    reload: async () => {}, markRead: async () => {},
  };
}

// ---------- routing and refresh ----------

async function refreshChat() {
  try {
    const [lists, threads, notes] = await Promise.all([api('GET', '/api/channels'), api('GET', '/api/threads'),
      api('GET', '/api/notifications?unread=1').catch(() => null)]);
    chat.notes = notes;
    const d = { channels: lists.channels, inbox: lists.inbox, threads, projects: lists.projects || [], reminders: lists.reminders || [], running: lists.running || 0 };
    d.workspace = pickWorkspace(d, chat.data.workspace || recall('chat.workspace'));
    chat.data = d;
  } catch (_) { return; /* server restarting */ }
  drawSidebar();
  drawBadge();
  announceHard(chat.notes ? announceMentions(chat.notes) : new Set());
  chat.page?.syncNotify?.();
}

async function chatRoute() {
  const seq = ++chat.seq;
  let r = parseChatHash(location.hash);
  if (r && r.view === 'task') {
    const t = (await api('GET', `/api/tasks/${r.thread}`)).task;
    location.replace(t.kind === 'channel' ? '#/c/' + t.id : threadHash(t.id, t.parent_id));
    return;
  }
  if (!r) {
    location.replace(parseChatHash(recall('chat.last')) ? recall('chat.last') : '#/c/inbox');
    return;
  }
  remember('chat.last', chatHashOf(r, 0));
  const inOther = r.view === 'channel' && chat.data.channels.find(c => c.id === r.id && c.workspace !== chat.data.workspace);
  if (inOther) setWorkspace(inOther.workspace); // a link or ⌘K into another workspace's channel opens that workspace
  const main = document.getElementById('chat-main');
  const key = r.view + ':' + r.id;
  const panelChanged = panelKey(r) !== panelKey(chat.cur);
  chat.cur = r;
  drawSidebar();
  try {
    if (key !== chat.pageKey) {
      chat.pageKey = key;
      chat.page = null;
      chat.closePopover = null; // the old page's popover goes with it
      const page = await (r.view === 'unreads' ? unreadsPage() : r.view === 'threads' ? threadsPage() : r.view === 'reminders' ? remindersPage() : r.view === 'search' ? searchPage(r.q)
        : r.view === 'agents' ? agentsPage(r.id) : r.view === 'skills' ? skillsPage(r.id) : channelPage(r.id));
      if (seq !== chat.seq) return;
      chat.page = page;
      main.replaceChildren(page.el);
      page.toEnd?.();
      if (!r.thread) page.focus?.();
    } else if (r.view === 'threads') chat.page?.reload(true);
    else if (r.view === 'search' && chat.page?.query() !== r.q) chat.page.set(r.q); // back or forward to another query
    if (r.msg) chat.page?.show?.(r.msg);
    const side = document.getElementById('chat-thread');
    if (!panelKey(r)) {
      chat.panel = null;
      side.replaceChildren();
      side.classList.add('hidden');
    } else if (panelChanged || !chat.panel) {
      chat.panelHidden = false;
      const panel = r.thread ? await threadPanel(r.thread) : await replyPanel(r.id, r.reply);
      if (seq !== chat.seq || !panel) return;
      chat.panel = panel;
      side.replaceChildren(panel.el);
      side.classList.remove('hidden');
      panel.toEnd();
      panel.focus();
    }
  } catch (err) {
    if (seq === chat.seq) main.replaceChildren(h('div', { class: 'panel' }, 'Error: ' + err.message));
  }
}

// ---------- actions (the shortcuts table calls these) ----------

// Shows a workspace's channels in the sidebar (remembered).
function setWorkspace(name) {
  chat.data.workspace = name;
  remember('chat.workspace', name);
}

// A click on the rail: the workspace's channels; a channel of another workspace in view gives way
// to #inbox, a page of the workspace's unreads or threads redraws.
function switchWorkspace(name) {
  if (name === chat.data.workspace) return;
  setWorkspace(name);
  const cur = chat.cur;
  if (cur.view === 'channel' && cur.id !== 'inbox' && !scoped(chat.data).channels.some(c => c.id === cur.id)) location.hash = '#/c/inbox';
  else chat.page?.reload(true);
  drawSidebar();
}

function stepChat(by, unreadOnly) {
  const e = stepEntry(sidebarEntries(chat.data), chat.cur, by, unreadOnly);
  if (e) location.hash = chatHashOf(e, 0);
  else if (unreadOnly) toast('No channel has anything new');
}

// ⌘K: jump to a channel (done ones too), #inbox, All unreads, Threads, or a recent thread, by a fuzzy
// match on names: the places first, then the threads.
async function chatSwitcher() {
  const [all, recent] = await Promise.all([api('GET', '/api/channels?all=1'), api('GET', '/api/tasks?limit=100&q=')]);
  const items = switcherItems(chat.data, all.channels, recent);
  pickerDialog({
    title: 'Jump to…', items: [...items.places, ...items.threads],
    start: items.places.findIndex(e => e.view === chat.cur.view && e.id === chat.cur.id),
    label: e => e.view === 'thread'
      ? [h('span', { class: 'muted' }, '↳ '), `#${e.id} ${e.name}`, h('span', { class: 'small task-search-note' }, ` · ${e.where} · ${statusText[e.status] || e.status}`)]
      : [e.channel ? '# ' + e.name : e.name, countBadge(e.hard), e.done ? h('span', { class: 'small task-search-note' }, e.archived ? ' · archived' : ' · done') : null,
        e.workspace ? h('span', { class: 'small task-search-note' }, ' · ' + e.workspace) : null,
        e.unread && !e.hard ? h('span', { class: 'small task-search-note' }, ' · new') : null],
    help: 'Type to filter (bf finds budget-forecast), ↑/↓ to choose, Enter opens it, Esc closes. ⌘G searches messages.',
    filter: e => e.name, match: q => switcherMatches(items, q),
    onPick: e => { location.hash = e.view === 'thread' ? threadHash(e.id, e.parent_id) : chatHashOf(e, 0); },
  });
}

// Archives the channel, as in Slack: it leaves the sidebar with its threads (and the board), keeps
// its messages and wakes no agent; #inbox opens in its place.
async function archiveChannel(task) {
  if (!confirm(`Archive #${task.title}? It leaves the sidebar with its threads and becomes read-only; its messages stay, and you can unarchive it.`)) return;
  await api('POST', `/api/channels/${task.id}/archive`);
  toast(`#${task.title} archived`);
  await refreshChat();
  location.hash = '#/c/inbox';
}

async function unarchiveChannel(task) {
  await api('POST', `/api/channels/${task.id}/unarchive`);
  toast(`#${task.title} is back`);
  await refreshChat();
  chat.pageKey = null;
  chatRoute();
}

// In place of the composer of an archived channel or one of its threads.
function archivedBar(channel) {
  return h('div', { class: 'chat-archived' }, h('span', { class: 'grow' }, `#${channel.title} is archived: read-only, and no agent is woken by it.`),
    h('button', { class: 'small', onclick: () => unarchiveChannel(channel) }, 'Unarchive'));
}

// The archived channels, latest first by activity; one opens (read-only, with Unarchive).
async function archivedChannelsDialog() {
  const all = await api('GET', '/api/channels?all=1');
  const xs = all.channels.filter(c => c.archived).sort((a, b) => (b.last_activity_at || '').localeCompare(a.last_activity_at || ''));
  pickerDialog({
    title: 'Archived channels', items: xs, start: 0,
    label: c => ['# ' + c.name, h('span', { class: 'small task-search-note' }, c.topic ? ' · ' + trunc(c.topic, 60) : '')],
    help: xs.length ? 'Enter opens it (read-only); Unarchive brings it back with its threads.' : 'No archived channels. Archive one from its header when its work is done.',
    filter: c => c.name,
    onPick: c => { location.hash = '#/c/' + c.id; },
  });
}

// ⌘G / ⌥S / "/": the search page with the last query, or its box when it is open.
function chatSearch() {
  if (chat.cur.view === 'search' && chat.page?.focus) {
    chat.page.focus();
    document.activeElement?.select?.();
    return;
  }
  location.hash = chatHashOf({ view: 'search', q: recall('chat.search') || '' }, 0);
}

function toggleThreadPanel() {
  if (!chat.panel) { toast('No thread is open'); return; }
  chat.panelHidden = !chat.panelHidden;
  document.getElementById('chat-thread').classList.toggle('hidden', chat.panelHidden);
  if (!chat.panelHidden) chat.panel.focus();
}

async function chatEscape() {
  // An open popover (the members) closes first, and nothing else happens.
  if (chat.closePopover) { chat.closePopover(); return; }
  if (chat.panel) location.hash = chatHashOf(chat.cur, 0);
  if (chat.page) await chat.page.markRead();
  document.activeElement?.blur?.();
}

async function markEverythingRead() {
  await api('POST', '/api/channels/read-all');
  await refreshChat();
  chat.page?.reload(true);
  toast('Everything marked read');
}

// ⌥⇧U: mutes or unmutes the open thread, else the channel (#inbox has no setting of its own).
async function toggleMute() {
  let id, now;
  if (chat.panel?.id) [id, now] = [chat.panel.id, chat.panel.notify()];
  else if (chat.cur.view === 'channel' && chat.cur.id !== 'inbox') [id, now] = [chat.cur.id, chat.data.channels.find(c => c.id === chat.cur.id)?.notify];
  else { toast('Open a channel or a thread to mute it'); return; }
  const notify = now === 'muted' ? 'default' : 'muted';
  await api('PUT', `/api/tasks/${id}/notify`, { notify });
  toast(notify === 'muted' ? 'Muted' : 'Unmuted');
  chat.panel?.reload(true);
  refreshChat();
}

// ⌥N: a new channel (name, topic, first message); with moveTask, the task moves into it.
function newChannelDialog({ moveTask } = {}) {
  const dlg = document.getElementById('dialog');
  const name = h('input', { type: 'text', placeholder: 'e.g. budget-forecast', autocomplete: 'off', spellcheck: 'false' });
  const preview = h('div', { class: 'muted small' });
  const topic = h('input', { type: 'text', placeholder: 'Topic (optional)' });
  const first = moveTask ? null : h('textarea', { rows: 3, placeholder: 'First message (optional)' });
  name.addEventListener('input', () => { preview.textContent = name.value.trim() ? '#' + channelSlug(name.value) : ''; });
  const create = async () => {
    if (!name.value.trim()) { name.focus(); return; }
    let id;
    if (moveTask) {
      await api('POST', `/api/tasks/${moveTask}/channel`, { new_channel: { name: name.value, topic: topic.value } });
      id = (await api('GET', `/api/tasks/${moveTask}`)).task.parent_id;
    } else {
      // In the workspace on view: its first project's.
      const project = (chat.data.projects || []).find(p => p.workspace === chat.data.workspace);
      id = (await api('POST', '/api/channels', { name: name.value, topic: topic.value, ...(project ? { project_id: project.id } : {}) })).id;
      if (first.value.trim()) await api('POST', `/api/tasks/${id}/messages`, { body: first.value.trim() });
    }
    dlg.close();
    await refreshChat();
    location.hash = moveTask ? threadHash(moveTask, id) : '#/c/' + id;
  };
  for (const f of [name, topic]) f.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); create(); } });
  if (first) submitOnCmdEnter([first], create);
  dlg.replaceChildren(h('h2', {}, moveTask ? `Move #${moveTask} to a new channel` : 'New channel'),
    h('label', {}, 'Name', name), preview, h('label', {}, 'Topic', topic), ...(first ? [h('label', {}, 'Message', first)] : []),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg), h('button', { onclick: create }, moveTask ? 'Create and move' : 'Create', hint('↵'))));
  dlg.showModal();
  name.focus();
}

// ⌥⇧M: moves the open thread to another channel, a new one, or back to #inbox.
async function moveToChannelDialog() {
  const taskId = chat.cur.thread;
  if (!taskId) { toast('Open a thread to move it'); return; }
  const t = (await api('GET', `/api/tasks/${taskId}`)).task;
  if (t.kind === 'channel') { toast('A channel can\'t go into another channel'); return; }
  const items = [{ new: true, name: 'New channel…' }, ...(t.parent_id ? [{ inbox: true, name: 'inbox' }] : []),
    ...scoped(chat.data).channels.filter(c => c.id !== t.parent_id).map(c => ({ id: c.id, name: c.name }))];
  pickerDialog({
    title: `Move #${t.id} ${trunc(t.title, 60)} to…`, items, start: 0,
    label: x => [x.new ? '+ New channel…' : '# ' + x.name],
    help: 'Type to filter, ↑/↓ to choose, Enter moves it, Esc closes.', filter: x => x.name,
    onPick: async x => {
      if (x.new) { newChannelDialog({ moveTask: t.id }); return; }
      await api('POST', `/api/tasks/${t.id}/channel`, { channel_id: x.inbox ? null : x.id });
      toast(`Moved to #${x.name}`);
      await refreshChat();
      location.hash = threadHash(t.id, x.inbox ? null : x.id);
    },
  });
}

// ---------- boot ----------

if (appName() === 'channels') (async function bootChannels() {
  applyTheme(chatTheme());
  document.addEventListener('keydown', onShortcut);
  showHints(flag('ui.hints'));
  window.addEventListener('hashchange', chatRoute);
  // Coming back to the window marks the channel in view read, as Slack does.
  window.addEventListener('focus', () => chat.page?.reload());
  if ('serviceWorker' in navigator) navigator.serviceWorker.register('/channels-sw.js', { scope: '/channels' }).catch(() => {});
  await Promise.all([refreshChat(), loadNames()]);
  await chatRoute();
  setInterval(async () => {
    await refreshChat();
    // A failed poll (the server restarting) just waits for the next one.
    chat.page?.reload().catch(() => {});
    chat.panel?.reload().catch(() => {});
  }, 3000);
})();
