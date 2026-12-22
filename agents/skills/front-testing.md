---
name: Front testing
description: Live-tests a frontend PR against a running API so that what gets saved is checked, not only what the UI shows. Each scenario ends in save, the write requests, and a reload.
model:
artifact: false
---

# Front testing

Task #{{.Task.ID}} "{{.Task.Title}}" (PR: `{{.Fields.pull_request}}`) has a frontend change that has to be proven against a real running API, locally or on a review environment. This skill says what must be true when the testing is done. How and in what order you get there is your call.

**Why this exists.** On frontend#30565, two live QA rounds with 45 passing scenarios missed a Required bug that the human reviewer found in minutes. The revenue distribution modal checked the end state of all periods together, but saved each period as a separate parallel PATCH, and the API checked each request on its own. A rebalance (one period up, another down) got a 409 on one request while the other saved, so half the change was stored. No scenario had clicked Save on a rebalance and then looked at every request and at the state after reload. The code review had flagged exactly this as an unverified nice-to-have, and it never became a live scenario.

Talk to the user in Croatian. The task's activity thread, the tasks it builds on and any earlier test reports are context you are expected to know.

## First read the rules

Before starting anything, read Jean's own rules in `~/.claude/AGENTS.md`, then the rules of every repo the change touches. His file comes first: where it and a repo's rules disagree (e.g. how services are run), his file wins. The repo rules to read are `AGENTS.md`/`CLAUDE.md`, the knowledge they point to (testing, live-testing, testing proof, local setup) and the tasks this one builds on. They say how the app and the API are run locally or on a review environment, how you log in, what counts as proof of testing and where it goes. Follow them; this skill doesn't repeat them.

They also decide what is under test. Test the UI the PR's change actually reaches, with the real API behind it, and only that: a PR that changes no frontend code needs no live front test, and a UI outside the PR (another repo, an internal tool) is tested only when the task says so.

If the app can't be started the way these rules describe (a service won't boot, a migration fails, secrets are missing), report **needs_you** with the exact error and the command that produced it.

## What must be true when you are done

**The save paths are understood.** For every save path the PR touches (form, modal, editor, bulk action), the report states how many write requests the FE sends, to which endpoints, and whether they go in parallel or in a fixed order. It also states how the API judges each one: per request against the current DB state, or the batch as a whole, and with which status and error code. Every place where the FE's pre-check and the API's checks can disagree is named.

**The scenarios are built to break the change, not to confirm it.** The matrix comes from the API's real behaviour and the request map, not from the PR description, which holds the author's model, and that model is what may be wrong. If you wrote the code, a matrix written by someone who did not read the description (e.g. a subagent given only the API code and the request map) is expected. Beyond happy paths and boundary values, the matrix covers:
- changes that cancel each other out within one save (rebalance, delete + create, create + update, a move between containers),
- for every save that sends more than one request, at least one case where the order of the requests matters,
- data that already breaks the rule before the edit, then edits that make it better, worse or leave it the same,
- flag off, other locales and currencies, and the permissions and org settings the change depends on.

**Every code-review finding has a live verdict.** There is a code review of the PR, either an existing one or one you ran. Every finding in it that could change runtime behaviour has been confirmed or disproved live. "Probably fine" is not a verdict.

**Every scenario is proven by what was stored, not by what the screen showed.** A scenario counts as passed only when all of these hold:
- the save was actually submitted (a banner, warning or disabled button on its own is a UI check: label it that way and pair it with a save on the same data),
- every write request (POST/PATCH/PUT/DELETE) the save sent is listed with its status. A 4xx/5xx among writes while other writes succeed is a partial save and a FAIL, however good the error message looks. Where the FE should block, no write went out at all,
- the state read back after a reload (UI or API) matches what the user meant to save, with expected and actual values written down,
- no new console errors.

**The result is written down and honest.** A report (next to earlier ones, e.g. `output/review-<pr>/TEST-REPORT.md`) holds the request map, the scenario tables (scenario, expected, writes with method/endpoint/status, state after reload, PASS/FAIL, screenshot), each review finding with its live verdict, and what was not tested live and why.

**Reviewers see what was tested.** The proof of testing goes where the repo's rules put it, with the scenario table (scenario, expected, writes with method/endpoint/status, state after reload, PASS/FAIL). No screenshot or proof shows a secret (a token, a login URL). If publishing the proof fails, say so in the step's summary and carry on: the step's verdict depends on the testing, never on where its proof is posted.

**The PR is only called ready when it is.** That means every scenario passed and no review finding is open. Otherwise it stays as it is and the gaps are reported.

**The thread knows.** The task's thread gets the outcome in 1-3 sentences. A decision only the user can make is posted as a question (`question: true`), and the turn ends there.

## As a workflow step

When this session is a step of a workflow, report the outcome with `report_step`:
- **pass**: every scenario passed and no review finding is open; summary with the report's path and where the proof was published (or why it couldn't be). A PR that changes no frontend code: pass with the summary "n/a: the PR changes no frontend code", without testing.
- **fail**: as findings, each failed scenario (what was done, expected vs. actual, the writes and their statuses, the screenshot) and each review finding confirmed live, with the report's path. Front fix fixes them and this step runs again.
- **needs_you**: a decision only the user can make, or the change can't be tested (the app won't start the way these rules describe, with the error).
