'use strict';

// ---------- helpers ----------

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k === 'value') el.value = v;
    else if (k === 'checked' || k === 'disabled' || k === 'selected') el[k] = !!v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

// A greyed key hint next to a control, e.g. hint('g b') or hint('⌘↵'); keys are space-separated.
function hint(keys) {
  return h('span', { class: 'kbd-hint' }, keys.split(' ').map(k => h('kbd', {}, k)));
}

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  if (res.status === 204 || res.status === 202) return null;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const msg = (data && data.error) || res.statusText;
    toast(msg);
    throw new Error(msg);
  }
  return data;
}

// openTerminal opens a session's tmux session in a terminal window; if the
// terminal app could not, its command goes to the clipboard to run by hand.
async function openTerminal(s) {
  const out = await api('POST', `/api/sessions/${s.id}/terminal`);
  if (out.opened) return toast('Opened in the terminal');
  await navigator.clipboard.writeText(out.command).catch(() => {});
  toast(`Could not open the terminal (${out.error}); copied: ${out.command}`);
}

function toast(msg) {
  const el = h('div', { class: 'toast' }, msg);
  document.body.append(el);
  setTimeout(() => el.remove(), 3000);
}

function ago(ts) {
  if (!ts) return '';
  const s = Math.round((Date.now() - new Date(ts)) / 1000);
  if (Math.abs(s) < 60) return 'just now';
  const a = Math.abs(s);
  const txt = a < 3600 ? Math.floor(a / 60) + 'm' : a < 86400 ? Math.floor(a / 3600) + 'h' : Math.floor(a / 86400) + 'd';
  return s < 0 ? 'in ' + txt : txt + ' ago';
}

function fmtTime(ts) {
  return ts ? new Date(ts).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' }) : '';
}

// fmtDuration shows milliseconds as 42s, 12m 5s or 1h 3m.
function fmtDuration(ms) {
  const s = Math.round(ms / 1000);
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm ' + (s % 60) + 's';
  return Math.floor(s / 3600) + 'h ' + Math.floor(s % 3600 / 60) + 'm';
}

// <input type="datetime-local"> works in local time without a zone.
function toLocalInput(ts) {
  if (!ts) return '';
  const d = new Date(ts);
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset());
  return d.toISOString().slice(0, 16);
}

function fromLocalInput(v) {
  return v ? new Date(v).toISOString() : null;
}

function select(options, value, attrs) {
  return h('select', attrs, options.map(([v, label]) => h('option', { value: v, selected: String(v) === String(value) }, label)));
}

function modeOptions(includeDefault) {
  const labels = {
    bypassPermissions: 'Autopilot (bypass permissions)',
    acceptEdits: 'Accept edits',
    plan: 'Plan only (read-only)',
    default: 'Default (unapproved tools denied)',
  };
  const opts = state.meta.modes.map(m => [m, labels[m] || m]);
  return includeDefault ? [['', `App default (${state.meta.default_mode})`], ...opts] : opts;
}

// Where the task goes when an agent turn finishes successfully; '' keeps it in place.
// Free-text input with suggestions; empty means the CLI's default model.
function modelInput(value) {
  const list = h('datalist', { id: 'models-' + Math.random().toString(36).slice(2) }, state.meta.models.map(m => h('option', { value: m })));
  return [h('input', { value: value || '', placeholder: 'Model — CLI default', list: list.id }), list];
}

// Which CLI runs the session. Switching it swaps the model suggestions and
// clears a model picked for the other CLI.
const agentLabels = { claude: 'Claude Code', gemini: 'Gemini CLI' };
function agentSelect(value, model, list) {
  const agents = state.meta.agents || [{ name: 'claude', models: state.meta.models }];
  const sel = select(agents.map(a => [a.name, agentLabels[a.name] || a.name]), value || state.meta.default_agent || 'claude');
  const fill = () => list.replaceChildren(...(agents.find(a => a.name === sel.value)?.models || []).map(m => h('option', { value: m })));
  sel.addEventListener('change', () => { model.value = ''; fill(); });
  fill();
  return sel;
}

// Working directory picked from the list in Settings; '' falls back to defaultLabel's directory.
// A value no longer in the list stays selectable so it isn't lost silently.
function workdirSelect(value, defaultLabel, attrs) {
  const dirs = state.workdirs.includes(value) || !value ? state.workdirs : [...state.workdirs, value];
  return select([['', defaultLabel], ...dirs.map(d => [d, d])], value || '', attrs);
}

// workdirSelect for a project, task or rule x: its workdir here, or '' for
// the shared default it was created with (on any computer), if it has one.
function localWorkdirSelect(x, defaultLabel, attrs) {
  const shared = x.workdir_default || '';
  const label = shared ? `Shared default (${shared})` : defaultLabel;
  return workdirSelect(x.workdir === shared ? '' : x.workdir, label, attrs);
}

function remember(key, value) {
  try { localStorage.setItem(key, value); } catch (_) { /* storage unavailable */ }
}

function recall(key) {
  try { return localStorage.getItem(key) || ''; } catch (_) { return ''; }
}

// A flag kept across redraws and reloads; an unset flag leaves no key behind.
function flag(key) {
  return recall(key) === '1';
}

function setFlag(key, on) {
  try {
    if (on) localStorage.setItem(key, '1');
    else localStorage.removeItem(key);
  } catch (_) { /* storage unavailable */ }
}

// A session collapsed to its head stays collapsed across redraws and reloads.
const sessionCollapsed = id => flag(`session.collapsed.${id}`);
const setSessionCollapsed = (id, on) => setFlag(`session.collapsed.${id}`, on);

// So does a turn's prompt or reply folded to one line, by the id of the prompt; part is 'prompt' or 'reply'.
const foldCollapsed = (part, id) => flag(`${part}.collapsed.${id}`);
const setFoldCollapsed = (part, id, on) => setFlag(`${part}.collapsed.${id}`, on);

function trunc(s, n) {
  s = (s || '').replace(/\s+/g, ' ').trim();
  return s.length > n ? s.slice(0, n) + '…' : s;
}

