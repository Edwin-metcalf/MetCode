package tools

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

// runApproved runs a shell script through run_command with approval forced on
// and the timeouts shortened, and reports how long it took.
func runApproved(t *testing.T, script string, timeout, waitDelay time.Duration) (ollama.Message, time.Duration) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	oldApprove, oldTimeout, oldDelay := ApproveCommand, commandTimeout, commandWaitDelay
	t.Cleanup(func() { ApproveCommand, commandTimeout, commandWaitDelay = oldApprove, oldTimeout, oldDelay })
	ApproveCommand = func(string, []string) bool { return true }
	commandTimeout, commandWaitDelay = timeout, waitDelay

	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "run_command",
		Arguments: map[string]any{"command": "sh", "arguments": []any{"-c", script}},
	}}
	start := time.Now()
	result := runCommandHelper(call, t.TempDir())
	return result, time.Since(start)
}

func TestRunCommandHelper_TimesOut(t *testing.T) {
	// "exec" makes sleep replace sh, so the kill reaches the process holding the pipe
	result, took := runApproved(t, "echo started; exec sleep 30", 200*time.Millisecond, time.Second)

	if !strings.HasPrefix(result.Content, "error: command timed out after 200ms") {
		t.Errorf("want a timeout error, got %q", result.Content)
	}
	if !strings.Contains(result.Content, "started") {
		t.Errorf("output printed before the timeout should be kept, got %q", result.Content)
	}
	if took > 5*time.Second {
		t.Errorf("took %v, the timeout did not stop the command", took)
	}
}

// go test runs a separate test binary, so killing the go command leaves a
// child holding the output pipe. WaitDelay is what lets the call return.
func TestRunCommandHelper_TimesOutWhenChildHoldsPipe(t *testing.T) {
	// the trailing ":" stops sh from exec-ing sleep, so sleep is a real child
	result, took := runApproved(t, "sleep 30; :", 200*time.Millisecond, 300*time.Millisecond)

	if !strings.HasPrefix(result.Content, "error: command timed out") {
		t.Errorf("want a timeout error, got %q", result.Content)
	}
	if took > 5*time.Second {
		t.Errorf("took %v, a child holding the pipe kept the call blocked", took)
	}
}

func TestRunCommandHelper_FastCommandUnaffected(t *testing.T) {
	result, _ := runApproved(t, "echo hi", time.Minute, time.Second)

	if result.Content != "Command ran succesfully, output: hi\n " {
		t.Errorf("got %q", result.Content)
	}
}

func TestRunCommandHelper_FailureStillReportsFailure(t *testing.T) {
	result, _ := runApproved(t, "echo oops; exit 3", time.Minute, time.Second)

	if !strings.HasPrefix(result.Content, "error: Command Failed") || strings.Contains(result.Content, "timed out") {
		t.Errorf("a normal failure should not look like a timeout, got %q", result.Content)
	}
}
