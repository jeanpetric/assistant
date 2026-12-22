// Package agentfiles keeps Channels' agents and teams, and the skills, as
// Markdown files in a directory (agents_dir, usually in a git repository), so
// several computers share them (task #48, docs/channels.md). One file per
// agent, <handle without @>.md, per team, teams/<handle without @>.md, and
// per skill, skills/<slug of its name>.md: a frontmatter of the settings,
// then the instructions (a team's playbook, a skill's prompt template).
package agentfiles

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// AgentFile is an agent as its file has it: skills by name, the handle in
// the file's name.
type AgentFile struct {
	Handle       string
	Name         string
	Role         string
	Model        string
	Skills       []string
	CanStartWork bool
	Paused       bool
	MaxRounds    int
	DailyTurns   int
	Instructions string
}

// TeamFile is a team as its file has it: agents by handle.
type TeamFile struct {
	Handle    string
	Name      string
	MaxRounds int
	Agents    []string
	Playbook  string
}

// SkillFile is a skill as its file has it; its name gives the file's.
type SkillFile struct {
	Name        string
	Description string
	Model       string
	Artifact    bool
	Body        string // the prompt template
}

// field is one frontmatter line.
type field struct{ key, value string }

func render(fields []field, body string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	for _, f := range fields {
		b.WriteString(f.key + ":")
		if f.value != "" {
			b.WriteString(" " + f.value)
		}
		b.WriteString("\n")
	}
	b.WriteString("---\n")
	if body = strings.TrimSpace(body); body != "" {
		b.WriteString("\n" + body + "\n")
	}
	return []byte(b.String())
}

// RenderAgent is an agent's file.
func RenderAgent(a AgentFile) []byte {
	return render([]field{
		{"name", str(a.Name)},
		{"role", str(a.Role)},
		{"model", str(a.Model)},
		{"skills", list(a.Skills)},
		{"can_start_work", strconv.FormatBool(a.CanStartWork)},
		{"paused", strconv.FormatBool(a.Paused)},
		{"max_rounds", strconv.Itoa(a.MaxRounds)},
		{"daily_turns", strconv.Itoa(a.DailyTurns)},
	}, a.Instructions)
}

// RenderTeam is a team's file.
func RenderTeam(t TeamFile) []byte {
	return render([]field{
		{"name", str(t.Name)},
		{"max_rounds", strconv.Itoa(t.MaxRounds)},
		{"agents", list(t.Agents)},
	}, t.Playbook)
}

// RenderSkill is a skill's file.
func RenderSkill(x SkillFile) []byte {
	return render([]field{
		{"name", str(x.Name)},
		{"description", str(x.Description)},
		{"model", str(x.Model)},
		{"artifact", strconv.FormatBool(x.Artifact)},
	}, x.Body)
}

// str writes a string plainly when YAML would read it back the same, else
// double-quoted.
func str(s string) string {
	if s == "" {
		return ""
	}
	plain := s == strings.TrimSpace(s) && !strings.ContainsAny(s, "\n\t\"#") && !strings.Contains(s, ": ") &&
		!strings.HasSuffix(s, ":") && !strings.ContainsRune("[]{}'&*!|>%@`,?-:", rune(s[0]))
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "null", "~", "on", "off":
		plain = false
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		plain = false
	}
	if plain {
		return s
	}
	q, _ := json.Marshal(s)
	return string(q)
}

func list(xs []string) string {
	if xs == nil {
		xs = []string{}
	}
	q, _ := json.Marshal(xs)
	return string(q)
}

// parse splits a file into its frontmatter (key: value lines, block lists
// joined into a flow list) and body.
func parse(raw []byte) (map[string]string, string, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, "", fmt.Errorf("no frontmatter: the file starts with ---")
	}
	rest := text[len("---\n"):]
	var front, body string
	if strings.HasPrefix(rest, "---\n") || rest == "---" {
		front, body = "", strings.TrimPrefix(rest, "---")
	} else {
		end := strings.Index(rest, "\n---\n")
		if end < 0 {
			if !strings.HasSuffix(rest, "\n---") {
				return nil, "", fmt.Errorf("the frontmatter has no closing ---")
			}
			end = len(rest) - len("\n---")
			front, body = rest[:end], ""
		} else {
			front, body = rest[:end], rest[end+len("\n---\n"):]
		}
	}
	fields := map[string]string{}
	var listKey string
	var items []string
	flush := func() {
		if listKey != "" && items != nil {
			fields[listKey] = list(items)
		}
		listKey, items = "", nil
	}
	sc := bufio.NewScanner(strings.NewReader(front))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if listKey != "" && strings.HasPrefix(trimmed, "- ") {
			v, err := unquote(strings.TrimSpace(trimmed[2:]))
			if err != nil {
				return nil, "", fmt.Errorf("line %d: %w", n, err)
			}
			items = append(items, v)
			continue
		}
		flush()
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) == "" || key != strings.TrimSpace(key) {
			return nil, "", fmt.Errorf("line %d: want key: value, got %q", n, line)
		}
		value = strings.TrimSpace(value)
		if _, dup := fields[key]; dup {
			return nil, "", fmt.Errorf("line %d: %s twice", n, key)
		}
		if value == "" {
			listKey = key // a block list may follow; else it stays empty
			fields[key] = ""
			continue
		}
		fields[key] = value
	}
	flush()
	return fields, strings.TrimSpace(body), nil
}