// What a folded prompt or reply shows of its text: its last n non-blank lines, lightly unmarked
// (no heading hashes, emphasis or backticks), so a long conversation reads from where each part ended.
function tailLines(s, n = 3) {
  return (s || '').split('\n')
    .map(l => l.replace(/^\s*#+\s+/, '').replace(/\*\*|__|`/g, '').trimEnd())
    .filter(l => l.trim())
    .slice(-n).join('\n');
}

// The one line a folded reply shows: its tool calls and, once the turn finished, when.
function replyLine(tools, end) {
  return ['Reply', tools ? (tools === 1 ? '1 tool call' : `${tools} tool calls`) : '', end ? '✓ ' + end : '']
    .filter(Boolean).join(' · ');
}

// ---------- state & routing ----------

// projectId: the project whose tasks the board, list and archive show; remembered across reloads.
const state = { meta: null, board: null, boardPick: 0, workdirs: [], skills: [], timers: [], projectId: Number(recall('project')) || 0 };
const view = document.getElementById('view');

function every(ms, fn) {
  state.timers.push(setInterval(fn, ms));
}

function route() {
  state.timers.forEach(clearInterval);
  state.timers = [];
  closeTaskDialog();
  const parts = (location.hash.replace(/^#\/?/, '') || 'board').split('/');
  document.querySelectorAll('[data-nav]').forEach(a => a.classList.toggle('active', a.dataset.nav === parts[0]));
  view.replaceChildren();
  const r = {
    board: renderBoard,
    task: () => renderTaskLink(Number(parts[1]), Number(parts[3]) || 0),
    sessions: renderSessions,
    session: () => renderSession(Number(parts[1])),
    archive: renderArchive,
    memory: () => parts[1] ? renderMemory(Number(parts[1])) : renderMemories(),
    settings: renderSettings,
    bots: () => renderBots(),
    review: () => renderReview(Number(parts[1])),
  }[parts[0]] || renderBoard;
  r().catch(err => view.replaceChildren(h('div', { class: 'panel' }, 'Error: ' + err.message)));
}

async function loadBoard() {
  state.board = await api('GET', '/api/board' + (state.projectId ? `?project_id=${state.projectId}` : ''));
  state.projectId = state.board.project_id; // the server falls back to the first project
  if (state.meta && state.board.kinds) state.meta.kinds = state.board.kinds; // added or deleted since, here or on another computer
  drawProjectSelect();
  return state.board;
}

function drawProjectSelect() {
  const sel = document.getElementById('project-select');
  const ps = state.board.projects;
  const same = sel.options.length === ps.length && ps.every((p, i) => sel.options[i].value === String(p.id) && sel.options[i].text === p.name);
  if (!same) sel.replaceChildren(...ps.map(p => h('option', { value: p.id }, p.name)));
  sel.value = state.projectId;
}

function switchProject(id) {
  state.projectId = id;
  remember('project', id);
  // Pages showing one session or memory stay on it; the others redraw for the project.
  if (!/^#\/(session|sessions|memory|settings)\b/.test(location.hash)) route();
  else loadBoard();
}

function projectName(id) {
  const p = state.board && state.board.projects.find(p => p.id === id);
  return p ? p.name : '?';
}

// Where a task's agents run when no directory is picked: the task's own, else its channel's (on the task's page:
// default_folder), else its project's, else the app's.
function taskWorkdir(t) {
  const p = state.board && state.board.projects.find(p => p.id === t.project_id);
  return t.workdir || (t.default_folder?.from === 'channel' && t.default_folder.dir) || (p && p.workdir) || state.meta.workdir;
}

function statusName(t) {
  return statusText[t.status] || t.status || '?';
}

function fieldLinks(task) {
  return state.board.fields
    .filter(f => task.fields[f.key])
    .map(f => f.type === 'url'
      ? h('a', { class: 'badge', href: task.fields[f.key], target: '_blank', rel: 'noopener', onclick: e => e.stopPropagation() }, f.label)
      : h('span', { class: 'badge', title: f.label }, task.fields[f.key]));
}

// slackLabel names a Slack connection: #channel, and 🧵 for one thread of it.
const slackLabel = c => '#' + c.channel_name + (c.scope === 'thread' ? ' 🧵' : '');

// The task's Slack connections, a badge each linking to its channel or thread; red while its sync fails.
function slackBadge(t) {
  if (!t.slack || !t.slack.length) return null;
  return t.slack.map(c => h('a', {
    class: 'badge slack' + (c.error ? ' failed' : ''), href: c.url, target: '_blank', rel: 'noopener',
    title: c.error ? `Slack: ${c.error}` : c.scope === 'thread' ? 'Connected to this Slack thread' : 'Connected to this Slack channel',
    onclick: e => e.stopPropagation(),
  }, slackLabel(c)));
}

// Kinds with a colour of their own in style.css; any other gets one from
// kindPalette by its name's hash, so it's the same everywhere.
const styledKinds = ['coding', 'research', 'discussion', 'reminder'];
const kindPalette = ['#0f8b8d', '#d1495b', '#5c7cfa', '#e67700', '#2b8a3e', '#ae3ec9', '#1c7ed6', '#a0522d'];

function kindColor(kind) {
  let hash = 0;
  for (const c of kind) hash = (hash * 31 + c.codePointAt(0)) >>> 0;
  return kindPalette[hash % kindPalette.length];
}

function kindBadge(kind) {
  if (!kind || kind === 'task') return null;
  const attrs = { class: 'badge kind-' + kind };
  if (!styledKinds.includes(kind)) attrs.style = 'color:' + kindColor(kind);
  return h('span', attrs, kind);
}

function dueBadge(t) {
  if (!t.due_at) return null;
  const overdue = new Date(t.due_at) <= Date.now();
  return h('span', { class: 'badge due' + (overdue ? ' overdue' : ''), title: 'Due ' + fmtTime(t.due_at) }, '⏰ ' + ago(t.due_at));
}

function watchedBadge(t) {
  return t.watched ? h('span', { class: 'badge watched', title: 'Watched — listed in ⌥J, counted in the project picker (⌥K)' }, '👁') : null;
}

function buildsOnBadge(t) {
  if (!t.context_from.length) return null;
  const ids = t.context_from.map(i => '#' + i).join(' ');
  return h('span', { class: 'badge', title: `Builds on ${ids}: their agents' results go into this task's agent context` }, '↳ ' + ids);
}

// Sessions whose agent waits for an answer, a permission or a plan approval.
function needsInputBadge(n, reason) {
  return n ? h('span', { class: 'badge needs-input', title: reason || 'An agent waits for your input' }, n > 1 ? `✋ ${n} need you` : '✋ needs you') : null;
}

function runningBadge(n) {
  return n ? h('span', { class: 'badge running' }, h('span', { class: 'pulse' }), n > 1 ? `${n} agents` : 'agent') : null;
}

// How a task's latest agent turn ended, shown until the user dismisses the
// session, acts on the task (Ready, Approve, a status) or a new turn starts.
const outcomes = {
  finished: ['◐ turn finished', 'The agent finished its turn: look at what it did'],
  done: ['✓ done', 'The agent finished and the task is for review or done'],
  failed: ['✕ failed', 'The agent\'s turn failed'],
  cancelled: ['■ cancelled', 'The agent\'s turn was stopped'],
};

function outcomeBadge(taskId, st) {
  const o = st && outcomes[st.status];
  if (!o) return null;
  return h('a', {
    class: 'badge outcome-' + st.status, href: sessionHref({ task_id: taskId, id: st.session_id }),
    title: (st.reason ? `${o[1]}: ${st.reason}` : o[1]) + ' — open the session',
    onclick: e => { e.preventDefault(); e.stopPropagation(); openTaskDialog(taskId, st.session_id); },
  }, o[0]);
}

// A task's whole agent status, for its dialog.
function agentStatusEl(taskId, st) {
  if (!st) return null;
  if (st.status === 'running') return runningBadge(1);
  if (st.status === 'needs_you') return needsInputBadge(1, 'The agent ' + st.reason);
  return outcomeBadge(taskId, st);
}

// Short countdown: 45m, 2h10m, 3d5h.
function untilShort(ts) {
  const m = Math.max(0, Math.floor((new Date(ts) - Date.now()) / 60000));
  if (m < 60) return m + 'm';
  if (m < 1440) return Math.floor(m / 60) + 'h' + (m % 60) + 'm';
  return Math.floor(m / 1440) + 'd' + Math.floor((m % 1440) / 60) + 'h';
}

// Usage left in the 5h and 7d windows, as last reported by a session's turns:
// "5h 72% (2h10m) · 7d 83% (3d5h)". A window that is unknown or has reset since is "?".
function limitsEl(lim) {
  const part = (label, w) => {
    if (!w || new Date(w.resets_at) <= Date.now()) return h('span', {}, label + ' ?');
    const left = Math.max(0, 100 - w.used_percent);
    const cls = left <= 5 ? 'danger' : left <= 20 ? 'warn' : null;
    return h('span', { class: cls, title: 'Resets ' + fmtTime(w.resets_at) },
      `${label} ${Math.round(left)}% (${untilShort(w.resets_at)})`);
  };
  return h('span', { class: 'limits small muted', title: 'Claude usage left in the 5-hour and weekly windows' },
    part('5h', lim && lim.five_hour), ' · ', part('7d', lim && lim.seven_day));
}

// How full an agent's context is: tokens in it and, once its model's window is known, the share used.
function contextEl(tokens, window) {
  if (!tokens) return null;
  const k = n => n >= 1e6 ? (n / 1e6).toFixed(1).replace(/\.0$/, '') + 'M' : Math.round(n / 1000) + 'k';
  if (!window) return h('span', { class: 'context small muted', title: 'Tokens in the agent\'s context' }, `ctx ${k(tokens)}`);
  const pct = Math.min(100, Math.round(tokens / window * 100));
  const cls = pct >= 90 ? 'danger' : pct >= 70 ? 'warn' : null;
  return h('span', { class: 'context small muted', title: `Context: ${tokens.toLocaleString()} of ${window.toLocaleString()} tokens` },
    'ctx ', h('span', { class: 'meter' }, h('span', { class: cls, style: `width:${pct}%` })), h('span', { class: cls }, `${pct}%`),
    h('span', {}, ` ${k(tokens)}/${k(window)}`));
}

// ---------- board ----------

// A task's status, as the list's groups and the task's dialog name it.
const statusText = { needs_you: 'Needs you', review: 'For review', running: 'Running', backlog: 'Backlog', done: 'Done' };
const statusOrder = ['needs_you', 'review', 'running', 'backlog', 'done'];

// Whether a group of the list is folded: as the user left it, else Done and
// a backlog of more than 20 tasks are.
function groupFolded(status, n) {
  const saved = recall('group.folded.' + status);
  if (saved) return saved === '1';
  return status === 'done' || (status === 'backlog' && n > 20);
}

// The board is the project's tasks as a list grouped by status: Needs you,
// For review, Running, Backlog (in its own order, with ↑ ↓ and Ready),
// Done. The server sends them in that order. A filter box above them finds a
// task by #id or title (boardFilter); the polls keep it and what it chose.
async function renderBoard() {
  const b = await loadBoard();
  let bar = view.querySelector('.board-filter'), list = view.querySelector('.status-list');
  if (!bar || !list) {
    state.boardPick = 0;
    bar = boardFilterBar();
    list = h('div', { class: 'status-list' });
    view.replaceChildren(bar, list);
  }
  drawBoardList(b, list);
  every(5000, () => renderBoardInPlace());
}

// The board's tasks of each status (order) that the filter query q keeps, as [status, tasks] pairs:
// with no query every status and its tasks; with one (pickerMatches on "#id title", best matches first)
// only the statuses with a match.
function boardFilter(tasks, order, q) {
  const kept = pickerMatches(tasks, t => `#${t.id} ${t.title}`, q);
  const groups = order.map(st => [st, kept.filter(t => t.status === st)]);
  return q.trim() ? groups.filter(([, ts]) => ts.length) : groups;
}

// The task chosen among the shown ones (ids in board order): pick if still shown, else the first;
// by moves it that many rows, round the ends. 0 when none is shown.
function boardChoice(ids, pick, by) {
  if (!ids.length) return 0;
  const i = Math.max(0, ids.indexOf(pick));
  return ids[(i + (by || 0) + ids.length) % ids.length];
}

// The task whose id q names exactly ("53" or "#53"), chosen first while it shows; else 0.
function boardExact(tasks, q) {
  const m = /^#?(\d+)$/.exec(q.trim());
  return m && tasks.some(t => t.id === Number(m[1])) ? Number(m[1]) : 0;
}

// Back from a task opened through the filter: the box takes the keys again, its text selected, so
// ↑/↓ and Enter go on in the same matches and typing starts a new search.
function refocusBoardFilter() {
  const input = boardFilterInput();
  if (!input || !input.value) return;
  input.focus();
  input.select();
}

function boardFilterInput() {
  return view.querySelector('.board-filter input');
}

// Draws the groups into list; while filtering, every group with a match is open and the chosen task is marked.
function drawBoardList(b, list) {
  const q = boardFilterInput()?.value || '';
  const groups = boardFilter(b.tasks, b.statuses || statusOrder, q);
  if (!q.trim()) { list.replaceChildren(...groups.map(([st, ts]) => statusGroup(b, st, ts))); return; }
  const ids = groups.flatMap(([, ts]) => ts.map(t => t.id));
  state.boardPick = boardChoice(ids, state.boardPick);
  list.replaceChildren(...(groups.length ? groups.map(([st, ts]) => statusGroup(b, st, ts, true))
    : [h('p', { class: 'muted empty' }, 'No task matches')]));
  const row = list.querySelector(`.task-row[data-id="${state.boardPick}"]`);
  if (row) { row.classList.add('picked'); row.scrollIntoView({ block: 'nearest' }); }
}

// The filter box: typing narrows the board, ↑/↓ choose, Enter opens the chosen task, Esc clears it.
function boardFilterBar() {
  const redraw = () => state.board && drawBoardList(state.board, view.querySelector('.status-list'));
  const input = h('input', {
    type: 'text', placeholder: 'Find a task: type its title or #id, Enter opens it', autocomplete: 'off', spellcheck: 'false',
    oninput: () => { state.boardPick = boardExact(state.board?.tasks || [], input.value); redraw(); },
    onkeydown: e => {
      const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
      if (by && input.value.trim()) {
        e.preventDefault();
        const ids = [...view.querySelectorAll('.status-list .task-row')].map(r => Number(r.dataset.id));
        state.boardPick = boardChoice(ids, state.boardPick, by);
        redraw();
      } else if (e.key === 'Enter' && !e.isComposing) {
        e.preventDefault();
        if (input.value.trim() && state.boardPick) openTaskDialog(state.boardPick);
      } else if (e.key === 'Escape') {
        if (input.value) { e.preventDefault(); input.value = ''; redraw(); }
      }
    },
  });
  return h('div', { class: 'board-filter' }, input, hint('/'));
}

// A letter, digit or # typed on the board outside a text field starts a new filter with it.
function typeIntoBoardFilter(e) {
  const input = boardFilterInput();
  if (!input || e.key.length !== 1 || !/[\p{L}\p{N}#]/u.test(e.key) || document.querySelector('dialog[open]')) return false;
  input.focus();
  input.value = e.key;
  input.dispatchEvent(new Event('input'));
  return true;
}

// filtering: the board shows only the filter's matches, every group open and without the add box.
function statusGroup(b, status, tasks, filtering) {
  const folded = !filtering && groupFolded(status, tasks.length);
  const head = h('button', {
    class: 'ghost group-head', 'aria-expanded': String(!folded),
    onclick: () => { remember('group.folded.' + status, folded ? '0' : '1'); renderBoardInPlace(); },
  }, h('span', { class: 'chevron' }, folded ? '▸' : '▾'), h('span', { class: 'status-dot status-' + status }), statusText[status] || status,
    h('span', { class: 'count' }, tasks.length));
  // The backlog's own order: the stored backlog only (a backlog task a session runs on shows as running).
  const backlog = tasks.filter(t => t.stored_status === 'backlog');
  const add = status === 'backlog' && !filtering ? h('div', { class: 'task-add' }, h('input', {
    placeholder: '+ Add task to the backlog', onkeydown: async e => {
      if (e.key !== 'Enter' || !e.target.value.trim()) return;
      const title = e.target.value.trim();
      e.target.value = '';
      await api('POST', '/api/tasks', { title, project_id: state.projectId });
      renderBoardInPlace();
    },
  })) : null;
  return h('section', { class: 'status-group group-' + status },
    head,
    folded ? null : h('div', { class: 'group-rows' }, add, tasks.map(t => taskRow(t, b, backlog)),
      tasks.length || add ? null : h('p', { class: 'muted small empty' }, 'None')));
}

async function renderBoardInPlace() {
  const scroll = window.scrollY;
  const active = document.activeElement;
  const adding = active && active.closest('.task-add');
  if (adding && active.value) return; // don't clobber typing
  state.timers.forEach(clearInterval);
  state.timers = [];
  await renderBoard();
  window.scrollTo(0, scroll);
  // The re-render replaces the input; keep the cursor in it.
  const input = adding && view.querySelector('.task-add input');
  if (input) input.focus();
}

// Under a task whose agent runs: how full its context is and the usage left.
function runningMeta(ctx, lim) {
  const parts = [ctx && contextEl(ctx.tokens, ctx.window), lim && limitsEl(lim)].filter(Boolean);
  return parts.length ? h('div', { class: 'card-meta' }, ...parts) : null;
}

// The phase of a task's workflow under way, e.g. "Review 3/6", and, while it
// waits for the user, why.
function phaseBadge(wf) {
  if (!wf) return null;
  const needs = wf.status === 'needs_you';
  return h('span', {
    class: 'badge workflow' + (needs ? ' needs-input' : ''),
    title: `Workflow ${wf.name}: phase ${wf.phase + 1} of ${wf.phases}` + (wf.reason ? ' — ' + wf.reason : ''),
  }, `⛓ ${wf.phase_name || 'phase'} ${wf.phase + 1}/${wf.phases}`);
}

// Ready starts the task's workflow; an error (a run under way, another computer's) shows and the task stays.
async function readyTask(id) {
  await api('POST', `/api/tasks/${id}/ready`, {});
  toast('Ready: its workflow started');
}

async function approveTask(id) {
  await api('POST', `/api/tasks/${id}/approve`);
  toast('Approved: done');
}

// One task of the list: its number and title, kind, workflow phase and why it needs you, due time, agents; and what
// its status lets you do: Ready and ↑ ↓ in the backlog, Approve for review, Open when it needs you.
function taskRow(t, b, backlog) {
  const wf = (b.workflows || {})[t.id];
  const act = fn => async e => { e.stopPropagation(); try { await fn(); } finally { renderBoardInPlace(); } };
  const i = backlog.findIndex(x => x.id === t.id);
  const move = d => act(() => api('POST', `/api/tasks/${t.id}/move`, { index: i + d }));
  const actions = t.stored_status === 'backlog' && t.status === 'backlog' ? [
    h('button', { class: 'ghost small', title: 'Up', disabled: i <= 0, onclick: move(-1) }, '↑'),
    h('button', { class: 'ghost small', title: 'Down', disabled: i < 0 || i === backlog.length - 1, onclick: move(1) }, '↓'),
    h('button', { class: 'small', title: 'Start its workflow', onclick: act(() => readyTask(t.id)) }, 'Ready'),
  ] : t.status === 'review' ? [h('button', { class: 'small', title: 'The work is done: close the task', onclick: act(() => approveTask(t.id)) }, 'Approve')]
    : t.status === 'needs_you' ? [h('button', { class: 'small', onclick: e => { e.stopPropagation(); openTaskDialog(t.id); } }, 'Open')]
      : [];
  const el = h('article', { class: 'task-row status-' + t.status, onclick: () => openTaskDialog(t.id) },
    h('div', { class: 'grow' },
      h('div', { class: 'card-title' }, h('span', { class: 'row-id' }, '#' + t.id), ' ', t.title),
      h('div', { class: 'card-meta' }, watchedBadge(t), kindBadge(t.kind), phaseBadge(wf), dueBadge(t), buildsOnBadge(t),
        needsInputBadge(b.needs_input[t.id]), runningBadge(b.running[t.id]), outcomeBadge(t.id, b.agent_status[t.id]), slackBadge(t), fieldLinks(t)),
      wf && wf.status === 'needs_you' && wf.reason ? h('div', { class: 'wf-reason needs small' }, wf.reason) : null,
      runningMeta(b.running_context[t.id], b.running_limits[t.id])),
    h('div', { class: 'row task-row-actions' }, actions));
  el.dataset.id = t.id;
  return el;
}

// ---------- archive ----------

async function renderArchive() {
  const b = await loadBoard();
  const tasks = await api('GET', `/api/archive?project_id=${b.project_id}`);
  const filter = h('input', { placeholder: 'Filter…', oninput: draw });
  const tbody = h('tbody');
  function draw() {
    const q = filter.value.toLowerCase();
    const rows = tasks.filter(t => !q || (t.title + ' ' + t.description).toLowerCase().includes(q));
    tbody.replaceChildren(...rows.map(t => h('tr', { class: 'clickable', onclick: () => openTaskDialog(t.id) },
      h('td', {}, h('div', {}, t.title), t.description ? h('div', { class: 'muted small' }, trunc(t.description, 120)) : null),
      h('td', {}, statusName(t)),
      h('td', {}, kindBadge(t.kind) || 'task'),
      h('td', {}, fieldLinks(t)),
      h('td', { class: 'muted small', title: fmtTime(t.archived_at) }, ago(t.archived_at)),
      h('td', {}, h('button', {
        class: 'ghost small', title: 'Back to the list, with its status',
        onclick: async e => {
          e.stopPropagation();
          await api('POST', `/api/tasks/${t.id}/unarchive`);
          tasks.splice(tasks.indexOf(t), 1);
          toast(`Restored: ${statusName(t)}`);
          draw();
        },
      }, 'Restore')))));
  }
  draw();
  view.replaceChildren(h('div', { class: 'panel' },
    h('div', { class: 'toolbar' }, h('h2', { class: 'grow', style: 'flex:1' }, 'Archive'), filter, hint('/')),
    tasks.length
      ? h('table', {}, h('thead', {}, h('tr', {}, ['Task', 'Status', 'Kind', 'Links', 'Archived', ''].map(x => h('th', {}, x)))), tbody)
      : h('p', { class: 'muted' }, 'Nothing archived yet.')));
  filter.focus();
}

// ---------- task link ----------

// A task's link (#/task/7, #/task/7/s/3) opens the board with the task in its dialog, the session
// (if any) scrolled to; the address goes back to the board so closing the dialog leaves it there.
async function renderTaskLink(id, focusSession) {
  history.replaceState(null, '', '#/board');
  document.querySelectorAll('[data-nav]').forEach(a => a.classList.toggle('active', a.dataset.nav === 'board'));
  await renderBoard();
  await openTaskDialog(id, focusSession);
}

// The task description, read as rendered markdown; Edit (or a double click) swaps in the textarea, which
// saves on change and goes back to the rendered view on Done. Expand reads it in a wide dialog. An empty
// description starts in the textarea.
function descriptionField(text, save) {
  const area = h('textarea', { rows: 10, class: 'mono', placeholder: 'Markdown', onchange: () => save(area.value) }, text);
  const view = h('div', { class: 'md desc-view', title: 'Double-click to edit', ondblclick: () => show(true, true) });
  const toggle = h('button', { class: 'ghost small', onclick: () => show(area.classList.contains('hidden'), true) });
  const expand = h('button', { class: 'ghost small', title: 'Read it in a wide dialog', onclick: () => {
    const dlg = document.getElementById('dialog');
    dlg.replaceChildren(h('div', { class: 'md desc-dialog' }, markdown(area.value)),
      h('div', { class: 'dialog-actions' }, h('button', { class: 'ghost', onclick: () => dlg.close() }, 'Close', hint('Esc'))));
    dlg.classList.add('wide');
    dlg.addEventListener('close', () => dlg.classList.remove('wide'), { once: true });
    dlg.showModal();
  } }, 'Expand');
  const show = (editing, focus) => {
    if (!editing) view.replaceChildren(...markdown(area.value));
    area.classList.toggle('hidden', !editing);
    view.classList.toggle('hidden', editing);
    expand.classList.toggle('hidden', !area.value.trim());
    toggle.textContent = editing ? 'Done' : 'Edit';
    if (editing && focus) area.focus();
  };
  show(!String(text || '').trim(), false);
  return [h('div', { class: 'row desc-bar' }, h('label', { class: 'grow' }, 'Description'), toggle, expand), view, area];
}

// ---------- task dialog: every page opens a task here, over itself ----------

// A click on a task link opens the task's dialog over the page on screen; ⌘/Ctrl-click still opens a new tab.
function openTaskLink(e) {
  const a = e.target.closest && e.target.closest('a[href^="#/task/"]');
  const to = a && taskHash(a.getAttribute('href'));
  if (!to || e.metaKey || e.ctrlKey || e.shiftKey || e.button) return;
  e.preventDefault();
  openTaskDialog(to.id, to.session);
}

const taskDialog = { el: null, timers: [], id: 0 };

async function openTaskDialog(id, focusSession) {
  closeTaskDialog();
  const dlg = taskDialog.el || (taskDialog.el = document.getElementById('task-dialog'));
  if (!dlg.dataset.wired) {
    dlg.dataset.wired = '1';
    dlg.addEventListener('close', () => {
      taskDialog.timers.forEach(clearInterval);
      taskDialog.timers = [];
      taskDialog.id = 0;
      dlg.replaceChildren();
      // The page under it shows what changed in the task.
      if (location.hash === '' || location.hash.startsWith('#/board')) { renderBoardInPlace(); refocusBoardFilter(); }
      else if (/^#\/archive\b/.test(location.hash)) route();
    });
    // A click on the backdrop, outside the dialog's box, closes it.
    dlg.addEventListener('click', e => {
      const r = dlg.getBoundingClientRect();
      if (e.target === dlg && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom)) dlg.close();
    });
    // The ↑ button in the bottom left corner shows once the task is scrolled down.
    dlg.addEventListener('scroll', () => {
      const top = dlg.querySelector('.to-top');
      if (top) top.hidden = dlg.scrollTop < 200;
    });
  }
  const page = await taskView(id, {
    every: (ms, fn) => taskDialog.timers.push(setInterval(fn, ms)),
    leave: () => dlg.close(),
    reload: () => openTaskDialog(id),
  });
  taskDialog.id = id;
  dlg.replaceChildren(
    h('div', { class: 'task-dialog-bar' },
      h('span', { class: 'task-id', title: 'The task\'s id, as text refers to it' }, '#' + id),
      page.title,
      page.done,
      page.watch,
      h('button', { class: 'ghost small', title: 'Close (Esc)', onclick: () => dlg.close() }, '✕')),
    page.el,
    h('div', { class: 'to-top-dock' },
      h('button', { class: 'to-top', hidden: true, title: 'Back to the top of the task', onclick: () => dlg.scrollTo({ top: 0, behavior: 'smooth' }) }, '↑')));
  if (!dlg.open) dlg.showModal();
  // A task opened over another one starts at its top, not where the last one was scrolled to; focus then
  // scrolls to the session it opens at, and a task without one stays at the top with its new session's prompt.
  dlg.scrollTop = 0;
  page.focus(focusSession);
  dlg.querySelector('.to-top').hidden = dlg.scrollTop < 200;
}

function closeTaskDialog() {
  if (taskDialog.el && taskDialog.el.open) taskDialog.el.close();
}

// The task's editor and its sessions, for the task dialog.
// `every` polls for as long as the host shows it, `leave` runs once the task is
// archived or deleted, and `reload` redraws it after a restore.
async function taskView(id, { every, leave, reload }) {
  await loadBoard();
  const data = await api('GET', `/api/tasks/${id}`);
  const t = data.task;
  // A task opened from another project (a notification, ⌥J) brings its project into focus.
  if (t.project_id !== state.projectId) {
    state.projectId = t.project_id;
    remember('project', t.project_id);
    await loadBoard();
  }
  t.default_folder = data.default_folder;
  const save = patch => api('PATCH', `/api/tasks/${id}`, patch).then(nt => Object.assign(t, nt));

  // --- side panel ---
  const side = h('div', { class: 'task-side' });
  const sessionPanel = newSessionPanel(t, s => addSession(s));
  const buildsOn = buildsOnEditor(t, data.builds_on, data.used_by, async ids => {
    const refs = await save({ context_from: ids }).then(() => api('GET', `/api/tasks/${id}`)).then(d => d.builds_on);
    sessionPanel.drawContextLabel();
    return refs;
  });
  const slack = slackEditor(t, data.sessions);
  // A change of the memories shows in the context label and the sessions' Update memory.
  const memoriesChanged = d => {
    t.memories = d.task.memories;
    sessionPanel.drawContextLabel();
    components.forEach(c => c.drawHead());
    return d.memories;
  };
  const memories = memoryEditor(t, data.memories, {
    setIds: ids => save({ memories: ids }).then(() => api('GET', `/api/tasks/${id}`)).then(memoriesChanged),
    reload: () => api('GET', `/api/tasks/${id}`).then(memoriesChanged),
  });
  const fields = state.board.fields.map(f => {
    const input = h('input', { value: t.fields[f.key] || '', placeholder: f.type === 'url' ? 'https://…' : '' });
    const open = h('a', { class: 'btn ghost small', target: '_blank', rel: 'noopener', href: t.fields[f.key] || '#' }, '↗');
    open.classList.toggle('hidden', f.type !== 'url' || !t.fields[f.key]);
    input.addEventListener('change', async () => {
      await save({ fields: { [f.key]: input.value } });
      open.href = input.value;
      open.classList.toggle('hidden', f.type !== 'url' || !input.value.trim());
    });
    return [h('label', {}, f.label), h('div', { class: 'field-row' }, input, open)];
  });

  const due = h('input', { type: 'datetime-local', value: toLocalInput(t.due_at), onchange: () => save({ due_at: fromLocalInput(due.value) }) });
  const clearDue = h('button', { class: 'ghost small', title: 'No due time', onclick: async () => { due.value = ''; await save({ due_at: null }); } }, '✕');

  // The title heads the dialog's top bar, left of the watch eye.
  const title = h('input', { class: 'title-input', value: t.title, onchange: e => save({ title: e.target.value }) });

  // Watching a task counts it in the ⌥K picker until it is done; ⌥W clicks this icon. The dialog puts
  // it in its top bar, beside close.
  const watch = h('button', {
    class: 'ghost small watch-toggle', onclick: async () => { await save({ watched: !t.watched }); drawWatch(); },
  }, '👁');
  const drawWatch = () => {
    watch.title = t.watched ? 'Watched — click to stop watching (⌥W)' : 'Watch: list this task in ⌥J and count it in the project picker (⌥K) until it is done (⌥W)';
    watch.setAttribute('aria-pressed', String(!!t.watched));
    watch.classList.toggle('on', !!t.watched);
  };
  drawWatch();

  // The task's status and what it lets you do: Ready in the backlog, Approve for review; Done in the top
  // bar (⌥D) marks it done by hand, Back to backlog puts it back. Both stop a workflow under way.
  const setStatus = async status => {
    await api('POST', `/api/tasks/${id}/status`, { status });
    await reloadStatus();
    workflow.reload();
  };
  const statusEl = h('div', { class: 'row task-status' });
  const drawTaskStatus = () => {
    const backlog = t.stored_status === 'backlog' && !t.archived_at;
    statusEl.replaceChildren(...[
      h('span', { class: 'badge status-badge status-' + t.status, title: t.status !== t.stored_status ? 'A session runs on it; it stays in the backlog' : null },
        statusText[t.status] || t.status),
      h('span', { class: 'grow' }),
      backlog ? h('button', { class: 'small', title: 'Start its workflow', onclick: async () => { await readyTask(id); await reloadStatus(); workflow.reload(); } }, 'Ready') : null,
      t.stored_status === 'review' ? h('button', { class: 'small', title: 'The work is done: close the task', onclick: async () => { await approveTask(id); await reloadStatus(); } }, 'Approve') : null,
      t.stored_status !== 'backlog' && !t.archived_at ? h('button', {
        class: 'ghost small', title: 'Back to the backlog; a workflow under way stops',
        onclick: () => { if (!inWorkflow() || confirm('Stop its workflow and put the task back in the backlog?')) setStatus('backlog'); },
      }, 'Back to backlog') : null].filter(Boolean));
  };
  const inWorkflow = () => workflow.active();
  const done = h('button', {
    class: 'ghost small done-toggle', title: 'Mark the task done (⌥D); a workflow under way stops',
    onclick: async () => {
      if (inWorkflow() && !confirm('Stop its workflow and mark the task done?')) return;
      await setStatus('done');
      toast('Marked done');
    },
  }, '✓ Done', hint('⌥D'));
  const drawDone = () => done.classList.toggle('hidden', t.stored_status === 'done' || !!t.archived_at);
  drawDone();

  const archived = t.archived_at
    ? h('div', { class: 'row archived-note' }, h('span', { class: 'grow' }, 'Archived ' + ago(t.archived_at)),
      h('button', { class: 'small', onclick: async () => { await api('POST', `/api/tasks/${id}/unarchive`); reload(); } }, 'Restore'))
    : null;
  // The agent status, redrawn when a session's state or the task's status changes.
  const agentStatus = h('div', { class: 'card-meta agent-status' });
  const drawStatus = st => agentStatus.replaceChildren(...[agentStatusEl(id, st)].filter(Boolean));
  // Also catches a status set by the workflow or an agent's turn while the dialog is open.
  const reloadStatus = () => api('GET', `/api/tasks/${id}`).then(d => {
    Object.assign(t, { status: d.task.status, stored_status: d.task.stored_status, watched: d.task.watched });
    drawStatus(d.agent_status);
    drawWatch();
    drawDone();
    drawTaskStatus();
  });
  drawStatus(data.agent_status);
  side.append(h('div', { class: 'panel' },
    archived,
    statusEl,
    agentStatus,
    h('label', {}, 'Project'),
    select(state.board.projects.map(p => [p.id, p.name]), t.project_id, {
      onchange: async e => { await save({ project_id: Number(e.target.value) }); toast('Moved to ' + projectName(t.project_id)); },
    }),
    h('label', {}, 'Kind'),
    select(state.meta.kinds.map(k => [k, k]), t.kind, { onchange: e => save({ kind: e.target.value }) }),
    h('label', {}, 'Due — you get a notification at this time'),
    h('div', { class: 'field-row' }, due, clearDue),
    descriptionField(t.description, text => save({ description: text })),
    h('label', {}, 'Working directory for agents'),
    localWorkdirSelect(t, `${t.default_folder?.from === 'channel' ? 'Channel' : 'Project'} default (${taskWorkdir({ ...t, workdir: '' })})`, { onchange: e => save({ workdir: e.target.value }) }),
    fields,
    reviewButtons(t, data.reviews, every),
    memories.el,
    buildsOn.el,
    slack.el,
    h('div', { class: 'row', style: 'margin-top:14px' },
      h('span', { class: 'muted small grow' }, 'Created ' + fmtTime(t.created_at)),
      h('button', { class: 'ghost', title: 'Copy a link to this task, to paste wherever you refer to it', onclick: () => copyTaskLink(id) },
        'Copy link', hint('⌥C')),
      t.archived_at ? null : h('button', {
        class: 'ghost', title: 'Take it off the board; find it under Archive',
        onclick: async () => { await api('POST', `/api/tasks/${id}/archive`); leave(); },
      }, 'Archive'),
      h('button', {
        class: 'danger', onclick: async () => {
          if (!confirm('Delete this task and all its sessions?')) return;
          await api('DELETE', `/api/tasks/${id}`);
          leave();
        },
      }, 'Delete'))));

  // --- sessions ---
  const sessionsEl = h('div');
  const components = new Map();
  const addSession = s => {
    const c = sessionComponent(s, s.messages || [], t);
    components.set(s.id, c);
    sessionsEl.prepend(c.el); // newest first
  };
  data.sessions.forEach(addSession);

  const artifacts = artifactsPanel(id, data.artifacts);
  const sessionsTab = h('div', {}, sessionPanel.el, artifacts.el, sessionsEl,
    data.sessions.length ? null : h('p', { class: 'muted' }, 'No agent sessions yet.'));

  // --- tabs: the sessions in full, or the activity thread their agents and the user keep ---
  const activity = activityPanel(id, data.activity, { openSession: sid => focus(sid), onChange: () => drawTabs() });
  const tabSessions = h('button', { class: 'tab', onclick: () => showTab('sessions') }, 'Sessions');
  const tabActivity = h('button', { class: 'tab', onclick: () => showTab('activity') });
  const drawTabs = () => {
    const open = activity.openCount();
    tabActivity.replaceChildren('Activity', activity.count() ? h('span', { class: 'pill' }, activity.count()) : null,
      open ? h('span', { class: 'badge needs-input' }, open > 1 ? `✋ ${open} questions` : '✋ question') : null);
  };
  const showTab = name => {
    remember('task.tab', name);
    sessionsTab.classList.toggle('hidden', name !== 'sessions');
    activity.el.classList.toggle('hidden', name !== 'activity');
    tabSessions.classList.toggle('active', name === 'sessions');
    tabActivity.classList.toggle('active', name === 'activity');
  };
  drawTabs();
  // An open question shows first; otherwise the tab last looked at.
  showTab(activity.openCount() || recall('task.tab') === 'activity' ? 'activity' : 'sessions');
  // The workflow's pipeline heads the sessions and the thread; its changes redraw the task's status.
  const workflow = workflowPanel(id, data.workflow, { openSession: sid => focus(sid), changed: () => reloadStatus() });
  drawTaskStatus();
  const main = h('div', {}, workflow.el, h('div', { class: 'task-tabs' }, tabSessions, tabActivity), sessionsTab, activity.el);
  let sessionsState = JSON.stringify(data.sessions.map(s => [s.id, s.status, s.needs_input, s.seen]));
  every(5000, () => slack.reload());
  every(2000, async () => {
    components.forEach(c => c.drawLimits());
    activity.reload();
    workflow.reload();
    const list = await api('GET', `/api/sessions?task_id=${id}`);
    const now = JSON.stringify(list.map(s => [s.id, s.status, s.needs_input, s.seen]).reverse());
    if (now !== sessionsState) { sessionsState = now; reloadStatus(); }
    let finished = false; // a turn ended: a skill may have left an artifact
    for (const s of list) {
      const c = components.get(s.id);
      if (!c) {
        const full = await api('GET', `/api/sessions/${s.id}`);
        addSession(Object.assign(full.session, { messages: full.messages }));
      } else if (s.status === 'running' || s.status !== c.session.status || s.updated_at !== c.session.updated_at || summaryChanged(s, c.session)) {
        finished = finished || (c.session.status === 'running' && s.status !== 'running');
        const upd = await api('GET', `/api/sessions/${s.id}?after=${c.lastId()}`);
        c.update(upd.session, upd.messages);
      }
    }
    if (finished) artifacts.reload();
  });

  // Scrolls to the end of the linked session, or else of the newest open one, where its latest turn and
  // the reply box are, and puts the cursor in that box: a long transcript is read from its bottom up. 'activity' opens the thread at its
  // newest message and the box to answer in. With no open session the cursor goes to the new session's prompt.
  function focus(sessionId) {
    if (sessionId === 'activity' || (!sessionId && activity.isShown())) {
      showTab('activity');
      activity.focus();
      return;
    }
    if (sessionId) showTab('sessions');
    const c = sessionId ? components.get(sessionId) : [...components.values()].reverse().find(c => !c.el.classList.contains('collapsed'));
    if (!c) { if (!sessionId) { showTab('sessions'); sessionPanel.focus(); } return; } // no open session: the new session's prompt
    if (c.el.classList.contains('collapsed')) c.setCollapsed(false); // a link to a session opens it
    c.el.scrollIntoView({ block: 'end' });
    c.focusReply();
  }

  return {
    el: h('div', { class: 'task-page' }, side, main),
    title,
    done,
    watch,
    focus,
  };
}

// The task's activity thread: short messages from its agent sessions (each linking to its session) and
// the user, oldest first. Open questions stand out with an Answer button. The user's message answers the
// question picked, or else the latest open one, and goes to the session that asked; with none open it
// only joins the thread, where the task's next agent reads it.
function activityPanel(taskId, messages, { openSession, onChange }) {
  let xs = messages || [];
  let shown = JSON.stringify(xs);
  let answerTo = 0; // the question picked with Answer; 0: the latest open one
  const list = h('div', { class: 'activity-list' });
  const target = h('div', { class: 'muted small activity-target' });
  const input = h('textarea', { rows: 2, placeholder: 'Message the task\'s agents… (⌘↵ to send)' });
  const send = h('button', {}, 'Send', hint('⌘↵'));
  const openQuestions = () => xs.filter(m => m.question && !m.answered_at && m.session_id);
  const author = m => m.session_id
    ? h('a', {
      href: '#', class: 'activity-author', title: 'Open the session',
      onclick: e => { e.preventDefault(); openSession(m.session_id); },
    }, `${m.session_title || 'Session'} · #${m.session_id}`)
    : h('strong', { class: 'activity-author' }, m.author ? `${m.author} (Slack)` : 'You');
  const drawTarget = () => {
    const open = openQuestions();
    if (!open.some(m => m.id === answerTo)) answerTo = 0;
    const q = open.find(m => m.id === answerTo) || open[open.length - 1];
    target.replaceChildren(...(q
      ? ['Answers ', h('em', {}, trunc(q.body, 80)), ` — goes to ${q.session_title || 'the session that asked'}, which continues`,
        answerTo ? h('button', { class: 'ghost small', title: 'Answer the latest open question instead', onclick: () => { answerTo = 0; drawTarget(); } }, '✕') : null]
      : ['No open question: the message stays on the thread and starts no session.']));
  };
  const draw = () => {
    list.replaceChildren(...(xs.length ? xs.map(m => {
      const open = m.question && !m.answered_at;
      return h('div', { class: 'activity-msg' + (m.session_id ? '' : ' mine') + (open ? ' open' : '') },
        h('div', { class: 'activity-head' }, author(m),
          h('span', { class: 'muted small', title: fmtTime(m.created_at) }, ago(m.created_at)),
          m.question ? h('span', { class: 'badge' + (open ? ' needs-input' : '') }, open ? '✋ question' : 'answered') : null,
          // Only the computer a session runs on can pass it the answer.
          open ? h('button', {
            class: 'ghost small', disabled: !!m.session_node, title: m.session_node ? `Started on ${m.session_node} — read-only here` : null,
            onclick: () => { answerTo = m.id; drawTarget(); input.focus(); },
          }, 'Answer') : null),
        h('div', { class: 'md' }, markdown(m.body)));
    }) : [h('p', { class: 'muted' }, 'No activity yet: the agents working on this task post short notes and questions here.')]));
    drawTarget();
  };
  const reload = async () => {
    const now = await api('GET', `/api/tasks/${taskId}/messages`);
    const j = JSON.stringify(now);
    if (j === shown) return;
    shown = j;
    xs = now;
    draw();
    onChange();
  };
  const submit = async () => {
    const body = input.value.trim();
    if (!body || send.disabled) return;
    send.disabled = true;
    try {
      const res = await api('POST', `/api/tasks/${taskId}/messages`, answerTo ? { body, answer_to: answerTo } : { body });
      input.value = '';
      answerTo = 0;
      if (res.answered_id) toast(res.queued ? 'Answer queued: the session is still working' : 'Answer sent: the session continues');
      await reload();
    } finally {
      send.disabled = false;
    }
  };
  send.addEventListener('click', submit);
  submitOnCmdEnter([input], submit);
  draw();
  const el = h('div', { class: 'activity' }, list, h('div', { class: 'activity-composer' }, target, h('div', { class: 'row' }, input, send)));
  return {
    el,
    reload,
    count: () => xs.length,
    openCount: () => openQuestions().length,
    isShown: () => !el.classList.contains('hidden'),
    focus: () => { el.scrollIntoView({ block: 'end' }); input.focus(); },
  };
}

// The task's Slack connections, each with its own session: a list of them (the channel or thread as a link, scope,
// sync status, session, Open in terminal, Disconnect), and a form to connect another: a thread (a link to it, or
// none: the bot starts one) or the whole channel, its session one of the task's here or a new one.
function slackEditor(task, sessions) {
  const el = h('div');
  const channel = h('input', { placeholder: 'Channel id or link (https://….slack.com/archives/C…)' });
  const thread = h('input', { placeholder: 'Thread link (Copy link on a message); empty: the bot starts a new thread' });
  const scope = select([['thread', 'One thread'], ['channel', 'Whole channel']], 'thread', { onchange: () => draw() });
  const owned = sessions.filter(s => s.owned).reverse(); // newest first
  const taken = () => new Set(task.slack.map(c => c.session_id));
  const session = select([['', 'New session'], ...owned.map(s => [s.id, s.title || `Session ${s.id}`])], '');
  const connect = async () => {
    const body = { channel: channel.value, scope: scope.value };
    if (scope.value === 'thread' && thread.value.trim()) body.thread = thread.value.trim();
    if (session.value) body.session_id = Number(session.value);
    const out = await api('POST', `/api/tasks/${task.id}/slack`, body);
    task.slack = out.slack;
    channel.value = thread.value = '';
    session.value = '';
    draw();
  };
  const disconnect = async c => {
    if (!confirm(`Disconnect ${slackLabel(c)}? Its messages stop coming here; its session and the thread stay.`)) return;
    const out = await api('DELETE', `/api/slack/${c.id}`);
    task.slack = out.slack;
    draw();
  };
  const sessionTitle = id => {
    const s = sessions.find(x => x.id === id);
    return s ? s.title || `Session ${id}` : `Session ${id}`;
  };
  const row = c => h('div', { class: 'slack-connection' },
    h('div', { class: 'field-row' },
      h('a', { class: 'grow slack-channel', href: c.url, target: '_blank', rel: 'noopener' }, slackLabel(c)),
      h('span', { class: 'badge', title: c.scope === 'thread' ? 'Its session takes this thread\'s messages only' : 'Its session takes every message of the channel, but for threads connected on their own' },
        c.scope === 'thread' ? 'thread' : 'channel'),
      c.session_id ? h('button', { class: 'ghost small', title: 'Open its session\'s tmux session in a terminal', onclick: () => openTerminal({ id: c.session_id }) }, 'Open in terminal') : null,
      h('button', { class: 'ghost small', onclick: () => disconnect(c) }, 'Disconnect')),
    h('div', { class: 'small' },
      c.error ? h('span', { style: 'color:var(--danger)' }, `Sync failed: ${c.error}`)
        : h('span', { class: 'muted' }, c.last_sync_at ? `Synced ${ago(c.last_sync_at)}` : 'Not synced yet'),
      c.session_id ? [' · ', h('a', { href: `#/session/${c.session_id}` }, sessionTitle(c.session_id))] : h('span', { class: 'muted' }, ' · no session')));
  const draw = () => {
    const free = owned.filter(s => !taken().has(s.id));
    session.replaceChildren(...[['', 'New session'], ...free.map(s => [s.id, s.title || `Session ${s.id}`])].map(([v, label]) => h('option', { value: v }, label)));
    el.replaceChildren(...[h('label', {}, 'Slack — each connection has its own session; its messages come to the Activity thread too'),
      ...task.slack.map(row),
      h('div', { class: 'field-row' }, scope, channel, h('button', { class: 'small', onclick: connect }, 'Connect')),
      scope.value === 'thread' ? h('div', { class: 'field-row' }, thread) : null,
      free.length ? h('div', { class: 'field-row' }, h('span', { class: 'small muted' }, 'Session:'), session) : null,
    ].filter(Boolean));
  };
  for (const input of [channel, thread]) input.addEventListener('keydown', e => { if (e.key === 'Enter') connect(); });
  task.slack = task.slack || [];
  draw();
  // The connections' status, as polling goes on.
  const reload = async () => {
    if (!task.slack.length) return;
    const out = await api('GET', `/api/tasks/${task.id}/slack`);
    if (JSON.stringify(out.slack) === JSON.stringify(task.slack) || [channel, thread].includes(document.activeElement)) return;
    task.slack = out.slack;
    draw();
  };
  return { el, reload };
}

// The tasks this one builds on, editable, and the tasks that build on it.
// setIds saves a new list and resolves to the updated refs.
function buildsOnEditor(task, refs, usedBy, setIds) {
  const el = h('div');
  const taskLink = r => h('a', { href: `#/task/${r.id}` }, `#${r.id} ${r.title}`, r.archived ? ' (archived)' : '');
  const add = taskSearch({
    placeholder: 'Add an earlier task — search any project by words or #id…',
    exclude: x => x.id === task.id || refs.some(r => r.id === x.id),
    note: x => [x.project_id !== task.project_id ? projectName(x.project_id) : null, x.archived_at ? 'archived' : null],
    onPick: async x => { refs = await setIds([...refs.map(r => r.id), x.id]); draw(); add.input.focus(); },
  });
  const draw = () => {
    el.replaceChildren(...[
      h('label', {}, 'Builds on — their agents\' results go into this task\'s agent context'),
      refs.length ? null : h('div', { class: 'muted small' }, 'Nothing: agents start from scratch.'),
      refs.map(r => h('div', { class: 'field-row' }, h('span', { class: 'link-ref' }, taskLink(r)),
        h('button', {
          class: 'ghost small', title: 'Stop building on this task',
          onclick: async () => { refs = await setIds(refs.filter(x => x.id !== r.id).map(x => x.id)); draw(); },
        }, '✕'))),
      add.el,
      h('label', {}, 'Used by'),
      usedBy.map(r => h('div', { class: 'link-ref' }, taskLink(r))),
      h('button', {
        class: 'ghost small', title: 'A new task whose agents get this task\'s results',
        onclick: () => newTaskDialog({ buildsOn: task }),
      }, '+ Follow-up task'),
    ].flat().filter(c => c != null));
  };
  draw();
  return { el };
}

// The memories the task is linked to, editable. setIds saves a new list and
// reload fetches it again; both resolve to the updated refs.
function memoryEditor(task, refs, { setIds, reload }) {
  const el = h('div');
  const add = memorySearch({
    exclude: x => refs.some(r => r.id === x.id),
    onPick: async x => { refs = await setIds([...refs.map(r => r.id), x.id]); draw(); add.input.focus(); },
  });
  const draw = () => {
    el.replaceChildren(...[
      h('label', {}, 'Memory — agents read it and update it after each turn'),
      refs.length ? null : h('div', { class: 'muted small' }, 'None: what agents find out stays in their sessions.'),
      refs.map(r => h('div', { class: 'field-row' },
        h('span', { class: 'link-ref' }, h('a', { href: `#/memory/${r.id}`, onclick: closeTaskDialog }, r.name)),
        h('button', {
          class: 'ghost small', title: 'Unlink this memory',
          onclick: async () => { refs = await setIds(refs.filter(x => x.id !== r.id).map(x => x.id)); draw(); },
        }, '✕'))),
      add.el,
      h('button', {
        class: 'ghost small', title: 'A new memory on this task\'s topic, linked to it',
        onclick: () => memoryDialog({ task, done: async () => { refs = await reload(); draw(); } }),
      }, '+ New memory'),
    ].flat().filter(c => c != null));
  };
  draw();
  return { el };
}

// A search box with a list of matches: ↑/↓ choose, Enter (or a click) picks
// one, Esc closes the list. find(query) resolves to the matches (focusing the
// empty box lists find('')); label(x) draws one, none says there are none.
function searchBox({ placeholder, find, label, none, onPick }) {
  const input = h('input', { type: 'search', placeholder });
  const list = h('ul', { class: 'picker task-search', hidden: true });
  let found = [], i = 0, timer = 0, seq = 0;
  const draw = () => {
    list.replaceChildren(...found.map((x, j) => h('li', {
      class: j === i ? 'selected' : '',
      onmousedown: e => { e.preventDefault(); pick(x); },
      onmousemove: () => { if (i !== j) { i = j; draw(); } },
    }, ...label(x))));
    if (!found.length) list.append(h('li', { class: 'muted small' }, none));
    list.hidden = false;
    list.children[i]?.scrollIntoView({ block: 'nearest' });
  };
  const close = () => { clearTimeout(timer); seq++; list.hidden = true; };
  const search = async () => {
    const n = ++seq;
    const xs = await find(input.value.trim());
    if (n !== seq) return;
    found = xs.slice(0, 20);
    i = 0;
    draw();
  };
  const pick = x => { input.value = ''; close(); onPick(x); };
  input.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(search, 150); });
  input.addEventListener('focus', search);
  input.addEventListener('blur', close);
  input.addEventListener('keydown', e => {
    const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (by && !list.hidden && found.length) { e.preventDefault(); i = (i + by + found.length) % found.length; draw(); }
    else if (e.key === 'Enter' && !list.hidden && found[i]) { e.preventDefault(); pick(found[i]); }
    else if (e.key === 'Escape' && !list.hidden) { e.preventDefault(); e.stopPropagation(); close(); }
  });
  return { el: h('div', { class: 'task-search-box' }, input, list), input };
}

// A search box over every task (archived ones included).
function taskSearch({ placeholder, exclude, note, onPick }) {
  return searchBox({
    placeholder, onPick, none: 'No matching tasks',
    find: async q => (await api('GET', '/api/tasks?limit=50&q=' + encodeURIComponent(q))).filter(x => !exclude(x)),
    label: x => [`#${x.id} ${x.title}`, ...note(x).filter(Boolean).map(n => h('span', { class: 'small task-search-note' }, ' · ' + n))],
  });
}

// A search box over the memories by the words of their name, description
// and body; the empty box lists the most recently used.
function memorySearch({ exclude, onPick }) {
  return searchBox({
    placeholder: 'Link a memory — search by words…', onPick, none: 'No matching memories',
    find: async q => (await api('GET', q ? '/api/memories?q=' + encodeURIComponent(q) : '/api/memories')).filter(x => !exclude(x)),
    label: x => [x.name, x.description ? h('span', { class: 'small task-search-note' }, ' · ' + trunc(x.description, 80)) : null].filter(Boolean),
  });
}

function newSessionPanel(task, onStarted) {
  const prompt = h('textarea', { rows: 4, placeholder: 'What should the agent do? Skills work too, e.g. /p-dev:review 123' });
  const mode = select(modeOptions(false), state.meta.default_mode);
  const [model, modelList] = modelInput('');
  const agentSel = agentSelect('', model, modelList);
  const ctx = h('input', { type: 'checkbox', checked: true });
  const ctxLabel = h('span');
  const drawContextLabel = () => {
    const n = task.context_from.length, m = task.memories.length;
    ctxLabel.textContent = 'Include task context' + (m ? `, ${m} memor${m > 1 ? 'ies' : 'y'}` : '') +
      (n ? ` and session summaries of ${n} earlier task${n > 1 ? 's' : ''}` : '');
  };
  drawContextLabel();
  const workdir = workdirSelect('', `Default (${taskWorkdir(task)})`);
  // With a skill the session's first turn applies it (it brings the task's context itself); the prompt, if any, goes along.
  const start = async (skillId = null) => {
    if (!skillId && !prompt.value.trim()) return;
    const s = await api('POST', `/api/tasks/${task.id}/sessions`, {
      prompt: prompt.value, mode: mode.value, agent: agentSel.value, model: model.value, workdir: workdir.value, include_context: ctx.checked,
      ...(skillId ? { skill_id: skillId } : {}),
    });
    prompt.value = '';
    const full = await api('GET', `/api/sessions/${s.id}`);
    onStarted(Object.assign(full.session, { messages: full.messages }));
  };
  prompt.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) start(); });
  // Picking a skill starts a new session with it at once.
  const runSkill = state.skills.length ? select([['', 'Run skill…'], ...state.skills.map(sk => [sk.id, sk.name])], '', {
    class: 'small', style: 'width:auto', title: 'Start a new session that applies a skill to this task; the prompt above, if any, goes along',
    onchange: async e => {
      const skillId = Number(e.target.value);
      e.target.value = '';
      if (skillId) await start(skillId);
    },
  }) : null;
  const el = h('div', { class: 'panel' },
    h('h3', {}, 'New agent session'),
    prompt,
    h('div', { class: 'row', style: 'margin-top:8px; flex-wrap:wrap' },
      h('div', { class: 'grow', style: 'min-width:140px' }, agentSel),
      h('div', { class: 'grow', style: 'min-width:200px' }, mode),
      h('div', { class: 'grow', style: 'min-width:140px' }, model, modelList),
      h('div', { class: 'grow', style: 'min-width:200px' }, workdir),
      h('label', { class: 'row', style: 'margin:0' }, ctx, ctxLabel),
      runSkill,
      h('button', { onclick: () => start() }, 'Start', hint('⌘↵'))));
  return { el, drawContextLabel, focus: () => prompt.focus({ preventScroll: true }) };
}

// 7s, 2m 05s, 1h 02m
function fmtElapsed(secs) {
  const pad = n => String(n).padStart(2, '0');
  if (secs < 60) return `${secs}s`;
  if (secs < 3600) return `${Math.floor(secs / 60)}m ${pad(secs % 60)}s`;
  return `${Math.floor(secs / 3600)}h ${pad(Math.floor(secs / 60) % 60)}m`;
}

function messageEl(m) {
  switch (m.kind) {
    case 'tool_use': {
      const sp = m.content.indexOf(' ');
      const name = sp > 0 ? m.content.slice(0, sp) : m.content;
      const input = sp > 0 ? m.content.slice(sp + 1) : '';
      let pretty = input;
      try { pretty = JSON.stringify(JSON.parse(input), null, 2); } catch (_) { /* keep raw */ }
      return h('details', { class: 'tool tool-use' }, h('summary', {}, `🔧 ${name} ${trunc(input, 120)}`), h('pre', {}, pretty));
    }
    case 'context':
      return h('details', { class: 'tool' }, h('summary', {}, `📄 ${trunc(m.content, 120)}`), h('pre', {}, m.content));
    case 'tool_result':
      return h('details', { class: 'tool' }, h('summary', {}, `↳ ${trunc(m.content, 120) || '(empty)'}`), h('pre', {}, m.content));
    case 'result':
      return h('div', { class: 'msg result' }, `✓ Turn finished · ${fmtTime(m.created_at)}`);
    case 'error':
      return h('div', { class: 'msg error' }, '✗ ' + m.content);
    default:
      return h('div', { class: 'msg md ' + m.role }, markdown(m.content));
  }
}

const isToolMsg = m => m.kind === 'tool_use' || m.kind === 'tool_result' || m.kind === 'context';

// A turn is a prompt and everything up to the next prompt, its reply. The prompt and the reply
// each fold on their own, from their chevron, and open again from their folded line; with Alt (⌥)
// either click does the same to every turn of the session, like GitHub's Alt-click on a file.
function turnEl(m) {
  const turn = h('div', { class: 'turn', 'data-id': m.id });
  turn.dataset.prompt = m.content;
  turn.append(foldEl('prompt', m.id, messageEl(m)), foldEl('reply', m.id, h('div', { class: 'turn-body' })));
  drawTurnLine(turn);
  return turn;
}

function foldEl(part, id, content) {
  const fold = h('div', { class: 'fold ' + part, 'data-part': part });
  fold.append(
    h('div', {
      class: 'turn-line', role: 'button', tabindex: 0, title: `Expand the ${part} (⌥-click: expand every turn)`, 'aria-expanded': 'false',
      onclick: e => e.altKey ? foldAll(fold, false) : flipFold(fold, false),
      onkeydown: e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); flipFold(fold, false); } },
    }),
    h('button', {
      class: 'turn-toggle', title: `Fold the ${part} (⌥-click: fold every turn)`, 'aria-label': `Fold the ${part}`, 'aria-expanded': 'true',
      onclick: e => e.altKey ? foldAll(fold, true) : flipFold(fold, true) }, h('span', { class: 'turn-caret' })),
    content);
  fold.classList.toggle('collapsed', foldCollapsed(part, id));
  return fold;
}

