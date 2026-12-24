package server

import (
	"path/filepath"
	"testing"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

// A channel's folder is set and cleared through its task, which says where
// its agents start and why; a wrong one is refused.
func TestChannelFolderAPI(t *testing.T) {
	c := newClient(t)
	var ch, th store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "health"}, 201, &ch)
	c.do("POST", "/api/tasks", map[string]any{"title": "Itch", "parent_id": ch.ID}, 201, &th)
	type detail struct {
		Folder  app.Folder `json:"folder"`
		Default app.Folder `json:"default_folder"`
	}
	get := func(id int64) (d detail) {
		c.do("GET", "/api/tasks/"+itoa(id), nil, 200, &d)
		return d
	}
	before := get(ch.ID)
	if before.Folder.From != app.FolderApp || before.Folder != before.Default {
		t.Fatalf("folder = %+v", before)
	}
	dir := t.TempDir()
	c.do("PATCH", "/api/tasks/"+itoa(ch.ID), map[string]any{"workdir": filepath.Join(dir, "gone")}, 400, nil)
	c.do("PATCH", "/api/tasks/"+itoa(ch.ID), map[string]any{"workdir": "relative"}, 400, nil)
	c.do("PATCH", "/api/tasks/"+itoa(ch.ID), map[string]any{"workdir": dir + "/"}, 200, nil)
	want := app.Folder{Dir: dir, From: app.FolderChannel}
	if d := get(ch.ID); d.Folder != want || d.Default != before.Folder {
		t.Fatalf("folder = %+v", d)
	}
	if d := get(th.ID); d.Folder != want || d.Default != want {
		t.Fatalf("thread's folder = %+v", d)
	}
	c.do("PATCH", "/api/tasks/"+itoa(ch.ID), map[string]any{"workdir": ""}, 200, nil)
	if d := get(ch.ID); d.Folder != before.Folder {
		t.Fatalf("cleared folder = %+v", d)
	}
}
