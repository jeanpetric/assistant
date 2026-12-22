// Package server exposes the JSON API and serves the embedded web UI.
package server

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

//go:embed web
var webFS embed.FS

type Server struct {
	app *app.App
	mux *http.ServeMux
}

func New(a *app.App) http.Handler {
	s := &Server{app: a, mux: http.NewServeMux()}
	s.routes()
	a.BotDisallowedTools = s.botDisallowedTools()
	return guard(s.mux)
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /api/board", s.board)
	m.HandleFunc("GET /api/meta", s.meta)
	m.HandleFunc("GET /api/settings", s.getSettings)
	m.HandleFunc("GET /api/sync/status", s.syncStatus)
	m.HandleFunc("PUT /api/settings", s.saveSettings)
	m.HandleFunc("GET /api/archive", s.archivedTasks)
	m.HandleFunc("GET /api/watched", s.watchedTasks)

	m.HandleFunc("POST /api/projects", s.createProject)
	m.HandleFunc("PATCH /api/projects/{id}", s.updateProject)
	m.HandleFunc("DELETE /api/projects/{id}", s.deleteProject)
	m.HandleFunc("POST /api/projects/reorder", s.reorderProjects)

	m.HandleFunc("POST /api/fields", s.saveField)
	m.HandleFunc("DELETE /api/fields/{key}", s.deleteField)
	m.HandleFunc("GET /api/kinds", s.kinds)
	m.HandleFunc("POST /api/kinds", s.addKind)
	m.HandleFunc("DELETE /api/kinds/{name}", s.deleteKind)
	m.HandleFunc("GET /api/workflows", s.listWorkflows)
	m.HandleFunc("PUT /api/workflows/{kind}", s.saveWorkflow)
	m.HandleFunc("DELETE /api/workflows/{kind}", s.deleteWorkflow)
	m.HandleFunc("POST /api/workflow-steps/{id}/{action}", s.stepControl)

	m.HandleFunc("GET /api/tasks", s.searchTasks)
	m.HandleFunc("POST /api/tasks", s.createTask)
	m.HandleFunc("GET /api/tasks/{id}", s.getTask)
	m.HandleFunc("PATCH /api/tasks/{id}", s.updateTask)
	m.HandleFunc("DELETE /api/tasks/{id}", s.deleteTask)
	m.HandleFunc("POST /api/tasks/{id}/move", s.moveTask)
	m.HandleFunc("POST /api/tasks/{id}/archive", s.archiveTask)
	m.HandleFunc("POST /api/tasks/{id}/unarchive", s.unarchiveTask)
	m.HandleFunc("POST /api/channels/{id}/archive", s.archiveChannel)
	m.HandleFunc("POST /api/channels/{id}/unarchive", s.unarchiveChannel)
	m.HandleFunc("POST /api/tasks/{id}/sessions", s.startSession)
	m.HandleFunc("GET /api/tasks/{id}/artifacts", s.listArtifacts)
	m.HandleFunc("GET /api/tasks/{id}/reviews", s.listReviews)
	m.HandleFunc("POST /api/tasks/{id}/reviews", s.generateReview)
	m.HandleFunc("GET /api/tasks/{id}/messages", s.listTaskMessages)
	m.HandleFunc("POST /api/tasks/{id}/messages", s.postTaskMessage)
	m.HandleFunc("PATCH /api/task-messages/{id}", s.editTaskMessage)
	m.HandleFunc("POST /api/task-messages/{id}/thread", s.replyInThread)
	m.HandleFunc("POST /api/task-messages/{id}/reactions", s.react)
	m.HandleFunc("POST /api/task-messages/{id}/reminders", s.addReminder)
	m.HandleFunc("GET /api/reminders", s.listReminders)
	m.HandleFunc("PATCH /api/reminders/{id}", s.rescheduleReminder)
	m.HandleFunc("POST /api/reminders/{id}/done", s.completeReminder)
	m.HandleFunc("DELETE /api/reminders/{id}", s.deleteReminder)
	m.HandleFunc("GET /api/tasks/{id}/slack", s.listSlack)
	m.HandleFunc("POST /api/tasks/{id}/slack", s.connectSlack)
	m.HandleFunc("GET /api/tasks/{id}/workflow", s.getTaskWorkflow)
	m.HandleFunc("POST /api/tasks/{id}/workflow/start", s.workflowControl(startWorkflow))
	m.HandleFunc("POST /api/tasks/{id}/workflow/stop", s.workflowControl(stopWorkflow))
	m.HandleFunc("POST /api/tasks/{id}/workflow/resume", s.workflowControl(resumeWorkflow))
	m.HandleFunc("POST /api/tasks/{id}/ready", s.readyTask)
	m.HandleFunc("POST /api/tasks/{id}/approve", s.approveTask)
	m.HandleFunc("POST /api/tasks/{id}/status", s.setTaskStatus)
	m.HandleFunc("DELETE /api/slack/{id}", s.disconnectSlack)
	m.HandleFunc("POST /api/tasks/{id}/read", s.markRead)
	m.HandleFunc("PUT /api/tasks/{id}/notify", s.setNotify)
	m.HandleFunc("PUT /api/tasks/{id}/follow", s.setFollow)
	m.HandleFunc("POST /api/tasks/{id}/channel", s.moveToChannel)

	m.HandleFunc("GET /api/channels", s.listChannels)
	m.HandleFunc("POST /api/channels", s.createChannel)
	m.HandleFunc("GET /api/channels/{id}/messages", s.channelMessages)
	m.HandleFunc("POST /api/channels/inbox/read", s.markInboxRead)
	m.HandleFunc("POST /api/channels/read-all", s.markAllRead)
	m.HandleFunc("GET /api/search", s.search)
	m.HandleFunc("POST /api/local-paths/check", s.localPaths)
	m.HandleFunc("POST /api/local-paths/open", s.openLocalPath)
	m.HandleFunc("GET /api/agents", s.listAgents)
	m.HandleFunc("POST /api/agents", s.createAgent)
	m.HandleFunc("GET /api/agents/{id}", s.getAgent)
	m.HandleFunc("PATCH /api/agents/{id}", s.updateAgent)
	m.HandleFunc("DELETE /api/agents/{id}", s.deleteAgent)
	m.HandleFunc("GET /api/agent-templates", s.agentTemplates)
	m.HandleFunc("GET /api/teams", s.listTeams)
	m.HandleFunc("POST /api/teams", s.saveTeam)
	m.HandleFunc("PUT /api/teams/{id}", s.saveTeam)
	m.HandleFunc("DELETE /api/teams/{id}", s.deleteTeam)
	m.HandleFunc("GET /api/tasks/{id}/members", s.listMembers)
	m.HandleFunc("POST /api/tasks/{id}/typing", s.typing)
	m.HandleFunc("POST /api/tasks/{id}/stop", s.stopWork)
	m.HandleFunc("POST /api/tasks/{id}/go", s.giveGo)
	m.HandleFunc("POST /api/tasks/{id}/wait", s.waitForMore)
	m.HandleFunc("GET /api/tasks/{id}/wakes", s.listWakes)
	m.HandleFunc("GET /api/tasks/{id}/limits", s.getLimits)
	m.HandleFunc("PUT /api/tasks/{id}/limits", s.setLimits)
	m.HandleFunc("POST /api/tasks/{id}/limit-decisions", s.decideLimit)
	m.HandleFunc("POST /api/lead-decisions/{id}/override", s.overrideDecision)
	m.HandleFunc("POST /api/tasks/{id}/members", s.changeMembers)
	m.HandleFunc("DELETE /api/tasks/{id}/members/{handle}", s.changeMembers)
	m.HandleFunc("POST /api/tasks/{id}/proposals", s.proposeAgent)
	m.HandleFunc("GET /api/proposals/{id}", s.getProposal)
	m.HandleFunc("POST /api/proposals/{id}", s.decideProposal)
	m.HandleFunc("GET /api/threads", s.listThreads)
	m.HandleFunc("GET /api/threads/{id}", s.getThread)

	m.HandleFunc("GET /api/sessions", s.listSessions)
	m.HandleFunc("POST /api/sessions", s.startStandaloneSession)
	m.HandleFunc("GET /api/sessions/{id}", s.getSession)
	m.HandleFunc("POST /api/sessions/{id}/messages", s.sendMessage)
	m.HandleFunc("POST /api/sessions/{id}/cancel", s.cancelSession)
	m.HandleFunc("POST /api/sessions/{id}/terminal", s.openTerminal)
	m.HandleFunc("DELETE /api/sessions/{id}/needs-input", s.dismissNeedsInput)
	m.HandleFunc("POST /api/sessions/{id}/resume", s.resumeSession)
	m.HandleFunc("POST /api/sessions/{id}/handoff", s.handoffSession)
	m.HandleFunc("POST /api/sessions/{id}/skill", s.runSkill)
	m.HandleFunc("POST /api/sessions/{id}/report-step", s.reportStep)
	m.HandleFunc("POST /api/sessions/{id}/report-findings", s.reportFindings)
	m.HandleFunc("POST /api/sessions/{id}/summary", s.summarizeSession)
	m.HandleFunc("POST /api/sessions/{id}/memory", s.memorizeSession)
	m.HandleFunc("DELETE /api/queued-messages/{id}", s.deleteQueuedMessage)

	m.HandleFunc("GET /api/session-prompts", s.listSessionPrompts)
	m.HandleFunc("POST /api/session-prompts", s.createSessionPrompt)
	m.HandleFunc("PATCH /api/session-prompts/{id}", s.updateSessionPrompt)
	m.HandleFunc("DELETE /api/session-prompts/{id}", s.deleteSessionPrompt)
	m.HandleFunc("GET /api/skills", s.listSkills)
	m.HandleFunc("POST /api/skills", s.createSkill)
	m.HandleFunc("PATCH /api/skills/{id}", s.updateSkill)
	m.HandleFunc("DELETE /api/skills/{id}", s.deleteSkill)
	m.HandleFunc("DELETE /api/artifacts/{id}", s.deleteArtifact)
	m.HandleFunc("GET /api/reviews/{id}", s.getReview)
	m.HandleFunc("DELETE /api/reviews/{id}", s.deleteReview)
	m.HandleFunc("PUT /api/reviews/{id}/notes", s.saveReviewNotes)
	m.HandleFunc("POST /api/reviews/{id}/questions", s.askReview)
	m.HandleFunc("POST /api/reviews/{id}/submit", s.submitReview)

	m.HandleFunc("GET /api/memories", s.listMemories)
	m.HandleFunc("POST /api/memories", s.createMemory)
	m.HandleFunc("GET /api/memories/{id}", s.getMemory)
	m.HandleFunc("PATCH /api/memories/{id}", s.updateMemory)
	m.HandleFunc("DELETE /api/memories/{id}", s.deleteMemory)
	m.HandleFunc("POST /api/memories/{id}/notes", s.addMemoryNote)
	m.HandleFunc("GET /api/memory-revisions/{id}", s.getMemoryRevision)
	m.HandleFunc("POST /api/memory-revisions/{id}/restore", s.restoreMemoryRevision)

	m.HandleFunc("GET /api/bots", s.listBots)
	m.HandleFunc("POST /api/bots", s.createBot)
	m.HandleFunc("GET /api/bots/{id}", s.getBot)
	m.HandleFunc("PATCH /api/bots/{id}", s.updateBot)
	m.HandleFunc("DELETE /api/bots/{id}", s.deleteBot)
	m.HandleFunc("POST /api/bots/{id}/run", s.runBot)
	m.HandleFunc("GET /api/bots/{id}/runs", s.listBotRuns)

	m.HandleFunc("GET /api/notifications", s.listNotifications)
	m.HandleFunc("POST /api/notifications/{id}/read", s.readNotification)
	m.HandleFunc("POST /api/notifications/{id}/archive", s.archiveNotification)
	m.HandleFunc("POST /api/notifications/archive", s.archiveNotifications)

	m.HandleFunc("POST /mcp", s.mcp)
	m.HandleFunc("GET /mcp", mcpNoStream)
	m.HandleFunc("DELETE /mcp", mcpNoStream)

	static, _ := fs.Sub(webFS, "web")
	m.Handle("GET /", http.FileServerFS(static))
	// The Channels app: its own page (and installed app) at /channels.
	m.HandleFunc("GET /channels", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, static, "channels/index.html")
	})
}

