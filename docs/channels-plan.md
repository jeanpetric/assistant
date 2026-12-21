# Plan: channels — a Slack-like front door for the assistant

Status: all six phases are built: phase 1 (model and API, task #556), phase 2 (the Channels
app, task #557), phase 3 (search, task #558), phase 4 (the router, task #559), phase 5 (agents,
teams and soft limits, task #560) and phase 6 (company Slack: Socket Mode and auto-join, task
#561); see [channels.md](channels.md) and [slack.md](slack.md). Planned in task #555.

## Why

Work started to move to Slack channels because a channel is a better unit of thought than a
task on a board: one named place per feature or idea, its whole conversation and context in one
stream, threads for the pieces, notifications when something finishes, and quick search and
keyboard navigation to get anywhere. Managing tasks and projects by hand is one level of
abstraction too low.

The company Slack can't hold private work (no private channels there), so the private part
lives in the assistant itself, and the company Slack stays for the features that are shared.

## Decisions taken

1. **No new app.** Channels are a new view and a router on top of the assistant: tasks,
   sessions, workflows, worktrees, verify and reviews stay what they are and do the work.
2. **Two front doors, one model.** Private channels live in the assistant; company Slack
   channels connect to the same model through the existing Slack connections.
3. **Channel = parent task, thread = sub-task.** A channel has a lifecycle (a feature ships, an
   idea is dropped), so it is a task, not a project. Each piece of work inside it is a
   sub-task, shown as a thread. Projects become configuration (repo, workdir, default
   workflow, memories) that the agent picks; the user rarely sees them.
4. **Every channel is taken.** A new channel, and every company Slack channel the bot is
   invited to, gets its task and its connection on its own. Leaving (kicking the bot, archiving
   the channel) disconnects and marks the task done.
5. **It must feel like Slack**, not only look like it: Slack's search syntax, quick switcher
   and keyboard shortcuts.
6. **Skills and workflows are the agent's choice.** The channel's agent picks a workflow
   (coding, conversation, …) and skills from what the request needs; the user can still force
   one by asking for it by name.

## Model

### Tasks

New migration (appended to `migrations`, data kept):

```sql
ALTER TABLE tasks ADD COLUMN parent_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL;
CREATE INDEX tasks_parent ON tasks(parent_id);
```

- A **channel** is a task of the new kind `channel` (a built-in row in `task_kinds`). It has no
  workflow of its own, so like every such kind it goes through the built-in *Conversation*
  when made ready; the router (phase 4) decides more. Its name is the task's title, kept slug-like (`budget-forecast`, lowercase,
  dashes) and unique among open channels; the UI shows it as `#budget-forecast`. Its
  description is the channel's topic.