function setFold(fold, on) {
  fold.classList.toggle('collapsed', on);
  setFoldCollapsed(fold.dataset.part, fold.closest('.turn').dataset.id, on);
}

// Folds the prompt and the reply alike.
function setTurn(turn, on) {
  turn.querySelectorAll(':scope > .fold').forEach(f => setFold(f, on));
}

// Folding from a part's own control hands focus to the other one, so the keyboard isn't left on a hidden element.
function flipFold(fold, on) {
  setFold(fold, on);
  fold.querySelector(on ? '.turn-line' : '.turn-toggle').focus({ preventScroll: true });
}

// Every turn of the session, prompts and replies alike; the clicked part stays in view.
function foldAll(fold, on) {
  fold.closest('.turn').parentElement.querySelectorAll(':scope > .turn').forEach(t => setTurn(t, on));
  fold.querySelector(on ? '.turn-line' : '.turn-toggle').focus({ preventScroll: true });
  fold.scrollIntoView({ block: 'nearest' });
}

// A folded prompt shows its last three lines; a folded reply its tool calls and end, then the last
// three lines of the agent's latest text.
function drawTurnLine(turn) {
  const [prompt, reply] = turn.querySelectorAll(':scope > .fold > .turn-line');
  const tail = s => h('div', { class: 'turn-tail' }, h('div', {}, tailLines(s)));
  prompt.replaceChildren(h('span', { class: 'turn-caret' }), tail(turn.dataset.prompt));
  const meta = h('div', { class: 'turn-meta' }, replyLine(turn.querySelectorAll('.tool-use').length, turn.dataset.end));
  reply.replaceChildren(h('span', { class: 'turn-caret' }), h('div', { class: 'turn-text' }, meta, turn.dataset.reply ? tail(turn.dataset.reply) : null));
}

// Tool calls, their output and CLI-injected context between two messages fold into one collapsed group,
// so a session reads as the conversation; the group keeps growing while the agent works.
// Everything after a prompt lands in its turn, folded or not.
function appendMessage(body, m) {
  if (m.role === 'user' && m.kind === 'text') { body.append(turnEl(m)); return; }
  const turn = body.lastElementChild?.classList.contains('turn') ? body.lastElementChild : null;
  const into = turn ? turn.querySelector('.turn-body') : body;
  if (!isToolMsg(m)) {
    into.append(messageEl(m));
  } else {
    let group = into.lastElementChild;
    if (!group || !group.classList.contains('tools')) {
      group = h('details', { class: 'tools' }, h('summary', {}), h('div', { class: 'tools-body' }));
      into.append(group);
    }
    group.lastElementChild.append(messageEl(m));
    const n = group.querySelectorAll('.tools-body > .tool-use').length;
    group.firstElementChild.textContent = n === 1 ? '1 tool call' : `${n} tool calls`;
  }
  if (!turn) return;
  if (m.kind === 'result') turn.dataset.end = fmtTime(m.created_at);
  if (m.role === 'assistant' && m.kind === 'text') turn.dataset.reply = m.content;
  drawTurnLine(turn);
}

// sessionNode names the computer a session runs on.
const sessionNode = s => s.node_name || `node ${s.node_id}`;

// task: the session's task, if it is shown on the task's page.
function sessionComponent(session, messages, task) {
  let last = 0;
  const body = h('div', { class: 'session-body' });
  const head = h('div', { class: 'session-head' });
  const limits = h('div', { class: 'session-limits' });
  // Below the transcript while a turn runs, from the moment it starts, so a
  // turn shows it is under way before the agent's first message or tool call.
  const working = h('div', { class: 'working' });
  // Messages sent while the agent works, under "Working…"; each starts the next turn once the one before ends.
  const queued = h('div', { class: 'queued' });
  let turnStart = 0; // when the prompt of the latest turn was sent
  const input = h('textarea', { rows: 2, placeholder: 'Reply to continue this session… (⌘↵ to send)' });
  const send = h('button', {}, 'Send', hint('⌘↵'));
  // Applies a skill to the session's work as its next turn.
  const runSkill = state.skills.length ? select([['', 'Run skill…'], ...state.skills.map(sk => [sk.id, sk.name])], '', {
    class: 'small', style: 'width:auto', title: 'Apply a skill to the work of this session',
    onchange: async e => {
      const skillId = Number(e.target.value);
      e.target.value = '';
      if (!skillId) return;
      await api('POST', `/api/sessions/${c.session.id}/skill`, { skill_id: skillId });
      await refresh();
    },
  }) : null;
  // A session another node runs goes on only there: here it is read-only.
  const readOnly = h('div', { class: 'read-only-bar muted' });
  const foot = h('div', { class: 'session-foot' }, readOnly, input,
    h('div', { class: 'row', style: 'margin-top:6px; justify-content:flex-end' }, runSkill, send));
  // What tasks building on this one get instead of the transcript; collapsed
  // until opened, and the open state survives redraws.
  const summary = h('details', { class: 'session-summary' });
  const el = h('div', { class: 'session' }, head, summary, body, working, queued, limits, foot);
  const c = { el, session, lastId: () => last };
  // Collapsed, only the head shows; the title toggles it too.
  c.setCollapsed = on => {
    el.classList.toggle('collapsed', on);
    setSessionCollapsed(c.session.id, on);
    drawHead();
  };
  el.classList.toggle('collapsed', sessionCollapsed(session.id));

  // Shows a turn that just started (status and prompt) without waiting for the next poll.
  const refresh = async () => {
    const upd = await api('GET', `/api/sessions/${c.session.id}?after=${last}`);
    c.update(upd.session, upd.messages);
  };

  const doResume = async () => {
    await api('POST', `/api/sessions/${c.session.id}/resume`);
    await refresh();
  };

  const doSend = async () => {
    if (!input.value.trim()) return;
    await api('POST', `/api/sessions/${c.session.id}/messages`, { text: input.value });
    input.value = '';
    await refresh();
  };
  send.addEventListener('click', doSend);
  input.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) doSend(); });

  function drawHead() {
    const s = c.session;
    const owned = s.owned !== false;
    const running = s.status === 'running';
    const resumable = owned && ['interrupted', 'cancelled', 'error'].includes(s.status);
    // The title and the session's facts wrap on their own; the buttons sit in a fixed group on the
    // right of the first line, the collapse toggle always last, so it never moves when a badge grows.
    const info = h('div', { class: 'session-info' }, ...[
      h('span', { class: 'badge status-' + s.status }, running ? h('span', { class: 'pulse' }) : null, s.status),
      needsInputBadge(s.needs_input ? 1 : 0, 'The agent ' + s.needs_input),
      s.agent && s.agent !== 'claude' ? h('span', { class: 'badge' }, agentLabels[s.agent] || s.agent) : null,
      s.mode && s.mode !== 'bypassPermissions' ? h('span', { class: 'badge' }, s.mode) : null,
      s.model ? h('span', { class: 'badge' }, s.model) : null,
      s.trigger !== 'manual' ? h('span', { class: 'badge' }, s.trigger) : null,
      s.parent_id ? h('a', { class: 'small', href: sessionHref({ task_id: s.task_id, id: s.parent_id }) }, `← from #${s.parent_id}`) : null,
      s.child_id ? h('a', { class: 'small', href: sessionHref({ task_id: s.task_id, id: s.child_id }) }, `continued in #${s.child_id} →`) : null,
      s.report_to ? h('a', { class: 'small', href: `#/session/${s.report_to}`, title: 'This session reports how each turn ends to that one' }, `reports to #${s.report_to}`) : null,
      s.cost_usd ? h('span', { class: 'muted small' }, '$' + s.cost_usd.toFixed(2)) : null,
      s.duration_ms ? h('span', { class: 'muted small', title: 'How long the agent worked: its finished turns summed, waits for you left out' },
        '⏱ ' + fmtDuration(s.duration_ms)) : null,
      h('span', { class: 'muted small' }, fmtTime(s.created_at)),
      s.memorizing ? h('span', { class: 'badge' }, h('span', { class: 'pulse' }), 'updating memory') : null,
    ].filter(Boolean));
    const actions = h('div', { class: 'session-actions' }, ...[
      running && owned ? h('button', { class: 'danger small', onclick: () => api('POST', `/api/sessions/${s.id}/cancel`) }, 'Stop') : null,
      resumable ? h('button', { class: 'small', title: 'Continue this session where it stopped', onclick: doResume }, 'Resume') : null,
      s.terminal && s.claude_session_id ? h('button', {
        class: 'ghost small', title: 'Open the session\'s tmux session in a terminal: ' + s.terminal, onclick: () => openTerminal(s),
      }, 'Open in terminal') : null,
      !running && !s.memorizing && task?.memories.length && s.claude_session_id ? h('button', {
        class: 'ghost small', title: 'Update the task\'s memories with what this session found out (it also happens after every turn)',
        onclick: async () => {
          await api('POST', `/api/sessions/${s.id}/memory`);
          c.session.memorizing = true;
          drawHead();
          toast('Updating the memories…');
        },
      }, 'Update memory') : null,
      !el.classList.contains('collapsed') && body.querySelectorAll(':scope > .turn').length > 1 ? h('button', {
        class: 'ghost small', title: 'Fold the prompt and the reply of every turn but the last',
        onclick: () => [...body.querySelectorAll(':scope > .turn')].slice(0, -1).forEach(t => setTurn(t, true)),
      }, 'Fold turns') : null,
      el.classList.contains('collapsed')
        ? h('button', { class: 'ghost small', title: 'Expand the session', onclick: () => c.setCollapsed(false) }, '▸')
        : h('button', { class: 'ghost small', title: 'Collapse the session to its head', onclick: () => c.setCollapsed(true) }, '▾'),
    ].filter(Boolean));
    head.replaceChildren(
      h('span', { class: 'title', onclick: () => c.setCollapsed(!el.classList.contains('collapsed')) }, s.title || `Session ${s.id}`),
      info, actions);
    // While the agent works a reply is queued; the first turn may not have its agent session yet.
    send.disabled = !running && !s.claude_session_id;
    input.placeholder = running ? 'The agent is working: a reply waits in the queue until it finishes… (⌘↵ to queue)'
      : 'Reply to continue this session… (⌘↵ to send)';
    if (runSkill) runSkill.disabled = running || !s.claude_session_id;
    readOnly.textContent = owned ? '' : `Started on ${sessionNode(s)} — read-only here`;
    readOnly.hidden = owned;
    for (const x of [input, send, runSkill]) if (x) x.hidden = !owned;
    drawLimits();
    drawSummary();
  }

  function drawSummary() {
    const s = c.session;
    const status = s.summarizing ? 'writing…' : !s.summary ? 'none yet' : s.summary_stale ? 'out of date' : 'up to date';
    const doSummarize = async e => {
      e.preventDefault(); // a button in <summary> would toggle the details
      await api('POST', `/api/sessions/${s.id}/summary`);
      c.session.summarizing = true;
      drawSummary();
      toast('Writing the summary…');
    };
    summary.replaceChildren(
      h('summary', {},
        h('span', {}, 'Summary'),
        h('span', { class: 'badge' + (s.summary_stale ? ' stale' : '') }, s.summarizing ? h('span', { class: 'pulse' }) : null, status),
        s.summary_at && !s.summarizing ? h('span', { class: 'muted small' }, fmtTime(s.summary_at)) : null,
        h('button', {
          class: 'ghost small', disabled: s.summarizing || s.status === 'running',
          title: 'Have a copy of the agent sum up this session for tasks that build on this one',
          onclick: doSummarize,
        }, s.summary ? 'Regenerate summary' : 'Summarize')),
      s.summary ? h('div', { class: 'msg md' }, markdown(s.summary))
        : h('p', { class: 'muted small' }, 'Tasks that build on this one get the summary of this session instead of its final reply. ' +
          'It is written when a turn finishes and another task builds on this one, or on request.'));
  }

  // Shown while the session runs and kept after the turn as the last known value.
  function drawLimits() {
    const s = c.session;
    const known = s.limits && (s.limits.five_hour || s.limits.seven_day);
    limits.replaceChildren(...[contextEl(s.context_tokens, s.context_window),
      s.status === 'running' || known ? limitsEl(s.limits) : null].filter(Boolean));
  }

  function drawWorking() {
    if (c.session.status !== 'running') { working.replaceChildren(); return; }
    const secs = Math.max(0, Math.round((Date.now() - (turnStart || Date.now())) / 1000));
    working.replaceChildren(h('span', { class: 'pulse' }), 'Working…', h('span', { class: 'muted small' }, fmtElapsed(secs)));
  }

  function drawQueued() {
    queued.replaceChildren(...(c.session.queued || []).map(q => h('div', { class: 'queued-msg' },
      h('span', { class: 'label' }, 'Queued'),
      h('span', { class: 'text' }, q.content),
      h('button', {
        class: 'ghost small', title: 'Don\'t send this message', hidden: c.session.owned === false,
        onclick: async () => {
          await api('DELETE', `/api/queued-messages/${q.id}`);
          c.session.queued = c.session.queued.filter(x => x.id !== q.id);
          drawQueued();
        },
      }, '✕'))));
  }

  // The countdowns and the turn's elapsed time tick even when nothing else changes.
  // The reply box takes the keys, unless the session is read-only here.
  c.focusReply = () => { if (readOnly.hidden) input.focus({ preventScroll: true }); };
  c.drawLimits = () => { drawLimits(); drawWorking(); };
  c.drawHead = drawHead;

  c.update = (s, msgs) => {
    c.session = s;
    for (const m of msgs) {
      if (m.id <= last) continue; // a refresh and the poll may both fetch it
      appendMessage(body, m);
      last = m.id;
      if (m.role === 'user') turnStart = Date.parse(m.created_at);
    }
    drawHead();
    drawWorking();
    drawQueued();
  };
  c.update(session, messages);
  return c;
}

