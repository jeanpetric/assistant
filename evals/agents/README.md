# Evals of the Channels agents

An eval is a test of an agent's instructions: a real moment from a channel, given to the real agent,
and a check of what it did. Three parts:

1. **Situation**: the channel, its members and what Jean wrote (`cases.json`).
2. **Run**: the app's own code, in a throwaway copy with an empty database, builds the prompt and routes the
   message, so both `agents/lead.md` and the rules in Go (`ReadyRule`, `leadWork`) are tested as they are in the
   working tree. The agent runs on the real `claude`, and all it has is that copy's tools.
3. **Check**: the tools it called against `expect`. No model judges it.

An agent doesn't always do the same, so each case runs 5 times and the result is e.g. 4/5.

    make eval-agents                          # all cases, 5 times each
    make eval-agents CASE=silent RUNS=1       # cases with "silent" in their id, once
    make eval-agents CASE=silent REV=cd6ee98  # with agents/lead.md from an older commit
    go run ./evals/agents -case silent -runs 1 -prompt   # also show all the agent was given

It costs money (it is printed at the end; on a subscription it counts towards the limits), so `make test`
only tests the runner, with a fake CLI.

## Adding a case

When you correct an agent, that moment is a case. Copy one in `cases.json` and change:

- `message`: what you wrote then, and its id (`sqlite3 -readonly ~/.assistant/assistant.db "select id, body from task_messages order by id desc limit 20"`);
- `expect.must`: calls it has to make. `args` must be equal, `contains` is a part of the text; what you leave out doesn't matter;
- `expect.must_not`: tools it must not call.

Then run it with the instructions from before your correction (`REV=`). If it passes there too, it doesn't
test what you corrected.

## Limits

- Only `@lead`, and only its first turn on a message at the top of a channel with no earlier messages.
- The agent has no files, shell or web, and doesn't get your `CLAUDE.md`, settings or the session prompts you
  added in the app.
- `REV` changes only `lead.md`; the rules in Go are always those of the working tree.
- The app's tools are today's. A request for something built since then may be answered with "that exists".
