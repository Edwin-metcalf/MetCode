package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

// runApproved runs a shell script through run_command with approval forced on
// and the timeouts shortened, and reports how long it took.
func runApproved(t *testing.T, script string, timeout, waitDelay time.Duration) (ollama.Message, time.Duration) {
	t.Helper()
	return runApprovedIn(t, t.TempDir(), script, timeout, waitDelay)
}

// runApprovedIn is runApproved with a directory the test prepared, so a script
// can cat a file planted there.
func runApprovedIn(t *testing.T, dir, script string, timeout, waitDelay time.Duration) (ollama.Message, time.Duration) {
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
	result := runCommandHelper(call, dir)
	return result, time.Since(start)
}

func plantOutput(t *testing.T, payload string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out.txt"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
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

func TestRunCommandHelper_OutputAtLimitUnchanged(t *testing.T) {
	payload := strings.Repeat("a", maxCommandOutput)
	dir := plantOutput(t, payload)
	result, _ := runApprovedIn(t, dir, "cat out.txt", time.Minute, time.Second)

	want := "Command ran succesfully, output: " + payload + " "
	if result.Content != want {
		t.Fatalf("output at the limit should pass through unchanged (got %d bytes, want %d)", len(result.Content), len(want))
	}
}

func TestRunCommandHelper_LongOutputKeepsEnds(t *testing.T) {
	// The "a" shifts every "é" onto odd offsets, so a raw cut at byte 1900
	// lands in the middle of a character. SHOULD-DROP sits past the kept
	// head and before the kept tail.
	payload := "HEAD" + "a" + strings.Repeat("é", 1200) + "SHOULD-DROP" + strings.Repeat("é", 1200) + "TAIL"
	dir := plantOutput(t, payload)
	result, _ := runApprovedIn(t, dir, "cat out.txt", time.Minute, time.Second)

	if !strings.HasPrefix(result.Content, "Command ran succesfully, output: HEAD") {
		t.Fatalf("head should survive, got %q", headOf(result.Content))
	}
	if !strings.Contains(result.Content, "TAIL") {
		t.Fatalf("tail was dropped: %q", headOf(result.Content))
	}
	if !strings.Contains(result.Content, "\n...[truncated]...\n") {
		t.Fatal("missing truncation marker")
	}
	if strings.Contains(result.Content, "SHOULD-DROP") {
		t.Fatal("the middle of a long output was kept")
	}
	if !utf8.ValidString(result.Content) {
		t.Fatal("truncation split a UTF-8 character")
	}
	if len(result.Content) > maxCommandOutput {
		t.Fatalf("reply is %d bytes, the cap is %d", len(result.Content), maxCommandOutput)
	}
}

func TestRunCommandHelper_LongFailureStaysAnError(t *testing.T) {
	payload := "HEAD" + strings.Repeat("x", maxCommandOutput) + "TAIL"
	dir := plantOutput(t, payload)
	result, _ := runApprovedIn(t, dir, "cat out.txt; exit 3", time.Minute, time.Second)

	if !strings.HasPrefix(result.Content, "error: Command Failed") || strings.Contains(result.Content, "timed out") {
		t.Fatalf("a long failure must still be a failure, got %q", headOf(result.Content))
	}
	if !strings.Contains(result.Content, "HEAD") || !strings.Contains(result.Content, "TAIL") || !strings.Contains(result.Content, "[truncated]") {
		t.Fatalf("both ends and the marker should be kept, got %q", headOf(result.Content))
	}
	if len(result.Content) > maxCommandOutput {
		t.Fatalf("reply is %d bytes, the cap is %d", len(result.Content), maxCommandOutput)
	}
}

// A timeout's useful text is the end of "output so far": that is where the
// command was when it was stopped. The same two-ended cut has to keep it.
func TestRunCommandHelper_TimeoutKeepsTheTail(t *testing.T) {
	payload := "HEAD" + strings.Repeat("x", maxCommandOutput) + "STUCK"
	dir := plantOutput(t, payload)
	result, took := runApprovedIn(t, dir, "cat out.txt; exec sleep 30", time.Second, 300*time.Millisecond)

	if !strings.HasPrefix(result.Content, "error: command timed out") {
		t.Fatalf("want a timeout error, got %q", headOf(result.Content))
	}
	if !strings.Contains(result.Content, "HEAD") || !strings.Contains(result.Content, "STUCK") {
		t.Fatalf("timeout should keep the start and the end, got %q", headOf(result.Content))
	}
	if !strings.Contains(result.Content, "[truncated]") {
		t.Fatal("a long timeout output should be truncated")
	}
	if len(result.Content) > maxCommandOutput {
		t.Fatalf("reply is %d bytes, the cap is %d", len(result.Content), maxCommandOutput)
	}
	if took > 5*time.Second {
		t.Fatalf("took %v, the timeout did not stop the command", took)
	}
}

func headOf(s string) string {
	if len(s) > 120 {
		return s[:120]
	}
	return s
}
