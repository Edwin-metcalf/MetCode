// agent runs the loop between the model and the tools helper files like normalize and compact also in the package
// normalize helps normalize reponses and clean up wierd model quircks
// compact uses a transcript and a fixed prompt to shrink the conversation
package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/plan"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

const (
	maxToolRounds     = 12
	maxFailRounds     = 3
	maxVerifyAttempts = 2
)

var (
	ErrMaxRounds       = errors.New("too many tool-call rounds in one turn")
	ErrTooManyFailures = errors.New("tool calls kept failing")
)

type Agent struct {
	Model string
	Host  string
	Root  string
	Plan  []plan.Item
	// returns runs when the request finishes (the UI uses it for the spinner).
	Wait  func() func()
	Stats func(TurnStats)
	// silences the per-call log; bench sets it so a run prints only its JSON line
	Quiet bool
	// ExpectEdit asks for one nudge when a turn ends without a successful
	// edit_file. It is opt-in because only the caller knows whether the prompt
	// was supposed to change a file; chat chit-chat must never be nudged.
	ExpectEdit bool
	// Verify runs after an applied edit; nil disables it.
	Verify verify.Func
	// VerifyReport prints each verification result to the CLI.
	VerifyReport func(verify.Result, bool)
	// Seed is sent on every request so a run can be repeated; 0 means random.
	Seed int

	// run_tests state, set through SetTestCommand (see runtests.go). Separate
	// from Verify: offering the tool and auto-checking after edits are two
	// different opt-ins.
	testCommand   []string
	testsApproved bool
	testsDeclined bool
	// per-turn: has a test run happened, did it pass, and could the code have
	// changed since. Reset by resetTestRuns at the start of every turn.
	testsRan          bool
	lastTestsPassed   bool
	changedSinceTests bool

	// noPlanTools leaves create_plan and update_plan out of requests. Ralph sets
	// it for its iterations: a fresh context per iteration would lose the plan.
	noPlanTools bool
}

type TurnStats struct {
	Calls           int
	Rounds          int
	Nudges          int
	VerifyFollowUps int // verify failures answered with text, pushed back once
	Recovered       int // replies whose pasted file became an edit_file call
	VerifyAttempts  int
	VerifyPassed    bool
	VerifyMS        time.Duration
	PromptTokens    int
	OutputTokens    int
	PrefillTime     time.Duration
	GenTime         time.Duration
	LoadTime        time.Duration
	WallTime        time.Duration

	// Edited lists the paths of edit_file calls that applied, in order (a
	// declined edit is not here). LastEditErr is the last edit_file error,
	// clipped. Ralph builds its harness note from both.
	Edited      []string
	LastEditErr string
}

// exported to bench
// constants for communication with the model
const Temperature = 0.2
const NumCTX = 8192

func addStats(s *TurnStats, r ollama.ChatResponse) {
	s.PromptTokens += r.PromptEvalCount
	s.OutputTokens += r.EvalCount
	s.PrefillTime += time.Duration(r.PromptEvalDuration)
	s.GenTime += time.Duration(r.EvalDuration)
	s.LoadTime += time.Duration(r.LoadDuration)
}

// logCall folds one model call into the turn totals and prints a line for it.
// printing lives here rather than in addStats so the accumulator stays pure
func logCall(s *TurnStats, r ollama.ChatResponse, quiet bool) {
	addStats(s, r)
	s.Calls++

	if quiet {
		return
	}

	perSec := 0.0
	if r.EvalDuration > 0 {
		perSec = float64(r.EvalCount) / time.Duration(r.EvalDuration).Seconds()
	}
	fmt.Printf("[call] %d prompt_tok=%d eval_tok=%d prefill=%s gen=%s (%.1f tok/s) load=%s\n",
		s.Calls, r.PromptEvalCount, r.EvalCount,
		time.Duration(r.PromptEvalDuration).Round(time.Millisecond),
		time.Duration(r.EvalDuration).Round(time.Millisecond), perSec,
		time.Duration(r.LoadDuration).Round(time.Millisecond))
}

func BuildChatRequest(history []ollama.Message, model string) ollama.ChatRequest {
	var outgoing ollama.ChatRequest

	outgoing.Messages = history
	outgoing.Model = model
	outgoing.Stream = false
	outgoing.Options.Temperature = Temperature
	outgoing.Options.NumCtx = NumCTX
	outgoing.Tools = tools.All

	return outgoing
}

