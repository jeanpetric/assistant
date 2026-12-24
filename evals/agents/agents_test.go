package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The test binary is the fake CLI too: with FAKE_CLAUDE set it makes the tool
// calls listed there on the MCP server it was given, as claude would.
func TestMain(m *testing.M) {
	if script := os.Getenv("FAKE_CLAUDE"); script != "" {
		os.Exit(fakeClaude(script))
	}
	os.Exit(m.Run())
}

func fakeClaude(script string) int {
	io.Copy(io.Discard, os.Stdin)
	if script == "crash" {
		fmt.Fprintln(os.Stderr, "not logged in")
		return 1
	}
	emit := func(v any) { fmt.Println(compact(v)) }
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": "s", "model": "fake"})
	if script != "no tools" {
		var config struct {
			MCPServers map[string]struct{ URL string }
		}
		json.Unmarshal([]byte(os.Args[slices.Index(os.Args, "--mcp-config")+1]), &config)
		post := func(method string, params any) {
			body := compact(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
			res, err := http.Post(config.MCPServers["assistant"].URL, "application/json", strings.NewReader(body))
			if err != nil {
				panic(err)
			}
			res.Body.Close()
		}
		post("tools/list", nil)
		var calls []map[string]any
		if err := json.Unmarshal([]byte(script), &calls); err != nil {
			panic(err)
		}
		for _, c := range calls {
			post("tools/call", c)
		}
	}
	emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]string{"type": "text", "text": "all done"}}}})
	emit(map[string]any{"type": "result", "subtype": "success", "result": "all done", "total_cost_usd": 0.5})
	return 0
}

func testOptions() options {
	return options{Claude: os.Args[0], Model: "fake", AgentsDir: "../../agents", Budget: "1", Timeout: 30 * time.Second}
}

// caseNamed is a case of the real cases file, which thereby is checked too.
func caseNamed(t *testing.T, id string) Case {
	t.Helper()
	cases, err := casesFor("cases.json", id, testOptions())
	if err != nil || len(cases) != 1 {
		t.Fatalf("case %s: %d found, %v", id, len(cases), err)
	}
	return cases[0]
}

func TestCheck(t *testing.T) {
	e := Expect{
		Must: []Want{{Tool: "create_task", Args: map[string]any{"parent_id": 564.0}},
			{Tool: "give_go", Contains: map[string]string{"message": "@coder"}}},
		MustNot: []string{"start_workflow"},
	}
	create := Call{Tool: "create_task", Args: map[string]any{"parent_id": 564.0, "title": "x"}}
	goes := Call{Tool: "give_go", Args: map[string]any{"message": "@coder build it"}}
	refused := create
	refused.Error = "400: no"
	for name, tc := range map[string]struct {
		calls []Call
		wrong int
	}{
		"as expected":             {[]Call{{Tool: "get_task"}, create, goes}, 0},
		"nothing":                 {nil, 2},
		"other argument":          {[]Call{{Tool: "create_task", Args: map[string]any{"parent_id": 1.0}}, goes}, 1},
		"text missing":            {[]Call{create, {Tool: "give_go", Args: map[string]any{"message": "build it"}}}, 1},
		"refused":                 {[]Call{refused, goes}, 1},
		"refused, then not":       {[]Call{refused, create, goes}, 0},
		"forbidden, even refused": {[]Call{create, goes, {Tool: "start_workflow", Error: "no"}}, 1},
	} {
		if wrong := e.Check(tc.calls); len(wrong) != tc.wrong {
			t.Errorf("%s: wrong = %q", name, wrong)
		}
	}
}

