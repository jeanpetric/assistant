# assistant

A personal, local-first workflow board for an engineering manager who also writes code.
Tasks live in a list grouped by status, each going through its kind's workflow; each task can run
any number of Claude Code or Gemini CLI agent sessions, and the **whole** transcript of every
session is shown on the task page.

One Go binary, one SQLite file, no JavaScript build step.

## Features

### Board and tasks

- **Board**: the project's tasks grouped by **status** — *Needs you*, *For review*, *Running*,
  *Backlog* (in your own order, ↑ ↓, folded past 20 tasks) and *Done* (folded) — with what each
  allows: **Ready** in the backlog starts the task's workflow, **Approve** closes a task for review,
  *Open* a task that needs you. A row shows the workflow's phase (e.g. *Review 3/6*) and why it
  needs you. Clicking a task opens it in a dialog;
  its status, Ready, Approve and *Back to backlog* sit on top, *✓ Done* (`⌥D`) marks it done by
  hand. *Copy link* (`⌥C`) copies `http://…/#/task/<id>`.
- **Projects**: separate lists of tasks (e.g. private, one per area of work). Pick
  one at the top or with `⌥K`; the board and archive show only its tasks. Create, rename
  and reorder them in *Settings → Projects*, where each can also get a default working directory
  for its agents; a task moves to another project from its page.
- **Flexible tasks**: title, description, kind (task / coding / research / discussion / reminder
  out of the box — add and delete kinds in *Settings → Task kinds*), working directory, and **custom fields** (Productive task, pull request, Slack thread out of
  the box — add more in Settings). In the *New task* dialog `⌘↵` creates the task from any field.
- **Builds on**: a task can build on earlier tasks (search by words or `#id`). Its agents then get
  a summary of each source task's sessions after the task brief; *+ Follow-up task* creates one,
  and cards show `↳ #id`. Summaries are written by a fork of the session's agent in the
  background, or on request with *Summarize*.
- **Archive**: tasks done for a set time (a week by default, *Settings → Archive*, or off) are
  archived automatically; a task can also be archived by hand from its page. Archived tasks are
  listed under *Archive*; *Restore* puts one back with its status.
- **Due times & quick reminders**: any task can have a due time; when it's reached you get a
  notification. *⏰ Reminder* (`⌥R`) creates a reminder task in two keystrokes, with presets
  like *15 min* or *Tomorrow 9:00*.

### Agent sessions

- **Sessions per task**: start as many as you want, on autopilot (`bypassPermissions`) or a
  stricter mode, with a model of your choice. The agent gets the task brief — title,
  description, fields and links; linked Productive, Slack and other pages are read first.
  Reply to continue a session (`claude --resume`), stop it, resume one interrupted by a restart,
  or copy the resume command to continue in a terminal. Messages render as Markdown, tool calls
  fold into one collapsed group per run, and a *Working…* line shows the turn's elapsed time.
- **Sessions in tmux**: a Claude session on a task (not a bot's) runs the interactive `claude`
  in its own tmux session, `asst-t<task>-s<session>`, on the instance's own tmux server
  (`tmux -L asst-<hash of the database path>`, so another instance, such as a test copy on its
  own database, neither sees nor kills its sessions). The app pastes each message into it,
  reads the transcript from the JSONL claude writes (`~/.claude/projects/…`) and learns from
  claude's hooks (passed with `--settings`; they append to `~/.assistant/tmux/<name>.events`
  through `assistant hook`) when it is up, when a turn ends and when it waits for a permission
  (the session then *needs you*: approve it in the terminal). *Open in terminal* on the session
  head (API `POST /api/sessions/{id}/terminal`, MCP `open_terminal`) opens it in the `terminal`
  app, or copies `tmux -L asst-… attach -t …` when it can't. What you type there shows in the app as
  your message and the agent's turn. *Stop* interrupts the turn (Escape); restarting the app
  doesn't: the turn runs on and is read again on the next start. A claude idle for
  `idle_minutes` is stopped, the tmux session stays, and the next message or *Open in terminal*
  resumes it (`--resume`). Once the task is done or archived (or the session gone) its tmux
  sessions are killed. `AskUserQuestion` is off in tmux: the agent asks in its reply. claude's question whether to
  trust a new folder is answered yes (print mode skips it too): you chose the directory. Rate
  limits aren't in the transcript, so a tmux session shows none; sessions without a task,
  bots', Gemini's and the forks that write summaries and memories still run with `claude -p`,
  and so does everything with `"tmux": ""`.
