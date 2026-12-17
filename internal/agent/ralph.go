package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

// Ralph runs the same goal over and over, each iteration a full Turn in a fresh
// history: the worker prompt plus one user message holding the goal and a note
// the harness writes. Nothing else carries over but the files on disk. The
// harness alone decides when it is done (the tests pass); the model's word is
// never trusted. A fresh context per iteration is the point: a 7B model at
// num_ctx 8192 gets worse as history fills, and starting clean undoes that.

type StopReason string

const (
	StopPass    StopReason = "pass"
	StopCap     StopReason = "cap"
	StopStall   StopReason = "stall"
	StopStopped StopReason = "stopped"
	StopError   StopReason = "error"
)

const (
	DefaultRalphIterations = 5
	DefaultRalphStall      = 3
	// the note is capped so it cannot crowd out the turn: about 2000 chars,
	// most of it test output, trimmed from the middle like run_tests output
	ralphNoteMax        = 2000
	ralphTestOutputMax  = 1500
	ralphTestOutputKeep = 700
)

var ErrNoTestCommand = errors.New("ralph needs a test command: set one with /verify <command>")

type RalphConfig struct {
	Goal string
	// SystemPrompt is the worker prompt every iteration starts from.
	SystemPrompt string
	// 0 means the defaults (5 iterations, stop after 3 without an edit).
	MaxIterations int
	StallLimit    int
	// RunTests judges the work; nil runs the agent's test command. Tests
	// inject a script here.
	RunTests verify.Func
	// BeforeIteration is called as iteration k starts, with the note it will
	// get; OnIteration after it ends. Both are for the UI and may be nil.
	BeforeIteration func(k, max int, note string)
	OnIteration     func(RalphIteration)
	// AfterPreRun gets the test run made before iteration 1, so the UI can
	// warn when the tests already pass. May be nil.
	AfterPreRun func(verify.Result)
}

// RalphIteration is what one iteration did, reported through OnIteration.
type RalphIteration struct {
	N, Max      int
	Note        string // the harness note this iteration started from
	Edited      []string
	Outcome     string // the "Last iteration" line the next note will carry
	TestsPassed bool
	TurnErr     error
}

type RalphResult struct {
	// Max and StallLimit are the limits the run used, defaults filled in.
	Max, StallLimit int
	Iterations      int
	Stop            StopReason
	// Changed is every file an applied edit_file touched, first edit first.
	Changed []string
	// Histories holds one history per iteration, for the transcript.
	Histories [][]ollama.Message
	// Stats is summed across iterations: Ralph trades compute for pass rate,
	// and the bench has to show that cost.
	Stats TurnStats
	// PreRunPassed reports that the tests already passed before iteration 1.
	PreRunPassed bool
}

// Ralph runs the loop. The error is only for an abort (no test command, tests
// that cannot start, a cancel, an ollama failure); the result is filled either
// way so the caller can always report and save what happened.
func (a *Agent) Ralph(ctx context.Context, cfg RalphConfig) (RalphResult, error) {
	var res RalphResult
	if !a.testsAvailable() {
		res.Stop = StopError
		return res, ErrNoTestCommand
	}
	maxIter := cfg.MaxIterations
	if maxIter <= 0 {
		maxIter = DefaultRalphIterations
	}
	stallLimit := cfg.StallLimit
	if stallLimit <= 0 {
		stallLimit = DefaultRalphStall
	}
	res.Max, res.StallLimit = maxIter, stallLimit
	run := cfg.RunTests
	if run == nil {
		// same limits as run_tests: a generous cap so the note's TrimMiddle
		// sees the tail, where pytest puts its summary
		run = verify.Runner{Command: a.testCommand, Timeout: testTimeout, MaxOutput: testRunnerMaxOutput}.Run
	}

	// the loop borrows these and gives them back, so the REPL after /ralph is
	// the REPL from before it
	oldVerify, oldExpect, oldSeed, oldNoPlan, oldStats := a.Verify, a.ExpectEdit, a.Seed, a.noPlanTools, a.Stats
	defer func() {
		a.Verify, a.ExpectEdit, a.Seed, a.noPlanTools, a.Stats = oldVerify, oldExpect, oldSeed, oldNoPlan, oldStats
	}()
	a.Verify = run
	a.ExpectEdit = true
	a.noPlanTools = true

	last := run(a.Root)
	if last.Err != nil {
		res.Stop = StopError
		return res, fmt.Errorf("the tests could not run before the first iteration: %w", last.Err)
	}
	if err := ctx.Err(); err != nil {
		res.Stop = StopStopped
		return res, err
	}
	res.PreRunPassed = last.Passed
	if cfg.AfterPreRun != nil {
		cfg.AfterPreRun(last)
	}
	// tests that already pass prove nothing about the goal: a pass only counts
	// once something was actually changed
	needEdit := last.Passed

	outcome := ""
	noEditStreak := 0
	for k := 1; k <= maxIter; k++ {
		note := ralphNote(k, maxIter, res.Changed, outcome, last)
		if cfg.BeforeIteration != nil {
			cfg.BeforeIteration(k, maxIter, note)
		}
		history := []ollama.Message{{Role: "system", Content: cfg.SystemPrompt}}
		if oldSeed != 0 {
			// iteration 1 keeps the seed, so it matches a single-turn bench run
			a.Seed = oldSeed + k - 1
		}
		var ts TurnStats
		a.Stats = func(s TurnStats) {
			ts = s
			if oldStats != nil {
				oldStats(s)
			}
		}

		_, turnErr := a.Turn(ctx, &history, cfg.Goal+"\n\n"+note)

		// one spelling per file, so ./add.go and add.go are one entry in the
		// note and the outcome line
		for i, p := range ts.Edited {
			ts.Edited[i] = filepath.Clean(p)
		}
		res.Iterations = k
		res.Histories = append(res.Histories, history)
		addTurnStats(&res.Stats, ts)
		for _, p := range ts.Edited {
			if !slices.Contains(res.Changed, p) {
				res.Changed = append(res.Changed, p)
			}
		}
		iter := RalphIteration{N: k, Max: maxIter, Note: note, Edited: ts.Edited, TurnErr: turnErr}
		report := func() {
			if cfg.OnIteration != nil {
				cfg.OnIteration(iter)
			}
		}

		switch {
		case errors.Is(turnErr, context.Canceled):
			res.Stop = StopStopped
			report()
			return res, turnErr
		case turnErr != nil && !errors.Is(turnErr, ErrMaxRounds) && !errors.Is(turnErr, ErrTooManyFailures):
			// an unreachable server or a timeout: no next iteration can do better
			res.Stop = StopError
			report()
			return res, turnErr
		}

		if len(ts.Edited) > 0 {
			needEdit = false
			noEditStreak = 0
		} else {
			noEditStreak++
		}

		// the harness judges every iteration itself, whatever the turn's own
		// verify said: one authoritative result, and its output feeds the note
		last = run(a.Root)
		if err := ctx.Err(); err != nil {
			// Ctrl-C reaches the test process too; its result is not a verdict
			res.Stop = StopStopped
			report()
			return res, err
		}
		iter.TestsPassed = last.Passed
		outcome = iterationOutcome(ts, turnErr, last)
		iter.Outcome = outcome
		report()

		if last.Err != nil {
			res.Stop = StopError
			return res, fmt.Errorf("the tests could not run after iteration %d: %w", k, last.Err)
		}
		if last.Passed && !needEdit {
			res.Stop = StopPass
			return res, nil
		}
		if noEditStreak >= stallLimit {
			res.Stop = StopStall
			return res, nil
		}
	}
	res.Stop = StopCap
	return res, nil
}

