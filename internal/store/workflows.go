package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Workflow step types.
const (
	StepSkill   = "skill"   // an agent session on the task with a skill
	StepCommand = "command" // a shell command; its exit code is the verdict
	StepGate    = "gate"    // waits for the user to approve or reject
	// StepConversation is an agent session the user talks with, turn by
	// turn; it passes when the user finishes it (or the agent reports pass).
	StepConversation = "conversation"
)

// Workflow run statuses. A run is active while running or needs_you.
const (
	RunRunning  = "running"
	RunNeedsYou = "needs_you"
	RunDone     = "done"
	RunStopped  = "stopped"
	RunRejected = "rejected"
)

// Workflow step statuses in a run.
const (
	StepPending  = "pending"
	StepRunning  = "running"
	StepPass     = "pass"
	StepFail     = "fail"
	StepNeedsYou = "needs_you"
	StepFixing   = "fixing"
	StepSkipped  = "skipped"
	StepApproved = "approved"
	StepRejected = "rejected"
	StepWaiting  = "waiting" // a conversation waits for the user's message
)

// WorkflowStep is one step of a workflow's phase. ID is stable within the
// definition; SkillID is a skill step's skill, Command a command step's
// template; FixerSkillID, if set, fixes what a failed step found, up to
// MaxRounds times per phase.
type WorkflowStep struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	SkillID        *int64 `json:"skill_id,omitempty"`
	Command        string `json:"command,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	// FailCodes: a command's exit codes that fail the step; another non-zero
	// code needs the user. Empty: every non-zero code fails.
	FailCodes    []int  `json:"fail_codes,omitempty"`
	FixerSkillID *int64 `json:"fixer_skill_id,omitempty"`
	MaxRounds    int    `json:"max_rounds"`
}

// WorkflowPhase is a phase of a workflow: its steps run side by side, and it
// has passed once all of them have.
type WorkflowPhase struct {
	Name  string         `json:"name"`
	Steps []WorkflowStep `json:"steps"`
}

// Workflow is a task kind's workflow: its phases in order. StartLaneID and
// DoneLaneID, the lanes it used to move its task to, are kept but unused.
// Builtin marks the built-in Conversation of a kind without its own.
type Workflow struct {
	ID          int64           `json:"id"`
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	Phases      []WorkflowPhase `json:"phases"`
	StartLaneID *int64          `json:"start_lane_id"`
	DoneLaneID  *int64          `json:"done_lane_id"`
	Builtin     bool            `json:"builtin,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// BuiltinWorkflowName names the workflow of a kind without its own.
const BuiltinWorkflowName = "Conversation"

// BuiltinWorkflow is the workflow of a kind without its own: one phase with
// one conversation step. It is not stored.
func BuiltinWorkflow(kind string) Workflow {
	return Workflow{Kind: kind, Name: BuiltinWorkflowName, Builtin: true, Phases: []WorkflowPhase{
		{Name: BuiltinWorkflowName, Steps: []WorkflowStep{{ID: "conversation", Name: BuiltinWorkflowName, Type: StepConversation}}},
	}}
}

// WorkflowFor is the kind's workflow, or the built-in one if it has none.
func (s *Store) WorkflowFor(ctx context.Context, kind string) (Workflow, error) {
	w, err := s.WorkflowByKind(ctx, kind)
	if errors.Is(err, ErrNotFound) {
		return BuiltinWorkflow(kind), nil
	}
	return w, err
}

// Step finds a step of the workflow by its id; ok false if there is none.
func (w Workflow) Step(phase int, id string) (WorkflowStep, bool) {
	if phase < 0 || phase >= len(w.Phases) {
		return WorkflowStep{}, false
	}
	for _, st := range w.Phases[phase].Steps {
		if st.ID == id {
			return st, true
		}
	}
	return WorkflowStep{}, false
}

type workflowDef struct {
	Phases []WorkflowPhase `json:"phases"`
}