- **Slack connections**: a task connects to Slack threads (the default: a thread's link, or a new
  thread the bot starts) or whole channels, as many as it needs, each with its own session (and
  tmux session). A thread's session gets that thread's messages only; a channel's gets all of
  them but the threads connected on their own, like a member of the team, and answers where it
  thinks it should. Both hand bigger work to sub-agents. The messages come to the task's thread
  too; a task done or archived loses its connections. UI: the task's *Slack* section; API
  `GET/POST /api/tasks/{id}/slack`, `DELETE /api/slack/{id}`; MCP `connect_slack`,
  `disconnect_slack`, `list_slack_connections`. Setup and details: [docs/slack.md](docs/slack.md).
- **Gemini sessions**: pick *Gemini CLI* as a session's agent to run it on `gemini` instead of
  `claude`; modes map to its approval modes (autopilot is `yolo`). Gemini cannot fork a
  conversation, so its sessions' summaries and memory updates are written from the transcript
  by `gemini` (flash); skill models apply to Claude sessions only. With `"agent": "gemini"` in
  the config, new sessions default to Gemini (bots always run on Claude).
- **Quick sessions** (`⌥P`): a new task in the current project, made ready at once: the prompt
  is the first message of its conversation; it starts in the background.
- **Agent status** on every card and task: running, ✋ *needs you* (the turn ended with a
  question, a permission denial or a plan to approve — also a notification), turn finished,
  done, failed or cancelled, until you've seen it.
- **Hand off** (API only, `POST /api/sessions/{id}/handoff`): when a session's context fills up, its agent writes a
  self-contained brief and a fresh session continues from it, with the same task, mode, model and directory.
- **Session head**: title, then status, cost, duration (how long the agent worked: its finished
  turns summed, waits for you left out) and date (and any badge that differs from the
  usual: agent, a mode other than bypassPermissions, model, trigger); its buttons sit on the
  right of the first line with the collapse toggle always last, so it never moves.
