package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Soft limits (channels phase 5). A reviewer-fixer pair in a thread is two
// members: one addresses the other (a finding), the other answers (a fix);
// each answer is a round. At the soft limit the channel's @lead decides
// (lead_decisions); at the hard backstop the thread is held.

// Defaults of the limits.
const (
	DefaultCostLimit = 20.0 // dollars a thread may cost before it is held
	BackstopFactor   = 2    // rounds past which a pair holds its thread, × the soft limit
)

// @lead's decisions at a limit.
const (
	DecisionProgress   = "progress"
	DecisionLoop       = "loop"
	DecisionOutOfScope = "out_of_scope"
	DecisionHold       = "hold" // the hard backstop, by the app
)

// ValidDecision tells whether d is a decision @lead or the user may take.
func ValidDecision(d string) bool {
	return d == DecisionProgress || d == DecisionLoop || d == DecisionOutOfScope
}

// TaskLimits are a channel's or thread's own numbers (0: inherit) and, on a
// thread, whether the backstop holds it.
type TaskLimits struct {
	TaskID     int64     `json:"task_id"`
	MaxRounds  int       `json:"max_rounds"`
	CostLimit  float64   `json:"cost_limit"`
	Held       bool      `json:"held"`
	HeldReason string    `json:"held_reason"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// MemberPair is a reviewer-fixer pair in a thread.
type MemberPair struct {
	ThreadID      int64     `json:"thread_id"`
	ReviewerID    int64     `json:"reviewer_id"`
	FixerID       int64     `json:"fixer_id"`
	OpenFindingID *int64    `json:"open_finding_id"`
	Allowed       int       `json:"allowed"` // rounds allowed now; 0: the soft limit
	Paused        bool      `json:"paused"`
	Asked         bool      `json:"asked"` // @lead is deciding
	Rounds        int       `json:"rounds"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// LeadDecision is @lead's (or the backstop's) decision at a pair's limit,
// with the user's override.
type LeadDecision struct {
	ID           int64      `json:"id"`
	ThreadID     int64      `json:"thread_id"`
	ReviewerID   *int64     `json:"reviewer_id"`
	FixerID      *int64     `json:"fixer_id"`
	Rounds       int        `json:"rounds"`
	Decision     string     `json:"decision"`
	MoreRounds   int        `json:"more_rounds"`
	Reason       string     `json:"reason"`
	CostUSD      float64    `json:"cost_usd"`
	SessionID    *int64     `json:"session_id"`
	Override     string     `json:"override"`
	OverriddenAt *time.Time `json:"overridden_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Limits are a task's own numbers; zero ones when it has none.
func (s *Store) Limits(ctx context.Context, taskID int64) (TaskLimits, error) {
	l := TaskLimits{TaskID: taskID}
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT max_rounds, cost_limit, held, held_reason, updated_at FROM task_limits WHERE task_id = ?`, taskID).
		Scan(&l.MaxRounds, &l.CostLimit, &l.Held, &l.HeldReason, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return l, nil
	}
	l.UpdatedAt = fromMillis(updated)
	return l, err
}

