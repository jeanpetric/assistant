package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var searchNow = time.Date(2026, 12, 21, 15, 0, 0, 0, time.Local)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.Local) }

// Every filter alone and together; unknown keys are words.
func TestParseSearch(t *testing.T) {
	for _, c := range []struct {
		q    string
		want SearchQuery
	}{
		{"", SearchQuery{}},
		{"  budget   forecast ", SearchQuery{Words: []string{"budget", "forecast"}}},
		{`"exact phrase" word`, SearchQuery{Words: []string{"word"}, Phrases: []string{"exact phrase"}}},
		{`"unclosed phrase`, SearchQuery{Phrases: []string{"unclosed phrase"}}},
		{`cake -lie -"big lie" -`, SearchQuery{Words: []string{"cake", "-"}, Not: []string{"lie", "big lie"}}},
		{"in:#budget in:inbox IN:#Ideas", SearchQuery{In: []string{"budget", "inbox", "ideas"}}},
		{`from:me from:agent from:@Ana from:Ivo from:"@Ana Kovač"`, SearchQuery{From: []string{"me", "agent", "@Ana", "@Ivo", "@Ana Kovač"}}},
		{"before:2026-12-01", SearchQuery{Before: day(2026, 12, 1)}},
		{"after:2026-12-01", SearchQuery{After: day(2026, 12, 2)}},
		{"on:2026-12-01", SearchQuery{After: day(2026, 12, 1), Before: day(2026, 12, 2)}},
		{"on:today", SearchQuery{After: day(2026, 12, 21), Before: day(2026, 12, 22)}},
		{"on:yesterday", SearchQuery{After: day(2026, 12, 20), Before: day(2026, 12, 21)}},
		{"during:november", SearchQuery{After: day(2026, 11, 1), Before: day(2026, 12, 1)}},
		{"during:prosinac", SearchQuery{After: day(2026, 12, 1), Before: day(2027, 1, 1)}},
		{"during:feb", SearchQuery{After: day(2026, 2, 1), Before: day(2026, 3, 1)}},
		{"during:2025-11", SearchQuery{After: day(2025, 11, 1), Before: day(2025, 12, 1)}},
		{"during:2025", SearchQuery{After: day(2025, 1, 1), Before: day(2026, 1, 1)}},
		// Dates narrow each other.
		{"during:2026 after:2026-03-01 before:2026-04-01 on:2026-03-15", SearchQuery{After: day(2026, 3, 15), Before: day(2026, 3, 16)}},
		{"is:thread is:open is:done has:pr", SearchQuery{Thread: true, Open: true, Done: true, PR: true}},
		{"#12 #x 12", SearchQuery{Words: []string{"#x", "12"}, Tasks: []int64{12}}},
		{"http://x.y/z key:value", SearchQuery{Words: []string{"http://x.y/z", "key:value"}}},
		{`fix in:#budget from:agent "the bug" -flaky during:december is:open has:pr`, SearchQuery{
			Words: []string{"fix"}, Phrases: []string{"the bug"}, Not: []string{"flaky"}, In: []string{"budget"},
			From: []string{"agent"}, After: day(2026, 12, 1), Before: day(2027, 1, 1), Open: true, PR: true}},
	} {
		got, err := ParseSearch(c.q, searchNow)
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q = %+v, want %+v", c.q, got, c.want)
		}
	}
	for _, bad := range []string{"in:", "in:#", "from:", "from:@", "before:12/01", "on:soon", "during:smarch",
		"is:closed", "has:file", "after:2026-12-05 before:2026-12-04"} {
		if _, err := ParseSearch(bad, searchNow); !errors.As(err, new(SearchError)) {
			t.Errorf("%q: err = %v, want a SearchError", bad, err)
		}
	}
	// The FTS5 expressions: words by prefix, phrases exact, quotes doubled, punctuation alone dropped.
	q, _ := ParseSearch(`cok "a ""b" % -"x y" -z`, searchNow)
	if m, n := q.match(), q.notMatch(); m != `"cok"* AND "a b"` || n != `"x y" OR "z"` {
		t.Fatalf("match %q, not %q", m, n)
	}
}

