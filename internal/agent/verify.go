package agent

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

const maxVerifyFeedback = 8000

// refuseTestEdit keeps test files, and the files that configure the test
// command, read-only while verify is on, because they are what verify trusts.
// In the verify-two-bugs-msgUpdate study llama answered a failing test by
// rewriting scores_test.go in 11 of 20 runs (9 applied). The setup files close
// the same hole one level up: a Makefile test target edited to "true" passes
// with every test file untouched. It lives here and not in tools.Handle because
// only the agent knows whether verify is on and what the test command is.
// Aliases like write_file are already canonicalized to edit_file.
func (a *Agent) refuseTestEdit(call ollama.ToolCall) (ollama.Message, bool) {
	if a.Verify == nil || call.Function.Name != "edit_file" {
		return ollama.Message{}, false
	}
	path, _ := call.Function.Arguments["path"].(string)
	switch {
	case tools.IsTestFile(path):
		if !a.Quiet {
			fmt.Printf("[tool] edit_file %s refused: test files are read-only while verify is on\n", path)
		}
		return ollama.Message{Role: "tool", Content: fmt.Sprintf("error: %s is a test file and is read-only. Do not change the tests; edit the code they test instead.", path)}, true
	case tools.IsTestSetupFile(path, a.testCommand):
		if !a.Quiet {
			fmt.Printf("[tool] edit_file %s refused: it defines how the tests run\n", path)
		}
		return ollama.Message{Role: "tool", Content: fmt.Sprintf("error: %s defines how the tests run and is read-only while verify is on. Fix the code, not the test setup.", filepath.Base(path))}, true
	}
	return ollama.Message{}, false
}

func verifyCommand(res verify.Result) string {
	if len(res.Command) == 0 {
		return "unknown command"
	}
	return strings.Join(res.Command, " ")
}

// verificationFailureMessage does not name the command. In the verify-two-bugs
// study llama answered a "Command: go test ..." line by calling a tool named
// "go test" in 18 of 20 runs instead of editing; the CLI still shows the
// command through VerifyReport. The "Verification failed" prefix is kept so
// tests and transcript queries still find it.
func verificationFailureMessage(res verify.Result) string {
	return "Verification failed: the tests still fail after your edit. MetCode already ran them for you; do not run them yourself.\n" +
		"Test output:\n" + clip(res.Output, maxVerifyFeedback) + "\n" +
		"Work out which line of the code produces that wrong result, then call edit_file with the fix. " +
		"Fix the code, not the test files. Do not claim success until the tests pass."
}

// verifyFollowUp is sent once when the model answers a verify failure with text
// and no edit. In the errorCommand and runTestTool studies qwen did that in 18
// of 20 two-bugs runs, and the turn ended with the tests still failing. Only the
// first failure is quoted: the full output was already in the failure message.
func verifyFollowUp(output string) string {
	return "The tests still fail and no code has changed since. Do not reply in text and do not claim success. " +
		"Call edit_file now with a fix to the code, not the test files. The first failure is: " + firstFailure(output)
}

// fileLine matches a file.ext:line position, the line most test runners use to
// name what went wrong: go test ("scores_test.go:18: ... want -2"), compilers
// ("./discount.go:4:6: Discounted redeclared", "src/lib.rs:4:5"), pytest
// ("test_cart.py:12: AssertionError") and node ("cart.test.js:7:5"). It is not
// tied to one language: the harness runs whatever test command the user set.
var fileLine = regexp.MustCompile(`[\w./-]+\.\w+:\d+`)

// firstFailure picks the most useful single line of test output: the first
// file:line line, else the first FAIL line, else the start of the output.
func firstFailure(output string) string {
	lines := strings.Split(output, "\n")
	for _, l := range lines {
		if fileLine.MatchString(l) {
			return clip(strings.TrimSpace(l), 240)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "FAIL") {
			return clip(strings.TrimSpace(l), 240)
		}
	}
	return clip(strings.TrimSpace(output), 240)
}

func verificationLimitMessage(res verify.Result) string {
	return "Verification failed after the file change; retry limit reached.\n" +
		"Command: " + verifyCommand(res) + "\n" +
		"Output:\n" + clip(res.Output, maxVerifyFeedback)
}

func verificationErrorMessage(res verify.Result) string {
	return "Verification could not run. Command: " + verifyCommand(res) +
		". Error: " + res.Err.Error()
}
