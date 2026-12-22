package agentfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// TeamsDir and SkillsDir are the subdirectories of the teams' and the
// skills' files.
const (
	TeamsDir  = "teams"
	SkillsDir = "skills"
)

// Syncer keeps the agents and teams in the database and the files in Dir the
// same. Which side changed is told by what this computer last synced
// (store.AgentFileState): a changed file is read in (a new one adds its
// agent, a deleted one deletes it), a changed agent is written out (a
// deleted one deletes its file). When both changed, the file wins. A file
// never synced here wins over the agent of its handle: the files are what
// the computers share; agents with no file yet are written out.
type Syncer struct {
	Store *store.Store
	Dir   string
	// Git commits the directory's changes after a pass that changed
	// something and pushes them, when Dir is in a git work tree.
	Git bool
	// Logf reports what a pass did and what it skipped; log.Printf if nil.
	Logf func(format string, args ...any)

	mu       sync.Mutex // one pass at a time
	kick     chan struct{}
	dirty    bool // changes not yet committed and pushed
	lastPush time.Time
	reported map[string]bool // skipped files' errors logged already
}

// New is a syncer of dir that commits and pushes.
func New(st *store.Store, dir string) *Syncer {
	return &Syncer{Store: st, Dir: dir, Git: true, kick: make(chan struct{}, 1)}
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf("agents_dir: "+format, args...)
}

// Kick asks for a pass soon (an agent or team changed); it doesn't block.
func (s *Syncer) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run syncs every interval (files edited or pulled) and soon after a Kick,
// until ctx ends.
func (s *Syncer) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
			// Several saves in a row (a team with its agents) make one commit.
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
		if _, err := s.Sync(ctx); err != nil {
			s.logf("%v", err)
		}
	}
}

// Result is what a pass did: one line per file synced, and the files it
// skipped with why (a file that can't be read in is left alone, and so is
// its agent).
type Result struct {
	Changes []string
	Skipped []error
}

// errEmptied: the directory looks emptied, so nothing is deleted.
var errEmptied = errors.New("no agent files, though there were: nothing deleted (is a branch without them checked out?)")

// Sync makes one pass, then commits and pushes what changed (see Git).
func (s *Syncer) Sync(ctx context.Context) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.pass(ctx)
	// A file that can't be read in is reported once, not every pass.
	seen := map[string]bool{}
	for _, e := range res.Skipped {
		seen[e.Error()] = true
		if !s.reported[e.Error()] {
			s.logf("skipped %v", e)
		}
	}
	s.reported = seen
	if len(res.Changes) > 0 {
		s.logf("%s", strings.Join(res.Changes, "; "))
		s.dirty = true
	}
	if s.Git && s.dirty && err == nil {
		s.commit(ctx, res.Changes)
	}
	return res, err
}

func hash(b []byte) string {
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// fileOf is the path of a handle's file: @reviewer → reviewer.md.
func fileOf(handle string) string { return strings.TrimPrefix(handle, "@") + ".md" }

// handleOf is the handle a file's name gives, if it is one as written.
func handleOf(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, ".md")
	if !ok || strings.EqualFold(base, "readme") {
		return "", false
	}
	if "@"+base == store.LeadHandle {
		return store.LeadHandle, true
	}
	h, err := store.NormalizeHandle(base)
	return h, err == nil && h == "@"+base
}

// readDir reads the .md files in Dir (sub "") or a subdirectory, by path
// relative to Dir; a missing directory has none. Files whose names valid
// refuses are skipped (want says what they should be), READMEs quietly.
func (s *Syncer) readDir(sub string, valid func(string) bool, want string, res *Result) (map[string][]byte, error) {
	out := map[string][]byte{}
	entries, err := os.ReadDir(filepath.Join(s.Dir, sub))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		rel := path.Join(sub, e.Name())
		if strings.EqualFold(e.Name(), "readme.md") {
			continue
		}
		if !valid(e.Name()) {
			res.Skipped = append(res.Skipped, fmt.Errorf("%s: the name is no %s (lowercase letters, digits and single dashes)", rel, want))
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.Dir, rel))
		if err != nil {
			return nil, err
		}
		out[rel] = raw
	}
	return out, nil
}

// side is one kind of file (agents or teams): its files, the database's
// entries rendered as files, and how to change either.
type side struct {
	files map[string][]byte
	db    map[string][]byte
	// read makes the database what the file says and returns the entry
	// rendered after.
	read func(ctx context.Context, rel string, raw []byte) ([]byte, error)
	// write is what to write for an entry (its rendering, maybe with
	// what the file has that the database can't keep).
	write func(rel string, rendered []byte) []byte
	// remove deletes the file's entry; keep: it stays and its file is
	// written again (@lead).
	remove func(ctx context.Context, rel string) (keep bool, err error)
}

