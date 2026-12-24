// Command agents runs the evals of the Channels agents: real moments from
// the channels (cases.json), each given several times to the real claude with
// the agent's instructions as they are now, and judged by the tools it calls.
// It costs money, so it is no part of make test. See README.md.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func main() {
	log.SetFlags(0)
	var (
		o        options
		root     = flag.String("root", ".", "the assistant repo")
		only     = flag.String("case", "", "run only the cases whose id contains this")
		runs     = flag.Int("runs", 5, "how many times each case runs")
		parallel = flag.Int("parallel", 5, "how many run at once")
		rev      = flag.String("rev", "", "take the agent's instructions from this git revision, e.g. cd6ee98; empty: the working tree")
		prompt   = flag.Bool("prompt", false, "also show the full system prompt and message the agent got")
	)
	flag.StringVar(&o.Claude, "claude", "claude", "the claude CLI")
	flag.StringVar(&o.Model, "model", "opus", "the model the agent runs on")
	flag.StringVar(&o.Budget, "budget", "1", "stop a run that costs more than this many dollars")
	flag.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "stop a run after this long")
	flag.Parse()
	o.AgentsDir = filepath.Join(*root, "agents")
	version := "agents/lead.md in the working tree"
	if *rev != "" {
		out, err := exec.Command("git", "-C", *root, "show", *rev+":agents/lead.md").Output()
		if err != nil {
			log.Fatalf("no agents/lead.md at %s: %v", *rev, err)
		}
		o.Instructions, version = out, "agents/lead.md at "+*rev
	}
	if *runs < 1 || *parallel < 1 {
		log.Fatal("-runs and -parallel must be at least 1")
	}
	cases, err := casesFor(filepath.Join(*root, "evals", "agents", "cases.json"), *only, o)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Instructions: %s\nModel: %s, %d run(s) of each case\n\n", version, o.Model, *runs)
	results := runAll(cases, *runs, *parallel, o)
	for i, c := range cases {
		printCase(os.Stdout, c, results[i], *prompt)
	}
	if !printSummary(os.Stdout, cases, results) {
		os.Exit(1)
	}
}

// casesFor loads the cases whose id contains only.
func casesFor(path, only string, o options) ([]Case, error) {
	sb, err := newSandbox(o)
	if err != nil {
		return nil, err
	}
	defer sb.close()
	tools, err := sb.toolNames()
	if err != nil {
		return nil, err
	}
	all, err := loadCases(path, tools)
	if err != nil {
		return nil, err
	}
	var cases []Case
	for _, c := range all {
		if strings.Contains(c.ID, only) {
			cases = append(cases, c)
		}
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no case has %q in its id", only)
	}
	return cases, nil
}

// runAll runs each case runs times; the results are in the cases' order.
func runAll(cases []Case, runs, parallel int, o options) [][]Run {
	out := make([][]Run, len(cases))
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, c := range cases {
		out[i] = make([]Run, runs)
		for j := range runs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				out[i][j] = runCase(c, o)
			}()
		}
	}
	wg.Wait()
	return out
}

func indent(s, by string) string {
	return by + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n"+by)
}

func printCase(w io.Writer, c Case, runs []Run, prompt bool) {
	fmt.Fprintf(w, "━━━ %s\n%s\nFrom: %s\n\n", c.ID, c.Why, c.Source)
	fmt.Fprintf(w, "Jean writes in #%s (members: @lead, %s):\n%s\n\n", c.Channel.Name, strings.Join(c.Members, ", "), indent(c.Message.Body, "  > "))
	if prompt {
		req := runs[0].Request
		fmt.Fprintf(w, "System prompt:\n%s\n\nMessage:\n%s\n\n", indent(req.SystemPrompt, "  | "), indent(req.Prompt, "  | "))
	}
	fmt.Fprintf(w, "Expected of @%s:\n", c.Agent)
	for _, m := range c.Expect.Must {
		fmt.Fprintf(w, "  must call      %s\n", m)
	}
	if len(c.Expect.MustNot) > 0 {
		fmt.Fprintf(w, "  must not call  %s\n", strings.Join(c.Expect.MustNot, ", "))
	}
	for i, r := range runs {
		verdict := "PASS"
		switch {
		case r.Err != nil:
			verdict = "ERROR (not counted): " + r.Err.Error()
		case !r.Passed():
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "\nRun %d: %s  ($%.2f, %s)\n", i+1, verdict, r.CostUSD, r.Took.Round(time.Second))
		for _, x := range r.Wrong {
			fmt.Fprintf(w, "  why: %s\n", x)
		}
		if len(r.Calls) == 0 {
			fmt.Fprintln(w, "  called nothing")
		}
		for _, call := range r.Calls {
			fmt.Fprintf(w, "  called %s %s\n", call.Tool, compact(call.Args))
			if call.Error != "" {
				fmt.Fprintf(w, "    refused: %s\n", call.Error)
			}
		}
		if len(r.Texts) > 0 {
			fmt.Fprintf(w, "  wrote only in its own session:\n%s\n", indent(strings.Join(r.Texts, "\n"), "    "))
		}
	}
	fmt.Fprintln(w)
}

// printSummary tells whether every run could be judged.
func printSummary(w io.Writer, cases []Case, results [][]Run) bool {
	fmt.Fprintln(w, "━━━ Result")
	cost, judged := 0.0, true
	for i, c := range cases {
		passed, counted := 0, 0
		for _, r := range results[i] {
			cost += r.CostUSD
			if r.Err != nil {
				judged = false
				continue
			}
			counted++
			if r.Passed() {
				passed++
			}
		}
		note := ""
		if n := len(results[i]) - counted; n > 0 {
			note = fmt.Sprintf("  (%d run(s) could not be judged)", n)
		}
		fmt.Fprintf(w, "  %d/%d  %s%s\n", passed, counted, c.ID, note)
	}
	fmt.Fprintf(w, "Cost: $%.2f\n", cost)
	return judged
}
