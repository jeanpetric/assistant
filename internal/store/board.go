package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Lane struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color"`
	Position int    `json:"position"`
}

type Task struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	ProjectID   int64  `json:"project_id"`
	// ParentID is the channel the task is a thread of (see channels.go);
	// nil: none, a task in #inbox or a channel.
	ParentID *int64 `json:"parent_id"`
	// RootBy is the session that made the task a thread, author of the
	// message starting it in its channel; nil: the user. Not stored.
	RootBy *int64 `json:"-"`
	// ReplyTo, on create, is the channel's message the task's thread hangs
	// on instead of a message of its own (see createOnMessageTx). Not stored.
	ReplyTo int64 `json:"-"`
	LaneID  int64 `json:"-"` // from before statuses; kept, unused
	// Status is where the task is: backlog, running, needs_you, review or
	// done (see the Task* constants). A task in the backlog shows as running
	// while a session runs on it; StoredStatus is its status all the same.
	Status       string `json:"status"`
	StoredStatus string `json:"stored_status"`
	Position     int    `json:"position"`
	Workdir      string `json:"workdir"`
	// The workdir shared by every computer; Workdir is this one's (see local_paths.go).
	WorkdirDefault string            `json:"workdir_default"`
	Fields         map[string]string `json:"fields"`
	// Earlier tasks this one builds on, in order: their agents' results go
	// into the context of this task's agents.
	ContextFrom []int64 `json:"context_from"`
	// Memories its agents read and update. Nil on create: those of the
	// tasks it builds on.
	Memories   []int64    `json:"memories"`
	DueAt      *time.Time `json:"due_at"`      // notify when reached
	RemindedAt *time.Time `json:"reminded_at"` // set once the due notification fired
	ArchivedAt *time.Time `json:"archived_at"` // archived tasks are off the board
	// Watched tasks are counted per project in the ⌥K picker; moving the task
	// into a done lane (see doneLanes) stops watching it.
	Watched bool `json:"watched"`
	// When the task entered its lane; auto-archive counts from here.
	LaneChangedAt time.Time `json:"lane_changed_at"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Slack are the task's connections to Slack here, oldest first.
	Slack []TaskSlack `json:"slack"`
}

// TaskSlack is a task's Slack connection as the task shows it: the
// connection (slack_connections) and how its last poll went, which only the
// app knows.
type TaskSlack struct {
	ID          int64      `json:"id"`
	ChannelID   string     `json:"channel_id"`
	ChannelName string     `json:"channel_name"`
	Scope       string     `json:"scope"`      // thread or channel
	ThreadTS    string     `json:"thread_ts"`  // "" for a channel
	SessionID   *int64     `json:"session_id"` // the connection's
	URL         string     `json:"url"`        // the channel or thread in Slack
	LastSyncAt  *time.Time `json:"last_sync_at"`
	Error       string     `json:"error"`
}

type FieldDef struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"` // text | url
	Position int    `json:"position"`
}

var (
	ErrLaneNotEmpty = errors.New("lane still has tasks")
	ErrBadContext   = errors.New("a task can only build on other existing tasks")
)

// ---- lanes ----

