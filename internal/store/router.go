package store

import (
	"context"
	"database/sql"
	"errors"
)

// LeadTrigger is the trigger of a channel's @lead sessions (see app's router).
const LeadTrigger = "lead"

// LeadSession is the channel's current @lead session: its latest session
// with the lead trigger that was not handed off; ErrNotFound if none.
func (s *Store) LeadSession(ctx context.Context, channelID int64) (Session, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT s.id FROM sessions s WHERE s.task_id = ? AND s.trigger = ?
		AND NOT EXISTS (SELECT 1 FROM sessions c WHERE c.parent_id = s.id) ORDER BY s.id DESC LIMIT 1`, channelID, LeadTrigger).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	return s.Session(ctx, id)
}

// OpenThreads are the channel's threads not done nor archived, oldest first.
func (s *Store) OpenThreads(ctx context.Context, channelID int64) ([]Task, error) {
	ids, err := s.taskIDs(ctx, `SELECT id FROM tasks WHERE parent_id = ? AND status != ? AND archived_at IS NULL ORDER BY id`, channelID, TaskDone)
	if err != nil {
		return nil, err
	}
	out := make([]Task, 0, len(ids))
	for _, id := range ids {
		t, err := s.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}
