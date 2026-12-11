package tools

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

// commandTimeout stops a command that hangs (a broken loop under go test) so it
// cannot freeze MetCode or a bench run. A var so tests can shorten it.
var commandTimeout = 2 * time.Minute

// commandWaitDelay is how long to wait for output pipes after the kill. A child
// the command started (go test runs a test binary) can hold them open, and
// without this the read would block until that child exits on its own.
var commandWaitDelay = 5 * time.Second

const (
	// NumCTX is 8192, so one command must not be able to fill the context.
	// Same budget as run_tests. Compilers print the first errors up front and
	// a count at the end; a timeout's useful part is the tail ("output so
	// far"). Keeping both ends holds onto that tail without dropping the start.
	maxCommandOutput  = 4000
	commandOutputKeep = 1900
)

// ApproveCommand decides whether run_command may run argv in dir. The CLI keeps
// the default (ask the user); bench replaces it to approve only test runs.
var ApproveCommand = func(dir string, argv []string) bool { return Approve("command") }

// BlockCommand is policy, checked before anyone is asked: a non-empty reason
// refuses the command with an "error: command blocked: " reply, so a model that
// keeps trying trips the failure-streak guard. nil (the default) blocks nothing.
// Ralph's auto mode sets it from CheckCommand, since nobody is there to ask.
var BlockCommand func(dir string, argv []string) string

// BlockedPrefix starts every BlockCommand refusal; the agent keys on it to know
// the command never ran.
const BlockedPrefix = "error: command blocked: "

func runCommandHelper(call *ollama.ToolCall, root string) ollama.Message {
	command, ok := call.Function.Arguments["command"].(string)
	if !ok || command == "" {
		return ollama.Message{
			Role:    "tool",
			Content: "error: invalid command",
		}
	}

	dir := root
	if rawPath, ok := call.Function.Arguments["path"].(string); ok && rawPath != "" {
		// filepath.Join would fold /etc into root/etc instead of escaping, so
		// reject absolute and rooted paths rather then silently resolcing them
		if isRootedPath(rawPath) {
			return ollama.Message{Role: "tool", Content: "error: path must be relative to the project root"}
		}
		resolved, err := resolveSafePath(root, rawPath)
		if err != nil {
			return ollama.Message{Role: "tool", Content: "error: path escapes project root"}
		}
		dir = resolved
	}

	var arguments []string
	if rawArgs, ok := call.Function.Arguments["arguments"].([]any); ok {
		for _, a := range rawArgs {
			if s, ok := a.(string); ok {
				arguments = append(arguments, s)
			}
		}
	}

	if BlockCommand != nil {
		if reason := BlockCommand(dir, append([]string{command}, arguments...)); reason != "" {
			printLoud("[tool] run_command blocked: ", reason)
			return ollama.Message{Role: "tool", Content: BlockedPrefix + reason}
		}
	}

	printLoud("----- MetCode wants to run a command ------")
	printLoud("directory: ", dir)
	printLoud("Command: ", command, strings.Join(arguments, " "))
	printLoud("------------------------------")

	if !ApproveCommand(dir, append([]string{command}, arguments...)) {
		return ollama.Message{Role: "tool", Content: "command canceled by user"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, arguments...)
	cmd.Dir = dir
	cmd.WaitDelay = commandWaitDelay

	output, err := cmd.CombinedOutput()
	// Trim the command's own bytes, not the sentence around them, so a long
	// log still starts with "error" or "Command ran" and the failure-streak
	// guard keeps working.
	text := TrimMiddle(string(output), maxCommandOutput, commandOutputKeep)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ollama.Message{
			Role:    "tool",
			Content: fmt.Sprintf("error: command timed out after %v and was stopped. It may be stuck in a loop. \nOutput so far: %s", commandTimeout, text),
		}
	}
	if err != nil {
		return ollama.Message{
			Role:    "tool",
			Content: fmt.Sprintf("error: Command Failed: %v \nOutput: %s", err, text),
		}
	}

	return ollama.Message{
		Role:    "tool",
		Content: fmt.Sprintf("Command ran succesfully, output: %v ", text),
	}
}

// isRootedPath is a helper that reorts wether path is absolute or rooted on any platform
// this should fix windows specific issue whwere filepath.IsAbs("/etc") is false
// so we check for leading slash or backslash and any name (C: , \\server)
func isRootedPath(p string) bool {
	return filepath.IsAbs(p) ||
		filepath.VolumeName(p) != "" ||
		strings.HasPrefix(p, "/") ||
		strings.HasPrefix(p, `\`)
}