func (s *Store) Lanes(ctx context.Context) ([]Lane, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, color, position FROM lanes ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Lane{}
	for rows.Next() {
		var l Lane
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Position); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) Lane(ctx context.Context, id int64) (Lane, error) {
	var l Lane
	err := s.db.QueryRowContext(ctx, `SELECT id, name, color, position FROM lanes WHERE id = ?`, id).
		Scan(&l.ID, &l.Name, &l.Color, &l.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// The lanes are kept from before statuses, with their data; nothing uses
// them any more.

func (s *Store) CreateLane(ctx context.Context, name, color string) (Lane, error) {
	id, err := s.insert(ctx, "lanes",
		`INSERT INTO lanes (id, name, color, position) VALUES (?, ?, ?, (SELECT COALESCE(MAX(position), -1) + 1 FROM lanes))`,
		name, color)
	if err != nil {
		return Lane{}, err
	}
	return s.Lane(ctx, id)
}

func (s *Store) UpdateLane(ctx context.Context, id int64, name, color string) error {
	return affected(s.db.ExecContext(ctx, `UPDATE lanes SET name = ?, color = ? WHERE id = ?`, name, color, id))
}

// DeleteLane deletes a lane without tasks on the board. Archived tasks in it
// move to the first remaining lane, which is where a restore puts them.
func (s *Store) DeleteLane(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var active, archived int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE archived_at IS NULL), COUNT(*) FILTER (WHERE archived_at IS NOT NULL)
			FROM tasks WHERE lane_id = ?`, id).Scan(&active, &archived)
		if err != nil {
			return err
		}
		if active > 0 {
			return ErrLaneNotEmpty
		}
		if archived > 0 {
			var other int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM lanes WHERE id != ? ORDER BY position, id LIMIT 1`, id).Scan(&other)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLaneNotEmpty
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET lane_id = ? WHERE lane_id = ?`, other, id); err != nil {
				return err
			}
		}
		return affected(tx.ExecContext(ctx, `DELETE FROM lanes WHERE id = ?`, id))
	})
}

// ReorderLanes sets lane positions to the order of ids.
func (s *Store) ReorderLanes(ctx context.Context, ids []int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for i, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE lanes SET position = ? WHERE id = ?`, i, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- field definitions ----

func (s *Store) FieldDefs(ctx context.Context) ([]FieldDef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, label, type, position FROM field_defs ORDER BY position, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FieldDef{}
	for rows.Next() {
		var f FieldDef
		if err := rows.Scan(&f.Key, &f.Label, &f.Type, &f.Position); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) UpsertFieldDef(ctx context.Context, f FieldDef) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO field_defs (key, label, type, position)
		VALUES (?, ?, ?, (SELECT COALESCE(MAX(position), -1) + 1 FROM field_defs))
		ON CONFLICT(key) DO UPDATE SET label = excluded.label, type = excluded.type`,
		f.Key, f.Label, f.Type)
	return err
}

func (s *Store) DeleteFieldDef(ctx context.Context, key string) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM field_defs WHERE key = ?`, key))
}

// ---- tasks ----

var taskCols = `id, title, description, kind, project_id, lane_id,
	CASE WHEN status = 'backlog' AND EXISTS (SELECT 1 FROM sessions s WHERE s.task_id = tasks.id AND s.status = 'running') THEN 'running' ELSE status END,
	status, position, ` + localWorkdir("task", "tasks") + `, due_at, reminded_at, archived_at, lane_changed_at, created_at, updated_at, watched,
	(SELECT json_group_array(json_object('id', id, 'channel_id', channel_id, 'channel_name', channel_name, 'scope', scope, 'thread_ts', thread_ts,
		'session_id', session_id)) FROM slack_connections sc WHERE sc.task_id = tasks.id), parent_id`

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var laneChanged, created, updated int64
	var due, reminded, archived sql.NullInt64
	var slack sql.NullString
	var parent sql.NullInt64
	err := sc.Scan(&t.ID, &t.Title, &t.Description, &t.Kind, &t.ProjectID, &t.LaneID, &t.Status, &t.StoredStatus, &t.Position, &t.Workdir, &t.WorkdirDefault, &due, &reminded, &archived,
		&laneChanged, &created, &updated, &t.Watched, &slack, &parent)
	t.ParentID = fromNullID(parent)
	t.Slack = []TaskSlack{}
	if err == nil && slack.Valid {
		err = json.Unmarshal([]byte(slack.String), &t.Slack)
		slices.SortFunc(t.Slack, func(x, y TaskSlack) int { return cmp.Compare(x.ID, y.ID) })
	}
	t.CreatedAt, t.UpdatedAt, t.LaneChangedAt = fromMillis(created), fromMillis(updated), fromMillis(laneChanged)
	t.DueAt, t.RemindedAt, t.ArchivedAt = fromNullMillis(due), fromNullMillis(reminded), fromNullMillis(archived)
	t.Fields = map[string]string{}
	t.ContextFrom = []int64{}
	t.Memories = []int64{}
	return t, err
}

// laneSort is the order of tasks within a lane: those with a due time first,
// soonest first, then the rest in their manual order.
const laneSort = `due_at IS NULL, due_at, position, id`

// statusSort is the order of tasks in a list: by status as TaskStatuses has
// them (a backlog task a session runs on with the running ones), the backlog
// in laneSort, every other status the latest to get there first.
const statusSort = `CASE WHEN status = 'backlog' AND EXISTS (SELECT 1 FROM sessions s WHERE s.task_id = tasks.id AND s.status = 'running') THEN 2
	ELSE CASE status WHEN 'needs_you' THEN 0 WHEN 'review' THEN 1 WHEN 'running' THEN 2 WHEN 'backlog' THEN 3 ELSE 4 END END,
	CASE WHEN status = 'backlog' THEN 0 ELSE -lane_changed_at END, ` + laneSort

