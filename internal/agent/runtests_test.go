package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

// recordApprovals answers every approval with answer and records the kinds asked.
func recordApprovals(t *testing.T, answer bool) *[]string {
	t.Helper()
	oldApprove, oldQuiet := tools.Approve, tools.Quiet
	kinds := []string{}
	tools.Approve = func(kind string) bool {
		kinds = append(kinds, kind)
		return answer
	}
	tools.Quiet = true
	t.Cleanup(func() { tools.Approve, tools.Quiet = oldApprove, oldQuiet })
	return &kinds
}

// shCommand builds a test command from a shell script, skipping without sh.
func shCommand(t *testing.T, script string) []string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	return []string{"sh", "-c", script}
}

func hasTool(list []ollama.Tool, name string) bool {
	for _, tool := range list {
		if tool.Function.Name == name {
			return true
		}
	}
	return false
}

func TestTestResultMessage(t *testing.T) {
	cases := []struct {
		name      string
		res       verify.Result
		want      string // prefix
		wantError bool
	}{
		{"pass", verify.Result{Passed: true}, "All tests passed.", false},
		{"fail", verify.Result{Output: "--- FAIL: TestAdd"}, "Tests failed. Output:\n--- FAIL: TestAdd", false},
		{"hang", verify.Result{TimedOut: true, Output: "=== RUN TestLoop"}, "Tests did not finish within 2m0s", false},
		{"cannot start", verify.Result{Err: errors.New(`exec: "cargo": executable file not found`)}, "error: the test command could not start", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := testResultMessage(c.res)
			if msg.Role != "tool" {
				t.Errorf("Role = %q, want tool", msg.Role)
			}
			if !strings.HasPrefix(msg.Content, c.want) {
				t.Errorf("Content = %q, want prefix %q", msg.Content, c.want)
			}
			// the failure-streak guard only looks at this prefix
			if got := strings.HasPrefix(msg.Content, "error"); got != c.wantError {
				t.Errorf("starts with error = %v, want %v", got, c.wantError)
			}
			if strings.Contains(msg.Content, "go test") {
				t.Errorf("the command must not be named: %q", msg.Content)
			}
		})
	}
}

func TestTestResultMessage_LongOutputKeepsBothEnds(t *testing.T) {
	out := "FIRST FAILURE\n" + strings.Repeat("noise line\n", 2000) + "SUMMARY: 3 failed"
	msg := testResultMessage(verify.Result{Output: out})

	if len(msg.Content) > maxTestFeedback+200 {
		t.Errorf("reply is %d bytes, want it trimmed near %d", len(msg.Content), maxTestFeedback)
	}
	if !strings.Contains(msg.Content, "FIRST FAILURE") || !strings.Contains(msg.Content, "SUMMARY: 3 failed") {
		t.Errorf("trimming lost the head or the tail: %q", msg.Content)
	}
}

func TestRequestTools(t *testing.T) {
	before := len(tools.All)
	a := &Agent{}

	if hasTool(a.requestTools(), runTestsTool) {
		t.Error("no test command: run_tests should be left out")
	}
	a.SetTestCommand([]string{"go", "test", "./..."}, false)
	if !hasTool(a.requestTools(), runTestsTool) {
		t.Error("with a test command run_tests should be offered")
	}
	a.testsDeclined = true
	if hasTool(a.requestTools(), runTestsTool) {
		t.Error("after the user declined, run_tests should be left out")
	}
	a.SetTestCommand([]string{"go", "test", "./..."}, true)
	if !hasTool(a.requestTools(), runTestsTool) {
		t.Error("setting a command again should clear the earlier no")
	}

	if len(tools.All) != before || !hasTool(tools.All, runTestsTool) {
		t.Error("requestTools must not change tools.All")
	}
}

func TestRunTests_NoCommandIsError(t *testing.T) {
	kinds := recordApprovals(t, true)
	a := &Agent{Quiet: true, Root: t.TempDir()}

	msg, handled := a.handleRunTests(ollama.ToolCall{Function: ollama.CalledFunction{Name: runTestsTool}})

	if !handled || !strings.HasPrefix(msg.Content, "error: run_tests is not available") {
		t.Errorf("handled=%v content=%q", handled, msg.Content)
	}
	if len(*kinds) != 0 {
		t.Errorf("nothing to run, so nothing to ask: asked %v", *kinds)
	}
}

func TestHandleRunTests_IgnoresOtherTools(t *testing.T) {
	a := &Agent{}
	if _, handled := a.handleRunTests(ollama.ToolCall{Function: ollama.CalledFunction{Name: "read_file"}}); handled {
		t.Error("only run_tests should be handled")
	}
}

func TestRunTests_DetectedCommandAsksOnce(t *testing.T) {
	kinds := recordApprovals(t, true)
	a := &Agent{Quiet: true, Root: t.TempDir()}
	a.SetTestCommand(shCommand(t, "exit 0"), false)

	first := a.runTests()
	a.resetTestRuns() // approval is per session, so it must survive a new turn
	second := a.runTests()

	if first.Content != "All tests passed." || second.Content != "All tests passed." {
		t.Errorf("got %q then %q", first.Content, second.Content)
	}
	if len(*kinds) != 1 || (*kinds)[0] != "tests" {
		t.Errorf("want one approval of kind tests, got %v", *kinds)
	}
}

