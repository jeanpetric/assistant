package server

import (
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// A project's workspace through the API: set on create and update, kept
// when left out; /api/channels gives each channel's and the projects'.
func TestProjectWorkspaceAPI(t *testing.T) {
	c := newClient(t)
	var p store.Project
	c.do("POST", "/api/projects", map[string]any{"name": "Home", "workspace": "Private"}, 201, &p)
	if p.Workspace != "Private" {
		t.Fatalf("created %+v", p)
	}
	c.do("PATCH", "/api/projects/"+itoa(p.ID), map[string]any{"name": "House"}, 204, nil)
	c.do("PATCH", "/api/projects/1", map[string]any{"name": "Assistant", "workspace": "Side"}, 204, nil)
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "garden", "project_id": p.ID}, 201, &ch)
	var lists struct {
		Channels []store.Channel `json:"channels"`
		Projects []struct {
			ID        int64  `json:"id"`
			Workspace string `json:"workspace"`
		} `json:"projects"`
	}
	c.do("GET", "/api/channels", nil, 200, &lists)
	if len(lists.Channels) != 1 || lists.Channels[0].Workspace != "Private" {
		t.Fatalf("channels = %+v", lists.Channels)
	}
	got := map[int64]string{}
	for _, x := range lists.Projects {
		got[x.ID] = x.Workspace
	}
	if len(got) != 2 || got[1] != "Side" || got[p.ID] != "Private" {
		t.Fatalf("projects = %+v", lists.Projects)
	}
}
