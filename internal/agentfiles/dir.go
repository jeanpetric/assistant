package agentfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// TeamsDir and SkillsDir are the subdirectories of the teams' and the
// skills' files.
const (
	TeamsDir  = "teams"
	SkillsDir = "skills"
)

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

// SkillPath is the path of a skill's file, relative to the directory.
func SkillPath(slug string) string { return path.Join(SkillsDir, slug+".md") }

// AgentPath is the path of an agent's file: @reviewer → reviewer.md.
func AgentPath(handle string) string { return strings.TrimPrefix(handle, "@") + ".md" }

// TeamPath is the path of a team's file.
func TeamPath(handle string) string { return path.Join(TeamsDir, AgentPath(handle)) }

// File is a definition's file: its path relative to the directory, and
// what tells whether it changed.
type File struct {
	Path string
	Size int64
	Mod  time.Time
}

// List lists the definition files in dir: the .md files in it, in teams/
// and in skills/, READMEs left out. A missing directory has none.
func List(dir string) ([]File, error) {
	var out []File
	for _, sub := range []string{"", TeamsDir, SkillsDir} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || strings.EqualFold(e.Name(), "readme.md") {
				continue
			}
			full := filepath.Join(dir, sub, e.Name())
			info, err := os.Stat(full)
			if errors.Is(err, fs.ErrNotExist) {
				continue // deleted meanwhile
			}
			if err != nil {
				return nil, err
			}
			out = append(out, File{Path: path.Join(sub, e.Name()), Size: info.Size(), Mod: info.ModTime()})
		}
	}
	return out, nil
}

// Signature changes when a file of the list does.
func Signature(files []File) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "%s %d %d\n", f.Path, f.Size, f.Mod.UnixNano())
	}
	return b.String()
}

// Write writes a definition's file whole (never a half-written one).
func Write(dir, rel string, content []byte) error {
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, full)
}

// Remove deletes a definition's file; one gone already is no error.
func Remove(dir, rel string) error {
	err := os.Remove(filepath.Join(dir, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