// used for compact right now but could be for others, by not including any tool definitions we lower our context by like 600
func BuildChatRequestNoTools(history []ollama.Message, model string) ollama.ChatRequest {
	var outgoing ollama.ChatRequest

	outgoing.Messages = history
	outgoing.Model = model
	outgoing.Stream = false
	outgoing.Options.Temperature = Temperature
	outgoing.Options.NumCtx = NumCTX
	outgoing.Tools = []ollama.Tool{}

	return outgoing
}

func firstCallOnly(m ollama.Message) ollama.Message {
	if len(m.ToolCalls) > 1 {
		m.ToolCalls = m.ToolCalls[:1]
	}
	return m
}

// noToolsFlag should be true if you do not want to include tools on the call
func (a *Agent) chat(ctx context.Context, history []ollama.Message, noToolsFlag bool) (ollama.ChatResponse, error) {
	if a.Wait != nil {
		stop := a.Wait()
		defer stop()
	}
	req := BuildChatRequest(history, a.Model)
	req.Tools = a.requestTools()
	if noToolsFlag {
		req = BuildChatRequestNoTools(history, a.Model)
	}
	req.Options.Seed = a.Seed
	return ollama.Chat(ctx, req, a.Host)
}

// interruptedNote is left in history when a turn is cancelled after it already
// did something, so the next turn knows the last request was cut off and any
// edit it made before the cut is still on disk.
const interruptedNote = "The user interrupted the previous request."

// Turn runs one user message through the model and tool loop. Cancelling ctx
// stops it at the next model call or tool round and returns context.Canceled.
func (a *Agent) Turn(ctx context.Context, history *[]ollama.Message, userInput string) (string, error) {
	start := time.Now()
	var stats TurnStats

	defer func() {
		stats.WallTime = time.Since(start)
		if a.Stats != nil {
			a.Stats(stats)
		}
	}()
	before := len(*history)
	reply, err := a.runTurn(ctx, history, userInput, &stats)
	// a cancel on the first call already removed the user message, so history
	// is back to where it was and there is nothing to annotate
	if errors.Is(err, context.Canceled) && len(*history) > before {
		*history = append(*history, ollama.Message{Role: "system", Content: interruptedNote})
	}
	return reply, err
}

// recordResponse runs a model message through the cleanup every response needs
// and appends it to history. Every response site (first, tool round, verify
// retry, nudge) goes through here, or a call shape recovered at one site is lost
// at another.
func (a *Agent) recordResponse(history *[]ollama.Message, resp ollama.ChatResponse, stats *TurnStats) ollama.ChatResponse {
	resp.Message = firstCallOnly(resp.Message)
	resp.Message = canonicalizeNativeCalls(resp.Message)
	resp.Message = a.normalizeMessage(resp.Message)
	if recovered, path, ok := recoverPastedFile(resp.Message, *history, a.Root); ok {
		resp.Message = recovered
		stats.Recovered++
		if !a.Quiet {
			fmt.Printf("[recover] pasted file -> edit_file %s\n", path)
		}
	}
	*history = append(*history, resp.Message)
	return resp
}

