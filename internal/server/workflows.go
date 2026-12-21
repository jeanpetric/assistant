package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/jeanpetric/assistant/internal/store"
)

// ---- workflows ----

// listWorkflows lists every kind's workflow in the order of the kinds: its
// own, or the built-in Conversation (builtin: true).
func (s *Server) listWorkflows(w http.ResponseWriter, r *http.Request) {
	list, err := s.allWorkflows(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) allWorkflows(ctx context.Context) ([]store.Workflow, error) {
	own, err := s.app.Store.Workflows(ctx)
	if err != nil {
		return nil, err
	}
	kinds, err := s.app.Store.Kinds(ctx)
	if err != nil {
		return nil, err
	}
	byKind := map[string]store.Workflow{}
	for _, w := range own {
		byKind[w.Kind] = w
	}
	out := []store.Workflow{}
	for _, k := range kinds {
		w, ok := byKind[k]
		if !ok {
			w = store.BuiltinWorkflow(k)
		}
		delete(byKind, k)
		out = append(out, w)
	}
	for _, w := range own { // of a kind no longer listed
		if _, ok := byKind[w.Kind]; ok {
			out = append(out, w)
		}
	}
	return out, nil
}

// saveWorkflow creates or replaces the workflow of the kind in the path.
func (s *Server) saveWorkflow(w http.ResponseWriter, r *http.Request) {
	var in store.Workflow
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	in.Kind = r.PathValue("kind")
	out, err := s.app.SaveWorkflow(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) deleteWorkflow(w http.ResponseWriter, r *http.Request) {
	if err := s.app.Store.DeleteWorkflow(r.Context(), r.PathValue("kind")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

// workflowState is a task's latest workflow run with its steps (nil if it
// never ran one) and the workflow Ready starts (Available: always, a kind
// without its own has the built-in one).
type workflowState struct {
	Run       *store.WorkflowRun `json:"run"`
	Available bool               `json:"available"`
	Workflow  string             `json:"workflow"`
}

func (s *Server) workflowState(ctx context.Context, t store.Task) (workflowState, error) {
	var out workflowState
	run, err := s.app.Store.LatestWorkflowRun(ctx, t.ID)
	if err == nil {
		out.Run = &run
	} else if !errors.Is(err, store.ErrNotFound) {
		return out, err
	}
	wf, err := s.app.Store.WorkflowFor(ctx, t.Kind)
	out.Available, out.Workflow = err == nil, wf.Name
	return out, err
}

func (s *Server) getTaskWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	t, err := s.app.Store.Task(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.workflowState(r.Context(), t)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

// workflowControl runs a control on the task's workflow and answers with its
// state.
func (s *Server) workflowControl(control func(*Server, context.Context, int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := control(s, r.Context(), id); err != nil {
			writeErr(w, err)
			return
		}
		s.getTaskWorkflow(w, r)
	}
}

func startWorkflow(s *Server, ctx context.Context, id int64) error {
	_, err := s.app.Ready(ctx, id, "")
	return err
}

// readyTask makes the task ready: its workflow starts, prompt (optional)
// the first message of its conversation. It answers with the task and its
// workflow's state; a start that fails leaves the task in the backlog.
func (s *Server) readyTask(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Prompt string `json:"prompt"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := s.agentMayStart(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.app.Ready(r.Context(), id, in.Prompt); err != nil {
		writeErr(w, err)
		return
	}
	s.taskAndWorkflow(w, r, id)
}

// approveTask closes a task that is for review (409 otherwise).
func (s *Server) approveTask(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Approve(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	s.taskAndWorkflow(w, r, id)
}

// setTaskStatus sets a task's status by hand: done or backlog; a workflow
// under way stops.
func (s *Server) setTaskStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.SetStatus(r.Context(), id, in.Status); err != nil {
		writeErr(w, err)
		return
	}
	s.taskAndWorkflow(w, r, id)
}

func (s *Server) taskAndWorkflow(w http.ResponseWriter, r *http.Request, id int64) {
	t, err := s.app.Store.Task(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.workflowState(r.Context(), t)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"task": t, "workflow": st})
}

func stopWorkflow(s *Server, ctx context.Context, id int64) error { return s.app.StopWorkflow(ctx, id) }

func resumeWorkflow(s *Server, ctx context.Context, id int64) error {
	return s.app.ResumeWorkflow(ctx, id)
}

// stepControl runs a control on a run's step (skip, approve or reject, with
// an optional comment, or finish a conversation) and answers with the run.
func (s *Server) stepControl(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Comment string `json:"comment"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			writeErr(w, err)
			return
		}
	}
	ctx := r.Context()
	switch r.PathValue("action") {
	case "skip":
		err = s.app.SkipStep(ctx, id)
	case "approve":
		err = s.app.ApproveGate(ctx, id)
	case "reject":
		err = s.app.RejectGate(ctx, id, in.Comment)
	case "finish":
		err = s.app.FinishConversation(ctx, id)
	default:
		err = store.ErrNotFound
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.app.Store.WorkflowRunStep(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	run, err := s.app.Store.WorkflowRun(ctx, st.RunID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

// reportStep takes the verdict of a session that runs a workflow step.
func (s *Server) reportStep(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Verdict  string `json:"verdict"`
		Summary  string `json:"summary"`
		Findings string `json:"findings"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.ReportStep(r.Context(), id, in.Verdict, in.Summary, in.Findings); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"reported": in.Verdict, "note": "it counts once this turn ends; a later report in the turn replaces it"})
}

// workflowCard is what a board card shows of its task's workflow under way.
type workflowCard struct {
	Status string `json:"status"`
	Phase  int    `json:"phase"`
	Phases int    `json:"phases"`
	Name   string `json:"name"`
	// PhaseName is the current phase's name.
	PhaseName string `json:"phase_name"`
	Reason    string `json:"reason"`
}

func (s *Server) workflowCards(ctx context.Context, tasks []store.Task) (map[int64]workflowCard, error) {
	runs, err := s.app.Store.LatestWorkflowRuns(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int64]workflowCard{}
	for _, t := range tasks {
		if run, ok := runs[t.ID]; ok && run.Active() {
			c := workflowCard{Status: run.Status, Phase: run.Phase, Phases: len(run.Workflow.Phases), Name: run.Workflow.Name, Reason: run.Reason}
			if run.Phase < len(run.Workflow.Phases) {
				c.PhaseName = run.Workflow.Phases[run.Phase].Name
			}
			out[t.ID] = c
		}
	}
	return out, nil
}
