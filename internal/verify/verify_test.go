package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunnerPass(t *testing.T) {
	res := Runner{Command: []string{"go", "version"}}.Run(t.TempDir())
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if !res.Passed {
		t.Errorf("want pass, got %+v", res)
	}
	if !strings.Contains(res.Output, "go version") {
		t.Errorf("Output = %q, want the command output", res.Output)
	}
}

func TestRunnerFail(t *testing.T) {
	res := Runner{Command: []string{"sh", "-c", "exit 3"}}.Run(t.TempDir())
	if res.Err != nil {
		t.Fatalf("a non-zero exit is a verdict, not an error: %v", res.Err)
	}
	if res.Passed {
		t.Error("want fail")
	}
}

func TestRunnerTimeout(t *testing.T) {
	res := Runner{
		Command: []string{"sh", "-c", "sleep 2"},
		Timeout: 20 * time.Millisecond,
	}.Run(t.TempDir())

	if res.Err != nil {
		t.Fatalf("a timeout is a verdict, not an error: %v", res.Err)
	}
	if res.Passed {
		t.Error("want fail")
	}
	if !res.TimedOut {
		t.Error("want TimedOut")
	}
}

func TestRunnerFailIsNotTimeout(t *testing.T) {
	res := Runner{Command: []string{"sh", "-c", "exit 1"}}.Run(t.TempDir())
	if res.Passed || res.TimedOut {
		t.Errorf("a plain failure should be Passed=false TimedOut=false, got %+v", res)
	}
}

// a child that outlives the killed command keeps the output pipe open; the run
// must still come back shortly after the timeout instead of waiting for it
func TestRunnerTimeoutWithChildHoldingPipe(t *testing.T) {
	old := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })

	start := time.Now()
	res := Runner{
		Command: []string{"sh", "-c", "sleep 30; :"},
		Timeout: 100 * time.Millisecond,
	}.Run(t.TempDir())

	if !res.TimedOut {
		t.Errorf("want TimedOut, got %+v", res)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %v, the child kept the run blocked", took)
	}
}

func TestRunnerStartError(t *testing.T) {
	res := Runner{Command: []string{"metcode-no-such-command"}}.Run(t.TempDir())
	if res.Err == nil {
		t.Fatal("want an error when the command cannot start")
	}
	if res.Passed {
		t.Error("want fail")
	}
}

func TestRunnerClipsOutput(t *testing.T) {
	res := Runner{
		Command:   []string{"sh", "-c", "printf abcdefghij"},
		MaxOutput: 4,
	}.Run(t.TempDir())

	if res.Output != "abcd" {
		t.Errorf("Output = %q, want abcd", res.Output)
	}
}

func TestRunnerUsesWorkdir(t *testing.T) {
	workdir := t.TempDir()
	res := Runner{Command: []string{"sh", "-c", "pwd -P"}}.Run(workdir)
	if res.Err != nil {
		t.Fatal(res.Err)
	}

	want, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(res.Output); got != want {
		t.Errorf("workdir = %q, want %q", got, want)
	}
}

func TestRunnerMissingCommand(t *testing.T) {
	res := Runner{}.Run(os.TempDir())
	if res.Err == nil {
		t.Fatal("want an error for an empty command")
	}
	if res.Passed {
		t.Error("want fail")
	}
}
