package agent

import (
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

func editFileCall(path string) ollama.ToolCall {
	return ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "edit_file",
		Arguments: map[string]any{"path": path, "content": "x"},
	}}
}

func noopVerify(string) verify.Result { return verify.Result{Passed: true} }

// Every test-file convention is read-only while verify is on, and only then.
func TestRefuseTestEdit_AllTestFilePatterns(t *testing.T) {
	paths := []string{"add_test.go", "lib_test.rs", "test_cart.py", "cart_test.py",
		"cart.test.js", "cart.test.ts", "cart.test.jsx", "cart.test.tsx", "cart.spec.js", "cart.spec.ts"}

	on := &Agent{Verify: noopVerify, Quiet: true}
	off := &Agent{Quiet: true}
	for _, p := range paths {
		msg, refused := on.refuseTestEdit(editFileCall(p))
		if !refused || !strings.HasPrefix(msg.Content, "error: "+p+" is a test file") {
			t.Errorf("verify on, %s: refused=%v msg=%q", p, refused, msg.Content)
		}
		if _, refused := off.refuseTestEdit(editFileCall(p)); refused {
			t.Errorf("verify off, %s was refused", p)
		}
	}
	if _, refused := on.refuseTestEdit(editFileCall("cart.go")); refused {
		t.Error("cart.go was refused, it is not a test file")
	}
}

// The file that defines the test command is locked with the tests; files that
// configure some other tool are not.
func TestRefuseTestEdit_TestSetupFollowsTheCommand(t *testing.T) {
	cases := []struct {
		cmd     []string
		path    string
		refused bool
	}{
		{[]string{"make", "test"}, "Makefile", true},
		{[]string{"npm", "test"}, "package.json", true},
		{[]string{"python", "-m", "pytest"}, "tests/conftest.py", true},
		{[]string{"python", "-m", "pytest"}, "pyproject.toml", true},
		{[]string{"go", "test", "./..."}, "Makefile", false},
		{[]string{"go", "test", "./..."}, "package.json", false},
	}
	for _, c := range cases {
		a := &Agent{Verify: noopVerify, Quiet: true}
		a.SetTestCommand(c.cmd, true)
		msg, refused := a.refuseTestEdit(editFileCall(c.path))
		if refused != c.refused {
			t.Errorf("%q with %q: refused = %v, want %v", c.path, c.cmd, refused, c.refused)
			continue
		}
		// the "error" prefix is what the fail-round guard keys on
		if refused && !strings.HasPrefix(msg.Content, "error: ") {
			t.Errorf("%q: refusal %q does not start with error", c.path, msg.Content)
		}
	}

	// without verify, the setup files are as editable as before
	a := &Agent{Quiet: true}
	a.SetTestCommand([]string{"make", "test"}, true)
	if _, refused := a.refuseTestEdit(editFileCall("Makefile")); refused {
		t.Error("Makefile refused with verify off")
	}
}

// A blocked command never ran, so like a declined one it must not count as a
// change: otherwise a refusal would let run_tests repeat with nothing new.
func TestNoteToolResult_BlockedCommandIsNotAChange(t *testing.T) {
	a := &Agent{}
	call := ollama.ToolCall{Function: ollama.CalledFunction{Name: "run_command"}}
	a.noteToolResult(call, ollama.Message{Role: "tool", Content: tools.BlockedPrefix + "rm is not on the allowlist"})
	if a.changedSinceTests {
		t.Error("a blocked command was counted as a change")
	}
	a.noteToolResult(call, ollama.Message{Role: "tool", Content: "error: Command Failed: exit status 1"})
	if !a.changedSinceTests {
		t.Error("a command that ran and failed must still count as a possible change")
	}
}
