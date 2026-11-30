package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/jeanpetric/assistant/internal/store"
)

// ---- workflows ----

func (s *Server) listWorkflows(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.Store.Workflows(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, list)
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
// never ran one) and whether its kind has a workflow to start.
type workflowState struct {
	Run       *store.WorkflowRun `json:"run"`
	Available bool               `json:"available"`
}

func (s *Server) workflowState(ctx context.Context, t store.Task) (workflowState, error) {
	var out workflowState
	run, err := s.app.Store.LatestWorkflowRun(ctx, t.ID)
	if err == nil {
		out.Run = &run
	} else if !errors.Is(err, store.ErrNotFound) {
		return out, err
	}
	_, err = s.app.Store.WorkflowByKind(ctx, t.Kind)
	out.Available = err == nil
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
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
	_, err := s.app.StartWorkflow(ctx, id)
	return err
}

func stopWorkflow(s *Server, ctx context.Context, id int64) error { return s.app.StopWorkflow(ctx, id) }

func resumeWorkflow(s *Server, ctx context.Context, id int64) error {
	return s.app.ResumeWorkflow(ctx, id)
}

// stepControl runs a control on a run's step (skip, approve or reject, with
// an optional comment) and answers with the run.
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
	Reason string `json:"reason"`
}

func (s *Server) workflowCards(ctx context.Context, tasks []store.Task) (map[int64]workflowCard, error) {
	runs, err := s.app.Store.LatestWorkflowRuns(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int64]workflowCard{}
	for _, t := range tasks {
		if run, ok := runs[t.ID]; ok && run.Active() {
			out[t.ID] = workflowCard{Status: run.Status, Phase: run.Phase, Phases: len(run.Workflow.Phases), Name: run.Workflow.Name, Reason: run.Reason}
		}
	}
	return out, nil
}
