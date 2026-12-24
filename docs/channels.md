# Channels

A Slack-like layer over tasks (plan: [channels-plan.md](channels-plan.md)). Phase 1 is the
model and the API, phase 2 the Channels app at `/channels`, phase 3 search, phase 4 the router
(`@lead`).

## The Channels app

Open `http://localhost:6767/channels` (the board links to it as *Channels ↗*). It is its own
app: install it from the browser (Chrome: ⋮ → *Cast, save and share* → *Install page as app*;
Safari: *File → Add to Dock*) and it gets its own window, name and Dock icon, apart from the
board at `/`. Links between the two open the other app in its own window: *Open task ↗* in a
thread, *Open in board ↗* on a channel, and the board's `⌥B`/`⌥G`/`⌥O`/`⌥A`/`⌥,` keys.

- **Sidebar:** *All unreads*, *Threads*, then `# inbox` and the open channels by name. A channel
  with something new is bold, a red number counts what notifies, a muted one is grey, a company
  Slack channel has `⧉`. *Jump to…* (`⌘K`) and `+` (`⌥N`, a new channel with an optional topic and
  first message). The **status bar** at its bottom stays in view and shows how many agent sessions
  are working right now, in every workspace (workflows', bots' and reviews' too; idle ones don't
  count), updated every 3 seconds.
