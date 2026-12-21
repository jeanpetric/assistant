package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/jeanpetric/assistant/internal/slack"
)

// slackClient reads the bot token from path; a missing or empty file means
// Slack is off and gives nil.
func slackClient(path string) (*slack.Client, error) {
	token, err := readToken(path)
	if token == "" || err != nil {
		return nil, err
	}
	return &slack.Client{Token: token}, nil
}

// slackSocket reads the app-level token from path; a missing or empty file
// means no Socket Mode (polling) and gives nil.
func slackSocket(path string) (*slack.Socket, error) {
	token, err := readToken(path)
	if token == "" || err != nil {
		return nil, err
	}
	return &slack.Socket{AppToken: token}, nil
}

// readToken reads a token file: "" for no path, a missing or empty file.
func readToken(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}
