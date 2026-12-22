package server

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLocalPathsAPI(t *testing.T) {
	c := newClient(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	c.app.ShowPath = func(path string, reveal bool) error { shown = append(shown, path); return nil }

	var out struct {
		Existing []string `json:"existing"`
	}
	c.do("POST", "/api/local-paths/check", map[string]any{"paths": []string{dir, dir + "/missing"}}, http.StatusOK, &out)
	if !slices.Equal(out.Existing, []string{dir}) {
		t.Errorf("existing %v", out.Existing)
	}
	c.do("POST", "/api/local-paths/open", map[string]any{"path": dir + "/missing"}, http.StatusBadRequest, nil)
	c.do("POST", "/api/local-paths/open", map[string]any{"path": dir}, http.StatusNoContent, nil)

	// Another site's page can't open anything.
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/local-paths/open", strings.NewReader(`{"path":"`+dir+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin open: %d", res.StatusCode)
	}
	if !slices.Equal(shown, []string{dir}) {
		t.Errorf("shown %v", shown)
	}
}