func searchIDs(t *testing.T, s *Store, q string) map[string][]int64 {
	t.Helper()
	r, err := s.Search(context.Background(), q, 50, false)
	if err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	out := map[string][]int64{}
	for g, hs := range map[string][]SearchHit{"message": r.Messages, "task": r.Tasks, "channel": r.Channels, "summary": r.Summaries, "memory": r.Memories} {
		for _, h := range hs {
			if h.Type != g {
				t.Fatalf("%q: a %s among %ss", q, h.Type, g)
			}
			out[g] = append(out[g], h.ID)
		}
	}
	return out
}

func wantHits(t *testing.T, s *Store, q string, want map[string][]int64) {
	t.Helper()
	got := searchIDs(t, s, q)
	if len(want) == 0 && len(got) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q = %v, want %v", q, got, want)
	}
}

// The triggers keep the index current: tasks, messages, summaries and
// memories, made, changed and deleted; diacritics don't matter.
func TestSearchIndexTriggers(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	task := mustTask(t, s, Task{Title: "Čokolada torta", Description: "recept za kolač"})
	wantHits(t, s, "cokolada", map[string][]int64{"task": {task.ID}})
	wantHits(t, s, "kolac", map[string][]int64{"task": {task.ID}})
	wantHits(t, s, "ČOKOLADA", map[string][]int64{"task": {task.ID}})
	wantHits(t, s, "čok", map[string][]int64{"task": {task.ID}}) // a prefix
	task.Title, task.Description = "Vanilla cake", "no chocolate"
	if err := s.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "cokolada", nil)
	wantHits(t, s, "vanilla chocolate", map[string][]int64{"task": {task.ID}})

	m := say(t, s, task.ID, nil, "", "Treba još šećera", false)
	wantHits(t, s, "secera", map[string][]int64{"message": {m.ID}})
	if _, err := s.EditTaskMessage(ctx, m.ID, nil, "Treba još brašna"); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "secera", nil)
	wantHits(t, s, "brasna", map[string][]int64{"message": {m.ID}})

	sess, err := s.CreateSession(ctx, Session{TaskID: task.ID, Mode: "plan", Title: "Baker"})
	if err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "baker", nil) // no summary yet
	if err := s.SetSessionSummary(ctx, sess.ID, "Baked the sponge", 0, 0); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "sponge", map[string][]int64{"summary": {sess.ID}})
	wantHits(t, s, "baker", map[string][]int64{"summary": {sess.ID}})

	mem, err := s.CreateMemory(ctx, Memory{Name: "Oven", Description: "Temperatures", Body: "Fan at 170°C"})
	if err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "oven", map[string][]int64{"memory": {mem.ID}})
	wantHits(t, s, "170", map[string][]int64{"memory": {mem.ID}})
	if _, _, err := s.SetMemoryBody(ctx, MemoryRevision{MemoryID: mem.ID, Body: "Fan at 160"}, nil); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "160", map[string][]int64{"memory": {mem.ID}})
	mem.Description = "Heat"
	if err := s.UpdateMemory(ctx, mem); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "heat", map[string][]int64{"memory": {mem.ID}})
	wantHits(t, s, "170", nil)
	if err := s.DeleteMemory(ctx, mem.ID); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "oven", nil)

	// Deleting the task takes its messages and sessions with it, and out of the index.
	if err := s.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"vanilla", "brasna", "sponge"} {
		wantHits(t, s, q, nil)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM search_index`).Scan(&n)
	var tasks int
	s.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&tasks)
	if n != tasks { // what is left: the tasks the database starts with
		t.Fatalf("%d rows in the index, %d tasks", n, tasks)
	}
}

// Open builds the index when it is missing (an upgraded database) or empty,
// and makes it again when its definition changed; RebuildSearch fills it.
func TestSearchIndexBuiltOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	// A populated database of the last schema without the index, as main before it had one.
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)),
		`INSERT INTO tasks (id, title, description, kind, lane_id, position, project_id, created_at, updated_at) VALUES
			(5, 'Ship it', 'the release', 'coding', 1, 0, 1, 0, 0), (6, 'ideas', 'kanal za ideje', 'channel', 1, 1, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, summary, created_at, updated_at) VALUES
			(7, 5, 'Guard', 'idle', 'plan', 'Shipped the žirafa build', 0, 0), (8, 5, 'Empty', 'idle', 'plan', '', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at) VALUES
			(10, 5, 7, '', 'done @jean', 1, 0), (11, 6, NULL, 'Ana', 'pozdrav svima', 0, 0)`,
		`INSERT INTO memories (id, name, description, body, created_at, updated_at) VALUES (3, 'Deploy', 'how', 'kubectl apply', 0, 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wantHits(t, s, "release", map[string][]int64{"task": {5}})
	wantHits(t, s, "zirafa", map[string][]int64{"summary": {7}})
	wantHits(t, s, "pozdrav", map[string][]int64{"message": {11}})
	wantHits(t, s, "kubectl", map[string][]int64{"memory": {3}})
	wantHits(t, s, "ideje", map[string][]int64{"channel": {6}})
	// Nothing is lost on the way: the tasks, messages and sessions are all there.
	if msgs, err := s.TaskMessages(ctx, 5); err != nil || len(msgs) != 1 {
		t.Fatalf("messages = %v, %v", msgs, err)
	}
	if x, err := s.Session(ctx, 8); err != nil || x.Title != "Empty" {
		t.Fatalf("session = %+v, %v", x, err)
	}

	// Emptied: built again on open.
	s.db.Exec(`DELETE FROM search_index`)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "release", map[string][]int64{"task": {5}})
	// An older definition: made again and filled.
	s.db.Exec(`DROP TABLE search_index`)
	s.db.Exec(`CREATE VIRTUAL TABLE search_index USING fts5(body, title)`)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wantHits(t, s, "kubectl", map[string][]int64{"memory": {3}})
	// A row gone astray is put right by a rebuild.
	s.db.Exec(`DELETE FROM search_index WHERE rowid = 5 * 4`)
	wantHits(t, s, "release", nil)
	if err := s.RebuildSearch(ctx); err != nil {
		t.Fatal(err)
	}
	wantHits(t, s, "release", map[string][]int64{"task": {5}})
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM search_index`).Scan(&n)
	var want int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM tasks) + (SELECT COUNT(*) FROM task_messages) +
		(SELECT COUNT(*) FROM sessions WHERE summary != '') + (SELECT COUNT(*) FROM memories)`).Scan(&want)
	if n != want {
		t.Fatalf("index has %d rows, want %d", n, want)
	}
}

