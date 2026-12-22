package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/agentfiles"
)

// Skill is a set of instructions an agent applies: as a workflow's step or
// by hand.
type Skill struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"` // prompt template, like a rule's
	// Artifact keeps the agent's reply to the skill on the task.
	Artifact bool `json:"artifact"`
	// Model runs the skill's turn with this model; empty keeps the session's.
	Model       string            `json:"model"`
	Automations []SkillAutomation `json:"-"` // from before workflows; kept, they no longer run
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

// SkillAutomation runs its skill after an agent turn on a task finishes
// successfully, if the task matches: an empty kind and nil project or lane
// match any. The lane is the one the task is in when the turn ends.
type SkillAutomation struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	ProjectID *int64 `json:"project_id"`
	LaneID    *int64 `json:"lane_id"`
	Enabled   bool   `json:"enabled"`
}

// Artifact is what an agent replied to a skill, kept on the task.
type Artifact struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	SessionID *int64    `json:"session_id"`
	Skill     string    `json:"skill"` // the skill's name at the time
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

var ErrSkillExists = errors.New("a skill with this name already exists")

// ---- skills ----

func (s *Store) querySkills(ctx context.Context, where string, args ...any) ([]Skill, error) {
	set, err := s.definitions(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at FROM skills `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []Skill{}
	for rows.Next() {
		var id, created int64
		if err := rows.Scan(&id, &created); err != nil {
			rows.Close()
			return nil, err
		}
		if slug, ok := set.slugs[id]; ok {
			f := set.skills[slug]
			out = append(out, Skill{ID: id, Name: f.Name, Description: f.Description, Body: f.Body, Artifact: f.Artifact, Model: f.Model,
				CreatedAt: fromMillis(created), UpdatedAt: f.mod})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Automations are read after the rows are closed: the DB has one connection.
	for i := range out {
		if out[i].Automations, err = s.skillAutomations(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Skills lists the skills by name, each with its automations.
func (s *Store) Skills(ctx context.Context) ([]Skill, error) {
	return s.querySkills(ctx, `ORDER BY name, id`)
}

func (s *Store) Skill(ctx context.Context, id int64) (Skill, error) {
	xs, err := s.querySkills(ctx, `WHERE id = ?`, id)
	if err != nil {
		return Skill{}, err
	}
	if len(xs) == 0 {
		return Skill{}, ErrNotFound
	}
	return xs[0], nil
}

func (s *Store) skillAutomations(ctx context.Context, skillID int64) ([]SkillAutomation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, project_id, lane_id, enabled FROM skill_automations
		WHERE skill_id = ? ORDER BY id`, skillID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillAutomation{}
	for rows.Next() {
		var x SkillAutomation
		var project, lane sql.NullInt64
		var enabled int
		if err := rows.Scan(&x.ID, &x.Kind, &project, &lane, &enabled); err != nil {
			return nil, err
		}
		x.ProjectID, x.LaneID, x.Enabled = fromNullID(project), fromNullID(lane), enabled == 1
		out = append(out, x)
	}
	return out, rows.Err()
}

// SaveSkill creates (ID 0) or updates a skill: its file, named by its name's
// slug. A new skill gets its automations; an update keeps the saved ones.
// Automations, from before workflows, no longer run.
func (s *Store) SaveSkill(ctx context.Context, x Skill) (Skill, error) {
	id, err := s.saveSkill(ctx, x)
	if err != nil {
		return x, err
	}
	s.agentsChanged()
	return s.Skill(ctx, id)
}

func (s *Store) saveSkill(ctx context.Context, x Skill) (int64, error) {
	x.Name = strings.TrimSpace(x.Name)
	slug := agentfiles.Slug(x.Name)
	if slug == "" {
		return 0, AgentError{"a skill's name needs a letter a-z or a digit: its file is named by it"}
	}
	s.defs.mu.Lock()
	defer s.defs.mu.Unlock()
	set, err := s.loadDefs(ctx)
	if err != nil {
		return 0, err
	}
	old := ""
	if x.ID != 0 {
		var ok bool
		if old, ok = set.slugs[x.ID]; !ok {
			return 0, ErrNotFound
		}
	}
	if _, taken := set.skills[slug]; taken && slug != old {
		return 0, ErrSkillExists
	}
	rel := agentfiles.SkillPath(slug)
	f := agentfiles.SkillFile{Name: x.Name, Description: strings.TrimSpace(x.Description), Model: x.Model, Artifact: x.Artifact, Body: x.Body}
	if err := s.writeDef(rel, agentfiles.RenderSkill(f)); err != nil {
		return 0, err
	}
	if x.ID == 0 {
		if set, err = s.loadDefs(ctx); err != nil {
			return 0, err
		}
		id := set.skillIDs[x.Name]
		for _, a := range x.Automations {
			_, err := s.insert(ctx, "skill_automations", `INSERT INTO skill_automations (id, skill_id, kind, project_id, lane_id, enabled)
				VALUES (?, ?, ?, ?, ?, ?)`, id, a.Kind, a.ProjectID, a.LaneID, boolInt(a.Enabled))
			if err != nil {
				return 0, err
			}
		}
		return id, nil
	}
	was := set.skills[old].Name
	if was == x.Name {
		return x.ID, nil
	}
	if err := s.renameRow(ctx, "skills", "name", x.ID, x.Name, rel); err != nil {
		if slug != old {
			err = errors.Join(err, s.removeDef(rel))
		}
		return 0, err
	}
	if slug != old {
		if err := s.removeDef(agentfiles.SkillPath(old)); err != nil {
			return 0, err
		}
	}
	for h, a := range s.defs.files.agents { // the agents' files name their skills
		if xs, ok := replaceName(a.Skills, was, x.Name); ok {
			a.Skills = xs
			if err := s.writeDef(agentfiles.AgentPath(h), agentfiles.RenderAgent(a.AgentFile)); err != nil {
				return 0, err
			}
		}
	}
	return x.ID, nil
}

// DeleteSkill removes a skill, its file and its name in the agents' files.
func (s *Store) DeleteSkill(ctx context.Context, id int64) error {
	if err := s.deleteSkill(ctx, id); err != nil {
		return err
	}
	s.agentsChanged()
	return nil
}

func (s *Store) deleteSkill(ctx context.Context, id int64) error {
	s.defs.mu.Lock()
	defer s.defs.mu.Unlock()
	set, err := s.loadDefs(ctx)
	if err != nil {
		return err
	}
	slug, ok := set.slugs[id]
	if !ok {
		return ErrNotFound
	}
	if err := s.removeDef(agentfiles.SkillPath(slug)); err != nil {
		return err
	}
	for h, a := range s.defs.files.agents {
		if xs, ok := replaceName(a.Skills, set.skills[slug].Name, ""); ok {
			a.Skills = xs
			if err := s.writeDef(agentfiles.AgentPath(h), agentfiles.RenderAgent(a.AgentFile)); err != nil {
				return err
			}
		}
	}
	return affected(s.db.ExecContext(ctx, `DELETE FROM skills WHERE id = ?`, id))
}

// ---- artifacts ----

func (s *Store) AddArtifact(ctx context.Context, x Artifact) (Artifact, error) {
	now := s.ts()
	id, err := s.insert(ctx, "artifacts", `INSERT INTO artifacts (id, task_id, session_id, skill, content, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		x.TaskID, x.SessionID, x.Skill, x.Content, now)
	if err != nil {
		return x, err
	}
	x.ID = id
	x.CreatedAt = fromMillis(now)
	return x, nil
}

// Artifacts lists the task's artifacts, newest first.
func (s *Store) Artifacts(ctx context.Context, taskID int64) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_id, session_id, skill, content, created_at FROM artifacts
		WHERE task_id = ? ORDER BY id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		var x Artifact
		var sess sql.NullInt64
		var created int64
		if err := rows.Scan(&x.ID, &x.TaskID, &sess, &x.Skill, &x.Content, &created); err != nil {
			return nil, err
		}
		x.SessionID, x.CreatedAt = fromNullID(sess), fromMillis(created)
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) DeleteArtifact(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM artifacts WHERE id = ?`, id))
}
