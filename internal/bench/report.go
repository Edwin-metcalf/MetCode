package bench

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

type Group struct {
	Model string
	Task  string
	// RalphMax is 0 for single-turn rows; Ralph rows group apart by their cap,
	// so a loop is never averaged together with a single turn.
	RalphMax int
	Rows     []Result
}

// label names the group in warnings: model / task, plus the ralph cap if any.
func (g Group) label() string {
	if g.RalphMax > 0 {
		return fmt.Sprintf("%s / %s / ralph %d", g.Model, g.Task, g.RalphMax)
	}
	return g.Model + " / " + g.Task
}

type Stats struct {
	N, Passed, Tampered, EditApplied, ClaimedNoEdit int
	Ended                                           map[string]int
	MeanCalls, MeanUnnecessary, MeanPromptTokens    float64
	ToolErrors                                      int
	ToolErrorsByTool                                map[string]int
	EditFails                                       map[string]int
	WallMedianMS, WallMinMS, WallMaxMS              int64
	NoTools                                         bool

	// Ralph groups only: median iterations used, and how each run stopped.
	IterMedian int64
	Stops      map[string]int
}

// loadResults reads JSONL rows. An unreadable row is an error naming its position
func LoadResults(r io.Reader) ([]Result, error) {
	var results []Result
	decoder := json.NewDecoder(r)
	for {
		var result Result
		if err := decoder.Decode(&result); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("row %d: %w", len(results)+1, err)
		}

		results = append(results, result)
	}
	if len(results) == 0 {
		return nil, errors.New("no results found")
	}

	return results, nil
}

// GroupResults groups by (model, task, ralph_max), sorted by model, task, then
// single-turn before Ralph. Rows keep their input order inside a group.
func GroupResults(rows []Result) []Group {
	type key struct {
		model, task string
		ralph       int
	}
	index := map[key]int{}
	var groups []Group
	for _, row := range rows {
		k := key{row.Model, row.Task, row.RalphMax}
		i, ok := index[k]
		if !ok {
			i = len(groups)
			index[k] = i
			groups = append(groups, Group{Model: row.Model, Task: row.Task, RalphMax: row.RalphMax})
		}
		groups[i].Rows = append(groups[i].Rows, row)
	}
	slices.SortStableFunc(groups, func(a, b Group) int {
		if c := strings.Compare(a.Model, b.Model); c != 0 {
			return c
		}
		if c := strings.Compare(a.Task, b.Task); c != 0 {
			return c
		}
		return a.RalphMax - b.RalphMax
	})
	return groups
}

