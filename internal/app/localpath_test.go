package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A folder is opened; files, packages and links to them are only revealed.
func TestOpenLocalPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, d := range []string{"folder", ".hidden", "Evil.app", "bundle/Contents"} {
		if err := os.MkdirAll(at(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(at("run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(at("Evil.app"), at("innocent")); err != nil {
		t.Fatal(err)
	}

	type shown struct {
		path   string
		reveal bool
	}
	var got []shown
	a := &App{ShowPath: func(path string, reveal bool) error { got = append(got, shown{path, reveal}); return nil }}
	for _, c := range []struct {
		in   string
		want shown
	}{
		{at("folder") + "/", shown{at("folder"), false}},
		{at(".hidden"), shown{at(".hidden"), false}},
		{at("run.sh"), shown{at("run.sh"), true}},
		{at("run.sh") + ":12", shown{at("run.sh"), true}},
		{at("run.sh") + ":12:3", shown{at("run.sh"), true}},
		{at("Evil.app"), shown{at("Evil.app"), true}},
		{at("innocent"), shown{at("Evil.app"), true}},
		{at("bundle"), shown{at("bundle"), true}},
	} {
		got = nil
		if err := a.OpenLocalPath(c.in); err != nil || !slices.Equal(got, []shown{c.want}) {
			t.Errorf("%s: %v %v, want %v", c.in, got, err, c.want)
		}
	}
	got = nil
	for _, bad := range []string{"", "folder", "-a", "~/x", "https://x.io", at("missing")} {
		if err := a.OpenLocalPath(bad); !errors.Is(err, ErrBadPath) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if len(got) != 0 {
		t.Errorf("bad paths shown: %v", got)
	}
	if ps := a.LocalPaths([]string{at("run.sh") + ":12", at("missing"), "folder"}); !slices.Equal(ps, []string{at("run.sh") + ":12"}) {
		t.Errorf("existing %v", ps)
	}
}
