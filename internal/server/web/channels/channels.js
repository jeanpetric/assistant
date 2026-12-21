'use strict';

// The Channels app (/channels): channels, threads and #inbox over the tasks (docs/channels.md). It
// loads after markdown.js and app.js and uses their helpers (h, api, toast, ago, markdown,
// pickerDialog, taskSearch, openTerminal, the shortcuts table, …); everything is drawn with h(),
// never innerHTML.
//
// Addresses: #/c/<id> a channel, #/c/inbox #inbox, #/unreads All unreads, #/threads Threads,
// #/search/<query> search; any of them with /t/<task id> has that thread open in the panel on the
// right, a channel with /m/<message id> shows that message. #/task/<id> (a link in a message) opens
// the task's thread where it lives.

const chat = {
  data: { channels: [], inbox: { unread: 0, hard: 0 }, threads: [] },
  cur: { view: 'channel', id: 'inbox', thread: 0 },
  pageKey: '', // the main page drawn: view and id
  page: null, // its controller: { el, reload, markRead, focus, editLast }
  panel: null, // the thread panel's controller: { id, reload, notify }
  panelHidden: false, // ⌘. hid the panel of the open thread
  seenHard: null, // what notified at the last poll (hardItems); null before the first
  seq: 0,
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
  else if (parts[0] === 'unreads' || parts[0] === 'threads') { r = { view: parts[0], id: 0 }; rest = parts.slice(1); }
  else if (parts[0] === 'search') {
    let q = '';
    try { q = decodeURIComponent(parts[1] || ''); } catch (_) { q = parts[1]; }
    r = { view: 'search', id: 0, q };
    rest = parts.slice(2);
  }
  if (!r) return null;
  r.thread = rest[0] === 't' ? n(rest[1]) : 0;
  if (r.view === 'channel' && rest[0] === 'm' && n(rest[1])) r.msg = n(rest[1]);
  return r;
}