// A summary or memory update being written or written does not count as activity in the session.
function summaryChanged(a, b) {
  return a.summarizing !== b.summarizing || a.summary_at !== b.summary_at || a.summary_stale !== b.summary_stale ||
    a.memorizing !== b.memorizing;
}

// ---------- bots ----------

// Bots run a prompt on a cron in a session without a task; the app makes a
// task of each new finding. The page lists them; picking one shows its
// form and its runs.
async function renderBots(selectedId) {
  if (!state.board) await loadBoard();
  const [bots, skills] = await Promise.all([api('GET', '/api/bots'), api('GET', '/api/skills')]);
  const detail = h('div');
  const rerender = id => renderBots(id).catch(err => toast(err.message));
  const open = async b => {
    const runs = b.id ? await api('GET', `/api/bots/${b.id}/runs`) : [];
    detail.replaceChildren(
      botForm(b, skills, state.board.projects, state.meta.kinds, saved => rerender(saved.id), () => detail.replaceChildren()),
      b.id ? botRunsPanel(runs) : null);
  };
  const actions = {
    open,
    toggle: async (b, enabled) => { await api('PATCH', `/api/bots/${b.id}`, { enabled }); rerender(selectedId); },
    run: async b => { await api('POST', `/api/bots/${b.id}/run`); rerender(b.id); },
    remove: async b => {
      if (!confirm(`Delete bot ${b.name} with its runs? The tasks it made stay.`)) return;
      await api('DELETE', `/api/bots/${b.id}`);
      rerender();
    },
  };
  view.replaceChildren(h('div', { class: 'panel', style: 'max-width:1000px' },
    h('div', { class: 'toolbar' }, h('h2', { class: 'grow', style: 'flex:1' }, 'Bots'),
      h('button', { onclick: () => open({ enabled: true, timeout_minutes: 30, kind: 'task', project_id: state.projectId }) }, '+ New bot')),
    h('p', { class: 'muted small' }, 'A bot runs its prompt on a cron in a session without a task and reports what it found. ' +
      'Each finding with a key it never reported becomes a task of its kind in its project; a key it reports resolved closes a task nothing ran on yet.'),
    botsTable(bots, actions)),
    detail);
  const sel = bots.find(b => b.id === selectedId);
  if (sel) await open(sel);
}

// botsTable lists the bots: name, cron, enabled, last run and error, with Run now and Delete.
function botsTable(bots, actions) {
  if (!bots.length) return h('p', { class: 'muted' }, 'No bots yet.');
  const lastRun = r => !r ? 'never' : r.status === 'running' ? 'running…' : `${r.status} · ${ago(r.started_at)}`;
  return h('table', {},
    h('thead', {}, h('tr', {}, ['Bot', 'Cron', 'Enabled', 'Last run', 'Error', ''].map(x => h('th', {}, x)))),
    h('tbody', {}, bots.map(b => h('tr', { class: 'clickable', onclick: () => actions.open(b) },
      h('td', {}, b.name, b.enabled && b.next_run_at ? h('div', { class: 'muted small' }, 'Next: ' + fmtTime(b.next_run_at)) : null),
      h('td', {}, h('code', {}, b.cron)),
      h('td', {}, h('input', {
        type: 'checkbox', checked: b.enabled, title: 'Runs on its cron',
        onclick: e => e.stopPropagation(), onchange: e => actions.toggle(b, e.target.checked),
      })),
      h('td', { class: 'muted small' }, lastRun(b.last_run)),
      h('td', { class: 'small error-text' }, b.last_error || ''),
      h('td', { class: 'row' },
        h('button', { class: 'small', disabled: b.last_run && b.last_run.status === 'running', onclick: e => { e.stopPropagation(); actions.run(b); } }, 'Run now'),
        h('button', { class: 'ghost small', title: 'Delete', onclick: e => { e.stopPropagation(); actions.remove(b); } }, '✕'))))));
}

// botForm edits bot b (a new one without id); onSaved gets the saved bot.
function botForm(b, skills, projects, kinds, onSaved, onCancel) {
  const name = h('input', { value: b.name || '', placeholder: 'e.g. Budgeting in #productive-next-closed-beta' });
  const skill = select([['', 'Prompt below'], ...skills.map(sk => [sk.id, 'Skill: ' + sk.name])], b.skill_id || '');
  const prompt = h('textarea', { rows: 6, value: b.prompt || '',
    placeholder: 'What a run does. Template vars: {{.Bot.Name}}, {{.Now}}, {{.LastRunAt}} (start of the last good run, empty before the first), {{.OpenFindings}}' });
  const cron = h('input', { value: b.cron || '', placeholder: '0 8 * * 1-5' });
  const [model, models] = modelInput(b.model);
  const workdir = h('input', { value: b.workdir || '', placeholder: "Working directory — the project's, else the app's" });
  const project = select(projects.map(p => [p.id, p.name]), b.project_id);
  const kind = select(kinds.map(k => [k, k]), b.kind || 'task');
  const ready = h('input', { type: 'checkbox', checked: !!b.ready });
  const timeout = h('input', { type: 'number', min: 1, value: b.timeout_minutes || 30 });
  const enabled = h('input', { type: 'checkbox', checked: b.enabled !== false });
  const allowed = h('textarea', { rows: 3, value: (b.allowed_tools || []).join('\n'),
    placeholder: 'One per line, e.g. Bash(gh pr view:*) or mcp__assistant__get_board. Empty: no shell, no edits, no app tools but report_findings' });
  const closeTasks = h('input', { type: 'checkbox', checked: !!b.close_tasks });
  const save = async () => {
    const body = {
      name: name.value, prompt: skill.value ? '' : prompt.value, skill_id: skill.value ? Number(skill.value) : null, cron: cron.value,
      model: model.value, workdir: workdir.value, project_id: Number(project.value), kind: kind.value, ready: ready.checked,
      timeout_minutes: Number(timeout.value) || 30, enabled: enabled.checked,
      allowed_tools: allowed.value.split('\n').map(x => x.trim()).filter(Boolean), close_tasks: closeTasks.checked,
    };
    onSaved(b.id ? await api('PATCH', `/api/bots/${b.id}`, body) : await api('POST', '/api/bots', body));
  };
  return h('div', { class: 'panel', style: 'max-width:1000px' },
    h('h3', {}, b.id ? 'Edit ' + b.name : 'New bot'),
    h('label', {}, 'Name'), name,
    h('label', {}, 'What it runs'), skill, prompt,
    h('label', {}, 'Cron (min hour day month weekday) or @daily, @hourly'), cron,
    h('label', {}, 'Model'), model, models,
    h('label', {}, 'Working directory'), workdir,
    h('label', {}, 'Tasks go to project'), project,
    h('label', {}, 'Task kind'), kind,
    h('label', { class: 'row' }, ready, ' Make its tasks ready at once (else backlog and a notification)'),
    h('label', {}, 'Allowed tools (with any, a run may use only read-only tools, these and report_findings: list every MCP tool it needs)'), allowed,
    h('label', { class: 'row' }, closeTasks, ' May mark tasks done (report_findings done_tasks; the reason goes on the task\'s thread)'),
    h('label', {}, 'Timeout (minutes)'), timeout,
    h('label', { class: 'row' }, enabled, ' Runs on its cron'),
    h('div', { class: 'row', style: 'margin-top:8px; justify-content:flex-end' },
      h('button', { class: 'ghost', onclick: onCancel }, 'Cancel'),
      h('button', { onclick: save }, 'Save')));
}

// botRunsPanel is a bot's run history, newest first.
function botRunsPanel(runs) {
  const duration = r => {
    if (!r.finished_at) return r.status === 'running' ? 'running…' : '';
    return fmtDuration(new Date(r.finished_at) - new Date(r.started_at));
  };
  return h('div', { class: 'panel', style: 'max-width:1000px' },
    h('h3', {}, 'Runs'),
    runs.length ? h('table', {},
      h('thead', {}, h('tr', {}, ['Started', 'Duration', 'Cost', 'New', 'Resolved', 'Done', 'Result', 'Session'].map(x => h('th', {}, x)))),
      h('tbody', {}, runs.map(r => h('tr', {},
        h('td', {}, fmtTime(r.started_at)),
        h('td', { class: 'muted small' }, duration(r)),
        h('td', { class: 'muted small' }, '$' + (r.cost_usd || 0).toFixed(2)),
        h('td', {}, String(r.new_count)),
        h('td', {}, String(r.resolved_count)),
        h('td', {}, String(r.done_count || 0)),
        h('td', { class: r.status === 'failed' ? 'small error-text' : 'small' }, r.status === 'failed' ? 'failed: ' + r.error : r.status),
        h('td', {}, r.session_id ? h('a', { href: `#/session/${r.session_id}` }, '#' + r.session_id) : ''))))) :
      h('p', { class: 'muted' }, 'No runs yet.'));
}

// ---------- sessions overview ----------

async function renderSessions() {
  if (!state.board) await loadBoard();
  const statusSel = select([['', 'All statuses'], ['running', 'Running'], ['idle', 'Idle'], ['error', 'Error'],
    ['cancelled', 'Cancelled'], ['interrupted', 'Interrupted']], '', { onchange: draw });
  const search = h('input', { type: 'search', placeholder: 'Search by words of the task title or description…', value: recall('sessions-search') });
  const tbody = h('tbody');
  const empty = h('p', { class: 'muted' });
  let seq = 0, timer = 0;
  async function draw() {
    const q = search.value.trim(), n = ++seq;
    remember('sessions-search', q);
    const params = new URLSearchParams();
    if (statusSel.value) params.set('status', statusSel.value);
    if (q) params.set('q', q);
    const xs = await api('GET', '/api/sessions' + (params.size ? '?' + params : ''));
    if (n !== seq) return;
    empty.textContent = xs.length ? '' : q ? 'No session\'s task has these words.' : 'No agent sessions yet.';
    tbody.replaceChildren(...xs.map(s => h('tr', { class: 'clickable', onclick: () => openFromSessions(s) },
      h('td', {}, h('span', { class: 'badge status-' + s.status }, s.status === 'running' ? h('span', { class: 'pulse' }) : null, s.status),
        needsInputBadge(s.needs_input ? 1 : 0, 'The agent ' + s.needs_input),
        s.context_tokens ? h('div', {}, contextEl(s.context_tokens, s.context_window)) : null),
      h('td', { class: 'small', title: s.workdir }, s.project_id ? projectName(s.project_id) : h('span', { class: 'muted' }, '—')),
      h('td', {}, s.task_id ? h('div', {}, s.task_title) : h('div', { class: 'muted' }, 'No task'), h('div', { class: 'muted small' }, s.title)),
      h('td', { class: 'small' }, trunc(s.last_message, 220)),
      h('td', { class: 'muted small' }, s.trigger, h('br'), s.mode),
      h('td', { class: 'muted small' }, ago(s.updated_at)))));
  }
  view.replaceChildren(h('div', { class: 'panel' },
    h('div', { class: 'toolbar' }, h('h2', { class: 'grow', style: 'flex:1' }, 'Agent sessions'), statusSel,
      h('button', { onclick: sessionDialog }, '▶ New session')),
    search,
    h('table', {}, h('thead', {}, h('tr', {}, ['Status', 'Project', 'Task / session', 'Latest', 'Trigger', 'Updated'].map(x => h('th', {}, x)))), tbody),
    empty));
  search.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(draw, 150); });
  await draw();
  every(3000, draw);
}

// A task's session opens in the task's dialog, which brings the task's project into focus.
function openFromSessions(s) {
  if (s.task_id) openTaskDialog(s.task_id, s.id);
  else location.hash = sessionHref(s);
}

function sessionHref(s) {
  return s.task_id ? `#/task/${s.task_id}/s/${s.id}` : `#/session/${s.id}`;
}

// ---------- standalone session ----------

async function renderSession(id) {
  const data = await api('GET', `/api/sessions/${id}`);
  if (data.session.task_id) { location.hash = sessionHref(data.session); return; }
  const c = sessionComponent(data.session, data.messages);
  view.replaceChildren(h('div', { class: 'session-page' },
    h('div', { class: 'toolbar' },
      h('a', { href: '#/sessions', class: 'btn ghost small' }, '← Sessions'),
      h('span', { class: 'muted small grow', style: 'flex:1' }, data.session.workdir),
      h('button', { onclick: sessionDialog }, '▶ New session')),
    c.el));
  every(2000, async () => {
    c.drawLimits();
    const upd = await api('GET', `/api/sessions/${id}?after=${c.lastId()}`);
    if (upd.messages.length || upd.session.status !== c.session.status || upd.session.updated_at !== c.session.updated_at ||
      summaryChanged(upd.session, c.session)) {
      c.update(upd.session, upd.messages);
    }
  });
}

// opts.buildsOn: the task on screen; the new task builds on it (unless
// unlinked) and the session runs in its project.
async function sessionDialog(opts = {}) {
  if (!state.board) await loadBoard();
  const from = opts.buildsOn;
  const dlg = document.getElementById('dialog');
  const prompt = h('textarea', { rows: 6, placeholder: 'What should the agent do? Skills work too, e.g. /p-dev:review 123' });
  // Runs in the current project's directory, like its tasks' agents.
  const projectId = from ? from.project_id : state.projectId;
  const buildsOn = buildsOnPicker(from ? [from] : [], projectId);
  const where = h('p', { class: 'muted small' }, `Project ${projectName(projectId)} · ${taskWorkdir({ project_id: projectId })}`);
  const [model, modelList] = modelInput(recall('session.model'));
  const agentSel = agentSelect(recall('session.agent'), model, modelList);
  const mode = select(modeOptions(false), recall('session.mode') || state.meta.default_mode);
  // watch: the new task starts out watched (⌘⇧↵).
  const start = async (watch = false) => {
    if (!prompt.value.trim()) return;
    const s = await api('POST', '/api/sessions', { prompt: prompt.value, project_id: projectId, agent: agentSel.value, model: model.value, mode: mode.value, context_from: buildsOn.ids(), watched: watch, ready: true });
    remember('session.agent', agentSel.value);
    remember('session.model', model.value);
    remember('session.mode', mode.value);
    dlg.close();
    const next = s.id ? afterSessionStart(location.hash, s.id) : null;
    if (next) go(next);
    else toast(s.id ? `Task #${s.task_id} created, session started` : `Task #${s.task_id} created, its workflow started`);
  };
  submitOnCmdEnter([prompt], start);
  dlg.replaceChildren(h('h2', {}, 'New agent session'),
    h('label', {}, 'Prompt'), prompt,
    h('p', { class: 'muted small' }, 'A new task holds the session, ready: the prompt is the first message of its conversation. Its title is the first line of the prompt, its description the whole prompt.'),
    where,
    buildsOn.el,
    h('div', { class: 'row' },
      h('div', { class: 'grow' }, h('label', {}, 'Agent'), agentSel),
      h('div', { class: 'grow' }, h('label', {}, 'Model'), model, modelList),
      h('div', { class: 'grow' }, h('label', {}, 'Mode'), mode)),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg),
      h('button', { class: 'ghost', onclick: () => start(true) }, 'Start & watch', hint('⌘⇧↵')),
      h('button', { onclick: () => start() }, 'Start', hint('⌘↵'))));
  dlg.showModal();
  prompt.focus();
}

// A new session starts in the background: the Sessions list redraws with it, a
// standalone session's page opens it, and any other page stays as it is (null).
function afterSessionStart(hash, id) {
  if (/^#\/sessions\b/.test(hash)) return '#/sessions';
  if (/^#\/session\//.test(hash)) return `#/session/${id}`;
  return null;
}

// ---------- memory ----------

const sourceLabel = { user: 'edited by hand', agent: 'updated by an agent', note: 'note added' };

async function renderMemories() {
  if (!state.board) await loadBoard();
  const all = await api('GET', '/api/memories'); // the most recently used first
  const filter = h('input', { type: 'search', placeholder: 'Filter by words of the name, description or body…', value: recall('memory-filter') || '' });
  const tbody = h('tbody');
  const empty = h('p', { class: 'muted' });
  let seq = 0, timer = 0;
  const draw = async () => {
    const q = filter.value.trim(), n = ++seq;
    remember('memory-filter', q);
    const xs = q ? await api('GET', '/api/memories?q=' + encodeURIComponent(q)) : all;
    if (n !== seq) return;
    tbody.replaceChildren(...xs.map(m => h('tr', { class: 'clickable', onclick: () => { location.hash = `#/memory/${m.id}`; } },
      h('td', {}, m.name, m.description ? h('div', { class: 'muted small' }, m.description) : null),
      h('td', { class: 'muted small' }, m.tasks),
      h('td', { class: 'muted small', title: 'Its latest revision, or the latest activity in a session of a task linked to it' }, ago(m.last_used)))));
    empty.textContent = xs.length ? '' : all.length ? 'No memory has these words.' : 'No memories yet.';
  };
  filter.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(draw, 150); });
  view.replaceChildren(h('div', { class: 'panel', style: 'max-width:900px' },
    h('div', { class: 'toolbar' }, h('h2', { class: 'grow', style: 'flex:1' }, 'Memory'),
      h('button', { onclick: () => memoryDialog() }, '+ New memory')),
    h('p', { class: 'muted small' }, 'Lasting knowledge on a topic, kept across tasks. Link a memory to tasks: their agents read it with the task context, ' +
      'and after each turn a copy of the agent rewrites it with what the session found out. Every change is kept as a revision. ' +
      'A new task is suggested the memories on its topic.'),
    filter,
    h('table', {}, h('thead', {}, h('tr', {}, ['Memory', 'Tasks', 'Last used'].map(x => h('th', {}, x)))), tbody),
    empty));
  await draw();
  filter.focus();
}

// opts.task: link the new memory to this task, optionally writing it from
// the task's sessions so far; then done() instead of opening the memory.
function memoryDialog(opts = {}) {
  const { task, done } = opts;
  const dlg = document.getElementById('dialog');
  const name = h('input', { placeholder: 'e.g. Productive API', value: task ? task.title : '' });
  const description = h('input', { placeholder: 'What belongs in it — agents go by this' });
  const fill = h('input', { type: 'checkbox', checked: true });
  const create = async () => {
    if (!name.value.trim()) return;
    const m = await api('POST', '/api/memories', {
      name: name.value, description: description.value, ...(task ? { task_id: task.id, fill: fill.checked } : {}),
    });
    dlg.close();
    if (!task) { location.hash = `#/memory/${m.id}`; return; }
    toast(fill.checked ? `Memory ${m.name} linked; writing it from the task's sessions…` : `Memory ${m.name} linked`);
    done?.(m);
  };
  submitOnCmdEnter([name, description], create);
  dlg.replaceChildren(...[h('h2', {}, task ? `New memory for #${task.id}` : 'New memory'),
    h('label', {}, 'Name — the topic'), name, h('label', {}, 'About'), description,
    task ? h('label', { class: 'row' }, fill, h('span', {}, 'Write it from this task\'s agent sessions so far')) : null,
    h('div', { class: 'dialog-actions' }, cancelButton(dlg), h('button', { onclick: create }, 'Create', hint('⌘↵')))].filter(Boolean));
  dlg.showModal();
  name.focus();
  name.select();
}

async function renderMemory(id) {
  if (!state.board) await loadBoard();
  let data = await api('GET', `/api/memories/${id}`);
  let m = data.memory;
  let base = m.revision, loaded = m.body; // the revision and text the editor started from
  const save = patch => api('PATCH', `/api/memories/${id}`, patch).then(nm => { m = nm; return nm; });

  const name = h('input', { class: 'title-input', value: m.name, onchange: e => save({ name: e.target.value }) });
  const description = h('input', { value: m.description, placeholder: 'What belongs in it — agents go by this', onchange: e => save({ description: e.target.value }) });
  const body = h('textarea', { rows: 26, class: 'mono', placeholder: 'Markdown. Agents fill it in after their turns; you can write in it too.' }, m.body);
  const preview = h('div', { class: 'md memory-preview hidden' });
  const note = h('div', { class: 'muted small grow' });
  const dirty = () => body.value !== loaded;
  const drawNote = () => {
    note.textContent = base !== m.revision ? 'The memory changed while you were editing; reload to see it, or your save is refused.'
      : dirty() ? 'Unsaved changes' : '';
  };
  body.addEventListener('input', drawNote);
  const saveBody = async () => {
    await save({ body: body.value, base_revision: base });
    reloadBody();
    toast('Saved');
    reload();
  };
  const reloadBody = () => { body.value = loaded = m.body; base = m.revision; drawNote(); };
  submitOnCmdEnter([body], saveBody);
  const togglePreview = () => {
    const show = preview.classList.contains('hidden');
    if (show) preview.replaceChildren(...markdown(body.value));
    preview.classList.toggle('hidden', !show);
    body.classList.toggle('hidden', show);
  };

  const revisions = h('div');
  const tasks = h('div');
  const filling = h('div', { class: 'badge hidden' }, h('span', { class: 'pulse' }), 'being written from a task\'s sessions');
  const drawSide = () => {
    revisions.replaceChildren(...(data.revisions.length ? data.revisions.map((r, i) => h('div', { class: 'revision' },
      h('a', { href: '#', onclick: e => { e.preventDefault(); revisionDialog(r.id, i === 0, reload); } }, fmtTime(r.created_at)),
      h('div', { class: 'muted small' }, sourceLabel[r.source] || r.source,
        r.task_id ? [' · ', h('a', { href: r.session_id ? `#/task/${r.task_id}/s/${r.session_id}` : `#/task/${r.task_id}` }, `#${r.task_id}`)] : null)))
      : [h('p', { class: 'muted small' }, 'No revisions yet.')]));
    tasks.replaceChildren(...(data.tasks.length ? data.tasks.map(t => h('div', { class: 'link-ref' },
      h('a', { href: `#/task/${t.id}` }, `#${t.id} ${t.title}`), t.archived ? ' (archived)' : ''))
      : [h('p', { class: 'muted small' }, 'No task is linked to it yet; link it from a task.')]));
    filling.classList.toggle('hidden', !data.filling);
  };
  // Fetches the memory again; the editor follows unless it has unsaved changes.
  const reload = async () => {
    data = await api('GET', `/api/memories/${id}`);
    m = data.memory;
    if (!dirty() && base !== m.revision) reloadBody();
    drawNote();
    drawSide();
  };
  drawSide();
  every(5000, reload); // agents update it after their turns

  view.replaceChildren(h('div', { class: 'task-page' },
    h('div', { class: 'task-side' },
      h('div', { class: 'panel' },
        h('a', { href: '#/memory', class: 'btn ghost small' }, '← Memory'),
        name, h('label', {}, 'About'), description,
        h('div', { class: 'row', style: 'margin-top:14px' },
          h('button', { title: 'A new task linked to this memory: its agents read it and add to it', onclick: () => newTaskDialog({ memory: m }) },
            '+ Task on this topic')),
        h('div', { class: 'row', style: 'margin-top:14px' },
          h('span', { class: 'muted small grow' }, 'Created ' + fmtTime(m.created_at)),
          h('button', {
            class: 'danger', onclick: async () => {
              if (!confirm(`Delete memory ${m.name} with all its revisions?`)) return;
              await api('DELETE', `/api/memories/${id}`);
              location.hash = '#/memory';
            },
          }, 'Delete'))),
      h('div', { class: 'panel' }, h('h3', {}, 'Tasks'), tasks),
      h('div', { class: 'panel' }, h('h3', {}, 'Revisions'), filling, revisions)),
    h('div', { class: 'panel' },
      body, preview,
      h('div', { class: 'row', style: 'margin-top:8px' }, note,
        h('button', { class: 'ghost', onclick: reloadBody, title: 'Drop your changes and show the latest version' }, 'Reload'),
        h('button', { class: 'ghost', onclick: togglePreview }, 'Preview'),
        h('button', { onclick: saveBody }, 'Save', hint('⌘↵'))))));
}

// One revision as a diff to the one before, with a way back to it.
async function revisionDialog(revisionId, latest, done) {
  const data = await api('GET', `/api/memory-revisions/${revisionId}`);
  const r = data.revision;
  const dlg = document.getElementById('dialog');
  dlg.replaceChildren(h('h2', {}, 'Revision of ' + fmtTime(r.created_at)),
    h('p', { class: 'muted small' }, (sourceLabel[r.source] || r.source) + '; the changes to the revision before.'),
    h('pre', { class: 'diff' }, data.diff.map(l => h('div', { class: { '+': 'diff-add', '-': 'diff-del' }[l.op] || '' }, l.op + ' ' + l.text))),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg),
      latest ? null : h('button', {
        title: 'Make this version the memory again, as a new revision',
        onclick: async () => {
          await api('POST', `/api/memory-revisions/${r.id}/restore`);
          dlg.close();
          toast('Restored');
          done();
        },
      }, 'Restore this version')));
  dlg.showModal();
}

// ---------- settings ----------

