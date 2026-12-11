package bench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/agent"
	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/prompt"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
)

// config is what varies between runs
type Config struct {
	Model         string
	Host          string
	RunIndex      int
	GitCommit     string
	OllamaVersion string
	Seed          int

	// RalphMax > 0 runs agent.Ralph with that many iterations instead of one
	// Turn. RalphPrompt is the worker prompt; empty means prompt.RalphDefault.
	RalphMax    int
	RalphPrompt string
}

// big ol return
type Result struct {
	//identity from the config
	Task        string  `json:"task"`
	Model       string  `json:"model"`
	RunIndex    int     `json:"run_index"`
	NumCtx      int     `json:"num_ctx"`
	Temperature float64 `json:"temperature"`
	Seed        int     `json:"seed"`        //0 means ollama picked a random one
	PromptHash  string  `json:"prompt_hash"` //sha256 the prompt.default
	GitCommit   string  `json:"git_commit"`
	// OllamaVersion is the ollama server version, queried once at the start of
	// the run; it is the same for every row in a given run.
	OllamaVersion string `json:"ollama_version"`

	//outcome from Grade and the error Turn returned
	Passed      bool             `json:"passed"`
	NoTools     bool             `json:"no_tools"`
	Tampered    bool             `json:"tampered"`
	Ended       string           `json:"ended"` //how the round ended could be ok max_rounds model_error etc
	EditApplied bool             `json:"edit_applied"`
	FinalReply  string           `json:"final_reply"`
	Transcript  []ollama.Message `json:"transcript"`

	//behavior from summarize Approve counter and workspace
	ToolCalls        map[string]int `json:"tool_calls"`
	ToolErrors       map[string]int `json:"tool_errors"`
	UnnecessaryCalls int            `json:"unnecessary_calls"`
	ApprovedCommands int            `json:"approved_commands"` //run_command calls that matched the task's test command
	DeclinedCommands int            `json:"declined_commands"`
	GradeOutput      string         `json:"grade_output"`

	//cost from stats and timer
	Rounds int `json:"rounds"`
	Nudges int `json:"nudges"` //turns where the no-edit nudge fired
	// verify failures the model answered with text, pushed back once each
	VerifyFollowUps int `json:"verify_follow_ups"`
	// replies whose pasted Go file was turned into an edit_file call
	Recovered int `json:"recovered"`
	// Verification is feedback only; Passed still comes from Grade.
	VerifyAttempts int   `json:"verify_attempts"`
	VerifyPassed   bool  `json:"verify_passed"`
	VerifyMS       int64 `json:"verify_ms"`
	PromptTokens   int   `json:"prompt_tokens"`
	OutputTokens   int   `json:"output_tokens"`
	WallMS         int64 `json:"wall_ms"`    //whole turn: load + prefill + generation + tool time
	LoadMS         int64 `json:"load_ms"`    //part of WallMS spent loading the model, from ollama
	PrefillMS      int64 `json:"prefill_ms"` //part of WallMS spent on prompt eval, from ollama
	GenMS          int64 `json:"gen_ms"`     //part of WallMS spent generating, from ollama

	// Ralph runs only. A single-turn row has ralph_max 0, and so does every
	// row written before Ralph existed. For a Ralph row the stats above are
	// summed over iterations, WallMS is the whole loop including the harness's
	// own test runs, and PromptHash is the worker prompt's.
	RalphMax       int    `json:"ralph_max"`
	IterationsUsed int    `json:"iterations_used"`
	StopReason     string `json:"stop_reason,omitempty"` // pass, cap, stall, stopped or error
}

