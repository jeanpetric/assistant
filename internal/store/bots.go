package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// A Bot runs a prompt (or a skill's) on a cron in a session without a task
// and reports findings; the app turns each finding with a key the bot never
// reported before into a task of Kind in ProjectID. A bot runs only on the
// node that made it: its session and MCP servers live there.
type Bot struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Prompt         string `json:"prompt"`   // a template; empty when SkillID is set
	SkillID        *int64 `json:"skill_id"` // nil when Prompt is set
	Cron           string `json:"cron"`
	Model          string `json:"model"`
	Workdir        string `json:"workdir"`
	ProjectID      int64  `json:"project_id"`
	Kind           string `json:"kind"`
	Ready          bool   `json:"ready"` // its tasks are made ready at once
	TimeoutMinutes int    `json:"timeout_minutes"`
	Enabled        bool   `json:"enabled"`
	// AllowedTools are tools its session may use past the bot's denials: a
	// tool's name (mcp__assistant__get_board) or a rule (Bash(gh pr view:*)).
	AllowedTools []string `json:"allowed_tools"`
	// CloseTasks lets its runs mark tasks done (report_findings done_tasks).
	CloseTasks bool       `json:"close_tasks"`
	NextRunAt  *time.Time `json:"next_run_at"`
	LastError  string     `json:"last_error"` // the last failed run's, until a run succeeds
	NodeID     int64      `json:"node_id"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// LastRun is its latest run, nil if it never ran.
	LastRun *BotRun `json:"last_run"`
}

// Statuses of a bot run.
const (
	BotRunRunning = "running"
	BotRunOK      = "ok"
	BotRunFailed  = "failed"
)

// DefaultBotTimeout is a bot run's time limit in minutes unless set.
const DefaultBotTimeout = 30

type BotRun struct {
	ID            int64      `json:"id"`
	BotID         int64      `json:"bot_id"`
	SessionID     *int64     `json:"session_id"`
	Status        string     `json:"status"`
	Error         string     `json:"error"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	CostUSD       float64    `json:"cost_usd"` // the session's, while it runs
	NewCount      int        `json:"new_count"`
	ResolvedCount int        `json:"resolved_count"`
	DoneCount     int        `json:"done_count"` // tasks it marked done
	// Report is the JSON of the run's latest report_findings call, empty if none.
	Report string `json:"-"`
}

// A BotFinding is a key a bot reported, with the task made for it; TaskID
// is nil once that task is deleted. The key stays reported for good.
type BotFinding struct {
	ID        int64     `json:"id"`
	BotID     int64     `json:"bot_id"`
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Link      string    `json:"link"`
	TaskID    *int64    `json:"task_id"`
	RunID     int64     `json:"run_id"`
	CreatedAt time.Time `json:"created_at"`
}

// ErrBotRunning: a run of the bot is under way.
var ErrBotRunning = errors.New("the bot is running")

// ---- bots ----

const botCols = `id, name, prompt, skill_id, cron, model, workdir, project_id, kind, ready, timeout_minutes, enabled,
	allowed_tools, close_tasks, next_run_at, last_error, node_id, created_at, updated_at`

func scanBot(sc interface{ Scan(...any) error }) (Bot, error) {
	var b Bot
	var skill, next sql.NullInt64
	var created, updated int64
	var allowed string
	err := sc.Scan(&b.ID, &b.Name, &b.Prompt, &skill, &b.Cron, &b.Model, &b.Workdir, &b.ProjectID, &b.Kind, &b.Ready,
		&b.TimeoutMinutes, &b.Enabled, &allowed, &b.CloseTasks, &next, &b.LastError, &b.NodeID, &created, &updated)
	b.AllowedTools = []string{}
	if allowed != "" {
		b.AllowedTools = strings.Split(allowed, "\n")
	}
	b.SkillID, b.NextRunAt = fromNullID(skill), fromNullMillis(next)
	b.CreatedAt, b.UpdatedAt = fromMillis(created), fromMillis(updated)
	return b, err
}

