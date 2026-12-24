# assistant — agent instructions

Personal workflow app: Go backend + vanilla JS UI embedded in one binary, SQLite storage.

## Rules

- **Minimal dependencies.** Only `modernc.org/sqlite` (pure Go, keeps the binary cgo-free).
  Ask before adding any Go module or any frontend library. No JS build step.
- **Tests decide.** Every change comes with tests; `make test` (gofmt, vet, `go test -race`) must
  be green before anything lands on `main`. CI runs the same on every push.
- Commit and push freely; `main` is not protected. Use a branch for larger changes and merge
  once green.

## Layout

- `cmd/assistant` — config + flags, wiring, HTTP server lifecycle.
- `internal/config` — `~/.assistant/config.json`; new settings get a JSON key and a flag.
- `internal/store` — all SQL. Schema changes go in a **new** entry appended to `migrations`
  in `migrate.go`; never edit an applied migration. **User data must survive every upgrade**:
  migrations carry existing rows over (table rebuilds copy data), never drop data, and come
  with a test that migrates a populated old-schema DB. The DB has a single connection — don't run
  a query while iterating another query's rows.
- `internal/agent` — runs `claude -p --output-format stream-json`; `ParseLine` maps stream
  events to transcript messages. Tests use a fake CLI script, never the real `claude`.
- `internal/app` — behaviour: sessions (start / resume / cancel), workflows (`workflow.go`: Ready,
  steps, the task's status), task statuses after turns, bots (`bots.go`: runs, findings into
  tasks), prompt templates. Lanes,
  transition rules and skill automations are kept in the DB, switched off and unused.
- `internal/cron` — 5-field cron parser.
- `internal/server` — JSON API (`handlers.go`), MCP endpoint (`mcp.go`: each tool maps to an
  API call — new API features usually want a tool too), request guard (`server.go`), embedded UI in
  `web/` (`app.js` is plain DOM code with a tiny `h()` helper — never use `innerHTML` with data).
- `evals/agents` — evals of the Channels agents (`make eval-agents`, its README): real messages given to the
  real `claude`, checked by the tools it calls. Costs money, so not in `make test`. Run it after a change
  to `agents/lead.md` or to the prompts in `internal/app/router.go` and `ready.go`.