func (s *Syncer) pass(ctx context.Context) (Result, error) {
	var res Result
	states, err := s.Store.AgentFileStates(ctx)
	if err != nil {
		return res, err
	}
	isHandle := func(name string) bool { _, ok := handleOf(name); return ok }
	agentFiles, err := s.readDir("", isHandle, "handle", &res)
	if err != nil {
		return res, err
	}
	if len(agentFiles) == 0 && len(states) > 0 {
		return res, fmt.Errorf("%s: %w", s.Dir, errEmptied)
	}
	teamFiles, err := s.readDir(TeamsDir, isHandle, "handle", &res)
	if err != nil {
		return res, err
	}
	skillFiles, err := s.readDir(SkillsDir, func(name string) bool { return slugRE.MatchString(strings.TrimSuffix(name, ".md")) }, "slug", &res)
	if err != nil {
		return res, err
	}
	// Skills first: agents name them.
	skills, err := s.skillSide(ctx, skillFiles, &res)
	if err != nil {
		return res, err
	}
	if err := s.reconcile(ctx, skills, states, func(rel string) bool { return strings.HasPrefix(rel, SkillsDir+"/") }, &res); err != nil {
		return res, err
	}
	agents, err := s.agentSide(ctx, agentFiles)
	if err != nil {
		return res, err
	}
	if err := s.reconcile(ctx, agents, states, func(rel string) bool { return !strings.Contains(rel, "/") }, &res); err != nil {
		return res, err
	}
	// Teams after agents: they name agents read in just now.
	teams, err := s.teamSide(ctx, teamFiles)
	if err != nil {
		return res, err
	}
	err = s.reconcile(ctx, teams, states, func(rel string) bool { return strings.HasPrefix(rel, TeamsDir+"/") }, &res)
	return res, err
}

