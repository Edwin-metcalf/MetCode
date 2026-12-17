package ui

import (
	"context"
	"fmt"
	"os"
	"os/signal"
)

// exit is os.Exit, swapped in tests so a second Ctrl-C can be checked without
// killing the test binary.
var exit = os.Exit

// interruptible runs fn with a context the first Ctrl-C cancels; a second
// Ctrl-C while fn is still running quits MetCode. The handler only exists while
// fn runs, so at the prompt Ctrl-C keeps its default (quit).
//
// Ctrl-C reaches the whole foreground process group, so a running go test or
// run_command child is killed by the terminal itself and needs no context. A
// y/n confirm blocks in os.Stdin.Read, which no context can wake: there the
// cancel takes effect after Enter, or the second Ctrl-C quits.
func interruptible(fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-sigs:
		case <-done:
			return
		}
		fmt.Println("\ninterrupting... (Ctrl-C again to quit)")
		cancel()
		select {
		case <-sigs:
			fmt.Println("\nshutting down")
			exit(130)
		case <-done:
		}
	}()

	fn(ctx)
}
