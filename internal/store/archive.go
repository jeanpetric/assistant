package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Settings are the app settings edited in the UI.
type Settings struct {
	// Tasks done for ArchiveAfterMinutes get archived; a non-positive
	// duration turns auto-archive off. ArchiveLaneID is from before statuses,
	// kept, unused.
	ArchiveLaneID       *int64 `json:"-"`
	ArchiveAfterMinutes int    `json:"archive_after_minutes"`
	// Working directories agents can be started in, offered as a dropdown:
	// this computer's (local_settings, not synced).
	Workdirs []string `json:"workdirs"`
	// SessionLaneID is from before statuses, kept, unused: a task made for a
	// new agent session (⌥P) is ready.
	SessionLaneID *int64 `json:"-"`
}

// DefaultSessionPrompt, the first session prompt (see SessionPrompt), tells an agent it runs inside the app, so "add a task"
// means a task on this board even when the working directory is another repo.
const DefaultSessionPrompt = `You are running as a session of the "assistant" app: a task board the user drives you from, which you can reach through its MCP tools (create_task, get_task, search_tasks, start_session, ...). ` +
	`This session belongs to the app's project "{{.Project.Name}}" (project_id {{.Project.ID}}){{if .Task.ID}}, on task #{{.Task.ID}} "{{.Task.Title}}"{{end}}; it is session #{{.Session.ID}}. ` +
	`Your working directory ({{.Session.Workdir}}) is only where you run, not where tasks live. ` +
	`When the user asks to add, open, find, move or start a task, they mean a task in the assistant app: use its MCP tools, and for new tasks use project_id {{.Project.ID}} unless they name another project.`

func (s *Store) Settings(ctx context.Context) (Settings, error) {
	var x Settings
	var lane, sessionLane sql.NullInt64
	var dirs string
	err := s.db.QueryRowContext(ctx, `SELECT archive_lane_id, archive_after_minutes, (SELECT workdirs FROM local_settings WHERE id = 1), session_lane_id FROM settings WHERE id = 1`).
		Scan(&lane, &x.ArchiveAfterMinutes, &dirs, &sessionLane)
	if err != nil {
		return x, err
	}
	x.ArchiveLaneID = fromNullID(lane)
	x.SessionLaneID = fromNullID(sessionLane)
	x.Workdirs = []string{}
	return x, json.Unmarshal([]byte(dirs), &x.Workdirs)
}

func (s *Store) SaveSettings(ctx context.Context, x Settings) error {
	if x.Workdirs == nil {
		x.Workdirs = []string{}
	}
	dirs, _ := json.Marshal(x.Workdirs)
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := affected(tx.ExecContext(ctx, `UPDATE local_settings SET workdirs = ? WHERE id = 1`, string(dirs))); err != nil {
			return err
		}
		// The lanes kept from before statuses stay as they are.
		return affected(tx.ExecContext(ctx, `UPDATE settings SET archive_after_minutes = ? WHERE id = 1`, x.ArchiveAfterMinutes))
	})
}

// ArchiveTask takes the task off the board; it keeps its lane. Archiving an
// archived task is a no-op. A channel takes its threads that are not
// archived with it, archived at the same time, so UnarchiveTask brings back
// just those (see docs/channels.md, Archiving a channel).
func (s *Store) ArchiveTask(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var kind string
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT kind, archived_at IS NOT NULL FROM tasks WHERE id = ?`, id).Scan(&kind, &archived)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || archived {
			return err
		}
		now := s.ts()
		if err := archive(ctx, tx, id, now); err != nil || kind != KindChannel {
			return err
		}
		threads, err := idsTx(ctx, tx, `SELECT id FROM tasks WHERE parent_id = ? AND archived_at IS NULL ORDER BY id`, id)
		if err != nil {
			return err
		}
		for _, t := range threads {
			if err := archive(ctx, tx, t, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// idsTx runs a query of ids and returns them, read to the end before the
// caller runs another query (the DB has a single connection).
func idsTx(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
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

func archive(ctx context.Context, tx *sql.Tx, id, now int64) error {
	var project int64
	var archived bool
	err := tx.QueryRowContext(ctx, `SELECT project_id, archived_at IS NOT NULL FROM tasks WHERE id = ?`, id).
		Scan(&project, &archived)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil || archived {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET archived_at = ? WHERE id = ?`, now, id); err != nil {
		return err
	}
	ids, err := backlogIDs(ctx, tx, project, id)
	if err != nil {
		return err
	}
	return renumber(ctx, tx, ids)
}

// UnarchiveTask puts the task back at the end of its lane. Its time in the
// lane starts over, so auto-archive doesn't take it straight back. A channel
// brings back the threads archived with it (at the same time); a thread of
// an archived channel stays archived until its channel is unarchived.
func (s *Store) UnarchiveTask(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var kind string
		var archivedAt sql.NullInt64
		var parent sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT kind, archived_at, parent_id FROM tasks WHERE id = ?`, id).
			Scan(&kind, &archivedAt, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || !archivedAt.Valid {
			return err
		}
		if parent.Valid {
			var name string
			var closed bool
			err := tx.QueryRowContext(ctx, `SELECT title, archived_at IS NOT NULL FROM tasks WHERE id = ?`, parent.Int64).Scan(&name, &closed)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if closed {
				return ChannelError{fmt.Sprintf("its channel #%s is archived: unarchive the channel", name)}
			}
		}
		now := s.ts()
		if err := unarchive(ctx, tx, id, now); err != nil || kind != KindChannel {
			return err
		}
		threads, err := idsTx(ctx, tx, `SELECT id FROM tasks WHERE parent_id = ? AND archived_at = ? ORDER BY id`, id, archivedAt.Int64)
		if err != nil {
			return err
		}
		for _, t := range threads {
			if err := unarchive(ctx, tx, t, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// unarchive puts the archived task id back at the end of its project's
// backlog order.
func unarchive(ctx context.Context, tx *sql.Tx, id, now int64) error {
	var project int64
	if err := tx.QueryRowContext(ctx, `SELECT project_id FROM tasks WHERE id = ?`, id).Scan(&project); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET archived_at = NULL, position = `+nextPosition+`,
		lane_changed_at = ?, updated_at = ? WHERE id = ?`, project, now, now, id)
	return err
}

// ArchivedChannel is the archived channel the task is in: itself, or the
// channel of a thread; ok false when it is in none.
func (s *Store) ArchivedChannel(ctx context.Context, taskID int64) (name string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT c.title FROM tasks t JOIN tasks c ON c.id = CASE WHEN t.kind = 'channel' THEN t.id ELSE t.parent_id END
		WHERE t.id = ? AND c.kind = 'channel' AND c.archived_at IS NOT NULL`, taskID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

// ArchiveStale archives the tasks done at or before cutoff (their status
// last changed then). It returns their ids.
func (s *Store) ArchiveStale(ctx context.Context, cutoff time.Time) ([]int64, error) {
	var ids []int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE status = 'done' AND archived_at IS NULL AND lane_changed_at <= ?
			ORDER BY position, id`, cutoff.UnixMilli())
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
			if err := archive(ctx, tx, id, now); err != nil {
				return err
			}
		}
		return nil
	})
	return ids, err
}
