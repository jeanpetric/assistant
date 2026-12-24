package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Case is one eval: a real moment (who is in the channel, what Jean wrote)
// and what the agent has to do with it.
type Case struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`  // whose turn it is; only "lead" so far
	Source  string `json:"source"` // where it comes from
	Why     string `json:"why"`    // the rule it guards
	Channel struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"channel"`
	Members []string `json:"members"`
	Message struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
	} `json:"message"`
	Expect Expect `json:"expect"`
}

// Expect is checked against the tool calls the agent made, in any order.
type Expect struct {
	Must    []Want   `json:"must"`     // each has to be met by a call that worked
	MustNot []string `json:"must_not"` // tools it may not even try
}

// Want is a call: the tool, arguments that must be equal, and texts that
// arguments must contain. Arguments not listed don't matter.
type Want struct {
	Tool     string            `json:"tool"`
	Args     map[string]any    `json:"args"`
	Contains map[string]string `json:"contains"`
}

// Call is a tool call the agent made; Error is the app's answer when it
// refused it.
type Call struct {
	Tool  string
	Args  map[string]any
	Error string
}

// Check compares the calls with what is expected and says what is wrong;
// nothing when the run passes.
func (e Expect) Check(calls []Call) []string {
	var wrong []string
	for _, w := range e.Must {
		if !slices.ContainsFunc(calls, w.met) {
			wrong = append(wrong, "no successful call "+w.String())
		}
	}
	for _, tool := range e.MustNot {
		if slices.ContainsFunc(calls, func(c Call) bool { return c.Tool == tool }) {
			wrong = append(wrong, "called "+tool+", which it must not")
		}
	}
	return wrong
}

func (w Want) met(c Call) bool {
	if c.Tool != w.Tool || c.Error != "" {
		return false
	}
	for k, v := range w.Args {
		if !reflect.DeepEqual(c.Args[k], v) {
			return false
		}
	}
	for k, part := range w.Contains {
		if s, _ := c.Args[k].(string); !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

func (w Want) String() string {
	s := w.Tool
	if len(w.Args) > 0 {
		s += " " + compact(w.Args)
	}
	for k, part := range w.Contains {
		s += fmt.Sprintf(" with %q in %s", part, k)
	}
	return s
}

func compact(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSpace(b.String())
}

// loadCases reads the cases file. tools are the app's tool names: a typo in
// a must_not would otherwise pass forever.
func loadCases(path string, tools []string) ([]Case, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cases []Case
	if err := dec.Decode(&cases); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		named := slices.Clone(c.Expect.MustNot)
		for _, w := range c.Expect.Must {
			named = append(named, w.Tool)
		}
		switch {
		case c.ID == "" || seen[c.ID]:
			return nil, fmt.Errorf("case %q: the id is missing or used twice", c.ID)
		case c.Agent != "lead":
			return nil, fmt.Errorf("case %s: agent %q: only lead can be evaluated so far", c.ID, c.Agent)
		case c.Channel.ID <= 0 || c.Channel.Name == "" || c.Message.ID <= 0 || c.Message.Body == "":
			return nil, fmt.Errorf("case %s: channel and message need an id and a name or body", c.ID)
		case len(named) == 0:
			return nil, fmt.Errorf("case %s: nothing is expected", c.ID)
		}
		seen[c.ID] = true
		for _, t := range named {
			if !slices.Contains(tools, t) {
				return nil, fmt.Errorf("case %s: the app has no tool %q", c.ID, t)
			}
		}
	}
	return cases, nil
}
