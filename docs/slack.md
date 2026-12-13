# Slack: tasks connected to channels and threads

A task in the assistant can have any number of **Slack connections**, each with its own session
(and so its own tmux session, which *Open in terminal* shows):

- **thread** (the default): one thread of a channel. Its session gets every message of that
  thread, mentioning the bot or not, and nothing else of the channel; what it posts on the
  task's thread goes to that thread. Connect it with a link to any message of the thread, or
  with none: the bot starts a new thread in the channel (with the task's number and title, or
  a text you give) and the connection takes its replies. Connected to an existing thread, the
  session's first prompt carries the thread so far as context.
- **channel**: the whole channel. Its session gets every message, top-level and in threads,
  like a member of the team, and decides itself whether and where to answer (a turn may end
  without a post). Threads that have a connection of their own are not its.

The channel is polled once for all its connections, of any tasks:

- a message in a thread with its own connection goes to that connection only;
- any other goes to the channel's connection, if there is one; else it is not taken in;
- every message taken in lands on the connection's task's activity thread too, under its author
  ("Ana (Slack)").

A channel has one connection to the whole of it and one to each thread at most. A session is one
connection's. When a task is **done or archived**, its connections end at the next poll (its
sessions stay, and their tmux sessions end as every done task's do); reopened, connect again.

What goes to Slack from the task's thread:

