package agent

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

// run_tests lives here and not in tools.Handle because only the agent knows the
// session's test command. The harness picks the command (configured with
// /verify, or verify.Detect); the model only decides when to run it.
const (
	runTestsTool = "run_tests"
	// same limit as run_command, so a hung test cannot freeze the session
	testTimeout = 2 * time.Minute
	// go test prints failures first and pytest summarizes last, so long output
	// keeps both ends (tools.TrimMiddle) instead of only the head
	maxTestFeedback  = 4000
	testFeedbackKeep = 1900
	// generous: the runner must not cut the tail before TrimMiddle sees it
	testRunnerMaxOutput = 1 << 20
)

const testsDeclinedReply = "tests not run: the user declined running tests this session."

// Replies when run_tests is called again with nothing changed since the last
// run this turn. They start with "error" on purpose: a call that cannot produce
// anything new is a failed call, so a model stuck repeating it trips the
// failure-streak guard instead of running the same tests until max_rounds (in
// the runTestTool study qwen ran them 12 times in a row without an edit).
const (
	testsUnchangedFailedReply = "error: nothing has changed since the last test run, so the results would be the same. Read the failing code and edit it before calling run_tests again."
	testsUnchangedPassedReply = "error: the tests already passed and nothing has changed since. Do not run them again; tell the user the result."
)

// resetTestRuns starts a new turn with no test run on record. Per turn, not per
// session: a new message can always rerun the tests, which covers what the
// change flag cannot see (a file edited by hand, a dependency installed).
func (a *Agent) resetTestRuns() {
	a.testsRan = false
	a.lastTestsPassed = false
	a.changedSinceTests = false
}

// recordTestRun notes a test run that actually happened, from run_tests or from
// the after-edit verify when it ran the same command.
func (a *Agent) recordTestRun(passed bool) {
	a.testsRan = true
	a.lastTestsPassed = passed
	a.changedSinceTests = false
}

// noteToolResult marks the code as possibly changed after a tool that can
// change files. When unsure it marks the change: the cost of a false "changed"
// is one extra test run, the cost of a false "unchanged" is a wrong refusal.
func (a *Agent) noteToolResult(call ollama.ToolCall, result ollama.Message) {
	switch call.Function.Name {
	case "edit_file":
		if !strings.HasPrefix(result.Content, "error") && result.Content != "Edit canceled by user" {
			a.changedSinceTests = true
		}
	case "run_command":
		// a failed command may still have written files, so only a decline or
		// a block (the command never ran) leaves the code as it was
		if result.Content != "command canceled by user" && !strings.HasPrefix(result.Content, tools.BlockedPrefix) {
			a.changedSinceTests = true
		}
	}
}

// recordVerifyRun counts the after-edit verify as a test run when it ran the
// run_tests command, so a model that calls run_tests right after it gets the
// short reply instead of a duplicate run. The output is already in history as
// the verification message.
func (a *Agent) recordVerifyRun(res verify.Result) {
	if res.Err == nil && slices.Equal(res.Command, a.testCommand) {
		a.recordTestRun(res.Passed)
	}
}

// SetTestCommand sets the command run_tests runs. approved skips the
// once-per-session question: true for a command the user configured, false for
// a detected one. nil turns run_tests off. A new command also clears an earlier
// "no", since setting it is the user changing their mind.
func (a *Agent) SetTestCommand(command []string, approved bool) {
	a.testCommand = command
	a.testsApproved = approved
	a.testsDeclined = false
}

// TestCommand is the command run_tests runs, nil when it is off.
func (a *Agent) TestCommand() []string { return a.testCommand }

// TestsApproved reports whether the test command may run without asking: set
// by the user, or allowed once already this session.
func (a *Agent) TestsApproved() bool { return a.testsApproved && !a.testsDeclined }

// ApproveTests records a yes to the test command, as the /ralph launch gate does.
func (a *Agent) ApproveTests() {
	a.testsApproved = true
	a.testsDeclined = false
}

func (a *Agent) testsAvailable() bool {
	return len(a.testCommand) > 0 && !a.testsDeclined
}