func (s *Store) queryBots(ctx context.Context, q string, args ...any) ([]Bot, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bot{}
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// withLastRuns sets each bot's LastRun.
func (s *Store) withLastRuns(ctx context.Context, bots []Bot) ([]Bot, error) {
	for i := range bots {
		runs, err := s.queryBotRuns(ctx, `WHERE r.bot_id = ? ORDER BY r.id DESC LIMIT 1`, bots[i].ID)
		if err != nil {
			return nil, err
		}
		if len(runs) > 0 {
			bots[i].LastRun = &runs[0]
		}
	}
	return bots, nil
}

// Bots are all bots by name, with their last runs.
func (s *Store) Bots(ctx context.Context) ([]Bot, error) {
	bots, err := s.queryBots(ctx, `SELECT `+botCols+` FROM bots ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	return s.withLastRuns(ctx, bots)
}

func (s *Store) Bot(ctx context.Context, id int64) (Bot, error) {
	b, err := scanBot(s.db.QueryRowContext(ctx, `SELECT `+botCols+` FROM bots WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	bots, err := s.withLastRuns(ctx, []Bot{b})
	if err != nil {
		return b, err
	}
	return bots[0], nil
}

// DueBots are this node's enabled bots whose next run is at or before now.
// Another node's bots run there.
func (s *Store) DueBots(ctx context.Context, now time.Time) ([]Bot, error) {
	return s.queryBots(ctx, `SELECT `+botCols+` FROM bots
		WHERE enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?
			AND node_id = (SELECT node_id FROM sync_node WHERE id = 1) ORDER BY next_run_at, id`, now.UnixMilli())
}

// SaveBot adds a bot (ID 0), this node's, or saves one; its node and last
// error stay as they are.
func (s *Store) SaveBot(ctx context.Context, b Bot) (Bot, error) {
	now := s.ts()
	if b.ID == 0 {
		id, err := s.insert(ctx, "bots", `INSERT INTO bots (id, name, prompt, skill_id, cron, model, workdir, project_id, kind, ready,
			timeout_minutes, enabled, allowed_tools, close_tasks, next_run_at, node_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT node_id FROM sync_node WHERE id = 1), ?, ?)`,
			b.Name, b.Prompt, b.SkillID, b.Cron, b.Model, b.Workdir, b.ProjectID, b.Kind, boolInt(b.Ready), b.TimeoutMinutes,
			boolInt(b.Enabled), strings.Join(b.AllowedTools, "\n"), boolInt(b.CloseTasks), toNullMillis(b.NextRunAt), now, now)
		if err != nil {
			return b, err
		}
		b.ID = id
	} else {
		err := affected(s.db.ExecContext(ctx, `UPDATE bots SET name = ?, prompt = ?, skill_id = ?, cron = ?, model = ?, workdir = ?,
			project_id = ?, kind = ?, ready = ?, timeout_minutes = ?, enabled = ?, allowed_tools = ?, close_tasks = ?, next_run_at = ?,
			updated_at = ? WHERE id = ?`,
			b.Name, b.Prompt, b.SkillID, b.Cron, b.Model, b.Workdir, b.ProjectID, b.Kind, boolInt(b.Ready), b.TimeoutMinutes,
			boolInt(b.Enabled), strings.Join(b.AllowedTools, "\n"), boolInt(b.CloseTasks), toNullMillis(b.NextRunAt), now, b.ID))
		if err != nil {
			return b, err
		}
	}
	return s.Bot(ctx, b.ID)
}

// SetBotNextRun sets when the bot runs next; nil: never.
func (s *Store) SetBotNextRun(ctx context.Context, id int64, next *time.Time) error {
	return affected(s.db.ExecContext(ctx, `UPDATE bots SET next_run_at = ? WHERE id = ?`, toNullMillis(next), id))
}

// SetBotError sets (or with "", clears) the error the bot shows.
func (s *Store) SetBotError(ctx context.Context, id int64, msg string) error {
	return affected(s.db.ExecContext(ctx, `UPDATE bots SET last_error = ? WHERE id = ?`, msg, id))
}

// DeleteBot deletes the bot with its runs and findings; the tasks and
// sessions they made stay.
func (s *Store) DeleteBot(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM bots WHERE id = ?`, id))
}

// ---- runs ----

const botRunCols = `r.id, r.bot_id, r.session_id, r.status, r.error, r.started_at, r.finished_at,
	CASE WHEN r.status = 'running' THEN COALESCE(s.cost_usd, 0) ELSE r.cost_usd END, r.new_count, r.resolved_count, r.done_count,
	COALESCE(r.report, '')
	FROM bot_runs r LEFT JOIN sessions s ON s.id = r.session_id `

func scanBotRun(sc interface{ Scan(...any) error }) (BotRun, error) {
	var r BotRun
	var sess, finished sql.NullInt64
	var started int64
	err := sc.Scan(&r.ID, &r.BotID, &sess, &r.Status, &r.Error, &started, &finished, &r.CostUSD, &r.NewCount, &r.ResolvedCount, &r.DoneCount, &r.Report)
	r.SessionID, r.StartedAt, r.FinishedAt = fromNullID(sess), fromMillis(started), fromNullMillis(finished)
	return r, err
}

func (s *Store) queryBotRuns(ctx context.Context, where string, args ...any) ([]BotRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+botRunCols+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BotRun{}
	for rows.Next() {
		r, err := scanBotRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// BotRuns are the bot's runs, newest first.
func (s *Store) BotRuns(ctx context.Context, botID int64) ([]BotRun, error) {
	return s.queryBotRuns(ctx, `WHERE r.bot_id = ? ORDER BY r.id DESC`, botID)
}

func (s *Store) BotRun(ctx context.Context, id int64) (BotRun, error) {
	runs, err := s.queryBotRuns(ctx, `WHERE r.id = ?`, id)
	if err != nil {
		return BotRun{}, err
	}
	if len(runs) == 0 {
		return BotRun{}, ErrNotFound
	}
	return runs[0], nil
}

// RunningBotRun is the run of the session under way, ErrNotFound if none.
func (s *Store) RunningBotRun(ctx context.Context, sessionID int64) (BotRun, error) {
	runs, err := s.queryBotRuns(ctx, `WHERE r.session_id = ? AND r.status = 'running'`, sessionID)
	if err != nil {
		return BotRun{}, err
	}
	if len(runs) == 0 {
		return BotRun{}, ErrNotFound
	}
	return runs[0], nil
}

// StartBotRun adds a running run of the bot, ErrBotRunning while one is
// under way.
func (s *Store) StartBotRun(ctx context.Context, botID int64) (BotRun, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var running int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM bot_runs WHERE bot_id = ? AND status = 'running'`, botID).Scan(&running); err != nil {
			return err
		}
		if running > 0 {
			return ErrBotRunning
		}
		var err error
		id, err = s.insertTx(ctx, tx, "bot_runs", `INSERT INTO bot_runs (id, bot_id, status, started_at) VALUES (?, ?, 'running', ?)`, botID, s.ts())
		return err
	})
	if err != nil {
		return BotRun{}, err
	}
	return s.BotRun(ctx, id)
}