const workflowCols = `id, kind, name, definition, start_lane_id, done_lane_id, created_at, updated_at`

func scanWorkflow(row interface{ Scan(...any) error }) (Workflow, error) {
	var w Workflow
	var def string
	var start, done sql.NullInt64
	var created, updated int64
	if err := row.Scan(&w.ID, &w.Kind, &w.Name, &def, &start, &done, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return w, err
	}
	var d workflowDef
	if err := json.Unmarshal([]byte(def), &d); err != nil {
		return w, err
	}
	w.Phases = d.Phases
	if w.Phases == nil {
		w.Phases = []WorkflowPhase{}
	}
	w.StartLaneID, w.DoneLaneID = fromNullID(start), fromNullID(done)
	w.CreatedAt, w.UpdatedAt = fromMillis(created), fromMillis(updated)
	return w, nil
}

// Workflows lists the workflows in the order of their kinds.
func (s *Store) Workflows(ctx context.Context) ([]Workflow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workflowCols+` FROM workflows
		ORDER BY COALESCE((SELECT position FROM task_kinds k WHERE k.name = workflows.kind), 1e9), kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Workflow{}
	for rows.Next() {
		w, err := scanWorkflow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkflowByKind is the kind's workflow; ErrNotFound if it has none.
func (s *Store) WorkflowByKind(ctx context.Context, kind string) (Workflow, error) {
	return scanWorkflow(s.db.QueryRowContext(ctx, `SELECT `+workflowCols+` FROM workflows WHERE kind = ?`, kind))
}

// SaveWorkflow creates or replaces the workflow of w.Kind.
func (s *Store) SaveWorkflow(ctx context.Context, w Workflow) (Workflow, error) {
	def, err := json.Marshal(workflowDef{Phases: w.Phases})
	if err != nil {
		return w, err
	}
	now := s.ts()
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM workflows WHERE kind = ?`, w.Kind).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = s.insertTx(ctx, tx, "workflows", `INSERT INTO workflows (id, kind, name, definition, start_lane_id, done_lane_id, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, w.Kind, w.Name, string(def), w.StartLaneID, w.DoneLaneID, now, now)
			return err
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE workflows SET name = ?, definition = ?, start_lane_id = ?, done_lane_id = ?, updated_at = ? WHERE id = ?`,
			w.Name, string(def), w.StartLaneID, w.DoneLaneID, now, id)
		return err
	})
	if err != nil {
		return w, err
	}
	return s.WorkflowByKind(ctx, w.Kind)
}

// DeleteWorkflow deletes the kind's workflow; runs keep their copy of it.
func (s *Store) DeleteWorkflow(ctx context.Context, kind string) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM workflows WHERE kind = ?`, kind))
}

// WorkflowRun is a task going through its copy of a workflow (Workflow,
// taken when it started): Phase is the current phase, Round how many times
// its fixers have run in it. NodeID is the node that runs it, alone able to
// go on with it (Owned says this is it).
type WorkflowRun struct {
	ID         int64             `json:"id"`
	TaskID     int64             `json:"task_id"`
	WorkflowID *int64            `json:"workflow_id"`
	Workflow   Workflow          `json:"workflow"`
	Status     string            `json:"status"`
	Phase      int               `json:"phase"`
	Round      int               `json:"round"`
	Reason     string            `json:"reason"`
	NodeID     int64             `json:"node_id"`
	NodeName   string            `json:"node_name"`
	Owned      bool              `json:"owned"`
	Steps      []WorkflowRunStep `json:"steps"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
	FinishedAt *time.Time        `json:"finished_at"`
}

// Active tells whether the run is under way.
func (r WorkflowRun) Active() bool { return r.Status == RunRunning || r.Status == RunNeedsYou }

// Node names the computer the run runs on.
func (r WorkflowRun) Node() string {
	return Session{NodeID: r.NodeID, NodeName: r.NodeName}.Node()
}