async function renderSettings() {
  const b = await loadBoard();
  const [settings, skills, kinds, prompts, workflows] = await Promise.all([api('GET', '/api/settings'), api('GET', '/api/skills'),
    api('GET', '/api/kinds'), api('GET', '/api/session-prompts'), api('GET', '/api/workflows')]);
  state.skills = skills;
  const rerender = () => renderSettings();

  const projects = h('div', { class: 'panel' }, h('h2', {}, 'Projects'),
    h('p', { class: 'muted small' }, 'Each project has its own tasks; pick one at the top. Workflows and auto-archive apply to all of them. ' +
      "Agents on a project's tasks run in its directory unless the task or session picks another. " +
      'Its workspace (Work, Private, …) decides where its channels show in Channels.'),
    b.projects.map((p, i) => {
      const name = h('input', { value: p.name });
      const color = h('input', { type: 'color', value: p.color || '#888888', style: 'width:42px;padding:2px' });
      const workdir = localWorkdirSelect(p, `App default (${state.meta.workdir})`, { title: 'Default working directory for agents' });
      const workspace = h('input', { value: p.workspace || 'Work', list: 'project-workspaces', style: 'width:110px', title: 'Workspace: Channels shows one workspace\'s channels at a time' });
      const saveProject = async () => {
        try {
          await api('PATCH', `/api/projects/${p.id}`, { name: name.value, color: color.value, workdir: workdir.value, workspace: workspace.value });
        } catch {
          rerender(); // back to what is saved
          return;
        }
        loadBoard();
      };
      name.addEventListener('change', saveProject);
      color.addEventListener('change', saveProject);
      workdir.addEventListener('change', saveProject);
      workspace.addEventListener('change', saveProject);
      const move = async d => {
        const ids = b.projects.map(x => x.id);
        [ids[i], ids[i + d]] = [ids[i + d], ids[i]];
        await api('POST', '/api/projects/reorder', { ids });
        rerender();
      };
      return h('div', { style: 'margin-bottom:10px' },
        h('div', { class: 'row' }, color, h('div', { class: 'grow' }, name), workspace, h('div', { class: 'grow' }, workdir),
          h('button', { class: 'ghost', disabled: i === 0, onclick: () => move(-1) }, '↑'),
          h('button', { class: 'ghost', disabled: i === b.projects.length - 1, onclick: () => move(1) }, '↓'),
          h('button', {
            class: 'danger', title: 'Only a project without tasks (archived ones included) can be deleted',
            onclick: async () => { await api('DELETE', `/api/projects/${p.id}`); rerender(); },
          }, 'Delete')));
    }),
    h('datalist', { id: 'project-workspaces' }, [...new Set(b.projects.map(p => p.workspace || 'Work'))].map(w => h('option', { value: w }))),
    h('input', {
      placeholder: '+ New project (Enter)', onkeydown: async e => {
        if (e.key === 'Enter' && e.target.value.trim()) { await api('POST', '/api/projects', { name: e.target.value }); rerender(); }
      },
    }));

  const fKey = h('input', { placeholder: 'key, e.g. figma' });
  const fLabel = h('input', { placeholder: 'Label' });
  const fType = select([['url', 'Link'], ['text', 'Text']], 'url');
  const fields = h('div', { class: 'panel' }, h('h2', {}, 'Task fields'),
    h('p', { class: 'muted small' }, 'Extra attributes every task can have: links to Productive, PRs, Slack threads… The url fields productive, pull_request and slack fill themselves from a link of their kind in the task\'s description, and pull_request from the PR an agent opens.'),
    h('table', {}, h('tbody', {}, b.fields.map(f => h('tr', {},
      h('td', {}, h('code', {}, f.key)), h('td', {}, f.label), h('td', { class: 'muted' }, f.type),
      h('td', {}, h('button', {
        class: 'danger small', onclick: async () => {
          if (confirm(`Delete field ${f.key} and its values on all tasks?`)) { await api('DELETE', `/api/fields/${f.key}`); rerender(); }
        },
      }, 'Delete')))))),
    h('div', { class: 'row', style: 'margin-top:10px' }, h('div', { class: 'grow' }, fKey), h('div', { class: 'grow' }, fLabel), fType,
      h('button', { onclick: async () => { await api('POST', '/api/fields', { key: fKey.value, label: fLabel.value, type: fType.value }); rerender(); } }, 'Add')));

  view.replaceChildren(h('div', { style: 'max-width:900px' }, projects, workdirsPanel(settings.workdirs, rerender), workflowsPanel(workflows, kinds, skills, b, rerender),
    skillsPanel(skills, b, rerender), sessionPromptsPanel(prompts, b.projects, rerender), archivePanel(settings), fields,
    kindsPanel(kinds, rerender)));
}

// kindsPanel lists the task kinds, to add one or delete one: task and
// reminder can't be, nor one a (switched-off) transition rule or skill automation from before workflows is for.
function kindsPanel(kinds, rerender) {
  const name = h('input', { placeholder: 'kind, e.g. bug' });
  const add = async () => {
    if (!name.value.trim()) return;
    state.meta.kinds = (await api('POST', '/api/kinds', { name: name.value })).map(k => k.name);
    rerender();
  };
  name.addEventListener('keydown', e => { if (e.key === 'Enter') add(); });
  const del = async k => {
    const tasks = k.tasks ? ` Its ${k.tasks === 1 ? 'task becomes' : k.tasks + ' tasks become'} kind task.` : '';
    if (!confirm(`Delete kind ${k.name}?${tasks}`)) return;
    state.meta.kinds = (await api('DELETE', `/api/kinds/${encodeURIComponent(k.name)}`)).map(k => k.name);
    rerender();
  };
  const uses = k => [k.tasks && `${k.tasks} task${k.tasks === 1 ? '' : 's'}`, k.rules && `${k.rules} rule${k.rules === 1 ? '' : 's'}`,
    k.automations && `${k.automations} skill automation${k.automations === 1 ? '' : 's'}`].filter(Boolean).join(', ');
  return h('div', { class: 'panel' }, h('h2', {}, 'Task kinds'),
    h('p', { class: 'muted small' }, 'What a task is; each kind has a workflow (see Workflows). ' +
      'Deleting a kind makes its tasks kind task; task and reminder can\'t be deleted, nor a kind a switched-off rule or skill automation from before workflows is for.'),
    h('table', {}, h('tbody', {}, kinds.map(k => h('tr', {},
      h('td', {}, kindBadge(k.name) || h('span', { class: 'badge' }, k.name)),
      h('td', { class: 'muted small' }, uses(k)),
      h('td', {}, k.built_in ? h('span', { class: 'muted small' }, 'built in') : h('button', { class: 'danger small', onclick: () => del(k) }, 'Delete')))))),
    h('div', { class: 'row', style: 'margin-top:10px' }, h('div', { class: 'grow' }, name), h('button', { onclick: add }, 'Add')));
}

// ---------- workflows ----------

// A task's workflow under way on its card: the phase it is in and how it goes.
const stepTypes = [['conversation', 'Conversation (with you)'], ['skill', 'Skill'], ['command', 'Command'], ['gate', 'Gate (you approve)']];

// One step of a workflow in words, for Settings.
function stepLabel(st, skills) {
  const skill = id => (skills.find(s => s.id === id) || {}).name || '?';
  const what = st.type === 'skill' ? 'skill ' + skill(st.skill_id) : st.type === 'command' ? st.command
    : st.type === 'conversation' ? (st.skill_id ? 'conversation with skill ' + skill(st.skill_id) : 'conversation with you') : 'your approval';
  const fix = st.fixer_skill_id ? ` · fixer ${skill(st.fixer_skill_id)}, ${st.max_rounds} rounds` : '';
  return `${st.name} (${what}${fix})`;
}

// workflowsPanel lists the task kinds, each with its workflow: its own, to edit or delete, or the
// built-in Conversation, to customize.
function workflowsPanel(workflows, kinds, skills, b, rerender) {
  const byKind = Object.fromEntries(workflows.map(w => [w.kind, w]));
  return h('div', { class: 'panel workflows-panel' }, h('h2', {}, 'Workflows'),
    h('p', { class: 'muted small' }, 'Every task goes through its kind\'s workflow once you mark it Ready; a kind without one of its own talks it through with you ' +
      '(the built-in Conversation: an agent session, turn by turn, until you finish it). The steps of a phase run side by side; the next phase starts once all of them pass. ' +
      'A failed step\'s fixer runs, then the phase again, up to its rounds; what is left waits for you. When the last phase passes, the task waits for your Approve. ' +
      'A task in progress keeps the workflow as it was when it started.'),
    h('table', {}, h('tbody', {}, kinds.map(k => {
      const w = byKind[k.name];
      const own = w && !w.builtin;
      return h('tr', {},
        h('td', {}, kindBadge(k.name) || h('span', { class: 'badge' }, k.name)),
        h('td', { class: 'small' }, own ? [h('div', {}, w.name),
          h('ol', { class: 'wf-phases' }, w.phases.map(p => h('li', {}, h('b', {}, p.name), ': ', p.steps.map(st => stepLabel(st, skills)).join(' ‖ '))))]
          : h('span', { class: 'muted' }, 'Conversation (built-in)')),
        h('td', {}, own ? [h('button', { class: 'ghost small', onclick: () => workflowDialog(w, k.name, skills, b, rerender) }, 'Edit'), ' ',
          h('button', {
            class: 'danger small', onclick: async () => {
              if (!confirm(`Delete the workflow of ${k.name}? Its tasks talk it through (the built-in Conversation) from now on; those under way go on with their copy.`)) return;
              await api('DELETE', `/api/workflows/${encodeURIComponent(k.name)}`);
              rerender();
            },
          }, 'Delete')]
          : h('button', { class: 'ghost small', onclick: () => workflowDialog(null, k.name, skills, b, rerender) }, 'Customize')));
    }))));
}

// workflowDialog edits a kind's workflow: its phases and their steps, in order (↑ ↓). A new one starts
// as the built-in Conversation.
function workflowDialog(wf, kind, skills, b, done) {
  const w = wf ? JSON.parse(JSON.stringify(wf))
    : { name: kind, phases: [{ name: 'Conversation', steps: [{ name: 'Conversation', type: 'conversation' }] }] };
  const dlg = document.getElementById('dialog');
  const name = h('input', { value: w.name });
  const skillOpts = none => [['', none], ...skills.map(s => [s.id, s.name])];
  const phasesEl = h('div', { class: 'wf-editor' });
  const swap = (list, i, d) => { [list[i], list[i + d]] = [list[i + d], list[i]]; draw(); };
  const num = v => v === '' ? null : Number(v);
  const stepEl = (p, st, i) => {
    const field = (el, key, conv = x => x) => { el.addEventListener('change', () => { st[key] = conv(el.value); }); return el; };
    const type = select(stepTypes, st.type, { onchange: e => { st.type = e.target.value; draw(); } });
    const body = st.type === 'skill' ? [h('label', {}, 'Skill'), field(select(skillOpts('Pick a skill'), st.skill_id ?? ''), 'skill_id', num)]
      : st.type === 'conversation' ? [h('label', {}, 'Skill its session starts with (optional)'), field(select(skillOpts('None: the task with its context'), st.skill_id ?? ''), 'skill_id', num),
        h('p', { class: 'muted small' }, 'An agent session you talk with, turn by turn; it passes when you finish the conversation on the task.')]
      : st.type === 'command' ? [h('label', {}, 'Command (sh -c in the task\'s directory; exit 0 passes). Template vars, shell-quoted: {{.Task.ID}}, {{.Fields.pull_request}}'),
        field(h('input', { class: 'mono', value: st.command || '', placeholder: 'verify check --pr {{.Fields.pull_request}} --task {{.Task.ID}} --gate --format agent' }), 'command'),
        h('label', {}, 'Timeout, seconds'), field(h('input', { type: 'number', min: 1, value: st.timeout_seconds || 600 }), 'timeout_seconds', Number),
        h('label', {}, 'Exit codes that fail (comma-separated; another non-zero code needs you, no fixer). Empty: every non-zero code fails'),
        field(h('input', { class: 'mono', value: (st.fail_codes || []).join(', '), placeholder: '1' }), 'fail_codes',
          v => v.split(',').map(x => x.trim()).filter(Boolean).map(Number))]
      : [h('p', { class: 'muted small' }, 'Waits until you approve or reject it on the task.')];
    const fixer = st.type === 'gate' || st.type === 'conversation' ? null : h('div', { class: 'row' },
      h('div', { class: 'grow' }, h('label', {}, 'Fixer — runs on a fail with the findings'), field(select(skillOpts('No fixer: a fail needs you'), st.fixer_skill_id ?? ''), 'fixer_skill_id', num)),
      h('div', {}, h('label', {}, 'Rounds'), field(h('input', { type: 'number', min: 1, value: st.max_rounds || 3, style: 'width:70px' }), 'max_rounds', Number)));
    return h('div', { class: 'wf-step' },
      h('div', { class: 'row' }, h('div', { class: 'grow' }, field(h('input', { value: st.name, placeholder: 'Step name' }), 'name')), type,
        h('button', { class: 'ghost small', disabled: i === 0, onclick: () => swap(p.steps, i, -1) }, '↑'),
        h('button', { class: 'ghost small', disabled: i === p.steps.length - 1, onclick: () => swap(p.steps, i, 1) }, '↓'),
        h('button', { class: 'ghost small', title: 'Remove the step', onclick: () => { p.steps.splice(i, 1); draw(); } }, '✕')),
      body, fixer);
  };
  const draw = () => phasesEl.replaceChildren(...w.phases.map((p, i) => h('div', { class: 'wf-phase' },
    h('div', { class: 'row' }, h('b', {}, `${i + 1}.`),
      h('div', { class: 'grow' }, h('input', { value: p.name, placeholder: 'Phase name', onchange: e => { p.name = e.target.value; } })),
      h('button', { class: 'ghost small', disabled: i === 0, onclick: () => swap(w.phases, i, -1) }, '↑'),
      h('button', { class: 'ghost small', disabled: i === w.phases.length - 1, onclick: () => swap(w.phases, i, 1) }, '↓'),
      h('button', { class: 'ghost small', title: 'Remove the phase', onclick: () => { w.phases.splice(i, 1); draw(); } }, '✕')),
    p.steps.map((st, j) => stepEl(p, st, j)),
    h('button', { class: 'ghost small', onclick: () => { p.steps.push({ name: '', type: 'skill', max_rounds: 3 }); draw(); } }, '+ Add step (runs beside the others)'))),
  h('button', { class: 'ghost small', onclick: () => { w.phases.push({ name: `Phase ${w.phases.length + 1}`, steps: [] }); draw(); } }, '+ Add phase'));
  draw();
  dlg.replaceChildren(h('h2', {}, `Workflow for ${kind} tasks`),
    h('label', {}, 'Name'), name,
    h('label', {}, 'Phases, in order'), phasesEl,
    h('div', { class: 'dialog-actions' }, cancelButton(dlg),
      h('button', {
        onclick: async () => {
          w.name = name.value;
          await api('PUT', `/api/workflows/${encodeURIComponent(kind)}`, w);
          dlg.close();
          done();
        },
      }, 'Save')));
  dlg.showModal();
}

const stepStatusText = {
  pending: 'pending', running: 'running', pass: '✓ pass', fail: '✕ fail', needs_you: '✋ needs you', fixing: '🔧 fixing',
  skipped: '↷ skipped', approved: '✓ approved', rejected: '✕ rejected', waiting: '💬 your turn',
};

// workflowPanel is the task's workflow as a pipeline: its phases and their steps with their status, round,
// sessions and a command's output, and the controls: Stop, Continue, Skip, Finish conversation, Approve and
// Reject. A task without a run shows nothing here: Ready starts it. changed runs after a control.
function workflowPanel(taskId, initial, { openSession, changed }) {
  const el = h('div', { class: 'panel workflow-pipeline' });
  let shown = '';
  let latest = initial;
  const act = async (method, path, body) => { await api(method, path, body); await reload(); if (changed) changed(); };
  const draw = wf => {
    const run = wf.run;
    latest = wf;
    if (!run) { el.replaceChildren(); el.classList.add('hidden'); return; }
    el.classList.remove('hidden');
    const active = run && (run.status === 'running' || run.status === 'needs_you');
    const controls = h('div', { class: 'row' },
      active && run.status === 'needs_you' ? h('button', { class: 'small', title: 'Run the steps of this phase that have not passed again, rounds from 0', onclick: () => act('POST', `/api/tasks/${taskId}/workflow/resume`) }, 'Continue') : null,
      active ? h('button', { class: 'ghost small', onclick: () => { if (confirm('Stop the workflow? Its running sessions and commands are stopped and the task goes back to the backlog.')) act('POST', `/api/tasks/${taskId}/workflow/stop`); } }, 'Stop') : null);
    const sessionLink = (id, label) => id ? h('a', { href: '#', onclick: e => { e.preventDefault(); openSession(id); } }, label) : null;
    const phases = run.workflow.phases.map((p, i) => {
      const steps = run.steps.filter(st => st.phase === i);
      const where = i < run.phase ? 'past' : i === run.phase ? 'current' : 'next';
      return h('div', { class: 'wf-run-phase ' + where },
        h('div', { class: 'wf-run-phase-name' }, `${i + 1}. ${p.name}`, i === run.phase && run.round ? h('span', { class: 'muted small' }, ` · fix round ${run.round}`) : null),
        steps.map(st => {
          const def = p.steps.find(d => d.id === st.step_id) || { name: st.step_id, type: '' };
          const passed = ['pass', 'skipped', 'approved'].includes(st.status);
          const current = active && i === run.phase;
          const gateWaits = current && def.type === 'gate' && st.status === 'pending';
          const talking = current && def.type === 'conversation' && !passed;
          return h('div', { class: 'wf-run-step status-' + st.status },
            h('div', { class: 'row' },
              h('span', { class: 'badge step-' + st.status }, stepStatusText[st.status] || st.status),
              h('span', { class: 'grow' }, def.name, h('span', { class: 'muted small' }, ' · ' + def.type),
                def.fixer_skill_id && i === run.phase ? h('span', { class: 'muted small' }, ` · rounds ${run.round}/${def.max_rounds}`) : null),
              sessionLink(st.session_id, 'session'),
              st.session_id && st.session_duration_ms ? h('span', { class: 'muted small', title: 'How long the step\'s session worked: its finished turns summed' }, '⏱ ' + fmtDuration(st.session_duration_ms)) : null,
              sessionLink(st.fixer_session_id, 'fixer'),
              gateWaits ? h('button', { class: 'small', onclick: () => act('POST', `/api/workflow-steps/${st.id}/approve`, {}) }, 'Approve') : null,
              gateWaits ? h('button', {
                class: 'ghost small', onclick: () => {
                  const comment = prompt('Reject — why? (goes to the thread)');
                  if (comment !== null) act('POST', `/api/workflow-steps/${st.id}/reject`, { comment });
                },
              }, 'Reject') : null,
              talking ? h('button', { class: 'small', title: 'The conversation is over: the workflow goes on', onclick: () => act('POST', `/api/workflow-steps/${st.id}/finish`, {}) }, 'Finish conversation') : null,
              current && !passed && !talking ? h('button', { class: 'ghost small', title: 'Count it as passed', onclick: () => act('POST', `/api/workflow-steps/${st.id}/skip`, {}) }, 'Skip') : null),
            st.summary ? h('div', { class: 'muted small' }, st.summary) : null,
            st.output ? h('details', { class: 'wf-output' }, h('summary', {}, `Output${st.exit_code != null ? ' (exit ' + st.exit_code + ')' : ''}`),
              h('pre', { class: 'mono' }, st.output)) : null);
        }));
    });
    const status = run.status === 'needs_you' ? '✋ needs you' : run.status;
    const worked = run.steps.reduce((sum, st) => sum + (st.session_id ? st.session_duration_ms || 0 : 0), 0);
    el.replaceChildren(
      h('div', { class: 'row' }, h('h3', { class: 'grow' }, `Workflow ${run.workflow.name}`, h('span', { class: 'muted small' }, ` · phase ${Math.min(run.phase + 1, run.workflow.phases.length)}/${run.workflow.phases.length} · ${status}`),
        worked ? h('span', { class: 'muted small', title: 'How long the steps\' sessions worked, summed (fixers left out)' }, ` · ⏱ ${fmtDuration(worked)}`) : null), controls),
      ...[run.reason ? h('p', { class: run.status === 'needs_you' ? 'wf-reason needs' : 'wf-reason muted small' }, run.reason) : null].filter(Boolean),
      ...phases);
  };
  const reload = async () => {
    const wf = await api('GET', `/api/tasks/${taskId}/workflow`);
    const now = JSON.stringify(wf);
    if (now !== shown) { shown = now; draw(wf); if (changed) changed(); }
  };
  shown = JSON.stringify(initial);
  draw(initial);
  const active = () => !!(latest.run && (latest.run.status === 'running' || latest.run.status === 'needs_you'));
  return { el, reload, active };
}

// ---------- skills ----------

function skillsPanel(skills, b, rerender) {
  return h('div', { class: 'panel' },
    h('div', { class: 'row' }, h('h2', { class: 'grow' }, 'Skills'), h('button', { onclick: () => skillDialog(null, b, rerender) }, '+ Add skill')),
    h('p', { class: 'muted small' }, 'Instructions an agent applies: as a step of a workflow, or by hand from a task ("Run skill") or a session. ' +
      'A skill can keep the agent\'s reply as an artifact on the task.'),
    skills.length ? h('table', {}, h('thead', {}, h('tr', {}, ['Skill', 'Model', 'Artifact', ''].map(x => h('th', {}, x)))),
      h('tbody', {}, skills.map(sk => h('tr', {},
        h('td', {}, sk.name, sk.description ? h('div', { class: 'muted small' }, sk.description) : null),
        h('td', { class: 'muted small' }, sk.model || 'session\'s'),
        h('td', { class: 'muted small' }, sk.artifact ? 'kept' : '—'),
        h('td', {}, h('button', { class: 'ghost small', onclick: () => skillDialog(sk, b, rerender) }, 'Edit'), ' ',
          h('button', {
            class: 'danger small', onclick: async () => {
              if (confirm(`Delete skill ${sk.name}? Artifacts it made stay.`)) { await api('DELETE', `/api/skills/${sk.id}`); rerender(); }
            },
          }, 'Delete'))))))
      : h('p', { class: 'muted' }, 'No skills yet.'));
}

function skillDialog(skill, b, done) {
  skill = skill || { name: '', description: '', body: '', artifact: true, model: '' };
  const dlg = document.getElementById('dialog');
  const name = h('input', { value: skill.name, placeholder: 'e.g. Research summary' });
  const description = h('input', { value: skill.description, placeholder: 'What it is for' });
  const body = h('textarea', { rows: 14, class: 'mono' }, skill.body);
  const artifact = h('input', { type: 'checkbox', checked: skill.artifact });
  const [model, modelList] = modelInput(skill.model);
  model.placeholder = 'Model — the session\'s';
  dlg.replaceChildren(h('h2', {}, skill.id ? 'Edit skill' : 'New skill'),
    h('div', { class: 'row' }, h('div', { class: 'grow' }, h('label', {}, 'Name'), name),
      h('div', { class: 'grow' }, h('label', {}, 'Description'), description)),
    h('label', {}, 'Instructions — what the agent does with its session\'s work, e.g. the shape of a summary. ' +
      'Template vars: {{.Task.Title}}, {{.Task.ID}}, {{.Fields.pull_request}}, {{.Context}}'),
    body,
    h('label', {}, 'Model for the skill\'s turn, e.g. fable — empty keeps the session\'s model'), model, modelList,
    h('label', { class: 'row', style: 'margin-top:8px' }, artifact, 'Keep the agent\'s reply as an artifact on the task'),
    h('div', { class: 'dialog-actions' },
      cancelButton(dlg),
      h('button', {
        onclick: async () => {
          const out = { name: name.value, description: description.value, body: body.value, artifact: artifact.checked, model: model.value };
          await api(skill.id ? 'PATCH' : 'POST', skill.id ? `/api/skills/${skill.id}` : '/api/skills', out);
          dlg.close();
          done();
        },
      }, 'Save')));
  dlg.showModal();
  name.focus();
}

// The task's artifacts, newest first; reload() fetches them again.
// ---------- PR review ----------

const reviewStateText = { generating: 'Generiram…', failed: 'Generiranje nije uspjelo' };

// The task's PR review buttons, only for a task with a pull_request field. Novi review starts a new
// review and stays in the task: while the latest one is generating (polled through `every`) it shows
// Generiram… with its session, and Novi review waits. Otvori review opens the latest ready review.
function reviewButtons(task, reviews, every) {
  if (!task.fields || !task.fields.pull_request) return null;
  let list = reviews || [];
  const el = h('div', { class: 'review-buttons' });
  const generating = () => list[0] && list[0].status === 'generating';
  const draw = () => {
    const ready = list.find(r => r.status === 'ready');
    const latest = list[0];
    const state = latest && reviewStateText[latest.status];
    el.replaceChildren(
      h('label', {}, 'PR review'),
      h('div', { class: 'row' },
        ready ? h('a', { class: 'btn small', href: `#/review/${ready.id}` }, 'Otvori review') : null,
        h('button', {
          class: 'ghost small', disabled: generating(),
          title: 'Agent sesija na tasku napravi novi review PR-a; stari ostaju',
          onclick: async () => {
            await api('POST', `/api/tasks/${task.id}/reviews`);
            list = await api('GET', `/api/tasks/${task.id}/reviews`);
            draw();
          },
        }, 'Novi review'),
        state ? h('span', { class: 'muted small review-gen-state' }, state,
          latest.session_id ? [' — ', h('a', { href: sessionHref({ task_id: task.id, id: latest.session_id }) }, `sesija #${latest.session_id}`)] : null) : null));
  };
  if (every) every(3000, async () => {
    if (!generating()) return;
    list = await api('GET', `/api/tasks/${task.id}/reviews`);
    if (list[0] && list[0].status === 'ready') toast('Review je gotov');
    draw();
  });
  draw();
  return el;
}

// A file's extension for the review's filter: what follows the last dot of its base name, lowercase
// ('' for none: Makefile).
function fileExt(path) {
  const base = path.split('/').pop();
  const i = base.lastIndexOf('.');
  return i < 0 ? '' : base.slice(i + 1).toLowerCase();
}

const reviewQKey = (path, side, line) => `${path}|${side}|${line}`;

const reviewVerdicts = [
  { event: 'approve', label: 'Approve', cls: 'small', done: 'Odobreno' },
  { event: 'comment', label: 'Comment', cls: 'ghost small', done: 'Komentirano' },
  { event: 'request_changes', label: 'Request changes', cls: 'danger small', done: 'Zatražene izmjene' },
];

// The box that posts the user's review of the PR to GitHub: a message and Approve, Comment or Request
// changes, each asking first since it is public. Comment and Request changes need the message. What was
// posted shows under it until the page is left.
function reviewSubmitBox(r) {
  const body = h('textarea', { class: 'review-submit-body', rows: 3, placeholder: 'Poruka uz review (Markdown; za Approve nije obavezna)…' });
  const err = h('div', { class: 'q-error hidden' });
  const done = h('div', { class: 'small review-submitted' });
  const buttons = reviewVerdicts.map(v => h('button', { class: v.cls, onclick: () => submit(v) }, v.label));
  async function submit(v) {
    const text = body.value.trim();
    err.classList.add('hidden');
    if (!text && v.event !== 'approve') {
      err.replaceChildren(`${v.label} treba poruku.`);
      err.classList.remove('hidden');
      return;
    }
    if (!confirm(`${v.label} na GitHubu za ${r.pr_url}?` + (text ? `\n\n${text}` : ''))) return;
    buttons.forEach(b => { b.disabled = true; });
    try {
      await api('POST', `/api/reviews/${r.id}/submit`, { event: v.event, body: text });
      body.value = '';
      toast(`${v.done} na GitHubu`);
      done.append(h('div', {}, `✓ ${v.done}`, text ? `: ${text}` : ''));
    } catch (e) {
      err.replaceChildren(e.message);
      err.classList.remove('hidden');
    } finally {
      buttons.forEach(b => { b.disabled = false; });
    }
  }
  return h('div', { class: 'review-submit' }, body,
    h('div', { class: 'row' }, h('span', { class: 'muted small grow' }, 'Objavi review na GitHubu'), buttons), err, done);
}