// The address of a view, with a thread open in it or not.
function chatHashOf(r, thread = r.thread) {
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

// The ⌘K switcher's items: the sidebar's entries and the done channels, then the recent threads
// (tasks that are not channels nor archived, the latest first).
function switcherItems(d, allChannels, recent) {
  const open = new Set(d.channels.map(c => c.id));
  const name = id => allChannels.find(c => c.id === id)?.name;
  return {
    places: [...sidebarEntries(d), ...allChannels.filter(c => !open.has(c.id)).map(c => ({ view: 'channel', id: c.id, name: c.name, channel: true, done: true, unread: 0, hard: 0 }))],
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
  return [
    { view: 'unreads', id: 0, name: 'All unreads', unread: d.channels.reduce((n, c) => n + c.unread, 0), hard: 0 },
    { view: 'threads', id: 0, name: 'Threads', unread: d.threads.reduce((n, t) => n + t.unread, 0), hard: d.threads.reduce((n, t) => n + t.hard, 0) },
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
// channel threads' (#inbox's tasks are in both its count and Threads); soft, whether anything is new.
function badgeState(d) {
  const sum = (xs, f) => xs.reduce((n, x) => n + f(x), 0);
  const hard = sum(d.channels, c => c.hard) + d.inbox.hard + sum(d.threads.filter(t => t.parent_id), t => t.hard);
  const soft = d.channels.some(c => c.unread > 0) || d.inbox.unread > 0 || d.threads.some(t => t.unread > 0);
  return { hard, soft };
}

// What notifies now, by key: each channel's own messages, and each thread in Threads (#inbox's
// tasks among them).
function hardItems(d) {
  const out = {};
  for (const c of d.channels) if (c.hard) out['c' + c.id] = { n: c.hard, title: '#' + c.name, body: `${c.hard} new`, hash: '#/c/' + c.id };
  for (const t of d.threads) if (t.hard) out['t' + t.task_id] = { n: t.hard, title: t.title, body: '#' + t.channel, hash: threadHash(t.task_id, t.parent_id) };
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
  if (m.author === 'Workflow') return 'Workflow';
  return m.author ? `${m.author} (Slack)` : 'You';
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
  el.replaceChildren(
    h('div', { class: 'chat-side-head' },
      h('strong', {}, 'Channels'),
      h('a', { href: '/', target: 'assistant-board', class: 'small', title: 'The board, in its own window' }, 'Board ↗'),
      h('button', { class: 'ghost small', title: 'New channel (⌥N)', onclick: () => newChannelDialog() }, '+'),
      h('button', { class: 'ghost small', title: 'Keyboard shortcuts (?)', onclick: shortcutsDialog }, '?')),
    h('button', { class: 'chat-jump', onclick: () => chatSwitcher() }, 'Jump to…', hint('⌘K')),
    h('nav', { class: 'chat-nav' }, entries.slice(0, 2).map(item), h('div', { class: 'chat-sep' }, 'Channels'), entries.slice(2).map(item)),
    ...(perm ? [perm] : []));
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

// A silent system notification for each thing that newly notifies.
function announceHard() {
  const now = hardItems(chat.data);
  const looking = document.hasFocus() ? (chat.cur.thread ? 't' + chat.cur.thread : chat.cur.view === 'channel' ? 'c' + chat.cur.id : '') : '';
  const fresh = freshHard(chat.seenHard, now, looking);
  chat.seenHard = now;
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  for (const x of fresh) {
    const n = new Notification(x.title, { body: x.body, silent: true, tag: 'channels-' + x.key });
    n.onclick = () => { window.focus(); go(x.hash); };
  }
}

// One message of a channel or a thread; first: it starts its author's run (name shown).
function chatMessageEl(m, { first, onThread, isNew }) {
  const body = h('div', { class: 'md chat-text' }, markdown(m.body));
  const open = m.question && !m.answered_at;
  const el = h('div', { class: 'chat-msg' + (first ? ' first' : '') + (open ? ' open' : '') + (isNew ? ' new' : ''), 'data-id': m.id || null },
    first ? h('div', { class: 'chat-msg-head' }, h('strong', {}, authorName(m)), h('span', { class: 'muted small', title: fmtTime(m.created_at) }, clock(m.created_at)))
      : h('span', { class: 'chat-msg-time muted small', title: fmtTime(m.created_at) }, clock(m.created_at)),
    body,
    m.question ? h('span', { class: 'badge' + (open ? ' needs-input' : '') }, open ? '✋ question' : 'answered') : null,
    m.thread ? threadSummaryEl(m.thread, onThread) : null);
  el.msgId = m.id;
  el.startEdit = () => startEdit(m, el, body);
  if (isMine(m) && m.id && !m.thread_task_id) {
    el.append(h('button', { class: 'ghost small chat-edit', title: 'Edit (↑ in an empty message box)', onclick: () => el.startEdit() }, 'Edit'));
  }
  return el;
}

// A message starting a thread shows it: replies, the last one's time and its task's status.
function threadSummaryEl(t, onThread) {
  return h('button', { class: 'chat-thread-sum' + (t.unread ? ' unread' : ''), onclick: () => onThread(t.task_id) },
    h('span', { class: 'chat-thread-replies' }, t.reply_count ? `${t.reply_count} ${t.reply_count === 1 ? 'reply' : 'replies'}` : 'No replies yet'),
    t.last_reply_at ? h('span', { class: 'muted small' }, 'last ' + ago(t.last_reply_at)) : null,
    statusBadge(t.status), countBadge(t.hard));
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
      body.replaceChildren(...markdown(saved.body));
      done();
    }
  });
  body.replaceWith(box);
  box.focus();
}

// The messages of a channel or thread, by day and author, with a "New" line before the first new one.
function messageList(msgs, { lastRead, onThread }) {
  const firstNewId = firstNew(msgs, lastRead);
  const out = [];
  for (const d of groupMessages(msgs)) {
    out.push(h('div', { class: 'chat-day' }, h('span', {}, dayLabel(d.day))));
    for (const g of d.groups) {
      g.msgs.forEach((m, i) => {
        if (m.id && m.id === firstNewId) out.push(h('div', { class: 'chat-new-line' }, h('span', {}, 'New')));
        out.push(chatMessageEl(m, { first: i === 0 || m.id === firstNewId, onThread, isNew: !!firstNewId && m.id >= firstNewId && !isMine(m) }));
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
// user's, / in an empty one opens search.
// routedToast says where a message went when that is news: a session it
// could not reach, or one started for it (the router, phase 4).
function routedToast(res) {
  const r = res && res.routed;
  if (!r) return;
  if (r.error) toast('Not passed on: ' + r.error);
  else if (r.started) toast(`Started session #${r.session_id} for it`);
}

function composer({ placeholder, send, editLast }) {
  const input = h('textarea', { rows: 1, placeholder, class: 'chat-input' });
  const grow = () => { input.style.height = 'auto'; input.style.height = Math.min(input.scrollHeight, 240) + 'px'; };
  let busy = false;
  input.addEventListener('input', grow);
  input.addEventListener('keydown', async e => {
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
      } finally {
        busy = false;
      }
    } else if (e.key === 'ArrowUp' && !input.value && editLast) {
      e.preventDefault();
      editLast();
    } else if (e.key === '/' && !input.value) {
      e.preventDefault();
      chatSearch();
    }
  });
  return { el: h('div', { class: 'chat-composer' }, input, h('div', { class: 'muted small chat-composer-hint' }, 'Enter sends, ⇧Enter a new line, ↑ edits your last message')), input };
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

const onThreadOpen = taskId => { location.hash = chatHashOf(chat.cur, taskId); };

// ---------- pages ----------

async function channelPage(id) {
  const inbox = id === 'inbox';
  const task = inbox ? null : (await api('GET', `/api/tasks/${id}`)).task;
  const list = h('div', { class: 'chat-list' });
  let shown = '', lastRead = null;
  const notify = () => chat.data.channels.find(c => c.id === id)?.notify || 'default';
  const notifySel = inbox ? null : select(Object.entries(notifyLabels), notify(), {
    class: 'chat-notify', title: 'How this channel notifies (⌥⇧U mutes)',
    onchange: async e => { await api('PUT', `/api/tasks/${id}/notify`, { notify: e.target.value }); refreshChat(); },
  });
  const members = h('div', { class: 'chat-members hidden' }, h('strong', {}, 'Members'), h('div', {}, 'You'),
    h('p', { class: 'muted small' }, 'Agents join channels as members in a later phase; for now the channel\'s tasks and their sessions do the work.'));
  const head = h('header', { class: 'chat-head' },
    h('div', { class: 'chat-head-title' }, h('h2', {}, '# ', inbox ? 'inbox' : task.title),
      h('span', { class: 'muted small chat-topic' }, inbox ? 'Tasks that are in no channel: each is a thread. ⌥⇧M moves the open one to a channel.' : trunc(task.description || '', 140)),
      task && (task.status === 'done' || task.archived_at) ? h('span', { class: 'badge' }, task.archived_at ? 'archived' : 'done') : null),
    notifySel,
    inbox ? null : h('button', { class: 'ghost small', title: 'Who is in this channel', onclick: () => members.classList.toggle('hidden') }, '👤 1'),
    inbox ? null : h('a', { class: 'small', href: `/#/task/${id}`, target: 'assistant-board', title: 'The channel\'s task in the board app' }, 'Open in board ↗'),
    members);
  const box = inbox ? null : composer({
    placeholder: `Message #${task.title}`,
    send: async body => { routedToast(await api('POST', `/api/tasks/${id}/messages`, { body })); await reload(true); },
    editLast: () => editLastIn(list),
  });
  const reload = async force => {
    const page = await api('GET', `/api/channels/${id}/messages`);
    if (lastRead === null) lastRead = page.last_read_id;
    const j = JSON.stringify(page.messages);
    if (j !== shown || force) {
      const first = !shown;
      shown = j;
      redrawKeepingEnd(list, page.messages.length ? (inbox ? inboxList(page.messages) : messageList(page.messages, { lastRead, onThread: onThreadOpen }))
        : [h('p', { class: 'muted chat-empty' }, inbox ? 'Nothing in #inbox.' : 'No messages yet. Say what this channel is about.')], first || force);
    }
    if (!inbox && document.hasFocus() && firstNew(page.messages, page.last_read_id)) await markRead();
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
    el: h('div', { class: 'chat-page' }, head, list, box ? box.el : h('div', { class: 'muted small chat-composer-hint' }, 'Open a task to reply in its thread.')),
    reload, markRead, show,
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
    const chans = chat.data.channels.filter(c => c.unread > 0);
    const pages = await Promise.all(chans.map(c => api('GET', `/api/channels/${c.id}/messages`)));
    const sections = chans.map((c, i) => ({ c, msgs: pages[i].messages.filter(m => m.id > pages[i].last_read_id && !isMine(m)) })).filter(s => s.msgs.length);
    const j = JSON.stringify(sections.map(s => s.msgs));
    if (j === shown) return;
    shown = j;
    const threads = chat.data.threads.filter(t => t.unread);
    list.replaceChildren(...(sections.length ? sections.map(s => h('section', { class: 'chat-unread-sec' },
      h('div', { class: 'chat-unread-head' }, h('a', { href: '#/c/' + s.c.id }, '# ' + s.c.name),
        h('button', { class: 'ghost small', onclick: async () => { await api('POST', `/api/tasks/${s.c.id}/read`); await refreshChat(); reload(); } }, 'Mark read')),
      messageList(s.msgs, { lastRead: 0, onThread: tid => { location.hash = '#/unreads/t/' + tid; } })))
      : [h('p', { class: 'muted chat-empty' }, 'You\'re all caught up.')]),
    ...(threads.length ? [h('p', { class: 'small chat-empty' }, h('a', { href: '#/threads' }, `${threads.length} thread${threads.length === 1 ? '' : 's'} with new replies →`))] : []));
  };
  const markRead = async () => {
    await Promise.all(chat.data.channels.filter(c => c.unread > 0).map(c => api('POST', `/api/tasks/${c.id}/read`)));
    await refreshChat();
    reload();
  };
  await reload();
  return {
    el: h('div', { class: 'chat-page' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'All unreads'),
      h('span', { class: 'muted small chat-topic' }, 'New messages of every channel; Esc marks them all read.'))), list),
    reload, markRead,
  };
}

async function threadsPage() {
  const list = h('div', { class: 'chat-list' });
  let shown = '';
  const reload = async force => {
    const xs = chat.data.threads;
    const j = JSON.stringify(xs);
    if (j === shown && !force) return;
    shown = j;
    list.replaceChildren(...(xs.length ? xs.map(t => h('a', {
      href: '#/threads/t/' + t.task_id, class: 'chat-thread-row' + (t.unread ? ' unread' : '') + (chat.cur.thread === t.task_id ? ' active' : ''),
    }, h('span', { class: 'muted small' }, '# ' + t.channel), h('span', { class: 'chat-thread-title' }, `#${t.task_id} ${t.title}`),
    t.open_question ? h('span', { class: 'badge needs-input' }, '✋ question') : null, statusBadge(t.status),
    t.last_reply_at ? h('span', { class: 'muted small' }, ago(t.last_reply_at)) : null, countBadge(t.hard)))
      : [h('p', { class: 'muted chat-empty' }, 'No thread waits for you: threads you follow show here when they get replies, and any thread with a question or @jean.')]));
  };
  await reload();
  return {
    el: h('div', { class: 'chat-page' }, h('header', { class: 'chat-head' }, h('div', { class: 'chat-head-title' }, h('h2', {}, 'Threads'),
      h('span', { class: 'muted small chat-topic' }, 'Followed threads with new replies or an open question, and threads that mention you.'))), list),
    reload, markRead: async () => {},
  };
}

// The thread panel: the root message, the replies, the task's status and links, a reply box.
async function threadPanel(taskId) {
  const el = h('div', { class: 'chat-thread-in' });
  const list = h('div', { class: 'chat-list' });
  const head = h('div', { class: 'chat-thread-head' });
  let shown = '', lastRead = null, data = null, sessions = [];
  const draw = () => {
    const t = data.task;
    const where = t.parent_id ? chat.data.channels.find(c => c.id === t.parent_id)?.name || 'channel' : t.kind === 'channel' ? null : 'inbox';
    const latest = sessions.reduce((a, s) => !a || s.id > a.id ? s : a, null);
    head.replaceChildren(
      h('div', { class: 'chat-thread-top' }, h('strong', {}, 'Thread'), where ? h('span', { class: 'muted small' }, '# ' + where) : null,
        h('button', { class: 'ghost small', title: 'Close (Esc)', onclick: () => { location.hash = chatHashOf(chat.cur, 0); } }, '✕')),
      h('div', { class: 'chat-thread-name' }, `#${t.id} ${t.title}`),
      h('div', { class: 'chat-thread-meta' }, statusBadge(t.status), kindBadge(t.kind),
        h('button', { class: 'ghost small', onclick: async () => { await api('PUT', `/api/tasks/${t.id}/follow`, { followed: !data.followed }); reload(true); refreshChat(); } }, data.followed ? 'Unfollow' : 'Follow'),
        h('button', { class: 'ghost small', title: '⌥⇧U', onclick: () => toggleMute() }, data.notify === 'muted' ? 'Unmute' : 'Mute'),
        h('button', { class: 'ghost small', title: '⌥⇧M', onclick: () => moveToChannelDialog() }, 'Move…'),
        h('a', { class: 'small', href: `/#/task/${t.id}`, target: 'assistant-board', title: 'The task in the board app' }, 'Open task ↗'),
        latest ? h('button', { class: 'ghost small', title: `Open session #${latest.id} in the terminal`, onclick: () => openTerminal(latest) }, 'Terminal') : null));
  };
  const reload = async force => {
    const [th, ss] = await Promise.all([api('GET', `/api/threads/${taskId}`), force || !data ? api('GET', `/api/sessions?task_id=${taskId}`) : sessions]);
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
    send: async body => {
      const res = await api('POST', `/api/tasks/${taskId}/messages`, { body });
      if (res.answered_id) toast(res.queued ? 'Answer queued: the session is still working' : 'Answer sent: the session continues');
      else routedToast(res);
      await reload(true);
    },
    editLast: () => editLastIn(list),
  });
  await reload();
  el.append(head, list, box.el, hintEl);
  return { id: taskId, el, reload, toEnd: () => { list.scrollTop = list.scrollHeight; }, notify: () => data.notify, focus: () => box.input.focus() };
}

// ---------- routing and refresh ----------

async function refreshChat() {
  try {
    const [lists, threads] = await Promise.all([api('GET', '/api/channels'), api('GET', '/api/threads')]);
    chat.data = { channels: lists.channels, inbox: lists.inbox, threads };
  } catch (_) { return; /* server restarting */ }
  drawSidebar();
  drawBadge();
  announceHard();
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
  const main = document.getElementById('chat-main');
  const key = r.view + ':' + r.id;
  const threadChanged = r.thread !== chat.cur.thread;
  chat.cur = r;
  drawSidebar();
  try {
    if (key !== chat.pageKey) {
      chat.pageKey = key;
      chat.page = null;
      const page = await (r.view === 'unreads' ? unreadsPage() : r.view === 'threads' ? threadsPage() : r.view === 'search' ? searchPage(r.q) : channelPage(r.id));
      if (seq !== chat.seq) return;
      chat.page = page;
      main.replaceChildren(page.el);
      page.toEnd?.();
      if (!r.thread) page.focus?.();
    } else if (r.view === 'threads') chat.page?.reload(true);
    else if (r.view === 'search' && chat.page?.query() !== r.q) chat.page.set(r.q); // back or forward to another query
    if (r.msg) chat.page?.show?.(r.msg);
    const side = document.getElementById('chat-thread');
    if (!r.thread) {
      chat.panel = null;
      side.replaceChildren();
      side.classList.add('hidden');
    } else if (threadChanged || !chat.panel) {
      chat.panelHidden = false;
      const panel = await threadPanel(r.thread);
      if (seq !== chat.seq) return;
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
      : [e.channel ? '# ' + e.name : e.name, countBadge(e.hard), e.done ? h('span', { class: 'small task-search-note' }, ' · done') : null,
        e.unread && !e.hard ? h('span', { class: 'small task-search-note' }, ' · new') : null],
    help: 'Type to filter (bf finds budget-forecast), ↑/↓ to choose, Enter opens it, Esc closes. ⌘G searches messages.',
    filter: e => e.name, match: q => switcherMatches(items, q),
    onPick: e => { location.hash = e.view === 'thread' ? threadHash(e.id, e.parent_id) : chatHashOf(e, 0); },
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
  if (chat.panel) [id, now] = [chat.panel.id, chat.panel.notify()];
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
      id = (await api('POST', '/api/channels', { name: name.value, topic: topic.value })).id;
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
    ...chat.data.channels.filter(c => c.id !== t.parent_id).map(c => ({ id: c.id, name: c.name }))];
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
  document.addEventListener('keydown', onShortcut);
  showHints(flag('ui.hints'));
  window.addEventListener('hashchange', chatRoute);
  // Coming back to the window marks the channel in view read, as Slack does.
  window.addEventListener('focus', () => chat.page?.reload());
  if ('serviceWorker' in navigator) navigator.serviceWorker.register('/channels-sw.js', { scope: '/channels' }).catch(() => {});
  await refreshChat();
  await chatRoute();
  setInterval(async () => {
    await refreshChat();
    // A failed poll (the server restarting) just waits for the next one.
    chat.page?.reload().catch(() => {});
    chat.panel?.reload().catch(() => {});
  }, 3000);
})();
