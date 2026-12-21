package store

import (
	"context"
)

// AgentFileState is what this computer last synced with one file in
// agents_dir (task #48): the hash of the file and of the agent or team
// rendered as a file, then. A side whose hash differs has changed since.
type AgentFileState struct {
	Path     string // relative to agents_dir, e.g. reviewer.md, teams/backend.md
	FileHash string
	DBHash   string
}

// AgentFileStates are the files synced so far, by path.
func (s *Store) AgentFileStates(ctx context.Context) (map[string]AgentFileState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, file_hash, db_hash FROM agent_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AgentFileState{}
	for rows.Next() {
		var x AgentFileState
		if err := rows.Scan(&x.Path, &x.FileHash, &x.DBHash); err != nil {
			return nil, err
		}
		out[x.Path] = x
	}
	return out, rows.Err()
}

// PutAgentFileState records a file as synced.
func (s *Store) PutAgentFileState(ctx context.Context, x AgentFileState) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_files (path, file_hash, db_hash) VALUES (?, ?, ?)
		ON CONFLICT (path) DO UPDATE SET file_hash = excluded.file_hash, db_hash = excluded.db_hash`, x.Path, x.FileHash, x.DBHash)
	return err
}

// DeleteAgentFileState forgets a file: neither it nor its agent is left.
func (s *Store) DeleteAgentFileState(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_files WHERE path = ?`, path)
	return err
}
