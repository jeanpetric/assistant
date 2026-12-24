.PHONY: build test run start stop restart reset backup eval-agents

build:
	go build -o assistant ./cmd/assistant

test:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test -race -count=1 ./...

# Gives real moments from the channels to the agents on the real claude and
# checks what they do; costs money. CASE=part-of-an-id, RUNS=5, REV=a git
# revision to take agents/lead.md from.
eval-agents:
	@go run ./evals/agents -runs "$(or $(RUNS),5)" -case "$(CASE)" -rev "$(REV)"

run: build
	./assistant

start: build
	scripts/start.sh

stop:
	scripts/stop.sh

# Rebuild and restart; the database is kept.
restart: build
	scripts/stop.sh
	scripts/start.sh

# Consistent copy of the database into ~/.assistant/backups, safe while the app runs.
backup:
	scripts/backup.sh

# Wipes all data (after a backup); asks for confirmation first.
reset: build
	scripts/reset.sh
	scripts/start.sh
