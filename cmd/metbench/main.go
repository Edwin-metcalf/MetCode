// main package for the bench marking
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/bench"
	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}

	switch args[0] {
	case "validate":
		return runValidate(args[1:])

	case "run":
		return runRun(args[1:])
	case "report":
		return runReport(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", args[0])
		usage()
		return 2
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, "usage: metbench <validate|run|report> [flags]")
}

func runValidate(args []string) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)

	taskDir := fs.String("tasks", "bench/tasks", "directory containing task folders")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	tasks, err := bench.LoadTasks(*taskDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "loading tasks: %v\n", err)
		return 1
	}

	failed, skipped := 0, 0
	for _, t := range tasks {
		if t.NoTools {
			fmt.Printf("skip %s (no_tools)\n", t.Name)
			skipped += 1
			continue
		}

		if err := bench.ValidateTask(t); err != nil {
			fmt.Printf("FAIL  %v\n", err)
			failed++
			continue
		}
		fmt.Printf("ok		%s\n", t.Name)
	}

	fmt.Printf("%d tasks: %d ok, %d failed, %d skipped\n", len(tasks), len(tasks)-failed-skipped, failed, skipped)
	if failed > 0 {
		return 1
	}
	return 0
}

func runRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)

	taskDir := fs.String("tasks", "bench/tasks", "directory containing task folders")
	taskName := fs.String("task", "", "comma-separated task names to run, in that order (default: all tasks)")
	models := fs.String("models", "", "comma-separated ollama model names (required)")
	n := fs.Int("n", 1, "repeats per model and task")
	out := fs.String("out", "", "results file (default: bench/results/<time>-<commit>.jsonl)")
	host := fs.String("host", "", "ollama URL, e.g. http://<tailscale-name>:11434 (default: OLLAMA_HOST, then localhost)")
	seed := fs.Int("seed", 0, "base seed; run i uses seed+i so a run can be repeated (default 0: random)")
	ralph := fs.Int("ralph", 0, "run the Ralph loop with up to N iterations instead of one turn (default 0: single turn)")
	ralphPrompt := fs.String("ralph-prompt", "", "file to use as the Ralph worker prompt instead of the built-in one (needs -ralph)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *models == "" {
		fmt.Fprint(os.Stderr, "-models are requried (comma-separated)\n")
		return 2
	}

	var modelList []string
	for _, m := range strings.Split(*models, ",") {
		m = strings.TrimSpace(m)
		if m == "" {
			fmt.Fprintln(os.Stderr, "-models: empty model name (stray comma?)")
			return 2
		}
		modelList = append(modelList, m)
	}
	if *n < 1 {
		fmt.Fprintln(os.Stderr, "-n must be at least 1")
		return 2
	}
	if *ralph < 0 {
		fmt.Fprintln(os.Stderr, "-ralph must be 0 (single turn) or more")
		return 2
	}
	var workerPrompt string
	if *ralphPrompt != "" {
		if *ralph == 0 {
			fmt.Fprintln(os.Stderr, "-ralph-prompt needs -ralph N")
			return 2
		}
		data, err := os.ReadFile(*ralphPrompt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "reading -ralph-prompt: %v\n", err)
			return 1
		}
		workerPrompt = string(data)
	}

	tasks, err := bench.LoadTasks(*taskDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Loading tasks: %v\n", err)
		return 1
	}

	if *taskName != "" {
		picked, err := selectTasks(tasks, *taskName)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		tasks = picked
	}

	if *ralph > 0 {
		var skipped []string
		tasks, skipped = bench.SkipNoTools(tasks)
		for _, name := range skipped {
			fmt.Fprintf(os.Stderr, "skipping %s: no tests, ralph does not apply\n", name)
		}
		if len(tasks) == 0 {
			fmt.Fprintln(os.Stderr, "no tasks left to run with -ralph")
			return 2
		}
	}

	if problems := bench.ValidateAll(tasks); len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintf(os.Stderr, "FAIL %v\n", p)
		}
		fmt.Fprintln(os.Stderr, "refusing to run: fix the fixtures above (see `metbench validate`)")
		return 1
	}

	commit := gitCommit()
	version := ollamaVersion(resolveHost(*host))
	path := *out
	if path == "" {
		short := commit
		if len(short) > 8 {
			short = short[:8]
		}
		path = filepath.Join("bench", "results", time.Now().Format("20060102-150405")+"-"+short+".jsonl")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "creating results dir: %v\n", err)
		return 1
	}

	//use O_EXCL: never overwrite an existing results fiel
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating %s: %v\n", path, err)
		return 1
	}
	defer f.Close()
	fmt.Fprintf(os.Stderr, "writing results to %s\n", path)

	mc := bench.MatrixConfig{Models: modelList, N: *n, Host: *host, GitCommit: commit, OllamaVersion: version, Seed: *seed,
		RalphMax: *ralph, RalphPrompt: workerPrompt}
	progress := func(done, total int, r bench.Result) {
		loop := ""
		if r.RalphMax > 0 {
			loop = fmt.Sprintf(" iter=%d stop=%s", r.IterationsUsed, r.StopReason)
		}
		fmt.Fprintf(os.Stderr, "[%d/%d] %s %s #%d ended=%s passed=%v%s\n",
			done, total, r.Model, r.Task, r.RunIndex, r.Ended, r.Passed, loop)
	}

	if err := bench.RunMatrix(tasks, mc, f, progress); err != nil {
		fmt.Fprintf(os.Stderr, "run stopped: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "done: %s\n", path)
	return 0
}

// gitCommit returns HEAD with "-dirty" appended if tracked files have uncommited changes.
func gitCommit() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}

	outString := strings.TrimSpace(string(out))

	dirtyOut, err := exec.Command("git", "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		//tree might not be clean
		fmt.Fprintln(os.Stderr, "warning: could not check git status")
		return outString + "-unchecked"
	}

	if len(strings.TrimSpace(string(dirtyOut))) > 0 {
		outString += "-dirty"
	}

	return outString
}