func unquote(v string) (string, error) {
	switch {
	case strings.HasPrefix(v, `"`):
		var s string
		if err := json.Unmarshal([]byte(v), &s); err != nil {
			return "", fmt.Errorf("bad quoted string %s", v)
		}
		return s, nil
	case strings.HasPrefix(v, "'"):
		if len(v) < 2 || !strings.HasSuffix(v, "'") {
			return "", fmt.Errorf("bad quoted string %s", v)
		}
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'"), nil
	}
	if i := strings.Index(v, " #"); i >= 0 { // a comment
		v = strings.TrimSpace(v[:i])
	}
	return v, nil
}

// reader takes typed values out of a frontmatter, keeping the first error.
type reader struct {
	fields map[string]string
	err    error
}

func (r *reader) str(key string) string {
	v, err := unquote(r.fields[key])
	r.fail(key, err)
	delete(r.fields, key)
	return v
}

func (r *reader) int(key string) int {
	v := r.str(key)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err == nil && n < 0 {
		err = fmt.Errorf("want 0 or more")
	}
	r.fail(key, err)
	return n
}

func (r *reader) bool(key string) bool {
	switch v := strings.ToLower(r.str(key)); v {
	case "", "false", "no", "off":
		return false
	case "true", "yes", "on":
		return true
	default:
		r.fail(key, fmt.Errorf("want true or false, got %q", v))
		return false
	}
}

func (r *reader) list(key string) []string {
	v := r.fields[key]
	delete(r.fields, key)
	out := []string{}
	if v == "" {
		return out
	}
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		x, err := unquote(v) // a single item
		r.fail(key, err)
		return append(out, x)
	}
	if json.Unmarshal([]byte(v), &out) == nil {
		return out
	}
	out = []string{}
	for _, item := range strings.Split(v[1:len(v)-1], ",") {
		x, err := unquote(strings.TrimSpace(item))
		r.fail(key, err)
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (r *reader) fail(key string, err error) {
	if err != nil && r.err == nil {
		r.err = fmt.Errorf("%s: %w", key, err)
	}
}

// done fails on keys nobody read: a typo would otherwise be lost.
func (r *reader) done() error {
	if r.err != nil {
		return r.err
	}
	for k := range r.fields {
		return fmt.Errorf("unknown key %s", k)
	}
	return nil
}

// ParseAgent reads an agent's file; handle comes from its name.
func ParseAgent(handle string, raw []byte) (AgentFile, error) {
	fields, body, err := parse(raw)
	if err != nil {
		return AgentFile{}, err
	}
	r := &reader{fields: fields}
	a := AgentFile{
		Handle: handle, Name: r.str("name"), Role: r.str("role"), Model: r.str("model"), Skills: r.list("skills"),
		CanStartWork: r.bool("can_start_work"), Paused: r.bool("paused"), MaxRounds: r.int("max_rounds"),
		DailyTurns: r.int("daily_turns"), Instructions: body,
	}
	return a, r.done()
}

// ParseTeam reads a team's file; handle comes from its name.
func ParseTeam(handle string, raw []byte) (TeamFile, error) {
	fields, body, err := parse(raw)
	if err != nil {
		return TeamFile{}, err
	}
	r := &reader{fields: fields}
	t := TeamFile{Handle: handle, Name: r.str("name"), MaxRounds: r.int("max_rounds"), Agents: r.list("agents"), Playbook: body}
	return t, r.done()
}

// ParseSkill reads a skill's file; it must have a name.
func ParseSkill(raw []byte) (SkillFile, error) {
	fields, body, err := parse(raw)
	if err != nil {
		return SkillFile{}, err
	}
	r := &reader{fields: fields}
	x := SkillFile{Name: r.str("name"), Description: r.str("description"), Model: r.str("model"), Artifact: r.bool("artifact"), Body: body}
	if err := r.done(); err != nil {
		return x, err
	}
	if strings.TrimSpace(x.Name) == "" {
		return x, fmt.Errorf("no name")
	}
	return x, nil
}