// reconcile syncs every path of one side: its files, its entries and what
// was synced (states, those of mine).
func (s *Syncer) reconcile(ctx context.Context, x side, states map[string]store.AgentFileState, mine func(string) bool, res *Result) error {
	paths := map[string]bool{}
	for p := range x.files {
		paths[p] = true
	}
	for p := range x.db {
		paths[p] = true
	}
	for p := range states {
		if mine(p) {
			paths[p] = true
		}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	for _, rel := range sorted {
		file, db := x.files[rel], x.db[rel]
		st, synced := states[rel]
		fileChanged := !synced || hash(file) != st.FileHash
		dbChanged := !synced || hash(db) != st.DBHash
		var err error
		switch {
		case file == nil && db == nil:
			err = s.Store.DeleteAgentFileState(ctx, rel)
		case !fileChanged && !dbChanged:
		case fileChanged && file != nil:
			var after []byte
			if after, err = x.read(ctx, rel, file); err == nil {
				err = s.Store.PutAgentFileState(ctx, store.AgentFileState{Path: rel, FileHash: hash(file), DBHash: hash(after)})
				if err == nil && hash(after) != st.DBHash {
					res.Changes = append(res.Changes, "read "+rel)
				}
			} else {
				res.Skipped = append(res.Skipped, fmt.Errorf("%s: %w", rel, err))
				err = nil
			}
		case fileChanged && synced: // the file was deleted
			var keep bool
			if keep, err = x.remove(ctx, rel); err == nil && !keep {
				err = s.Store.DeleteAgentFileState(ctx, rel)
				res.Changes = append(res.Changes, "deleted "+rel+"'s "+what(rel))
			} else if err == nil {
				err = s.writeFile(ctx, x, rel, db, res)
			}
		case db == nil: // the entry was deleted
			if err = os.Remove(filepath.Join(s.Dir, rel)); err == nil || errors.Is(err, fs.ErrNotExist) {
				err = s.Store.DeleteAgentFileState(ctx, rel)
				res.Changes = append(res.Changes, "deleted "+rel)
			}
		default: // the entry changed or has no file yet
			err = s.writeFile(ctx, x, rel, db, res)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	return nil
}

func what(rel string) string {
	switch {
	case strings.HasPrefix(rel, TeamsDir+"/"):
		return "team"
	case strings.HasPrefix(rel, SkillsDir+"/"):
		return "skill"
	}
	return "agent"
}

func (s *Syncer) writeFile(ctx context.Context, x side, rel string, db []byte, res *Result) error {
	content := x.write(rel, db)
	full := filepath.Join(s.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, full); err != nil {
		return err
	}
	res.Changes = append(res.Changes, "wrote "+rel)
	return s.Store.PutAgentFileState(ctx, store.AgentFileState{Path: rel, FileHash: hash(content), DBHash: hash(db)})
}

// skills maps skill ids and names both ways.
type skills struct {
	byID   map[int64]string
	byName map[string]int64
}

func (s *Syncer) skills(ctx context.Context) (skills, error) {
	xs, err := s.Store.Skills(ctx)
	if err != nil {
		return skills{}, err
	}
	out := skills{byID: map[int64]string{}, byName: map[string]int64{}}
	for _, x := range xs {
		out.byID[x.ID] = x.Name
		out.byName[x.Name] = x.ID
	}
	return out, nil
}

func agentFile(a store.Agent, sk skills) AgentFile {
	names := []string{}
	for _, id := range a.Skills {
		if n, ok := sk.byID[id]; ok {
			names = append(names, n)
		}
	}
	return AgentFile{Handle: a.Handle, Name: a.Name, Role: a.Role, Model: a.Model, Skills: names, CanStartWork: a.CanStartWork,
		Paused: a.Paused, MaxRounds: a.MaxRounds, DailyTurns: a.DailyTurns, Instructions: a.Instructions}
}

func (s *Syncer) agentSide(ctx context.Context, files map[string][]byte) (side, error) {
	sk, err := s.skills(ctx)
	if err != nil {
		return side{}, err
	}
	list, err := s.Store.Agents(ctx)
	if err != nil {
		return side{}, err
	}
	byFile := map[string]store.Agent{}
	db := map[string][]byte{}
	for _, a := range list {
		byFile[fileOf(a.Handle)] = a
		db[fileOf(a.Handle)] = RenderAgent(agentFile(a, sk))
	}
	x := side{files: files, db: db}
	x.read = func(ctx context.Context, rel string, raw []byte) ([]byte, error) {
		h, _ := handleOf(rel)
		f, err := ParseAgent(h, raw)
		if err != nil {
			return nil, err
		}
		a := store.Agent{Handle: h, Name: f.Name, Role: f.Role, Instructions: f.Instructions, Model: f.Model, Skills: []int64{},
			CanStartWork: f.CanStartWork, Paused: f.Paused, MaxRounds: f.MaxRounds, DailyTurns: f.DailyTurns}
		for _, n := range f.Skills {
			if id, ok := sk.byName[n]; ok {
				a.Skills = append(a.Skills, id)
			} // else kept in the file only (see write)
		}
		var saved store.Agent
		if old, ok := byFile[rel]; ok {
			a.ID = old.ID
			saved, err = s.Store.UpdateAgent(ctx, a, store.AgentByFile, nil)
		} else {
			saved, err = s.Store.CreateAgent(ctx, a, store.AgentByFile, nil)
		}
		if err != nil {
			return nil, err
		}
		return RenderAgent(agentFile(saved, sk)), nil
	}
	x.write = func(rel string, rendered []byte) []byte {
		// Skills this computer doesn't have stay in the file.
		old, err := ParseAgent("", files[rel])
		if files[rel] == nil || err != nil {
			return rendered
		}
		a, _ := ParseAgent("", rendered)
		extra := false
		for _, n := range old.Skills {
			if _, ok := sk.byName[n]; !ok && !slices.Contains(a.Skills, n) {
				a.Skills, extra = append(a.Skills, n), true
			}
		}
		if !extra {
			return rendered
		}
		return RenderAgent(a)
	}
	x.remove = func(ctx context.Context, rel string) (bool, error) {
		a, ok := byFile[rel]
		if !ok {
			return false, nil
		}
		if a.ID == store.LeadAgentID {
			return true, nil
		}
		err := s.Store.DeleteAgent(ctx, a.ID)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return false, err
	}
	return x, nil
}

func (s *Syncer) teamSide(ctx context.Context, files map[string][]byte) (side, error) {
	agents, err := s.Store.Agents(ctx)
	if err != nil {
		return side{}, err
	}
	handleByID, idByHandle := map[int64]string{}, map[string]int64{}
	for _, a := range agents {
		handleByID[a.ID], idByHandle[a.Handle] = a.Handle, a.ID
	}
	render := func(t store.Team) []byte {
		hs := []string{}
		for _, id := range t.Agents {
			hs = append(hs, handleByID[id])
		}
		return RenderTeam(TeamFile{Handle: t.Handle, Name: t.Name, MaxRounds: t.MaxRounds, Agents: hs, Playbook: t.Playbook})
	}
	teams, err := s.Store.Teams(ctx)
	if err != nil {
		return side{}, err
	}
	byFile := map[string]store.Team{}
	db := map[string][]byte{}
	for _, t := range teams {
		rel := path.Join(TeamsDir, fileOf(t.Handle))
		byFile[rel], db[rel] = t, render(t)
	}
	x := side{files: files, db: db}
	x.read = func(ctx context.Context, rel string, raw []byte) ([]byte, error) {
		h, _ := handleOf(path.Base(rel))
		f, err := ParseTeam(h, raw)
		if err != nil {
			return nil, err
		}
		t := store.Team{ID: byFile[rel].ID, Handle: h, Name: f.Name, Playbook: f.Playbook, MaxRounds: f.MaxRounds, Agents: []int64{}}
		for _, ah := range f.Agents {
			nh, err := store.NormalizeHandle(ah)
			id, ok := idByHandle[nh]
			if err != nil || !ok {
				return nil, fmt.Errorf("unknown agent %s", ah)
			}
			t.Agents = append(t.Agents, id)
		}
		saved, err := s.Store.SaveTeam(ctx, t)
		if err != nil {
			return nil, err
		}
		return render(saved), nil
	}
	x.write = func(_ string, rendered []byte) []byte { return rendered }
	x.remove = func(ctx context.Context, rel string) (bool, error) {
		t, ok := byFile[rel]
		if !ok {
			return false, nil
		}
		err := s.Store.DeleteTeam(ctx, t.ID)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return false, err
	}
	return x, nil
}

var slugRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Slug is a skill's file name without .md: its name in lowercase letters
// and digits, the rest dashes ("Review: correctness" → review-correctness).
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		} else {
			dash = true
		}
	}
	return b.String()
}