// ---- PlainLang specs on the review page ----

const isSpecFile = f => fileExt(f.path) === 'plain';

const specSectionNames = {
  'definitions': 'Definicije', 'implementation reqs': 'Implementacijski zahtjevi',
  'test reqs': 'Test zahtjevi', 'functional specs': 'Funkcionalne specifikacije',
};

// A spec's lines with the PR's change in place, each {t, old, new, text} as a diff line: the head content
// (src) with the hunks' lines where they are, removed ones too, numbered on both sides. Without src only
// the hunks, with a {t: 'gap', n} between them for the lines the diff leaves out.
function specLines(f, src) {
  const hunks = f.hunks.map(hk => {
    const m = /^@@ -(\d+)(?:,\d+)? \+(\d+)/.exec(hk.header) || [0, 1, 1];
    return { old: Number(m[1]), new: Number(m[2]), lines: hk.lines.filter(l => l.t !== '\\') };
  });
  const out = [];
  let o = 0, n = 0; // the last old and new line emitted
  if (src == null) {
    hunks.forEach(hk => {
      const skip = Math.max(hk.new - 1 - n, hk.old - 1 - o);
      if (skip > 0) out.push({ t: 'gap', n: skip });
      hk.lines.forEach(l => { out.push(l); if (l.old) o = l.old; if (l.new) n = l.new; });
    });
    return out;
  }
  const text = src.split('\n');
  if (text.length && text.at(-1) === '') text.pop();
  const context = upto => { while (n < upto && n < text.length) { n++; o++; out.push({ t: ' ', old: o, new: n, text: text[n - 1] }); } };
  hunks.forEach(hk => {
    context(Math.max(hk.new - 1, n));
    hk.lines.forEach(l => { out.push(l); if (l.old) o = l.old; if (l.new) n = l.new; });
  });
  context(text.length);
  return out;
}

const isBlank = l => l.t !== 'gap' && l.text.trim() === '';
const isTop = l => l.t !== 'gap' && /^\S/.test(l.text);

// A spec split as PlainLang writes it: the frontmatter (between --- lines), then sections (***name***),
// each a list of items: a top-level bullet with its sub-bullets, nested ***acceptance tests*** and the
// > comments that go with it (> spec: §1.2 above it, > code: below). An item, a section or the
// frontmatter is changed when one of its lines is added or removed.
function parsePlain(lines) {
  const changed = ls => ls.some(l => l.t === '+' || l.t === '-');
  const spec = { front: [], sections: [] };
  let i = 0;
  if (lines.length && lines[0].t !== 'gap' && lines[0].text.trim() === '---') {
    spec.front.push(lines[0]);
    for (i = 1; i < lines.length; i++) {
      spec.front.push(lines[i]);
      if (lines[i].t !== 'gap' && lines[i].text.trim() === '---' && lines[i].t !== '-') { i++; break; }
    }
  }
  let sec = null, item = null, prevBlank = true;
  // A changed line's other version (- then +) does not make a second bullet.
  const hasBullet = (it, l) => it.lines.some(x => isTop(x) && /^- /.test(x.text) && (l.t === ' ' || x.t === ' ' || x.t === l.t));
  for (; i < lines.length; i++) {
    const l = lines[i];
    const m = isTop(l) && /^\*\*\*(.+?)\*\*\*\s*$/.exec(l.text);
    if (m) {
      sec = { name: m[1].trim(), head: l, items: [] };
      spec.sections.push(sec);
      item = null;
      prevBlank = true;
      continue;
    }
    if (!sec && isBlank(l)) continue;
    if (!sec) { sec = { name: '', head: null, items: [] }; spec.sections.push(sec); }
    if (l.t === 'gap') { sec.items.push({ gap: l.n, lines: [] }); item = null; prevBlank = true; continue; }
    const starts = isTop(l) && (prevBlank || !item ||
      ((/^- /.test(l.text) || /^>\s*spec:/.test(l.text)) && hasBullet(item, l)));
    if (starts) { item = { lines: [] }; sec.items.push(item); }
    if (item) item.lines.push(l);
    prevBlank = isBlank(l);
  }
  spec.sections.forEach(s => {
    s.items.forEach(it => {
      const solid = it.lines.filter(l => !isBlank(l));
      it.changed = changed(it.lines);
      it.state = !it.changed ? '' : solid.every(l => l.t === '+') ? 'added' : solid.every(l => l.t === '-') ? 'removed' : 'changed';
      it.ids = [...it.lines.map(l => /^>\s*spec:\s*(.+)$/.exec(l.text)).filter(Boolean).map(m => m[1].trim())];
      const first = it.lines.find(l => isTop(l) && /^- /.test(l.text) && l.t !== '-') || it.lines.find(l => isTop(l) && /^- /.test(l.text));
      it.first = first || null;
      const dm = first && /^-\s+:([^:\s]+):/.exec(first.text);
      it.defines = s.name === 'definitions' && dm ? dm[1] : null;
    });
    s.changed = changed(s.head ? [s.head] : []) || s.items.some(it => it.changed);
  });
  spec.frontChanged = changed(spec.front);
  return spec;
}

// Every concept defined in the PR's specs and the modules fetched with them: name → {path, item, text
// (the definition's line), subs (its sub-bullets), code (its > code: comments), changed, inPR}. A spec
// of the PR wins over the same module fetched as a dependency.
function conceptIndex(files, specs) {
  const index = new Map();
  const add = (path, lines, inPR) => parsePlain(lines).sections.forEach(s => s.items.forEach(it => {
    if (!it.defines || (index.has(it.defines) && index.get(it.defines).inPR && !inPR)) return;
    if (it.state === 'removed' && index.has(it.defines)) return;
    const live = it.lines.filter(l => l.t !== '-' || it.state === 'removed');
    const text = it.first.text.replace(/^-\s+/, '');
    const subs = live.filter(l => l !== it.first && /^\s+- /.test(l.text) && !/^\s+\*\*\*/.test(l.text)).map(l => l.text.trim().replace(/^- /, ''));
    const code = live.map(l => /^>\s*code:\s*(.+)$/.exec(l.text)).filter(Boolean).map(m => m[1].trim());
    index.set(it.defines, { name: it.defines, path, item: it, text, subs, code, changed: it.changed, removed: it.state === 'removed', inPR });
  }));
  Object.keys(specs).sort().forEach(p => {
    if (!(files || []).some(f => f.path === p)) add(p, specLines({ hunks: [] }, specs[p]), false);
  });
  (files || []).filter(isSpecFile).forEach(f => add(f.path, specLines(f, specs[f.path]), true));
  return index;
}