func TestRunTests_ConfiguredCommandNeverAsks(t *testing.T) {
	kinds := recordApprovals(t, false) // would decline if it were asked
	a := &Agent{Quiet: true, Root: t.TempDir()}
	a.SetTestCommand(shCommand(t, "exit 0"), true)

	if msg := a.runTests(); msg.Content != "All tests passed." {
		t.Errorf("got %q", msg.Content)
	}
	if len(*kinds) != 0 {
		t.Errorf("a configured command should not ask, asked %v", *kinds)
	}
}

func TestRunTests_DeclineIsRememberedAndNotAnError(t *testing.T) {
	kinds := recordApprovals(t, false)
	a := &Agent{Quiet: true, Root: t.TempDir()}
	a.SetTestCommand(shCommand(t, "exit 0"), false)

	first := a.runTests()
	second := a.runTests()

	for _, msg := range []ollama.Message{first, second} {
		if msg.Content != testsDeclinedReply {
			t.Errorf("got %q, want the declined reply", msg.Content)
		}
	}
	if len(*kinds) != 1 {
		t.Errorf("a no should be remembered, asked %d times", len(*kinds))
	}
}

func TestRunTests_FailingTestsShowOutput(t *testing.T) {
	recordApprovals(t, true)
	a := &Agent{Quiet: true, Root: t.TempDir()}
	a.SetTestCommand(shCommand(t, "echo '--- FAIL: TestClamp'; exit 1"), true)

	msg := a.runTests()

	if msg.Content != "Tests failed. Output:\n--- FAIL: TestClamp\n" {
		t.Errorf("got %q", msg.Content)
	}
}

// recordingOllama serves replies in order (repeating the last) and keeps every
// request so a test can check which tools were offered.
func recordingOllama(t *testing.T, replies ...ollama.ChatResponse) (string, *[]ollama.ChatRequest) {
	t.Helper()
	var reqs []ollama.ChatRequest
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollama.ChatRequest
		json.NewDecoder(r.Body).Decode(&req)
		reqs = append(reqs, req)
		i := min(n, len(replies)-1)
		n++
		json.NewEncoder(w).Encode(replies[i])
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &reqs
}

// countingTests is a failing test command that appends a line to runs.log in
// root every time it really runs, so a test can tell a run from a skipped one.
func countingTests(t *testing.T) []string {
	return shCommand(t, "echo run >> runs.log; echo '--- FAIL: TestClamp'; exit 1")
}

func realRuns(t *testing.T, root string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "runs.log"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "run\n")
}

// toolResults is every tool result in history. toolReply gives the model's
// call message Role "tool" too, so a result is a tool message without calls.
func toolResults(history []ollama.Message) []string {
	var out []string
	for _, m := range history {
		if m.Role == "tool" && len(m.ToolCalls) == 0 {
			out = append(out, m.Content)
		}
	}
	return out
}

// End to end: run, edit, run, edit, run. Each run follows a change, so all
// three really run, and failing tests never count as tool errors.
func TestTurn_RunTests(t *testing.T) {
	recordApprovals(t, true)
	host, reqs := recordingOllama(t,
		toolReply(runTestsTool), editReply("a.txt", "one\n"),
		toolReply(runTestsTool), editReply("a.txt", "two\n"),
		toolReply(runTestsTool), textReply("done"))
	root := t.TempDir()
	a := &Agent{Model: "test", Host: host, Root: root, Quiet: true}
	a.SetTestCommand(countingTests(t), true)
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	reply, err := a.Turn(context.Background(), &history, "fix the tests")

	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if reply != "done" {
		t.Errorf("reply = %q", reply)
	}
	if n := realRuns(t, root); n != 3 {
		t.Errorf("tests really ran %d times, want 3", n)
	}
	for _, r := range toolResults(history) {
		if strings.HasPrefix(r, "error") {
			t.Errorf("no result should be an error here, got %q", r)
		}
	}
	if len(*reqs) == 0 || !hasTool((*reqs)[0].Tools, runTestsTool) {
		t.Error("the request should offer run_tests when a command is set")
	}
}

// qwen's loop from the runTestTool study: run_tests over and over with no edit.
// One real run, then short error replies until the failure streak ends the turn.
func TestTurn_RepeatedRunTestsStopsTheLoop(t *testing.T) {
	recordApprovals(t, true)
	host, _ := recordingOllama(t, toolReply(runTestsTool)) // repeats forever
	root := t.TempDir()
	a := &Agent{Model: "test", Host: host, Root: root, Quiet: true}
	a.SetTestCommand(countingTests(t), true)
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	_, err := a.Turn(context.Background(), &history, "fix the tests")

	if !errors.Is(err, ErrTooManyFailures) {
		t.Fatalf("want ErrTooManyFailures, got %v", err)
	}
	if n := realRuns(t, root); n != 1 {
		t.Errorf("tests really ran %d times, want 1", n)
	}
	results := toolResults(history)
	if len(results) < 2 || !strings.HasPrefix(results[0], "Tests failed.") {
		t.Fatalf("results = %q", results)
	}
	for _, r := range results[1:] {
		if r != testsUnchangedFailedReply {
			t.Errorf("a repeat should get the unchanged reply, got %q", r)
		}
	}
}

