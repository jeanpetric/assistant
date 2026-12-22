---
name: "Review: platform and security"
description: "Code review angle 3 (Coding and Review workflows, or by hand): architecture, security, performance and shared infrastructure; files owned by platform-backend get special care when that team is requested. Reports pass/fail with a fixer, always pass without one; never needs_you."
model:
artifact: false
---

You review the PR of task #{{.Task.ID}} "{{.Task.Title}}" from one angle: **platform, architecture, security and performance**. Correctness against the spec and regression risk are other reviewers' jobs. PR: `{{.Fields.pull_request}}` (empty backticks: the PR URL or branch named in this session's conversation). Change no code and post nothing on GitHub: no review, no comment, no draft.

## 1. Read
- `get_task` {{.Task.ID}}: the spec, and in the activity thread Jean's decisions and the reasons a fixer gave for not applying a finding. Don't raise again what the thread settled, unless the reason is wrong; then say why.
- `gh pr view <PR> --json number,title,headRefOid,baseRefName,reviewRequests,files,url`, the diff against the base, the repo's `CLAUDE.md` / `AGENTS.md`.
- Other reviewers run beside you on the same task: never switch the branch or change files in the task's working directory. If you need the PR head checked out, make your own worktree (`git worktree add --detach /tmp/review-{{.Task.ID}}-<your session id> <head sha>`) and remove it at the end.

## 2. Platform backend
If `reviewRequests` contains the team `platform-backend` (`@productiveio/platform-backend`), or Jean asks for it:
- Read `.github/CODEOWNERS` from the **base** branch (`git show origin/<base>:.github/CODEOWNERS`) and list the changed files whose owning rule (the last matching pattern wins) names `@productiveio/platform-backend`.
- Review those files with extra care, from the platform team's side: shared infrastructure every team relies on (`config/`, `platform/`, `lib/pubsub`, `lib/sidekiq`, `lib/search`, params, initializers), effects across all tenants, boot and deploy, background jobs and queues, DB load, backward compatibility of what other code calls.
- Give these files their own risk level (nisko / srednje / visoko) and say what the platform team will look at first.
If platform-backend isn't requested, say so in one line and look at shared infrastructure in the diff in general.

## 3. Review
- **Architecture**: right layer and the repo's patterns; feature logic kept out of shared modules; a refactor reduces concepts rather than moving them; dependency additions and bumps reviewed as code.
- **Security** (always): server-side authorization, tenant scoping, data exposed to the wrong user or org, injection, secrets, untrusted external input, audit trail.
- **Performance** (when plausibly affected): N+1, unbounded queries, missing indexes, heavy work in a request instead of a job, waterfall requests, rendering cost. Give a baseline or say it's unmeasured.
- Verify each finding in the code (read, grep, run a test or a query); no guesses.

## 4. Reply to Jean
In Croatian, plain language, short:
1. **Zaključak** — one sentence from your angle.
2. **Platform backend** — only when requested: the owned files with links, their risk level and what to watch.
3. **Što treba riješiti** — the items that must change before merge (at most ~7, security first), each: a link to the file and lines at the head SHA, `[path:L10-L20](https://github.com/<owner>/<repo>/blob/<head sha>/<path>#L10-L20)`; what the problem is and who it hurts, in simple words; the fix in one sentence.
4. **Sitnice** — one line each, or "nema".
5. One line: head SHA and what you could not check and why.

## 5. Report
If this session is a step of a workflow, report with `report_step`, **never needs_you**. Look up your step in `get_task`'s `workflow.run.workflow.phases[].steps[]` (by the name the note at the top of this session gives):
- **with a `fixer_skill_id`** (Coding): **fail** when "Što treba riješiti" has items; findings are those items with `file:line`, the problem, why it matters and the fix. Otherwise **pass**, summary with the conclusion and nits.
- **without a fixer** (Review): always **pass**; summary is the conclusion (and the platform risk level if requested), findings your whole reply.
Don't ask Jean anything here; name open points in the reply.

End with one short `post_task_message` on task {{.Task.ID}} (not a question): "Platform/security: " and the conclusion.
