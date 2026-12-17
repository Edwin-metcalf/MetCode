package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

// recordApprove swaps the package-level Approve hook for a recorder that answers
// every prompt with answer, and restores the old hook when the test ends. The
// kind it is asked with is a contract bench relies on (bench/result.go declines
// kind "command" and allows everything else), so the tests below assert it.
func recordApprove(t *testing.T, answer bool) *[]string {
	t.Helper()
	old := Approve
	kinds := []string{}
	Approve = func(kind string) bool {
		kinds = append(kinds, kind)
		return answer
	}
	t.Cleanup(func() { Approve = old })
	return &kinds
}

func TestApprove_RunCommandAsksWithCommandKind(t *testing.T) {
	kinds := recordApprove(t, false)

	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "run_command",
		Arguments: map[string]any{"command": "go", "arguments": []any{"version"}},
	}}

	result := runCommandHelper(call, t.TempDir())

	if len(*kinds) != 1 || (*kinds)[0] != "command" {
		t.Errorf("run_command asked Approve with %v, want [command]", *kinds)
	}
	if result.Content != "command canceled by user" {
		t.Errorf("a declined command should say so, got %q", result.Content)
	}
}

// bench decides from argv, so ApproveCommand must get the full command line and
// the directory it would run in.
func TestApproveCommand_GetsArgvAndDir(t *testing.T) {
	old := ApproveCommand
	t.Cleanup(func() { ApproveCommand = old })
	var gotDir string
	var gotArgv []string
	ApproveCommand = func(dir string, argv []string) bool {
		gotDir, gotArgv = dir, argv
		return false
	}

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "run_command",
		Arguments: map[string]any{"command": "go", "arguments": []any{"test", "./..."}, "path": "sub"},
	}}

	result := runCommandHelper(call, root)

	if want := []string{"go", "test", "./..."}; strings.Join(gotArgv, " ") != strings.Join(want, " ") {
		t.Errorf("argv = %q, want %q", gotArgv, want)
	}
	if filepath.Base(gotDir) != "sub" {
		t.Errorf("dir = %q, want it to end in sub", gotDir)
	}
	if result.Content != "command canceled by user" {
		t.Errorf("a declined command should say so, got %q", result.Content)
	}
}

func TestApprove_EditFileAsksWithEditKind(t *testing.T) {
	kinds := recordApprove(t, true)

	root := t.TempDir()
	path := filepath.Join(root, "code.go")
	if err := os.WriteFile(path, []byte("package main\n\nfunc old() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "edit_file",
		Arguments: map[string]any{"path": "code.go", "old_text": "func old() {}", "new_text": "func fresh() {}"},
	}}

	result := editFileHelper(call, root)

	if len(*kinds) != 1 || (*kinds)[0] != "edit" {
		t.Errorf("edit_file asked Approve with %v, want [edit]", *kinds)
	}
	if strings.HasPrefix(result.Content, "error") {
		t.Fatalf("an approved edit should succeed, got %q", result.Content)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "func fresh() {}") {
		t.Errorf("edit not applied, file = %q", got)
	}
}

func TestApprove_CreateFileAsksWithEditKind(t *testing.T) {
	kinds := recordApprove(t, true)

	root := t.TempDir()
	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "edit_file",
		Arguments: map[string]any{"path": "new.txt", "old_text": "", "new_text": "hello\n"},
	}}

	result := editFileHelper(call, root)

	if len(*kinds) != 1 || (*kinds)[0] != "edit" {
		t.Errorf("creating a file asked Approve with %v, want [edit]", *kinds)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); err != nil {
		t.Errorf("approved create should write the file, stat err = %v (result %q)", err, result.Content)
	}
}

// an edit that cannot apply is refused before the confirm, so the user is never
// asked to approve a change that will not happen.
func TestApprove_NotAskedWhenEditCannotApply(t *testing.T) {
	kinds := recordApprove(t, true)

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "edit_file",
		Arguments: map[string]any{"path": "notes.txt", "old_text": "not present", "new_text": "x"},
	}}

	result := editFileHelper(call, root)

	if len(*kinds) != 0 {
		t.Errorf("a doomed edit must not prompt, asked Approve with %v", *kinds)
	}
	if !strings.HasPrefix(result.Content, "error") {
		t.Errorf("expected an error, got %q", result.Content)
	}
}

// An edit that leaves the file as it is must be an error, not "editted
// succesfully", and must not ask for approval. Both payload shapes go through
// it, and a resend that only drops the final newline counts as no change.
func TestEditFileHelper_NoChangeIsAnError(t *testing.T) {
	original := "package fixture\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"
	cases := []struct {
		name string
		args map[string]any
	}{
		{"content identical", map[string]any{"content": original}},
		{"content missing final newline", map[string]any{"content": strings.TrimSuffix(original, "\n")}},
		{"new_text as whole file", map[string]any{"new_text": original}},
		{"old_text equals new_text", map[string]any{"old_text": "return a + b", "new_text": "return a + b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kinds := recordApprove(t, true)
			root := t.TempDir()
			path := filepath.Join(root, "add.go")
			if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}

			tc.args["path"] = "add.go"
			result := editFileHelper(&ollama.ToolCall{Function: ollama.CalledFunction{
				Name: "edit_file", Arguments: tc.args,
			}}, root)

			if !strings.HasPrefix(result.Content, "error: edit_file changed nothing") {
				t.Errorf("got %q, want the no-change error", result.Content)
			}
			if len(*kinds) != 0 {
				t.Errorf("a no-op edit must not prompt, asked Approve with %v", *kinds)
			}
			if got, _ := os.ReadFile(path); string(got) != original {
				t.Errorf("file changed to %q", got)
			}
		})
	}
}

// BlockCommand refuses before the user is asked, with the error prefix the
// failure-streak guard counts.
func TestBlockCommand_RefusesBeforeAsking(t *testing.T) {
	kinds := recordApprove(t, true)
	asked := false
	oldCmd, oldBlock := ApproveCommand, BlockCommand
	ApproveCommand = func(string, []string) bool { asked = true; return true }
	BlockCommand = func(dir string, argv []string) string {
		if argv[0] == "rm" {
			return "rm is not on the allowlist"
		}
		return ""
	}
	t.Cleanup(func() { ApproveCommand, BlockCommand = oldCmd, oldBlock })

	call := &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "run_command",
		Arguments: map[string]any{"command": "rm", "arguments": []any{"a.go"}},
	}}
	got := runCommandHelper(call, t.TempDir())
	if got.Content != BlockedPrefix+"rm is not on the allowlist" {
		t.Errorf("reply = %q", got.Content)
	}
	if asked || len(*kinds) != 0 {
		t.Error("a blocked command still asked for approval")
	}
}