// Rows that come by sync, and a node that joins, are searchable.
func TestSearchAfterSync(t *testing.T) {
	ns := nodes(t, 2)
	a, b := ns[0], ns[1]
	c := mustChannel(t, a, "kitchen")
	th := mustTask(t, a, Task{Title: "Bake bread", ParentID: &c.ID})
	m := say(t, a, th.ID, nil, "", "need more flour", false)
	exchange(t, a, b)
	wantHits(t, b, "flour", map[string][]int64{"message": {m.ID}})
	var root int64
	b.db.QueryRow(`SELECT id FROM task_messages WHERE thread_task_id = ?`, th.ID).Scan(&root)
	wantHits(t, b, "bread", map[string][]int64{"task": {th.ID}, "message": {root}})
	if _, err := a.EditTaskMessage(context.Background(), m.ID, nil, "need yeast"); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	wantHits(t, b, "flour", nil)
	wantHits(t, b, "yeast", map[string][]int64{"message": {m.ID}})
	if err := a.DeleteTask(context.Background(), th.ID); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	wantHits(t, b, "yeast", nil)
}

// The filters, alone and together, and what a hit says about where it is.
func TestSearch(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.Local)
	s.SetClock(func() time.Time { return now })
	at := func(y int, m time.Month, d int) { now = time.Date(y, m, d, 12, 0, 0, 0, time.Local) }
	sess, _ := s.CreateSession(ctx, Session{Mode: "plan", Title: "Worker"})

	at(2026, 11, 3)
	budget := mustChannel(t, s, "budget")
	ideas := mustChannel(t, s, "ideas")
	top := say(t, s, budget.ID, nil, "", "forecast plan for Q1", false)
	slack := say(t, s, budget.ID, nil, "Ana Kovač", "forecast numbers attached", false)
	at(2026, 12, 5)
	th := mustTask(t, s, Task{Title: "Split forecast", ParentID: &budget.ID, Fields: map[string]string{"pull_request": "https://gh/pr/1"}})
	reply := say(t, s, th.ID, &sess.ID, "", "forecast split done", false)
	wf := say(t, s, th.ID, nil, WorkflowAuthor, "forecast step passed", false)
	inbox := mustTask(t, s, Task{Title: "Loose forecast idea"})
	mine := say(t, s, inbox.ID, nil, "", "forecast later", false)
	idea := say(t, s, ideas.ID, nil, "", "forecast as a service", false)
	at(2026, 12, 10)
	if _, err := s.SetTaskStatus(ctx, inbox.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSummary(ctx, sess.ID, "Worked on the forecast", 0, 0); err != nil {
		t.Fatal(err)
	}
	var root int64
	s.db.QueryRow(`SELECT id FROM task_messages WHERE thread_task_id = ?`, th.ID).Scan(&root)

	all := map[string][]int64{"message": {top.ID, slack.ID, root, reply.ID, wf.ID, mine.ID, idea.ID}, "task": {th.ID, inbox.ID}, "summary": {sess.ID}}
	got := searchIDs(t, s, "forecast")
	for g, ids := range all {
		if len(got[g]) != len(ids) {
			t.Fatalf("forecast: %s = %v, want %v", g, got[g], ids)
		}
	}
	type W = map[string][]int64
	for q, want := range map[string]W{
		"forecast in:#budget":                   {"message": {top.ID, slack.ID, root, reply.ID, wf.ID}, "task": {th.ID}},
		"forecast in:budget in:#ideas":          {"message": {top.ID, slack.ID, root, reply.ID, wf.ID, idea.ID}, "task": {th.ID}},
		"forecast in:#inbox":                    {"message": {mine.ID}, "task": {inbox.ID}},
		"forecast in:#nope":                     nil,
		"forecast from:me":                      {"message": {top.ID, root, mine.ID, idea.ID}},
		"forecast from:agent":                   {"message": {reply.ID, wf.ID}, "summary": {sess.ID}},
		"forecast from:@ana":                    {"message": {slack.ID}},
		"forecast from:@kov":                    nil,
		"forecast from:@ana from:me in:#budget": {"message": {top.ID, slack.ID, root}},
		"forecast before:2026-12-01":            {"message": {top.ID, slack.ID}},
		"forecast after:2026-12-04":             {"message": {root, reply.ID, wf.ID, mine.ID, idea.ID}, "task": {th.ID, inbox.ID}, "summary": {sess.ID}},
		"forecast after:2026-12-05":             {"summary": {sess.ID}},
		"forecast on:2026-11-03":                {"message": {top.ID, slack.ID}},
		"forecast during:november":              {"message": {top.ID, slack.ID}},
		"forecast during:2026-12 in:#ideas":     {"message": {idea.ID}},
		"forecast is:thread":                    {"message": {reply.ID, wf.ID}, "task": {th.ID}},
		"forecast is:done":                      {"message": {mine.ID}, "task": {inbox.ID}},
		"forecast is:open in:#inbox":            nil,
		"forecast has:pr":                       {"message": {reply.ID, wf.ID}, "task": {th.ID}},
		"forecast -split -later -numbers -q1":   {"message": {wf.ID, idea.ID}, "task": {inbox.ID}, "summary": {sess.ID}},
		`"forecast split"`:                      {"message": {reply.ID}},
		"fore serv":                             {"message": {idea.ID}},
		"#" + itoa(th.ID):                       {"message": {reply.ID, wf.ID}, "task": {th.ID}},
		"in:#ideas":                             {"message": {idea.ID}, "channel": {ideas.ID}},
		"from:@ana":                             {"message": {slack.ID}},
		"-forecast in:#budget":                  {"channel": {budget.ID}},
		"budget":                                {"channel": {budget.ID}},
		"%":                                     nil,
		"":                                      nil,
	} {
		got := searchIDs(t, s, q)
		for g := range got {
			slicesSort(got[g])
		}
		for g := range want {
			slicesSort(want[g])
		}
		if len(want) == 0 && len(got) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %v, want %v", q, got, want)
		}
	}

	// Where a hit is: a channel's own message, a reply in a thread, an #inbox task's message.
	r, err := s.Search(ctx, "forecast", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	by := map[int64]SearchHit{}
	for _, h := range r.Messages {
		by[h.ID] = h
	}
	if h := by[top.ID]; *h.ChannelID != budget.ID || h.Channel != "budget" || h.Thread != nil || *h.TaskID != budget.ID {
		t.Fatalf("top-level = %+v", h)
	}
	if h := by[reply.ID]; *h.ChannelID != budget.ID || *h.Thread != th.ID || h.Title != "Split forecast" || *h.SessionID != sess.ID || h.Status != "backlog" {
		t.Fatalf("reply = %+v", h)
	}
	if h := by[slack.ID]; h.Author != "Ana Kovač" {
		t.Fatalf("slack = %+v", h)
	}
	if h := by[mine.ID]; h.ChannelID != nil || h.Channel != "inbox" || *h.Thread != inbox.ID || h.Status != "done" {
		t.Fatalf("inbox = %+v", h)
	}
	// Latest first with recent.
	if r.Messages[0].ID != mine.ID && r.Messages[0].ID != idea.ID {
		t.Fatalf("recent first = %+v", r.Messages[0])
	}
	if r.Messages[len(r.Messages)-1].CreatedAt.After(*r.Messages[0].CreatedAt) {
		t.Fatal("not latest first")
	}
	// The thread's root in its channel opens the thread.
	r, _ = s.Search(ctx, "split in:#budget", 50, false)
	for _, h := range r.Messages {
		if h.ID == root && (h.Thread == nil || *h.Thread != th.ID) {
			t.Fatalf("root = %+v", h)
		}
	}
	// Snippets mark what matched; limit caps each group.
	r, _ = s.Search(ctx, "numbers", 50, false)
	if len(r.Messages) != 1 || r.Messages[0].Snippet != "forecast numbers attached" || !reflect.DeepEqual(r.Messages[0].Marks, [][2]int{{9, 16}}) {
		t.Fatalf("snippet = %+v", r.Messages)
	}
	r, _ = s.Search(ctx, "forecast", 2, false)
	if len(r.Messages) != 2 || len(r.Tasks) != 2 {
		t.Fatalf("limit: %d messages, %d tasks", len(r.Messages), len(r.Tasks))
	}
	// Rank: a title match beats a body match.
	r, _ = s.Search(ctx, "split", 50, false)
	if len(r.Tasks) != 1 || len(r.Messages) == 0 {
		t.Fatalf("split = %+v", r)
	}
	if _, err := s.Search(ctx, "is:nothing", 50, false); !errors.As(err, new(SearchError)) {
		t.Fatalf("bad query: %v", err)
	}
}

func TestSnippetMarks(t *testing.T) {
	s, marks := snippetMarks("a \x02čok\x03 b 😀 \x02x\x03\x02\x03")
	if s != "a čok b 😀 x" || !reflect.DeepEqual(marks, [][2]int{{2, 5}, {11, 12}}) {
		t.Fatalf("%q %v", s, marks)
	}
	if !strings.Contains(searchTriggersSQL(), "search_memories_delete") {
		t.Fatal("no memory triggers")
	}
}

func slicesSort(xs []int64) {
	for i := range xs {
		for j := i + 1; j < len(xs); j++ {
			if xs[j] < xs[i] {
				xs[i], xs[j] = xs[j], xs[i]
			}
		}
	}
}
