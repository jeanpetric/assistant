package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

// The search index (docs/channels.md, Search): an FTS5 table over task titles
// and descriptions, activity messages, session summaries and memories. It is
// this computer's (in localTables) and derived from synced rows, so it is not
// a migration: Open makes it (again) when it is missing or its definition
// changed, rebuilds it when it is empty while there is something to index,
// and replaces its triggers, which keep it current, like the sync triggers.
// Rows applied by sync go through the same triggers.
//
// A row's rowid is its source's id times 4 plus its type, so a trigger finds
// it without a scan.
const searchIndexSQL = `CREATE VIRTUAL TABLE search_index USING fts5(
	body, title, author, kind UNINDEXED, ref UNINDEXED,
	tokenize = 'unicode61 remove_diacritics 2'
)`

// The FTS5 table and its shadow tables, all local (see localTables).
var searchTables = []string{"search_index", "search_index_data", "search_index_idx", "search_index_content",
	"search_index_docsize", "search_index_config"}

// What a row of the index is, and its rowid's last two bits.
const (
	searchTask    = "task"
	searchMessage = "message"
	searchSummary = "summary"
	searchMemory  = "memory"
)

// searchSources: for each type, its rowid offset, its table, and the values
// of body, title and author of a row (X.) of it; a session is indexed only
// with a summary.
var searchSources = []struct {
	kind, table, body, title, author, when string
	n                                      int
}{
	{searchTask, "tasks", "X.description", "X.title", "''", "1", 0},
	{searchMessage, "task_messages", "X.body", "''", "X.author", "1", 1},
	{searchSummary, "sessions", "X.summary", "X.title", "''", "X.summary != ''", 2},
	{searchMemory, "memories", "X.description || char(10) || X.body", "X.name", "''", "1", 3},
}

// searchColumns: the columns whose change changes a row of the index.
var searchColumns = map[string]string{
	"tasks": "title, description", "task_messages": "body, author", "sessions": "title, summary",
	"memories": "name, description, body",
}

func searchTriggersSQL() string {
	var b strings.Builder
	for _, src := range searchSources {
		ins := func(row string) string {
			r := func(s string) string { return strings.ReplaceAll(s, "X.", row+".") }
			return fmt.Sprintf(`
	DELETE FROM search_index WHERE rowid = %[1]s.id * 4 + %[2]d;
	INSERT INTO search_index (rowid, body, title, author, kind, ref)
		SELECT %[1]s.id * 4 + %[2]d, %[3]s, %[4]s, %[5]s, '%[6]s', %[1]s.id WHERE %[7]s;`,
				row, src.n, r(src.body), r(src.title), r(src.author), src.kind, r(src.when))
		}
		fmt.Fprintf(&b, "CREATE TRIGGER search_%[1]s_insert AFTER INSERT ON %[1]s BEGIN%[2]s\nEND;\n", src.table, ins("NEW"))
		fmt.Fprintf(&b, "CREATE TRIGGER search_%[1]s_update AFTER UPDATE OF id, %[2]s ON %[1]s BEGIN\n\tDELETE FROM search_index WHERE rowid = OLD.id * 4 + %[3]d;%[4]s\nEND;\n",
			src.table, searchColumns[src.table], src.n, ins("NEW"))
		fmt.Fprintf(&b, "CREATE TRIGGER search_%[1]s_delete AFTER DELETE ON %[1]s BEGIN\n\tDELETE FROM search_index WHERE rowid = OLD.id * 4 + %[2]d;\nEND;\n",
			src.table, src.n)
	}
	return b.String()
}

// installSearch makes the index and its triggers (see searchIndexSQL).
func (s *Store) installSearch(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var def string
		err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE name = 'search_index'`).Scan(&def)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if def != searchIndexSQL {
			if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS search_index`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, searchIndexSQL); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'search\_%' ESCAPE '\'`)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			names = append(names, n)
		}
		rows.Close()
		for _, n := range names {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER "`+n+`"`); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, searchTriggersSQL()); err != nil {
			return err
		}
		var indexed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM search_index)`).Scan(&indexed); err != nil {
			return err
		}
		if indexed {
			return nil
		}
		return rebuildSearchTx(ctx, tx)
	})
}

// RebuildSearch fills the index afresh from its sources.
func (s *Store) RebuildSearch(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return rebuildSearchTx(ctx, tx) })
}

func rebuildSearchTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_index`); err != nil {
		return err
	}
	for _, src := range searchSources {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO search_index (rowid, body, title, author, kind, ref)
			SELECT X.id * 4 + %d, %s, %s, %s, '%s', X.id FROM %s X WHERE %s`,
			src.n, src.body, src.title, src.author, src.kind, src.table, src.when))
		if err != nil {
			return fmt.Errorf("index %s: %w", src.table, err)
		}
	}
	return nil
}

// ---------- the query ----------

// SearchQuery is a parsed search (Slack's syntax): free words and phrases
// that must all be there, words and phrases that must not, and filters.
type SearchQuery struct {
	Words   []string  `json:"words,omitempty"`   // each matches a word that starts with it
	Phrases []string  `json:"phrases,omitempty"` // "exact phrase"
	Not     []string  `json:"not,omitempty"`     // -word, -"phrase"
	In      []string  `json:"in,omitempty"`      // channel names; "inbox"
	From    []string  `json:"from,omitempty"`    // "me", "agent", "@Name"
	Tasks   []int64   `json:"tasks,omitempty"`   // #123: in that task
	After   time.Time `json:"after,omitzero"`    // created at or after
	Before  time.Time `json:"before,omitzero"`   // created before
	Thread  bool      `json:"thread,omitempty"`  // is:thread
	Open    bool      `json:"open,omitempty"`    // is:open
	Done    bool      `json:"done,omitempty"`    // is:done
	PR      bool      `json:"pr,omitempty"`      // has:pr
}

// SearchError is a query the parser can't take (400).
type SearchError struct{ Msg string }

func (e SearchError) Error() string { return e.Msg }

// Empty: nothing to search for and nothing to filter by.
func (q SearchQuery) Empty() bool {
	return len(q.Words) == 0 && len(q.Phrases) == 0 && !q.filtered()
}

func (q SearchQuery) text() bool { return len(q.Words) > 0 || len(q.Phrases) > 0 }

func (q SearchQuery) filtered() bool {
	return len(q.Not) > 0 || len(q.In) > 0 || len(q.From) > 0 || len(q.Tasks) > 0 || !q.After.IsZero() ||
		!q.Before.IsZero() || q.Thread || q.Open || q.Done || q.PR
}

// searchTokens splits a query into tokens: a quoted phrase is one (with a
// leading - or key: kept), the rest split on spaces. An unclosed quote runs
// to the end.
func searchTokens(q string) []string {
	var out []string
	rs := []rune(q)
	for i := 0; i < len(rs); {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		j := i
		for j < len(rs) && !unicode.IsSpace(rs[j]) {
			if rs[j] == '"' {
				k := j + 1
				for k < len(rs) && rs[k] != '"' {
					k++
				}
				j = min(k+1, len(rs))
				continue
			}
			j++
		}
		out = append(out, string(rs[i:j]))
		i = j
	}
	return out
}

func unquote(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, `"`, " ")), " ")
}

var monthNames = map[string]time.Month{}

func init() {
	for m := time.January; m <= time.December; m++ {
		monthNames[strings.ToLower(m.String())] = m
		monthNames[strings.ToLower(m.String()[:3])] = m
	}
	for i, n := range []string{"siječanj", "veljača", "ožujak", "travanj", "svibanj", "lipanj", "srpanj", "kolovoz",
		"rujan", "listopad", "studeni", "prosinac"} {
		monthNames[n] = time.Month(i + 1)
	}
	monthNames["sept"] = time.September
}

