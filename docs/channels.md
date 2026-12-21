# Channels

A Slack-like layer over tasks (plan: [channels-plan.md](channels-plan.md)). Phase 1 is the
model and the API; there is no Channels view in the UI yet.

## What is what

- **Channel**: a task of kind `channel`. Its title is its name, its description its topic.
- **Thread**: a task whose `parent_id` is a channel. Any kind; it may be in another project
  than its channel. The channel shows it as a message `#<id> <title>` (its *root*, with
  `thread_task_id` set) and its replies are the task's activity thread.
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
  in #inbox the root message goes. Deleting a thread deletes its root message.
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
| `muted` | only questions and `@jean`, which notify | only questions, which notify |

A muted channel also stops followed replies of its threads from notifying (questions and
`@jean` still do). A channel's counts are its own messages only; replies count in their
threads (*Threads*). #inbox's counts are the sum of its tasks' as threads.

`@jean` is the word `@jean` in any case (`@Jean,` yes; `jean@x.com`, `@jeanne` no). A question
notifies while it is unread.

Message ids come from each computer's own id blocks, so with sync a message made on one
computer can have a lower id than one already read on another, and then counts as read.

## API

| Route | |
|---|---|
| `GET /api/channels` | `{channels: [{id, name, topic, project_id, status, archived, notify, unread, hard, last_activity_at}], inbox: {unread, hard}}`; open channels by name, `?all=1` all |
| `POST /api/channels` | `{name, topic?, project_id?}` (default project 1) → the channel task, 201 |
| `GET /api/channels/{id}/messages` | `?before=<msg id>&limit=<n>` (100, max 500) → `{last_read_id, messages}`, oldest first; a root message has `thread: {task_id, title, kind, status, reply_count, last_reply_at, unread, hard}`. `{id}` = `inbox` lists #inbox's tasks as root messages (`id` 0), by last activity |
| `GET /api/threads/{id}` | `{task: {id, title, kind, status, parent_id}, root, replies, notify, followed, last_read_id}` |
| `GET /api/threads` | followed threads with new replies or an open question, latest first: `[{task_id, title, kind, status, parent_id, channel, open_question, last_reply_at, unread, hard}]` |
| `POST /api/tasks/{id}/read` | `{last_read_id?}` (default: the latest) → read state |
| `POST /api/channels/inbox/read`, `POST /api/channels/read-all` | 204 |
| `PUT /api/tasks/{id}/notify` | `{notify}` → read state |
| `PUT /api/tasks/{id}/follow` | `{followed}` → read state |
| `POST /api/tasks/{id}/channel` | `{channel_id}`, `{channel_id: null}` (#inbox) or `{new_channel: {name, topic?, project_id?}}` (default the task's project); `session_id?` → the task |

Tasks carry `parent_id`; `POST /api/tasks` and `PATCH /api/tasks/{id}` take it (`null` clears)
and `session_id`, the session making it a thread, author of its root message.

MCP: `create_task` and `update_task` take `parent_id` and `session_id`; `list_channels`,
`create_channel`, `get_channel_messages`, `get_thread`, `list_threads`, `mark_read`,
`set_notify`, `follow_thread`, `move_to_channel` map to the routes above.
