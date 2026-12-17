package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/agent"
	"github.com/Edwin-metcalf/MetCode/internal/conversation"
	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/prompt"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

// ralphMode is how much a Ralph run asks before acting.
type ralphMode string

const (
	modeConfirm ralphMode = "confirm" // every edit and command asks, as in chat
	modeStart   ralphMode = "start"   // one launch gate, then only caught commands ask
	modeAuto    ralphMode = "auto"    // nothing asks; caught commands are refused
)

var ralphModes = []ralphMode{modeConfirm, modeStart, modeAuto}

var ralphModeHelp = map[ralphMode]string{
	modeConfirm: "confirm: every edit and command asks first",
	modeStart:   "start: edits apply without asking; commands off the safe list ask first",
	modeAuto:    "auto: nothing asks; commands off the safe list are refused",
}

const ralphUsage = `usage:
  /ralph [-n N] [--mode confirm|start|auto] <goal>   run the loop on a goal
  /ralph [-n N] [--mode ...] @file                    read the goal from a file in the project
  /ralph mode [confirm|start|auto]                    show or set this session's mode
  /ralph status                                       show the settings`

// historyGoalMax bounds the goal quoted into the main conversation, so a long
// @file goal cannot crowd an 8K context.
const historyGoalMax = 300

// ralphDir is where run transcripts go. A var so tests can point it at a temp
// directory instead of the real ~/.metcode.
var ralphDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".metcode", "ralph"), nil
}

// ralphHome is where LoadRalphPrompt looks for an override. A var for tests.
var ralphHome = os.UserHomeDir

type ralphArgs struct {
	max  int // 0 means the agent default
	mode ralphMode
	goal string
}

func (c *CLI) mode() ralphMode {
	if c.RalphMode == "" {
		return modeStart
	}
	return c.RalphMode
}

// handleRalph is /ralph and everything after it.
func (c *CLI) handleRalph(rest string, history *[]ollama.Message) {
	fields := strings.Fields(rest)
	switch {
	case len(fields) == 0 || (len(fields) == 1 && fields[0] == "status"):
		c.showRalphStatus()
		return
	case fields[0] == "mode":
		c.setRalphMode(fields[1:])
		return
	}
	args, err := parseRalphArgs(rest, c.mode(), c.Agent.Root)
	if err != nil {
		fmt.Println("ralph:", err)
		fmt.Println(ralphUsage)
		return
	}
	c.runRalph(args, history)
}

func (c *CLI) showRalphStatus() {
	fmt.Println("ralph mode:", ralphModeHelp[c.mode()])
	fmt.Printf("ralph limits: up to %d iterations, stops after %d without an edit\n", agent.DefaultRalphIterations, agent.DefaultRalphStall)
	c.showTests()
	fmt.Println(ralphUsage)
}

func (c *CLI) setRalphMode(args []string) {
	switch len(args) {
	case 0:
		fmt.Println("ralph mode:", ralphModeHelp[c.mode()])
	case 1:
		m := ralphMode(args[0])
		if !slices.Contains(ralphModes, m) {
			fmt.Printf("ralph: unknown mode %q\n%s\n", args[0], ralphUsage)
			return
		}
		c.RalphMode = m
		fmt.Println("ralph mode set to", ralphModeHelp[m])
	default:
		fmt.Println(ralphUsage)
	}
}