// ParseSearch reads a query in Slack's syntax (docs/channels.md, Search)
// with now (local time) for today, yesterday and a month without a year.
// Unknown key:value tokens are plain words.
func ParseSearch(raw string, now time.Time) (SearchQuery, error) {
	var q SearchQuery
	day := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, now.Location())
	}
	date := func(v string) (time.Time, error) {
		switch strings.ToLower(v) {
		case "today":
			return day(now), nil
		case "yesterday":
			return day(now).AddDate(0, 0, -1), nil
		}
		t, err := time.ParseInLocation("2006-01-02", v, now.Location())
		if err != nil {
			return t, SearchError{fmt.Sprintf("bad date %q: use YYYY-MM-DD, today or yesterday", v)}
		}
		return t, nil
	}
	// narrow keeps the latest start and the earliest end.
	narrow := func(from, to time.Time) {
		if !from.IsZero() && from.After(q.After) {
			q.After = from
		}
		if !to.IsZero() && (q.Before.IsZero() || to.Before(q.Before)) {
			q.Before = to
		}
	}
	for _, tok := range searchTokens(raw) {
		neg := strings.HasPrefix(tok, "-") && len(tok) > 1
		if neg {
			if w := unquote(tok[1:]); w != "" {
				q.Not = append(q.Not, w)
			}
			continue
		}
		if strings.HasPrefix(tok, `"`) {
			if p := unquote(tok); p != "" {
				q.Phrases = append(q.Phrases, p)
			}
			continue
		}
		if k, v, ok := strings.Cut(tok, ":"); ok {
			key, v := strings.ToLower(k), unquote(v)
			handled := true
			switch key {
			case "in":
				name := strings.ToLower(strings.TrimPrefix(v, "#"))
				if name == "" {
					return q, SearchError{"in: needs a channel, e.g. in:#budget or in:#inbox"}
				}
				q.In = append(q.In, name)
			case "from":
				switch who := strings.ToLower(v); {
				case who == "me" || who == "agent":
					q.From = append(q.From, who)
				case strings.TrimPrefix(v, "@") != "":
					q.From = append(q.From, "@"+strings.TrimPrefix(v, "@"))
				default:
					return q, SearchError{"from: needs me, agent or @Name"}
				}
			case "before", "after", "on":
				t, err := date(v)
				if err != nil {
					return q, err
				}
				switch key {
				case "before":
					narrow(time.Time{}, t)
				case "after":
					narrow(t.AddDate(0, 0, 1), time.Time{})
				default:
					narrow(t, t.AddDate(0, 0, 1))
				}
			case "during":
				from, to, err := during(v, now)
				if err != nil {
					return q, err
				}
				narrow(from, to)
			case "is":
				switch strings.ToLower(v) {
				case "thread":
					q.Thread = true
				case "open":
					q.Open = true
				case "done":
					q.Done = true
				default:
					return q, SearchError{fmt.Sprintf("is:%s: use is:thread, is:open or is:done", v)}
				}
			case "has":
				if strings.ToLower(v) != "pr" {
					return q, SearchError{fmt.Sprintf("has:%s: only has:pr is known", v)}
				}
				q.PR = true
			default:
				handled = false
			}
			if handled {
				continue
			}
		}
		if id, err := strconv.ParseInt(strings.TrimPrefix(tok, "#"), 10, 64); err == nil && strings.HasPrefix(tok, "#") && id > 0 {
			q.Tasks = append(q.Tasks, id)
			continue
		}
		if w := unquote(tok); w != "" {
			q.Words = append(q.Words, w)
		}
	}
	if !q.After.IsZero() && !q.Before.IsZero() && !q.After.Before(q.Before) {
		return q, SearchError{"the dates leave no time between them"}
	}
	return q, nil
}

// during: a month by name (the latest one not after now), YYYY-MM, or a year.
func during(v string, now time.Time) (time.Time, time.Time, error) {
	loc := now.Location()
	if m, ok := monthNames[strings.ToLower(v)]; ok {
		y := now.Year()
		if m > now.Month() {
			y--
		}
		from := time.Date(y, m, 1, 0, 0, 0, 0, loc)
		return from, from.AddDate(0, 1, 0), nil
	}
	if t, err := time.ParseInLocation("2006-01", v, loc); err == nil {
		return t, t.AddDate(0, 1, 0), nil
	}
	if t, err := time.ParseInLocation("2006", v, loc); err == nil {
		return t, t.AddDate(1, 0, 0), nil
	}
	return time.Time{}, time.Time{}, SearchError{fmt.Sprintf("bad during:%s: use a month (december, prosinac), YYYY-MM or YYYY", v)}
}