// A spec line's text with its parts marked: `code`, **bold**, :Concepts: (shown without the colons,
// explained on hover, a click goes to the definition) and §1.2 references to a spec of the same file.
function specText(text, ctx) {
  const out = [];
  text.split(/(`[^`]*`)/).forEach((part, i) => {
    if (i % 2) { out.push(h('code', {}, part.slice(1, -1))); return; }
    let last = 0;
    for (const m of part.matchAll(/:([A-Z][A-Za-z0-9+.\-_]*):|(§\d+(?:\.\d+)*)|\*\*([^*]+)\*\*/g)) {
      if (m.index > last) out.push(part.slice(last, m.index));
      last = m.index + m[0].length;
      if (m[1]) {
        const name = m[1];
        const known = ctx.index.has(name);
        if (!ctx.live) { out.push(h('span', { class: 'concept' + (known ? '' : ' unknown') }, name)); continue; }
        const el = h('span', {
          class: 'concept' + (known ? '' : ' unknown'), tabindex: '0',
          onmouseenter: () => ctx.tip.show(name, el), onmouseleave: () => ctx.tip.hide(),
          onfocus: () => ctx.tip.show(name, el), onblur: () => ctx.tip.hide(),
          onclick: e => { e.stopPropagation(); ctx.tip.hide(); ctx.reveal(name); },
        }, name);
        out.push(el);
      } else if (m[2]) {
        out.push(ctx.live && ctx.ref ? h('span', { class: 'spec-ref', onclick: e => { e.stopPropagation(); ctx.ref(m[2]); } }, m[2]) : h('span', { class: 'spec-ref' }, m[2]));
      } else {
        out.push(h('strong', {}, m[3]));
      }
    }
    if (last < part.length) out.push(part.slice(last));
  });
  return out;
}

// The hover card of a concept: its name, the review's Croatian explanation, its definition with
// sub-bullets and code, and the module it is defined in. One per page, moved to the concept hovered.
function conceptTip(index, concepts) {
  const el = h('div', { class: 'concept-tip hidden', role: 'tooltip' });
  const card = name => {
    const d = index.get(name);
    const where = d ? [d.inPR ? 'u PR-u: ' : 'iz importa: ', h('code', {}, d.path), d.removed ? ' (obrisana)' : d.changed ? ' (izmijenjena u PR-u)' : ''] : null;
    return [
      h('div', { class: 'tip-name' }, name),
      concepts[name] ? h('div', { class: 'tip-hr' }, concepts[name]) : null,
      d ? h('div', { class: 'tip-def' }, specText(d.text, { index, live: false })) : h('div', { class: 'muted' }, 'Nije definiran u PR-u ni u modulima koje importa.'),
      d && d.subs.length ? h('ul', { class: 'tip-subs' }, d.subs.slice(0, 8).map(t => h('li', {}, specText(t, { index, live: false })))) : null,
      d && d.code.length ? h('div', { class: 'tip-code small' }, 'kod: ', d.code.map((c, i) => [i ? ', ' : '', h('code', {}, c)])) : null,
      where ? h('div', { class: 'tip-where small muted' }, where) : null,
    ];
  };
  return {
    el, card,
    show(name, at) {
      el.replaceChildren(...card(name).flat().filter(Boolean));
      el.classList.remove('hidden');
      el.shown = name;
      if (at && at.getBoundingClientRect) {
        const r = at.getBoundingClientRect();
        const left = Math.max(8, Math.min(r.left, (globalThis.innerWidth || 1200) - 440));
        const below = r.bottom + 6 + 220 < (globalThis.innerHeight || 800);
        el.setAttribute('style', below ? `left:${left}px;top:${r.bottom + 6}px` : `left:${left}px;bottom:${(globalThis.innerHeight || 800) - r.top + 6}px`);
      }
    },
    hide() { el.classList.add('hidden'); el.shown = null; },
  };
}

// A .plain file as a spec: the frontmatter, then each section with its items. What the PR changed is
// open, the rest folded: an unchanged section to its header, a run of unchanged items to one "N
// nepromijenjenih" row, an unchanged item to its first line. Every line keeps its ? (and notes) through
// ctx.place. tools: Samo promjene (back to that) and Razmotaj sve; reveal(name) opens a definition.
function specView(f, src, fileCtx) {
  const lines = specLines(f, src);
  const spec = parsePlain(lines);
  const resets = []; // each fold's (all) => set it to its default, or open with all
  const byId = new Map(); // §id → open its item
  const byConcept = new Map(); // concept → open its definition
  const ctx = { index: fileCtx.index, tip: fileCtx.tip, live: true, reveal: fileCtx.reveal, ref: id => (byId.get(id) || (() => {}))() };

  const fold = (defaultOpen, head, body, onChange, caret = h('span', { class: 'caret' })) => {
    let open = false;
    const set = on => {
      open = on;
      caret.replaceChildren(on ? '▾' : '▸');
      body.classList.toggle('hidden', !on);
      if (onChange) onChange(on);
    };
    head.addEventListener('click', () => set(!open));
    resets.push(all => set(all || defaultOpen));
    set(defaultOpen);
    return { caret, set, isOpen: () => open };
  };

  const lineRow = (l, extraClass, pre, post) => {
    const side = l.t === '-' ? 'old' : 'new';
    const no = side === 'old' ? l.old : l.new;
    const place = fileCtx.place(f, side, no);
    const indent = (/^\s*/.exec(l.text)[0].length) / 2;
    const t = l.text.trim();
    let content;
    if (/^\*\*\*.+\*\*\*$/.test(t)) content = h('span', { class: 'spec-sub' }, specSectionNames[t.slice(3, -3).trim()] || t.slice(3, -3).trim());
    else if (/^>/.test(t)) {
      const m = /^>\s*(code|spec):\s*(.*)$/.exec(t);
      content = h('span', { class: 'spec-comment' }, m ? [m[1] === 'code' ? 'kod: ' : 'spec: ', m[1] === 'code' ? h('code', {}, m[2]) : m[2]] : t.replace(/^>\s*/, ''));
    } else if (/^- /.test(t)) content = [h('span', { class: 'bullet' }, '•'), h('span', { class: 'spec-txt' }, specText(t.slice(2), ctx))];
    else content = h('span', { class: 'spec-txt' }, specText(t, ctx));
    const row = h('div', { class: 'sl' + (l.t === '+' ? ' add' : l.t === '-' ? ' del' : '') + (place.noted ? ' noted' : '') + (extraClass ? ' ' + extraClass : '') },
      h('span', { class: 'n' }, l.old || ''), h('span', { class: 'n' }, l.new || ''),
      h('span', { class: 'sc', style: `padding-left:${8 + indent * 18}px` }, pre || null, content, post || null),
      place.acts);
    const wrap = h('div', { class: 'sl-wrap' }, row, place.after);
    wrap.row = row; // the line itself: a fold's click goes there, not to its notes or question box
    return wrap;
  };
  // A spec id is its item's badge: its line shows only when removed.
  const shown = ls => ls.filter(l => !isBlank(l) && !(l.t !== '-' && /^>\s*spec:/.test(l.text)));
  // In a new file everything is new: no badge or colour says so.
  const allNew = f.status === 'added';

  const stateLabel = { added: 'novo', removed: 'obrisano', changed: 'izmijenjeno' };
  const itemEl = it => {
    const rows = shown(it.lines);
    const head = it.first || rows[0];
    if (!head) return null;
    const rest = rows.filter(l => l !== head);
    const meta = h('span', { class: 'spec-meta' },
      it.ids.map(id => h('span', { class: 'badge spec-id' }, id)),
      it.state && !allNew ? h('span', { class: `badge spec-${it.state}` }, stateLabel[it.state]) : null);
    const el = h('div', { class: 'spec-item' + (it.state ? ' ' + it.state : '') });
    if (!rest.length) {
      el.append(lineRow(head, 'spec-head', [h('span', { class: 'caret' }), meta]));
      return el;
    }
    const body = h('div', { class: 'spec-item-body' }, rest.map(l => lineRow(l)));
    const more = h('span', { class: 'muted small spec-more' }, ` +${rest.length}`);
    const caret = h('span', { class: 'caret' });
    const row = lineRow(head, 'spec-head folding', [caret, meta], more);
    const fd = fold(it.changed, row.row, body, on => {
      el.classList.toggle('folded', !on);
      more.classList.toggle('hidden', on);
    }, caret);
    el.append(row, body);
    el.open = () => fd.set(true);
    return el;
  };

  // A run of unchanged items folds to one row; opening it shows them, each folded to its first line.
  const runEl = items => {
    const els = items.map(itemEl).filter(Boolean);
    if (!els.length) return null;
    const body = h('div', {}, els);
    const bar = h('div', { class: 'spec-run' });
    const fd = fold(false, bar, body);
    bar.append(fd.caret, ` ${els.length} ${els.length === 1 ? 'nepromijenjena stavka' : 'nepromijenjenih stavki'}`);
    const el = h('div', {}, bar, body);
    el.open = () => fd.set(true);
    items.forEach((it, i) => { it.run = el; it.el = els[i]; });
    return el;
  };

  const sectionEl = s => {
    const parts = [];
    let run = [];
    const flush = () => { if (run.length) parts.push(runEl(run)); run = []; };
    s.items.forEach(it => {
      if (it.gap) { flush(); parts.push(h('div', { class: 'spec-gap muted small' }, `⋯ ${it.gap} linija koje diff ne pokazuje`)); return; }
      if (it.changed) { flush(); it.el = itemEl(it); parts.push(it.el); } else run.push(it);
    });
    flush();
    const nChanged = s.items.filter(it => it.changed).length;
    const nItems = s.items.filter(it => !it.gap).length;
    const body = h('div', { class: 'spec-sec-body' }, parts);
    if (!s.head) return h('div', { class: 'spec-sec' }, body);
    const head = h('div', { class: 'spec-sec-head' + (s.head.t !== ' ' ? (s.head.t === '+' ? ' add' : ' del') : '') });
    const fd = fold(s.changed, head, body);
    head.append(...[fd.caret, h('span', { class: 'spec-sec-name' }, specSectionNames[s.name] || s.name),
      h('span', { class: 'muted small' }, ` ***${s.name}*** · ${nItems} ${nItems === 1 ? 'stavka' : 'stavki'}`),
      allNew ? null : nChanged ? h('span', { class: 'badge spec-changed' }, `${nChanged} izmj.`) : h('span', { class: 'muted small' }, ' · bez promjena')].filter(Boolean));
    const open = it => { fd.set(true); if (it.run) it.run.open(); if (it.el && it.el.open) it.el.open(); };
    s.items.forEach(it => {
      it.ids.forEach(id => byId.set(id, () => { open(it); flash(it.el); }));
      if (it.defines) byConcept.set(it.defines, () => { open(it); flash(it.el); });
    });
    return h('div', { class: 'spec-sec' }, head, body);
  };
  const flash = el => {
    if (!el) return;
    el.classList.add('flash');
    if (el.scrollIntoView) el.scrollIntoView({ block: 'center', behavior: 'smooth' });
    setTimeout(() => el.classList.remove('flash'), 1600);
  };

  let frontEl = null;
  if (spec.front.length) {
    const desc = spec.front.find(l => /^description:/.test(l.text) && l.t !== '-');
    const rows = h('div', { class: 'spec-front-body' }, shown(spec.front).filter(l => l.text.trim() !== '---' && l !== desc).map(l => lineRow(l)));
    const head = h('div', { class: 'spec-front-head' });
    const fd = fold(spec.frontChanged, head, rows);
    head.append(...[fd.caret, h('span', { class: 'spec-sec-name' }, 'Modul'),
      desc ? h('span', { class: 'spec-desc' }, ' ', specText(desc.text.replace(/^description:\s*/, ''), ctx)) : null,
      spec.frontChanged && !allNew ? h('span', { class: 'badge spec-changed' }, 'izmj.') : null].filter(Boolean));
    frontEl = h('div', { class: 'spec-front' }, head, rows);
  }

  const el = h('div', { class: 'spec-view' + (allNew ? ' all-new' : '') }, frontEl, spec.sections.map(sectionEl));
  const tools = h('span', { class: 'row spec-tools' },
    h('button', { class: 'ghost small', onclick: () => resets.forEach(r => r(false)) }, 'Samo promjene'),
    h('button', { class: 'ghost small', onclick: () => resets.forEach(r => r(true)) }, 'Razmotaj sve'));
  return { el, tools, spec, reveal: name => (byConcept.get(name) || (() => {}))() };
}

// The review page: the PR's summary, a chip per file extension that shows or hides its files, Otvori sve /
// Zatvori sve, and the files in reading order (ranked open, the rest folded), each with its diff and notes.
// Every diff line and file header has a ? that opens a box to ask the review's session about it; the box
// lists the questions asked there with their short answers, the full one a click away. Neither the filter
// nor the folds are kept: a reload starts from the defaults. update(data) takes fresh questions.
function reviewPage(data, others) {
  const r = data.review;
  const sessionHref = data.session ? `#/task/${r.task_id}/s/${data.session.id}` : null;
  const sessionLink = label => sessionHref ? h('a', { href: sessionHref }, label) : null;
  let questions = data.questions || [];
  const fullOpen = new Set(); // questions whose full answer is shown
  const boxes = new Map(); // key → redraw of an open question box
  const markers = new Map(); // key → redraws of the ? buttons there

  const header = h('div', { class: 'panel review-head' },
    h('div', { class: 'row' },
      h('h2', { class: 'grow' }, r.title || 'PR review'),
      h('button', {
        class: 'danger small', onclick: async () => {
          if (!confirm('Obrisati ovaj review i njegova pitanja?')) return;
          await api('DELETE', `/api/reviews/${r.id}`);
          toast('Review obrisan');
          location.hash = '#/board';
        },
      }, 'Obriši')),
    h('div', { class: 'muted small review-meta' },
      r.pr_url ? h('a', { href: r.pr_url, target: '_blank', rel: 'noopener' }, r.pr_url) : null,
      r.head_sha ? [' · head ', h('code', {}, r.head_sha.slice(0, 10))] : null,
      ' · ', fmtTime(r.created_at),
      ' · ', h('a', { href: `#/task/${r.task_id}` }, `task #${r.task_id}`),
      sessionHref ? [' · ', sessionLink(`sesija #${data.session.id}`)] : null),
    data.summary ? h('div', { class: 'md review-summary' }, markdown(data.summary)) : null,
    others && others.length > 1 ? h('div', { class: 'small review-others' }, 'Reviewi ovog taska: ',
      others.map((o, i) => [i ? ' · ' : '', o.id === r.id ? h('strong', {}, fmtTime(o.created_at))
        : h('a', { href: `#/review/${o.id}` }, fmtTime(o.created_at)), reviewStateText[o.status] ? ` (${reviewStateText[o.status]})` : ''])) : null,
    r.pr_url ? reviewSubmitBox(r) : null);

  if (r.status !== 'ready') {
    return {
      el: h('div', { class: 'review-page' }, header,
        h('div', { class: 'panel review-state' }, reviewStateText[r.status] || r.status, ' — ', sessionLink('otvori sesiju'))),
      update() {}, polls: () => r.status === 'generating',
    };
  }

  const qsAt = key => questions.filter(q => reviewQKey(q.path, q.side, q.line) === key);

  // The ? button at a line or file header: it shows how many questions were asked there.
  const askButton = (key, toggle) => {
    const b = h('button', { class: 'ghost small ask-btn', title: 'Pitaj agenta o ovome', onclick: e => { e.stopPropagation(); toggle(); } });
    const draw = () => {
      const n = qsAt(key).length;
      b.replaceChildren(...['?', n ? h('span', { class: 'pill' }, n) : null].filter(Boolean));
      b.classList.toggle('has-q', n > 0);
    };
    draw();
    markers.set(key, [...(markers.get(key) || []), draw]);
    return b;
  };

  const questionEl = q => {
    const parts = [h('div', { class: 'q-text' }, q.question)];
    if (q.status === 'pending') parts.push(h('div', { class: 'muted q-pending' }, 'Odgovaram…'));
    if (q.status === 'failed') {
      parts.push(h('div', { class: 'q-error' }, q.error || 'Nije uspjelo'),
        h('button', { class: 'ghost small', onclick: () => send(q.path, q.side, q.line, q.question) }, 'Pošalji ponovo'));
    }
    if (q.status === 'answered') {
      const shown = fullOpen.has(q.id);
      parts.push(h('div', { class: 'q-short' }, q.short_answer),
        h('button', {
          class: 'ghost small q-full-btn', onclick: () => {
            if (fullOpen.has(q.id)) fullOpen.delete(q.id); else fullOpen.add(q.id);
            redraw(reviewQKey(q.path, q.side, q.line));
          },
        }, shown ? 'Sakrij puni odgovor' : 'Puni odgovor'),
        shown ? h('div', { class: 'q-full' }, h('div', { class: 'md' }, markdown(q.full_answer)),
          h('div', { class: 'small' }, sessionLink('Otvori sesiju'))) : null);
    }
    return h('div', { class: 'q-item' }, parts);
  };

  const redraw = key => {
    (markers.get(key) || []).forEach(d => d());
    if (boxes.has(key)) boxes.get(key)();
  };

  async function send(path, side, line, question) {
    const q = await api('POST', `/api/reviews/${r.id}/questions`, { path, side, line, question });
    questions = [...questions, q];
    redraw(reviewQKey(path, side, line));
    return q;
  }

  // The box under a line or header: the input, then the questions asked there. Esc in the input closes it.
  const questionBox = (path, side, line, close) => {
    const key = reviewQKey(path, side, line);
    const input = h('input', { class: 'q-input', placeholder: line ? `Pitanje o liniji ${line}…` : 'Pitanje o cijelom fileu…' });
    const err = h('div', { class: 'q-error hidden' });
    const submit = async () => {
      const text = input.value.trim();
      if (!text) return;
      err.classList.add('hidden');
      try {
        await send(path, side, line, text);
        input.value = '';
      } catch (e) {
        err.replaceChildren(e.message);
        err.classList.remove('hidden');
      }
    };
    input.addEventListener('keydown', e => {
      if (e.key === 'Enter') { e.preventDefault(); return submit(); }
      if (e.key === 'Escape') { e.preventDefault(); close(); }
    });
    const list = h('div', { class: 'q-list' });
    const draw = () => list.replaceChildren(...qsAt(key).slice().reverse().map(questionEl));
    draw();
    boxes.set(key, draw);
    return { el: h('div', { class: 'q-box' }, h('div', { class: 'row' }, h('div', { class: 'grow' }, input), h('button', { class: 'small', onclick: submit }, 'Pitaj')), err, list), input };
  };

  // A slot that opens and closes the question box of its place.
  const boxSlot = (path, side, line) => {
    const slot = h('div', { class: 'q-slot' });
    let box = null;
    const toggle = () => {
      if (box) { slot.replaceChildren(); box = null; boxes.delete(reviewQKey(path, side, line)); return; }
      box = questionBox(path, side, line, toggle);
      slot.replaceChildren(box.el);
      if (box.input.focus) box.input.focus();
    };
    return { slot, toggle };
  };

  // The agent's notes (classes, methods, lines) are hidden at first; each place's note button shows
  // and hides its notes.
  const kindLetter = a => ({ class: 'C', method: 'M' }[a.kind] || 'i');
  const annEl = a => h('div', { class: `ann ann-${a.kind || 'line'}` },
    h('span', { class: 'ann-kind' }, kindLetter(a)), ' ', markdown(a.text));
  const noteToggle = (label, title, els) => {
    const b = h('button', { class: 'ghost small note-btn', title });
    let on = false;
    const draw = () => {
      b.replaceChildren(label);
      b.classList.toggle('on', on);
      els.forEach(el => el.classList.toggle('hidden', !on));
    };
    b.addEventListener('click', e => { e.stopPropagation(); on = !on; draw(); });
    draw();
    return b;
  };

  // What a line of a file has beside its text: its note button and ?, and under it its notes and question box.
  const linePlace = (f, side, no) => {
    const { slot, toggle } = boxSlot(f.path, side, no);
    const here = f.annotations.filter(a => a.side === side && a.line === no);
    const anns = here.map(annEl);
    return {
      noted: here.length > 0,
      acts: h('span', { class: 'acts' },
        here.length ? noteToggle([...new Set(here.map(kindLetter))].join(''), 'Prikaži / sakrij bilješku', anns) : null,
        askButton(reviewQKey(f.path, side, no), toggle)),
      after: [anns, slot],
    };
  };

  const lineEl = (f, l) => {
    if (l.t === '\\') return h('div', { class: 'dl meta' }, h('span', { class: 'n' }), h('span', { class: 'n' }), h('span', { class: 'c' }, '\\' + l.text), h('span'));
    const side = l.t === '-' ? 'old' : 'new';
    const place = linePlace(f, side, side === 'old' ? l.old : l.new);
    return h('div', { class: 'dl-wrap' },
      h('div', { class: 'dl' + (l.t === '+' ? ' add' : l.t === '-' ? ' del' : '') + (place.noted ? ' noted' : '') },
        h('span', { class: 'n' }, l.old || ''), h('span', { class: 'n' }, l.new || ''),
        h('span', { class: 'c' }, (l.t === ' ' ? ' ' : l.t) + l.text),
        place.acts),
      place.after);
  };

  const fileBody = f => {
    const shown = new Set();
    f.hunks.forEach(hk => hk.lines.forEach(l => {
      if (l.t === '-') shown.add(`old|${l.old}`); else if (l.t !== '\\') shown.add(`new|${l.new}`);
    }));
    const orphans = f.annotations.filter(a => !shown.has(`${a.side}|${a.line}`));
    return h('div', { class: 'review-file-body' },
      orphans.length ? (() => {
        const list = h('div', { class: 'review-orphans small' }, orphans.map(a => `${a.side} ${a.line}: ${a.text}`).join('; '));
        return [h('div', { class: 'small' }, noteToggle(`Bilješke bez linije u diffu (${orphans.length})`, 'Prikaži / sakrij', [list])), list];
      })() : null,
      f.binary ? h('div', { class: 'muted small' }, 'Binarni file.') : null,
      !f.binary && !f.hunks.length ? h('div', { class: 'muted small' }, 'Bez promjena u sadržaju.') : null,
      f.hunks.map(hk => [h('div', { class: 'dl hunk' }, h('span', { class: 'n' }), h('span', { class: 'n' }), h('span', { class: 'c' }, hk.header), h('span')),
        hk.lines.map(l => lineEl(f, l))]));
  };

  // A .plain file reads as a spec (its diff a toggle away); the concepts of every spec in the PR and of
  // the modules they import explain themselves on hover.
  const specs = data.specs || {};
  const index = conceptIndex(data.files, specs);
  const tip = conceptTip(index, data.concepts || {});
  const revealers = new Map(); // path → reveal(concept) of its open spec view
  const specCtx = {
    index, tip,
    place: (f, side, no) => linePlace(f, side, no),
    reveal(name) {
      const d = index.get(name);
      if (!d) return;
      const x = files.find(x => x.f.path === d.path);
      if (!x) return;
      x.setOpen(true);
      const r = revealers.get(d.path);
      if (r) r(name);
    },
  };
  const bodyOf = f => {
    if (!isSpecFile(f) || f.binary) return fileBody(f);
    let raw = false;
    const holder = h('div');
    const view = specView(f, specs[f.path], specCtx);
    revealers.set(f.path, view.reveal);
    let diffBody = null;
    const rawBtn = h('button', { class: 'ghost small', onclick: () => { raw = !raw; draw(); } });
    const draw = () => {
      rawBtn.replaceChildren(raw ? 'Prikaži kao specifikaciju' : 'Sirovi diff');
      if (raw && !diffBody) diffBody = fileBody(f);
      holder.replaceChildren(raw ? diffBody : view.el);
      view.tools.classList.toggle('hidden', raw);
    };
    const bar = h('div', { class: 'spec-bar row' }, view.tools, h('span', { class: 'grow' }), rawBtn);
    draw();
    return h('div', {}, bar, holder);
  };

  const statusLabel = { added: 'novi', deleted: 'obrisan', renamed: 'preimenovan' };
  const files = data.files.map(f => {
    const ext = fileExt(f.path);
    const { slot, toggle } = boxSlot(f.path, '', 0);
    const caret = h('span', { class: 'caret' });
    const body = h('div');
    let open = false, built = false;
    const setOpen = on => {
      open = on;
      caret.replaceChildren(on ? '▾' : '▸');
      if (on && !built) { body.replaceChildren(bodyOf(f)); built = true; }
      body.classList.toggle('hidden', !on);
      el.classList.toggle('open', on);
    };
    const head = h('div', { class: 'review-file-head', onclick: () => setOpen(!open) },
      h('div', { class: 'row' },
        caret,
        h('span', { class: 'fp grow' }, f.status === 'renamed' && f.old_path !== f.path ? `${f.old_path} → ${f.path}` : f.path),
        f.rank ? h('span', { class: 'badge rank' }, '#' + f.rank) : null,
        f.group === 'unimportant' ? h('span', { class: 'badge' }, 'nebitno') : null,
        f.group === 'hidden' ? h('span', { class: 'badge', title: 'filter ' + f.hidden_by }, 'skriveno') : null,
        statusLabel[f.status] ? h('span', { class: 'badge' }, statusLabel[f.status]) : null,
        h('span', { class: 'small' }, h('span', { class: 'add-n' }, '+' + f.adds), ' ', h('span', { class: 'del-n' }, '−' + f.dels)),
        f.annotations.length ? h('span', { class: 'badge' }, `${f.annotations.length} bilj.`) : null,
        askButton(reviewQKey(f.path, '', 0), toggle)),
      f.why ? h('div', { class: 'why small muted' }, f.why) : null);
    const el = h('div', { class: 'review-file' }, head, slot, body);
    setOpen(f.group === 'ranked');
    return { f, ext, el, setOpen, isOpen: () => open };
  });

  // The extension chips: every extension in the PR with its number of files, all on at first.
  const off = new Set();
  const counts = new Map();
  files.forEach(x => counts.set(x.ext, (counts.get(x.ext) || 0) + 1));
  const exts = [...counts.keys()].sort((a, b) => counts.get(b) - counts.get(a) || (a === '' ? 1 : b === '' ? -1 : a.localeCompare(b)));
  const chips = exts.map(ext => {
    const chip = h('button', {
      class: 'chip on', 'aria-pressed': 'true', onclick: () => {
        if (off.has(ext)) off.delete(ext); else off.add(ext);
        chip.classList.toggle('on', !off.has(ext));
        chip.setAttribute('aria-pressed', String(!off.has(ext)));
        drawFiles();
      },
    }, `${ext || 'bez ekstenzije'} (${counts.get(ext)})`);
    chip.ext = ext;
    return chip;
  });
  const visible = () => files.filter(x => !off.has(x.ext));
  const drawFiles = () => files.forEach(x => x.el.classList.toggle('hidden', off.has(x.ext)));
  const toolbar = h('div', { class: 'review-toolbar' }, chips,
    h('span', { class: 'grow' }),
    h('button', { class: 'ghost small', onclick: () => visible().forEach(x => x.setOpen(true)) }, 'Otvori sve'),
    h('button', { class: 'ghost small', onclick: () => visible().forEach(x => x.setOpen(false)) }, 'Zatvori sve'));

  return {
    el: h('div', { class: 'review-page' }, header, toolbar, files.map(x => x.el),
      files.length ? null : h('p', { class: 'muted' }, 'Diff nema fileova.'), tip.el),
    files, chips,
    update(d) {
      questions = d.questions || [];
      new Set([...markers.keys(), ...boxes.keys()]).forEach(redraw);
    },
    polls: () => questions.some(q => q.status === 'pending'),
  };
}

// #/review/7: the review's page, polled while it is being generated or a question waits for its answer.
async function renderReview(id) {
  const data = await api('GET', `/api/reviews/${id}`);
  const others = await api('GET', `/api/tasks/${data.review.task_id}/reviews`);
  let page = reviewPage(data, others);
  view.replaceChildren(page.el);
  every(2000, async () => {
    if (!page.polls()) return;
    const d = await api('GET', `/api/reviews/${id}`);
    if (d.review.status !== data.review.status) {
      data.review.status = d.review.status;
      page = reviewPage(d, await api('GET', `/api/tasks/${d.review.task_id}/reviews`));
      view.replaceChildren(page.el);
      return;
    }
    page.update(d);
  });
}

function artifactsPanel(taskId, artifacts) {
  const el = h('div');
  const draw = xs => el.replaceChildren(...(xs.length ? [h('div', { class: 'panel' }, h('h3', {}, 'Artifacts'),
    xs.map((x, i) => h('details', { class: 'artifact', open: i === 0 },
      h('summary', {}, h('strong', {}, x.skill || 'Artifact'), ' ', h('span', { class: 'muted small' }, fmtTime(x.created_at))),
      h('div', { class: 'md' }, markdown(x.content)),
      h('div', { class: 'row', style: 'justify-content:flex-end; margin-top:6px' },
        h('button', { class: 'ghost small', onclick: () => navigator.clipboard.writeText(x.content).then(() => toast('Copied')) }, 'Copy'),
        h('button', {
          class: 'danger small', onclick: async () => {
            if (confirm('Delete this artifact?')) { await api('DELETE', `/api/artifacts/${x.id}`); reload(); }
          },
        }, 'Delete')))))] : []));
  const reload = async () => draw(await api('GET', `/api/tasks/${taskId}/artifacts`));
  draw(artifacts);
  return { el, reload };
}

// The directories agents can be started in; every directory field is a dropdown of these.
function workdirsPanel(dirs, rerender) {
  const save = async next => {
    const cur = await api('GET', '/api/settings');
    state.workdirs = (await api('PUT', '/api/settings', { ...cur, workdirs: next })).workdirs;
    rerender();
  };
  const move = (i, d) => {
    const next = [...dirs];
    [next[i], next[i + d]] = [next[i + d], next[i]];
    save(next);
  };
  return h('div', { class: 'panel' }, h('h2', {}, 'Working directories'),
    h('p', { class: 'muted small' }, `Where agents can run, offered as a dropdown on tasks, task sessions and projects. Unset means the app default (${state.meta.workdir}).`),
    dirs.map((d, i) => h('div', { class: 'row', style: 'margin-bottom:6px' },
      h('code', { class: 'grow' }, d),
      h('button', { class: 'ghost', disabled: i === 0, onclick: () => move(i, -1) }, '↑'),
      h('button', { class: 'ghost', disabled: i === dirs.length - 1, onclick: () => move(i, 1) }, '↓'),
      h('button', { class: 'danger', onclick: () => save(dirs.filter(x => x !== d)) }, 'Remove'))),
    h('input', {
      placeholder: '+ Add directory, e.g. ~/workspace/assistant (Enter)', onkeydown: e => {
        if (e.key === 'Enter' && e.target.value.trim()) save([...dirs, e.target.value]);
      },
    }));
}

// The prompts added to every agent turn, telling the agent which app and project it runs for:
// each for every project or for the projects ticked.
function sessionPromptsPanel(prompts, projects, rerender) {
  const item = x => {
    const name = h('input', { value: x.name, placeholder: 'Name' });
    const text = h('textarea', { class: 'mono', rows: 8 });
    text.value = x.prompt;
    const all = h('input', { type: 'checkbox', checked: x.all_projects });
    const picks = projects.map(p => h('input', { type: 'checkbox', checked: x.project_ids.includes(p.id), disabled: x.all_projects }));
    all.addEventListener('change', () => picks.forEach(c => { c.disabled = all.checked; }));
    const check = (box, label) => h('label', { class: 'small', style: 'display:inline-flex;gap:4px;align-items:center;margin:0 12px 0 0' }, box, label);
    const save = async () => {
      await api('PATCH', `/api/session-prompts/${x.id}`, {
        name: name.value, prompt: text.value, all_projects: all.checked,
        project_ids: projects.filter((p, i) => picks[i].checked).map(p => p.id),
      });
      toast('Saved');
    };
    const del = async () => {
      if (!confirm(`Delete session prompt ${x.name}?`)) return;
      await api('DELETE', `/api/session-prompts/${x.id}`);
      rerender();
    };
    return h('div', { class: 'session-prompt', style: 'margin-top:12px' },
      h('div', { class: 'row' }, h('div', { class: 'grow' }, name)), text,
      h('div', { class: 'row', style: 'margin-top:6px;flex-wrap:wrap' }, check(all, 'All projects'),
        projects.map((p, i) => check(picks[i], p.name))),
      h('div', { class: 'row', style: 'margin-top:6px' }, h('button', { onclick: save }, 'Save'),
        h('button', { class: 'danger small', onclick: del }, 'Delete')));
  };
  const add = async () => {
    await api('POST', '/api/session-prompts', { name: 'New prompt', prompt: '', all_projects: false, project_ids: [] });
    rerender();
  };
  return h('div', { class: 'panel' },
    h('div', { class: 'row' }, h('h2', { class: 'grow' }, 'Session prompts'), h('button', { onclick: add }, '+ Add prompt')),
    h('p', { class: 'muted small' }, 'Added to the system prompt of every agent turn, so a session in another repo still knows it runs for this app. ' +
      'Each goes to sessions in every project, or only in the projects ticked; a session gets all of its project\'s, in this order. ' +
      'Template fields: {{.Project.Name}}, {{.Project.ID}}, {{.Task.ID}}, {{.Task.Title}}, {{.Session.ID}}, {{.Session.Workdir}}. Empty sends nothing.'),
    prompts.length ? prompts.map(item) : h('p', { class: 'muted' }, 'No session prompts.'));
}

// Auto-archive: how long a task stays done before it is archived; off archives none.
function archivePanel(settings) {
  const units = [[1440, 'days'], [60, 'hours'], [1, 'minutes']];
  const mins = settings.archive_after_minutes;
  const [unit] = units.find(([u]) => mins > 0 && mins % u === 0) || units[0];
  const on = h('input', { type: 'checkbox', checked: mins > 0 });
  const amount = h('input', { type: 'number', min: 1, step: 1, value: mins > 0 ? mins / unit : 7, style: 'width:90px' });
  const unitSel = select(units, unit, { style: 'width:auto' });
  const save = async () => {
    const n = Math.round(Number(amount.value));
    if (on.checked && !(n > 0)) { toast('Enter a positive number'); return; }
    // The rest of the settings (this computer's workdirs) stay as they are.
    await api('PUT', '/api/settings', { ...await api('GET', '/api/settings'), archive_after_minutes: on.checked ? n * Number(unitSel.value) : 0 });
    toast('Saved');
  };
  [on, amount, unitSel].forEach(el => el.addEventListener('change', save));
  return h('div', { class: 'panel' }, h('h2', {}, 'Archive'),
    h('p', { class: 'muted small' }, 'Tasks done for long enough move to the Archive (top menu). Restore brings one back with its status.'),
    h('div', { class: 'row' },
      h('label', { class: 'row', style: 'margin:0' }, on, 'Archive done tasks after'), amount, unitSel));
}

function askNotificationPermission() {
  if ('Notification' in window && Notification.permission === 'default') Notification.requestPermission();
}

function reminderPresets() {
  const inMin = m => new Date(Date.now() + m * 60000);
  const tomorrow9 = new Date();
  tomorrow9.setDate(tomorrow9.getDate() + 1);
  tomorrow9.setHours(9, 0, 0, 0);
  return [['15 min', inMin(15)], ['30 min', inMin(30)], ['1 h', inMin(60)], ['3 h', inMin(180)], ['Tomorrow 9:00', tomorrow9]];
}

async function reminderDialog() {
  if (!state.board) await loadBoard();
  askNotificationPermission();
  const dlg = document.getElementById('dialog');
  const title = h('input', { placeholder: 'e.g. Call Ana about the release' });
  const when = h('input', { type: 'datetime-local', value: toLocalInput(Date.now() + 3600000) });
  const create = async () => {
    if (!title.value.trim() || !when.value) return;
    await api('POST', '/api/tasks', { title: title.value, kind: 'reminder', due_at: fromLocalInput(when.value), project_id: state.projectId });
    dlg.close();
    toast('Reminder set for ' + fmtTime(fromLocalInput(when.value)));
    if (location.hash === '' || location.hash.startsWith('#/board')) renderBoardInPlace();
  };
  title.addEventListener('keydown', e => { if (e.key === 'Enter') create(); });
  when.addEventListener('keydown', e => { if (e.key === 'Enter') create(); });
  dlg.replaceChildren(h('h2', {}, 'Remind me'),
    h('label', {}, 'What'), title,
    h('label', {}, 'When'), when,
    h('div', { class: 'presets' }, reminderPresets().map(([label, d]) => h('button', {
      class: 'ghost small', onclick: () => { when.value = toLocalInput(d); title.focus(); },
    }, label))),
    h('div', { class: 'dialog-actions' }, cancelButton(dlg), h('button', { onclick: create }, 'Set reminder', hint('↵'))));
  dlg.showModal();
  title.focus();
}

// ---------- new task dialog ----------

// opts.buildsOn: the task the new one follows up on; it goes in the same
// project and gets its memories. opts.memory: a memory to link it to.
async function newTaskDialog(opts = {}) {
  if (!state.board) await loadBoard();
  const from = opts.buildsOn;
  const dlg = document.getElementById('dialog');
  const title = h('input', { placeholder: 'Title' });
  const desc = h('textarea', { rows: 4, placeholder: 'Description' });
  const kind = select(state.meta.kinds.map(k => [k, k]), 'task');
  const project = select(state.board.projects.map(p => [p.id, p.name]), from ? from.project_id : state.projectId);
  const due = h('input', { type: 'datetime-local' });
  const memories = memoryPicker(title, desc);
  const buildsOn = buildsOnPicker(from ? [from] : [], from ? from.project_id : state.projectId);
  if (opts.memory) memories.add(opts.memory);
  if (from) (await api('GET', `/api/tasks/${from.id}`)).memories.forEach(memories.add);
  // watch: the task starts out watched (⌘⇧↵); ready: its workflow starts at once.
  const create = async (watch = false, ready = false) => {
    if (!title.value.trim()) return;
    if (due.value) askNotificationPermission();
    const t = await api('POST', '/api/tasks', {
      title: title.value, description: desc.value, kind: kind.value, due_at: fromLocalInput(due.value),
      project_id: Number(project.value), context_from: buildsOn.ids(), memories: memories.ids(), watched: watch, ready,
    });
    if (t.ready_error) toast('Created, but not ready: ' + t.ready_error);
    dlg.close();
    // Back to the board, on the new task's project, where the task now shows.
    state.projectId = t.project_id;
    remember('project', t.project_id);
    go('#/board');
  };
  title.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.metaKey && !e.ctrlKey) create(); });
  submitOnCmdEnter([title, desc, kind, project, due], create);
  // replaceChildren would draw a null as the text "null", unlike h().
  dlg.replaceChildren(...[h('h2', {}, from ? 'New follow-up task' : opts.memory ? `New task on ${opts.memory.name}` : 'New task'),
    h('label', {}, 'Title'), title, h('label', {}, 'Description'), desc,
    buildsOn.el,
    memories.el,
    h('label', {}, 'Project'), project,
    h('label', {}, 'Kind'), kind,
    h('label', {}, 'Due (optional) — you get a notification at this time'), due,
    h('div', { class: 'dialog-actions' }, cancelButton(dlg),
      h('button', { class: 'ghost', onclick: () => create(true) }, 'Create & watch', hint('⌘⇧↵')),
      h('button', { class: 'ghost', title: 'Create it and start its workflow at once', onclick: () => create(false, true) }, 'Create & ready'),
      h('button', { onclick: () => create() }, 'Create', hint('⌘↵')))].filter(Boolean));
  dlg.showModal();
  title.focus();
}

// The tasks a new task builds on: initial ones (the task on screen), removable,
// and more picked by search. projectId is the new task's, to name other projects.
function buildsOnPicker(initial, projectId) {
  let picked = initial.map(t => ({ id: t.id, title: t.title }));
  const el = h('div');
  const search = taskSearch({
    placeholder: 'Build on an earlier task — search any project by words or #id…',
    exclude: x => picked.some(p => p.id === x.id),
    note: x => [x.project_id !== projectId ? projectName(x.project_id) : null, x.archived_at ? 'archived' : null],
    onPick: x => { picked.push({ id: x.id, title: x.title }); draw(); search.input.focus(); },
  });
  const draw = () => {
    el.replaceChildren(...[
      h('label', {}, 'Builds on — their agents\' results go into this task\'s agent context'),
      picked.map(t => h('div', { class: 'field-row' }, h('span', { class: 'link-ref' }, `#${t.id} ${t.title}`),
        h('button', { class: 'ghost small', title: 'Don\'t build on this task', onclick: () => { picked = picked.filter(x => x.id !== t.id); draw(); } }, '✕'))),
      search.el,
    ].flat());
  };
  draw();
  return { el, ids: () => picked.map(t => t.id) };
}

// The memories of a new task: picked by search, or suggested from the words
// of its title and description as they are typed, linked with one click.
function memoryPicker(title, desc) {
  let picked = []; // {id, name}
  let suggested = [], seq = 0, timer = 0;
  const el = h('div');
  const add = m => { if (!picked.some(x => x.id === m.id)) picked.push({ id: m.id, name: m.name }); draw(); };
  const search = memorySearch({ exclude: x => picked.some(p => p.id === x.id), onPick: m => { add(m); search.input.focus(); } });
  const draw = () => {
    const free = suggested.filter(m => !picked.some(p => p.id === m.id)).slice(0, 5);
    el.replaceChildren(...[
      h('label', {}, 'Memory — its agents read it and add to it'),
      picked.map(m => h('div', { class: 'field-row' }, h('span', { class: 'link-ref' }, m.name),
        h('button', { class: 'ghost small', title: 'Unlink this memory', onclick: () => { picked = picked.filter(x => x.id !== m.id); draw(); } }, '✕'))),
      free.length ? h('div', { class: 'memory-suggestions' }, h('span', { class: 'muted small' }, 'On this topic:'),
        free.map(m => h('button', {
          class: 'ghost small', title: (m.description ? m.description + ' — ' : '') + 'click to link',
          onclick: () => add(m),
        }, '+ ' + m.name))) : null,
      search.el,
    ].flat().filter(c => c != null));
  };
  const suggest = async () => {
    const q = `${title.value} ${desc.value}`.trim(), n = ++seq;
    const xs = q ? await api('GET', '/api/memories?q=' + encodeURIComponent(q)) : [];
    if (n !== seq) return;
    suggested = xs;
    draw();
  };
  for (const f of [title, desc]) f.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(suggest, 300); });
  draw();
  return { el, add, ids: () => picked.map(m => m.id) };
}

// ---------- notifications & global counters ----------

let lastNoteId = null; // highest notification id already announced; null until the first poll

function announce(n) {
  toast(n.message);
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  // The tag makes the OS show it once even with several tabs open.
  const desktop = new Notification(n.message, { body: n.task_title || '', tag: 'assistant-' + n.id });
  desktop.onclick = () => {
    window.focus();
    openNotification(n);
  };
}

// Opens what the notification is about in the task's dialog, scrolled to its session if it has one.
// A question an agent asked on the task's thread opens the thread instead.
function openNotification(n) {
  if (n.task_id && n.message.startsWith('Question from ')) openTaskDialog(n.task_id, 'activity');
  else if (n.task_id) openTaskDialog(n.task_id, n.session_id || 0);
  else if (n.session_id) location.hash = `#/session/${n.session_id}`;
}

async function refreshGlobal() {
  try {
    const [notes, running] = await Promise.all([api('GET', '/api/notifications?unread=1'), api('GET', '/api/sessions?status=running')]);
    const maxId = notes.reduce((m, n) => Math.max(m, n.id), 0);
    if (lastNoteId !== null) notes.filter(n => n.id > lastNoteId).reverse().forEach(announce);
    lastNoteId = Math.max(lastNoteId ?? 0, maxId);
    document.title = notes.length ? `(${notes.length}) Assistant` : 'Assistant';
    const nc = document.getElementById('notif-count');
    nc.textContent = notes.length;
    nc.classList.toggle('hidden', !notes.length);
    const rc = document.getElementById('running-count');
    rc.textContent = running.length;
    rc.classList.toggle('hidden', !running.length);
  } catch (_) { /* server restarting */ }
  api('GET', '/api/sync/status').then(st => drawSyncStatus(document.getElementById('sync-status'), st)).catch(() => {});
}

// The header's sync indicator, shown only on a computer syncing with a hub:
// online or offline, changes not pushed yet and the last sync.
function drawSyncStatus(el, st) {
  const client = st.role === 'client';
  el.classList.toggle('hidden', !client);
  if (!client) return;
  el.classList.toggle('offline', !st.online);
  const parts = [st.online ? '● Synced' + (st.synced_at ? ' ' + ago(st.synced_at) : '') : '○ Offline'];
  if (st.pending) parts.push(`${st.pending} pending`);
  el.textContent = parts.join(' · ');
  el.title = [`Sync with ${st.server}`, st.synced_at ? `last sync ${fmtTime(st.synced_at)}` : 'never synced',
    st.pending ? `${st.pending} changes waiting to be pushed` : 'nothing waiting to be pushed', st.error].filter(Boolean).join('\n');
}

async function toggleNotifications() {
  const panel = document.getElementById('notif-panel');
  if (!panel.classList.contains('hidden')) { panel.classList.add('hidden'); return; }
  drawNotifications(panel, await api('GET', '/api/notifications'));
  panel.classList.remove('hidden');
}

function drawNotifications(panel, notes) {
  const head = h('div', { class: 'notif-head' }, h('strong', {}, 'Notifications'),
    notes.length ? h('button', {
      class: 'small ghost', title: 'Take them all off this list',
      onclick: async () => {
        await api('POST', '/api/notifications/archive');
        closeNotifications();
        refreshGlobal();
        toast('Notifications archived');
      },
    }, 'Archive all') : null);
  panel.replaceChildren(head, ...(notes.length ? notes.map(n => h('div', {
    class: 'notif' + (n.read_at ? '' : ' unread'), style: 'cursor:pointer',
    onclick: async () => {
      if (!n.read_at) await api('POST', `/api/notifications/${n.id}/read`);
      panel.classList.add('hidden');
      refreshGlobal();
      openNotification(n);
    },
  }, h('div', { class: 'notif-body' },
    h('div', {}, n.message), h('div', { class: 'muted small' }, (n.task_title ? n.task_title + ' · ' : '') + ago(n.created_at))),
  // Archives just this one; the panel stays open.
  h('button', {
    class: 'ghost small notif-archive', title: 'Archive',
    onclick: async e => {
      e.stopPropagation();
      await api('POST', `/api/notifications/${n.id}/archive`);
      drawNotifications(panel, notes.filter(x => x.id !== n.id));
      refreshGlobal();
    },
  }, '✕')))
    : [h('div', { class: 'notif muted' }, 'Nothing here.')]));
}