// guard protects a localhost server that can launch agents from browser-based
// attacks: DNS rebinding (Host check) and cross-site form posts (JSON-only writes;
// a cross-origin JSON request needs a CORS preflight, which we never grant).
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if origin := r.Header.Get("Origin"); origin != "" && !strings.HasSuffix(origin, "://"+r.Host) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			if r.ContentLength != 0 || r.Body != http.NoBody {
				ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if ct != "application/json" {
					http.Error(w, "content-type must be application/json", http.StatusUnsupportedMediaType)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, store.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, store.ErrProjectNotEmpty), errors.Is(err, store.ErrLastProject),
		errors.Is(err, app.ErrBusy), errors.Is(err, app.ErrNoResume), errors.Is(err, app.ErrStopping),
		errors.Is(err, store.ErrMemoryChanged), errors.Is(err, app.ErrForeignSession),
		errors.Is(err, app.ErrSlackOff), errors.Is(err, store.ErrChannelTaken), errors.Is(err, store.ErrSessionConnected),
		errors.Is(err, store.ErrKindExists), errors.Is(err, store.ErrKindBuiltIn), errors.Is(err, store.ErrKindInUse),
		errors.Is(err, app.ErrReviewNotReady), errors.Is(err, app.ErrNoWorkflow), errors.Is(err, app.ErrWorkflowActive),
		errors.Is(err, app.ErrNoActiveRun), errors.Is(err, app.ErrWorkflowState), errors.Is(err, app.ErrNotStepSession),
		errors.Is(err, app.ErrNotInReview), errors.Is(err, store.ErrNotInBacklog),
		errors.Is(err, store.ErrBotRunning), errors.Is(err, app.ErrNotBotRun), errors.Is(err, store.ErrChannelNameTaken), errors.Is(err, store.ErrHandleTaken):
		status = http.StatusConflict
	case errors.As(err, new(badRequest)), errors.As(err, new(store.ChannelError)), errors.As(err, new(store.AgentError)), errors.Is(err, app.ErrBadProposal), errors.Is(err, app.ErrBadDecision), errors.As(err, new(store.SearchError)), errors.Is(err, app.ErrBadBot), errors.Is(err, app.ErrBadCron), errors.Is(err, store.ErrBadContext),
		errors.Is(err, store.ErrBadMemory), errors.Is(err, store.ErrMemoryExists), errors.Is(err, app.ErrNoMemory), errors.Is(err, app.ErrBadMessage),
		errors.Is(err, app.ErrNotOnTask), errors.Is(err, app.ErrBadSlack), errors.Is(err, slack.ErrNotInChannel), errors.Is(err, slack.ErrChannelNotFound),
		errors.Is(err, app.ErrNoPR), errors.Is(err, app.ErrBadReview), errors.Is(err, app.ErrBadWorkflow), errors.Is(err, app.ErrBadVerdict),
		errors.Is(err, app.ErrBadStatus), errors.Is(err, app.ErrBadFindings), errors.Is(err, app.ErrNoTerminal), errors.Is(err, app.ErrBadPath):
		status = http.StatusBadRequest
	case errors.Is(err, store.ErrNotYourMessage):
		status = http.StatusForbidden
	case errors.Is(err, app.ErrGitHub):
		status = http.StatusBadGateway
	}
	if status == http.StatusInternalServerError {
		log.Printf("error: %v", err)
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

type badRequest struct{ msg string }

func (b badRequest) Error() string { return b.msg }

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return badRequest{"invalid JSON: " + err.Error()}
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, badRequest{"invalid id"}
	}
	return id, nil
}

// queryID reads an optional id from the query string; absent is 0.
func queryID(r *http.Request, key string) (int64, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, badRequest{"invalid " + key}
	}
	return id, nil
}

func validMode(m string) bool {
	if m == "" {
		return true
	}
	for _, x := range agent.Modes {
		if x == m {
			return true
		}
	}
	return false
}