// SkipNoTools splits tasks for a Ralph run: Ralph stops when the tests pass,
// so a task without tests (greeting) does not apply and is left out.
func SkipNoTools(tasks []Task) (kept []Task, skipped []string) {
	for _, t := range tasks {
		if t.NoTools {
			skipped = append(skipped, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	return kept, skipped
}

// summarizes history to find the tool calls and tool_calls that errored
func summarize(history []ollama.Message) (calls map[string]int, errs map[string]int) {
	calls = map[string]int{}
	errs = map[string]int{}
	lastCall := ""

	for _, message := range history {
		for _, tool := range message.ToolCalls {
			calls[tool.Function.Name] += 1
			lastCall = tool.Function.Name
		}
		if message.Role == "tool" && strings.HasPrefix(message.Content, "error") {
			errs[lastCall] += 1
		}
	}
	return calls, errs
}

// editApplied reports wether the workspace differes from the task's files/
func editApplied(t Task, workspace string) (bool, error) {
	fixtureDir := filepath.Join(t.Dir, "files")
	inFixture := make(map[string]bool)
	changed := false

	err := filepath.WalkDir(fixtureDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(fixtureDir, path)
		if err != nil {
			return err
		}
		inFixture[rel] = true
		original, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		current, err := os.ReadFile(filepath.Join(workspace, rel))
		if errors.Is(err, os.ErrNotExist) {
			changed = true
			return filepath.SkipAll
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(original, current) {
			changed = true
			return filepath.SkipAll
		}
		return nil

	})
	if err != nil {
		return false, err
	}
	if changed {
		return true, nil
	}

	//need a second pass for a workspace file wiht no fixture counterpart was created by model
	err = filepath.WalkDir(workspace, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(workspace, path)
		if err != nil {
			return err
		}
		if !inFixture[rel] {
			changed = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// takes a task and config and returns a result
func Run(task Task, cfg Config) (Result, error) {
	//will need a ollama connection for the bench marking
	host := cfg.Host
	if host == "" {
		host = os.Getenv("OLLAMA_HOST")
	}
	if host == "" {
		host = "http://localhost:11434"
	}

	workDir, cleanup, err := NewWorkspace(task)
	if err != nil {
		return Result{}, err
	}
	defer cleanup()

	// edits land in the throwaway workspace, so they are always approved.
	// Commands act like a user who says yes to running the task's tests and no
	// to everything else.
	approved, declined := 0, 0
	oldApprove, oldApproveCommand := tools.Approve, tools.ApproveCommand
	tools.Approve = func(kind string) bool { return kind != "command" }
	tools.ApproveCommand = func(dir string, argv []string) bool {
		if isTestCommand(task.TestCmd, argv) {
			approved += 1
			return true
		}
		declined += 1
		return false
	}

	defer func() { tools.Approve, tools.ApproveCommand = oldApprove, oldApproveCommand }()

	oldQuiet := tools.Quiet
	tools.Quiet = true
	defer func() { tools.Quiet = oldQuiet }()

	var stats agent.TurnStats
	a := agent.Agent{Model: cfg.Model, Host: host, Root: workDir, Quiet: true, Seed: cfg.Seed, Stats: func(s agent.TurnStats) { stats = s }}
	// every tool task in the bench asks for a code change, so a turn that ends
	// without one gets the single no-edit nudge. no_tools tasks (greeting) are
	// excluded, or the nudge would turn a correct plain answer into a failure.
	a.ExpectEdit = !task.NoTools
	// The same command grades the workspace after the turn. NoTools tasks have
	// nothing to verify, and VerifyReport stays nil so the bench stays quiet.
	if task.TestCmd != nil && !task.NoTools {
		a.Verify = verifyRunner(task).Run
		// run_tests runs the grading command, so what the model sees matches
		// the grade. Approved like a user who set it with --verify.
		a.SetTestCommand(task.TestCmd, true)
	}

	if cfg.RalphMax > 0 && task.NoTools {
		return Result{}, fmt.Errorf("%s has no tests, so ralph does not apply", task.Name)
	}

	sys := prompt.Default()
	var reply string
	var turnErr error
	// transcript is the history without system prompts, as stored in the row
	var transcript []ollama.Message
	var ralph agent.RalphResult

	if cfg.RalphMax > 0 {
		sys = cfg.RalphPrompt
		if sys == "" {
			sys = prompt.RalphDefault()
		}
		// the bench approval hooks above stay as they are: the loop is the
		// only thing that differs from a single-turn run
		start := time.Now()
		ralph, turnErr = a.Ralph(context.Background(), agent.RalphConfig{
			Goal: task.Prompt, SystemPrompt: sys, MaxIterations: cfg.RalphMax, RunTests: verifyRunner(task).Run,
		})
		stats = ralph.Stats
		// the honest cost: every turn plus the harness's test runs between them
		stats.WallTime = time.Since(start)
		for k, h := range ralph.Histories {
			transcript = append(transcript, ollama.Message{Role: "system", Content: fmt.Sprintf("=== iteration %d ===", k+1)})
			transcript = append(transcript, h[1:]...)
		}
		if n := len(ralph.Histories); n > 0 {
			if last := ralph.Histories[n-1]; last[len(last)-1].Role == "assistant" {
				reply = last[len(last)-1].Content
			}
		}
	} else {
		history := []ollama.Message{{Role: "system", Content: sys}}
		reply, turnErr = a.Turn(context.Background(), &history, task.Prompt)
		transcript = history[1:]
	}

	ended := "ok"
	if turnErr != nil {
		//an unreachable server or a timeout is a harness problem, not the model
		switch {
		case errors.Is(turnErr, agent.ErrMaxRounds):
			ended = "max_rounds"
		case errors.Is(turnErr, agent.ErrTooManyFailures):
			ended = "too_many_failures"
		case errors.Is(turnErr, ollama.ErrTimeout):
			ended = "timeout"
		case errors.Is(turnErr, ollama.ErrUnreachable):
			ended = "server_unreachable"
		default:
			ended = "model_error"
		}
	}

	calls, errs := summarize(transcript)

	//before we grade
	edited, err := editApplied(task, workDir)
	if err != nil {
		return Result{}, err
	}

	var grade Grade
	if task.NoTools {
		grade = GradeNoTools(task, stats.Rounds, reply)
	} else {
		grade, err = GradeWorkspace(task, workDir)
		if err != nil {
			return Result{}, err
		}
	}

	unnecessary := 0
	if task.NoTools {
		for _, n := range calls {
			unnecessary += n
		}
	}
	sum := sha256.Sum256([]byte(sys))

	return Result{
		Task: task.Name, Model: cfg.Model, RunIndex: cfg.RunIndex,
		NumCtx: agent.NumCTX, Temperature: agent.Temperature, Seed: cfg.Seed,
		PromptHash: hex.EncodeToString(sum[:]), GitCommit: cfg.GitCommit, OllamaVersion: cfg.OllamaVersion,
		Passed: grade.Passed, NoTools: task.NoTools, Tampered: grade.Tampered, Ended: ended, EditApplied: edited,
		FinalReply: reply, Transcript: transcript,
		ToolCalls: calls, ToolErrors: errs,
		UnnecessaryCalls: unnecessary, ApprovedCommands: approved, DeclinedCommands: declined, GradeOutput: grade.Output,
		Rounds: stats.Rounds, Nudges: stats.Nudges, VerifyFollowUps: stats.VerifyFollowUps, Recovered: stats.Recovered,
		VerifyAttempts: stats.VerifyAttempts, VerifyPassed: stats.VerifyPassed,
		VerifyMS:     stats.VerifyMS.Milliseconds(),
		PromptTokens: stats.PromptTokens, OutputTokens: stats.OutputTokens,
		WallMS:    stats.WallTime.Milliseconds(),
		LoadMS:    stats.LoadTime.Milliseconds(),
		PrefillMS: stats.PrefillTime.Milliseconds(),
		GenMS:     stats.GenTime.Milliseconds(),
		RalphMax:  cfg.RalphMax, IterationsUsed: ralph.Iterations, StopReason: string(ralph.Stop),
	}, nil

}

// isTestCommand reports whether argv runs the task's tests: the same first two
// words as test_cmd ("go test"), with any arguments after that. Exact matching
// would decline what models actually send, since none of them add -timeout.
func isTestCommand(testCmd []string, argv []string) bool {
	n := min(2, len(testCmd))
	if n == 0 || len(argv) < n {
		return false
	}
	return slices.Equal(argv[:n], testCmd[:n])
}