- **Channel:** its messages, oldest first, by day and by runs of one author, Markdown as on the
  board; a red *New* line before the first message you hadn't read. A message starting a thread
  shows its replies, the last one's time, its task's status and what in it notifies; click it to
  open the thread. Hovering a message shows *Reply in thread* (see [Reply in thread](#reply-in-thread)).
  The header has the topic, the notify level (*Every new message*, *Notify on
  every message*, *Only mentions and questions*, *Muted*), the members (only you until agents
  join, phase 5), the channel's task in the board, and a `⋯` menu with the
  [folder](#the-channels-folder) its agents start in.
- **Composer:** Enter sends, ⇧Enter a new line, `↑` in an empty box edits your last message
  (Enter saves, Esc leaves it), `/` in an empty box opens search.
- **Jump to…** (`⌘K`): type part of a name; channels (done ones too, marked *done*), #inbox, *All
  unreads* and *Threads* come first, then the 100 most recent threads and #inbox tasks. It matches
  the start of a name, the start of a word, anywhere, or the letters in order (`bf` finds
  `budget-forecast`); accents don't matter. A thread opens in its channel.
- **Search** (`⌘G`, `⌥S` or `/`): a page with the box at the top and the hits below, grouped as in
  Slack (see [Search](#search)). `↑`/`↓` choose, Enter opens: a thread (or a reply in it, or an
  #inbox task) opens in the panel next to the results, a channel's own message in its channel,
  scrolled to and lit up, a channel as itself, a memory or a session without a task in the board
  app. The address keeps the query (`#/search/<query>`), so back and forward work. A message to a channel goes to
  its `@lead` (see [The router](#the-router-lead)).
- **Local paths** in a message (`/Users/…`, plain, in backticks or as a link's address) that exist on
  this computer are links: a click opens a folder in Finder, and only reveals a file or an app
  there, never runs it (`POST /api/local-paths/check` and `/api/local-paths/open`).
- **Thread panel** (right): the root message and replies, the task's status and kind, *Follow*,
  *Mute*, *Move…*, *Open task ↗* and *Terminal* (its latest session's tmux). A reply goes on the
  task's thread and goes to the thread's session. Channels have no questions (see
  [@jean](#jean-no-questions-in-channels)).
- **#inbox:** each task in no channel, as a thread, by last activity. It has no composer;
  `⌥⇧M` on an open one moves it to a channel, a new channel, or back.
- **All unreads:** the new messages of every channel, each with *Mark read*.
- **Threads:** as in Slack, the threads you wrote in (a reply, or the message a thread was started
  on) or follow, and any with new replies for you, read ones too (archived ones too, not those of
  an archived channel), of the open workspace: unread ones in bold with their count, the newest on
  top; every one with something new, read ones up to 50. Each shows the message it started on and
  its last three replies (all the new ones, up to ten), with a *New* line before the unread ones; *Show N more replies* opens the whole
  conversation in place; its reply box (Enter sends) answers in the thread, and its title opens it. The title row has a background of its own, apart from the messages. The sidebar's count is still the followed
  threads with new replies or an open question, and any thread whose new replies notify (a
  question, `@jean`).

Opening a channel or a thread marks it read while the window has the focus (coming back to the
window does it for the one in view). So does a reply from the Threads view's reply box. `Esc` marks the channel read (in #inbox: all its tasks) and
closes the thread panel; `⇧Esc` marks everything read.

### Notifications

The server decides what is new and what notifies (below). The app shows it:

- installed, a number on the Dock icon for what notifies (`navigator.setAppBadge(n)`), else a
  dot for anything new; in a tab, the title (`(3) Channels` / `• Channels`) and the favicon;
- a **silent** system notification (`Notification` with `silent: true`) each time a channel's or
  a thread's notifying count grows, but not for the one in view while the window has the
  focus; clicking it opens that channel or thread. *Turn on notifications* in the sidebar asks
  the browser once.

The badge's number is the channels' and #inbox's notifying messages plus those of channel
threads in *Threads* (#inbox's tasks are already in its count).

### Keyboard

`?` lists them. In the installed app the `⌘` keys reach the page; in a browser tab the browser
keeps `⌘[`, `⌘]`, `⌘⇧T` and `⌘G`, so each has an `⌥` twin.

| Keys | |
|---|---|
| `⌘K` | jump to a channel or a recent thread (fuzzy on names) |
| `⌘G`, `⌥S`, `/` | search (Slack's syntax); again on the search page, back to its box (in a message box `/` starts a command: `/invite`, `/kick`) |
| `⌥↑` / `⌥↓` | previous / next entry in the sidebar |
| `⌥⇧↑` / `⌥⇧↓` | previous / next channel with something new |
| `⌘[` / `⌘]`, `⌥[` / `⌥]` | back / forward |
| `⌘⇧A` | All unreads |
| `⌘⇧T`, `⌥⇧T` | Threads |
| `⌘.` | hide or show the thread panel |
| `⌥N` | new channel |
| `⌥⇧M` | move the open thread to a channel |
| `⌥⇧U` | mute or unmute the open thread, else the channel |
| `⌥⇧P` | the Agents page |
| `Esc` / `⇧Esc` | mark the channel / everything read |
| `↑` in an empty box | edit your last message |
| `⌥B` `⌥G` `⌥O` `⌥A` `⌥,` | the board's pages, in the board app |
| `⌥H`, `?` | key hints, this list |

The board keeps its own keys (`⌥T`, `⌥[`/`⌥]` projects, …); the table in `app.js` marks each
entry with the app it works in. The board's `⌥S` is the same search in a dialog: Enter opens the
hit's task (a summary in its session, a memory on its page).

### Reply in thread

As in Slack, any top-level message of a channel (yours, `@lead`'s, a session's, a *Channels* line,
one from Slack) can get a thread: hover it → *Reply in thread*. A message that has a thread opens
it. Otherwise the panel shows the message as the root with an empty *Reply…* box
(`#/c/<id>/r/<message id>`) and nothing is made yet; the first reply makes the thread, a real
thread task (kind `task`, the channel's project, *builds on* the channel, titled by the message's
first line without Markdown, at most 80 characters; *Reply to message N* when it has no text), the
message becomes its root, *anchored*, and the reply its first message, in one transaction. Then it
is a thread like any: summary under the message, Threads, Follow, Move…, work. Messages in a
thread and #inbox rows have no *Reply in thread* (threads don't nest).

Who gets your reply: the session that last named `@jean` in the thread since your previous reply
gets it (as `The user answered your question …`), and a root a session wrote naming `@jean` gets
every reply (when that session is a member's, it gets the reply once, as the member's wake: see
[How members follow a channel](#how-members-follow-a-channel)); else a thread with a session of its own gets it as any thread does; otherwise its
members first (`routed.members`), and only if none of them takes it, or you name `@lead`, the
channel's `@lead` (started if it has none) gets `[#name] Jean in thread #N (reply to task_message
M) — task_message K: …` with the replied message, and passes it to the agent it concerns, answers
in the thread, starts work on the thread, or, when no agent can answer, tags you there with
`@jean` (so you are notified; nothing waits on you). Nothing of a reply thread goes to company Slack.

Agents answer in threads too, so the channel keeps one message per idea: a session's
`post_task_message` on a channel (one with no Slack connection it goes to) answers your latest
message there and goes into that message's thread, made by the first answer as above. Only `top_level: true`, for news that is an idea of its
own, keeps it at the top.

### Reactions

Hover a message → ☺ puts an emoji on it (✅ 👍 👀 ❤️ 🎉 🙏). Reactions show under the message as
chips, each with how many put it on and, on hover, who (*You*, or an agent's name); clicking a chip
puts yours on or takes it off.

- **✅ retires a task.** Your ✅ on a thread's message, or on the channel message a thread hangs on,
  marks the thread's task done (a workflow under way stops) and archives it, so finished ideas leave
  the board; on an ordinary task's message it retires that task. On a channel message without a
  thread it is just an emoji (a channel is never archived). Taking the ✅ off brings the task back on
  the board, still done.
- **👀 means an agent has taken your message up.** The app puts it on, not the agent's prompt: the
  channel's `@lead` when the router hands it your message, the thread's session it goes to, the
  session whose question it answers (by its title when that is an `@handle`, else *session #N*),
  and each member as it is woken to work on it (by its handle). `@lead` routes every channel
  message but reacts only to those it handles: not to one naming a member (`@coder …`), and its 👀
  comes off when a member is woken to work on the message. A message nobody takes (a note on a
  task with no open question) gets none.

Reactions are kept on the message (`task_messages.reactions`, a JSON array of `{emoji, by}` in the
order put on; `by` empty is you). Agents don't react through MCP.

### Reminders

Hover a message → ⏰ *Remind me about this*: in 30 minutes, in 1 hour, in 3 hours, tomorrow at 9:00,
next Monday at 9:00 (on a Monday, the one a week on) or *Custom…* (a date and time), in your local
time. When it is time, the computer that set it fires it: a notification on the message's task
(*Reminder: Ana in #general: …*; it stays on the board's panel even when the task is done), and in
Channels a system notification with sound that opens the message, counted in the badge. The sidebar
shows **Reminders** while there are any (`#/reminders`): the fired ones under *Due* (*Snooze*
brings one back later), the pending ones under *Upcoming* (*Change*, *Cancel*); each opens its
message (a channel's own in its channel, else its thread). Opening a fired one, there or from its
system notification, takes it off, as in Slack. Reminders are kept in
`message_reminders` and go with their message. An agent sets one when you ask it to (MCP
`set_reminder`, `list_reminders`, `cancel_reminder`).

## The router (`@lead`)

Each channel has a long-lived agent session, `@lead` (a session on the channel's task with the
trigger `lead`, titled `@lead`). It starts with the first message you write in the channel, and
gets every top-level message you write there after, as `[#name] Jean — task_message N: …`.

- **Small things** (a question, a status, what a thread found) it answers itself, in the channel.
- **Work** lives in the thread of your message that asks for it: `@lead` creates a sub-task
  (`create_task` with `parent_id` the channel, `reply_to` your message, *builds on* the channel),
  which hangs on your message as a [reply thread](#reply-in-thread) does, so nothing new is posted
  in the channel. If it already answered there, that thread becomes the task. Only work that answers
  no message of yours (from Slack, a follow-up), or a second piece of work from one message, gets a
  thread with a root message `#<id> <title>` of its own (no `reply_to`; `session_id` itself, its
  author). It picks the kind and project, and hands the work to the channel's **members**: once it is ready it gives the
  [go](#first-agree-then-work), one line in the thread with the handle of the member whose job it
  is (`@coder build what this thread's description asks`), which wakes it. The channel's members follow its threads, so a thread needs
  no invites of its own. `@lead` decides from the members' roles whether another opinion is needed
  first; no one is a step that must be waited for. So the process isn't declared by a kind's workflow but follows
  from who is in the channel.
- **No workflows from `@lead`:** only you start a workflow in Channels (see
  [@jean](#jean-no-questions-in-channels)); when your message asks for one, `@lead` says in the
  thread which should run. With no member fit for the work it starts a plain session on the
  thread (`start_session` with `report_to` itself, `skill_id` when a skill fits; a skill named in
  the message is the one it uses) and says in the channel which agent was missing, so you can
  invite one.
- **Reports** come back to it: sessions it started with `report_to` report each turn's end, and
  when a thread's workflow is done or needs you it gets `[#name] Thread #N "title": …`. The
  thread's sessions post in the thread themselves, so it posts in the channel only what the
  channel should know.
- **Your message in a thread** goes to the thread's session, not to `@lead`: to the conversation
  of its workflow while one runs (no other step takes messages: then it stays on the thread and
  the app says so), else to its latest session (not a review's or a bot's, nor a member's). With
  none, the thread's members take it (`routed.members`; they follow the thread and wake on it as
  below), and only when it has no member that isn't paused, its own or its channel's, a new
  session starts with the task's brief and your message, reporting to `@lead`. An answer to an open
  question goes to the session that asked, as before. This holds wherever you write it: in the
  Channels app or on the board's activity thread.
- **Handoff:** once a `@lead`'s context is past 100k tokens (or half its model's window, if
  smaller; `App.LeadContextLimit`) and it is idle, it writes a brief and a new `@lead` (its child,
  `sessions.parent_id`) starts from the channel's digest (topic, the latest 40 messages, the open
  threads and their latest sessions) and that brief. Messages queued meanwhile go to the new one.
  Never after a session's first turn, so a new `@lead` can't loop.
- **Reply threads** (see [Reply in thread](#reply-in-thread)): while one has no session of its
  own, your replies in it come to `@lead` with the message replied to; it answers, passes them
  on (`send_message` to the session concerned, or a member's `@handle`), starts work on the thread
  (`start_session` with `report_to` itself), or tags you with `@jean` when no
  agent can answer.
- **Company Slack:** a channel task connected to a Slack channel has one `@lead`: the
  connection's session (connecting takes the existing `@lead`, or starts one). It gets the Slack
  messages as before and your messages from the Channels app; its note adds the Slack ways
  (reply in the request's Slack thread, post the outcome there). A handoff moves the connection to
  the new session.

### The channel's folder

A channel's agents start in the first of these that is set: the thread's own folder (the board's
*Working directory*), the channel's, its project's, the app's (`App.Folder`; `folder` and
`default_folder` in `GET /api/tasks/{id}`). The channel's `⋯` menu shows the one in effect and
where it comes from; *Change folder…* sets the channel's (the task's `workdir`; it must exist) or
clears it. The channel's folder comes before the project's also for a thread of another project.

A Claude conversation stays in the folder it started in, so after a change the channel's next
message starts a new `@lead` there, with the channel's digest, and a new session of each member
woken in the channel. One at work, or with messages waiting, finishes those first. Sessions of
threads already under way go on in the old folder, where their work is; a company Slack
connection's own session stays too.

### When an agent can't start

If the CLI doesn't start, the app says so in the thread of each message the agent was given
(making the thread if there is none), as *Channels*: `@lead could not start: <why>.` The
terminal's screen is in the session. The line wakes no agent (a member could fail the same way
again and again). After a `@lead` that never started, the next one gets the channel's digest, so
it sees what was left unanswered.

A new folder makes Claude ask whether to trust it. The app answers *Yes*, pressing Enter only once
Yes has stayed selected for 750 ms: the CLI draws the prompt anew about 200 ms after it first
shows, back on *No, exit* (`trustAnswer` in `internal/agent/start.go`).

## @jean: no questions in channels

In channels and their threads nothing waits on you (tasks #582, #586): no message becomes an
open question, no conversation turns *needs you*. Whoever needs you asks by name, as in Slack:
`@jean` in the message. A session's message that names you sends you a notification (*@coder
mentioned you: …*) and counts as hard (see [Read state and
notifications](#read-state-and-notifications)), in a muted thread too; your reply in the thread
reaches the members and sessions as any message does.

A mention pings you as a question used to (task #591): the Channels app reads the unread
notifications too and shows a system notification **with sound** for each new mention (*… mentioned
you: …*; clicking it opens the thread), not for the thread or channel you are looking at; its
thread's silent notification is left out. It has the board app's tag (`assistant-<id>`), so with
both open the system shows it once. Other things that notify stay silent there.

- **You are a member** as the user: `@jean` is first in a channel's or thread's members
  (`GET /api/tasks/{id}/members`, `list_members`: `{"handle": "@jean", "name": "Jean", "user":
  true}`), without *Remove*, and first in the composer's @-dropdown. It is no stored member: nothing
  wakes, pairs or limits you, and `/invite @jean` or `/kick @jean` is refused (*@jean is the user,
  not an agent*). Writing `@jean` wakes no agent.
- **Your reply** goes where any of yours goes: in the channel to `@lead`, in a thread to its
  session or members; but in a thread, the session that named `@jean` there since your previous
  message gets it, and a reply thread made on a session's `@jean` message stays that session's.
- **A session in Channels** (any session on a channel or one of its threads but a workflow's,
  see below; `App.inChannel`) that posts with `question: true` gets a plain message instead: the flag is
  dropped, and `@jean ` is put in front of the body when it doesn't name you already. Its activity
  note (`ChannelsActivityNote`) tells it to ask by `@jean`.
- **Its turn's end** no longer flags *needs you* for a reply ending in `?` or AskUserQuestion; a
  tool refused for want of your permission, a plan to approve and a terminal waiting for your
  permission still do, because they block it until you act.
- **A held thread** says `@jean Held (decision #N): … Let go on the thread, or set_limits held
  false …`, and `@lead`'s loop decision `@jean @lead paused … How should they go on?` (yours carries
  no `@jean`): plain messages, not questions, that ping you as a mention does (*Channels mentioned
  you: …*). *Let go* still releases a held thread.
- **Only you start a workflow in Channels.** An agent's `start_workflow` on a channel or a thread
  is refused (400), and its `create_task` with `ready: true` there makes the task but leaves it in
  the backlog with a `ready_error`; `@lead`'s and the members' notes say so. Elsewhere agents may
  start workflows as before, and you may start one anywhere.
- **A workflow's step or fixer** (session trigger `workflow`, in a workflow you started), even on
  a thread, still asks with `question: true` and turns the workflow *needs you*, and its turn's
  end flags *needs you* as before: a run waits on you by design.
- **Outside Channels** questions work as before: sessions on board tasks ask with
  `question: true` and wait for your answer.

Questions already open in channels and threads when this came were closed by a migration (rows
kept, their sessions' *asked a question* waits cleared).

## Company Slack channels

With Socket Mode on ([slack.md](slack.md) §8) every Slack channel the bot is invited to becomes
a channel here on its own: named after it, its purpose as the topic, connected to the whole Slack
channel, with a "Connected to Slack #…" line. Its `@lead` starts with the first message, from
Slack or from you, and is the connection's session. In the sidebar it carries the Slack mark.

- **Slack's messages** come to the channel under their authors and go to `@lead` (a few in a
  row as one message); a reply in a Slack thread connected to a task of its own goes there.
- **Your messages** in the channel go to Slack too, marked "_(iz assistenta)_", and to `@lead`.
- **Members' replies** go to Slack marked with their handle (`*@reviewer:* …`): on the channel
  in the thread of its latest Slack message, in a thread `@lead` started in the Slack thread the
  work was asked in. A thread you moved there and the app's own lines (author *Channels*) stay
  here; so do threads' sessions' own messages: `@lead` posts the outcome in Slack.
- **Removed, archived or deleted** in Slack: the connection ends and the channel is done.
- **Archived here** (see [Archiving a channel](#archiving-a-channel)): its connections end at
  once; the bot stays in the Slack channel. Unarchiving doesn't reconnect it.
- **Private channels** (made here) never post to Slack.

A channel's `@lead` turns don't change the channel's status. A `@lead` runs on the computer
where it started; a message written on another computer stays on the channel and the app says
why it was not passed on. A hub routes nothing.

`POST /api/tasks/{id}/messages` returns where your message went: `routed: {session_id, started,
queued, error}` (left out for tasks in no channel, sessions' and Slack messages, and answers).

## Agents and teams (members)

Besides `@lead`, a channel or a thread can have **members**: agents described like employees,
who follow the conversation and step in when it is their job.

- **An agent** (`agents`) has a handle (`@qa`: lowercase, digits, single dashes, at most 40;
  `@jean`, `@channel`, `@here`, `@everyone` are reserved), a name, a role (one line), instructions
  (Markdown: how it works, when it steps in and when not), a model, the skills it runs, *may start
  work* (`can_start_work`, off by default: it proposes threads and workflows for you to confirm),
  *paused* (woken nowhere), and two numbers, `max_rounds` (its soft limit of review rounds a pair,
  0 = the default 3) and `daily_turns` (0 = the default). It is a file, and
  its history is git's (see *Agents, teams and skills are files*).
- **`@lead` is the agent with id 1**, made by the migration on every node: its handle can't change
  and it can't be deleted, but its instructions are yours to edit. A channel's `@lead` session gets
  them in its note, after the fixed part that says how it routes; they say how it answers first and
  how it judges soft limits. It is in every channel and not listed among members.
- **The Agents page** (`⌥⇧P`, *Agents* in the sidebar, `#/agents`): the agents and teams, a form
  for each, *New agent* (blank or from a template: `@reviewer`, `@qa`, `@pm`, `@researcher`), each
  agent's channels, sessions and cost, *Delete*.
- **The Skills page** (*Skills* under *Agents* in the sidebar, `#/skills`): the same skills as the
  board's *Settings → Skills*, with a form for each, *New skill* and *Delete*. A save writes
  the skill's file.
- **Teams** (`teams`, `team_members`): a handle, a name, a playbook (Markdown: who does what, in
  roughly which order) and its agents in order. *Make @coding / @review from your skills* makes the
  built-in team with its agents, each running your skill of that name (`@spec`: Spec guard and
  Spec refine; `@dev`: Implement; `@review-correctness`, `@review-regression`,
  `@review-platform`: Review: correctness / regression risk / platform and security;
  `@front-tester`: Front testing; `@merge-check`: PR ready to merge; `@review-summary`: Review
  summary). Agents that exist already are reused, and a skill not found is reported.
- **Members** (`channel_members`, of a channel or a thread): `/invite @qa` in a message box, or
  *Invite* in the channel's member list (`👤`), adds one; `/invite @coding` adds each of the team's
  agents on its own, noting the team (`team_id`), and inviting it again brings back only the
  missing ones. `/kick @review-platform` (or *Remove*) removes one alone; `/kick @coding` removes
  all the team brought. A line by *Channels* says who joined or left. `@lead` can't be invited
  nor removed.
- **Proposals:** ask `@lead` for an agent ("trebam QA agenta koji…"), or tell it to change one
  ("@reviewer, ubuduće ne komentiraj stil"): it calls `propose_agent`, which posts a card on its
  message (*Create* / *Apply*, *Edit…*, *Dismiss*). Nothing exists or changes until you confirm;
  the session hears your decision.
  `create_agent` / `update_agent` change agents at once (for sessions you ask directly).

### Agents, teams and skills are files (`agents_dir`)

Agents, teams and skills are defined by Markdown files in `agents_dir` (config key, or
`-agents-dir`; a leading `~/` is the home directory; default `agents/` next to the database), and
nowhere else. Git is their history, and shares them between computers: to restore an old version,
take it from git. Jean's are in this repository, `agents/`
(`"agents_dir": "~/workspace/assistant/agents"`).

- **One file per agent**, `<handle without @>.md` (`qa.md`, `lead.md`), **per team**
  `teams/<handle>.md`. The file's name is the handle. A frontmatter holds the settings, the body is
  the instructions (a team's playbook):

  ```
  ---
  name: QA
  role: Tests what a thread's work changed
  model: opus
  skills: ["Front testing"]
  can_start_work: false
  paused: false
  max_rounds: 0
  daily_turns: 0
  ---

  ## How I work
  …
  ```

  A team has `name`, `max_rounds` and `agents: ["@dev", "@qa"]` (handles, in the playbook's order).
- **One file per skill**, `skills/<slug>.md`: the slug is the skill's name in lowercase letters and
  digits, the rest dashes (*Review: correctness* → `review-correctness.md`). The frontmatter has
  `name` (the real one, which must give the file's name: else the file is skipped), `description`,
  `model` and `artifact`; the body is the prompt template. Two skills can't share a slug.
- A name in a file that this computer has no skill or agent of is left out here but stays in the
  file. A file with a key the app doesn't know or a bad value counts as it was before (not at all
  after a restart); the log says why, once. A file named like no handle (`Bad_Name.md`) is
  skipped; `README.md` is allowed. Without `lead.md`, `@lead` is as the database last had it.
- **What the database keeps** (`internal/store/defs.go`): an id for each handle and skill name,
  made when its file is first seen, which memberships, wakes, sessions, workflows and bots refer
  to. Ids are each computer's own.
- **Reads and saves.** Every read looks at the files (parsed again only when one changed), so an
  edit by hand or a `git pull` counts at once. A save in the app writes the file. Renaming moves
  the file, keeps the id, and follows in the files that name it (an agent's `skills`, a team's
  `agents`); deleting removes the file, the id and those names.
- **By hand**, a file deleted hides its agent; its id and memberships stay, so they are back with
  the file (a branch without it was checked out). A file renamed by hand is a new agent or skill,
  and a workflow step or bot that ran the old skill wants it picked again.
- **Git** (`internal/agentfiles`): when `agents_dir` is in a git work tree, its changes, the app's
  and those made by hand, are committed soon after (every 5 seconds, and after a save) on the
  branch checked out, only them (what else is staged stays staged), as `agents: wrote qa.md, …`,
  and pushed (`git push`, never asking for credentials). A failed commit or push is logged and
  tried again a minute later. A directory with no agent files commits nothing. The app never
  pulls: `git pull` brings the other computers' changes.
- **From before:** the database used to define them. At the first start, what it has and this
  computer has no file of yet is written out; a file that is there wins. The old columns,
  `team_members` and `agent_revisions` stay in the database, unused.
- With hub sync (docs/sync.md) ids and memberships travel through the hub, the files don't: share
  them through git.

### First agree, then work

Work in a thread starts on a **go**, not on the first message (task #607; `internal/app/ready.go`,
`stop.go`). The model judges; the app enforces what needs no judgment.

- **The rule** (`ReadyRule`) is in the system prompt of every agent in Channels, before its own
  instructions: has Jean finished, is there enough to start, who is needed, then the go. `@lead`
  judges it, or the agent he addressed himself.
- **`give_go`** (`POST /api/tasks/{id}/go`) posts one line, what is being done and by whom, and
  records the go (`thread_gos`). `@lead` may give it; a member only when you named it in the thread
  (or answered its `@jean`). Starting a session or a workflow on a thread is its go too. On a
  channel the go is for the thread the line lands in. Threads from before have theirs.
- **Without a go** each member woken is told so and only to read and discuss. One you didn't address
  yourself can't use the tools that edit files meanwhile (a `PreToolUse` hook refuses them, and the
  go lifts it at once; `Bash` is not blocked and could still write), and your messages in the thread go to `@lead`, unless you addressed a member
  there yourself. The panel shows *no go yet*. The go stays for the thread's later requests, which
  its agents judge by the same rule.
- **`@lead` names a member without a go** (`post_task_message` in a thread): the member is woken but
  can't start, so the result carries a `note` telling `@lead` to call `give_go` if it handed over
  work, and to do nothing if it only asked for an opinion (task #616).
- **While you type** nothing you wrote is passed on and no member is woken there: the message box tells the
  app (`POST /api/tasks/{id}/typing`), and typing in a thread holds its channel too. Otherwise your
  message goes on after 3 s (`routed.held`; kept in `held_messages` over a restart).
- **More to come** ("više u threadu"): the agent calls `wait_for_more` (`POST
  /api/tasks/{id}/wait`) and posts nothing. Your next message to it ends the wait, else the app wakes it once
  you have written nothing for 4 minutes (`App.QuietWait`), to judge again.
- **While an agent works** your messages reach it after its next tool call: the message is queued
  and offered in a file next to the tmux session's events, and the CLI's `PostToolUse` hook brings
  it into the turn (`agent.RunHook`). What the turn doesn't take is its next turn, as is a message
  longer than 8000 bytes, or one to a CLI started before this came.
- **"Čekaj"** at the start of your message (also `stani`; `pričekaj`, `stop`, `wait`, `hold on` alone or
  before punctuation; not "čekaj na …", "čekaj dok …") stops at once, with no model, whoever works on that thread, or only those it
  names; in a channel, the sessions of the channel itself, not of its threads. They put ✋ on it, the
  go is taken back and what was waiting to wake agents is dropped. If it says nothing more, nobody is
  woken: your next message goes on. *✋ Stop* in the thread's panel (`POST /api/tasks/{id}/stop`),
  shown while someone works, does the same. Workflows' steps are stopped with the workflow.

### How members follow a channel

Every message added on this computer to a channel or a thread with members (yours, sessions',
Slack's, the app's lines) joins a batch; 3 s after the first one the app decides which members
of the thread and of its channel it wakes (once each; never paused agents):

- **A mention** of its handle, or of the team it came with (`@coding`), wakes it. The app's own
  lines (who joined, events) don't count as mentions.
- **Your answer** to its `@jean` message wakes it, also past the daily caps.
- **Your other messages in a thread wake one member**, the most relevant: one call of a small model
  picks it from all of them, if unclear the one you are replying to (also when the call fails).
  If the thread's only member already works there, it gets them without a call. When you name or
  answer someone, no one else is picked. `@lead` gets the message when no member fits (or the one
  that does is past its cap). A message that already went to a session (`@lead` before the go, the
  thread's own session) wakes no member.
- **Agents' messages, events and your messages in the channel itself** go through the same single
  call, which may pick several members, each only if it has real work (a *Done* that needs a review
  and a test); mostly none.
- **The call** (`haiku`, `claude -p`) reads the members' roles and instructions, their teams'
  playbooks and the last 12 messages, the new ones marked. It runs bare (`agent.Request.Ask`: no
  tools, MCP servers, `CLAUDE.md`, plugins or hooks), well under a cent. It used to load all of
  those, some 40k tokens, and in plan mode, where the CLI runs Sonnet in place of Haiku: $0.13 a call.
- Its own messages never reach it.

Woken, the member **works**, in one session per conversation: in a thread it last wrote in from
its session on the channel, that session goes on (and is told to answer in the thread); no second
one starts next to it. Otherwise its session on that channel or thread (trigger `agent:<id>`, titled
with its handle) gets `[where] You were woken: why. New since your last turn: …`; a first one
starts with the thread's brief and the earlier messages. Its system prompt says who it is (role,
instructions, playbook, skills) and how members behave: post only what is theirs, short, `@lead`
first, address findings with `@handle`. An agent that may not start work can't use
`create_task`, `start_workflow`, `start_session`, `create_channel`, `move_to_channel`: it says
what should start, and you or `@lead` start it (a workflow: only you). Members' turns don't change a thread's status.

- **`@lead` answers first:** when a member engages on your message in a channel while `@lead`
  works on it, the member's turn waits until `@lead`'s ends. If `@lead` handed the member work in
  a thread meanwhile, the turn names that thread, so the member doesn't do the same work twice.
- **An agent that writes `@lead`** in the channel or a thread wakes it with that message (starting
  one if there is none), and in a thread without a go tells it to give one if the work is agreed.
  `@lead`'s own messages don't.
- **Daily caps:** 30 full turns a day for a member (its `daily_turns`), 100 for a channel's
  members together; past them it is passed over (`capped`).
- **Every wake is logged** (`member_wakes`: reason `attention`, `mention`, `followed` or
  `capped`, engage, why, its share of the attention call's cost, the session): `GET /api/tasks/{id}/wakes`,
  MCP `list_wakes`. An agent's cost on the Agents page includes its attention calls.
- **Events** are lines in a thread with members, by *Channels*: `PR opened: <url>` when a session
  on the thread opens one, and `Workflow step "<name>": pass|fail. <summary>` when a step of its
  workflow ends.

- **The push check** (config `push_check`, flag `-push-check`; empty: off) is a command the app
  runs, with no model, after a push to the PR of a thread with members: when a session's turn on
  the thread ends, or a PR is recorded, and the PR's head (`gh pr view`) is one it has not checked.
  A template like a workflow command step's (`{{.Task.ID}}`, `{{.Fields.pull_request}}`), run with
  `sh -c` in the task's directory, at most 10 minutes. The thread gets `<command> on \`abc1234\`:
  passed`, or `failed (exit N)` with the end of its output, for the members' attention (e.g.
  `@dev`'s and the reviewers'). Set it to your checker, e.g. `verify check --pr
  {{.Fields.pull_request}} --task {{.Task.ID}} --format agent`.

Attention runs on the computer where the message was written; messages that arrive by sync
wake nobody.

### Soft limits

In a thread, when a member writes another's handle (a reviewer's finding to `@dev`) and the other
answers there, that is one **round** of the pair. A pair may go 3 rounds (the thread's own
`max_rounds`, else its channel's, else the reviewer's, else its team's). Then:

- **`@lead` is woken** with the last finding and fix and decides with `decide_limit`:
  **progress** (it converges: more rounds, by default as many again; the one waiting is woken),
  **loop** (the same thing back and forth: the pair is paused and you are asked, a hard
  notification), or **out of scope** (the rest is other work: a follow-up thread in the channel,
  building on this one, and the pair stops here). Until it decides, the pair waits.
- **The backstop** holds the thread at twice the pair's limit (6 rounds), or when the thread has
  cost its limit ($20, or the thread's / channel's `cost_limit`; sessions plus attention calls):
  agents' messages wake nobody there, and you are asked. Your own messages still reach the
  members.
- **The thread panel** shows the hold (*Let go*), the pairs' rounds and the decisions, with
  *More rounds*, *Pause* or *Let go* to override one. An override is logged next to the decision,
  and `@lead` is asked to propose an edit of its instructions that would have decided as you did
  (a proposal card you confirm, or not).

The numbers are per agent (`max_rounds`), team (`max_rounds`) and channel or thread
(`PUT /api/tasks/{id}/limits`, MCP `set_limits`).

## Archiving a channel

As in Slack: once a channel's work is done, archive it to cut the noise. *Archive* in its header
(confirmed), MCP `archive_channel`, or `POST /api/channels/{id}/archive`; a channel is a task, so
`archive_task` does the same.

- It **leaves the sidebar** (and the board) **with its threads**: each thread not yet archived is
  archived with it, at the same time, and their workflows here stop. *Archived channels…* at the
  bottom of the sidebar lists them (and `⌘K` marks them *archived*); one opens as before.
- **Nothing is lost**: messages, threads, members and sessions stay, and search finds them.
- **Read-only**: your messages to it or to its threads, replies in thread and reactions there are
  refused (400) until it is unarchived; the composer gives way to *Unarchive*. A session finishing
  its turn may still post (at the top: no new threads), but **no one is woken**: no `@lead`, no
  member attention, no thread events.
- A thread of an archived channel can't be unarchived alone (400), nor can a task move into it.
- Its **name is free** for a new channel; its Slack connections end (see above).
- **Unarchive** (the bar, MCP `unarchive_channel`, `POST /api/channels/{id}/unarchive`) brings it
  back with the threads archived with it; a thread archived on its own before stays archived.
  It is 409 while another open channel has its name.

Auto-archive of done tasks archives a done channel alone, not its threads.

## Workspaces

As in Slack, e.g. one for work and one for private projects. A workspace is a name on a project
(Settings → Projects, MCP `create_project`/`update_project` `workspace`; `Work` unless set), and a
channel is in its project's workspace. With more than one workspace the sidebar starts with a rail
of them, each tile marked bold (and with its notifying count) when its channels or threads have
something new; a click switches, remembered on this browser.

- The sidebar, `⌥↑`/`⌥↓`, *All unreads*, *Threads* and *Move to channel* show the workspace on view;
  `⌘K` lists the other workspaces' channels too, with the workspace's name, and opening one (or a
  link to it) switches to its workspace. `#inbox` (the board's tasks) is in every workspace.
- A new channel goes to the workspace's first project.
- The app's badge and notifications count every workspace. Agents are shared: you invite them per
  channel, as before.
- Upgrading put the projects *Private* and *Fina* in `Private`, every other in `Work`.

## What is what

- **Channel**: a task of kind `channel`. Its title is its name, its description its topic.
- **Thread**: a task whose `parent_id` is a channel. Any kind; it may be in another project
  than its channel. The channel shows it as a message `#<id> <title>` (its *root*, with
  `thread_task_id` set) and its replies are the task's activity thread. A thread made by a
  [reply in thread](#reply-in-thread) hangs on the message replied to instead: its root is that
  message, `anchored` (a column of `task_messages`, synced like the others). So does work taken up from your
  message (`create_task` with `reply_to`).
- **#inbox**: every task that has no channel and is not a channel (archived ones left out).
  It has no task of its own; each of its tasks shows as a thread.

## Rules

- **Names** are normalized: trimmed, lowercase, runs of spaces and `_` become `-`
  (`Budget Forecast` → `budget-forecast`). The result must be `a-z`/`0-9` words joined by
  single dashes, at most 80 characters, else 400. Diacritics are refused (`čokolada`).
- A name is **unique among open channels** (not done, not archived): a duplicate is 409, and
  so is reopening or unarchiving a channel whose name was taken meanwhile. When two computers
  make the same name apart, sync renames one `name-2`.
- **`parent_id`** must be an open channel (else 400). A channel can't have one, so there is no
  nesting. A channel with threads can't change kind. A thread keeps its channel when the
  channel is done or archived; deleting the channel puts its threads back in #inbox.
- **Moving** a task (to a channel, a new channel or back to #inbox) moves its root message; back
  in #inbox the root message goes. Deleting a thread deletes its root message. An **anchored**
  root (a reply thread's) is not the thread's to take: moving the thread to #inbox or another
  channel, or deleting it, leaves the message in its channel, unlinked (Edit shows again), and a
  new channel gets a root `#<id> <title>` of its own. A root's Edit is hidden while it has a thread.
- A channel has no workflow of its own: Ready runs the built-in Conversation.

## Read state and notifications

Each task has a read state (`channel_reads`, synced): `last_read_id` (the latest message read,
only goes up), `notify` and `followed`. Without a row: nothing read, `default`, not followed.
Every task that existed before the upgrade starts read.

Your messages (no session, no Slack author) are never new, and writing one in a task that is
not a channel **follows** it. Moving a task doesn't follow it.

A new message *shows* (counted in `unread`) or *notifies* (counted in `unread` and `hard`):

| Level | Channel's own messages | Thread's replies |
|---|---|---|
| `default` | all show; questions and `@jean` notify | all show; questions, `@jean` and (followed) every reply notify |
| `all` | all notify | all notify |
| `mentions` | only questions and `@jean`, which notify | only questions, `@jean` and (followed) every reply, which notify |
| `muted` | only questions and `@jean`, which notify | only questions and `@jean`, which notify |

A muted channel also stops followed replies of its threads from notifying (questions and
`@jean` still do). A channel's counts are its own messages only; replies count in their
threads (*Threads*). #inbox's counts are the sum of its tasks' as threads.

`@jean` is the word `@jean` in any case (`@Jean,` yes; `jean@x.com`, `@jeanne` no). A question
notifies while it is unread; Channels have none any more (see
[@jean](#jean-no-questions-in-channels)).

Message ids come from each computer's own id blocks, so with sync a message made on one
computer can have a lower id than one already read on another, and then counts as read.

## Search

One box searches task titles and descriptions, channels (name and topic), activity messages
(private channels, and company Slack messages that reached a task), session summaries and
memories, of every project, archived ones too. Words match words that start with them, in any
case and without accents (`cokolada` finds `čokolada`, `kol` finds `kolač`); every word must be
there. Filters, as in Slack, all of which must hold (repeating `in:` or `from:` means either):

| | |
|---|---|
| `"exact phrase"` | the words together, in that order |
| `-word`, `-"a phrase"` | not with it |
| `in:#channel`, `in:#inbox` | in that channel (its messages, its threads and their replies), or in #inbox |
| `from:me` | your messages |
| `from:agent` | sessions' messages, the workflow's, and session summaries |
| `from:@Name` | a company Slack author whose name starts with it (`from:@ana`, `from:"@Ana K"`) |
| `before:`, `after:`, `on:` | `YYYY-MM-DD`, `today` or `yesterday`; before and after leave the day out, as in Slack |
| `during:` | a month (`december`, `dec`, `prosinac`; the latest one not after today), `2026-11` or `2026` |
| `is:thread` | in a channel's thread (the thread task, its replies, its summaries) |
| `is:open`, `is:done` | its task is open (not done, not archived) or done |
| `has:pr` | its task has a pull request |
| `#123` | in task 123 |

A message counts by when it was written, a task by when it was made, a summary by when it was
written, a memory by its last change. Results come in groups: *Messages* (each with its channel and
thread), *Threads and tasks*, *Channels*, *Session summaries*, *Memories*; best match first, or the
latest first with `sort=recent` or when there are only filters. A snippet marks what matched.
Something the syntax doesn't take (`is:closed`, `before:soon`) is an error that says what it takes.

The index (`search_index`, an SQLite FTS5 table, `unicode61 remove_diacritics 2`) is this
computer's, built from the synced rows: the app builds it when it starts and it is missing, empty
or of an older definition, and triggers keep it current, for changes made here and for those that
come by sync.

## API

| Route | |
|---|---|
| `GET /api/search` | `?q=<query>&limit=<n a group, 50, max 200>&sort=relevance\|recent` → `{query, messages, tasks, channels, summaries, memories}`; a hit is `{type, id, task_id, title, kind, status, archived, channel_id, channel, thread_id, author, session_id, snippet, marks, created_at}`: `channel` its channel's name or `inbox` (`channel_id` null), `thread_id` the thread it opens (null: a channel's own message), `marks` the matched parts of `snippet` as `[start, end)` in UTF-16 units; a query the syntax doesn't take is 400. MCP: `search` |
| `GET /api/channels` | `{channels: [{id, name, topic, project_id, status, archived, notify, unread, hard, last_activity_at, slack}], inbox: {unread, hard}, projects, reminders, running}`; open channels by name, `?all=1` all; `slack` links a channel connected to company Slack (on this computer), else `""`; `running` is how many agent sessions run a turn now |
| `POST /api/channels` | `{name, topic?, project_id?}` (default project 1) → the channel task, 201 |
| `POST /api/channels/{id}/archive`, `/unarchive` | archive or unarchive the channel with its threads (see [Archiving a channel](#archiving-a-channel)) → the channel task; 400 for a task that isn't a channel, 409 unarchiving a taken name. MCP: `archive_channel`, `unarchive_channel` |
| `GET /api/channels/{id}/messages` | `?before=<msg id>&limit=<n>` (100, max 500) → `{last_read_id, messages}`, oldest first; a root message has `thread: {task_id, title, kind, status, reply_count, last_reply_at, unread, hard}`. `{id}` = `inbox` lists #inbox's tasks as root messages (`id` 0), by last activity |
| `GET /api/threads/{id}` | `{task: {id, title, kind, status, parent_id}, root, replies, notify, followed, last_read_id, working, go}`: `working` names whose turns run for it, `go` is null without one |
| `GET /api/threads` | followed threads with new replies or an open question, and threads not followed (not archived) whose new replies notify, latest first: `[{task_id, title, kind, status, parent_id, channel, open_question, last_reply_at, unread, hard}]` |
| `PATCH /api/task-messages/{id}` | `{body, session_id?}`: edits a message by its author only (the user's without `session_id`, else that session's), 403 otherwise; not Slack messages nor a thread's root (400); an edit does not reach Slack |
| `POST /api/task-messages/{id}/thread` | `{body, session_id?}`: a reply in thread to a channel's message; a message without a thread gets one (the message its anchored root, `body` its first message), else `body` goes to its thread → `{task_id, message}` (201; `message` as `POST /api/tasks/{id}/messages` returns it). 400: empty body, a message in a thread or in #inbox, a closed channel; 404: no such message. MCP: `reply_in_thread` |
| `POST /api/task-messages/{id}/reactions` | `{emoji}`: puts your emoji on the message or takes it off → `{message, retired?, restored?}`; your ✅ on a thread's message (or a channel message's thread) marks its task done and archives it (`retired`: its id), taking it off unarchives it (`restored`). 400: no emoji; 404: no such message. A message's `reactions` is `[{emoji, by: [names]}]`, `""` being you |
| `POST /api/task-messages/{id}/reminders` | `{remind_at}` (RFC 3339): remind you of the message then → the reminder, 201: `{id, message_id, remind_at, fired_at, done_at, created_at, task_id, title, body, author, session_id, session_title, channel_id, channel, thread_id}` (`channel` `inbox` with `channel_id` null; `thread_id` null: a channel's own message). 400: no time; 404: no such message. MCP: `set_reminder` |
| `GET /api/reminders` | the reminders not done, the fired first, then by `remind_at`; `GET /api/channels` carries them too (`reminders`). MCP: `list_reminders` |
| `PATCH /api/reminders/{id}` | `{remind_at}`: another time, or a snooze of a fired one (it fires again) → the reminder |
| `POST /api/reminders/{id}/done`, `DELETE /api/reminders/{id}` | done (it leaves the list), or cancelled; 204, 404 for none. MCP: `cancel_reminder` (delete) |
| `POST /api/tasks/{id}/read` | `{last_read_id?}` (default: the latest) → read state |
| `POST /api/channels/inbox/read`, `POST /api/channels/read-all` | 204 |
| `PUT /api/tasks/{id}/notify` | `{notify}` → read state |
| `PUT /api/tasks/{id}/follow` | `{followed}` → read state |
| `POST /api/tasks/{id}/channel` | `{channel_id}`, `{channel_id: null}` (#inbox) or `{new_channel: {name, topic?, project_id?}}` (default the task's project); `session_id?` → the task |

| `GET /api/agents`, `POST /api/agents`, `GET`/`PATCH`/`DELETE /api/agents/{id}` | agents (`PATCH` changes the fields given; `@lead` can't be deleted, 400); a taken handle is 409 |
| `GET /api/agent-templates` | `{agents, teams}`: the built-in templates |
| `GET /api/teams`, `POST /api/teams`, `PUT`/`DELETE /api/teams/{id}` | teams; `POST {handle, template: true}` makes a built-in team → `{team, created, missing_skills}` |
| `GET /api/tasks/{id}/members` | the members of a channel or thread: first the user, `{agent_id: 0, handle: "@jean", name: "Jean", user: true}`, then the agents: `[{channel_id, agent_id, handle, name, role, paused, team_id, team_handle, session_id, joined_at}]` |
| `POST /api/tasks/{id}/members`, `DELETE /api/tasks/{id}/members/{handle}` | `{handle, session_id?}` invite / kick an agent or a team → `{agents, team, posted}` |
| `GET /api/tasks/{id}/limits` | a channel's or thread's limits: `own` (`max_rounds`, `cost_limit`, `held`, `held_reason`), `max_rounds` and `cost_limit` in force, `cost`, `held`, `pairs` (with `reviewer`, `fixer`, `rounds`, `limit`, `backstop`, `paused`, `asked`), `decisions` (a channel's include its threads') |
| `PUT /api/tasks/{id}/limits` | `{max_rounds?, cost_limit?, held?}` (0: inherit; `held: false` lets a thread go) → the limits |
| `POST /api/tasks/{id}/limit-decisions` | @lead's decision on a thread's pair: `{reviewer, fixer, decision: progress\|loop\|out_of_scope, more_rounds?, reason, follow_up?, session_id?}` → the decision (201) |
| `POST /api/lead-decisions/{id}/override` | the user's override: `{decision, more_rounds?, reason?, follow_up?}`; on a hold only `progress` (let go) |
| `GET /api/tasks/{id}/wakes` | `?agent_id=` → the latest 100 wakes of the members of a channel (its threads' too) or thread, newest first |
| `POST /api/tasks/{id}/proposals` | `{session_id, agent_id?, agent, reason?, body?}` a card on the task's thread → the proposal (201); an edit's `agent` has only what changes |
| `GET /api/proposals/{id}`, `POST /api/proposals/{id}` | `{apply, agent?}` confirms (with your edits) or dismisses a pending proposal |

A message carrying a card has `proposal` (in a channel's messages and a thread).

Tasks carry `parent_id`; `POST /api/tasks` and `PATCH /api/tasks/{id}` take it (`null` clears)
and `session_id`, the session making it a thread, author of its root message. `POST /api/tasks`
also takes `reply_to`, your message at the top of a channel (`parent_id` may be left out): the task
becomes that message's thread. A thread it already has becomes the task while it is only talk (no
description, no go); 400 once it has work of its own, and for a message that isn't yours or is not
at the top of that channel.

MCP: `create_task` and `update_task` take `parent_id` and `session_id`, `create_task` also `reply_to`; `list_channels`,
`create_channel`, `get_channel_messages`, `get_thread`, `list_threads`, `mark_read`,
`set_notify`, `follow_thread`, `move_to_channel` map to the routes above; `edit_task_message`
edits a session's own message; `reply_in_thread` replies in thread to a channel's message; `list_agents`, `create_agent`, `update_agent`, `propose_agent`,
`list_teams`, `create_team`, `update_team`, `list_members`, `invite_member`, `kick_member`,
`list_wakes`, `get_limits`, `set_limits`, `decide_limit`, `override_decision` the agents' and
limits' routes.
