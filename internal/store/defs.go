package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeanpetric/assistant/internal/agentfiles"
)

// Agents, teams and skills are defined by Markdown files in a directory
// (agents_dir, docs/channels.md), not by the database: every read sees the
// files as they are, a save writes one, and git keeps their history. The
// database only gives each an id, which memberships, sessions, workflows
// and bots refer to: a row in agents, teams or skills with its handle or
// name. The rows' other columns, team_members and agent_revisions are from
// before, kept and unused, but for writing out the files the first time.

type definitions struct {
	mu       sync.Mutex // never taken inside a transaction: loading needs the connection
	dir      string
	exported bool
	sig      string
	files    *defFiles
	reported map[string]bool // problems logged already
}

// defFiles are the files as parsed; never changed once made.
type defFiles struct {
	agents map[string]agentDef // by handle
	teams  map[string]teamDef  // by handle
	skills map[string]skillDef // by slug
}

type agentDef struct {
	agentfiles.AgentFile
	mod time.Time
	rev int64
}

type teamDef struct {
	agentfiles.TeamFile
	mod time.Time
}

type skillDef struct {
	agentfiles.SkillFile
	mod time.Time
}

// defSet is the files with the ids the database gives them.
type defSet struct {
	*defFiles
	agentIDs map[string]int64 // by handle
	teamIDs  map[string]int64 // by handle
	skillIDs map[string]int64 // by name
	handles  map[int64]string // agents' handles by id
	teamsBy  map[int64]string // teams' handles by id
	slugs    map[int64]string // skills' slugs by id
}

// SetAgentsDir makes dir the home of the agents', teams' and skills' files;
// call it before anything reads them. Unset, they are next to the database.
func (s *Store) SetAgentsDir(dir string) {
	s.defs.mu.Lock()
	defer s.defs.mu.Unlock()
	s.defs.dir, s.defs.exported, s.defs.sig, s.defs.files = dir, false, "", nil
}

// LoadDefinitions reads the files; the first time on a computer it writes
// out what only the database has.
func (s *Store) LoadDefinitions(ctx context.Context) error {
	_, err := s.definitions(ctx)
	return err
}

func (s *Store) definitions(ctx context.Context) (*defSet, error) {
	s.defs.mu.Lock()
	defer s.defs.mu.Unlock()
	return s.loadDefs(ctx)
}

// report logs a problem with a file once, until it is another one.
func (d *definitions) report(problems []string) {
	now := map[string]bool{}
	for _, p := range problems {
		now[p] = true
		if !d.reported[p] {
			log.Printf("agents_dir: %s", p)
		}
	}
	d.reported = now
}

// loadDefs reads the files if they changed and finds (or makes) their rows;
// defs.mu is held.
func (s *Store) loadDefs(ctx context.Context) (*defSet, error) {
	if !s.defs.exported {
		if err := s.exportDefs(ctx); err != nil {
			return nil, fmt.Errorf("writing the agents' files: %w", err)
		}
		s.defs.exported = true
	}
	list, err := agentfiles.List(s.defs.dir)
	if err != nil {
		return nil, err
	}
	if sig := agentfiles.Signature(list); s.defs.files == nil || sig != s.defs.sig {
		files, err := s.parseDefs(list)
		if err != nil {
			return nil, err
		}
		s.defs.files, s.defs.sig = files, sig
	}
	return s.identify(ctx, s.defs.files)
}