// SetLimits saves a task's own numbers and hold.
func (s *Store) SetLimits(ctx context.Context, l TaskLimits) (TaskLimits, error) {
	if l.MaxRounds < 0 || l.CostLimit < 0 {
		return l, AgentError{"limits can't be negative"}
	}
	if !l.Held {
		l.HeldReason = ""
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_limits (task_id, max_rounds, cost_limit, held, held_reason, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET max_rounds = excluded.max_rounds, cost_limit = excluded.cost_limit, held = excluded.held,
		held_reason = excluded.held_reason, updated_at = excluded.updated_at`, l.TaskID, l.MaxRounds, l.CostLimit, boolInt(l.Held), l.HeldReason, s.ts())
	if err != nil {
		return l, err
	}
	return s.Limits(ctx, l.TaskID)
}

// Hold holds a thread (the backstop) or lets it go.
func (s *Store) Hold(ctx context.Context, taskID int64, held bool, reason string) error {
	l, err := s.Limits(ctx, taskID)
	if err != nil {
		return err
	}
	l.Held, l.HeldReason = held, reason
	_, err = s.SetLimits(ctx, l)
	return err
}

// ThreadCost is what a thread has cost: its sessions and its members'
// attention calls.
func (s *Store) ThreadCost(ctx context.Context, taskID int64) (float64, error) {
	var c float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT SUM(cost_usd) FROM sessions WHERE task_id = ?1), 0)
		+ COALESCE((SELECT SUM(cost_usd) FROM member_wakes WHERE task_id = ?1), 0)`, taskID).Scan(&c)
	return c, err
}

const pairCols = `p.thread_id, p.reviewer_id, p.fixer_id, p.open_finding_id, p.allowed, p.paused, p.asked, p.updated_at,
	(SELECT COUNT(*) FROM pair_rounds r WHERE r.thread_id = p.thread_id AND r.reviewer_id = p.reviewer_id AND r.fixer_id = p.fixer_id)`

func scanPair(sc interface{ Scan(...any) error }) (MemberPair, error) {
	var p MemberPair
	var open sql.NullInt64
	var updated int64
	err := sc.Scan(&p.ThreadID, &p.ReviewerID, &p.FixerID, &open, &p.Allowed, &p.Paused, &p.Asked, &updated, &p.Rounds)
	p.OpenFindingID, p.UpdatedAt = fromNullID(open), fromMillis(updated)
	return p, err
}

// Pairs lists a thread's pairs.
func (s *Store) Pairs(ctx context.Context, threadID int64) ([]MemberPair, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pairCols+` FROM member_pairs p WHERE p.thread_id = ? ORDER BY p.updated_at, p.reviewer_id`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemberPair{}
	for rows.Next() {
		p, err := scanPair(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Pair is one pair; ErrNotFound if the two never met in the thread.
func (s *Store) Pair(ctx context.Context, threadID, reviewerID, fixerID int64) (MemberPair, error) {
	p, err := scanPair(s.db.QueryRowContext(ctx, `SELECT `+pairCols+` FROM member_pairs p WHERE p.thread_id = ? AND p.reviewer_id = ? AND p.fixer_id = ?`,
		threadID, reviewerID, fixerID))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// OpenFinding records that the reviewer addressed the fixer in the thread
// (a finding waiting for its fix); a pair already waiting keeps its first.
func (s *Store) OpenFinding(ctx context.Context, threadID, reviewerID, fixerID, messageID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO member_pairs (thread_id, reviewer_id, fixer_id, open_finding_id, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(thread_id, reviewer_id, fixer_id) DO UPDATE SET open_finding_id = COALESCE(open_finding_id, excluded.open_finding_id),
		updated_at = excluded.updated_at`, threadID, reviewerID, fixerID, messageID, s.ts())
	return err
}

// CloseRound records the fixer's answer to the pair's open finding as a
// round and returns the pair with it; ok false when no finding waited.
func (s *Store) CloseRound(ctx context.Context, threadID, reviewerID, fixerID, messageID int64) (MemberPair, bool, error) {
	p, err := s.Pair(ctx, threadID, reviewerID, fixerID)
	if err != nil || p.OpenFindingID == nil || *p.OpenFindingID >= messageID {
		if errors.Is(err, ErrNotFound) {
			err = nil
		}
		return p, false, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.insertTx(ctx, tx, "pair_rounds", `INSERT INTO pair_rounds (id, thread_id, reviewer_id, fixer_id, finding_message_id, fix_message_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, threadID, reviewerID, fixerID, *p.OpenFindingID, messageID, s.ts()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE member_pairs SET open_finding_id = NULL, updated_at = ? WHERE thread_id = ? AND reviewer_id = ? AND fixer_id = ?`,
			s.ts(), threadID, reviewerID, fixerID)
		return err
	})
	if err != nil {
		return p, false, err
	}
	p, err = s.Pair(ctx, threadID, reviewerID, fixerID)
	return p, err == nil, err
}

// SetPair saves a pair's allowed rounds, pause and whether @lead is asked.
func (s *Store) SetPair(ctx context.Context, p MemberPair) error {
	res, err := s.db.ExecContext(ctx, `UPDATE member_pairs SET allowed = ?, paused = ?, asked = ?, updated_at = ? WHERE thread_id = ? AND reviewer_id = ? AND fixer_id = ?`,
		p.Allowed, boolInt(p.Paused), boolInt(p.Asked), s.ts(), p.ThreadID, p.ReviewerID, p.FixerID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AgentHeld tells whether the agent is in a pair of the thread that is
// paused or waits for @lead.
func (s *Store) AgentHeld(ctx context.Context, threadID, agentID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_pairs WHERE thread_id = ?1 AND (reviewer_id = ?2 OR fixer_id = ?2) AND (paused = 1 OR asked = 1)`,
		threadID, agentID).Scan(&n)
	return n > 0, err
}

const decisionCols = `id, thread_id, reviewer_id, fixer_id, rounds, decision, more_rounds, reason, cost_usd, session_id, override, overridden_at, created_at`

func scanDecision(sc interface{ Scan(...any) error }) (LeadDecision, error) {
	var d LeadDecision
	var rev, fix, sess, over sql.NullInt64
	var created int64
	err := sc.Scan(&d.ID, &d.ThreadID, &rev, &fix, &d.Rounds, &d.Decision, &d.MoreRounds, &d.Reason, &d.CostUSD, &sess, &d.Override, &over, &created)
	d.ReviewerID, d.FixerID, d.SessionID, d.CreatedAt = fromNullID(rev), fromNullID(fix), fromNullID(sess), fromMillis(created)
	if over.Valid {
		t := fromMillis(over.Int64)
		d.OverriddenAt = &t
	}
	return d, err
}

// AddDecision logs a decision at a limit.
func (s *Store) AddDecision(ctx context.Context, d LeadDecision) (LeadDecision, error) {
	id, err := s.insert(ctx, "lead_decisions", `INSERT INTO lead_decisions (id, thread_id, reviewer_id, fixer_id, rounds, decision, more_rounds, reason,
		cost_usd, session_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ThreadID, d.ReviewerID, d.FixerID, d.Rounds, d.Decision, d.MoreRounds, d.Reason, d.CostUSD, d.SessionID, s.ts())
	if err != nil {
		return d, err
	}
	return s.Decision(ctx, id)
}

// Decision is one logged decision.
func (s *Store) Decision(ctx context.Context, id int64) (LeadDecision, error) {
	d, err := scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionCols+` FROM lead_decisions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// Decisions lists the decisions in a thread, or in a channel's threads too
// (taskID the channel), newest first.
func (s *Store) Decisions(ctx context.Context, taskID int64) ([]LeadDecision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+decisionCols+` FROM lead_decisions
		WHERE thread_id = ?1 OR thread_id IN (SELECT id FROM tasks WHERE parent_id = ?1) ORDER BY id DESC LIMIT 200`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LeadDecision{}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// OverrideDecision records the user's override of a decision.
func (s *Store) OverrideDecision(ctx context.Context, id int64, override string) (LeadDecision, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE lead_decisions SET override = ?, overridden_at = ? WHERE id = ?`, override, s.ts(), id)
	if err != nil {
		return LeadDecision{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return LeadDecision{}, ErrNotFound
	}
	return s.Decision(ctx, id)
}