// PhaseSteps are the run's steps of a phase, in the definition's order.
func (r WorkflowRun) PhaseSteps(phase int) []WorkflowRunStep {
	var out []WorkflowRunStep
	for _, st := range r.Steps {
		if st.Phase == phase {
			out = append(out, st)
		}
	}
	return out
}

// WorkflowRunStep is a step of a run: how it went the last time it ran.
// Verdict is what its session reported in the turn under way, applied when
// the turn ends.
type WorkflowRunStep struct {
	ID             int64      `json:"id"`
	RunID          int64      `json:"run_id"`
	Phase          int        `json:"phase"`
	StepID         string     `json:"step_id"`
	Status         string     `json:"status"`
	SessionID      *int64     `json:"session_id"`
	FixerSessionID *int64     `json:"fixer_session_id"`
	Verdict        string     `json:"verdict"`
	Summary        string     `json:"summary"`
	Findings       string     `json:"findings"`
	Output         string     `json:"output"`
	ExitCode       *int       `json:"exit_code"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	// SessionDurationMS is how long the step's session worked (its
	// duration_ms), read with the step; 0 without a session.
	SessionDurationMS int64 `json:"session_duration_ms"`
}

// Passed tells whether the step counts as passed.
func (st WorkflowRunStep) Passed() bool {
	return st.Status == StepPass || st.Status == StepSkipped || st.Status == StepApproved
}

type runDef struct {
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	StartLaneID *int64          `json:"start_lane_id"`
	DoneLaneID  *int64          `json:"done_lane_id"`
	Phases      []WorkflowPhase `json:"phases"`
}

// CreateWorkflowRun starts a run of w on the task, on this node, with a
// pending row for each of its steps.
func (s *Store) CreateWorkflowRun(ctx context.Context, taskID int64, w Workflow) (WorkflowRun, error) {
	def, err := json.Marshal(runDef{Name: w.Name, Kind: w.Kind, StartLaneID: w.StartLaneID, DoneLaneID: w.DoneLaneID, Phases: w.Phases})
	if err != nil {
		return WorkflowRun{}, err
	}
	var wid *int64
	if w.ID != 0 {
		wid = &w.ID
	}
	now := s.ts()
	var id int64
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.insertTx(ctx, tx, "workflow_runs", `INSERT INTO workflow_runs (id, task_id, workflow_id, definition, status, node_id, node_name, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, (SELECT node_id FROM sync_node WHERE id = 1), ?, ?, ?)`, taskID, wid, string(def), RunRunning, hostname(), now, now)
		if err != nil {
			return err
		}
		if err := setRunTaskStatus(ctx, tx, id, RunRunning, now); err != nil {
			return err
		}
		for p, ph := range w.Phases {
			for _, st := range ph.Steps {
				if _, err := s.insertTx(ctx, tx, "workflow_steps", `INSERT INTO workflow_steps (id, run_id, phase, step_id, status) VALUES (?, ?, ?, ?, ?)`,
					id, p, st.ID, StepPending); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return WorkflowRun{}, err
	}
	return s.WorkflowRun(ctx, id)
}

const runCols = `id, task_id, workflow_id, definition, status, phase, round, reason, node_id, node_name,
	node_id = (SELECT node_id FROM sync_node WHERE id = 1), created_at, updated_at, finished_at FROM workflow_runs`

func scanRun(row interface{ Scan(...any) error }) (WorkflowRun, error) {
	var r WorkflowRun
	var wid, finished sql.NullInt64
	var def string
	var created, updated int64
	if err := row.Scan(&r.ID, &r.TaskID, &wid, &def, &r.Status, &r.Phase, &r.Round, &r.Reason, &r.NodeID, &r.NodeName, &r.Owned,
		&created, &updated, &finished); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return r, err
	}
	var d runDef
	if err := json.Unmarshal([]byte(def), &d); err != nil {
		return r, err
	}
	r.Workflow = Workflow{Kind: d.Kind, Name: d.Name, Phases: d.Phases, StartLaneID: d.StartLaneID, DoneLaneID: d.DoneLaneID}
	if r.Workflow.Phases == nil {
		r.Workflow.Phases = []WorkflowPhase{}
	}
	if wid.Valid {
		r.Workflow.ID = wid.Int64
	}
	r.WorkflowID = fromNullID(wid)
	r.CreatedAt, r.UpdatedAt, r.FinishedAt = fromMillis(created), fromMillis(updated), fromNullMillis(finished)
	return r, nil
}

// WorkflowRun is a run with its steps.
func (s *Store) WorkflowRun(ctx context.Context, id int64) (WorkflowRun, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` WHERE id = ?`, id))
	if err != nil {
		return r, err
	}
	r.Steps, err = s.runSteps(ctx, id)
	return r, err
}

// LatestWorkflowRun is the task's latest run with its steps; ErrNotFound if
// it has none.
func (s *Store) LatestWorkflowRun(ctx context.Context, taskID int64) (WorkflowRun, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM workflow_runs WHERE task_id = ? ORDER BY id DESC LIMIT 1`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, ErrNotFound
	}
	if err != nil {
		return WorkflowRun{}, err
	}
	return s.WorkflowRun(ctx, id)
}