- A **thread** is a task with `parent_id` = the channel task. Its root message is a message
  of the channel the server makes when the task gets its channel (`#<id> <title>`, by whoever
  made the move), which moves with it and goes when it is back in #inbox; its replies are
  its activity thread. Any kind (a coding task is a
  thread of its feature's channel).
- A channel's **top-level messages** are the channel task's `task_messages`. A message that
  starts a thread links to it: new column `task_messages.thread_task_id` (synced, NULL for a
  plain message).
- Existing tasks keep working: a task with no parent and not a channel shows in a
  **#inbox** pseudo-channel (top-level), so nothing gets lost and the board still shows all.
  *Move to channel* (a thread's menu, and `⌥⇧M`) sets its `parent_id`: it leaves #inbox and
  becomes a thread of that channel, or the first thread of a new channel.
- Why `parent_id` and not *builds on* (`task_context`): *builds on* is many-to-many and means
  "gets the results of"; a thread lives in exactly one channel, and the UI, unread counts and
  moving need that one answer. Both are set when the router starts a thread: `parent_id` for
  where it lives, *builds on* the channel for its context. A thread may still build on tasks
  of other channels.

`tasks` and `task_messages` are synced, so channels are on every computer.

### Read state and notifications

```sql
CREATE TABLE channel_reads (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
	last_read_id INTEGER NOT NULL DEFAULT 0, -- highest task_messages.id seen
	read_at INTEGER NOT NULL,
	notify TEXT NOT NULL DEFAULT 'default', -- default | all | mentions | muted
	followed INTEGER NOT NULL DEFAULT 0      -- a thread: you wrote in it or chose Follow
);
```

Synced, so what is read on one computer is read on the others. A row is a channel's or a
thread's (both are tasks). As in Slack, two levels (the exact table per level is in
[channels.md](channels.md); a channel's counts are its top-level messages only, replies count
in their threads):

- **Soft:** the channel is bold in the sidebar, the app icon gets a dot. Any new message you
  did not write in a channel that is not muted.
- **Hard:** a number on the app icon, an entry in *Threads* (or *Mentions*), and a system
  notification, **silent** (`Notification` with `silent: true`). It comes from: a reply in a
  thread you follow (you started it or wrote in it; an agent answering your question there is
  the main case), a question to you (`question: true`), `@jean` in a message, and every
  message of a channel set to *all*.
- **Mute** a thread or a channel (its menu, or `⌥⇧U`): a muted thread gives nothing but questions (they block an agent), a muted
  channel is greyed out and gives only mentions and questions, as in Slack.

The icon: `navigator.setAppBadge(n)` for the number, `setAppBadge()` with no number for the
dot; both work in the installed PWA (Chrome, Edge, Safari web apps on macOS). In a tab the
title (`(3) assistant` / `• assistant`) and the favicon show it instead.

### Search

An FTS5 index (modernc.org/sqlite has it; no new dependency):

```sql
CREATE VIRTUAL TABLE search_index USING fts5(
	body, title, author, channel UNINDEXED, kind UNINDEXED, ref UNINDEXED,
	created_at UNINDEXED, tokenize = 'unicode61 remove_diacritics 2'
);
```

Local (in `localTables`), rebuilt from the synced rows on open when it is missing or empty, and
kept current by triggers on `tasks`, `task_messages` and sessions' summaries. It holds task
titles and descriptions, activity messages (private channels, and company Slack messages that
reached a task), session summaries and memories. `remove_diacritics` makes `cokolada` find
`čokolada`.

## UI

A new top-level view, **Channels**, separate from the board (the board stays as the control
room: statuses, reviews, terminals). Each has its own address and its own installed app: the
same server serves `/channels` (the Channels app, its own PWA manifest with `start_url`
`/channels`, its own name and icon in the Dock) and `/` (the board, as today). Links between
them open the other app (a thread's *Open task* opens the task in the board app). Same
`app.js` modules, plain DOM, no framework.

```
┌─────────────┬──────────────────────────────────────┬──────────────────────┐
│ ⌘K Jump to… │ #budget-forecast        topic …   🔍  │ Thread               │
│             │                                      │ ┌ root message       │
│ Unreads     │  Jean  10:02  can we split the …     │ │ replies …          │
│ Threads     │  agent 10:03  started #612 ↗ 3 replies│ │ status: running    │
│ ─────────── │  agent 10:41  PR opened: …           │ │ [open task] [term] │
│ # inbox     │                                      │ └                    │
│ # budget-…  │                                      │                      │
│ # ideas-…  •│ ┌──────────────────────────────────┐ │ ┌──────────────────┐ │
│ ⧉ ai-agent  │ │ Message #budget-forecast         │ │ │ Reply…           │ │
│  (Slack)    │ └──────────────────────────────────┘ │ └──────────────────┘ │
└─────────────┴──────────────────────────────────────┴──────────────────────┘
```

- **Sidebar:** Unreads, Threads (threads with new replies or open questions), then channels,
  bold when unread, with a badge for questions. Company Slack channels carry a Slack mark and
  link to Slack too. Done channels are hidden (shown by search and the switcher with a
  "done" mark).
- **Channel:** messages oldest first, grouped by author and day, Markdown as today
  (`markdown.js`); a message that started a thread shows the thread's reply count, last reply
  time and its task's status (running, needs you, review, done). The composer posts to the
  channel's session (a new message to it, or a new session if none is open).
- **Thread panel:** the sub-task's root message, replies and status, a reply box that goes to
  the sub-task's session, and links to the full task dialog and its terminal.
- **New channel:** `⌥N` (Slack has no default for it) opens a name field and an optional
  first message; the router fills in the rest.

### Keyboard (Slack's defaults)

| Keys | Action |
|---|---|
| `⌘K` | quick switcher: fuzzy match on channel names, then recent threads |
| `⌘G` | search |
| `⌥↑` / `⌥↓` | previous / next channel in the sidebar |
| `⌥⇧↑` / `⌥⇧↓` | previous / next unread channel |
| `⌘[` / `⌘]` | back / forward in view history |
| `⌘⇧A` | All unreads |
| `⌘⇧T` | Threads |
| `Esc` | mark the current channel read (and close the thread panel) |
| `⇧Esc` | mark everything read |
| `↑` in an empty composer | edit your last message |
| `⌘.` | toggle the thread panel |
| `/` in an empty composer | focus search (Slack: `/` starts a command; here there are none) |

Browser caveat: in a normal tab the browser takes `⌘[`, `⌘]` and `⌘⇧T`, and `⌘G` is "find
next". The UI becomes an installable PWA (a `manifest.json` and a minimal service worker, both
static files in `web/`), and in its standalone window these reach the page. In a tab, each
taken one has a twin: `⌥[` / `⌥]` (in the Channels view they step through view history
instead of projects, which mean nothing there), `⌥⇧T`, and `⌥S` for search, all listed in the
shortcuts help (`?`).

The existing `shortcuts` table in `app.js` (with its tests in `shortcuts_test.go`) gets these
entries, scoped to the Channels view; the board's `⌥` shortcuts keep working everywhere
(`⌥G` stays *Go to Sessions*). The new search replaces today's `⌥S` task search, and `⌥N`
is free.

### Search syntax (Slack's)

Free text plus filters, combinable:

- `in:#channel` (and `in:#inbox`), `from:me`, `from:agent`, `from:@Name` (a Slack author)
- `before:2026-12-01`, `after:…`, `on:…`, `during:december` (also `during:2026-11`)
- `is:thread`, `has:pr` (a task with a `pull_request` field), `is:open` / `is:done`
- `"exact phrase"`, `-word`

Results grouped like Slack: messages (with their channel and thread, jump to the message),
then channels. `GET /api/search?q=…` parses the filters into SQL around an FTS5 `MATCH` and
returns ranked hits with snippets (`snippet()`); MCP gets a `search` tool, so agents can use
the same search.

## Router: the channel's agent

Each channel has a long-lived **channel session** (like a Slack channel connection's session
today; same `OrchestratorNote` style), which gets every top-level message of the channel:

- a question or a small thing: it answers in the channel itself;
- a piece of work: it creates a sub-task (`parent_id` = the channel, `context_from` the
  channel, a description of who asked what), picks its kind and workflow (`start_workflow`;
  coding for code), and posts "started #612" in the channel, which is the thread's root; the
  sub-task's session reports back with `report_to` and its messages land in the thread;
- a message in a thread goes to that sub-task's session (as Slack thread connections do now),
  not to the channel session;
- skills: the channel session and sub-task sessions get `list_skills` / `run_skill` and choose;
  naming a skill or workflow in the message forces it.

Context of long-lived channel sessions: when a channel session's context passes a limit, it
is handed off to a fresh one (`parent_id` on sessions already exists) whose first prompt is a
summary of the channel so far plus its open threads.

## Agents as members (a dynamic workflow)

Beyond the router, a channel can have **members**: agents described like employees, invited
into channels, who follow the conversation and step in when it is their job. The user talks to
them as to a team. A static workflow (implement → verify → review) is still there for the
fixed sequences; members are for everything that depends on what happens in the channel.

### What a member is

```sql
CREATE TABLE agents (            -- synced
	id INTEGER PRIMARY KEY,
	handle TEXT NOT NULL UNIQUE,  -- @reviewer, @pm, @qa
	name TEXT NOT NULL,
	role TEXT NOT NULL,           -- one line: what their job is
	instructions TEXT NOT NULL,   -- how they work and behave, when they step in, when not
	model TEXT NOT NULL DEFAULT '',
	skills TEXT NOT NULL DEFAULT '[]',   -- skill ids they may run
	can_start_work INTEGER NOT NULL DEFAULT 0, -- may create threads / start workflows
	created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE channel_members (   -- synced
	channel_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	session_id INTEGER,           -- its long-lived session in this channel
	joined_at INTEGER NOT NULL,
	PRIMARY KEY (channel_id, agent_id)
);
```

Adding and describing one, three ways, all writing the same row:

- **By talking to `@lead`** (the usual way): "trebam QA agenta koji testira svaki PR na review
  okolini prije reviewa". `@lead` drafts the handle, role and instructions as a card in the
  thread (*Create* / *Edit*); nothing exists until you confirm.
- **The *Agents* page** of the Channels app (`⌥⇧P`, like Slack's People): a form with handle,
  name, role, instructions (Markdown), model, skills (a picker from the skills list), may
  start work; *New from template* starts from a few built-ins (`@reviewer`, `@qa`, `@pm`,
  `@researcher`).
- **MCP** `create_agent` / `update_agent`, so any session can do it.

Descriptions improve like an employee's habits: "@reviewer, ubuduće ne komentiraj stil" makes
the agent propose an edit to its own instructions, applied once you confirm. Every change is a
revision (`agent_revisions`, as `memory_revisions`), so an older one can be restored.

The *Agents* page also lists each agent's channels, turns and cost; there it can be edited,
paused everywhere or deleted; `/invite @reviewer` in a channel, or the
channel's member list, adds one, and `/kick @reviewer` removes it. The router is itself a
member, `@lead`, present in every channel.

### How a member follows the channel

Waking every member's full session on every message costs N turns a message and fills their
contexts with noise. So each member has two parts:

1. **Attention** (cheap): on each new message, or batch of messages in a few seconds, of a
   channel or one of its threads, one small model call (Haiku-class, `claude -p` with no
   tools) per member gets its role, its instructions' "when to step in" and the last messages,
   and answers `{"engage": bool, "why": "…"}`. Events count as messages too: a PR opened, a
   workflow step finished, verify failed, a review requested.
2. **Work** (full): only when attention says engage, or the member is `@`-mentioned, or a
   thread it follows gets a reply, its session gets the new messages since its last turn and
   acts: answers in the thread, starts a review (`ask_review`), starts a sub-task if it may.

An `@reviewer` with "step in when a PR is ready for review, or someone asks about code
quality" then stays quiet through the planning and wakes on "PR opened" in a thread.

### Teams: inviting a group

A **team** is a named group of agents with a *playbook*, invited at once (`/invite @coding`)
into a channel or a single thread:

```sql
CREATE TABLE teams (             -- synced
	id INTEGER PRIMARY KEY,
	handle TEXT NOT NULL UNIQUE,  -- @coding, @review
	name TEXT NOT NULL,
	playbook TEXT NOT NULL,       -- Markdown: who does what, in roughly which order
	created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE team_members (team_id, agent_id, PRIMARY KEY (team_id, agent_id)); -- synced
```

The playbook is a guide, not a pipeline: every member reads it and its attention uses it
("after the PR is opened and verify passes, the three reviewers look at it side by side"),
so the order holds when things go as usual and bends when they don't (a reviewer asked a
question in the middle answers it). Today's workflows stay for the work that should run as
a fixed pipeline; a team is their conversational counterpart.

The agents come from the skills already there: an agent's instructions are its persona and
"when to step in", and it runs a skill (`agents.skills`) for the actual work, so the skills
are not copied. **@coding**, the counterpart of the Coding workflow:

- `@spec` — Spec guard and Spec refine (skills 4, 5): steps in on a new piece of work,
  asks you what only you can decide, says when the spec is good enough.
- `@dev` — Implement (12): builds once the spec is agreed, and is the fixer for everyone
  below; fixes from several reviewers that came in together go in one round.
- `@review-correctness`, `@review-regression`, `@review-platform` (18, 19, 20): step in
  together when the PR is ready and verify passed, each from its own angle; each says pass or
  lists findings, addressed to `@dev`.
- `@front-tester` — Front testing (7): steps in on a frontend PR after the reviews pass.
- `@merge-check` — PR ready to merge (8): last, when everyone else passed.

`verify check` is no agent: it is a **system event**. The app runs it after every push to a
thread's PR and posts the result in the thread (`verify: 2 findings`), where `@dev` and the
reviewers' attention see it. No model call is spent on it.

**@review** (reviewing someone else's PR) is the three reviewers plus a summary member
(skill 17).

Inviting a team adds each of its agents as a member on its own (`channel_members` gets a row
per agent, with `team_id` noting where it came from). So any one of them can be removed alone,
as in Slack: `/kick @review-platform`, or *Remove from channel* in the member list. The rest
of the team stays and the playbook goes on without it (`@lead` tells the others who left).
`/kick @coding` removes the whole team. Inviting the team again brings back only the missing
agents.

### Limits: soft, watched by @lead

Hard caps stop good work and miss bad loops; so limits are soft and `@lead` judges them.

- **Rounds are counted per pair** in a thread: a reviewer's findings followed by `@dev`'s fix
  is one round of that pair (`@review-platform ↔ @dev: 2`). Each agent (or the team's
  playbook) has a soft limit, 3 by default, as `max_rounds` today.
- **At the soft limit nothing stops.** `@lead` is woken with the pair's history: the findings
  of each round, whether they shrink, repeat or wander, what the fixes changed, cost so far.
  It decides:
  - progress (fewer findings, new ones are smaller): allow N more rounds, says so in the
    thread;
  - a loop (the same finding back, fix and review undoing each other, findings drifting off
    the spec): pause the pair (their attention stops in this thread) and ask you with
    `question: true`, which is a hard notification, with a short "what they disagree on";
  - out of scope (the reviewer wants something the spec does not ask): say so in the
    thread, mark the finding as follow-up (a new thread in the channel) and let the pair go on.
- **Where @lead's behaviour lives:** `@lead` is an ordinary agent, so its behaviour is its
  instructions (Markdown, with revisions) plus a few numbers:
  - **Instructions:** how it judges progress, a loop and scope ("a security finding is never
    out of scope", "on a frontend PR allow up to 5 rounds with @front-tester").
  - **Numbers:** the soft limit and backstop, set per agent and per team. A channel can
    override them, and a channel's own notes (its description) can add rules for that channel
    only ("u ovom kanalu budi stroži").
  - **Changing it over time:** the same way as any agent. Tell it in a thread ("@lead,
    ubuduće…"), or edit it on the Agents page. Every change is a revision and can be restored.
  - **Learning from your overrides:** every limit decision is logged (`lead_decisions`:
    thread, pair, rounds, decision, reason, cost, and your override, if any). It shows on
    `@lead`'s page and in the thread. When you override a decision, `@lead` proposes the edit
    to its instructions that would have made it decide your way. It applies once you confirm.
- **Hard backstop:** twice the soft limit, or a cost per thread (default $20), pauses the
  thread's members whatever `@lead` said, and asks you. Your reply in the thread (or
  *Resume*) lets them go on.
- **Other guard rails:**
  - agents' messages wake other agents only through attention;
  - when several members engage on the same message, `@lead` answers first and the others only
    add what is theirs;
  - a per-member and per-channel cap on full turns a day; attention calls are logged with
    their cost;
  - members' sessions are ordinary sessions (tmux, transcripts, costs on the board), so all of
    it can be watched and stopped from the control room.

### Company Slack

Same model, existing connections:

- **Auto-join:** the bot being invited to a channel makes a channel task with a channel
  connection; being removed, or the channel archived, disconnects and marks it done. Needs the
  `member_joined_channel` / `channel_left` / `channel_archive` events.
- **Socket Mode** replaces polling once every channel is taken: polling costs one
  `conversations.history` per channel every 5 s, and 20–30 channels exceed Tier 3 (about 50
  calls a minute). Socket Mode is an outgoing websocket (no public endpoint, fits the local
  setup) with an app-level token (`connections:write`). The websocket client: either
  `github.com/coder/websocket` (formerly nhooyr.io/websocket; small, no dependencies of its
  own, context-aware) or about 300 lines of our own (RFC 6455 handshake, masked client frames,
  fragmentation, ping/pong, close) plus tests. Either way about 200 lines of Socket Mode on top
  (`apps.connections.open`, envelopes and their acks, reconnect on `disconnect`). Decided: our
  own client (see phase 6 below).
- A Slack thread connection is the Slack form of a thread sub-task: the router makes one
  when it starts work from a Slack message. (Dropped in phase 4: `@lead` posts the outcome in
  the request's Slack thread instead.)

## Phases

Each phase is its own branch with tests, merged when `make test` is green.

1. **Model.** `tasks.parent_id`, the `channel` kind, `task_messages.thread_task_id`,
   `channel_reads`, *Move to channel*; API: list channels with unread counts, a channel's
   messages, a thread, mark read, mute; migration test on a populated old DB. MCP:
   `create_task` takes `parent_id`.
2. **View.** The Channels app at `/channels`: sidebar, channel, thread panel, composer, the
   keyboard table, notifications (soft, hard, mute), its PWA manifest. UI tests in the style
   of the existing `*_ui_test.go`.
3. **Search.** FTS5 index, triggers and rebuild, the query parser, `/api/search`, the search
   view and the `⌘K` switcher, MCP `search`.
4. **Router.** `@lead`: channel sessions, sub-tasks as threads, workflow and skill choice,
   handing off long channel sessions.
5. **Members.** Agents, teams (`@coding`, `@review` from the existing skills), invites,
   attention and work, verify as a system event, soft limits with `@lead`.
6. **Company Slack.** Socket Mode, auto-join and leave, polling kept as the fallback for a
   missing app-level token.

1–3 give a usable private Slack without any agent change; 4 makes it hands-off; 5 makes it a
team; 6 brings the company Slack in.

## Decided along the way

- Board and Channels are separate apps on separate addresses (`/` and `/channels`).
- Existing unparented tasks go to #inbox; any can be moved into a channel later.
- Private channels never post to the company Slack for now; the option stays open.
- Notifications as in Slack: soft and hard, silent, muting of threads and channels.
- Whether a member may start work (sub-tasks, workflows) on its own or only propose it for you
  to confirm is a setting per agent (`can_start_work`, off by default).
- Agents are added by talking to `@lead`, on the Agents page (with templates) or over MCP;
  instructions improve through conversation, with revisions.

## Decided in phase 2 (the Channels app, task #557)

- **Files.** The app is `web/channels/` (`index.html`, `channels.js`, manifest, icons), served
  at `/channels`; it loads the board's `app.js` and `markdown.js` for their helpers (`h`, `api`,
  pickers, the shortcuts table), and `app.js` boots the board only on the board's page. The
  service worker is `/channels-sw.js`, at the root so its scope can be `/channels` (the
  `start_url`, no slash); it caches nothing.
- **Shortcuts:** one table in `app.js`, each entry marked with its app (`apps: 'board' |
  'channels'`, both when left out); modifiers are read from the keys (`⌘⌥⇧`). In the Channels
  app the board's page keys (`⌥B/G/O/A/,`) open the board app; its task keys (`⌥T`, `⌥P`, `⌥R`,
  `⌥C`, `⌥W`, `⌥D`, `⌥M`, `⌥K`, `⌥J`) stay on the board. `⌥⇧P` (Agents) comes with phase 5.
- **⌘K and ⌘G before phase 3:** `⌘K` jumps among the channels by name; `⌘G`/`⌥S`/`/` open the
  existing task search, and a found task opens as a thread in its channel. Phase 3 replaces
  both.
- **The composer and thread replies post on the task's thread** (`POST /api/tasks/{id}/messages`).
  A thread reply answers an open question (as on the board); handing other messages to the
  channel's or the thread's session is the router's (phase 4).
- **`↑` edits your last message:** new `PATCH /api/task-messages/{id}` and MCP
  `edit_task_message`; only the author edits (the user theirs, a session its own), not Slack
  messages nor thread roots, and no "edited" mark (no new column).
- **Threads** also lists threads you don't follow while a new reply in them notifies (a
  question, `@jean`); otherwise such a question would notify nowhere. The badge is the
  channels' + #inbox's + channel threads' hard counts.
- **Read on view:** opening a channel or thread marks it read only while the window has the
  focus; #inbox is marked read only with `Esc` (its tasks are threads).
- **Slack mark:** `GET /api/channels` gives each channel `slack`, the link of its company
  Slack connection on this computer.
- **Enter sends** in the Channels app (Slack's way); the board keeps `⌘↵`.

## Decided in phase 3 (search, task #558)

- **The index is not a migration.** `search_index` is derived and local, so like the sync
  triggers it is made on every open (`store/search.go`): created when missing or when its
  definition differs from the build's (then rebuilt), filled when empty, its triggers replaced.
  An upgraded database gets it on first start; a later change of its columns needs no migration.
  Its five FTS5 shadow tables are in `localTables` too.
- **Its columns** differ from the plan's: `body, title, author, kind UNINDEXED, ref UNINDEXED`.
  Channel, status, dates and the like are not copied in: the query joins each hit back to its
  task, message, session or memory, so moving a thread, finishing a task or a channel's rename
  needs no reindex. A row's rowid is its source's id × 4 + its type, so triggers find it without a
  scan. A session is indexed only once it has a summary; a memory with its name, description and
  body.
- **"After sync"** needs nothing of its own: rows applied by sync (and a join's copy) go through
  the same triggers. Tested.
- **Words match by prefix** (`kol` finds `kolač`), phrases exactly; `-word` is a `NOT IN` over a
  second `MATCH`, so a query of filters and exclusions only works too (latest first).
- **Filters' details** Slack leaves open: `before:`/`after:` leave the day out (Slack's way);
  `during:` takes English and Croatian month names and picks the latest such month not after
  today; `from:agent` is sessions' and the workflow's messages and session summaries;
  `from:@Name` matches the start of a Slack author's name; `is:thread` is anything in a channel's
  thread (not #inbox tasks); `is:open`/`is:done`/`has:pr` look at the hit's task, so memories and
  standalone sessions' summaries drop out; repeated `in:`/`from:` are alternatives; `#123` (kept
  from the old task search) limits to that task; `today`/`yesterday` work as dates. Unknown
  `key:value` tokens are plain words (a URL stays searchable).
- **Groups:** messages, threads and tasks (non-channel task hits), channels, session summaries,
  memories; at most `limit` (50) each.
- **The search view** is a page of the Channels app (`#/search/<query>`), not a dialog: the
  thread of a hit opens in the panel beside the results, as Slack does; a channel's own message
  opens its channel at that message (`#/c/<id>/m/<msg>`, lit up). Only the latest 100 messages of
  a channel are loaded, so an older one says so instead of scrolling (paging back to it is left
  for later). Memories and summaries without a task open in the board app.
- **The board's `⌥S`** is the same search (`searchPanel` in `app.js`) in a dialog; a hit opens its
  task's dialog, a summary in its session, a memory on its page. The old task search stays for
  the pickers that link tasks (builds on, Move…).
- **`⌘K`** fetches the done channels (`?all=1`) and the 100 most recent tasks (`/api/tasks`) each
  time it opens; no new API. Fuzzy is prefix, word prefix, substring, then letters in order.

## Decided in phase 4 (the router, task #559)

- **No migration.** A channel's `@lead` is a session on its task with the trigger `lead`; the
  current one is the latest not handed off (`store.LeadSession`), or the session of the channel's
  Slack channel connection when it has one.
- **Lazy start.** `@lead` starts with the user's first top-level message, not when the channel is
  made: a channel nobody writes in costs nothing. The message is its first prompt.
- **What is routed:** only the user's messages (no session, no Slack author) that answer no
  question, on a channel (to `@lead`) or a thread (to its session), from any client (the board's
  activity thread too). #inbox tasks are not routed: a note on a board task stays a note.
- **The thread's session** is its workflow's conversation while a workflow runs (other steps take
  no messages, so the message stays on the thread and the response says why), else its latest
  session that is not a review's or bot's and not handed off, else a new one with the task's
  brief, reporting to `@lead`.
- **"started #N" is the root message** the server makes when `@lead` creates the sub-task with
  `parent_id` and its `session_id`; `@lead` does not post another.
- **Workflow events instead of per-step reports:** a workflow's sessions don't report to `@lead`
  (a Coding run would wake it at every step); `@lead` gets one message when a thread's workflow
  is done or needs the user. Sessions it starts itself use `report_to`.
- **Skills:** no new tools; `@lead` and thread sessions are told to use `list_skills`, and
  `start_session` with `skill_id` (`@lead`), or follow a fitting skill (a thread's session).
- **Handoff:** when idle with its context past `min(100k, window/2)` tokens, never after its first
  turn here (a new `@lead` already full would loop); the old session writes the brief
  (`HandoffPrompt`), the new one gets the channel's digest made by the app plus that brief.
  A failed handoff notifies and is not tried again for that session.
- **`@lead`'s turns leave the channel's status alone** (rule (b) skips channels).
- **Company Slack:** the same router for a Slack channel connection on a channel task (its session
  is `@lead`, note `SlackLeadNote`); connections to other tasks keep `SlackChannelNote`. The
  Slack thread connection per thread the plan mentions is left out: `@lead` posts a thread's
  outcome in the request's Slack thread, as Slack connections do today.

## Decided in phase 5 (agents and teams, task #560)

- **Agents and teams:** one migration with `agents`, `agent_revisions` (a JSON snapshot of the
  fields, like a memory's revision), `teams`, `team_members` (with `position`, the playbook's
  order), `channel_members` (with `team_id` and `session_id`) and `agent_proposals`; all synced. A
  handle is unique across agents and teams; two nodes making the same handle apart end with
  `@qa` and `@qa-2`.
- **`@lead` is agent 1**, made by the migration with the same id on every node, so edits to it
  sync like any row. Its fixed note (`LeadNote`: how it routes) stays code; its instructions
  (how it answers first, how it judges limits) follow in its system prompt, editable with
  revisions. It is in every channel without a `channel_members` row; its session is still found by
  the trigger `lead`.
- **Templates are code, not rows:** the four agent templates and the two team templates
  (`@coding`, `@review`); *Make @coding* creates the agents that don't exist and finds your
  skills by name (`Spec guard`, `Implement`, …), since skill ids differ between databases.
- **Proposals** are rows (`agent_proposals`) tied to the message that shows them; `@lead` uses
  `propose_agent`, `create_agent`/`update_agent` apply at once. The proposing session gets the
  decision as a message.
- **`/` in a message box** starts a command (`/invite`, `/kick`, `/remove`) instead of opening
  search; `⌘G`/`⌥S` search.
- **Who joined or left** is a channel message by the author `Channels`, not the user's, so it
  wakes no session; members' attention reads it (it is how "@lead tells the others who left").

- **Attention and work:** the store tells the app of every message added on this node (a hook
  after the write); only a task with members starts a batch (3 s). "A thread it follows gets a
  reply" is narrowed to *your* message in a thread the member has a session on: other agents'
  replies go through attention, so a reviewer and `@dev` don't wake each other on every message.
  A channel member woken by a thread's message works in a session on the thread (so its posts land
  there), one session per agent and task (trigger `agent:<id>`); `channel_members.session_id`
  is its session on the membership's own task. Members' turns leave task statuses alone.
- **`member_wakes`** logs every decision (and its cost); daily caps count its engaged rows
  (30 a member, 100 a channel, by local day). `can_start_work` off is enforced by denying the
  start-work tools to the member's sessions, not only by its note.
- **Events** are system lines only in threads with members (a PR recorded, a workflow step's
  pass/fail), so threads without members stay as they were.

- **`verify check` as a system event** is the generic *push check*: a configured command
  (`push_check`), since the checker is the user's own tool and not part of this repo. "After a
  push" is detected without webhooks: at the end of each turn on a thread with members and a
  PR, the PR's head is asked with `gh pr view`; a head not checked yet (in memory, so once more
  after a restart) runs the command.
- **Soft limits, how a pair and a round are seen:** members talk in plain messages, so a pair
  is "a member writes another's handle in a thread" (the finding), a round is "the other's next
  message there" (the fix). The fix that names the reviewer back doesn't open the reverse pair.
  Workflow steps keep their own `max_rounds` (fixer rounds in a Coding run); pairs are only
  for members.
- **Where the numbers come from:** the thread's own, else its channel's (`task_limits`), else the
  reviewer agent's `max_rounds`, else its team's, else 3; the cost limit the thread's, else the
  channel's, else $20. The backstop is 2× the pair's *base* limit, whatever @lead allowed.
- **Waiting and paused:** while @lead decides (`asked`) or after loop / out of scope (`paused`),
  agents' messages don't wake the pair's two members in that thread; the user's own messages
  still do. A held thread is the same for every member. Progress wakes the one waiting on the
  pair's last message (wake reason `resumed`).
- **@lead decides through a tool** (`decide_limit`), woken by a message like a thread event; the
  decision is logged in `lead_decisions` (with the thread's cost then) and said in the thread.
  Loop asks the user with a question (a hard notification). The backstop's hold is logged as a
  decision `hold`. Overrides are `override_decision` / buttons in the thread panel; @lead is told
  and asked to propose an edit of its own instructions through `propose_agent`, which the user
  confirms like any proposal.
- **Daily budget** is the members' daily turn caps, not dollars: a full turn's cost is known only
  after it.

## Decided in phase 6 (company Slack, task #561)

- **Our own websocket client** (`internal/websocket`, RFC 6455: handshake, masked client frames,
  fragmentation, ping/pong, close; no extensions), no new module; its server side (`Accept`) is
  there for the fakes. Socket Mode is `internal/slack/socket.go`, its fake server
  `internal/slack/slacktest`.
- **Events take messages in; polls catch up.** Message events go through the same routing,
  recording and delivery as a poll (`takeInSlack`), deduplicated by `(channel, ts)`. Each new
  connection (hello) kicks one poll, which takes in what came while there was none (the app off,
  a reconnect); otherwise the channels are polled every 5 minutes as a safety net (and to end
  the connections of tasks done here). Without an app-level token everything is as before:
  polling every 5 s, no auto-join.
- **Batching:** an event waits a second (`App.SlackBatch`) for others, so lines typed in a row
  reach a session as one message, as a poll's did.
- **Ack first:** every envelope is acknowledged as it is read, before its event is handled (Slack
  retries after 3 s); a retried event is taken in once (the dedup).
- **Auto-join** makes the channel task and a connection *without a session*; the `@lead` starts
  lazily with the first message (Slack's: `deliverSlack` starts it with them; yours: the router
  starts it), and a `@lead` started or found for a channel adopts its session-less Slack
  connection before its turn, so its first turn already has the Slack note. Joining does not
  cost a turn. A name taken by an open channel gets `-2`, `-3` …; one that is no channel name
  becomes `slack-<id>`. Project 1. Channels the bot was in before are not scanned for.
- **Leaving** (`channel_left`/`group_left`/`member_left_channel` for the bot, `*_archive`,
  `*_deleted`) ends every connection to the channel; only a *channel* task connected to the whole
  of it is marked done (`SetStatus`, so a workflow stops too). A board task connected by hand
  keeps its status and gets a notification: marking someone's task done because a Slack channel
  closed would surprise.
- **No Slack thread connection per thread** (as phase 4 decided, against the task's first
  wording): `@lead` posts a thread's outcome in the Slack thread it came from.
- **Members' replies go to Slack** marked `*@handle:*`: on the channel, in the thread of its
  latest Slack message (`reply_to`/`top_level` as for any session); in a thread, in the Slack
  thread its work was asked in, which is worked out without a new column: the thread's root must
  be a session's of the channel (`@lead` started it) and the Slack thread is that of the latest
  Slack message the channel had then (`Store.SlackRequestThread`). Otherwise (a thread you moved
  in) it stays here. The app's own lines (author `Channels`) stay here, and private channels
  never post to Slack.
- **No migration**, no new API or MCP tool: the new state is config (`slack_app_token_file`) and
  rows the existing tables hold.

## Open questions

- The default soft limit (3 rounds a pair) and the hard backstop (2× and $20 a thread).