// parseDefs reads the listed files. One that can't be read as a definition
// is reported and counts as it was before, if it was read since the start.
func (s *Store) parseDefs(list []agentfiles.File) (*defFiles, error) {
	old := s.defs.files
	if old == nil {
		old = &defFiles{}
	}
	out := &defFiles{agents: map[string]agentDef{}, teams: map[string]teamDef{}, skills: map[string]skillDef{}}
	var problems []string
	for _, f := range list {
		raw, err := os.ReadFile(filepath.Join(s.defs.dir, f.Path))
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted meanwhile
		}
		if err != nil {
			return nil, err
		}
		base := strings.TrimSuffix(path.Base(f.Path), ".md")
		if path.Dir(f.Path) == agentfiles.SkillsDir {
			x, err := agentfiles.ParseSkill(raw)
			if err == nil && agentfiles.Slug(x.Name) != base {
				err = fmt.Errorf("the skill %q belongs in %s", x.Name, agentfiles.SkillPath(agentfiles.Slug(x.Name)))
			}
			if err == nil {
				out.skills[base] = skillDef{x, f.Mod}
				continue
			}
			problems = append(problems, fmt.Sprintf("skipped %s: %v", f.Path, err))
			if x, ok := old.skills[base]; ok {
				out.skills[base] = x
			}
			continue
		}
		h, ok := fileHandle(base)
		if !ok {
			problems = append(problems, fmt.Sprintf("skipped %s: the name is no handle (lowercase letters, digits and single dashes)", f.Path))
			continue
		}
		if path.Dir(f.Path) == agentfiles.TeamsDir {
			x, err := agentfiles.ParseTeam(h, raw)
			if err == nil && h == LeadHandle {
				err = AgentError{"@lead is an agent"}
			}
			if err == nil {
				if x.Name == "" {
					x.Name = base
				}
				out.teams[h] = teamDef{x, f.Mod}
				continue
			}
			problems = append(problems, fmt.Sprintf("skipped %s: %v", f.Path, err))
			if x, ok := old.teams[h]; ok {
				out.teams[h] = x
			}
			continue
		}
		x, err := agentfiles.ParseAgent(h, raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("skipped %s: %v", f.Path, err))
			if x, ok := old.agents[h]; ok {
				out.agents[h] = x
			}
			continue
		}
		if x.Name == "" {
			x.Name = base
		}
		out.agents[h] = agentDef{x, f.Mod, contentRevision(raw)}
	}
	for h := range out.teams {
		if _, ok := out.agents[h]; ok {
			problems = append(problems, fmt.Sprintf("skipped %s: an agent has the handle", agentfiles.TeamPath(h)))
			delete(out.teams, h)
		}
	}
	s.defs.report(problems)
	return out, nil
}

// fileHandle is the handle a file's name (without .md) gives, if it is one
// as written.
func fileHandle(base string) (string, bool) {
	if "@"+base == LeadHandle {
		return LeadHandle, true
	}
	h, err := NormalizeHandle(base)
	return h, err == nil && h == "@"+base
}

// contentRevision tells an agent's versions apart; it fits a JSON number.
func contentRevision(raw []byte) int64 {
	sum := sha256.Sum256(raw)
	return int64(binary.BigEndian.Uint64(sum[:8])>>16) | 1
}

// identify finds each definition's row by its handle or name and makes the
// missing ones. A row whose file is gone stays, unseen: the file back (a
// branch without it was checked out), its memberships are too.
func (s *Store) identify(ctx context.Context, files *defFiles) (*defSet, error) {
	set := &defSet{defFiles: files, agentIDs: map[string]int64{}, teamIDs: map[string]int64{}, skillIDs: map[string]int64{},
		handles: map[int64]string{}, teamsBy: map[int64]string{}, slugs: map[int64]string{}}
	rows, err := s.idsByName(ctx, `SELECT id, name FROM skills ORDER BY id`)
	if err != nil {
		return nil, err
	}
	bySlug := map[string]string{} // a row's name by its slug
	for _, name := range slices.Backward(slices.Sorted(maps.Keys(rows))) {
		bySlug[agentfiles.Slug(name)] = name
	}
	for _, slug := range slices.Sorted(maps.Keys(files.skills)) {
		name := files.skills[slug].Name
		id, ok := rows[name]
		if !ok {
			if was, found := bySlug[slug]; found { // its name's case or punctuation changed
				id = rows[was]
				_, err = s.db.ExecContext(ctx, `UPDATE skills SET name = ? WHERE id = ?`, name, id)
			} else {
				now := s.ts()
				id, err = s.insert(ctx, "skills", `INSERT INTO skills (id, name, body, created_at, updated_at) VALUES (?, ?, '', ?, ?)`, name, now, now)
			}
			if err == nil {
				err = s.fileKnown(ctx, agentfiles.SkillPath(slug))
			}
			if err != nil {
				return nil, fmt.Errorf("skill %q: %w", name, err)
			}
		}
		set.skillIDs[name], set.slugs[id] = id, slug
	}
	if rows, err = s.idsByName(ctx, `SELECT id, handle FROM agents`); err != nil {
		return nil, err
	}
	if _, ok := files.agents[LeadHandle]; !ok {
		// @lead is always there: without its file, as the database last had it.
		lead, err := s.legacyAgent(ctx, LeadAgentID)
		if err != nil {
			return nil, err
		}
		own := *files
		own.agents = maps.Clone(files.agents)
		own.agents[LeadHandle] = lead
		set.defFiles = &own
	}
	for _, h := range slices.Sorted(maps.Keys(set.agents)) {
		id, ok := rows[h]
		if !ok {
			now := s.ts()
			if id, err = s.insert(ctx, "agents", `INSERT INTO agents (id, handle, name, created_at, updated_at) VALUES (?, ?, '', ?, ?)`, h, now, now); err == nil {
				err = s.fileKnown(ctx, agentfiles.AgentPath(h))
			}
			if err != nil {
				return nil, fmt.Errorf("agent %s: %w", h, err)
			}
		}
		set.agentIDs[h], set.handles[id] = id, h
	}
	if rows, err = s.idsByName(ctx, `SELECT id, handle FROM teams`); err != nil {
		return nil, err
	}
	for _, h := range slices.Sorted(maps.Keys(files.teams)) {
		id, ok := rows[h]
		if !ok {
			now := s.ts()
			if id, err = s.insert(ctx, "teams", `INSERT INTO teams (id, handle, name, created_at, updated_at) VALUES (?, ?, '', ?, ?)`, h, now, now); err == nil {
				err = s.fileKnown(ctx, agentfiles.TeamPath(h))
			}
			if err != nil {
				return nil, fmt.Errorf("team %s: %w", h, err)
			}
		}
		set.teamIDs[h], set.teamsBy[id] = id, h
	}
	return set, nil
}