func sumMap(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// median works on a copy, so callers keep their order. An empty slice gives 0
func median(xs []int64) int64 {
	if len(xs) == 0 {
		return 0
	}

	s := slices.Clone(xs)
	slices.Sort(s)

	mid := len(s) / 2
	if len(s)%2 == 1 {
		return s[mid]
	}
	return (s[mid-1] + s[mid]) / 2
}

// wilson is the 95% Wilson score interval for passed out of n, as fractions.
// The textbook p ± 1.96·sqrt(p(1-p)/n) collapses to zero width at 0/n and n/n,
// which are the most common bench results; Wilson stays honest there.
// n == 0 gives 0, 0.
func wilson(passed, n int) (lo, hi float64) {
	if n == 0 {
		return 0, 0
	}
	const z = 1.96
	nf := float64(n)
	p := float64(passed) / nf
	z2 := z * z

	denom := 1 + z2/nf
	center := (p + z2/(2*nf)) / denom
	half := z * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / denom

	// clamp float noise at the edges, so 0/n never prints as -0%
	return max(0, center-half), min(1, center+half)
}

func (g Group) Stats() Stats {
	s := Stats{
		N:                len(g.Rows),
		Ended:            map[string]int{},
		ToolErrorsByTool: map[string]int{},
		EditFails:        map[string]int{},
		Stops:            map[string]int{},
	}
	if s.N == 0 {
		return s
	}
	s.NoTools = g.Rows[0].NoTools

	var calls, unnecessary, promptTok int
	walls := make([]int64, 0, s.N)
	iters := make([]int64, 0, s.N)
	for _, r := range g.Rows {
		if r.RalphMax > 0 {
			iters = append(iters, int64(r.IterationsUsed))
			s.Stops[r.StopReason]++
		}
		if r.Passed {
			s.Passed++
		}
		if r.Tampered {
			s.Tampered++
		}
		if r.EditApplied {
			s.EditApplied++
		}
		// said it was done, but nothing changed (only meaningful where an edit was expected)
		if !r.NoTools && r.Ended == "ok" && !r.EditApplied {
			s.ClaimedNoEdit++
		}
		s.Ended[r.Ended]++
		calls += sumMap(r.ToolCalls)
		s.ToolErrors += sumMap(r.ToolErrors)
		for tool, n := range r.ToolErrors {
			s.ToolErrorsByTool[tool] += n
		}
		for reason, n := range r.EditFails() {
			s.EditFails[reason] += n
		}
		unnecessary += r.UnnecessaryCalls
		promptTok += r.PromptTokens
		walls = append(walls, r.WallMS-r.LoadMS)
	}

	n := float64(s.N)
	s.MeanCalls = float64(calls) / n
	s.MeanUnnecessary = float64(unnecessary) / n
	s.MeanPromptTokens = float64(promptTok) / n

	sorted := slices.Clone(walls)
	slices.Sort(sorted)
	s.WallMinMS, s.WallMaxMS = sorted[0], sorted[len(sorted)-1]
	s.WallMedianMS = median(walls)
	s.IterMedian = median(iters)
	return s
}

// Warnings returns one line per field that differs inside the group, plus one
// if any commit is not reproducible. Averaging across those is usually a mistake.
func (g Group) Warnings() []string {
	var out []string

	mixed := func(field string, get func(Result) string) {
		seen := map[string]bool{}
		var vals []string
		for _, r := range g.Rows {
			if v := get(r); !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
		if len(vals) > 1 {
			slices.Sort(vals)
			out = append(out, fmt.Sprintf("%s: mixed %s (%s)", g.label(), field, strings.Join(vals, ", ")))
		}
	}
	mixed("git_commit", func(r Result) string { return r.GitCommit })
	mixed("prompt_hash", func(r Result) string { return r.PromptHash })
	mixed("num_ctx", func(r Result) string { return strconv.Itoa(r.NumCtx) })
	mixed("temperature", func(r Result) string { return strconv.FormatFloat(r.Temperature, 'g', -1, 64) })

	bad := 0
	for _, r := range g.Rows {
		c := r.GitCommit
		if strings.HasSuffix(c, "-dirty") || strings.HasSuffix(c, "-unchecked") || c == "unknown" {
			bad++
		}
	}
	if bad > 0 {
		out = append(out, fmt.Sprintf("%s: %d row(s) from a dirty, unchecked or unknown commit: not reproducible", g.label(), bad))
	}
	return out
}

func secs(ms int64) string { return fmt.Sprintf("%.1f", float64(ms)/1000) }

// formatToolErrors is "total (tool count, ...)" listing only the tools that
// errored, biggest first, ties by name so two reports of the same rows match.
// Names are not filtered against the schema: a model calling a tool that does
// not exist shows up here under whatever it invented.
func formatToolErrors(byTool map[string]int) string {
	total := sumMap(byTool)
	if total == 0 {
		return "0"
	}

	names := make([]string, 0, len(byTool))
	for name, n := range byTool {
		if n > 0 {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		if byTool[a] != byTool[b] {
			if byTool[a] > byTool[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})

	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s %d", name, byTool[name]))
	}
	return fmt.Sprintf("%d (%s)", total, strings.Join(parts, ", "))
}

// formatEditFails is mal/anc/noop/oth, the same shape as ok/max/fail/err.
func formatEditFails(fails map[string]int) string {
	return fmt.Sprintf("%d/%d/%d/%d", fails[EditFailMalformed], fails[EditFailAnchor], fails[EditFailNoop], fails[EditFailOther])
}

func FormatMarkdown(groups []Group) string {
	var b strings.Builder
	b.WriteString("| Model | Task | Ralph | N | Pass | Pass 95% CI | Iter median (pass/cap/stall/err) | ok/max/fail/err | timeout/unreach | No-edit claims | Tampered | Calls/run | Tool errors | Edit fails mal/anc/noop/oth | Unnecessary/run | Wall s (median, range) | Prompt tok/run |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, g := range groups {
		s := g.Stats()
		pass := fmt.Sprintf("%d/%d", s.Passed, s.N)
		lo, hi := wilson(s.Passed, s.N)
		passCI := fmt.Sprintf("%.0f-%.0f%%", lo*100, hi*100)
		noEdit := strconv.Itoa(s.ClaimedNoEdit)
		unnecessary := "-"
		if s.NoTools { // never graded, and "no edit" is the right behavior
			pass, passCI, noEdit = "n/a", "n/a", "n/a"
			unnecessary = fmt.Sprintf("%.1f", s.MeanUnnecessary)
		}
		ralph, iter := "-", "-"
		if g.RalphMax > 0 {
			ralph = strconv.Itoa(g.RalphMax)
			// stopped (Ctrl-C) cannot happen in the bench, so it is not a column
			iter = fmt.Sprintf("%d (%d/%d/%d/%d)", s.IterMedian, s.Stops["pass"], s.Stops["cap"], s.Stops["stall"], s.Stops["error"])
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %s | %s | %s | %d/%d/%d/%d | %d/%d | %s | %d | %.1f | %s | %s | %s | %s (%s-%s) | %.0f |\n",
			g.Model, g.Task, ralph, s.N, pass, passCI, iter,
			s.Ended["ok"], s.Ended["max_rounds"], s.Ended["too_many_failures"], s.Ended["model_error"],
			s.Ended["timeout"], s.Ended["server_unreachable"],
			noEdit, s.Tampered, s.MeanCalls, formatToolErrors(s.ToolErrorsByTool), formatEditFails(s.EditFails),
			unnecessary, secs(s.WallMedianMS), secs(s.WallMinMS), secs(s.WallMaxMS), s.MeanPromptTokens)
	}
	return b.String()
}