// ralphNote is the status the harness hands each fresh iteration. It never names
// the test command: in verify-two-bugs llama answered a named "go test" by
// calling a tool called "go test".
func ralphNote(k, maxIter int, changed []string, outcome string, last verify.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Status from MetCode (iteration %d of %d):\n", k, maxIter)
	files := "none yet"
	if len(changed) > 0 {
		files = strings.Join(changed, ", ")
	}
	fmt.Fprintf(&b, "- Files changed so far: %s\n", clip(files, 300))
	if outcome != "" {
		fmt.Fprintf(&b, "- Last iteration: %s\n", outcome)
	}

	switch {
	case last.Passed:
		b.WriteString("- Tests currently pass; make the change the goal asks for.\n")
		return b.String()
	case last.TimedOut:
		b.WriteString("- Tests did not finish in time and were stopped; something may loop forever.\n")
	default:
		fmt.Fprintf(&b, "- Tests are failing. First failure: %s\n", firstFailure(last.Output))
	}

	// whatever room is left goes to the output, up to its own cap
	budget := min(ralphTestOutputMax, ralphNoteMax-len("Test output:\n")-b.Len())
	if budget > 2*ralphTestOutputKeep+len("\n...[truncated]...\n") {
		b.WriteString("Test output:\n")
		b.WriteString(tools.TrimMiddle(last.Output, budget, ralphTestOutputKeep))
	}
	return b.String()
}

// iterationOutcome is the one line the next iteration reads about this one.
func iterationOutcome(ts TurnStats, turnErr error, tests verify.Result) string {
	var did string
	switch {
	case len(ts.Edited) > 0:
		did = "edited " + strings.Join(ts.Edited, ", ")
	case ts.LastEditErr != "":
		did = "edit_file failed: " + ts.LastEditErr
	default:
		did = "made no edit"
	}
	switch {
	case errors.Is(turnErr, ErrMaxRounds):
		did += ", then hit the tool-call limit"
	case errors.Is(turnErr, ErrTooManyFailures):
		did += ", then its tool calls kept failing"
	}
	if tests.Passed {
		return did + "; tests pass."
	}
	return did + "; tests still fail."
}

// addTurnStats folds one iteration's stats into the run total.
func addTurnStats(sum *TurnStats, s TurnStats) {
	sum.Calls += s.Calls
	sum.Rounds += s.Rounds
	sum.Nudges += s.Nudges
	sum.VerifyFollowUps += s.VerifyFollowUps
	sum.Recovered += s.Recovered
	sum.VerifyAttempts += s.VerifyAttempts
	sum.VerifyPassed = sum.VerifyPassed || s.VerifyPassed
	sum.VerifyMS += s.VerifyMS
	sum.PromptTokens += s.PromptTokens
	sum.OutputTokens += s.OutputTokens
	sum.PrefillTime += s.PrefillTime
	sum.GenTime += s.GenTime
	sum.LoadTime += s.LoadTime
	sum.WallTime += s.WallTime
	sum.Edited = append(sum.Edited, s.Edited...)
	if s.LastEditErr != "" {
		sum.LastEditErr = s.LastEditErr
	}
}