func TestRunTests_UnchangedAfterPassUsesPassedReply(t *testing.T) {
	recordApprovals(t, true)
	a := &Agent{Quiet: true, Root: t.TempDir()}
	a.SetTestCommand(shCommand(t, "exit 0"), true)

	a.runTests()
	if msg := a.runTests(); msg.Content != testsUnchangedPassedReply {
		t.Errorf("got %q", msg.Content)
	}
}

// Which tool results count as "the code may have changed".
func TestNoteToolResult(t *testing.T) {
	cases := []struct {
		tool    string
		result  string
		changed bool
	}{
		{"edit_file", "file editted succesfully", true},
		{"edit_file", "Edit canceled by user", false},
		{"edit_file", "error: old_text not found in file", false},
		{"run_command", "Command ran succesfully, output: ok", true},
		{"run_command", "error: Command Failed: exit status 1", true}, // may still have written files
		{"run_command", "command canceled by user", false},
		{"read_file", "package main", false},
		{"search_files", "a.go:1: x", false},
		{runTestsTool, "Tests failed. Output:\n", false},
	}
	for _, c := range cases {
		t.Run(c.tool+": "+c.result, func(t *testing.T) {
			a := &Agent{}
			a.recordTestRun(false)
			a.noteToolResult(ollama.ToolCall{Function: ollama.CalledFunction{Name: c.tool}},
				ollama.Message{Role: "tool", Content: c.result})
			if a.changedSinceTests != c.changed {
				t.Errorf("changed = %v, want %v", a.changedSinceTests, c.changed)
			}
		})
	}
}

// A new turn always allows a rerun: the user may have changed things the flag
// cannot see, or just wants to check for a flaky test.
func TestTurn_NewTurnAllowsRerun(t *testing.T) {
	recordApprovals(t, true)
	// one run_tests per turn; the fake repeats only its last reply, so spell both out
	host, _ := recordingOllama(t, toolReply(runTestsTool), textReply("done"),
		toolReply(runTestsTool), textReply("done"))
	root := t.TempDir()
	a := &Agent{Model: "test", Host: host, Root: root, Quiet: true}
	a.SetTestCommand(countingTests(t), true)

	for i := 0; i < 2; i++ {
		history := []ollama.Message{{Role: "system", Content: "sys"}}
		if _, err := a.Turn(context.Background(), &history, "run the tests"); err != nil {
			t.Fatal(err)
		}
	}
	if n := realRuns(t, root); n != 2 {
		t.Errorf("tests really ran %d times across two turns, want 2", n)
	}
}

// The after-edit verify ran the same command, so run_tests right after it is a
// duplicate: the model gets the short reply and the tests do not run again.
func TestTurn_VerifyCountsAsTestRun(t *testing.T) {
	recordApprovals(t, true)
	host, _ := recordingOllama(t,
		editReply("a.txt", "one\n"), textReply("done"), // edit, then verify runs
		toolReply(runTestsTool), textReply("ok"))
	root := t.TempDir()
	cmd := []string{"go", "test", "./..."}
	script := &verifyScript{results: []verify.Result{{Command: cmd, Output: "--- FAIL: TestAdd"}}}
	a := &Agent{Model: "test", Host: host, Root: root, Quiet: true, Verify: script.run}
	a.SetTestCommand(cmd, true)
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	if _, err := a.Turn(context.Background(), &history, "fix it"); err != nil {
		t.Fatal(err)
	}
	if script.calls != 1 {
		t.Fatalf("verify ran %d times, want 1", script.calls)
	}
	results := toolResults(history)
	if last := results[len(results)-1]; last != testsUnchangedFailedReply {
		t.Errorf("run_tests after verify should be skipped, got %q", last)
	}
}

// A verify with a different command is not the run_tests command, so it does
// not count; run_tests still runs.
func TestRecordVerifyRun_DifferentCommandDoesNotCount(t *testing.T) {
	a := &Agent{}
	a.SetTestCommand([]string{"go", "test", "./..."}, true)

	a.recordVerifyRun(verify.Result{Command: []string{"make", "lint"}, Passed: true})

	if a.testsRan {
		t.Error("a different verify command should not count as a test run")
	}
}

func TestTurn_NoTestCommandHidesRunTests(t *testing.T) {
	host, reqs := recordingOllama(t, textReply("hi"))
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	if _, err := a.Turn(context.Background(), &history, "hello"); err != nil {
		t.Fatal(err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("want 1 request, got %d", len(*reqs))
	}
	if hasTool((*reqs)[0].Tools, runTestsTool) {
		t.Error("run_tests should not be offered without a test command")
	}
	if !hasTool((*reqs)[0].Tools, "read_file") {
		t.Error("the other tools should still be offered")
	}
}
