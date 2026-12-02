// Package verify runs a command and reports whether it passed.
package verify

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

const (
	DefaultTimeout   = 90 * time.Second
	DefaultMaxOutput = 8000
)

type Result struct {
	Command  []string
	Passed   bool
	Output   string
	Duration time.Duration
	Err      error
	// TimedOut is set when the command was stopped at the timeout. Passed is
	// false then too; this tells a hang apart from a normal failure.
	TimedOut bool
}

// waitDelay is how long to wait for output pipes after a timeout kill. go test
// runs a separate test binary that keeps them open after the go command dies.
// A var so tests can shorten it.
var waitDelay = 5 * time.Second

type Runner struct {
	Command   []string
	Timeout   time.Duration
	MaxOutput int
}

// Func is the agent hook shape; Runner.Run satisfies it.
type Func func(workdir string) Result

func (r Runner) Run(workdir string) Result {
	start := time.Now()

	if len(r.Command) == 0 {
		return Result{Err: errors.New("verify: no command"), Duration: time.Since(start)}
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxOutput := r.MaxOutput
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutput
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	cmd.Dir = workdir
	cmd.WaitDelay = waitDelay
	out, err := cmd.CombinedOutput()

	res := Result{Command: r.Command, Output: clip(string(out), maxOutput), Duration: time.Since(start)}
	// Timeouts and non-zero exits are verdicts. Only a start failure is an Err.
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		res.Passed = true
	case ctx.Err() == context.DeadlineExceeded:
		res.TimedOut = true
	case errors.As(err, &exitErr):
	default:
		res.Err = err
	}
	return res
}

func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