// Tasks returns the tasks on the board, i.e. not archived, of one project
// (projectID 0: of all projects), in statusSort.
func (s *Store) Tasks(ctx context.Context, projectID int64) ([]Task, error) {
	return s.queryTasks(ctx, `SELECT `+taskCols+` FROM tasks WHERE archived_at IS NULL AND (? = 0 OR project_id = ?)
		ORDER BY `+statusSort, projectID, projectID)
}

// WatchedTasks returns the watched tasks on the board of every project, by
// project, then in statusSort.
func (s *Store) WatchedTasks(ctx context.Context) ([]Task, error) {
	return s.queryTasks(ctx, `SELECT `+taskCols+` FROM tasks WHERE watched AND archived_at IS NULL
		ORDER BY (SELECT position FROM projects WHERE projects.id = project_id), project_id, `+statusSort)
}

// ArchivedTasks returns archived tasks of one project (projectID 0: of all),
// most recently archived first.
func (s *Store) ArchivedTasks(ctx context.Context, projectID int64) ([]Task, error) {
	return s.queryTasks(ctx, `SELECT `+taskCols+` FROM tasks WHERE archived_at IS NOT NULL AND (? = 0 OR project_id = ?)
		ORDER BY archived_at DESC, id DESC`, projectID, projectID)
}

// SearchTasks finds tasks of every project, archived ones included, whose
// title or description holds each word of the query (case-insensitive), or
// whose id is the query ("12" or "#12"). Tasks on a board come first, then
// the most recently updated; at most limit. An empty query lists the most
// recently updated tasks.
func (s *Store) SearchTasks(ctx context.Context, query string, limit int) ([]Task, error) {
	where, args := []string{"1"}, []any{}
	for _, w := range strings.Fields(query) {
		like := "%" + likeEscaper.Replace(w) + "%"
		cond := `(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\'`
		args = append(args, like, like)
		if id, err := strconv.ParseInt(strings.TrimPrefix(w, "#"), 10, 64); err == nil {
			cond += ` OR id = ?`
			args = append(args, id)
		}
		where = append(where, cond+")")
	}
	args = append(args, limit)
	return s.queryTasks(ctx, `SELECT `+taskCols+` FROM tasks WHERE `+strings.Join(where, " AND ")+`
		ORDER BY archived_at IS NOT NULL, updated_at DESC, id DESC LIMIT ?`, args...)
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// queryTasks runs a task query and loads the fields of the tasks it returns.
func (s *Store) queryTasks(ctx context.Context, q string, args ...any) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []Task{}
	idx := map[int64]int{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		idx[t.ID] = len(out)
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	frows, err := s.db.QueryContext(ctx, `SELECT task_id, key, value FROM task_fields`)
	if err != nil {
		return nil, err
	}
	defer frows.Close()
	for frows.Next() {
		var id int64
		var k, v string
		if err := frows.Scan(&id, &k, &v); err != nil {
			return nil, err
		}
		if i, ok := idx[id]; ok {
			out[i].Fields[k] = v
		}
	}
	if err := frows.Err(); err != nil {
		return nil, err
	}
	frows.Close()

	crows, err := s.db.QueryContext(ctx, `SELECT task_id, source_id FROM task_context ORDER BY task_id, position`)
	if err != nil {
		return nil, err
	}
	defer crows.Close()
	for crows.Next() {
		var id, src int64
		if err := crows.Scan(&id, &src); err != nil {
			return nil, err
		}
		if i, ok := idx[id]; ok {
			out[i].ContextFrom = append(out[i].ContextFrom, src)
		}
	}
	if err := crows.Err(); err != nil {
		return nil, err
	}
	crows.Close()

	mrows, err := s.db.QueryContext(ctx, `SELECT task_id, memory_id FROM task_memories ORDER BY task_id, memory_id`)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var id, mem int64
		if err := mrows.Scan(&id, &mem); err != nil {
			return nil, err
		}
		if i, ok := idx[id]; ok {
			out[i].Memories = append(out[i].Memories, mem)
		}
	}
	return out, mrows.Err()
}

