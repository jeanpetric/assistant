package agentfiles

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// pushRetry is how long a failed commit or push waits before the next try.
const pushRetry = time.Minute

// Committer commits the changes of the definitions' files in Dir, made by
// the app or by hand, and pushes them, when Dir is in a git work tree: git
// is the history of the agents, teams and skills.
type Committer struct {
	Dir string
	// Logf reports what was committed and what failed; log.Printf if nil.
	Logf func(format string, args ...any)

	kick   chan struct{}
	seen   string    // the files' signature as last committed
	tried  time.Time // the last try
	failed bool      // the last try failed: again after pushRetry
	unsent bool      // a commit of ours is not pushed yet
}

// NewCommitter is a committer of dir's changes.
func NewCommitter(dir string) *Committer {
	return &Committer{Dir: dir, kick: make(chan struct{}, 1)}
}

func (c *Committer) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
		return
	}
	log.Printf("agents_dir: "+format, args...)
}

// Kick asks for a commit soon (a definition was saved); it doesn't block.
func (c *Committer) Kick() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// Run commits what changed every interval (files edited by hand) and soon
// after a Kick, until ctx ends.
func (c *Committer) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		c.Commit(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.kick:
			// Several saves in a row (a team with its agents) make one commit.
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
}

// Commit commits and pushes the files' changes since the last one. A
// failure is logged and tried again a minute later, or at the next change.
func (c *Committer) Commit(ctx context.Context) {
	files, err := List(c.Dir)
	if err != nil {
		c.logf("%v", err)
		return
	}
	hasAgent := false
	for _, f := range files {
		hasAgent = hasAgent || !strings.Contains(f.Path, "/")
	}
	if !hasAgent {
		return // emptied or not there: never commit everything's deletion
	}
	sig := Signature(files)
	if sig == c.seen && (!c.failed || time.Since(c.tried) < pushRetry) {
		return
	}
	c.seen, c.tried = sig, time.Now()
	err = c.commit(ctx)
	if c.failed = err != nil; c.failed && ctx.Err() == nil {
		c.logf("%v (tried again in a minute)", err)
	}
}

// commit commits only the definitions' files: what else is staged or
// changed in the repository stays as it is.
func (c *Committer) commit(ctx context.Context) error {
	if out, err := c.git(ctx, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		return nil // not in a repository: nothing to commit
	}
	if _, err := c.git(ctx, "add", "-A", "--", "*.md"); err != nil {
		return err
	}
	out, err := c.git(ctx, "diff", "--cached", "--name-status", "--no-renames", "--relative", "--", "*.md")
	if err != nil {
		return err
	}
	if out != "" {
		var changes []string
		for _, line := range strings.Split(out, "\n") {
			status, name, _ := strings.Cut(line, "\t")
			did := "wrote "
			if status == "D" {
				did = "deleted "
			}
			changes = append(changes, did+name)
		}
		msg := "agents: " + strings.Join(changes, ", ")
		if len(msg) > 200 {
			msg = msg[:197] + "..."
		}
		if _, err := c.git(ctx, "commit", "-q", "-m", msg, "--", "*.md"); err != nil {
			return err
		}
		c.logf("%s", strings.Join(changes, "; "))
		c.unsent = true
	}
	if !c.unsent {
		return nil
	}
	if _, err := c.git(ctx, "push", "-q"); err != nil {
		return err
	}
	c.unsent = false
	return nil
}

// git runs git in Dir, never asking for credentials.
func (c *Committer) git(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", c.Dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return strings.TrimSpace(out.String()), err
}