// ActiveWorkflowRun is the task's run under way; ErrNotFound if none is.
func (s *Store) ActiveWorkflowRun(ctx context.Context, taskID int64) (WorkflowRun, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM workflow_runs WHERE task_id = ? AND status IN (?, ?) ORDER BY id DESC LIMIT 1`,
		taskID, RunRunning, RunNeedsYou).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, ErrNotFound
	}
	if err != nil {
		return WorkflowRun{}, err
	}
	return s.WorkflowRun(ctx, id)
}

// InWorkflow tells whether the task has a run under way.
func (s *Store) InWorkflow(ctx context.Context, taskID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_runs WHERE task_id = ? AND status IN (?, ?)`,
		taskID, RunRunning, RunNeedsYou).Scan(&n)
	return n > 0, err
}

// ActiveWorkflowRuns are the runs under way on this node, without steps.
func (s *Store) ActiveWorkflowRuns(ctx context.Context) ([]WorkflowRun, error) {
	return s.queryRuns(ctx, `SELECT `+runCols+` WHERE status IN (?, ?) AND node_id = (SELECT node_id FROM sync_node WHERE id = 1) ORDER BY id`,
		RunRunning, RunNeedsYou)
}

// LatestWorkflowRuns are each task's latest run, without steps, by task id.
func (s *Store) LatestWorkflowRuns(ctx context.Context) (map[int64]WorkflowRun, error) {
	runs, err := s.queryRuns(ctx, `SELECT `+runCols+` WHERE id IN (SELECT MAX(id) FROM workflow_runs GROUP BY task_id)`)
	if err != nil {
		return nil, err
	}
	out := map[int64]WorkflowRun{}
	for _, r := range runs {
		out[r.TaskID] = r
	}
	return out, nil
}

