---
name: Verify check
description: "By hand on any task (e.g. reviewing someone else's PR): runs verify check once and reports the result. Fixes nothing, counts no round, starts no session."
model:
artifact: false
---

Run Jean's deterministic verify checks once and show him the result. This is a look, not a fix: change no code, start no session, count no round.

Pull request field: `{{.Fields.pull_request}}`

1. Target: the PR in the field above. If it is empty (empty backticks), use a PR URL or branch named in this session's conversation; if there is none, reply "verify check: no PR or branch to check" and end your turn.
2. Run, with your own session id (no `--gate`, so it counts no round):

   ```
   verify check --pr <PR URL> --task {{.Task.ID}} --session <your session id> --format agent
   ```

   For a branch use `--branch <branch>` instead of `--pr`. The branch has to be checked out in a local worktree; if exit 3 says it isn't, say so and stop: don't check it out yourself.
3. Reply with the output verbatim, then one line in Croatian: pass or fail, how many findings per rule, the run log path. The `FIX` and "run verify check again" lines in the output are for a coding agent; ignore them.
4. Post the same one line on the task thread (not a question) and end your turn.
5. Rule A waiver: only if Jean explicitly tells you to, run `verify waive --branch <branch> --reason "<his words>" --session <your session id>`, then run step 2 again. Never on your own judgment.
