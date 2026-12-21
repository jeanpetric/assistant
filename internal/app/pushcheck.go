package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// The push check (channels phase 5): after a push to the PR of a thread
// with members, the app runs a command (config push_check, a template like a
// workflow command step's, e.g. a checker taking {{.Fields.pull_request}})
// and posts its result in the thread, where the members' attention reads
// it. No model is called for it.

// PushCheckTimeout bounds a push check.
const PushCheckTimeout = 10 * time.Minute

// pushCheckOutput is how much of a failed check's output the thread gets.
const pushCheckOutput = 3000

// checkPush runs the push check on the thread's PR once per head commit.
func (a *App) checkPush(ctx context.Context, taskID int64) {
	if strings.TrimSpace(a.PushCheck) == "" || a.SyncRole == RoleHub {
		return
	}
	task, err := a.Store.Task(ctx, taskID)
	if err != nil || task.ParentID == nil || task.Fields["pull_request"] == "" {
		return
	}
	if _, members, err := a.Store.Membership(ctx, taskID); err != nil || len(members) == 0 {
		return
	}
	out, err := a.gh(ctx, "pr", "view", task.Fields["pull_request"], "--json", "headRefOid", "-q", ".headRefOid")
	sha := strings.TrimSpace(string(out))
	if err != nil || sha == "" {
		log.Printf("task %d: push check: the PR's head: %v", taskID, err)
		return
	}
	a.mu.Lock()
	if a.pushChecks == nil {
		a.pushChecks = map[int64]string{}
	}
	if a.stopping || a.pushChecks[taskID] == sha {
		a.mu.Unlock()
		return
	}
	a.pushChecks[taskID] = sha
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		bg := context.Background()
		line, err := renderCommand(a.PushCheck, task)
		if err != nil {
			a.memberEvent(bg, taskID, fmt.Sprintf("Push check: can't render the command: %v", err))
			return
		}
		cctx, cancel := context.WithTimeout(bg, PushCheckTimeout)
		defer cancel()
		out, code, err := runShell(cctx, a.taskWorkdir(bg, task), line)
		a.memberEvent(bg, taskID, pushCheckResult(line, sha, out, code, err))
	}()
}

// pushCheckResult is the thread's line on a push check: its name (the
// command's first word), the commit, passed or failed with the output's end.
func pushCheckResult(line, sha, out string, code int, err error) string {
	name := strings.Fields(line)[0]
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	head := fmt.Sprintf("%s on `%s`: ", name, short)
	switch {
	case err != nil:
		head += "could not run: " + err.Error()
	case code == 0:
		return head + "passed"
	default:
		head += fmt.Sprintf("failed (exit %d)", code)
	}
	out = strings.TrimSpace(out)
	if r := []rune(out); len(r) > pushCheckOutput {
		out = "…" + string(r[len(r)-pushCheckOutput:])
	}
	if out == "" {
		return head
	}
	return head + "\n\n```\n" + strings.ReplaceAll(out, "```", "'''") + "\n```"
}
