package agentfiles

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	if err := Write(dir, rel, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

// repo is a clone with a pushed commit and someone's work staged.
func repo(t *testing.T) (remote, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	remote = filepath.Join(t.TempDir(), "remote.git")
	dir = filepath.Join(t.TempDir(), "repo")
	git(t, ".", "init", "-q", "--bare", "-b", "main", remote)
	git(t, ".", "clone", "-q", remote, dir)
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "config", "user.name", "Test")
	git(t, dir, "checkout", "-q", "-b", "main")
	write(t, dir, "code.go", "package x\n")
	git(t, dir, "add", "code.go")
	git(t, dir, "commit", "-q", "-m", "code")
	git(t, dir, "push", "-q", "-u", "origin", "main")
	write(t, dir, "wip.go", "package x\n")
	git(t, dir, "add", "wip.go")
	return remote, dir
}

// Changes of the files, and only them, are committed and pushed: new,
// edited and deleted ones; nothing changed is no commit.
func TestCommitsAndPushes(t *testing.T) {
	remote, dir := repo(t)
	agents := filepath.Join(dir, "agents")
	c := NewCommitter(agents)
	c.Logf = t.Logf
	ctx := context.Background()
	last := func() string { return git(t, remote, "log", "-1", "--format=%s", "main") }
	c.Commit(ctx) // no files yet
	if last() != "code" {
		t.Fatalf("pushed %q", last())
	}
	write(t, agents, "qa.md", "---\n---\n")
	write(t, agents, "skills/fix.md", "---\nname: Fix\n---\n")
	c.Commit(ctx)
	if last() != "agents: wrote qa.md, wrote skills/fix.md" {
		t.Fatalf("pushed %q", last())
	}
	if st := git(t, dir, "status", "--porcelain"); st != "A  wip.go" {
		t.Fatalf("status %q", st)
	}
	write(t, agents, "qa.md", "---\nrole: tests\n---\n")
	os.Remove(filepath.Join(agents, "skills/fix.md"))
	c.Commit(ctx)
	if last() != "agents: wrote qa.md, deleted skills/fix.md" {
		t.Fatalf("pushed %q", last())
	}
	head := git(t, dir, "rev-parse", "HEAD")
	c.Commit(ctx)
	// A directory emptied is never committed.
	os.RemoveAll(agents)
	c.Commit(ctx)
	if git(t, dir, "rev-parse", "HEAD") != head {
		t.Fatal("a commit with nothing to commit, or of an emptied directory")
	}
}

// A push that failed is tried again.
func TestPushRetried(t *testing.T) {
	remote, dir := repo(t)
	agents := filepath.Join(dir, "agents")
	c := NewCommitter(agents)
	c.Logf = t.Logf
	write(t, agents, "qa.md", "---\n---\n")
	os.Rename(remote, remote+".off")
	c.Commit(context.Background())
	os.Rename(remote+".off", remote)
	c.tried = time.Now().Add(-2 * pushRetry)
	c.Commit(context.Background())
	if msg := git(t, remote, "log", "-1", "--format=%s", "main"); msg != "agents: wrote qa.md" {
		t.Fatalf("pushed %q", msg)
	}
}

// Kick commits soon.
func TestRunCommitsOnKick(t *testing.T) {
	remote, dir := repo(t)
	agents := filepath.Join(dir, "agents")
	c := NewCommitter(agents)
	c.Logf = func(string, ...any) {}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx, time.Hour) }()
	defer func() { cancel(); <-done }()
	write(t, agents, "qa.md", "---\n---\n")
	c.Kick()
	for range 200 {
		if git(t, remote, "log", "-1", "--format=%s", "main") == "agents: wrote qa.md" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no commit after the kick")
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Review: correctness": "review-correctness", "PR ready to merge": "pr-ready-to-merge",
		"  Spec--guard!! ": "spec-guard", "Čok": "ok", "!!!": ""} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
