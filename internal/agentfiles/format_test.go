package agentfiles

import (
	"reflect"
	"strings"
	"testing"
)

func TestAgentRoundTrip(t *testing.T) {
	for _, a := range []AgentFile{
		{Handle: "@qa", Name: "QA", Role: "Tests: everything", Model: "opus", Skills: []string{"Code review", "fix"}, CanStartWork: true,
			MaxRounds: 2, DailyTurns: 10, Instructions: "## How\n\nCarefully.\n\n---\n\nEven after a rule."},
		{Handle: "@x", Name: "@x", Role: `says "hi" # loudly`, Model: "", Skills: []string{}, Paused: true},
		{Handle: "@y", Name: "true", Role: "42", Model: " spaced ", Skills: []string{}, Instructions: ""},
		{Handle: "@z", Name: "line\nbreak", Role: "- dash", Skills: []string{}},
	} {
		got, err := ParseAgent(a.Handle, RenderAgent(a))
		if err != nil || !reflect.DeepEqual(got, a) {
			t.Errorf("round trip of %+v:\n%s\ngot %+v, %v", a, RenderAgent(a), got, err)
		}
	}
}

func TestRenderAgentReadsLikeYAML(t *testing.T) {
	got := string(RenderAgent(AgentFile{Name: "Reviewer", Role: "Reviews PRs", Model: "opus", Skills: []string{"review"}, Instructions: "Be kind."}))
	want := "---\nname: Reviewer\nrole: Reviews PRs\nmodel: opus\nskills: [\"review\"]\ncan_start_work: false\npaused: false\nmax_rounds: 0\ndaily_turns: 0\n---\n\nBe kind.\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestParseAgentByHand(t *testing.T) {
	raw := "---\n# written by hand\nname: 'Jean''s QA'\nrole: Tests things   # a comment\nskills:\n  - review\n  - \"fix it\"\nmax_rounds: 3\npaused: yes\n---\nInstructions.\n"
	a, err := ParseAgent("@qa", []byte(raw))
	want := AgentFile{Handle: "@qa", Name: "Jean's QA", Role: "Tests things", Skills: []string{"review", "fix it"}, MaxRounds: 3, Paused: true,
		Instructions: "Instructions."}
	if err != nil || !reflect.DeepEqual(a, want) {
		t.Fatalf("got %+v, %v", a, err)
	}
	a, err = ParseAgent("@qa", []byte("---\nskills: [review, 'fix it']\n---"))
	if err != nil || !reflect.DeepEqual(a.Skills, []string{"review", "fix it"}) || a.Instructions != "" {
		t.Fatalf("flow list: %+v, %v", a, err)
	}
	a, err = ParseAgent("@qa", []byte("---\n---\n"))
	if err != nil || a.Name != "" || len(a.Skills) != 0 {
		t.Fatalf("empty: %+v, %v", a, err)
	}
	a, err = ParseAgent("@qa", []byte("---\r\nname: QA\r\n---\r\nbody\r\n"))
	if err != nil || a.Name != "QA" || a.Instructions != "body" {
		t.Fatalf("CRLF: %+v, %v", a, err)
	}
}

func TestParseAgentErrors(t *testing.T) {
	for raw, want := range map[string]string{
		"name: QA\n":                       "no frontmatter",
		"---\nname: QA\n":                  "no closing",
		"---\nnmae: QA\n---\n":             "unknown key nmae",
		"---\nmax_rounds: lots\n---\n":     "max_rounds",
		"---\nmax_rounds: -1\n---\n":       "max_rounds",
		"---\npaused: maybe\n---\n":        "paused",
		"---\nname: QA\nname: Q\n---\n":    "twice",
		"---\njust text\n---\n":            "key: value",
		"---\nname: \"unterminated\n---\n": "quoted",
	} {
		if _, err := ParseAgent("@qa", []byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", raw, err, want)
		}
	}
}

func TestTeamRoundTrip(t *testing.T) {
	tm := TeamFile{Handle: "@crew", Name: "Crew", MaxRounds: 4, Agents: []string{"@backend", "@reviewer"}, Playbook: "Backend first."}
	got, err := ParseTeam("@crew", RenderTeam(tm))
	if err != nil || !reflect.DeepEqual(got, tm) {
		t.Fatalf("got %+v, %v\n%s", got, err, RenderTeam(tm))
	}
}

func TestHandleOf(t *testing.T) {
	for name, want := range map[string]string{"qa.md": "@qa", "lead.md": "@lead", "review-platform.md": "@review-platform"} {
		if h, ok := handleOf(name); !ok || h != want {
			t.Errorf("%s: %q %v", name, h, ok)
		}
	}
	for _, name := range []string{"README.md", "QA.md", "a_b.md", "jean.md", "qa.txt", "a--b.md"} {
		if h, ok := handleOf(name); ok {
			t.Errorf("%s: %q, want no handle", name, h)
		}
	}
}

func TestSkillRoundTrip(t *testing.T) {
	x := SkillFile{Name: "Review: regression risk", Description: "Finds what breaks", Model: "opus", Artifact: true, Body: "Review {{.Task.Title}}.\n\n---\n\nMore."}
	got, err := ParseSkill(RenderSkill(x))
	if err != nil || got != x {
		t.Fatalf("got %+v, %v\n%s", got, err, RenderSkill(x))
	}
	if _, err := ParseSkill([]byte("---\ndescription: x\n---\n")); err == nil || !strings.Contains(err.Error(), "no name") {
		t.Fatalf("no name: %v", err)
	}
}