func (s *Store) idsByName(ctx context.Context, q string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[name] = id
	}
	return out, rows.Err()
}

// fileKnown notes that a file's definition is the file's from now on: its
// row is never written out (again), so a file deleted stays deleted.
func (s *Store) fileKnown(ctx context.Context, rel string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO agent_files (path, file_hash, db_hash) VALUES (?, '', '')`, rel)
	return err
}

// exportDefs writes a file for every agent, team and skill the database
// still defines (from before the files did) and this computer has not
// written or read one of. A file that is there wins.
func (s *Store) exportDefs(ctx context.Context) error {
	known := map[string]bool{}
	paths, err := s.strings(ctx, `SELECT path FROM agent_files`)
	if err != nil {
		return err
	}
	for _, p := range paths {
		known[p] = true
	}
	export := func(rel string, content []byte) error {
		if _, err := os.Stat(filepath.Join(s.defs.dir, rel)); errors.Is(err, os.ErrNotExist) {
			if err := agentfiles.Write(s.defs.dir, rel, content); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		known[rel] = true
		return s.fileKnown(ctx, rel)
	}
	skills, err := s.legacySkills(ctx)
	if err != nil {
		return err
	}
	for _, x := range skills {
		slug := agentfiles.Slug(x.Name)
		rel := agentfiles.SkillPath(slug)
		if x.Body == "" || known[rel] {
			continue
		}
		if slug == "" {
			log.Printf("agents_dir: skill %q not written out: its name has no letters or digits for a file name", x.Name)
			continue
		}
		if err := export(rel, agentfiles.RenderSkill(x)); err != nil {
			return err
		}
	}
	agents, err := s.idsByName(ctx, `SELECT id, handle FROM agents WHERE name != ''`)
	if err != nil {
		return err
	}
	for _, h := range slices.Sorted(maps.Keys(agents)) {
		if known[agentfiles.AgentPath(h)] {
			continue
		}
		a, err := s.legacyAgent(ctx, agents[h])
		if err != nil {
			return err
		}
		if err := export(agentfiles.AgentPath(h), agentfiles.RenderAgent(a.AgentFile)); err != nil {
			return err
		}
	}
	teams, err := s.idsByName(ctx, `SELECT id, handle FROM teams WHERE name != ''`)
	if err != nil {
		return err
	}
	for _, h := range slices.Sorted(maps.Keys(teams)) {
		if known[agentfiles.TeamPath(h)] {
			continue
		}
		t := agentfiles.TeamFile{Handle: h}
		if err := s.db.QueryRowContext(ctx, `SELECT name, playbook, max_rounds FROM teams WHERE id = ?`, teams[h]).Scan(&t.Name, &t.Playbook, &t.MaxRounds); err != nil {
			return err
		}
		if t.Agents, err = s.strings(ctx, `SELECT a.handle FROM team_members m JOIN agents a ON a.id = m.agent_id
			WHERE m.team_id = ? ORDER BY m.position, a.id`, teams[h]); err != nil {
			return err
		}
		if err := export(agentfiles.TeamPath(h), agentfiles.RenderTeam(t)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var x string
		if err := rows.Scan(&x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// legacySkills are the skills as the database defined them.
func (s *Store) legacySkills(ctx context.Context) ([]agentfiles.SkillFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, description, body, artifact, model FROM skills ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agentfiles.SkillFile
	for rows.Next() {
		var x agentfiles.SkillFile
		if err := rows.Scan(&x.Name, &x.Description, &x.Body, &x.Artifact, &x.Model); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// legacyAgent is an agent as the database defined it.
func (s *Store) legacyAgent(ctx context.Context, id int64) (agentDef, error) {
	var a agentDef
	var skills string
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT handle, name, role, instructions, model, skills, can_start_work, paused, max_rounds, daily_turns, updated_at
		FROM agents WHERE id = ?`, id).Scan(&a.Handle, &a.Name, &a.Role, &a.Instructions, &a.Model, &skills, &a.CanStartWork, &a.Paused,
		&a.MaxRounds, &a.DailyTurns, &updated)
	if err != nil {
		return a, err
	}
	var ids []int64
	_ = json.Unmarshal([]byte(skills), &ids)
	a.Skills = []string{}
	for _, sk := range ids {
		var name string
		err := s.db.QueryRowContext(ctx, `SELECT name FROM skills WHERE id = ?`, sk).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return a, err
		}
		a.Skills = append(a.Skills, name)
	}
	a.mod, a.rev = fromMillis(updated), contentRevision(agentfiles.RenderAgent(a.AgentFile))
	return a, nil
}