func (a *Agent) runTurn(ctx context.Context, history *[]ollama.Message, userInput string, stats *TurnStats) (string, error) {
	//turns user input to history and runs the model tool loop until we have an anser without a tool call

	*history = append(*history, ollama.Message{Role: "user", Content: userInput})
	a.resetTestRuns()

	resp, err := a.chat(ctx, *history, false)
	if err != nil {
		//dont add empty
		*history = (*history)[:len(*history)-1]
		return "", err
	}
	logCall(stats, resp, a.Quiet)

	resp = a.recordResponse(history, resp, stats)

	failRounds := 0
	edited := false
	pendingVerify := false
	verifyAttempts := 0
	nudged := false
	// the last edit_file failure, quoted back in the nudge. Empty when the model
	// never called edit_file at all (or only called it successfully).
	lastEditErr := ""
	// awaitingFix is set by a verify failure and cleared when the model answers
	// it with an edit (applied or declined by the user). followedUp limits the
	// push-back to once per failure. failOutput is what the follow-up quotes.
	awaitingFix, followedUp := false, false
	failOutput := ""
	// one shared budget: a nudged attempt cannot double the tool-call allowance
	rounds := 0

	for {
		for len(resp.Message.ToolCalls) > 0 {
			// a Ctrl-C that landed just as the reply arrived must not run the
			// tool (an edit_file would still ask the user to confirm)
			if err := ctx.Err(); err != nil {
				return "", err
			}
			stats.Rounds += 1
			if rounds >= maxToolRounds {
				return "", ErrMaxRounds
			}
			rounds++

			allFailed := true

			for _, call := range resp.Message.ToolCalls {
				result, handled := a.refuseTestEdit(call)
				if !handled {
					result, handled = a.handleRunTests(call)
				}
				if !handled {
					result = tools.Handle(call, a.Root, &a.Plan)
				}
				a.noteToolResult(call, result)

				if !strings.HasPrefix(result.Content, "error") {
					allFailed = false
					// A user refusal ("Edit canceled by user") is not an error and
					// also not a reason to nag the model into trying again.
					if call.Function.Name == "edit_file" {
						edited = true
						awaitingFix = false
						if result.Content != "Edit canceled by user" {
							pendingVerify = true
							path, _ := call.Function.Arguments["path"].(string)
							stats.Edited = append(stats.Edited, path)
						}
					}
				} else if call.Function.Name == "edit_file" {
					lastEditErr = clip(result.Content, 240)
					stats.LastEditErr = lastEditErr
				}
				*history = append(*history, result)
			}

			if allFailed {
				failRounds++
			} else {
				failRounds = 0
			}

			if failRounds > maxFailRounds {
				return "", ErrTooManyFailures
			}

			resp, err = a.chat(ctx, *history, false)
			if err != nil {
				return "", err
			}

			logCall(stats, resp, a.Quiet)
			resp = a.recordResponse(history, resp, stats)
		}

		// Verify only after a real edit, and only when a new edit needs checking.
		if a.Verify != nil && pendingVerify && verifyAttempts < maxVerifyAttempts {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			verifyAttempts++
			pendingVerify = false

			res := a.Verify(a.Root)
			a.recordVerifyRun(res)
			final := verifyAttempts >= maxVerifyAttempts
			stats.VerifyAttempts++
			stats.VerifyMS += res.Duration
			if a.VerifyReport != nil {
				a.VerifyReport(res, final)
			}

			if res.Err != nil {
				*history = append(*history, ollama.Message{Role: "system", Content: verificationErrorMessage(res)})
				break
			}
			if res.Passed {
				stats.VerifyPassed = true
				break
			}

			if final {
				*history = append(*history, ollama.Message{Role: "system", Content: verificationLimitMessage(res)})
				break
			}
			*history = append(*history, ollama.Message{Role: "system", Content: verificationFailureMessage(res)})
			awaitingFix, followedUp, failOutput = true, false, res.Output
			if rounds >= maxToolRounds {
				return "", ErrMaxRounds
			}
			rounds++
			resp, err = a.chat(ctx, *history, false)
			if err != nil {
				return "", err
			}
			logCall(stats, resp, a.Quiet)
			resp = a.recordResponse(history, resp, stats)
			continue
		}

		// the model answered a verify failure without changing any code: push
		// back once, quoting the first failure. Unlike the edit nudge this is not
		// opt-in, because a failed verify is proof the work is unfinished.
		if awaitingFix && !followedUp {
			followedUp = true
			stats.VerifyFollowUps++
			*history = append(*history, ollama.Message{Role: "system", Content: verifyFollowUp(failOutput)})

			resp, err = a.chat(ctx, *history, false)
			if err != nil {
				return "", err
			}
			logCall(stats, resp, a.Quiet)
			resp = a.recordResponse(history, resp, stats)
			continue
		}

		// the model is about to end the turn: nudge once if the caller expected
		// a file change and none landed. A successful edit ends the turn as usual.
		if !a.ExpectEdit || edited || nudged {
			break
		}
		nudged = true
		stats.Nudges += 1
		*history = append(*history, ollama.Message{Role: "system", Content: editNudgeFor(lastEditErr)})

		resp, err = a.chat(ctx, *history, false)
		if err != nil {
			return "", err
		}
		logCall(stats, resp, a.Quiet)
		resp = a.recordResponse(history, resp, stats)
	}
	return resp.Message.Content, nil

}