// ---------- keyboard shortcuts ----------

// ⌥ (Option/Alt) + key works everywhere, text fields included: it's matched by the physical key
// (e.code), since on a Mac ⌥+letter would type a special character. Ctrl is left to the browser and
// to the text fields' cursor keys; letters that start an accent (⌥E, ⌥I, ⌥N, ⌥U) are avoided on the
// board. "/" and "?" work alone outside a text field.
// apps: the app an entry works in, 'board' (/) or 'channels' (/channels); left out, both. The
// Channels app has Slack's keys (⌘ ones too, which reach the page in its installed window) and, for
// those a browser tab keeps, an ⌥ twin. field: it works in a text field too (a plain key).
const shortcuts = [
  { keys: '⌥T', code: 'KeyT', apps: 'board', label: 'New task, building on the open one', run: async () => newTaskDialog({ buildsOn: await shownTask() }) },
  { keys: '⌥R', code: 'KeyR', apps: 'board', label: 'Quick reminder', run: reminderDialog },
  { keys: '⌥P', code: 'KeyP', apps: 'board', label: 'Agent session in a new task, building on the open one', run: async () => sessionDialog({ buildsOn: await shownTask() }) },
  { keys: '⌥C', code: 'KeyC', apps: 'board', label: 'Copy the open task\'s link', run: () => copyTaskLink(taskDialog.id) },
  { keys: '⌥W', code: 'KeyW', apps: 'board', label: 'Watch or unwatch the open task', run: toggleWatch },
  { keys: '⌥D', code: 'KeyD', apps: 'board', label: 'Mark the open task done', run: moveShownToDone },
  { keys: '⌥M', code: 'KeyM', apps: 'board', label: 'Notifications', run: toggleNotifications },
  { keys: '⌥K', code: 'KeyK', apps: 'board', label: 'Pick a project', run: projectPicker },
  { keys: '⌥J', code: 'KeyJ', apps: 'board', label: 'Watched tasks', run: watchedPicker },
  { keys: '⌥S', code: 'KeyS', apps: 'board', label: 'Search tasks, messages, summaries and memories (Slack\'s syntax)', run: searchDialog },
  { keys: '⌥[', code: 'BracketLeft', apps: 'board', label: 'Previous project', run: () => stepProject(-1) },
  { keys: '⌥]', code: 'BracketRight', apps: 'board', label: 'Next project', run: () => stepProject(1) },
  { keys: '⌘K', code: 'KeyK', apps: 'channels', label: 'Jump to a channel or a recent thread', run: () => chatSwitcher() },
  { keys: '⌘G', code: 'KeyG', apps: 'channels', label: 'Search messages, threads, channels (Slack\'s syntax)', run: () => chatSearch() },
  { keys: '⌥S', code: 'KeyS', apps: 'channels', label: 'Search (⌘G in a browser tab)', run: () => chatSearch() },
  { keys: '⌥↑', code: 'ArrowUp', apps: 'channels', label: 'Previous channel in the sidebar', run: () => stepChat(-1, false) },
  { keys: '⌥↓', code: 'ArrowDown', apps: 'channels', label: 'Next channel in the sidebar', run: () => stepChat(1, false) },
  { keys: '⌥⇧↑', code: 'ArrowUp', apps: 'channels', label: 'Previous unread channel', run: () => stepChat(-1, true) },
  { keys: '⌥⇧↓', code: 'ArrowDown', apps: 'channels', label: 'Next unread channel', run: () => stepChat(1, true) },
  { keys: '⌘[', code: 'BracketLeft', apps: 'channels', label: 'Back', run: () => history.back() },
  { keys: '⌘]', code: 'BracketRight', apps: 'channels', label: 'Forward', run: () => history.forward() },
  { keys: '⌥[', code: 'BracketLeft', apps: 'channels', label: 'Back (⌘[ in a browser tab)', run: () => history.back() },
  { keys: '⌥]', code: 'BracketRight', apps: 'channels', label: 'Forward (⌘] in a browser tab)', run: () => history.forward() },
  { keys: '⌘⇧A', code: 'KeyA', apps: 'channels', label: 'All unreads', run: () => go('#/unreads') },
  { keys: '⌘⇧T', code: 'KeyT', apps: 'channels', label: 'Threads', run: () => go('#/threads') },
  { keys: '⌥⇧T', code: 'KeyT', apps: 'channels', label: 'Threads (⌘⇧T in a browser tab)', run: () => go('#/threads') },
  { keys: '⌘.', code: 'Period', apps: 'channels', label: 'Show or hide the thread panel', run: () => toggleThreadPanel() },
  { keys: '⌥N', code: 'KeyN', apps: 'channels', label: 'New channel', run: () => newChannelDialog() },
  { keys: '⌥⇧M', code: 'KeyM', apps: 'channels', label: 'Move the open thread to a channel', run: () => moveToChannelDialog() },
  { keys: '⌥⇧P', code: 'KeyP', apps: 'channels', label: 'Agents and teams', run: () => go('#/agents') },
  { keys: '⌥⇧U', code: 'KeyU', apps: 'channels', label: 'Mute or unmute the open thread, else the channel', run: () => toggleMute() },
  { keys: 'Esc', key: 'Escape', field: true, apps: 'channels', label: 'Mark the channel read and close the thread panel', run: () => chatEscape() },
  { keys: '⇧Esc', key: 'Escape', field: true, apps: 'channels', label: 'Mark everything read', run: () => markEverythingRead() },
  { keys: '⌥B', code: 'KeyB', label: 'Go to Board', run: () => go('#/board') },
  { keys: '⌥G', code: 'KeyG', label: 'Go to Sessions', run: () => go('#/sessions') },
  { keys: '⌥O', code: 'KeyO', label: 'Go to Memory', run: () => go('#/memory') },
  { keys: '⌥A', code: 'KeyA', label: 'Go to Archive', run: () => go('#/archive') },
  { keys: '⌥,', code: 'Comma', label: 'Go to Settings', run: () => go('#/settings') },
  { keys: '⌥H', code: 'KeyH', label: 'Show or hide the key hints next to buttons and links', run: toggleHints },
  { keys: '/', apps: 'board', label: 'Filter the page\'s list (on the board, typing a title or #id does too; Enter opens the chosen task)', run: focusFilter },
  { keys: '/', apps: 'channels', label: 'Search (in a message box, / starts a command: /invite, /kick)', run: () => chatSearch() },
  { keys: '?', label: 'Show these shortcuts', run: shortcutsDialog },
];

// Whether a keydown is the shortcut s: its modifiers (⌘ ⌥ ⇧ in its keys) exactly, and its physical
// key (code), else its key ('?' is typed with ⇧, so a typed character ignores ⇧). In a text field
// only ⌘ and ⌥ ones, and those marked field, fire.
function keyMatches(s, e, inField) {
  const meta = s.keys.includes('⌘'), alt = s.keys.includes('⌥'), shift = s.keys.includes('⇧');
  if (e.metaKey !== meta || e.altKey !== alt) return false;
  if (inField && !meta && !alt && !s.field) return false;
  if (s.code) return e.code === s.code && e.shiftKey === shift;
  const key = s.key || s.keys;
  return e.key === key && (key.length === 1 || e.shiftKey === shift);
}

// The shortcut a keydown triggers in app ('board' or 'channels'), if any; inField is whether it
// was typed into a text field.
function shortcutFor(e, inField, app = 'board') {
  if (e.ctrlKey || e.repeat) return null;
  return shortcuts.find(s => (s.apps || app) === app && keyMatches(s, e, inField)) || null;
}

// The task open in the dialog, or undefined.
async function shownTask() {
  const id = taskDialog.id;
  return id ? (await api('GET', `/api/tasks/${id}`)).task : undefined;
}

// The link that opens a task, e.g. http://localhost:6767/#/task/7.
function taskLink(origin, id) {
  return `${origin}/#/task/${id}`;
}

// The task and session a task link points at: '#/task/7/s/3' → { id: 7, session: 3 }; null for other links.
function taskHash(hash) {
  const m = /^#\/task\/(\d+)(?:\/s\/(\d+))?$/.exec(hash || '');
  return m ? { id: Number(m[1]), session: Number(m[2]) || 0 } : null;
}

function copyTaskLink(id) {
  if (!id) { toast('Open a task to copy its link'); return; }
  navigator.clipboard.writeText(taskLink(location.origin, id)).then(() => toast('Task link copied'));
}

// ⌥W: the open task's Watch button.
function toggleWatch() {
  const btn = document.querySelector('.watch-toggle');
  if (btn) btn.click(); else toast('Open a task to watch it');
}

// ⌥D: the open task's Done button.
function moveShownToDone() {
  const btn = document.querySelector('.done-toggle');
  if (!btn) toast('Open a task to mark it done');
  else if (btn.classList.contains('hidden')) toast('The task is already done');
  else btn.click();
}

// Makes ⌘↵ (Ctrl↵ elsewhere) in any of the fields call submit, e.g. from a dialog's textarea;
// submit gets whether ⇧ was held too (⌘⇧↵), which the new task and session dialogs take as "and watch it".
function submitOnCmdEnter(fields, submit) {
  for (const f of fields) {
    f.addEventListener('keydown', e => {
      if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && !e.repeat) { e.preventDefault(); submit(e.shiftKey); }
    });
  }
}

// Which app this page is: 'board' (/) or 'channels' (/channels).
function appName() {
  return document.body.dataset.app || 'board';
}

function onShortcut(e) {
  if (document.getElementById('dialog').open) return;
  const inField = !!e.target.closest('input, textarea, select, [contenteditable]');
  if (e.key === 'Escape' && closeNotifications()) { e.preventDefault(); return; }
  const app = appName();
  const sc = shortcutFor(e, inField, app);
  if (sc) { e.preventDefault(); sc.run(); }
  else if (app === 'board' && !inField && !e.metaKey && !e.ctrlKey && !e.altKey && typeIntoBoardFilter(e)) e.preventDefault();
}

// Jumps to a page; on that page already, it redraws it (closing the task dialog). A board page asked
// for in the Channels app opens in the board app, and the other way round.
function go(hash) {
  const chat = /^#\/(c|unreads|threads)(\/|$)/.test(hash);
  if (chat !== (appName() === 'channels')) { openOtherApp(hash); return; }
  if (location.hash === hash) (chat ? chatRoute : route)();
  else location.hash = hash;
}

// Opens a page of the other app: the board's (#/…) from the Channels app, or a channel's from the
// board, in its own window (the installed app when there is one), reused from then on.
function openOtherApp(hash) {
  const chat = appName() !== 'channels';
  window.open((chat ? '/channels' : '/') + hash, chat ? 'assistant-channels' : 'assistant-board');
}

function focusFilter() {
  const f = view.querySelector('.toolbar input, .board-filter input');
  if (f) f.focus();
}

// Hides the notifications panel; true if it was open.
function closeNotifications() {
  const panel = document.getElementById('notif-panel');
  if (!panel || panel.classList.contains('hidden')) return false;
  panel.classList.add('hidden');
  return true;
}

function stepProject(by) {
  const ps = state.board?.projects;
  if (!ps || ps.length < 2) return;
  const i = ps.findIndex(p => p.id === state.projectId);
  const next = ps[(i + by + ps.length) % ps.length];
  switchProject(next.id);
  toast(next.name);
}

// How the ⌥K picker names a project: its watched tasks in brackets.
function pickerLabel(p) {
  return `${p.name} (${p.watched})`;
}

// ⌥K: a list of the projects; typing filters it by name, ↑/↓ move, Enter (or a click) opens the chosen one.
async function projectPicker() {
  await loadBoard(); // fresh watched counts
  const ps = state.board.projects;
  if (!ps.length) return;
  pickerDialog({
    title: 'Open project', items: ps, start: ps.findIndex(p => p.id === state.projectId), label: p => [pickerLabel(p)],
    help: 'Type to filter, ↑/↓ to choose, Enter opens its board, Esc closes.', filter: p => p.name,
    onPick: p => { state.projectId = p.id; remember('project', p.id); go('#/board'); },
  });
}

// How the ⌥J picker names a watched task: its id and title, then its project and status.
function watchedLabel(t, projects) {
  const where = [projects.find(p => p.id === t.project_id)?.name, statusText[t.status]].filter(Boolean);
  return [`#${t.id} ${t.title}`, where.length ? ' · ' + where.join(' · ') : ''];
}

// The dot before a watched task in the ⌥J picker: green while an agent works on it, orange while one
// waits for the user, grey otherwise.
function agentDot(st) {
  const [cls, title] = st?.status === 'running' ? ['running', 'An agent works on it']
    : st?.status === 'needs_you' ? ['needs-you', 'The agent ' + st.reason] : ['idle', 'No agent at work'];
  return h('span', { class: 'agent-dot ' + cls, title });
}

// ⌥J: the watched tasks of every project; typing filters them by #id and title, ↑/↓ move, Enter (or a click) opens the chosen one's dialog.
async function watchedPicker() {
  const [tasks] = await Promise.all([api('GET', '/api/watched'), state.board ? null : loadBoard()]);
  if (!tasks.length) { toast('No watched tasks — ⌥W watches the open task'); return; }
  pickerDialog({
    title: 'Watched tasks', items: tasks, start: tasks.findIndex(t => t.id === taskDialog.id),
    label: t => {
      const [name, where] = watchedLabel(t, state.board.projects);
      return [agentDot(t.agent_status), name, where ? h('span', { class: 'small task-search-note' }, where) : null];
    },
    help: 'Type to filter, ↑/↓ to choose, Enter opens the task, Esc closes.', filter: t => `#${t.id} ${t.title}`,
    onPick: t => openTaskDialog(t.id),
  });
}

// ---------- search (Slack's syntax over GET /api/search; docs/channels.md) ----------

// The groups of a search's results, in the order they show.
const searchGroups = [['messages', 'Messages'], ['tasks', 'Threads and tasks'], ['channels', 'Channels'], ['summaries', 'Session summaries'], ['memories', 'Memories']];

const searchHelp = 'Words (accents ignored), "a phrase", -word, in:#channel, in:#inbox, from:me, from:agent, from:@Name, ' +
  'before:/after:/on: YYYY-MM-DD, during:december or 2026-11, is:thread, is:open, is:done, has:pr, #123.';

// Every hit of a result, in the order they show.
function searchHits(res) {
  return searchGroups.flatMap(([k]) => res[k] || []);
}

// A snippet with its matched parts (marks: [start, end) in UTF-16 units) in <mark>.
function markedSnippet(text, marks) {
  const out = [];
  let at = 0;
  for (const [a, b] of marks || []) {
    if (a > at) out.push(text.slice(at, a));
    out.push(h('mark', {}, text.slice(a, b)));
    at = b;
  }
  if (at < text.length) out.push(text.slice(at));
  return out;
}

// Who wrote a message hit.
function hitAuthor(x) {
  if (x.session_id) return `Session #${x.session_id}`;
  if (x.author === 'Workflow') return 'Workflow';
  return x.author ? `${x.author} (Slack)` : 'You';
}

// Where a hit is: its channel and thread, a task's status, a memory.
function hitWhere(x) {
  const ch = x.channel ? '#' + x.channel : '';
  const status = x.archived ? 'archived' : statusText[x.status];
  switch (x.type) {
    case 'message': return [ch, x.thread_id && x.task_id === x.thread_id ? `#${x.task_id} ${x.title}` : null, hitAuthor(x)].filter(Boolean).join(' › ');
    case 'task': return [ch, status].filter(Boolean).join(' · ');
    case 'channel': return x.archived || x.status === 'done' ? 'channel · ' + status : 'channel';
    case 'summary': return [ch, x.task_id ? `#${x.task_id}` : null, 'summary'].filter(Boolean).join(' · ');
    default: return 'memory';
  }
}

// The title line of a hit.
function hitTitle(x) {
  switch (x.type) {
    case 'channel': return '# ' + x.title;
    case 'task': return `#${x.id} ${x.title}`;
    case 'summary': return x.title || `Session #${x.id}`;
    case 'memory': return x.title;
    default: return '';
  }
}

// Where the board opens a hit: its task (a summary's session in it), else the session or memory.
function boardHitHash(x) {
  if (x.type === 'memory') return `#/memory/${x.id}`;
  if (x.type === 'summary') return x.task_id ? `#/task/${x.task_id}/s/${x.id}` : `#/session/${x.id}`;
  return `#/task/${x.type === 'channel' || x.type === 'task' ? x.id : x.task_id}`;
}

// A search box over everything and its grouped hits: typing searches, ↑/↓ choose a hit, Enter (or a
// click) opens it with onOpen(hit), or runs the search when the box changed since; onQuery(q) hears
// each query run.
function searchPanel({ q = '', onOpen, onQuery }) {
  const input = h('input', { type: 'search', class: 'search-input', value: q, autocomplete: 'off', spellcheck: 'false',
    placeholder: 'Search: words, "a phrase", in:#channel, from:me, during:december, is:open…' });
  const list = h('div', { class: 'search-results' });
  let hits = [], rows = [], i = 0, timer = 0, seq = 0, ran = null;
  const choose = j => {
    rows[i]?.classList.remove('selected');
    i = j;
    rows[i]?.classList.add('selected');
    rows[i]?.scrollIntoView({ block: 'nearest' });
  };
  const draw = res => {
    hits = searchHits(res);
    rows = hits.map((x, j) => h('div', { class: 'search-hit', onclick: () => onOpen(x), onmousemove: () => { if (i !== j) choose(j); } },
      h('div', { class: 'search-hit-head' }, hitTitle(x) ? h('strong', {}, hitTitle(x)) : null,
        h('span', { class: 'muted small' }, hitWhere(x)), x.created_at ? h('span', { class: 'muted small', title: fmtTime(x.created_at) }, ago(x.created_at)) : null),
      x.snippet && (x.type !== 'channel' || x.snippet !== x.title) ? h('div', { class: 'search-snippet' }, markedSnippet(x.snippet, x.marks)) : null));
    let k = 0;
    const sections = searchGroups.filter(([key]) => res[key]?.length).map(([key, name]) => {
      const part = rows.slice(k, k += res[key].length);
      return h('section', { class: 'search-group' }, h('h3', {}, name, h('span', { class: 'muted small' }, ' ' + part.length)), part);
    });
    list.replaceChildren(...(sections.length ? sections : [h('p', { class: 'muted' }, 'Nothing found.')]));
    i = 0;
    choose(0);
  };
  const run = async () => {
    clearTimeout(timer);
    const n = ++seq, query = input.value.trim();
    ran = query;
    onQuery?.(query);
    if (!query) { hits = []; rows = []; list.replaceChildren(h('p', { class: 'muted small' }, searchHelp)); return; }
    let res;
    try {
      res = await api('GET', '/api/search?q=' + encodeURIComponent(query));
    } catch (err) {
      if (n === seq) { hits = []; rows = []; list.replaceChildren(h('p', { class: 'muted' }, err.message)); }
      return;
    }
    if (n === seq) draw(res);
  };
  input.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(run, 200); });
  input.addEventListener('keydown', e => {
    const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (by && hits.length) { e.preventDefault(); choose((i + by + hits.length) % hits.length); }
    else if (e.key === 'Enter' && !e.isComposing) {
      e.preventDefault();
      if (ran === input.value.trim() && hits[i]) onOpen(hits[i]);
      else run();
    }
  });
  const done = run();
  return {
    el: h('div', { class: 'search-panel' }, input, list), input, run, done,
    query: () => input.value.trim(), ran: () => ran, set: v => { input.value = v; return run(); }, selected: () => hits[i],
  };
}

// ⌥S: search everything (Slack's syntax), the last query again; Enter (or a click) opens the chosen
// hit's task in its dialog (a summary in its session, a memory on its page).
function searchDialog() {
  const dlg = document.getElementById('dialog');
  const panel = searchPanel({
    q: recall('search.q') || '', onQuery: q => remember('search.q', q),
    onOpen: x => {
      dlg.close();
      const hash = boardHitHash(x);
      if (location.hash === hash) route(); else location.hash = hash;
    },
  });
  dlg.replaceChildren(h('h2', {}, 'Search'), h('div', { class: 'search-dialog' }, panel.el),
    h('p', { class: 'muted small' }, 'Every project, archived tasks too. ↑/↓ to choose, Enter opens it, Esc closes.'));
  dlg.showModal();
  panel.input.focus();
  panel.input.select?.();
}

// Which items a picker's filter keeps for query q, text(x) being what it matches: case and accents
// ignored, those whose text starts with q first, then those with a word that does, then those that
// hold q anywhere; each group in the items' order. An empty q keeps them all.
function pickerMatches(xs, text, q) {
  const norm = s => s.normalize('NFD').replace(/[\u0300-\u036f]/g, '').toLowerCase();
  q = norm(q.trim());
  if (!q) return xs;
  const rank = x => {
    const t = norm(text(x));
    return t.startsWith(q) ? 0 : t.split(/[^\p{L}\p{N}]+/u).some(w => w.startsWith(q)) ? 1 : t.includes(q) ? 2 : 3;
  };
  return xs.map(x => [rank(x), x]).filter(([r]) => r < 3).sort((a, b) => a[0] - b[0]).map(([, x]) => x);
}

// A dialog listing items (label(x) draws one) with the one at start chosen; ↑/↓ move, Enter (or a
// click) closes it and calls onPick with the chosen item. With filter (x => its text) a box above the
// list takes the keys: typing narrows the list (pickerMatches, or match(q) giving the items to show)
// and chooses its first item.
function pickerDialog({ title, items: xs, start, label, help, onPick, filter, match }) {
  const dlg = document.getElementById('dialog');
  let shown = match ? match('') : xs, i = Math.max(0, start);
  const pick = x => { dlg.close(); onPick(x); };
  const rows = new Map(xs.map(x => [x, h('li', { onclick: () => pick(x), onmousemove: () => { i = shown.indexOf(x); draw(); } }, ...label(x))]));
  const empty = h('li', { class: 'muted picker-empty' }, 'No match');
  const list = h('ul', { class: 'picker', tabindex: filter ? -1 : 0 });
  function draw() {
    list.replaceChildren(...(shown.length ? shown.map(x => rows.get(x)) : [empty]));
    shown.forEach((x, j) => rows.get(x).classList.toggle('selected', j === i));
    if (shown.length) rows.get(shown[i]).scrollIntoView({ block: 'nearest' });
  }
  const onkeydown = e => {
    const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (by) { e.preventDefault(); if (shown.length) { i = (i + by + shown.length) % shown.length; draw(); } }
    else if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); if (shown.length) pick(shown[i]); }
  };
  const input = filter ? h('input', {
    type: 'text', class: 'picker-filter', placeholder: 'Type to filter…', autocomplete: 'off', spellcheck: 'false', onkeydown,
    oninput: () => { shown = match ? match(input.value) : pickerMatches(xs, filter, input.value); i = 0; draw(); },
  }) : null;
  if (!filter) list.addEventListener('keydown', onkeydown);
  dlg.replaceChildren(h('h2', {}, title), input, list, h('p', { class: 'muted small' }, help));
  dlg.showModal();
  (input || list).focus();
  draw();
}

function shortcutsDialog() {
  const dlg = document.getElementById('dialog');
  dlg.replaceChildren(h('h2', {}, 'Keyboard shortcuts'),
    h('table', { class: 'shortcuts' }, shortcuts.filter(s => (s.apps || appName()) === appName()).map(s => h('tr', {},
      h('td', {}, s.keys.split(' ').map(k => h('kbd', {}, k))), h('td', {}, s.label)))),
    h('p', { class: 'muted small' }, appName() === 'channels'
      ? 'Enter sends a message or reply, ⇧Enter starts a new line; ↑ in an empty message box edits your last message. Go to … opens that page in the board app. '
      : '⌘/Ctrl+Enter sends a prompt or reply; with ⇧ too, a new task or agent session starts out watched. Esc closes a dialog or the notifications. ',
    'Greyed keys next to buttons and links show their shortcut; ⌥H shows or hides them.'),
    h('div', { class: 'dialog-actions' }, h('button', { onclick: () => dlg.close() }, 'Close', hint('Esc'))));
  dlg.showModal();
}

function cancelButton(dlg) {
  return h('button', { class: 'ghost', onclick: () => dlg.close() }, 'Cancel', hint('Esc'));
}

// Key hints are hidden until ⌥H shows them; the choice survives reloads.
function showHints(on) {
  document.body.classList.toggle('show-hints', on);
}

function toggleHints() {
  const on = !flag('ui.hints');
  setFlag('ui.hints', on);
  showHints(on);
}

// Header controls carry data-shortcut; their hint is drawn from it so markup and table stay in step.
function drawHeaderHints() {
  document.querySelectorAll('[data-shortcut]').forEach(el => {
    const keys = hint(el.dataset.shortcut);
    if (el.classList.contains('kbd-hint')) el.replaceChildren(...keys.childNodes);
    else el.append(keys);
  });
}

// ---------- boot ----------

// The Channels app (/channels) loads this file too, for its helpers, and boots itself (channels.js).
if (appName() === 'board') (async function boot() {
  [state.meta, { workdirs: state.workdirs }, state.skills] = await Promise.all([api('GET', '/api/meta'), api('GET', '/api/settings'),
    api('GET', '/api/skills')]);
  document.getElementById('new-task-btn').addEventListener('click', newTaskDialog);
  document.getElementById('reminder-btn').addEventListener('click', reminderDialog);
  document.getElementById('new-session-btn').addEventListener('click', sessionDialog);
  document.getElementById('shortcuts-btn').addEventListener('click', shortcutsDialog);
  document.addEventListener('keydown', onShortcut);
  drawHeaderHints();
  showHints(flag('ui.hints'));
  document.getElementById('notif-btn').addEventListener('click', toggleNotifications);
  document.getElementById('project-select').addEventListener('change', e => switchProject(Number(e.target.value)));
  document.addEventListener('click', openTaskLink);
  window.addEventListener('hashchange', route);
  route();
  refreshGlobal();
  setInterval(refreshGlobal, 3000);
})();
