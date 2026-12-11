package ui

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"
)

// sendInterrupt delivers a real SIGINT to this test process. interruptible has
// it registered, so it does not kill the binary.
func sendInterrupt(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("os.Interrupt cannot be sent to a process on windows")
	}
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
}

// The first Ctrl-C cancels the running work and does not quit.
func TestInterruptible_FirstCtrlCCancels(t *testing.T) {
	exited := false
	old := exit
	exit = func(int) { exited = true }
	t.Cleanup(func() { exit = old })

	cancelled := false
	interruptible(func(ctx context.Context) {
		sendInterrupt(t)
		select {
		case <-ctx.Done():
			cancelled = true
		case <-time.After(2 * time.Second):
		}
	})
	if !cancelled {
		t.Error("first Ctrl-C did not cancel the context")
	}
	if exited {
		t.Error("first Ctrl-C quit MetCode, want only a cancel")
	}
}

// A second Ctrl-C while the work is still running (stuck in a y/n read, say)
// quits with the conventional SIGINT exit code.
func TestInterruptible_SecondCtrlCQuits(t *testing.T) {
	codes := make(chan int, 1)
	old := exit
	exit = func(code int) { codes <- code }
	t.Cleanup(func() { exit = old })

	got := -1
	interruptible(func(ctx context.Context) {
		sendInterrupt(t)
		<-ctx.Done()
		sendInterrupt(t)
		select {
		case got = <-codes:
		case <-time.After(2 * time.Second):
		}
	})
	if got != 130 {
		t.Errorf("exit code = %d, want 130 after a second Ctrl-C", got)
	}
}