// ftsPhrase is s as one FTS5 phrase, or "" when it has no word in it.
func ftsPhrase(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return ""
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// match is the FTS5 expression for the words and phrases that must be there.
func (q SearchQuery) match() string {
	var parts []string
	for _, w := range q.Words {
		if p := ftsPhrase(w); p != "" {
			parts = append(parts, p+"*")
		}
	}
	for _, ph := range q.Phrases {
		if p := ftsPhrase(ph); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " AND ")
}

func (q SearchQuery) notMatch() string {
	var parts []string
	for _, w := range q.Not {
		if p := ftsPhrase(w); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " OR ")
}

// ---------- results ----------

// SearchHit is one result: a message, a task (a thread or an #inbox task),
// a channel, a session's summary or a memory.
type SearchHit struct {
	Type      string     `json:"type"`                 // message, task, channel, summary, memory
	ID        int64      `json:"id"`                   // the message's, task's, session's or memory's
	TaskID    *int64     `json:"task_id"`              // the task it is in (a channel's own messages: the channel)
	Title     string     `json:"title"`                // the task's title, the session's, the memory's name
	Kind      string     `json:"kind,omitempty"`       // the task's kind
	Status    string     `json:"status,omitempty"`     // the task's status
	Archived  bool       `json:"archived,omitempty"`   // the task is archived
	ChannelID *int64     `json:"channel_id"`           // its channel; null: #inbox, or no task
	Channel   string     `json:"channel,omitempty"`    // its channel's name, "inbox", or "" without a task
	Thread    *int64     `json:"thread_id"`            // the thread it opens or is in; null: a channel's own message
	Author    string     `json:"author,omitempty"`     // a message's Slack author or Workflow
	SessionID *int64     `json:"session_id,omitempty"` // a message's or summary's session
	Snippet   string     `json:"snippet"`
	Marks     [][2]int   `json:"marks"` // matched parts of snippet: [start, end) in UTF-16 units
	CreatedAt *time.Time `json:"created_at"`
}

// SearchResults are grouped as in Slack: messages, then threads and tasks,
// channels, session summaries and memories; each by rank, or latest first.
type SearchResults struct {
	Query     SearchQuery `json:"query"`
	Messages  []SearchHit `json:"messages"`
	Tasks     []SearchHit `json:"tasks"`
	Channels  []SearchHit `json:"channels"`
	Summaries []SearchHit `json:"summaries"`
	Memories  []SearchHit `json:"memories"`
}

// Search runs a query (ParseSearch) and returns at most limit hits a group.
// Sorted by relevance with words to match, else (or with recent) latest first.
func (s *Store) Search(ctx context.Context, raw string, limit int, recent bool) (SearchResults, error) {
	res := SearchResults{Messages: []SearchHit{}, Tasks: []SearchHit{}, Channels: []SearchHit{}, Summaries: []SearchHit{}, Memories: []SearchHit{}}
	q, err := ParseSearch(raw, s.now())
	if err != nil {
		return res, err
	}
	res.Query = q
	if q.Empty() {
		return res, nil
	}
	if limit <= 0 {
		limit = 50
	}
	match := q.match()
	if q.text() && match == "" {
		return res, nil // only punctuation: nothing can match
	}
	created := `CASE search_index.kind WHEN 'task' THEN t.created_at WHEN 'message' THEN m.created_at
		WHEN 'summary' THEN se.summary_at ELSE mem.updated_at END`
	snippet := `snippet(search_index, -1, char(2), char(3), '…', 16)`
	score := `bm25(search_index, 1.0, 4.0, 1.0, 0.0, 0.0)`
	var where []string
	var args []any
	if match != "" {
		where = append(where, `search_index MATCH ?`)
		args = append(args, match)
	} else {
		snippet = `substr(CASE WHEN search_index.body != '' THEN search_index.body ELSE search_index.title END, 1, 200)`
		score = `0`
	}
	if not := q.notMatch(); not != "" {
		where = append(where, `search_index.rowid NOT IN (SELECT rowid FROM search_index WHERE search_index MATCH ?)`)
		args = append(args, not)
	}
	if len(q.In) > 0 {
		var ors []string
		for _, name := range q.In {
			if name == InboxChannel {
				ors = append(ors, `(t.id IS NOT NULL AND t.parent_id IS NULL AND t.kind != 'channel')`)
				continue
			}
			ors = append(ors, `c.title = ?`)
			args = append(args, name)
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	if len(q.From) > 0 {
		var ors []string
		for _, who := range q.From {
			switch who {
			case "me":
				ors = append(ors, `(search_index.kind = 'message' AND m.session_id IS NULL AND m.author = '')`)
			case "agent":
				ors = append(ors, `(search_index.kind = 'message' AND (m.session_id IS NOT NULL OR m.author = ?)) OR search_index.kind = 'summary'`)
				args = append(args, WorkflowAuthor)
			default:
				ors = append(ors, `(search_index.kind = 'message' AND m.session_id IS NULL AND m.author NOT IN ('', ?)
					AND lower(m.author) LIKE ? ESCAPE '\')`)
				args = append(args, WorkflowAuthor, strings.ToLower(likeEscaper.Replace(strings.TrimPrefix(who, "@")))+"%")
			}
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	if len(q.Tasks) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(q.Tasks)), ", ")
		where = append(where, `t.id IN (`+marks+`)`)
		for _, id := range q.Tasks {
			args = append(args, id)
		}
	}
	if !q.After.IsZero() {
		where = append(where, created+` >= ?`)
		args = append(args, q.After.UnixMilli())
	}
	if !q.Before.IsZero() {
		where = append(where, created+` < ?`)
		args = append(args, q.Before.UnixMilli())
	}
	if q.Thread {
		where = append(where, `t.parent_id IS NOT NULL`)
	}
	switch {
	case q.Open && q.Done:
		where = append(where, `t.id IS NOT NULL`)
	case q.Open:
		where = append(where, `t.status != 'done' AND t.archived_at IS NULL`)
	case q.Done:
		where = append(where, `t.status = 'done'`)
	}
	if q.PR {
		where = append(where, `EXISTS (SELECT 1 FROM task_fields f WHERE f.task_id = t.id AND f.key = 'pull_request' AND f.value != '')`)
	}
	if len(where) == 0 {
		where = append(where, "1")
	}
	order := "score, created DESC"
	if recent || match == "" {
		order = "created DESC, score"
	}
	// A group may hold at most limit; read enough for every group to fill.
	args = append(args, limit*5)
	rows, err := s.db.QueryContext(ctx, `SELECT search_index.kind, search_index.ref, `+snippet+`, `+score+` AS score, `+created+` AS created,
		t.id, COALESCE(t.title, se.title, mem.name, ''), COALESCE(t.kind, ''), COALESCE(t.status, ''), t.archived_at IS NOT NULL,
		t.parent_id, c.id, COALESCE(c.title, ''), COALESCE(m.author, ''), COALESCE(m.session_id, se.id), m.thread_task_id
		FROM search_index
		LEFT JOIN task_messages m ON search_index.kind = 'message' AND m.id = search_index.ref
		LEFT JOIN sessions se ON search_index.kind = 'summary' AND se.id = search_index.ref
		LEFT JOIN memories mem ON search_index.kind = 'memory' AND mem.id = search_index.ref
		LEFT JOIN tasks t ON t.id = CASE search_index.kind WHEN 'task' THEN search_index.ref WHEN 'message' THEN m.task_id
			WHEN 'summary' THEN se.task_id END
		LEFT JOIN tasks c ON c.id = CASE WHEN t.kind = 'channel' THEN t.id ELSE t.parent_id END
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+order+` LIMIT ?`, args...)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	for rows.Next() {
		var h SearchHit
		var kind, snip string
		var score float64
		var createdMs, taskID, parentID, channelID, sessionID, threadTask sql.NullInt64
		if err := rows.Scan(&kind, &h.ID, &snip, &score, &createdMs, &taskID, &h.Title, &h.Kind, &h.Status, &h.Archived,
			&parentID, &channelID, &h.Channel, &h.Author, &sessionID, &threadTask); err != nil {
			return res, err
		}
		h.Snippet, h.Marks = snippetMarks(snip)
		h.CreatedAt = fromNullMillis(createdMs)
		h.TaskID, h.ChannelID, h.SessionID = fromNullID(taskID), fromNullID(channelID), fromNullID(sessionID)
		if taskID.Valid && !channelID.Valid {
			h.Channel = InboxChannel
		}
		if taskID.Valid && h.Kind != KindChannel {
			h.Thread = fromNullID(taskID)
		}
		if threadTask.Valid {
			h.Thread = fromNullID(threadTask) // a channel's message starting a thread
		}
		var group *[]SearchHit
		switch kind {
		case searchMessage:
			h.Type, group = "message", &res.Messages
		case searchTask:
			if h.Kind == KindChannel {
				h.Type, group = "channel", &res.Channels
			} else {
				h.Type, group = "task", &res.Tasks
			}
		case searchSummary:
			h.Type, group = "summary", &res.Summaries
		default:
			h.Type, group = "memory", &res.Memories
		}
		if kind != searchMessage {
			h.Author = ""
		}
		if len(*group) < limit {
			*group = append(*group, h)
		}
	}
	return res, rows.Err()
}

// snippetMarks takes FTS5's markers (char 2 and 3) out of a snippet and
// returns where they were, in UTF-16 units as JavaScript counts.
func snippetMarks(s string) (string, [][2]int) {
	var b strings.Builder
	marks := [][2]int{}
	n, start := 0, -1
	for _, r := range s {
		switch r {
		case 2:
			start = n
		case 3:
			if start >= 0 && n > start {
				marks = append(marks, [2]int{start, n})
			}
			start = -1
		default:
			b.WriteRune(r)
			n += len(utf16.Encode([]rune{r}))
		}
	}
	return b.String(), marks
}