- **Usage limits**: Claude's 5-hour and weekly usage left is shown under a running session.
- **Sessions overview**: every session across all tasks with status and latest message.
- **Working directories**: list the directories agents may run in under *Settings → Working
  directories*; task and rule forms pick from that list (empty means the task's directory, else
  its project's, else the app default `workdir`).
- **Sessions outside a workflow** (by hand, an agent): a task in the backlog shows as
  *Running* while one works and stays in the backlog; a task for review or done is running during
  the turn, then for review again.

### Automation

- **Workflows** (*Settings → Workflows*): every task kind has one — its own, or the built-in
  *Conversation*. **Ready** starts it; its phases run in order, the steps of a phase side by side:
  a *conversation* (an agent session you talk with, turn by turn, optionally starting with a
  skill; it passes when you *Finish conversation* or the agent reports it done), a *skill*, a
  *command* (its exit code is the verdict) or a *gate* you approve. A failed step's fixer runs
  (one session for all the failed steps of the phase that share a fixer skill, with all their
  findings), then the phase again, up to its rounds. The workflow sets the task's status: *Running*, *Needs
  you* when it waits for you (a conversation's turn, a gate, a step that failed without a fix),
  *For review* once done; *Stop* or *Reject* put the task back in the backlog with the reason on
  its thread. The task's workflow panel shows next to each step's session how long it worked (⏱, its
  finished turns summed; fixers, commands and gates have none) and in its head the steps' sum.
  Transition rules and skill automations from before workflows are kept, switched off.
- **Skills**: prompt templates an agent applies, as a workflow's step or by hand with *Run
  skill…* (*Settings → Skills*). A skill can use its own model for its turn and keep the reply as
  an **artifact** shown on the task. Ships with a *Research summary* skill.
- **PR reviews**: a task with a `pull_request` field has *Novi review* and *Otvori review* in its
  details. *Novi review* starts a "PR review" session that fetches the PR with `gh`, ranks its
  files and annotates their lines in Croatian, and saves that (`save_review`); older reviews stay.
  The review page (`#/review/<id>`) shows the files in reading order (ranked open, the rest
  folded), a chip per file extension to hide its files, and a **?** on every diff line and file
  header: the question goes to that review's session with the PR, the place and the diff around
  it, and its short answer shows under the question, the full one a click away. Read only: nothing
  is posted to GitHub.
- **Session prompts** (*Settings → Session prompts*): templates added to the system prompt of
  every agent turn, so a session in another repo knows it runs for this app. Each goes to every
  project or only to the projects you tick; a session gets all of its project's, in order.
  Fields: `{{.Project.Name}}`, `{{.Project.ID}}`, `{{.Task.ID}}`, `{{.Task.Title}}`,
  `{{.Session.ID}}`, `{{.Session.Workdir}}`.
- **Bots** (*Bots* page, `#/bots`): a bot runs its prompt (a template) or a skill on a cron
  (`0 8 * * 1-5`) in a Claude session without a task, on the computer that made it, and ends the
  run with one `report_findings` call: new findings (`key`, `title`, `summary`, `link`) and the
  `resolved_keys` of its open findings. The agent only reports; the app acts: each finding with a
  key the bot never reported becomes a task of the bot's kind in its project (description: the
  summary and the link; field `bot`: the bot's name), made ready at once if the bot says so,
  else left in the backlog with a notification. A resolved key's task is done if nothing ran on
  it yet; otherwise its thread says the bot sees it resolved. A key once reported never comes
  back, so a closed task stays closed. The run's session may use no other tool of the app, and
  no Bash, Write, Edit or NotebookEdit (`--disallowedTools`: a shell could reach the app's API on
  localhost); other MCP servers (Slack, …) stay available. A bot's *allowed tools* lift those
  denials one by one: a tool's name (`mcp__assistant__get_board`) or a rule
  (`Bash(gh pr view:*)` lifts Bash's for that command only). With any set, its runs use permission
  mode `dontAsk`: read-only tools, the allowed ones and `report_findings`, nothing else, so list
  every MCP tool it needs (Slack's too). A bot with *close tasks* may also report `done_tasks`
  (`task_id`, `reason`): once the run succeeds, the app marks each done, as you would by hand
  (a workflow under way stops), and its thread gets the reason; done, archived and unknown tasks
  are left alone. E.g. a daily bot that closes tasks whose PR was merged: allowed tools
  `mcp__assistant__get_board` and `Bash(gh pr view:*)`, close tasks on. Prompt fields:
  `{{.Bot.Name}}`, `{{.Now}}`, `{{.LastRunAt}}` (when the last successful run started, empty
  before the first), `{{.OpenFindings}}`; the app adds the run's session id, the open findings
  and how to report anyway. A run fails on a session error, its timeout (default 30 min) or
  without `report_findings`: a notification, and the bot shows the error until a run succeeds.
  A run with nothing new is silent. While a run is under way the cron skips; *Run now* works on
  a disabled bot too, but only on the computer that made it. The page lists each bot's runs: time, duration, cost, new and resolved
  findings, tasks marked done, error and session. Recurring schedules on tasks are gone: they are kept, switched off.
- **Notifications** for reminders, due tasks, agents and workflows that need you — also
  as desktop notifications while the board is open in a browser tab. Clicking one opens the
  task or session.

### Memory

Lasting knowledge on a topic, kept across tasks and projects, one Markdown document each, under
*Memory* (`⌥O`), most recently used first and searchable by words. While you type a new task the
*New task* dialog suggests memories on its topic; one click links them (a follow-up also gets
those of the task it builds on). *+ Task on this topic* on a memory starts a linked task, and
*+ New memory* on a task creates one, optionally written from its sessions so far. Agents of
linked tasks read them with the task context, and after every successful turn a fork of the
agent rewrites each one with what the session found out — or leaves it as it is. Every change is
a revision with a diff you can restore; only a failed update notifies. Edit a
memory by hand, update it from a session with *Update memory*, or from any Claude Code session
via the MCP tools `search_memories` and `remember`.

### Keyboard shortcuts

With ⌥ (Option/Alt), working in text fields too: `⌥T` new task, `⌥R` reminder, `⌥P` session,
`⌥C` copy task link, `⌥M` notifications, `⌥K` project picker, `⌥[` / `⌥]` previous / next
project, and `⌥B` `⌥G` `⌥O` `⌥A` `⌥,` to jump to Board, Sessions, Memory, Archive or
Settings. They go by the physical key, so ⌥ never types a special character for them. Outside
text fields `/` focuses the page's filter and `?` lists the shortcuts; `Esc` leaves a text field or
closes a dialog. On the board, typing a task's title or `#id` outside a text field filters the
list to the matches (each status with one open, an exact id chosen first); `↑`/`↓` choose,
`Enter` opens the chosen task and `Esc` clears the filter. Each shortcut shows as a greyed key next to its button or link.

## Run

```sh
make start    # build and run in the background: http://127.0.0.1:6767, log in ~/.assistant/assistant.log
make stop
make restart  # rebuild and restart, keeps all data
make reset    # DELETES all data (asks first; backup in ~/.assistant/backups/), start fresh
make run      # run in the foreground instead
```

Settings live in `~/.assistant/config.json` (created with defaults on first run):

```json
{
  "port": 6767,
  "db": "~/.assistant/assistant.db",
  "claude": "claude",
  "claude_args": "",
  "gemini": "gemini",
  "gemini_args": "",
  "workdir": "$HOME",
  "agent": "claude",
  "mode": "bypassPermissions",
  "sync_listen": "",
  "sync_server": "",
  "sync_key": "~/.assistant/sync_ed25519",
  "slack_token_file": "~/.assistant/slack_token",
  "tmux": "tmux",
  "idle_minutes": 30,
  "terminal": "Terminal"
}
```

Every key also has a flag that overrides the file for one run: `-port`, `-db`, `-claude`,
`-claude-args`, `-gemini`, `-gemini-args`, `-workdir`, `-agent`, `-mode`, `-sync-listen`, `-sync-server`, `-sync-key`, `-slack-token-file`,
`-tmux`, `-idle-minutes`, `-terminal`, plus `-config` to point at another file. Avoid ports
6665–6669: browsers refuse them.

Agents run with your user's permissions. The server only binds to 127.0.0.1 and rejects
non-JSON writes, foreign `Origin`s and foreign `Host` headers so that web pages can't drive it.

`tmux` is the tmux binary Claude sessions on tasks run in (see *Sessions in tmux*); `""`
runs them with `claude -p` as before, as does a tmux not found. `idle_minutes` stops a tmux
session's idle claude (0: never). `terminal` is the app *Open in terminal* uses: `Terminal`,
`iTerm` or `Ghostty`.

`sync_listen` (e.g. `127.0.0.1:6768`) makes this node the sync hub: a second listener serves
only `/sync/*` (push, pull, lease, snapshot, hello), and only to requests signed by a key in
`sync_keys`. The UI, API and MCP stay on the loopback port above. Empty (the default): no hub.

`sync_server` (e.g. `https://assistant.example.com`, no path) keeps this node in sync with the
hub there, signing with the Ed25519 key at `sync_key` (created on first start; its public half
is logged). Local changes are pushed about 2 s after the last one, the hub's are pulled as
they come (long-poll), and id blocks are leased before they run out. Offline, the app works as
usual and changes wait in the outbox; retries back off up to a minute. A node is either the
hub or syncs with one, not both. Empty (the default): no sync.

Setting sync up, with the app running or not (restart it afterwards, `make restart`):

```sh
# each node: make its key, set sync_server, print the public key
assistant sync init --server https://assistant.example.com
# the hub: accept that key as the next node (2, 3, ...); revoke NAME and keys too
assistant sync authorize <pubkey> --name laptop
# the first node, with your data: backs the database up (as make backup), sends all of it to the blank hub
assistant sync seed
# every other node, with an empty database: fills it from the hub's snapshot, refuses one with data
assistant sync join
```

A seed cut short goes on where it stopped when run again. Until a node is seeded or joined, a
set `sync_server` syncs nothing (the log says so).

## MCP server

The app is also an MCP server, so any Claude Code session (including the agents it starts)
can read and change the board: `http://127.0.0.1:6767/mcp` (Streamable HTTP). Register it once
for all your sessions:

```sh
claude mcp add --scope user --transport http assistant http://127.0.0.1:6767/mcp
```

Tools cover the whole app:

- **Tasks**: `get_board`, `get_task`, `search_tasks`, `create_task` (`ready: true` starts its
  workflow), `update_task`, `move_task` (backlog order), `archive_task`, `unarchive_task`,
  `list_archived_tasks`, `delete_task`, `list_kinds`, `add_kind`, `delete_kind`
- **Workflows**: `list_workflows`, `get_workflow`, `start_workflow` (Ready), `stop_workflow`,
  `report_step`; Approve, Finish conversation and setting a status by hand are the user's alone
- **Bots**: `list_bots`, `create_bot`, `update_bot`, `delete_bot`, `run_bot`, and
  `report_findings` (a bot run's session; the only tool it may use unless its allowed tools say
  otherwise)
- **Projects**: `create_project`, `update_project`, `delete_project`
- **Sessions**: `start_session`, `list_sessions`, `get_session`, `send_message`,
  `summarize_session`, `dismiss_needs_input`
- **Skills**: `list_skills`, `create_skill`, `update_skill`, `delete_skill`, `run_skill`
- **PR reviews**: `generate_review`, `save_review`, `get_review`, `ask_review`
- **Session prompts**: `list_session_prompts`, `create_session_prompt`, `update_session_prompt`,
  `delete_session_prompt`
- **Memory**: `list_memories`, `search_memories`, `get_memory`, `create_memory`,
  `update_memory`, `delete_memory`, `remember`, `update_memories_from_session`

Each one goes through the JSON API, so validation and workflows work as in the UI. The
app must be running (`make start`).

## Prompt templates

Skills use Go `text/template`:

- `{{.Context}}` — the task brief: title, description, fields and links, plus what the tasks it
  builds on found out and its linked memories
- `{{.Task.Title}}`, `{{.Task.Description}}`, `{{.Task.ID}}`
- `{{.Fields.pull_request}}`, `{{.Fields.productive}}`, … (any custom field key)

Example skill prompt: `/p-dev:review {{.Fields.pull_request}}`

## Development

```sh
make test   # gofmt + vet + race tests; CI runs the same on every push
```

`main` is merged into only when the suite is green. See `CLAUDE.md` for layout and conventions.