func skillFile(x store.Skill) SkillFile {
	return SkillFile{Name: x.Name, Description: x.Description, Model: x.Model, Artifact: x.Artifact, Body: x.Body}
}

// skillSide: a skill's file is skills/<slug of its name>.md and its name is
// the frontmatter's, so the file's name follows from it. Two skills of one
// slug can't both have a file: the later one is skipped.
func (s *Syncer) skillSide(ctx context.Context, files map[string][]byte, res *Result) (side, error) {
	list, err := s.Store.Skills(ctx)
	if err != nil {
		return side{}, err
	}
	byFile := map[string]store.Skill{}
	db := map[string][]byte{}
	for _, x := range list {
		slug := Slug(x.Name)
		if slug == "" {
			res.Skipped = append(res.Skipped, fmt.Errorf("skill %q: its name has no letters or digits for a file name", x.Name))
			continue
		}
		rel := path.Join(SkillsDir, slug+".md")
		if other, ok := byFile[rel]; ok {
			res.Skipped = append(res.Skipped, fmt.Errorf("skill %q: %s is %q's already; rename one", x.Name, rel, other.Name))
			continue
		}
		byFile[rel], db[rel] = x, RenderSkill(skillFile(x))
	}
	x := side{files: files, db: db}
	x.read = func(ctx context.Context, rel string, raw []byte) ([]byte, error) {
		f, err := ParseSkill(raw)
		if err != nil {
			return nil, err
		}
		if want := path.Join(SkillsDir, Slug(f.Name)+".md"); want != rel {
			return nil, fmt.Errorf("the skill %q belongs in %s", f.Name, want)
		}
		sk := store.Skill{ID: byFile[rel].ID, Name: f.Name, Description: f.Description, Model: f.Model, Artifact: f.Artifact, Body: f.Body}
		if sk.ID == 0 { // a skill of this name differing only in case or punctuation is the same file
			for _, old := range list {
				if old.Name == f.Name {
					sk.ID = old.ID
				}
			}
		}
		saved, err := s.Store.SaveSkill(ctx, sk)
		if err != nil {
			return nil, err
		}
		return RenderSkill(skillFile(saved)), nil
	}
	x.write = func(_ string, rendered []byte) []byte { return rendered }
	x.remove = func(ctx context.Context, rel string) (bool, error) {
		sk, ok := byFile[rel]
		if !ok {
			return false, nil
		}
		err := s.Store.DeleteSkill(ctx, sk.ID)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return false, err
	}
	return x, nil
}