func (s *Store) queryRuns(ctx context.Context, q string, args ...any) ([]WorkflowRun, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowRun
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateWorkflowRun saves the run's status, phase, round and reason; a run
// that is no longer active gets its finish time.
func (s *Store) UpdateWorkflowRun(ctx context.Context, r WorkflowRun) error {
	now := s.ts()
	var finished sql.NullInt64
	if !r.Active() {
		finished = sql.NullInt64{Int64: now, Valid: true}
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE workflow_runs SET status = ?, phase = ?, round = ?, reason = ?, updated_at = ?,
			finished_at = COALESCE(finished_at, ?) WHERE id = ?`, r.Status, r.Phase, r.Round, r.Reason, now, finished, r.ID)); err != nil {
			return err
		}
		return setRunTaskStatus(ctx, tx, r.ID, r.Status, now)
	})
}

// setRunTaskStatus gives the run's task the status that goes with the run's
// (see RunTaskStatus), unless a later run of the task is under way.
func setRunTaskStatus(ctx context.Context, tx *sql.Tx, runID int64, runStatus string, now int64) error {
	var taskID int64
	var later bool
	err := tx.QueryRowContext(ctx, `SELECT task_id, EXISTS (SELECT 1 FROM workflow_runs o WHERE o.task_id = r.task_id AND o.id > r.id)
		FROM workflow_runs r WHERE id = ?`, runID).Scan(&taskID, &later)
	if err != nil || later {
		return err
	}
	_, err = setTaskStatus(ctx, tx, taskID, RunTaskStatus(runStatus), now)
	return err
}

const stepCols = `id, run_id, phase, step_id, status, session_id, fixer_session_id, verdict, summary, findings, output, exit_code, started_at, finished_at,
	COALESCE((SELECT duration_ms FROM sessions WHERE sessions.id = workflow_steps.session_id), 0)
	FROM workflow_steps`

func scanRunStep(row interface{ Scan(...any) error }) (WorkflowRunStep, error) {
	var st WorkflowRunStep
	var sess, fixer, exit, started, finished sql.NullInt64
	if err := row.Scan(&st.ID, &st.RunID, &st.Phase, &st.StepID, &st.Status, &sess, &fixer, &st.Verdict, &st.Summary, &st.Findings,
		&st.Output, &exit, &started, &finished, &st.SessionDurationMS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return st, err
	}
	st.SessionID, st.FixerSessionID = fromNullID(sess), fromNullID(fixer)
	if exit.Valid {
		code := int(exit.Int64)
		st.ExitCode = &code
	}
	st.StartedAt, st.FinishedAt = fromNullMillis(started), fromNullMillis(finished)
	return st, nil
}

func (s *Store) runSteps(ctx context.Context, runID int64) ([]WorkflowRunStep, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+stepCols+` WHERE run_id = ? ORDER BY phase, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkflowRunStep{}
	for rows.Next() {
		st, err := scanRunStep(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// WorkflowRunStep is one step of a run.
func (s *Store) WorkflowRunStep(ctx context.Context, id int64) (WorkflowRunStep, error) {
	return scanRunStep(s.db.QueryRowContext(ctx, `SELECT `+stepCols+` WHERE id = ?`, id))
}

// UpdateWorkflowRunStep saves everything about a run's step but where it is.
func (s *Store) UpdateWorkflowRunStep(ctx context.Context, st WorkflowRunStep) error {
	var exit sql.NullInt64
	if st.ExitCode != nil {
		exit = sql.NullInt64{Int64: int64(*st.ExitCode), Valid: true}
	}
	return affected(s.db.ExecContext(ctx, `UPDATE workflow_steps SET status = ?, session_id = ?, fixer_session_id = ?, verdict = ?, summary = ?,
		findings = ?, output = ?, exit_code = ?, started_at = ?, finished_at = ? WHERE id = ?`,
		st.Status, st.SessionID, st.FixerSessionID, st.Verdict, st.Summary, st.Findings, st.Output, exit,
		toNullMillis(st.StartedAt), toNullMillis(st.FinishedAt), st.ID))
}

// AnswerWorkflowQuestions marks the questions the task's workflow asked on
// its thread answered.
func (s *Store) AnswerWorkflowQuestions(ctx context.Context, taskID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE task_messages SET answered_at = ? WHERE task_id = ? AND session_id IS NULL AND author = ?
		AND question AND answered_at IS NULL`, s.ts(), taskID, WorkflowAuthor)
	return err
}

// WorkflowAuthor signs the messages a workflow posts on its task's thread.
const WorkflowAuthor = "Workflow"