// resolveHost applies the same fallback chain bench.Run uses: the -host flag,
// then OLLAMA_HOST, then localhost. It is resolved here so the ollama version
// is queried against the same server the runs will use.
func resolveHost(host string) string {
	if host == "" {
		host = os.Getenv("OLLAMA_HOST")
	}
	if host == "" {
		host = "http://localhost:11434"
	}
	return host
}

// ollamaVersion returns the ollama server version recorded in every results
// row. Like gitCommit, a failed lookup is not fatal: it returns "unknown" so a
// run can still proceed and be inspected later.
func ollamaVersion(host string) string {
	v, err := ollama.Version(host)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not get ollama version: %v\n", err)
		return "unknown"
	}
	return v
}

func runReport(args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: metbench report <results.jsonl>...")
		return 2
	}

	var all []bench.Result
	for _, path := range fs.Args() {
		rows, err := loadResultsFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			return 1
		}
		all = append(all, rows...)
	}

	groups := bench.GroupResults(all)
	for _, g := range groups {
		for _, w := range g.Warnings() {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
	}
	fmt.Print(bench.FormatMarkdown(groups))
	return 0
}

// its own function so the file is closed per path, not at the end of the loop
func loadResultsFile(path string) ([]bench.Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return bench.LoadResults(f)
}

// selectTasks returns the tasks named in the comma-separated list, in the order
// given. An empty name (stray comma), a repeated name or an unknown name is an
// error, so nothing runs on a half-understood list.
func selectTasks(all []bench.Task, list string) ([]bench.Task, error) {
	byName := make(map[string]bench.Task, len(all))
	var names []string
	for _, t := range all {
		byName[t.Name] = t
		names = append(names, t.Name)
	}

	var picked []bench.Task
	seen := make(map[string]bool)
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("-task: empty task name (stray comma?)")
		}
		t, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("no task %q; available: %s", name, strings.Join(names, ", "))
		}
		if seen[name] {
			return nil, fmt.Errorf("-task: %q listed more than once", name)
		}
		seen[name] = true
		picked = append(picked, t)
	}
	return picked, nil
}
