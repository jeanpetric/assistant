---
name: Fantastic port
description: "Ports an Ember feature into Fantastic by the team's agreed rules: /p-fantastic:port in a worktree, questions on the task thread, plain spec written at the end from the built code, testing proof, draft PR, ci:run once"
model:
artifact: false
---

# Port a feature from Ember to Fantastic

Port the feature this task names from the old Ember app into Fantastic (`productiveio/fantastic-productive`), following the rules the team agreed in #fantastic-development and #work-with-claude (October 2026) and the repo's `AGENTS.md`. The engine is the `/p-fantastic:port` skill; this skill runs it inside an assistant session and **moves the plain spec to the end**: the feature is ported straight from Ember as the reference, and its `.plain` spec is written from the finished code, not through an interview up front.

Talk to the user in Croatian, in product words, never in code.

## 0. Read the task first

- Task #{{.Task.ID}}: **{{.Task.Title}}**. Its brief is above. Run `get_task {{.Task.ID}}` and read the activity thread and the tasks it builds on before anything else; an earlier session may already have started this port.
- Work out the feature from the title and description. If it still matches several Ember features, ask (see *Questions* below).
- Productive task field: `{{.Fields.productive}}`; pull request field: `{{.Fields.pull_request}}` (empty backticks mean unset).

## 1. A worktree, never the main checkout

`~/workspace/productive-fantastic` is usually on a stale branch with local junk in it. All work happens in a worktree:

- **Resuming:** if `knowledge/port/<feature>.md` on origin/master or the task's PR names a `branch`, find its worktree with `git -C ~/workspace/productive-fantastic worktree list` and work there. If it has none, add one on that branch.
- **New:** `git -C ~/workspace/productive-fantastic fetch origin master`, then `git -C ~/workspace/productive-fantastic worktree add --detach ~/workspace/worktrees/fantastic-port-<feature> origin/master`, `npm install` in it. On slice 1 the port's builder creates the branch from `origin/master` there, as `/p-fantastic:port` says.

Every command, subagent and dev server below runs from that worktree. Do not run the full `npm run lint` or the full test suite while another worktree is running it: in October several parallel runs crashed laptops with OOM. Run one Playwright spec by **path** (`acceptance/specs/<name>.spec.ts`), never by bare name: a worktree named after the feature makes the filter match all ~1,200 specs.

## 2. Run `/p-fantastic:port <feature>`, with these overrides

Invoke the skill and follow it: Phase 0 (what is already ported), the map and slice plan, the scope gate, then per slice research → challenge → questions → build → **the user looks at the running screen first** → review. No checks run per slice, and the full gate runs once at the end. Where it says otherwise, these overrides win:

1. **Questions.** This session is non-interactive, so `AskUserQuestion` does not work. Every place the port asks the user something (a Phase 0 match, the Phase 2 scope-and-slice gate, 3c's questions, the 3e checkpoint, a `blocked:` line, "have you tried the finished feature?") becomes one `post_task_message` on task {{.Task.ID}} with `question: true`. Write it in Croatian, at most 4 questions, recommendation first. Then **end the turn**. The answer arrives as your next message: set the doc's `status` before asking, so the next turn knows where it is.
2. **A slice ends without `/clear`.** Once a slice is finished and `status`, `slice` and the INDEX row are written, start its successor in a fresh session yourself. Call `start_session` with `task_id` {{.Task.ID}}, `skill_id` set to this skill's id (`list_skills`, name "Fantastic port"), `workdir` the worktree, and the prompt "Nastavi port <feature>: slice <n+1>". Post one line on the thread and end your turn. Do the same before Phase 4. The app stays up and the next session adopts it through `app_url`.
3. **No `.plain` during the slices.** Do not write or edit `plain/**` until step 3 below. The port doc (sections 2, 8, 10, 13) is the record the spec is later written from, so keep every decision the user makes in section 10 with its date.
4. **Tags are never ported.** Leave them out of the slice plan, the code and the spec.
5. **Phase 4 gets two extra steps before the full gate:** the spec (step 3 below), then the testing proof (step 4).
6. **Phase 5 follows step 5 below.**

## 3. The plain spec, from the built feature

Run this once every slice is finished, before Phase 4's full gate:

1. Find the module (`packages/<m>` the feature lives in), and read `plain/INDEX.md` and `plain/README.md` for its status and the id shape (bare `§N.M`). If a bullet would use another repo's concepts, first fetch that provider's spec and check its open PRs, per `plain/INDEX.md#other-repos-public-specs`.
2. Run `/p-plain:author` with the **built code and the port doc as the source**. Section 2 holds what the feature does, section 10 what was decided, and section 8 what was left out and why. The interview asks only about what neither the code nor the doc settles, never re-asking a decision already in section 10. Those questions go to the thread too (override 1).
3. Give every behavioural bullet its `> spec: §N.M`. Retag the acceptance tests the builder wrote so the id is the leading token of each title, and add a test where a bullet has none. A behaviour the code has and the spec does not mention goes into the spec, not into an addendum.
4. Run the `review-spec` skill on the spec beside the diff. Because you wrote both, the verdict must say it is a self-review.
5. Run `npm run plain-coverage`. If the section's count changed, run `npm run plain-coverage:baseline`, and update `plain/INDEX.md` in the same commit.
6. Note in the PR description that the spec was written from the finished code rather than first. That is the order agreed for ports (#work-with-claude, 30 Oct 2026), the reverse of the repo's spec-first default, and the reviewer should know it.

## 4. Testing proof

Every PR has to show its testing, and the bot blocks the merge until it does (`work/knowledge/processes/testing-proof.md`). After the verifier's browser walk:

- Run `/p-dev:test` against the review deployment or against the local app on api-latest, not only the MSW mock. For a flow, add `/p-dev:pr-demo-video`.
- The PR's Testing section shows screenshots or video of every new screen and flow, and for every write the request that went out. Anything beyond a small change goes in an artifact linked from the description.
- None of these counts as proof: "CI is the check", "not run locally", acceptance tests on the mock alone, a TODO screenshot, a bare review link, or a green CI.

## 5. The PR

- Open it through `/p-dev:open-pr`, **as a draft**. The title is `type: one sentence`, with `feature:`, `fix:`, `update:`, `refactor:` or `chore:`, never `feat:`. Link the port doc. Take the task line from the Productive field above when it is set, and never invent an id or leave `TASK_ID`. The review-deployment box is the user's call: ask about it in the same question as anything else outstanding, and do not wait on it to open the PR.
- Put the PR's URL in the task's `pull_request` field (`update_task`).
- A push runs no CI. Ask the user whether they tried the whole feature on the review link and it works. Then run `npm run ci:run` **once** and watch it with `gh pr checks <n> --required --watch`. Red becomes a finding back to the builder, then `ci:run` again after the fix, never a push to let CI find out.
- Run `gh pr ready` only when CI is green and the user has confirmed. That is what starts the Claude review. Answer every review thread in the thread itself, with a fix or the reason it stays, and leave resolving to the user. Ask for another review (`gh workflow run claude-review.yml -f pr=<n>`) only when a fix adds or changes an ability entry or a gate.
- **Never add the `ready-to-land` label.** Only a person adds it.
- Review here is a product review: a PM or designer tries it on the review link. Say on the thread where to try it.

## 6. Every turn

End every turn with one short `post_task_message` on task {{.Task.ID}}, 1–3 sentences: which slice and phase the port is in, what changed, and what you are waiting on. Questions are posted with `question: true`.