func (s *Store) Task(ctx context.Context, id int64) (Task, error) {
	t, err := scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM task_fields WHERE task_id = ?`, id)
	if err != nil {
		return t, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return t, err
		}
		t.Fields[k] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	crows, err := s.db.QueryContext(ctx, `SELECT source_id FROM task_context WHERE task_id = ? ORDER BY position`, id)
	if err != nil {
		return t, err
	}
	defer crows.Close()
	for crows.Next() {
		var src int64
		if err := crows.Scan(&src); err != nil {
			return t, err
		}
		t.ContextFrom = append(t.ContextFrom, src)
	}
	if err := crows.Err(); err != nil {
		return t, err
	}
	crows.Close()
	mrows, err := s.db.QueryContext(ctx, `SELECT memory_id FROM task_memories WHERE task_id = ? ORDER BY memory_id`, id)
	if err != nil {
		return t, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var mem int64
		if err := mrows.Scan(&mem); err != nil {
			return t, err
		}
		t.Memories = append(t.Memories, mem)
	}
	return t, mrows.Err()
}

// CreateTask appends the task to the end of its project's backlog. LaneID 0
// means the first lane (lanes are kept, unused), ProjectID 0 the first
// project; nil Memories inherits them (see Task). A channel's title is
// normalized (see NormalizeChannelName); a task with ParentID is a thread
// of that channel, started by a message there (see channels.go).
// With ReplyTo it is work taken up from that message of the user's in a
// channel: see createOnMessageTx.
func (s *Store) CreateTask(ctx context.Context, t Task) (Task, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if t.ReplyTo != 0 {
			id, err = s.createOnMessageTx(ctx, tx, t)
			return err
		}
		id, err = s.createTaskTx(ctx, tx, t)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Task(ctx, id)
}

func (s *Store) createTaskTx(ctx context.Context, tx *sql.Tx, t Task) (int64, error) {
	if t.Kind == "" {
		t.Kind = "task"
	}
	if err := checkChannelRules(ctx, tx, 0, &t); err != nil {
		return 0, err
	}
	var id int64
	err := func() error {
		if t.LaneID == 0 {
			if err := tx.QueryRowContext(ctx, `SELECT id FROM lanes ORDER BY position, id LIMIT 1`).Scan(&t.LaneID); err != nil {
				return err
			}
		}
		if t.ProjectID == 0 {
			if err := tx.QueryRowContext(ctx, `SELECT id FROM projects ORDER BY position, id LIMIT 1`).Scan(&t.ProjectID); err != nil {
				return err
			}
		}
		now := s.ts()
		var err error
		id, err = s.insertTx(ctx, tx, "tasks", `
			INSERT INTO tasks (id, title, description, kind, project_id, lane_id, status, position, workdir, due_at, lane_changed_at, created_at, updated_at, watched, node_id, parent_id)
			VALUES (?, ?, ?, ?, ?, ?, 'backlog', `+nextPosition+`, ?, ?, ?, ?, ?, ?, (SELECT node_id FROM sync_node WHERE id = 1), ?)`,
			t.Title, t.Description, t.Kind, t.ProjectID, t.LaneID, t.ProjectID, t.Workdir, toNullMillis(t.DueAt), now, now, now, boolInt(t.Watched), t.ParentID)
		if err != nil {
			return err
		}
		if err := setNewTaskParts(ctx, tx, id, t); err != nil {
			return err
		}
		if t.ReplyTo != 0 {
			return anchorTx(ctx, tx, id, t.ReplyTo)
		}
		return s.moveThreadTx(ctx, tx, id, nil, t.ParentID, t.RootBy)
	}()
	return id, err
}

// setNewTaskParts stores what a new task has outside its row: its workdir
// here, what it builds on, its memories and its fields.
func setNewTaskParts(ctx context.Context, tx *sql.Tx, id int64, t Task) error {
	if err := putLocalWorkdir(ctx, tx, "task", id, t.Workdir); err != nil {
		return err
	}
	if err := setContextFrom(ctx, tx, id, t.ContextFrom); err != nil {
		return err
	}
	mems := t.Memories
	if mems == nil {
		var err error
		if mems, err = inheritedMemories(ctx, tx, t.ContextFrom); err != nil {
			return err
		}
	}
	if err := setTaskMemories(ctx, tx, id, mems); err != nil {
		return err
	}
	return setFields(ctx, tx, id, t.Fields)
}

// UpdateTask overwrites the editable attributes (not lane/position) and merges fields:
// an empty field value removes that field. Changing the due time re-arms its reminder.
// ParentID moves the task to that channel, or out of its channel to #inbox
// (nil), by the rules of channels.go.
func (s *Store) UpdateTask(ctx context.Context, t Task) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var old sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT parent_id FROM tasks WHERE id = ?`, t.ID).Scan(&old); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if err := checkChannelRules(ctx, tx, t.ID, &t); err != nil {
			return err
		}
		due := toNullMillis(t.DueAt)
		err := affected(tx.ExecContext(ctx,
			`UPDATE tasks SET title = ?, description = ?, kind = ?, parent_id = ?,
				reminded_at = CASE WHEN due_at IS ? THEN reminded_at END, due_at = ?, updated_at = ? WHERE id = ?`,
			t.Title, t.Description, t.Kind, t.ParentID, due, due, s.ts(), t.ID))
		if err != nil {
			return err
		}
		if err := s.moveThreadTx(ctx, tx, t.ID, fromNullID(old), t.ParentID, t.RootBy); err != nil {
			return err
		}
		if err := setLocalWorkdir(ctx, tx, "task", "tasks", t.ID, t.Workdir); err != nil {
			return err
		}
		return setFields(ctx, tx, t.ID, t.Fields)
	})
}

