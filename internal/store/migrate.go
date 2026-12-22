package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
)

// migrations are applied in order; PRAGMA user_version tracks progress.
// Append new entries, never edit applied ones.
var migrations = []string{
	`
CREATE TABLE lanes (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '',
	position INTEGER NOT NULL
);
CREATE TABLE tasks (
	id INTEGER PRIMARY KEY,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT 'task',
	lane_id INTEGER NOT NULL REFERENCES lanes(id),
	position INTEGER NOT NULL,
	workdir TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX tasks_lane ON tasks(lane_id, position);
CREATE TABLE field_defs (
	key TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'text',
	position INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE task_fields (
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	key TEXT NOT NULL REFERENCES field_defs(key) ON DELETE CASCADE,
	value TEXT NOT NULL,
	PRIMARY KEY (task_id, key)
);
CREATE TABLE sessions (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	title TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	mode TEXT NOT NULL,
	workdir TEXT NOT NULL DEFAULT '',
	trigger TEXT NOT NULL DEFAULT 'manual',
	claude_session_id TEXT NOT NULL DEFAULT '',
	cost_usd REAL NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX sessions_task ON sessions(task_id);
CREATE TABLE messages (
	id INTEGER PRIMARY KEY,
	session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	kind TEXT NOT NULL,
	content TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX messages_session ON messages(session_id, id);
CREATE TABLE transition_rules (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	from_lane_id INTEGER REFERENCES lanes(id) ON DELETE CASCADE,
	to_lane_id INTEGER NOT NULL REFERENCES lanes(id) ON DELETE CASCADE,
	prompt TEXT NOT NULL,
	mode TEXT NOT NULL DEFAULT '',
	workdir TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE schedules (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	cron TEXT NOT NULL,
	action TEXT NOT NULL,
	prompt TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	next_run_at INTEGER,
	last_run_at INTEGER
);
CREATE TABLE notifications (
	id INTEGER PRIMARY KEY,
	task_id INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
	message TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	read_at INTEGER
);
INSERT INTO lanes (name, position) VALUES ('Backlog', 0), ('Todo', 1), ('In progress', 2), ('Review', 3), ('Done', 4);
INSERT INTO field_defs (key, label, type, position) VALUES
	('productive', 'Productive task', 'url', 0),
	('pull_request', 'Pull request', 'url', 1),
	('slack', 'Slack thread', 'url', 2);
`,
	`
ALTER TABLE tasks ADD COLUMN due_at INTEGER;
ALTER TABLE tasks ADD COLUMN reminded_at INTEGER;
CREATE INDEX tasks_due ON tasks(due_at) WHERE reminded_at IS NULL;
`,
	// Sessions without a task (task_id NULL) and a per-session model.
	// SQLite can't drop NOT NULL in place, so the table is rebuilt.
	`
CREATE TABLE sessions_new (
	id INTEGER PRIMARY KEY,
	task_id INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
	title TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	mode TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	workdir TEXT NOT NULL DEFAULT '',
	trigger TEXT NOT NULL DEFAULT 'manual',
	claude_session_id TEXT NOT NULL DEFAULT '',
	cost_usd REAL NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
INSERT INTO sessions_new (id, task_id, title, status, mode, workdir, trigger, claude_session_id, cost_usd, error, created_at, updated_at)
	SELECT id, task_id, title, status, mode, workdir, trigger, claude_session_id, cost_usd, error, created_at, updated_at FROM sessions;
DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;
CREATE INDEX sessions_task ON sessions(task_id);
`,
	// The lane a task moves to when an agent turn finishes successfully:
	// set per session, with defaults carried by rules and schedules.
	`
ALTER TABLE sessions ADD COLUMN done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
ALTER TABLE transition_rules ADD COLUMN done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
ALTER TABLE schedules ADD COLUMN done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
`,
	// Archive: archived tasks leave the board but keep their lane. lane_changed_at
	// tells how long a task has sat in its lane (best guess for existing rows:
	// their last update). App settings live in a single row; auto-archive
	// starts on for a lane named Done, after a week.
	`
ALTER TABLE tasks ADD COLUMN archived_at INTEGER;
ALTER TABLE tasks ADD COLUMN lane_changed_at INTEGER NOT NULL DEFAULT 0;
UPDATE tasks SET lane_changed_at = updated_at;
CREATE TABLE settings (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	archive_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL,
	archive_after_minutes INTEGER NOT NULL DEFAULT 0
);
INSERT INTO settings (id, archive_lane_id, archive_after_minutes)
	VALUES (1, (SELECT id FROM lanes WHERE lower(name) = 'done' ORDER BY position, id LIMIT 1), 10080);
`,
	// Unused: usage limits are live, kept in memory only. Databases that went
	// through an earlier build have a rate_limits table at this version instead.
	`
ALTER TABLE sessions ADD COLUMN limit_5h_used REAL;
ALTER TABLE sessions ADD COLUMN limit_5h_resets_at INTEGER;
ALTER TABLE sessions ADD COLUMN limit_7d_used REAL;
ALTER TABLE sessions ADD COLUMN limit_7d_resets_at INTEGER;
`,
	// Working directories offered when starting agents, a JSON array of paths.
	// Starts with every directory already used, most recent first.
	`
ALTER TABLE settings ADD COLUMN workdirs TEXT NOT NULL DEFAULT '[]';
UPDATE settings SET workdirs = (SELECT json_group_array(workdir) FROM (
	SELECT workdir FROM (
		SELECT workdir, updated_at FROM sessions
		UNION ALL SELECT workdir, updated_at FROM tasks
		UNION ALL SELECT workdir, 0 FROM transition_rules
	) WHERE workdir != '' GROUP BY workdir ORDER BY MAX(updated_at) DESC, workdir
));
`,
	// Projects: every task belongs to one; all boards share the lanes. Existing
	// tasks go to an Assistant project. Positions now count within a project's lane.
	// (Adding a REFERENCES column with a non-NULL default needs foreign keys off,
	// which they are while migrating.)
	`
CREATE TABLE projects (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '',
	position INTEGER NOT NULL
);
INSERT INTO projects (id, name, position) VALUES (1, 'Assistant', 0);
ALTER TABLE tasks ADD COLUMN project_id INTEGER NOT NULL DEFAULT 1 REFERENCES projects(id);
CREATE INDEX tasks_project ON tasks(project_id, lane_id, position);
`,
	// A session handed off to a fresh one points back at it.
	`
ALTER TABLE sessions ADD COLUMN parent_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL;
CREATE INDEX sessions_parent ON sessions(parent_id);
`,
	// A project's default working directory for agents on its tasks.
	`
ALTER TABLE projects ADD COLUMN workdir TEXT NOT NULL DEFAULT '';
`,
	// A task can build on earlier tasks: their agents' results go into the
	// context of its agents.
	`
CREATE TABLE task_context (
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	source_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	PRIMARY KEY (task_id, source_id),
	CHECK (task_id != source_id)
);
CREATE INDEX task_context_source ON task_context(source_id);
`,
	// Skills: instructions an agent applies to the work of its session, run
	// after a successful turn when one of the skill's automations matches the
	// task. A skill's reply can be kept as an artifact on the task. Starts with
	// an example research summary whose automation is off.
	`
CREATE TABLE skills (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL,
	artifact INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE skill_automations (
	id INTEGER PRIMARY KEY,
	skill_id INTEGER NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
	kind TEXT NOT NULL DEFAULT '',
	project_id INTEGER REFERENCES projects(id) ON DELETE CASCADE,
	lane_id INTEGER REFERENCES lanes(id) ON DELETE CASCADE,
	enabled INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX skill_automations_skill ON skill_automations(skill_id);
CREATE TABLE artifacts (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	skill TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX artifacts_task ON artifacts(task_id, id);
INSERT INTO skills (id, name, description, body, artifact, created_at, updated_at) VALUES (1, 'Research summary',
	'Sums up a research session as a short report',
	'Write a summary of the research done in this session, for someone who did not follow it.

Use this format:

# {{.Task.Title}}

## TL;DR
The answer in two or three sentences.

## Findings
- One bullet per finding, each with its source (link, file or command).

## Open questions

## Recommended next steps', 1, strftime('%s', 'now') * 1000, strftime('%s', 'now') * 1000);
INSERT INTO skill_automations (skill_id, kind, enabled) VALUES (1, 'research', 0);
`,
	// A session's summary, written for the agents of tasks that build on its
	// task. summary_upto is the last message it covers: newer messages make it stale.
	`
ALTER TABLE sessions ADD COLUMN summary TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN summary_upto INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN summary_at INTEGER;
`,
	// The model a skill's turn runs with; empty keeps the session's.
	`
ALTER TABLE skills ADD COLUMN model TEXT NOT NULL DEFAULT '';
`,
	// Memories: knowledge kept across tasks, a Markdown document each. Tasks
	// link to them; their agents read them and update them after each turn.
	// Every change is a revision; memories.revision is the latest one's id.
	// A memory with a project_id is linked to that project's new tasks.
	`
CREATE TABLE memories (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 0,
	project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE memory_revisions (
	id INTEGER PRIMARY KEY,
	memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
	body TEXT NOT NULL,
	source TEXT NOT NULL,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	task_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX memory_revisions_memory ON memory_revisions(memory_id, id);
CREATE TABLE task_memories (
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
	PRIMARY KEY (task_id, memory_id)
);
CREATE INDEX task_memories_memory ON task_memories(memory_id);
`,
	// Why a session's agent is waiting for the user; empty when it is not.
	// A notification can point at the session it is about.
	`
ALTER TABLE sessions ADD COLUMN needs_input TEXT NOT NULL DEFAULT '';
ALTER TABLE notifications ADD COLUMN session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL;
`,
	// A memory is a topic of its own, not tied to a project: project_id goes,
	// the memories, their revisions and task links stay.
	`
CREATE TABLE memories_new (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
INSERT INTO memories_new (id, name, description, body, revision, created_at, updated_at)
	SELECT id, name, description, body, revision, created_at, updated_at FROM memories;
DROP TABLE memories;
ALTER TABLE memories_new RENAME TO memories;
`,
	// seen: the user has taken in how the session's last turn ended. Sessions
	// that ended before this existed count as seen, so the board does not light
	// up with old outcomes; ones waiting for the user keep showing.
	`
ALTER TABLE sessions ADD COLUMN seen INTEGER NOT NULL DEFAULT 0;
UPDATE sessions SET seen = 1 WHERE status != 'running' AND needs_input = '';
`,
	// The project a standalone session was started in (a task's session follows
	// its task's project). Older ones get the project whose directory they ran in.
	`
ALTER TABLE sessions ADD COLUMN project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL;
UPDATE sessions SET project_id = (SELECT p.id FROM projects p WHERE p.workdir != '' AND p.workdir = sessions.workdir ORDER BY p.position, p.id LIMIT 1)
	WHERE task_id IS NULL;
`,
	// How full the session's context is: tokens in it, and the model's window (0: unknown).
	`
ALTER TABLE sessions ADD COLUMN context_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN context_window INTEGER NOT NULL DEFAULT 0;
`,
	// Trello sync: the board, where its cards land, which lane archives them,
	// and the cards already imported.
	`
ALTER TABLE settings ADD COLUMN trello_board TEXT NOT NULL DEFAULT '';
ALTER TABLE settings ADD COLUMN trello_project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL;
ALTER TABLE settings ADD COLUMN trello_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
ALTER TABLE settings ADD COLUMN trello_done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
CREATE TABLE trello_cards (
	card_id TEXT PRIMARY KEY,
	task_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
	due_at INTEGER,
	closed INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO field_defs (key, label, type, position)
	VALUES ('trello', 'Trello card', 'url', (SELECT COALESCE(MAX(position), -1) + 1 FROM field_defs));
`,
	// Several Trello boards, each with its own project and lanes. The board set
	// in the settings becomes the first; its cards stay imported. A card belongs
	// to the board it was last seen on (NULL: its board was removed). The
	// settings' trello_* columns are left unused.
	`
CREATE TABLE trello_boards (
	id INTEGER PRIMARY KEY,
	board TEXT NOT NULL,
	project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
	lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL,
	done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL
);
INSERT INTO trello_boards (id, board, project_id, lane_id, done_lane_id)
	SELECT 1, trello_board, trello_project_id, trello_lane_id, trello_done_lane_id FROM settings WHERE id = 1 AND trello_board != '';
ALTER TABLE trello_cards ADD COLUMN board_id INTEGER REFERENCES trello_boards(id) ON DELETE SET NULL;
UPDATE trello_cards SET board_id = (SELECT id FROM trello_boards WHERE id = 1);
CREATE INDEX trello_cards_board ON trello_cards(board_id);
`,
	// Archived notifications leave the panel; their rows stay.
	`
ALTER TABLE notifications ADD COLUMN archived_at INTEGER;
`,
	// Transition rules per project (NULL: any project), and rules that run a
	// skill in the task's latest session instead of starting one.
	`
ALTER TABLE transition_rules ADD COLUMN project_id INTEGER REFERENCES projects(id) ON DELETE CASCADE;
ALTER TABLE transition_rules ADD COLUMN skill_id INTEGER REFERENCES skills(id) ON DELETE CASCADE;
`,
	// The CLI a session runs on; sessions from before are claude's.
	`
ALTER TABLE sessions ADD COLUMN agent TEXT NOT NULL DEFAULT 'claude';
`,
	// A prompt appended to every agent turn, so a session knows the app and
	// project it runs for whatever its working directory.
	`
ALTER TABLE settings ADD COLUMN session_prompt TEXT NOT NULL DEFAULT '';
UPDATE settings SET session_prompt = '` + strings.ReplaceAll(DefaultSessionPrompt, "'", "''") + `';
`,
	// What fires a rule: a task moving into its lane (every rule so far), or an
	// agent turn finishing on a task in its from lane, which moves the task.
	`
ALTER TABLE transition_rules ADD COLUMN trigger TEXT NOT NULL DEFAULT 'move';
`,
	// Moving the task after an agent turn is a rule's action instead of its
	// trigger: a rule with neither prompt nor skill marks the task arriving in
	// its lane to move to its done lane once a turn on it finishes. A turn rule
	// from lane X to lane Y becomes a rule into X that moves to Y; one from any
	// lane has no lane to go into, so it is kept disabled and inert. The marked
	// lane is kept on the task until the task moves.
	`
UPDATE transition_rules SET trigger = 'move', done_lane_id = to_lane_id, prompt = '', skill_id = NULL, enabled = 0
	WHERE trigger = 'turn' AND from_lane_id IS NULL;
UPDATE transition_rules SET to_lane_id = from_lane_id, done_lane_id = to_lane_id, from_lane_id = NULL, prompt = '', skill_id = NULL
	WHERE trigger = 'turn';
ALTER TABLE transition_rules DROP COLUMN trigger;
ALTER TABLE tasks ADD COLUMN turn_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
`,
	// The lane a task made for a new agent session (⌥P) starts in; null means
	// the first lane. Starts as the lane named In progress.
	`
ALTER TABLE settings ADD COLUMN session_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL;
UPDATE settings SET session_lane_id = (SELECT id FROM lanes WHERE lower(name) = 'in progress' ORDER BY position, id LIMIT 1);
`,
	// Tasks the user watches; the ⌥K picker counts them per project.
	`
ALTER TABLE tasks ADD COLUMN watched INTEGER NOT NULL DEFAULT 0;
`,
	// Done tasks keep no notifications on the panel: archive those already there.
	`
UPDATE notifications SET archived_at = CAST(unixepoch('subsec') * 1000 AS INTEGER),
	read_at = COALESCE(read_at, CAST(unixepoch('subsec') * 1000 AS INTEGER))
WHERE archived_at IS NULL AND task_id IN (SELECT id FROM tasks WHERE lane_id IN
	(SELECT id FROM lanes WHERE lower(name) = 'done' UNION SELECT archive_lane_id FROM settings WHERE id = 1));
`,
	// Messages sent to a session while its agent works wait here, oldest
	// first, and each starts the session's next turn once the previous ends.
	`
CREATE TABLE queued_messages (
	id INTEGER PRIMARY KEY,
	session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	content TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX queued_messages_session ON queued_messages(session_id, id);
`,
	// Sync groundwork: which node this database is (1 for the computer it
	// started on), and blocks of ids each table's new rows take theirs from,
	// so rows made on different nodes never share an id. No blocks yet: ids
	// go on from the table's highest, as before. Both tables stay local.
	`
CREATE TABLE sync_node (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	node_id INTEGER NOT NULL
);
INSERT INTO sync_node (id, node_id) VALUES (1, 1);
CREATE TABLE id_blocks (
	tbl TEXT NOT NULL,
	next_id INTEGER NOT NULL,
	end_id INTEGER NOT NULL,
	PRIMARY KEY (tbl, end_id),
	CHECK (next_id <= end_id)
);
`,
	// Sync change capture, all local: whether it is on (off until sync is set
	// up) and whether remote changes are being applied, the changes waiting to
	// be pushed, and each synced row's latest change (deleted: a tombstone).
	// The triggers that fill them are made on open (installSyncTriggers).
	`
CREATE TABLE sync_state (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	enabled INTEGER NOT NULL DEFAULT 0,
	applying INTEGER NOT NULL DEFAULT 0
);
INSERT INTO sync_state (id) VALUES (1);
CREATE TABLE sync_outbox (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	tbl TEXT NOT NULL,
	pk_json TEXT NOT NULL,
	op TEXT NOT NULL CHECK (op IN ('insert', 'update', 'delete')),
	changed_at_ms INTEGER NOT NULL,
	node_id INTEGER NOT NULL
);
CREATE TABLE sync_rows (
	tbl TEXT NOT NULL,
	pk_json TEXT NOT NULL,
	changed_at_ms INTEGER NOT NULL,
	node_id INTEGER NOT NULL,
	deleted INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tbl, pk_json)
);
`,
	// The Ed25519 public keys (base64) allowed to sync with this node as a
	// hub, each for the node it was given to; a revoked key stays, refused.
	// Local: keys are the hub's business.
	`
CREATE TABLE sync_keys (
	pubkey TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	node_id INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	revoked_at INTEGER
);
`,
	// The id blocks a hub gave out, its own included, per table: new blocks
	// start above every one of them. Local: leasing is the hub's business.
	`
CREATE TABLE id_leases (
	tbl TEXT NOT NULL,
	start_id INTEGER NOT NULL,
	end_id INTEGER NOT NULL,
	node_id INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (tbl, start_id)
);
`,
	// A syncing node's place in the hub's log (the since of its next pull)
	// and when it last synced with the hub (Unix ms, 0: never). Local.
	`
ALTER TABLE sync_state ADD COLUMN pulled_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sync_state ADD COLUMN synced_at INTEGER NOT NULL DEFAULT 0;
`,
	// Transition rules for one kind of task ('': any kind, every rule so far).
	`
ALTER TABLE transition_rules ADD COLUMN kind TEXT NOT NULL DEFAULT '';
`,
	// Lanes a project's board leaves out; none so far, every lane is shown.
	`
CREATE TABLE project_hidden_lanes (
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	lane_id INTEGER NOT NULL REFERENCES lanes(id) ON DELETE CASCADE,
	PRIMARY KEY (project_id, lane_id)
);
CREATE INDEX project_hidden_lanes_lane ON project_hidden_lanes(lane_id);
`,
	// A task's activity thread: short messages from its agent sessions
	// (session_id) and the user (NULL), questions among them until answered.
	`
CREATE TABLE task_messages (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	body TEXT NOT NULL,
	question INTEGER NOT NULL DEFAULT 0,
	answered_at INTEGER,
	created_at INTEGER NOT NULL
);
CREATE INDEX task_messages_task ON task_messages(task_id, id);
CREATE INDEX task_messages_session ON task_messages(session_id);
`,
	// Paths differ between computers: each keeps its own workdir for projects,
	// tasks and rules in local_paths (never synced; the synced columns stay as
	// the default for other computers) and its own list of workdirs offered in
	// the UI in local_settings. Both start with this computer's values.
	`
CREATE TABLE local_paths (
	kind TEXT NOT NULL CHECK (kind IN ('project', 'task', 'rule')),
	ref_id INTEGER NOT NULL,
	workdir TEXT NOT NULL,
	PRIMARY KEY (kind, ref_id)
);
INSERT INTO local_paths (kind, ref_id, workdir)
	SELECT 'project', id, workdir FROM projects WHERE workdir != ''
	UNION ALL SELECT 'task', id, workdir FROM tasks WHERE workdir != ''
	UNION ALL SELECT 'rule', id, workdir FROM transition_rules WHERE workdir != '';
CREATE TRIGGER local_paths_project AFTER DELETE ON projects BEGIN
	DELETE FROM local_paths WHERE kind = 'project' AND ref_id = OLD.id;
END;
CREATE TRIGGER local_paths_task AFTER DELETE ON tasks BEGIN
	DELETE FROM local_paths WHERE kind = 'task' AND ref_id = OLD.id;
END;
CREATE TRIGGER local_paths_rule AFTER DELETE ON transition_rules BEGIN
	DELETE FROM local_paths WHERE kind = 'rule' AND ref_id = OLD.id;
END;
CREATE TABLE local_settings (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	workdirs TEXT NOT NULL DEFAULT '[]'
);
INSERT INTO local_settings (id, workdirs) SELECT 1, COALESCE((SELECT workdirs FROM settings WHERE id = 1), '[]');
`,
	// The node a session runs on, and that computer's name ('': not known).
	// A session keeps the node of its latest change (its owner writes those),
	// or else is this database's own.
	`
ALTER TABLE sessions ADD COLUMN node_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE sessions ADD COLUMN node_name TEXT NOT NULL DEFAULT '';
UPDATE sessions SET node_id = COALESCE(
	(SELECT r.node_id FROM sync_rows r WHERE r.tbl = 'sessions' AND r.pk_json = json_array(sessions.id)),
	(SELECT node_id FROM sync_node WHERE id = 1), 1);
`,
	// The node that made a schedule runs it, and the node that made a task
	// sends its due reminder: synced rows are seen everywhere, but each is
	// acted on once. Existing rows are this database's own.
	`
ALTER TABLE schedules ADD COLUMN node_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE tasks ADD COLUMN node_id INTEGER NOT NULL DEFAULT 1;
UPDATE schedules SET node_id = COALESCE((SELECT node_id FROM sync_node WHERE id = 1), 1);
UPDATE tasks SET node_id = COALESCE((SELECT node_id FROM sync_node WHERE id = 1), 1);
`,
	// The session a session reports its outcome to. No foreign key: a deleted
	// one is still known as gone, which the report notes instead.
	`
ALTER TABLE sessions ADD COLUMN report_to INTEGER;
`,
	// A task connected to a Slack channel takes in the channel's messages on
	// its thread, where author names their Slack author ('': not from Slack).
	// The connection and the messages seen are this computer's, which reads
	// the channel (never synced). cursor is the ts of the latest top-level
	// message seen; a seen message's last_reply_ts that of its thread's latest
	// reply seen, thread_ts its thread's root ('' for a top-level message).
	// Rows go with their task; a deleted thread message leaves its Slack
	// message's thread followed.
	`
ALTER TABLE task_messages ADD COLUMN author TEXT NOT NULL DEFAULT '';
CREATE TABLE slack_channels (
	task_id INTEGER PRIMARY KEY,
	channel_id TEXT NOT NULL UNIQUE,
	channel_name TEXT NOT NULL DEFAULT '',
	session_id INTEGER,
	cursor TEXT NOT NULL,
	connected_at INTEGER NOT NULL
);
CREATE TABLE slack_messages (
	channel_id TEXT NOT NULL,
	ts TEXT NOT NULL,
	thread_ts TEXT NOT NULL DEFAULT '',
	task_message_id INTEGER,
	last_reply_ts TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (channel_id, ts)
);
CREATE INDEX slack_messages_task_message ON slack_messages(task_message_id);
CREATE TRIGGER slack_channels_task AFTER DELETE ON tasks BEGIN
	DELETE FROM slack_channels WHERE task_id = OLD.id;
END;
CREATE TRIGGER slack_channels_session AFTER DELETE ON sessions BEGIN
	UPDATE slack_channels SET session_id = NULL WHERE session_id = OLD.id;
END;
CREATE TRIGGER slack_messages_channel AFTER DELETE ON slack_channels BEGIN
	DELETE FROM slack_messages WHERE channel_id = OLD.channel_id;
END;
CREATE TRIGGER slack_messages_task_message AFTER DELETE ON task_messages BEGIN
	DELETE FROM slack_messages WHERE task_message_id = OLD.id AND thread_ts != '';
	UPDATE slack_messages SET task_message_id = NULL WHERE task_message_id = OLD.id;
END;
`,
	// delivered_to is the session a Slack message taken in went to, whose
	// messages on the task's thread go to that message's Slack thread by
	// default. Rows already seen went to no one known.
	`
ALTER TABLE slack_messages ADD COLUMN delivered_to INTEGER;
CREATE INDEX slack_messages_delivered ON slack_messages(channel_id, delivered_to);
CREATE TRIGGER slack_messages_session AFTER DELETE ON sessions BEGIN
	UPDATE slack_messages SET delivered_to = NULL WHERE delivered_to = OLD.id;
END;
`,
	// Task kinds are a list the user edits, shared by every node. It starts
	// with the kinds there were, then every other kind tasks, transition rules
	// and skill automations already have, so none is left unknown.
	`
CREATE TABLE task_kinds (
	name TEXT PRIMARY KEY,
	position INTEGER NOT NULL
);
INSERT INTO task_kinds (name, position) VALUES
	('task', 0), ('coding', 1), ('research', 2), ('discussion', 3), ('reminder', 4);
INSERT OR IGNORE INTO task_kinds (name, position)
	SELECT kind, 4 + ROW_NUMBER() OVER (ORDER BY kind) FROM (
		SELECT kind FROM tasks UNION SELECT kind FROM transition_rules UNION SELECT kind FROM skill_automations
	) WHERE kind != '' AND kind NOT IN ('task', 'coding', 'research', 'discussion', 'reminder');
`,
	// The Trello sync is gone: its tables, the settings' trello_* columns, the
	// Trello card field with its values, and the sync bookkeeping of their rows.
	`
DROP TABLE trello_cards;
DROP TABLE trello_boards;
ALTER TABLE settings DROP COLUMN trello_board;
ALTER TABLE settings DROP COLUMN trello_project_id;
ALTER TABLE settings DROP COLUMN trello_lane_id;
ALTER TABLE settings DROP COLUMN trello_done_lane_id;
DELETE FROM task_fields WHERE key = 'trello';
DELETE FROM field_defs WHERE key = 'trello';
DELETE FROM sync_outbox WHERE tbl IN ('trello_cards', 'trello_boards');
DELETE FROM sync_rows WHERE tbl IN ('trello_cards', 'trello_boards');
DELETE FROM id_blocks WHERE tbl = 'trello_boards';
DELETE FROM id_leases WHERE tbl = 'trello_boards';
`,
	// Session prompts are a list, each for every project or for the projects
	// in project_ids (a JSON array). The one prompt there was carries over as
	// Default for every project; settings.session_prompt stays, unused.
	`
CREATE TABLE session_prompts (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	prompt TEXT NOT NULL,
	all_projects INTEGER NOT NULL DEFAULT 1,
	project_ids TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
INSERT INTO session_prompts (id, name, prompt, all_projects, project_ids, created_at, updated_at)
	SELECT 1, 'Default', session_prompt, 1, '[]', 0, 0 FROM settings WHERE id = 1 AND trim(session_prompt) != '';
`,
	// PR reviews: a task's pull request, ranked and annotated by the agent of
	// its session (notes, '' until saved), with the diff they are about, and
	// the user's questions on its lines, answered by that session. Only adds
	// tables; rows go with their task.
	`
CREATE TABLE reviews (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	pr_url TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	head_sha TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	diff TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX reviews_task ON reviews(task_id, id);
CREATE INDEX reviews_session ON reviews(session_id);
CREATE TABLE review_questions (
	id INTEGER PRIMARY KEY,
	review_id INTEGER NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
	path TEXT NOT NULL,
	side TEXT NOT NULL DEFAULT '',
	line INTEGER NOT NULL DEFAULT 0,
	question TEXT NOT NULL,
	short_answer TEXT NOT NULL DEFAULT '',
	full_answer TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	answered_at INTEGER
);
CREATE INDEX review_questions_review ON review_questions(review_id, id);
`,
	// Workflows: per task kind at most one, its phases and steps a JSON
	// definition; a run is a task's copy of it (definition) going through it,
	// with a row per step. Only adds tables; runs go with their task.
	`
CREATE TABLE workflows (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL DEFAULT '',
	definition TEXT NOT NULL DEFAULT '{}',
	start_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL,
	done_lane_id INTEGER REFERENCES lanes(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE workflow_runs (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	workflow_id INTEGER REFERENCES workflows(id) ON DELETE SET NULL,
	definition TEXT NOT NULL,
	status TEXT NOT NULL,
	phase INTEGER NOT NULL DEFAULT 0,
	round INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	node_id INTEGER NOT NULL,
	node_name TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	finished_at INTEGER
);
CREATE INDEX workflow_runs_task ON workflow_runs(task_id, id);
CREATE TABLE workflow_steps (
	id INTEGER PRIMARY KEY,
	run_id INTEGER NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
	phase INTEGER NOT NULL,
	step_id TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'pending',
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	fixer_session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	verdict TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	findings TEXT NOT NULL DEFAULT '',
	output TEXT NOT NULL DEFAULT '',
	exit_code INTEGER,
	started_at INTEGER,
	finished_at INTEGER
);
CREATE INDEX workflow_steps_run ON workflow_steps(run_id, phase, id);
CREATE INDEX workflow_steps_session ON workflow_steps(session_id);
CREATE INDEX workflow_steps_fixer ON workflow_steps(fixer_session_id);
`,
	// A task's status replaces its lane: backlog, running, needs_you, review
	// or done. It starts from the lane by name (the archive lane is done,
	// unknown lanes backlog), archived tasks included; a task in a workflow
	// follows its run; one "In progress" that nothing runs on any more is
	// for review. Lanes stay, unused; nothing is dropped.
	`
ALTER TABLE tasks ADD COLUMN status TEXT NOT NULL DEFAULT 'backlog';
UPDATE tasks SET status = CASE
	WHEN lane_id = (SELECT archive_lane_id FROM settings WHERE id = 1) THEN 'done'
	ELSE COALESCE((SELECT CASE lower(trim(name)) WHEN 'in progress' THEN 'running' WHEN 'review' THEN 'review' WHEN 'done' THEN 'done'
		ELSE 'backlog' END FROM lanes WHERE lanes.id = tasks.lane_id), 'backlog')
	END;
UPDATE tasks SET status = (SELECT CASE r.status WHEN 'needs_you' THEN 'needs_you' ELSE 'running' END FROM workflow_runs r
		WHERE r.task_id = tasks.id AND r.status IN ('running', 'needs_you') ORDER BY r.id DESC LIMIT 1)
	WHERE EXISTS (SELECT 1 FROM workflow_runs r WHERE r.task_id = tasks.id AND r.status IN ('running', 'needs_you'));
UPDATE tasks SET status = 'review' WHERE status = 'running'
	AND NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.task_id = tasks.id AND r.status IN ('running', 'needs_you'))
	AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.task_id = tasks.id AND s.status = 'running');
CREATE INDEX tasks_status ON tasks(project_id, status, position);
`,
	// Workflows replace transition rules and skill automations: they are
	// switched off, kept with their data.
	`
UPDATE transition_rules SET enabled = 0;
UPDATE skill_automations SET enabled = 0;
`,
	// Bots: a prompt (or skill) run on a cron in a session without a task,
	// whose findings the app turns into tasks; their runs and every key they
	// reported. Bots replace schedules: those are switched off, kept with
	// their data.
	`
CREATE TABLE bots (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	prompt TEXT NOT NULL DEFAULT '',
	skill_id INTEGER REFERENCES skills(id) ON DELETE SET NULL,
	cron TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	workdir TEXT NOT NULL DEFAULT '',
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	kind TEXT NOT NULL DEFAULT 'task',
	ready INTEGER NOT NULL DEFAULT 0,
	timeout_minutes INTEGER NOT NULL DEFAULT 30,
	enabled INTEGER NOT NULL DEFAULT 1,
	next_run_at INTEGER,
	last_error TEXT NOT NULL DEFAULT '',
	node_id INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE bot_runs (
	id INTEGER PRIMARY KEY,
	bot_id INTEGER NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	status TEXT NOT NULL DEFAULT 'running',
	error TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL,
	finished_at INTEGER,
	cost_usd REAL NOT NULL DEFAULT 0,
	new_count INTEGER NOT NULL DEFAULT 0,
	resolved_count INTEGER NOT NULL DEFAULT 0,
	report TEXT
);
CREATE INDEX bot_runs_bot ON bot_runs(bot_id, id);
CREATE INDEX bot_runs_session ON bot_runs(session_id);
CREATE TABLE bot_findings (
	id INTEGER PRIMARY KEY,
	bot_id INTEGER NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
	key TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	link TEXT NOT NULL DEFAULT '',
	task_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
	run_id INTEGER,
	created_at INTEGER NOT NULL,
	UNIQUE (bot_id, key)
);
CREATE INDEX bot_findings_task ON bot_findings(task_id);
INSERT OR IGNORE INTO field_defs (key, label, type, position)
	VALUES ('bot', 'Bot', 'text', (SELECT COALESCE(MAX(position), -1) + 1 FROM field_defs));
UPDATE schedules SET enabled = 0;
`,
	// Bots: tools a bot's session may use past its denials (one per line),
	// whether its runs may mark tasks done, and how many a run marked done.
	`
ALTER TABLE bots ADD COLUMN allowed_tools TEXT NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN close_tasks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE bot_runs ADD COLUMN done_count INTEGER NOT NULL DEFAULT 0;
`,
	// How long the agent worked in a session: its turns' durations summed.
	// Existing sessions get it from their transcripts: a turn runs from its
	// prompt (a user text message) to the last message before the next one.
	`
ALTER TABLE sessions ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0;
WITH numbered AS (
	SELECT session_id, created_at,
		SUM(CASE WHEN role = 'user' AND kind = 'text' THEN 1 ELSE 0 END) OVER (PARTITION BY session_id ORDER BY id) AS turn
	FROM messages
), turns AS (
	SELECT session_id, MAX(created_at) - MIN(created_at) AS ms FROM numbered WHERE turn > 0 GROUP BY session_id, turn
), totals AS (
	SELECT session_id, SUM(ms) AS ms FROM turns GROUP BY session_id
)
UPDATE sessions SET duration_ms = (SELECT ms FROM totals WHERE totals.session_id = sessions.id)
	WHERE id IN (SELECT session_id FROM totals);
`,
	// A task has any number of Slack connections, each with its own session:
	// to a whole channel (scope 'channel', thread_ts '') or to one thread of
	// it (scope 'thread', thread_ts its root). A channel has one connection
	// to the whole of it and one to each thread at most, of any tasks.
	// The connections there were are to whole channels, kept with their
	// sessions and cursors. A channel's messages seen go once it has no
	// connection left. Local, like slack_channels was.
	`
CREATE TABLE slack_connections (
	id INTEGER PRIMARY KEY,
	task_id INTEGER NOT NULL,
	channel_id TEXT NOT NULL,
	channel_name TEXT NOT NULL DEFAULT '',
	scope TEXT NOT NULL DEFAULT 'thread',
	thread_ts TEXT NOT NULL DEFAULT '',
	session_id INTEGER,
	cursor TEXT NOT NULL DEFAULT '',
	connected_at INTEGER NOT NULL,
	UNIQUE (channel_id, thread_ts)
);
CREATE INDEX slack_connections_task ON slack_connections(task_id);
INSERT INTO slack_connections (task_id, channel_id, channel_name, scope, thread_ts, session_id, cursor, connected_at)
	SELECT task_id, channel_id, channel_name, 'channel', '', session_id, cursor, connected_at FROM slack_channels ORDER BY connected_at, task_id;
DROP TRIGGER slack_channels_task;
DROP TRIGGER slack_channels_session;
DROP TRIGGER slack_messages_channel;
DROP TABLE slack_channels;
CREATE TRIGGER slack_connections_task AFTER DELETE ON tasks BEGIN
	DELETE FROM slack_connections WHERE task_id = OLD.id;
END;
CREATE TRIGGER slack_connections_session AFTER DELETE ON sessions BEGIN
	UPDATE slack_connections SET session_id = NULL WHERE session_id = OLD.id;
END;
CREATE TRIGGER slack_messages_connection AFTER DELETE ON slack_connections
	WHEN NOT EXISTS (SELECT 1 FROM slack_connections WHERE channel_id = OLD.channel_id) BEGIN
	DELETE FROM slack_messages WHERE channel_id = OLD.channel_id;
END;
`,
	// Channels: a channel is a task of kind channel, a thread a task whose
	// parent_id is its channel; deleting a channel puts its threads back in
	// #inbox (no parent). A channel's message that starts a thread names it
	// (thread_task_id) and goes with it. An open channel's name (its title)
	// is unique. channel_reads is what the user has read of a task, and how
	// it notifies; every task there is starts read up to its latest message,
	// so nothing is new after the upgrade. Only adds; synced.
	`
ALTER TABLE tasks ADD COLUMN parent_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL;
CREATE INDEX tasks_parent ON tasks(parent_id);
ALTER TABLE task_messages ADD COLUMN thread_task_id INTEGER REFERENCES tasks(id) ON DELETE CASCADE;
CREATE INDEX task_messages_thread ON task_messages(thread_task_id);
INSERT OR IGNORE INTO task_kinds (name, position) SELECT 'channel', COALESCE(MAX(position), -1) + 1 FROM task_kinds;
CREATE UNIQUE INDEX tasks_channel_name ON tasks(title) WHERE kind = 'channel' AND status != 'done' AND archived_at IS NULL;
CREATE TABLE channel_reads (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
	last_read_id INTEGER NOT NULL DEFAULT 0,
	read_at INTEGER NOT NULL,
	notify TEXT NOT NULL DEFAULT 'default',
	followed INTEGER NOT NULL DEFAULT 0
);
INSERT INTO channel_reads (task_id, last_read_id, read_at)
	SELECT id, COALESCE((SELECT MAX(m.id) FROM task_messages m WHERE m.task_id = tasks.id), 0), CAST(unixepoch('subsec') * 1000 AS INTEGER)
	FROM tasks;
`,
	// Agents as channel members (channels phase 5): agents described like
	// employees, their revisions, teams of them, who is a member of which
	// channel or thread (a team's agents each on their own, team_id saying
	// where they came from), and proposals of agents and edits that wait
	// for the user's confirmation as cards in a thread. @lead, the router,
	// is the agent with id 1, the same on every node. Only adds; synced.
	`
CREATE TABLE agents (
	id INTEGER PRIMARY KEY,
	handle TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT '',
	instructions TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	skills TEXT NOT NULL DEFAULT '[]',
	can_start_work INTEGER NOT NULL DEFAULT 0,
	paused INTEGER NOT NULL DEFAULT 0,
	max_rounds INTEGER NOT NULL DEFAULT 0,
	daily_turns INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE agent_revisions (
	id INTEGER PRIMARY KEY,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	snapshot TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'user',
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX agent_revisions_agent ON agent_revisions(agent_id, id);
CREATE TABLE teams (
	id INTEGER PRIMARY KEY,
	handle TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	playbook TEXT NOT NULL DEFAULT '',
	max_rounds INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE team_members (
	team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	position INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (team_id, agent_id)
);
CREATE TABLE channel_members (
	channel_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	team_id INTEGER REFERENCES teams(id) ON DELETE SET NULL,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	joined_at INTEGER NOT NULL,
	PRIMARY KEY (channel_id, agent_id)
);
CREATE INDEX channel_members_agent ON channel_members(agent_id);
CREATE TABLE agent_proposals (
	id INTEGER PRIMARY KEY,
	task_message_id INTEGER REFERENCES task_messages(id) ON DELETE SET NULL,
	agent_id INTEGER REFERENCES agents(id) ON DELETE CASCADE,
	payload TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL,
	decided_at INTEGER
);
CREATE INDEX agent_proposals_message ON agent_proposals(task_message_id);
INSERT INTO agents (id, handle, name, role, instructions, can_start_work, created_at, updated_at)
	VALUES (1, '@lead', 'Lead', 'The channel''s router: answers small things, starts threads for work, watches the members'' limits.',
	'## Answering first
When several members step in on the same message, answer first; the others only add what is theirs.

## Soft limits
When a pair (a reviewer and the fixer) reaches its soft limit in a thread, you get its history: each round''s findings, what the fixes changed and the cost so far. Nothing has stopped. Decide one of:
- **progress** (findings shrink or get smaller): allow more rounds, usually 2, and say so in the thread in one line;
- **loop** (the same finding comes back, fix and review undo each other, findings drift off the spec): pause the pair and ask Jean, saying in two lines what they disagree on;
- **out of scope** (the reviewer wants what the thread''s task does not ask for): say so, start a follow-up thread in the channel for it, and let the pair go on.

A security finding is never out of scope. A channel''s topic may add rules for that channel only.', 1, CAST(unixepoch('subsec') * 1000 AS INTEGER), CAST(unixepoch('subsec') * 1000 AS INTEGER));
`,
	// Members' wakes (channels phase 5): every time a member was woken or
	// passed over on new messages of a channel or thread: why (attention,
	// a mention, a reply where it works), its attention call's answer and
	// cost, the session that worked. Daily caps and agents' costs count
	// them. Synced; only adds.
	`
CREATE TABLE member_wakes (
	id INTEGER PRIMARY KEY,
	agent_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	channel_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	upto_message_id INTEGER NOT NULL,
	reason TEXT NOT NULL,
	engage INTEGER NOT NULL DEFAULT 0,
	why TEXT NOT NULL DEFAULT '',
	cost_usd REAL NOT NULL DEFAULT 0,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX member_wakes_agent ON member_wakes(agent_id, created_at);
CREATE INDEX member_wakes_task ON member_wakes(task_id, agent_id, id);
CREATE INDEX member_wakes_channel ON member_wakes(channel_id, created_at);
`,
	// Soft limits (channels phase 5): a channel's or thread's own numbers
	// and a thread held by the hard backstop (task_limits); reviewer-fixer
	// pairs in a thread, with the finding waiting for a fix, the rounds
	// allowed and whether @lead paused them (member_pairs); each round
	// (pair_rounds); and @lead's decisions at a limit with the user's
	// override (lead_decisions). Synced; only adds.
	`
CREATE TABLE task_limits (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
	max_rounds INTEGER NOT NULL DEFAULT 0,
	cost_limit REAL NOT NULL DEFAULT 0,
	held INTEGER NOT NULL DEFAULT 0,
	held_reason TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);
CREATE TABLE member_pairs (
	thread_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	reviewer_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	fixer_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	open_finding_id INTEGER,
	allowed INTEGER NOT NULL DEFAULT 0,
	paused INTEGER NOT NULL DEFAULT 0,
	asked INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (thread_id, reviewer_id, fixer_id)
);
CREATE TABLE pair_rounds (
	id INTEGER PRIMARY KEY,
	thread_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	reviewer_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	fixer_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	finding_message_id INTEGER NOT NULL,
	fix_message_id INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX pair_rounds_pair ON pair_rounds(thread_id, reviewer_id, fixer_id, id);
CREATE TABLE lead_decisions (
	id INTEGER PRIMARY KEY,
	thread_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	reviewer_id INTEGER REFERENCES agents(id) ON DELETE SET NULL,
	fixer_id INTEGER REFERENCES agents(id) ON DELETE SET NULL,
	rounds INTEGER NOT NULL DEFAULT 0,
	decision TEXT NOT NULL,
	more_rounds INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	cost_usd REAL NOT NULL DEFAULT 0,
	session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	override TEXT NOT NULL DEFAULT '',
	overridden_at INTEGER,
	created_at INTEGER NOT NULL
);
CREATE INDEX lead_decisions_thread ON lead_decisions(thread_id, id);
`,
	// A thread may hang on a message that was written before it (a reply in
	// thread to any message of a channel): its root is anchored, the message
	// itself, which outlives the thread (moving or deleting it unlinks the
	// message). Every message so far is no such root.
	`ALTER TABLE task_messages ADD COLUMN anchored INTEGER NOT NULL DEFAULT 0;`,
	// A workflow no longer asks on its task's thread (task #566): its open
	// questions there are closed, so none keeps taking the user's answers.
	// The messages stay. Runs on every node.
	`
UPDATE task_messages SET answered_at = created_at
	WHERE author = 'Workflow' AND session_id IS NULL AND question AND answered_at IS NULL;
`,
	// The emoji the user puts on a message, a JSON array; ✅ retires the
	// message's task. Every message so far has none.
	`ALTER TABLE task_messages ADD COLUMN reactions TEXT NOT NULL DEFAULT '[]';`,
	// Workspaces, as in Slack: a project belongs to one, by name, and
	// Channels shows one workspace's channels at a time. Every project goes
	// to Work but the private ones (task #579).
	`
ALTER TABLE projects ADD COLUMN workspace TEXT NOT NULL DEFAULT 'Work';
UPDATE projects SET workspace = 'Private' WHERE name IN ('Private', 'Fina');
`,
	// Channels have no questions (task #566): an agent there writes @jean.
	// The open questions of channels and their threads are closed and their
	// sessions stop waiting on them; the messages stay.
	`
UPDATE sessions SET needs_input = '' WHERE needs_input = 'asked a question on the task' AND id IN (
	SELECT m.session_id FROM task_messages m JOIN tasks t ON t.id = m.task_id LEFT JOIN tasks p ON p.id = t.parent_id
	WHERE m.question AND m.answered_at IS NULL AND m.session_id IS NOT NULL AND (t.kind = 'channel' OR p.kind = 'channel'));
UPDATE task_messages SET answered_at = created_at WHERE question AND answered_at IS NULL AND task_id IN (
	SELECT t.id FROM tasks t LEFT JOIN tasks p ON p.id = t.parent_id WHERE t.kind = 'channel' OR p.kind = 'channel');
`,
	// After #566's: no question waits on the user in Channels (tasks #582,
	// #586), nor a turn that ended asking. Questions still open there are
	// closed and the sessions' "asked a question" waits cleared, the turn
	// ends' too. The messages stay.
	`
UPDATE task_messages SET answered_at = created_at
	WHERE question AND answered_at IS NULL
	AND task_id IN (SELECT id FROM tasks WHERE kind = 'channel' OR parent_id IS NOT NULL);
UPDATE sessions SET needs_input = ''
	WHERE needs_input IN ('asked a question on the task', 'asked a question')
	AND task_id IN (SELECT id FROM tasks WHERE kind = 'channel' OR parent_id IS NOT NULL);
`,
	// Agents kept as files in a git repository (task #48, docs/channels.md):
	// what this computer last read from or wrote to each file (path
	// relative to agents_dir), as hashes of the file and of the agent or
	// team it matched, so either side's changes are told apart. Local; only
	// adds.
	`
CREATE TABLE agent_files (
	path TEXT PRIMARY KEY,
	file_hash TEXT NOT NULL,
	db_hash TEXT NOT NULL
);
`,
	// Work in a channel's thread starts on a go (task #607): thread_gos holds
	// it, session_waits the sessions waiting for the user to finish writing,
	// held_messages the user's messages not passed on yet. Local, as agents
	// run on this computer. The threads so far had none to wait for: they
	// have their go. Only adds.
	`
CREATE TABLE thread_gos (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
	session_id INTEGER,
	message TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE session_waits (
	session_id INTEGER PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL
);
CREATE TABLE held_messages (
	message_id INTEGER PRIMARY KEY REFERENCES task_messages(id) ON DELETE CASCADE
);
INSERT INTO thread_gos (task_id, created_at)
	SELECT t.id, t.created_at FROM tasks t JOIN tasks p ON p.id = t.parent_id WHERE p.kind = 'channel';
`,
	// Reminders about a message, as in Slack (task #593): at remind_at the
	// node that made one notifies the user (fired_at); done_at once he has
	// dealt with it. A reminder goes with its message. Nothing to carry over.
	`
CREATE TABLE message_reminders (
	id INTEGER PRIMARY KEY,
	message_id INTEGER NOT NULL REFERENCES task_messages(id) ON DELETE CASCADE,
	remind_at INTEGER NOT NULL,
	fired_at INTEGER,
	done_at INTEGER,
	node_id INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX message_reminders_due ON message_reminders(remind_at) WHERE fired_at IS NULL;
CREATE INDEX message_reminders_message ON message_reminders(message_id);
`,
}

// backupBeforeMigrating copies a database that has migrations to apply
// into backups/ next to it first (see BackupBeside); a new one has nothing
// to keep.
func (s *Store) backupBeforeMigrating(ctx context.Context, path string) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version == 0 || version >= len(migrations) {
		return nil
	}
	backup, err := s.BackupBeside(ctx, path, fmt.Sprintf("-before-migration-%d", version+1))
	if err == nil {
		log.Printf("database backed up to %s before migrating", backup)
	}
	return err
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version == len(migrations) {
		return nil
	}
	// Table rebuilds drop the old table; with foreign keys on that would cascade
	// (e.g. dropping sessions deletes all messages). The pragma is a no-op inside
	// a transaction, so toggle it around the migrations and check afterwards.
	if _, err := s.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer s.db.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	// Migrations' own changes are made on every node: they are not recorded.
	// installSyncTriggers puts the triggers back afterwards.
	if err := s.tx(ctx, func(tx *sql.Tx) error { return dropSyncTriggers(ctx, tx) }); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
			if err != nil {
				return err
			}
			broken := rows.Next()
			rows.Close()
			if broken {
				return fmt.Errorf("foreign key violations")
			}
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	return nil
}
