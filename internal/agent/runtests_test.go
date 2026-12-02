package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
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

// End to end: the model calls run_tests, sees the failure, and the turn goes on
// without the failing tests counting as a tool error.
func TestTurn_RunTests(t *testing.T) {
	recordApprovals(t, true)
	host, reqs := recordingOllama(t, toolReply(runTestsTool), toolReply(runTestsTool),
		toolReply(runTestsTool), toolReply(runTestsTool), toolReply(runTestsTool), textReply("done"))
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	a.SetTestCommand(shCommand(t, "echo '--- FAIL: TestClamp'; exit 1"), true)
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	// five failing runs in a row: if failures counted as errors, the streak
	// guard (maxFailRounds) would end the turn with ErrTooManyFailures
	reply, err := a.Turn(&history, "fix the tests")

	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if reply != "done" {
		t.Errorf("reply = %q", reply)
	}
	results := 0
	for _, m := range history {
		// toolReply gives the model's call message Role "tool" too, so a
		// result is a tool message without calls
		if m.Role == "tool" && len(m.ToolCalls) == 0 {
			results++
			if !strings.HasPrefix(m.Content, "Tests failed.") {
				t.Errorf("tool result = %q", m.Content)
			}
		}
	}
	if results != 5 {
		t.Errorf("want 5 run_tests results, got %d", results)
	}
	if len(*reqs) == 0 || !hasTool((*reqs)[0].Tools, runTestsTool) {
		t.Error("the request should offer run_tests when a command is set")
	}
}

func TestTurn_NoTestCommandHidesRunTests(t *testing.T) {
	host, reqs := recordingOllama(t, textReply("hi"))
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	if _, err := a.Turn(&history, "hello"); err != nil {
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