// SetContextFrom replaces the tasks the task builds on.
func (s *Store) SetContextFrom(ctx context.Context, taskID int64, sources []int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_context WHERE task_id = ?`, taskID); err != nil {
			return err
		}
		return setContextFrom(ctx, tx, taskID, sources)
	})
}

// ContextUsers returns the tasks that build on the task, oldest first.
func (s *Store) ContextUsers(ctx context.Context, sourceID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id FROM task_context WHERE source_id = ? ORDER BY task_id`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// setContextFrom links the task to its sources in order, skipping repeats.
// Unknown tasks or the task itself are ErrBadContext.
func setContextFrom(ctx context.Context, tx *sql.Tx, taskID int64, sources []int64) error {
	seen := map[int64]bool{}
	for _, src := range sources {
		if seen[src] {
			continue
		}
		seen[src] = true
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id = ?`, src).Scan(&n); err != nil {
			return err
		}
		if n == 0 || src == taskID {
			return fmt.Errorf("%w: %d", ErrBadContext, src)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_context (task_id, source_id, position) VALUES (?, ?, ?)`,
			taskID, src, len(seen)-1); err != nil {
			return err
		}
	}
	return nil
}

func setFields(ctx context.Context, tx *sql.Tx, taskID int64, fields map[string]string) error {
	for k, v := range fields {
		v = strings.TrimSpace(v)
		var err error
		if v == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM task_fields WHERE task_id = ? AND key = ?`, taskID, k)
		} else {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO task_fields (task_id, key, value) VALUES (?, ?, ?)
				ON CONFLICT(task_id, key) DO UPDATE SET value = excluded.value`, taskID, k, v)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// DueTasks returns tasks whose due time is at or before now and that haven't been reminded yet,
// of those this node made: the node that made a task reminds of it. Fields are not loaded.
func (s *Store) DueTasks(ctx context.Context, now time.Time) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskCols+` FROM tasks
		WHERE reminded_at IS NULL AND due_at IS NOT NULL AND due_at <= ?
			AND node_id = (SELECT node_id FROM sync_node WHERE id = 1) ORDER BY due_at, id`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) MarkReminded(ctx context.Context, id int64, at time.Time) error {
	return affected(s.db.ExecContext(ctx, `UPDATE tasks SET reminded_at = ? WHERE id = ?`, at.UnixMilli(), id))
}

// DeleteTask deletes the task and what is its own. The message starting
// its thread goes with it, unless the thread was a reply to it (anchored):
// that message stays in its channel, unlinked.
func (s *Store) DeleteTask(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := unanchorTx(ctx, tx, id); err != nil {
			return err
		}
		return affected(tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id))
	})
}

// nextPosition is the end of a project's backlog; its parameter is the
// project's id.
const nextPosition = `(SELECT COALESCE(MAX(position), -1) + 1 FROM tasks WHERE project_id = ? AND status = 'backlog' AND archived_at IS NULL)`

// ErrNotInBacklog: only the backlog has a manual order.
var ErrNotInBacklog = errors.New("only a task in the backlog can be moved")