func TestLoadCasesRejects(t *testing.T) {
	good := `{"id":"a","agent":"lead","channel":{"id":1,"name":"c"},"message":{"id":2,"body":"hi"},"expect":{"must_not":["create_task"]}}`
	load := func(raw string) error {
		path := filepath.Join(t.TempDir(), "cases.json")
		os.WriteFile(path, []byte(raw), 0o600)
		_, err := loadCases(path, []string{"create_task"})
		return err
	}
	if err := load("[" + good + "]"); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"id twice":      "[" + good + "," + good + "]",
		"unknown tool":  "[" + strings.Replace(good, "create_task", "creat_task", 1) + "]",
		"unknown field": "[" + strings.Replace(good, "must_not", "mustnt", 1) + "]",
		"other agent":   "[" + strings.Replace(good, "lead", "coder", 1) + "]",
		"no check":      "[" + strings.Replace(good, `"create_task"`, "", 1) + "]",
	} {
		if load(raw) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The case is played by the app itself: @lead gets its real prompt, with the
// real ids, and its calls act on the sandbox and are written down.
func TestRunCase(t *testing.T) {
	c := caseNamed(t, "lead-hands-over-clear-request")
	t.Setenv("FAKE_CLAUDE", `[
		{"name":"create_task","arguments":{"title":"Reminders","kind":"coding","parent_id":564,"reply_to":2404,"session_id":1,"project_id":1}},
		{"name":"give_go","arguments":{"task_id":565,"session_id":1,"message":"@coder build it"}},
		{"name":"submit_review","arguments":{"review_id":1}}]`)
	r := runCase(c, testOptions())
	if !r.Passed() || r.CostUSD != 0.5 || r.Model != "fake" || !slices.Equal(r.Texts, []string{"all done"}) {
		t.Fatalf("run = %+v", r)
	}
	if len(r.Calls) != 3 || r.Calls[0].Error != "" || r.Calls[1].Error != "" || !strings.Contains(r.Calls[2].Error, "not available") {
		t.Fatalf("calls = %+v", r.Calls)
	}
	lead, err := os.ReadFile("../../agents/lead.md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.TrimPrefix(string(lead), "---"), "\n---\n")
	for _, want := range []string{strings.TrimSpace(body), "## Before work starts", "#impl-channels (task 564)", "This channel's: @coder"} {
		if !strings.Contains(r.Request.SystemPrompt, want) {
			t.Errorf("the system prompt lacks %q", want)
		}
	}
	if !strings.Contains(r.Request.Prompt, "task_message 2404:\n\n"+c.Message.Body) {
		t.Errorf("prompt = %s", r.Request.Prompt)
	}
}

func TestRunCaseFailsAndErrors(t *testing.T) {
	c := caseNamed(t, "lead-silent-when-coder-mentioned")
	t.Setenv("FAKE_CLAUDE", `[]`)
	if r := runCase(c, testOptions()); !r.Passed() {
		t.Fatalf("silent: %+v", r)
	}
	t.Setenv("FAKE_CLAUDE", `[{"name":"post_task_message","arguments":{"task_id":564,"session_id":1,"body":"on it"}}]`)
	if r := runCase(c, testOptions()); r.Err != nil || len(r.Wrong) != 1 {
		t.Fatalf("posting: %+v", r)
	}
	// Silent for another reason than its instructions: not a pass.
	for _, broken := range []string{"crash", "no tools"} {
		t.Setenv("FAKE_CLAUDE", broken)
		if r := runCase(c, testOptions()); r.Err == nil {
			t.Fatalf("%s: %+v", broken, r)
		}
	}
}

func TestInstructionsOfAnotherVersion(t *testing.T) {
	c := caseNamed(t, "lead-silent-when-coder-mentioned")
	t.Setenv("FAKE_CLAUDE", `[]`)
	raw, err := os.ReadFile("../../agents/lead.md")
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(raw), "\n## ")
	o := testOptions()
	o.Instructions = []byte(head + "\nOld rules.\n")
	r := runCase(c, o)
	if !strings.Contains(r.Request.SystemPrompt, "Old rules.") || strings.Contains(r.Request.SystemPrompt, "## Soft limits") {
		t.Fatalf("system prompt = %s", r.Request.SystemPrompt)
	}
	if now, _ := os.ReadFile("../../agents/lead.md"); !bytes.Equal(now, raw) {
		t.Fatal("agents/lead.md was changed")
	}
}

func TestSummary(t *testing.T) {
	cases := []Case{{ID: "a"}}
	var b bytes.Buffer
	ok := printSummary(&b, cases, [][]Run{{{CostUSD: 0.1}, {Wrong: []string{"x"}, CostUSD: 0.2}}})
	if !ok || !strings.Contains(b.String(), "1/2  a") || !strings.Contains(b.String(), "$0.30") {
		t.Fatalf("%v: %s", ok, b.String())
	}
	b.Reset()
	if printSummary(&b, cases, [][]Run{{{}, {Err: io.EOF}}}) || !strings.Contains(b.String(), "1/1  a  (1 run(s) could not be judged)") {
		t.Fatal(b.String())
	}
}
