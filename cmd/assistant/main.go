// Command assistant serves a local kanban board for tasks and AI agent sessions.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/agentfiles"
	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/config"
	"github.com/jeanpetric/assistant/internal/server"
	"github.com/jeanpetric/assistant/internal/store"
	"github.com/jeanpetric/assistant/internal/syncauth"
	"github.com/jeanpetric/assistant/internal/syncclient"
)

func main() {
	home, _ := os.UserHomeDir()
	configPath := flag.String("config", filepath.Join(home, ".assistant", "config.json"), "JSON config file (created with defaults if missing)")
	var f config.Config
	flag.IntVar(&f.Port, "port", 0, "port on 127.0.0.1 (config: port, default 6767)")
	flag.StringVar(&f.DB, "db", "", "SQLite database file (config: db)")
	flag.StringVar(&f.Claude, "claude", "", "claude CLI binary (config: claude)")
	flag.StringVar(&f.ClaudeArgs, "claude-args", "", "extra arguments for every claude run, space separated, e.g. \"--model opus\" (config: claude_args)")
	flag.StringVar(&f.Gemini, "gemini", "", "gemini CLI binary (config: gemini)")
	flag.StringVar(&f.GeminiArgs, "gemini-args", "", "extra arguments for every gemini run, space separated (config: gemini_args)")
	flag.StringVar(&f.Workdir, "workdir", "", "default working directory for agent sessions (config: workdir)")
	flag.StringVar(&f.Agent, "agent", "", "default agent for new sessions: "+strings.Join(agent.Agents, ", ")+" (config: agent)")
	flag.StringVar(&f.Mode, "mode", "", "default permission mode: "+strings.Join(agent.Modes, ", ")+" (config: mode)")
	flag.StringVar(&f.SyncListen, "sync-listen", "", "address to serve /sync/* on as the sync hub, e.g. 127.0.0.1:6768; empty: not a hub (config: sync_listen)")
	flag.StringVar(&f.SyncServer, "sync-server", "", "sync hub to keep this node in sync with, e.g. https://assistant.example.com; empty: no sync (config: sync_server)")
	flag.StringVar(&f.SyncKey, "sync-key", "", "Ed25519 key signing sync requests, created if missing (config: sync_key)")
	flag.StringVar(&f.SlackTokenFile, "slack-token-file", "", "file holding the Slack bot token; missing or empty: Slack off (config: slack_token_file)")
	flag.StringVar(&f.SlackAppTokenFile, "slack-app-token-file", "", "file holding the Slack app-level token (xapp-…) for Socket Mode; missing or empty: polling (config: slack_app_token_file)")
	flag.StringVar(&f.Tmux, "tmux", "", "tmux binary claude sessions on tasks run in, each in its own tmux session; \"\" (config only) runs them with claude -p (config: tmux)")
	flag.IntVar(&f.IdleMinutes, "idle-minutes", 0, "stop a tmux session's claude after this many minutes without a turn; 0 never (config: idle_minutes, default 30)")
	flag.StringVar(&f.Terminal, "terminal", "", "terminal app \"Open in terminal\" uses: Terminal, iTerm or Ghostty (config: terminal)")
	flag.StringVar(&f.AgentsDir, "agents-dir", "", "directory of the agents', teams' and skills' files, committed and pushed when in a git repository; empty: agents/ next to the database (config: agents_dir)")
	flag.StringVar(&f.PushCheck, "push-check", "", "command run after a push to the PR of a channel's thread with members, e.g. a checker taking {{.Fields.pull_request}} (config: push_check)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: assistant [flags]\n       assistant [flags] sync <command> (assistant sync for the commands)\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	// A claude hook in a tmux session: its input goes to the events file, and
	// after a tool call it brings the messages that came meanwhile.
	if flag.Arg(0) == "hook" && flag.NArg() == 2 {
		if err := agent.RunHook(flag.Arg(1), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "assistant hook:", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load(*configPath, home)
	if err != nil {
		log.Fatal(err)
	}
	// Flags given on the command line win over the config file.
	flag.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "port":
			cfg.Port = f.Port
		case "db":
			cfg.DB = f.DB
		case "claude":
			cfg.Claude = f.Claude
		case "claude-args":
			cfg.ClaudeArgs = f.ClaudeArgs
		case "gemini":
			cfg.Gemini = f.Gemini
		case "gemini-args":
			cfg.GeminiArgs = f.GeminiArgs
		case "workdir":
			cfg.Workdir = f.Workdir
		case "agent":
			cfg.Agent = f.Agent
		case "mode":
			cfg.Mode = f.Mode
		case "sync-listen":
			cfg.SyncListen = f.SyncListen
		case "sync-server":
			cfg.SyncServer = f.SyncServer
		case "sync-key":
			cfg.SyncKey = f.SyncKey
		case "slack-token-file":
			cfg.SlackTokenFile = f.SlackTokenFile
		case "slack-app-token-file":
			cfg.SlackAppTokenFile = f.SlackAppTokenFile
		case "tmux":
			cfg.Tmux = f.Tmux
		case "idle-minutes":
			cfg.IdleMinutes = f.IdleMinutes
		case "terminal":
			cfg.Terminal = f.Terminal
		case "push-check":
			cfg.PushCheck = f.PushCheck
		case "agents-dir":
			cfg.AgentsDir = config.ExpandHome(f.AgentsDir, home)
		}
	})
	if flag.Arg(0) == "sync" {
		if err := runSync(context.Background(), cfg, *configPath, flag.Args()[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "assistant sync:", err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	// Always loopback: agents run with your permissions.
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)

	if err := os.MkdirAll(filepath.Dir(cfg.DB), 0o700); err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	agentsDir := cfg.AgentsDir
	if agentsDir == "" {
		agentsDir = filepath.Join(filepath.Dir(cfg.DB), "agents")
	}
	st.SetAgentsDir(agentsDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := st.MarkInterrupted(ctx); err != nil {
		log.Fatal(err)
	}

	claude := agent.Runner(agent.ClaudeRunner{Command: cfg.Claude, ExtraArgs: strings.Fields(cfg.ClaudeArgs)})
	tmux, err := tmuxRunner(cfg, claude)
	if err != nil {
		log.Printf("tmux off, sessions run with claude -p: %v", err)
	} else if tmux != nil {
		claude = tmux
	}
	runner := agent.Runners{
		agent.Claude: claude,
		agent.Gemini: agent.GeminiRunner{Command: cfg.Gemini, ExtraArgs: strings.Fields(cfg.GeminiArgs)},
	}
	if cfg.Agent != "" && !slices.Contains(agent.Agents, cfg.Agent) {
		log.Fatalf("unknown agent %q: want one of %s", cfg.Agent, strings.Join(agent.Agents, ", "))
	}
	if cfg.SyncListen != "" && cfg.SyncServer != "" {
		log.Fatal("sync_listen and sync_server both set: a node is the hub or syncs with one")
	}
	a := app.New(st, runner, cfg.Workdir, cfg.Mode)
	a.DefaultAgent = cfg.Agent
	a.PushCheck = cfg.PushCheck
	a.ShowPath = showPath
	if tmux != nil {
		a.Terminals = tmux
		a.IdleTimeout = time.Duration(cfg.IdleMinutes) * time.Minute
		a.OpenCommand = terminalOpener(cfg.Terminal)
	}
	switch {
	case cfg.SyncListen != "":
		a.SyncRole = app.RoleHub
	case cfg.SyncServer != "":
		a.SyncRole, a.SyncServer = app.RoleClient, cfg.SyncServer
	}
	if a.SyncRole != app.RoleHub { // a hub is only the shared database
		if err := st.LoadDefinitions(ctx); err != nil {
			log.Printf("agents_dir: %v", err)
		}
		files := agentfiles.NewCommitter(agentsDir)
		st.SetAgentsHook(files.Kick)
		go files.Run(ctx, 5*time.Second)
		// First: a workflow step whose turn is picked up goes on.
		a.RecoverTerminals(ctx)
		a.HoldMessages = true
		a.RecoverHeld(ctx)
		if err := a.RecoverWorkflows(ctx); err != nil {
			log.Printf("workflows: %v", err)
		}
		if err := a.RecoverBots(ctx); err != nil {
			log.Printf("bots: %v", err)
		}
	}
	go a.RunScheduler(ctx, 5*time.Second)
	go a.RunReminderScheduler(ctx, 5*time.Second)
	if sc, err := slackClient(cfg.SlackTokenFile); err != nil {
		log.Fatal(err)
	} else if sc != nil {
		a.Slack = sc
		socket, err := slackSocket(cfg.SlackAppTokenFile)
		switch {
		case err != nil:
			log.Fatal(err)
		case a.SyncRole == app.RoleHub: // a hub is only the shared database
		case socket != nil:
			// Socket Mode: events as they come; a poll on each connection
			// (to catch up) and every few minutes.
			a.SlackSocket, a.SlackBatch = socket, app.DefaultSlackBatch
			go a.RunSlackSocket(ctx, app.SlackSocketPoll)
		default:
			go a.RunSlackSync(ctx, 5*time.Second)
		}
	}

	if cfg.SyncListen != "" {
		if err := serveSync(ctx, st, cfg.SyncListen); err != nil {
			log.Fatal(err)
		}
	}
	syncDone := make(chan struct{})
	if cfg.SyncServer != "" {
		c, err := syncClient(ctx, st, cfg.SyncServer, cfg.SyncKey)
		if err != nil {
			log.Fatal(err)
		}
		if c == nil {
			close(syncDone)
		} else {
			a.SyncClient = func(ctx context.Context) (app.ClientStatus, error) {
				st, err := c.Status(ctx)
				return app.ClientStatus(st), err
			}
			go func() {
				defer close(syncDone)
				c.Run(ctx)
			}()
		}
	} else {
		close(syncDone)
	}

	srv := &http.Server{Addr: addr, Handler: server.New(a), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	log.Printf("assistant listening on http://%s (db %s, config %s)", addr, cfg.DB, *configPath)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	a.Shutdown()
	<-syncDone
}

// syncClient keeps this node in sync with the hub at server: its changes are
// logged to be pushed, and its new ids come only from blocks the hub leased
// it, so they never clash with another node's. A database not seeded or
// joined yet is not synced (nil client): the hub has none of it.
func syncClient(ctx context.Context, st *store.Store, server, keyPath string) (*syncclient.Client, error) {
	if node, err := st.NodeID(ctx); err != nil {
		return nil, err
	} else if node == 1 {
		log.Printf("sync_server is set, but this database is not in sync yet: run assistant sync seed (the first node) or assistant sync join (an empty database), then restart")
		return nil, nil
	}
	key, err := syncauth.LoadOrCreateKey(keyPath)
	if err != nil {
		return nil, fmt.Errorf("sync_key: %w", err)
	}
	c, err := syncclient.New(st, server, key)
	if err != nil {
		return nil, err
	}
	if err := st.SetSyncEnabled(ctx, true); err != nil {
		return nil, err
	}
	st.SetLeasedIDs(true)
	log.Printf("syncing with %s as %s", server, syncauth.PublicKey(key))
	return c, nil
}

// serveSync makes this node the sync hub on addr: its changes are logged for
// the other nodes, and it takes its new ids from blocks it leases itself.
func serveSync(ctx context.Context, st *store.Store, addr string) error {
	if err := st.SetSyncEnabled(ctx, true); err != nil {
		return err
	}
	st.SetHub(true)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("sync_listen: %w", err)
	}
	v := syncauth.NewVerifier(st.SyncKeyNode)
	go func() {
		if err := server.ServeSync(ctx, ln, server.NewSyncHub(st).Handler(v)); err != nil {
			log.Printf("sync: %v", err)
		}
	}()
	log.Printf("sync hub listening on http://%s", addr)
	return nil
}
