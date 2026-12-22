package server

import (
	"strings"
	"testing"
)

// A message with no header line (a follow-up of the same author) has its hover
// toolbar above it, not over its first line, where it took the clicks on links.
func TestChannelsToolbarOffText(t *testing.T) {
	css, err := webFS.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	want := ".chat-msg:not(.first) > .chat-actions { top: auto; bottom: calc(100% - 3px); }"
	if !strings.Contains(string(css), want) {
		t.Fatalf("style.css lacks %q", want)
	}
}
