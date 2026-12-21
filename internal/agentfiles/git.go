package agentfiles

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// pushRetry is how long a failed commit or push waits before the next try.
const pushRetry = time.Minute

// git runs git in Dir, never asking for credentials.
func (s *Syncer) git(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", s.Dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return strings.TrimSpace(out.String()), err
}

// commit commits Dir's changes (only Dir's: what else is staged or changed
// in the repository stays as it is) and pushes the branch. A failure is
// logged and tried again a minute later; the files stay as they are.
func (s *Syncer) commit(ctx context.Context, changes []string) {
	if len(changes) == 0 && time.Since(s.lastPush) < pushRetry {
		return
	}
	s.lastPush = time.Now()
	if out, err := s.git(ctx, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		s.dirty = false // not in a repository: nothing to commit
		return
	}
	if _, err := s.git(ctx, "add", "-A", "--", "."); err != nil {
		s.logf("%v", err)
		return
	}
	if _, err := s.git(ctx, "diff", "--cached", "--quiet", "--", "."); err != nil {
		msg := "agents: " + strings.Join(changes, ", ")
		if len(changes) == 0 {
			msg = "agents: sync"
		}
		if len(msg) > 200 {
			msg = msg[:197] + "..."
		}
		if _, err := s.git(ctx, "commit", "-q", "-m", msg, "--", "."); err != nil {
			s.logf("%v", err)
			return
		}
	}
	if _, err := s.git(ctx, "push", "-q"); err != nil {
		s.logf("%v (tried again in a minute)", err)
		return
	}
	s.dirty = false
}