// ---- saving; defs.mu is held ----

// skillNames are the names of skill ids, as an agent's file has them.
func (d *defSet) skillNames(ids []int64) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		slug, ok := d.slugs[id]
		if !ok {
			return nil, AgentError{fmt.Sprintf("unknown skill %d", id)}
		}
		out = append(out, d.skills[slug].Name)
	}
	return out, nil
}

// handleFree fails with ErrHandleTaken if an agent or a team other than the
// one now called own has the handle.
func (d *defSet) handleFree(handle, own string) error {
	_, agent := d.agents[handle]
	_, team := d.teams[handle]
	if handle != own && (agent || team) {
		return fmt.Errorf("%s: %w", handle, ErrHandleTaken)
	}
	return nil
}

// agentFile is what to write for an agent: names its file (old) has that
// this computer has no skill of stay.
func (d *defSet) agentFile(a Agent, old agentDef) (agentfiles.AgentFile, error) {
	names, err := d.skillNames(a.Skills)
	if err != nil {
		return agentfiles.AgentFile{}, err
	}
	for _, n := range old.Skills {
		if _, ok := d.skillIDs[n]; !ok && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return agentfiles.AgentFile{Handle: a.Handle, Name: a.Name, Role: a.Role, Model: a.Model, Skills: names, CanStartWork: a.CanStartWork,
		Paused: a.Paused, MaxRounds: a.MaxRounds, DailyTurns: a.DailyTurns, Instructions: a.Instructions}, nil
}

// write writes a definition's file; the next load reads it whatever its
// time and size say.
func (s *Store) writeDef(rel string, content []byte) error {
	s.defs.sig = ""
	return agentfiles.Write(s.defs.dir, rel, content)
}

func (s *Store) removeDef(rel string) error {
	s.defs.sig = ""
	return agentfiles.Remove(s.defs.dir, rel)
}

// renameRow gives an agent's or a team's row its new handle or a skill's
// its new name (tbl and col are constants). A row that has it already, of a
// file deleted since, goes.
func (s *Store) renameRow(ctx context.Context, tbl, col string, id int64, to, rel string) error {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE `+col+` = ? AND id != ?`, to, id); err != nil {
			return err
		}
		return affected(tx.ExecContext(ctx, `UPDATE `+tbl+` SET `+col+` = ? WHERE id = ?`, to, id))
	})
	if err != nil {
		return err
	}
	return s.fileKnown(ctx, rel)
}

// replaceName replaces a name in a list; ok if it was there. An empty new
// name takes it out.
func replaceName(xs []string, from, to string) ([]string, bool) {
	i := slices.Index(xs, from)
	if i < 0 {
		return xs, false
	}
	out := slices.Clone(xs)
	if to == "" {
		return slices.Delete(out, i, i+1), true
	}
	out[i] = to
	return out, true
}