// parseRalphArgs reads the flags in front of the goal, then the goal: the rest
// of the line as typed, or the contents of @file read through the project jail.
func parseRalphArgs(rest string, mode ralphMode, root string) (ralphArgs, error) {
	args := ralphArgs{mode: mode}
	rest = strings.TrimSpace(rest)
	next := func() string {
		tok, after, _ := strings.Cut(rest, " ")
		rest = strings.TrimSpace(after)
		return tok
	}
	for strings.HasPrefix(rest, "-") {
		switch flag := next(); flag {
		case "-n":
			n, err := strconv.Atoi(next())
			if err != nil || n < 1 {
				return args, errors.New("-n needs a whole number of at least 1")
			}
			args.max = n
		case "--mode":
			m := ralphMode(next())
			if !slices.Contains(ralphModes, m) {
				return args, fmt.Errorf("unknown mode %q", m)
			}
			args.mode = m
		default:
			return args, fmt.Errorf("unknown flag %q", flag)
		}
	}
	if rest == "" {
		return args, errors.New("no goal given")
	}
	if strings.HasPrefix(rest, "@") && !strings.Contains(rest, " ") {
		name := strings.TrimPrefix(rest, "@")
		path, err := tools.SafePath(root, name)
		if err != nil {
			return args, fmt.Errorf("cannot use %s as the goal: it must be a file inside the project", name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return args, fmt.Errorf("cannot read the goal file: %w", err)
		}
		rest = strings.TrimSpace(string(data))
		if rest == "" {
			return args, fmt.Errorf("the goal file %s is empty", name)
		}
	}
	args.goal = rest
	return args, nil
}

func (c *CLI) runRalph(args ralphArgs, history *[]ollama.Message) {
	a := c.Agent
	testCmd := a.TestCommand()
	if len(testCmd) == 0 {
		fmt.Println("ralph:", agent.ErrNoTestCommand)
		return
	}
	if args.mode == modeAuto && !a.TestsApproved() {
		fmt.Println("ralph: auto mode only runs a test command you set or already approved. Set it with /verify <command>, or use --mode start.")
		return
	}

	home, err := ralphHome()
	if err != nil {
		fmt.Println("ralph: could not find the home directory:", err)
		return
	}
	workerPrompt, overridden, err := prompt.LoadRalphPrompt(home)
	if err != nil {
		fmt.Println("ralph: could not read ~/.metcode/ralph_prompt.md:", err)
		return
	}

	maxIter := args.max
	if maxIter == 0 {
		maxIter = agent.DefaultRalphIterations
	}
	fmt.Println("Ralph loop")
	fmt.Println("  goal: ", clipRunes(strings.ReplaceAll(args.goal, "\n", " "), 120))
	fmt.Printf("  tests: %s (from %s)\n", strings.Join(testCmd, " "), c.TestsFrom)
	fmt.Printf("  model: %s · up to %d iterations · stops after %d without an edit\n", a.Model, maxIter, agent.DefaultRalphStall)
	fmt.Println("  mode: ", ralphModeHelp[args.mode])
	if overridden {
		fmt.Println("  prompt: using your ~/.metcode/ralph_prompt.md")
	}
	for _, w := range gitWarnings(a.Root) {
		fmt.Println("  !", w)
	}
	fmt.Println("  ! the safe list is not a sandbox: the tests run code the model writes")

	if args.mode != modeAuto {
		fmt.Println("Start? (y/n)")
		if !c.Scanner.Scan() || !isYes(c.Scanner.Text()) {
			fmt.Println("ralph canceled")
			return
		}
	}
	// the gate showed the test command, so a yes covers it, pre-run included
	a.ApproveTests()

	restore := installRalphHooks(args.mode, a.Root, testCmd)
	defer restore()

	var changed []string
	cfg := agent.RalphConfig{
		Goal:          args.goal,
		SystemPrompt:  workerPrompt,
		MaxIterations: args.max,
		BeforeIteration: func(k, n int, note string) {
			so := "none"
			if len(changed) > 0 {
				so = strings.Join(changed, ", ")
			}
			fmt.Printf("[ralph] iteration %d/%d · changed so far: %s\n", k, n, so)
			debugf("prompt chars: system=%d user=%d", len(workerPrompt), len(args.goal)+2+len(note))
			debugf("note:\n%s", note)
		},
		AfterPreRun: func(res verify.Result) {
			if res.Passed {
				fmt.Println("[ralph] tests already pass before any change: a pass will only count after an edit")
				return
			}
			fmt.Println("[ralph] tests fail before the first iteration")
		},
		OnIteration: func(it agent.RalphIteration) {
			for _, p := range it.Edited {
				if !slices.Contains(changed, p) {
					changed = append(changed, p)
				}
			}
			outcome := it.Outcome
			if outcome == "" {
				outcome = "ended early"
				if it.TurnErr != nil {
					outcome += ": " + it.TurnErr.Error()
				}
			}
			fmt.Printf("[ralph] iteration %d/%d: %s\n", it.N, it.Max, outcome)
		},
	}

	var res agent.RalphResult
	var runErr error
	interruptible(func(ctx context.Context) {
		res, runErr = a.Ralph(ctx, cfg)
	})
	if res.Max == 0 {
		res.Max = maxIter
	}

	summary := ralphSummary(res, runErr)
	fmt.Println(summary)
	debugf("stop=%s err=%v iterations=%d calls=%d prompt_tok=%d out_tok=%d wall=%s",
		res.Stop, runErr, res.Iterations, res.Stats.Calls, res.Stats.PromptTokens, res.Stats.OutputTokens, res.Stats.WallTime.Round(time.Millisecond))

	if path, err := saveRalphTranscript(args, testCmd, a.Model, res, summary); err != nil {
		fmt.Println("ralph: could not save the transcript:", err)
	} else {
		fmt.Println("transcript:", path)
	}

	*history = append(*history,
		ollama.Message{Role: "user", Content: "/ralph " + clipRunes(args.goal, historyGoalMax)},
		ollama.Message{Role: "assistant", Content: summary},
	)
}

// installRalphHooks swaps the approval hooks for the run's mode and returns a
// function that puts the old ones back. The agent never sees modes: it calls
// the same hooks it always does.
func installRalphHooks(mode ralphMode, root string, testCmd []string) func() {
	oldApprove, oldApproveCmd, oldBlock := tools.Approve, tools.ApproveCommand, tools.BlockCommand
	restore := func() { tools.Approve, tools.ApproveCommand, tools.BlockCommand = oldApprove, oldApproveCmd, oldBlock }

	check := func(dir string, argv []string) tools.Verdict {
		v := tools.CheckCommand(root, dir, argv, testCmd)
		debugf("catcher %q -> safe=%v %s", argv, v.Safe, v.Reason)
		return v
	}

	switch mode {
	case modeConfirm:
		tools.ApproveCommand = func(dir string, argv []string) bool {
			if v := check(dir, argv); !v.Safe {
				fmt.Println("[ralph] warning:", v.Reason)
			}
			return oldApprove("command")
		}
	case modeStart:
		tools.Approve = func(kind string) bool {
			if kind == "command" {
				return oldApprove(kind)
			}
			return true
		}
		tools.ApproveCommand = func(dir string, argv []string) bool {
			v := check(dir, argv)
			if v.Safe {
				return true
			}
			fmt.Println("[ralph] caught:", v.Reason)
			return oldApprove("command")
		}
	case modeAuto:
		tools.Approve = func(kind string) bool { return kind != "command" }
		tools.BlockCommand = func(dir string, argv []string) string {
			if v := check(dir, argv); !v.Safe {
				return v.Reason
			}
			return ""
		}
		// only safe commands get this far
		tools.ApproveCommand = func(string, []string) bool { return true }
	}
	return restore
}

// ralphSummary is the one line printed at the end and kept in the main history.
func ralphSummary(res agent.RalphResult, err error) string {
	var how string
	switch res.Stop {
	case agent.StopPass:
		how = "tests pass"
	case agent.StopCap:
		how = "stopped at the iteration cap with tests still failing"
	case agent.StopStall:
		how = fmt.Sprintf("stopped after %d iterations without an edit", res.StallLimit)
	case agent.StopStopped:
		how = "stopped by you"
	default:
		how = "stopped by an error"
		if err != nil {
			how += ": " + err.Error()
		}
	}
	s := fmt.Sprintf("Ralph: %d/%d iterations, %s.", res.Iterations, res.Max, how)
	if len(res.Changed) > 0 {
		return s + " Changed: " + strings.Join(res.Changed, ", ") + "."
	}
	return s + " No files changed."
}

// saveRalphTranscript writes one run as a single message list, the same JSON
// format as a saved conversation: a header, then each iteration's history
// behind an "=== iteration k ===" marker.
func saveRalphTranscript(args ralphArgs, testCmd []string, model string, res agent.RalphResult, summary string) (string, error) {
	dir, err := ralphDir()
	if err != nil {
		return "", err
	}
	header := fmt.Sprintf("Ralph run\ngoal: %s\nmode: %s\nmodel: %s\ntests: %s\nresult: %s",
		args.goal, args.mode, model, strings.Join(testCmd, " "), summary)
	msgs := []ollama.Message{{Role: "system", Content: header}}
	for i, h := range res.Histories {
		msgs = append(msgs, ollama.Message{Role: "system", Content: fmt.Sprintf("=== iteration %d ===", i+1)})
		msgs = append(msgs, h...)
	}
	name, err := conversation.Save(dir, time.Now().Format("2006-01-02-150405"), msgs)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// gitWarnings says what the launch gate should warn about: no repository means
// no undo, uncommitted changes mean Ralph's edits will mix with yours.
func gitWarnings(root string) []string {
	out, err := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return []string{"not a git repository: there is no undo"}
	}
	if strings.TrimSpace(string(out)) != "" {
		return []string{"uncommitted changes in the working tree: Ralph's edits will mix with them"}
	}
	return nil
}

// debugf prints one [ralph-debug] line when METCODE_DEBUG=1. Every Ralph debug
// line goes through here, so changing or removing the debug output later is a
// change to this one function. The variable is read on each call, so it can be
// flipped in a test without restarting anything.
func debugf(format string, args ...any) {
	if os.Getenv("METCODE_DEBUG") != "1" {
		return
	}
	fmt.Printf("[ralph-debug] "+format+"\n", args...)
}

// isYes reads a y/n answer the way the edit and command prompts do.
func isYes(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "y", "yes", "1":
		return true
	}
	return false
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "..."
}