func (s *Store) SetBotRunSession(ctx context.Context, runID, sessionID int64) error {
	return affected(s.db.ExecContext(ctx, `UPDATE bot_runs SET session_id = ? WHERE id = ?`, sessionID, runID))
}

// SetBotRunReport keeps the run's latest report_findings call.
func (s *Store) SetBotRunReport(ctx context.Context, runID int64, report string) error {
	return affected(s.db.ExecContext(ctx, `UPDATE bot_runs SET report = ? WHERE id = ? AND status = 'running'`, report, runID))
}

// FinishBotRun ends a running run with status, error and counts; its cost
// is its session's.
func (s *Store) FinishBotRun(ctx context.Context, r BotRun) error {
	return affected(s.db.ExecContext(ctx, `UPDATE bot_runs SET status = ?, error = ?, new_count = ?, resolved_count = ?, done_count = ?, finished_at = ?,
		cost_usd = COALESCE((SELECT cost_usd FROM sessions WHERE id = bot_runs.session_id), 0) WHERE id = ? AND status = 'running'`,
		r.Status, r.Error, r.NewCount, r.ResolvedCount, r.DoneCount, s.ts(), r.ID))
}

// LastOKBotRunStart is when the bot's latest successful run started, nil if none.
func (s *Store) LastOKBotRunStart(ctx context.Context, botID int64) (*time.Time, error) {
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(started_at) FROM bot_runs WHERE bot_id = ? AND status = 'ok'`, botID).Scan(&at)
	return fromNullMillis(at), err
}

// InterruptedBotRuns are this node's bots' runs still marked running: on
// start, none of them is.
func (s *Store) InterruptedBotRuns(ctx context.Context) ([]BotRun, error) {
	return s.queryBotRuns(ctx, `WHERE r.status = 'running' AND r.bot_id IN
		(SELECT id FROM bots WHERE node_id = (SELECT node_id FROM sync_node WHERE id = 1)) ORDER BY r.id`)
}

// ---- findings ----

const botFindingCols = `f.id, f.bot_id, f.key, f.title, f.link, f.task_id, COALESCE(f.run_id, 0), f.created_at FROM bot_findings f `

func (s *Store) queryBotFindings(ctx context.Context, q string, args ...any) ([]BotFinding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+botFindingCols+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BotFinding{}
	for rows.Next() {
		var f BotFinding
		var task sql.NullInt64
		var created int64
		if err := rows.Scan(&f.ID, &f.BotID, &f.Key, &f.Title, &f.Link, &task, &f.RunID, &created); err != nil {
			return nil, err
		}
		f.TaskID, f.CreatedAt = fromNullID(task), fromMillis(created)
		out = append(out, f)
	}
	return out, rows.Err()
}

// BotFindings are every key the bot reported, oldest first.
func (s *Store) BotFindings(ctx context.Context, botID int64) ([]BotFinding, error) {
	return s.queryBotFindings(ctx, `WHERE f.bot_id = ? ORDER BY f.id`, botID)
}

// OpenBotFindings are the bot's findings whose task is there, not archived
// and not done. Nothing stores it: a task back from done is open again, and
// a deleted one's finding is closed for good.
func (s *Store) OpenBotFindings(ctx context.Context, botID int64) ([]BotFinding, error) {
	return s.queryBotFindings(ctx, `JOIN tasks t ON t.id = f.task_id
		WHERE f.bot_id = ? AND t.archived_at IS NULL AND t.status != 'done' ORDER BY f.id`, botID)
}

// AddBotFinding records a key the bot reported; a key it reported before
// fails (UNIQUE).
func (s *Store) AddBotFinding(ctx context.Context, f BotFinding) (BotFinding, error) {
	id, err := s.insert(ctx, "bot_findings", `INSERT INTO bot_findings (id, bot_id, key, title, link, task_id, run_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, f.BotID, f.Key, f.Title, f.Link, f.TaskID, f.RunID, s.ts())
	f.ID = id
	return f, err
}

// TaskStarted says whether anything ran on the task: it left the backlog,
// or a session or workflow ever ran on it.
func (s *Store) TaskStarted(ctx context.Context, taskID int64) (bool, error) {
	var started bool
	err := s.db.QueryRowContext(ctx, `SELECT status != 'backlog'
		OR EXISTS (SELECT 1 FROM sessions WHERE task_id = tasks.id)
		OR EXISTS (SELECT 1 FROM workflow_runs WHERE task_id = tasks.id) FROM tasks WHERE id = ?`, taskID).Scan(&started)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return started, err
}
