package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrBadPath: not a path that can be opened on this computer.
var ErrBadPath = errors.New("no such file or folder on this computer")

// A line, or line:column, after a file's name: app.go:12.
var lineSuffix = regexp.MustCompile(`:\d+(:\d+)?$`)

// localPath finds the file or folder an absolute path names, with symlinks
// resolved; a file's :line is dropped.
func localPath(path string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(path) {
		return "", nil, fmt.Errorf("%w: %q is not absolute", ErrBadPath, path)
	}
	for _, p := range []string{path, lineSuffix.ReplaceAllString(path, "")} {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(real); err == nil {
			return real, fi, nil
		}
	}
	return "", nil, fmt.Errorf("%w: %s", ErrBadPath, path)
}

// LocalPaths are those of paths that exist on this computer.
func (a *App) LocalPaths(paths []string) []string {
	out := []string{}
	for _, p := range paths {
		if _, _, err := localPath(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// OpenLocalPath shows a path in Finder: a plain folder is opened, anything
// else only revealed in its folder, so nothing ever runs. That includes
// packages (Some.app), which are folders that opening would launch.
func (a *App) OpenLocalPath(path string) error {
	real, fi, err := localPath(path)
	if err != nil {
		return err
	}
	if a.ShowPath == nil {
		return errors.New("opening paths is not set up")
	}
	return a.ShowPath(real, !fi.IsDir() || isPackage(real))
}

// isPackage says whether macOS may take the folder for a package: its name has
// an extension (a dotfile's name is not one) or it is laid out as a bundle. A
// plain folder named like one (v1.2) is just revealed.
func isPackage(dir string) bool {
	if filepath.Ext(strings.TrimPrefix(filepath.Base(dir), ".")) != "" {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, "Contents"))
	return err == nil
}