- a connection's session's messages go to its connection: a thread's to its thread, a
  channel's to the thread of the latest Slack message it was given, else the top; `reply_to`
  (a Slack message's task message) or `top_level` choose otherwise, within its own connection;
- anyone else's (yours from the assistant marked "_(iz assistenta)_", a question with "❓") go
  only if the task has a single connection, or with `reply_to`, to the connection that message
  came from. With several connections and neither, the message stays on the task's thread.

Both kinds of session answer short things themselves (a question, a status, what a sub-task
found) and hand anything bigger (code, research, a review) to a **sub-agent**: a session on a
sub-task that reports back to them with `report_to`, which is its own tmux session to open.
So the long-lived session's context fills slowly.

```
Slack channel ──poll every ~5 s──▶ routing ──▶ thread connection ──▶ its session
                                       │                         (task A)
                                       └────▶ channel connection ──▶ its session
     ▲                                                            (task B) │ create_task +
     │                                                                     ▼ start_session(report_to)
     └──chat.postMessage◀── post_task_message ◀── "Session #N … finished/failed/asks"
                                                   from the sub-agent's session
```

There is no public endpoint, Socket Mode or websocket: the app polls the Slack Web API with a
bot token. The Slack tables are local (not synced): a channel is read by the computer it is
connected on, and a hub never polls.

## 1. The Slack app

Once per workspace.

1. <https://api.slack.com/apps> → **Create New App** → **From an app manifest**, pick the
   workspace and paste `deploy/slack-manifest.yml`. It asks only for these bot scopes:

   | Scope | For |
   |---|---|
   | `channels:history`, `groups:history` | reading messages and thread replies of public / private channels |
   | `channels:read`, `groups:read` | the channel's name and whether the bot is in it (`conversations.info`) |
   | `users:read` | authors' names |
   | `chat:write` | posting the task's thread to the channel |
   | `reactions:write` | :eyes: on the messages a session was given |

   Nothing else (no files, events or Socket Mode). An app installed before `reactions:write`
   was added needs it added under *OAuth & Permissions* (or the manifest pasted again) and
   **Reinstall to Workspace**; the token stays the same. Until then messages still go to the
   sessions, only without the reaction (the failure is logged).
2. **Install to Workspace**, then copy the **Bot User OAuth Token** (`xoxb-…`) from
   *OAuth & Permissions*.
3. In each channel you will connect, invite the bot: `/invite @JeanBot`.

## 2. The token

```sh
printf '%s' 'xoxb-…' > ~/.assistant/slack_token
chmod 600 ~/.assistant/slack_token
```

That is the default path; another goes in `slack_token_file` in `~/.assistant/config.json` or
`-slack-token-file`. A missing or empty file leaves Slack off: connecting answers
"Slack is off: no bot token". The token is read at start, so restart the app after changing
it. Never commit or log it.

## 3. Connecting and disconnecting

**UI:** open the task → *Slack*: the list of its connections (the channel or 🧵 thread as a link,
its scope, sync status, its session, **Open in terminal**, **Disconnect**) and below it the form:
pick *One thread* (default) or *Whole channel*, paste the channel's id (`C…`) or link
(`https://….slack.com/archives/C…`), for a thread its link (*Copy link* on any of its messages;
empty: the bot starts one), and the session: a new one (default, "Slack #channel" or
"Slack #channel 🧵") or one of the task's here not connected yet → **Connect**. Either session
is told it is connected. The card shows a badge per connection, red while it fails.

**API / MCP:**

```sh
curl -X POST localhost:6767/api/tasks/42/slack -H 'Content-Type: application/json' \
     -d '{"channel": "C0CDK1XJUL9", "scope": "channel"}'
curl -X POST localhost:6767/api/tasks/42/slack -H 'Content-Type: application/json' \
     -d '{"thread": "https://acme.slack.com/archives/C0CDK1XJUL9/p1793351453000100"}'
curl -X POST localhost:6767/api/tasks/42/slack -H 'Content-Type: application/json' \
     -d '{"channel": "C0CDK1XJUL9", "text": "Questions about the release here", "session_id": 7}'
curl localhost:6767/api/tasks/42/slack
curl -X DELETE localhost:6767/api/slack/3
```

`POST` takes `channel`, `scope` (`thread` default, or `channel`), `thread` (a link or ts; may
replace `channel`), `text` (a new thread's first message) and `session_id`, and answers
`{connection, slack}`; `GET` answers `{slack}`, `DELETE` `{task_id, slack}`: the task's
connections left. MCP: `connect_slack {task_id, channel?, scope?, thread?, text?, session_id?}`,
`disconnect_slack {connection_id}`, `list_slack_connections {task_id}`. A task's JSON has
`slack: [{id, channel_id, channel_name, scope, thread_ts, session_id, url, last_sync_at, error}]`.

- Only messages after connecting come in; the channel's history stays out (a thread's earlier
  messages go to its session as context, not to the task's thread).
- Refused: a channel or thread connected already, to another task or this one (409, but the same
  task connecting it again only changes its session), a session another connection has (409), a
  channel the bot can't see or is not in (400), a thread link of another channel, a scope other
  than `thread` or `channel` (400), a session of another task (400) or another computer (409).
- **Disconnecting** stops polling and posting for it. Its session and the task's thread stay; a
  thread disconnected is the channel connection's again, if there is one. A channel's messages
  seen are forgotten once it has no connection left; reconnecting later takes in only what comes
  after.
- Connections made before connections had a scope are channel connections, with the same session.

## 4. The sessions

A connection's session gets, on each turn, after the usual activity-thread note, its note
(`SlackThreadNote` or `SlackChannelNote` in `internal/app/slack_sync.go`):

- messages starting with `[Slack #channel]` come from people, a line each:
  `Name — task_message N, ts T, thread R: text`; a poll's new messages come as one message,
  queued while the session works;
- a thread's session sees only its thread and posts only replies there; a channel's session
  sees everything, answers when asked (mentioned, or a question it can help with) or when it has
  something the conversation needs, otherwise ends its turn without posting, and replies in the
  thread of the message it answers (`reply_to`), at the top (`top_level`) only when that fits;
- both answer short things themselves and hand bigger work to a sub-task (`create_task`, same
  project, `context_from` the task) with a session reporting to them (`start_session` with
  `report_to`), post that the work started, and pass on what comes back ("Session #N …
  finished:" / "failed:" / "asks:") in the request's thread; a follow-up goes to the same
  sub-task;
- a message that asks nothing of them gets no reply; they post no summaries, since all they post
  reaches Slack.

The bot's :eyes: marks what a session was given: every message of a connected thread, and of the
channel's only those mentioning the bot (its session sees all of them anyway).

## 5. While the app is off

Nothing is lost. A channel connection's cursor and each followed thread's last reply are in the
database; on the next start the first poll takes in everything since (all top-level messages
after the cursor, page by page, and new replies of the threads it follows) and hands each
connection's to its session as one message. A session that was running when the app stopped
is picked up again (see the tmux sessions); otherwise the next message resumes it.

If a connection's session can't take them (deleted, another computer's, or none), the messages
wait on the task's thread, the connection's status shows why and the first such poll notifies
you; connect again with a session to go on. A failed post stays on the thread, shows in the
status and notifies once; it is not retried.

## 6. Limits

- **Latency:** polling every ~5 s, plus the session's turn. A channel connection takes in
  replies to a thread once its root is known (posted after connecting) or in view.
- **Rate limits:** a poll is one `conversations.history` per channel, however many connections
  it has, plus `conversations.replies` only for threads with new replies, at most 10 a poll (the
  rest wait for the next). A connected thread whose root is older than the channel's latest 100
  messages can't be seen changing: it is read every 30 s. On a 429 the client waits
  `Retry-After` and retries once; still limited, the poll fails and shows in the status.
- **Cost:** a channel connection's session takes a turn for each poll that brings messages,
  however chatty the channel; connect a thread where that is enough.
- The bot's own messages and system messages (joins, topic …) are skipped; `<@U…>` becomes
  `@Name`. Files, reactions and edits are not taken in.
- :eyes: shows what a session picked up (see above); a message that waits on the task's thread
  (no session) gets none. The reaction stays: the answer in the thread shows the rest.
- A message over 12,000 characters goes out in parts, the rest in the first one's thread.
- No allowlist: anyone in the channel can give a connection's session work, which runs with
  the app's permission mode. Connect only channels whose members you trust.

## 7. Manual check

On a test instance, never your own: a worktree build on another port, with its own config
(no sync), an empty DB and a workdir in `/tmp`, the real token file.

```sh
mkdir -p /tmp/slack-e2e/work
echo '{"workdir": "/tmp/slack-e2e/work"}' > /tmp/slack-e2e/config.json
go build -o /tmp/slack-e2e/assistant ./cmd/assistant
/tmp/slack-e2e/assistant -config /tmp/slack-e2e/config.json -db /tmp/slack-e2e/test.db -port 6799
```

1. [ ] Create a test task; connect it to the test channel as *Whole channel* without a session:
       a session "Slack #…" starts, told it is connected, and the list shows `#channel`
       (channel), "Synced …".
2. [ ] Write a message without mentioning the bot: it shows on the task's thread, no :eyes:,
       the session gets it and (chatter) posts nothing. Write a request mentioning the bot:
       :eyes:, the session answers in its thread, or for bigger work creates a sub-task with a
       session reporting to it and says in the thread that work started.
3. [ ] The sub-session finishes: the result is posted in the same thread. A follow-up there
       goes to the same sub-task, not a new one.
4. [ ] Connect a *One thread* with a thread's link: a session "Slack #… 🧵" starts with the
       thread so far. Replies there go to it (with :eyes:), and no longer to the channel's
       session; its answers go to that thread.
5. [ ] Connect a *One thread* without a link: the bot posts "🧵 Task #N: …" in the channel and
       replies to it go to the new session.
6. [ ] With both connected, a message from the assistant UI on the task's thread stays there;
       one replying to a Slack message goes to that message's thread, marked.
7. [ ] *Open in terminal* on a connection opens its session's tmux session.
8. [ ] Disconnect the thread: its replies go to the channel's session again. Mark the task done:
       the next poll ends its connections, nothing more comes in or goes out.