// MoveInBacklog places the task at index among its project's backlog
// (clamped, counted in laneSort) and renumbers the backlog. Tasks with a due
// time still show in due order, so the index matters for the order of the rest.
func (s *Store) MoveInBacklog(ctx context.Context, id int64, index int) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var project int64
		var status string
		var archived bool
		if err := tx.QueryRowContext(ctx, `SELECT project_id, status, archived_at IS NOT NULL FROM tasks WHERE id = ?`, id).
			Scan(&project, &status, &archived); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if status != TaskBacklog || archived {
			return ErrNotInBacklog
		}
		ids, err := backlogIDs(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if index < 0 || index > len(ids) {
			index = len(ids)
		}
		ids = append(ids[:index], append([]int64{id}, ids[index:]...)...)
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, s.ts(), id); err != nil {
			return err
		}
		return renumber(ctx, tx, ids)
	})
}

// backlogIDs returns a project's backlog in laneSort, without exclude.
func backlogIDs(ctx context.Context, tx *sql.Tx, projectID, exclude int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE project_id = ? AND status = 'backlog' AND id != ? AND archived_at IS NULL
		ORDER BY `+laneSort, projectID, exclude)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Task statuses.
const (
	TaskBacklog  = "backlog"   // an idea: nothing happens
	TaskRunning  = "running"   // a workflow or an agent works on it
	TaskNeedsYou = "needs_you" // its workflow waits for the user
	TaskReview   = "review"    // the work is done and waits for Approve
	TaskDone     = "done"      // closed
)

// TaskStatuses are the statuses in the order a list shows them.
var TaskStatuses = []string{TaskNeedsYou, TaskReview, TaskRunning, TaskBacklog, TaskDone}

// ValidTaskStatus tells whether status is one of TaskStatuses.
func ValidTaskStatus(status string) bool { return slices.Contains(TaskStatuses, status) }

// RunTaskStatus is the status of a task whose workflow run is in runStatus.
func RunTaskStatus(runStatus string) string {
	switch runStatus {
	case RunRunning:
		return TaskRunning
	case RunNeedsYou:
		return TaskNeedsYou
	case RunDone:
		return TaskReview
	}
	return TaskBacklog
}

// SetTaskStatus sets the task's status. It returns whether it changed.
func (s *Store) SetTaskStatus(ctx context.Context, id int64, status string) (changed bool, err error) {
	if !ValidTaskStatus(status) {
		return false, fmt.Errorf("unknown status %q", status)
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		changed, err = setTaskStatus(ctx, tx, id, status, s.ts())
		return err
	})
	return changed, err
}

// setTaskStatus sets the task's status; a change restarts the time it counts
// for auto-archive (lane_changed_at), back in the backlog it goes to the
// end, and becoming done ends watching the task and archives its
// notifications.
func setTaskStatus(ctx context.Context, tx *sql.Tx, id int64, status string, now int64) (bool, error) {
	var old string
	var project int64
	err := tx.QueryRowContext(ctx, `SELECT status, project_id FROM tasks WHERE id = ?`, id).Scan(&old, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil || old == status {
		return false, err
	}
	done := status == TaskDone
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET position = CASE WHEN ? = 'backlog' THEN `+nextPosition+` ELSE position END,
		status = ?, lane_changed_at = ?, updated_at = ?, watched = CASE WHEN ? THEN 0 ELSE watched END WHERE id = ?`,
		status, project, status, now, now, done, id); err != nil {
		return false, err
	}
	if done {
		if _, err := tx.ExecContext(ctx, `UPDATE notifications SET archived_at = ?, read_at = COALESCE(read_at, ?)
			WHERE task_id = ? AND archived_at IS NULL`, now, now, id); err != nil {
			return false, err
		}
	}
	return true, nil
}

// SetWatched starts or stops watching the task.
func (s *Store) SetWatched(ctx context.Context, taskID int64, watched bool) error {
	return affected(s.db.ExecContext(ctx, `UPDATE tasks SET watched = ? WHERE id = ?`, boolInt(watched), taskID))
}

func renumber(ctx context.Context, tx *sql.Tx, ids []int64) error {
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET position = ? WHERE id = ?`, i, id); err != nil {
			return err
		}
	}
	return nil
}

// SettleRunningTasks puts the tasks that are running with nothing running on
// them (no workflow under way, no session running) up for review, as after a
// turn; for a restart that cut turns short. It returns how many it moved.
func (s *Store) SettleRunningTasks(ctx context.Context) (int, error) {
	var ids []int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE status = 'running'
			AND NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.task_id = tasks.id AND r.status IN ('running', 'needs_you'))
			AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.task_id = tasks.id AND s.status = 'running')`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		now := s.ts()
		for _, id := range ids {
			if _, err := setTaskStatus(ctx, tx, id, TaskReview, now); err != nil {
				return err
			}
		}
		return nil
	})
	return len(ids), err
}