// requestTools is tools.All, minus run_tests when it cannot run and minus the
// plan tools inside Ralph. A tool that can only ever answer with an error is a
// trap for small models. It returns a copy and never edits tools.All, which is
// shared package state.
func (a *Agent) requestTools() []ollama.Tool {
	dropTests := !a.testsAvailable()
	if !dropTests && !a.noPlanTools {
		return tools.All
	}
	out := make([]ollama.Tool, 0, len(tools.All))
	for _, t := range tools.All {
		name := t.Function.Name
		if dropTests && name == runTestsTool {
			continue
		}
		if a.noPlanTools && (name == "create_plan" || name == "update_plan") {
			continue
		}
		out = append(out, t)
	}
	return out
}

// handleRunTests answers a run_tests call. The bool reports whether call was
// run_tests at all, the same shape as refuseTestEdit.
func (a *Agent) handleRunTests(call ollama.ToolCall) (ollama.Message, bool) {
	if call.Function.Name != runTestsTool {
		return ollama.Message{}, false
	}
	return a.runTests(), true
}

func (a *Agent) runTests() ollama.Message {
	// models call run_tests even when it is not in the schema (llama invented
	// it before it existed), so this has to answer something useful
	if len(a.testCommand) == 0 {
		return ollama.Message{Role: "tool", Content: "error: run_tests is not available because no test command is set. Ask the user to set one with /verify <command>."}
	}
	if a.testsDeclined {
		return ollama.Message{Role: "tool", Content: testsDeclinedReply}
	}
	if a.testsRan && !a.changedSinceTests {
		if !a.Quiet {
			fmt.Println("[tool] run_tests skipped: nothing changed since the last run this turn")
		}
		if a.lastTestsPassed {
			return ollama.Message{Role: "tool", Content: testsUnchangedPassedReply}
		}
		return ollama.Message{Role: "tool", Content: testsUnchangedFailedReply}
	}

	shown := strings.Join(a.testCommand, " ")
	if !a.testsApproved {
		if !a.Quiet {
			fmt.Printf("MetCode wants to run %q to check its work. Allow for this session? (y/n)\n", shown)
		}
		if !tools.Approve("tests") {
			// not an error: the user said no, the same as a declined command.
			// It also drops run_tests from later requests this session.
			a.testsDeclined = true
			return ollama.Message{Role: "tool", Content: testsDeclinedReply}
		}
		a.testsApproved = true
	}

	if !a.Quiet {
		fmt.Printf("[tool] run_tests: %s\n", shown)
	}
	res := verify.Runner{Command: a.testCommand, Timeout: testTimeout, MaxOutput: testRunnerMaxOutput}.Run(a.Root)
	if !a.Quiet {
		fmt.Printf("[tests] %s (%s)\n", testVerdict(res), res.Duration.Round(time.Millisecond))
	}
	// a command that could not start is not a run; trying again after the
	// user fixes it (or the error streak ending the turn) is the right path
	if res.Err == nil {
		a.recordTestRun(res.Passed)
	}
	return testResultMessage(res)
}

func testVerdict(res verify.Result) string {
	switch {
	case res.Err != nil:
		return "could not start"
	case res.Passed:
		return "pass"
	case res.TimedOut:
		return "timed out"
	}
	return "fail"
}

// testResultMessage turns a test run into the reply the model sees. Failing
// tests are not an error: the tool worked, and the failures are the answer, so
// they must not count toward the failure-streak guard. Only a command that
// could not start is an error. The command is never named: in verify-two-bugs
// llama answered a named "go test" by calling a tool called "go test".
func testResultMessage(res verify.Result) ollama.Message {
	var content string
	switch {
	case res.Err != nil:
		content = fmt.Sprintf("error: the test command could not start: %v", res.Err)
	case res.Passed:
		content = "All tests passed."
	case res.TimedOut:
		content = fmt.Sprintf("Tests did not finish within %v and were stopped. A test or the code it calls is probably stuck in a loop. Output so far:\n%s",
			testTimeout, tools.TrimMiddle(res.Output, maxTestFeedback, testFeedbackKeep))
	default:
		content = "Tests failed. Output:\n" + tools.TrimMiddle(res.Output, maxTestFeedback, testFeedbackKeep)
	}
	return ollama.Message{Role: "tool", Content: content}
}
