package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

func editCall(path string) *ollama.ToolCall {
	return &ollama.ToolCall{Function: ollama.CalledFunction{
		Name:      "edit_file",
		Arguments: map[string]any{"path": path, "old_text": "", "new_text": "x\n"},
	}}
}

// Anything inside .git is refused before the user is asked, in any case and at
// any depth. Look-alike names next to it stay writable.
func TestEditFile_RefusesGitDir(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	kinds := recordApprove(t, true)

	for _, p := range []string{".git/config", ".git/hooks/pre-commit", "sub/.git/config", ".GIT/config", `.git\config`} {
		got := editFileHelper(editCall(p), root)
		if got.Content != "error: files inside .git cannot be edited" {
			t.Errorf("edit_file %q = %q, want the .git refusal", p, got.Content)
		}
	}
	if len(*kinds) != 0 {
		t.Errorf("a refused .git edit asked the user %d times, want 0", len(*kinds))
	}

	for _, p := range []string{".gitignore", "my.git.txt", "docs/git/notes.md"} {
		got := editFileHelper(editCall(p), root)
		if strings.HasPrefix(got.Content, "error") {
			t.Errorf("edit_file %q = %q, want it allowed", p, got.Content)
		}
	}
}

// A symlink inside the project that points at .git must not hide it.
func TestEditFile_RefusesGitDirThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on windows")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	recordApprove(t, true)

	got := editFileHelper(editCall("link/config"), root)
	if got.Content != "error: files inside .git cannot be edited" {
		t.Errorf("edit through a symlink to .git = %q, want the .git refusal", got.Content)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "config")); !os.IsNotExist(err) {
		t.Errorf(".git/config was written through the symlink: %v", err)
	}
}

func TestIsTestSetupFile(t *testing.T) {
	cases := []struct {
		cmd  []string
		path string
		want bool
	}{
		{[]string{"make", "test"}, "Makefile", true},
		{[]string{"make", "test"}, "package.json", false},
		{[]string{"npm", "test"}, "package.json", true},
		{[]string{"yarn", "test"}, "web/package.json", true},
		{[]string{"pnpm", "test"}, "Makefile", false},
		{[]string{"python", "-m", "pytest"}, "conftest.py", true},
		{[]string{"python", "-m", "pytest"}, "tests/conftest.py", true},
		{[]string{"python", "-m", "pytest"}, "pyproject.toml", true},
		{[]string{"pytest"}, "pytest.ini", true},
		{[]string{"uv", "run", "pytest"}, "setup.cfg", true},
		{[]string{"pytest"}, "tox.ini", true},
		{[]string{"pytest"}, "cart.py", false},
		{[]string{"go", "test", "./..."}, "Makefile", false},
		{[]string{"go", "test", "./..."}, "package.json", false},
		{[]string{"cargo", "test"}, "Cargo.toml", false},
		{nil, "Makefile", false},
	}
	for _, c := range cases {
		if got := IsTestSetupFile(c.path, c.cmd); got != c.want {
			t.Errorf("IsTestSetupFile(%q, %q) = %v, want %v", c.path, c.cmd, got, c.want)
		}
	}
}

// The catcher refuses the same writes edit_file does: into .git, and over the
// file that defines the session's test command.
func TestCheckCommand_GitDirAndTestSetup(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	make_ := []string{"make", "test"}
	goTest := []string{"go", "test", "./..."}

	cases := []struct {
		name   string
		argv   []string
		test   []string
		safe   bool
		reason string
	}{
		{"cp into .git", []string{"cp", "evil", ".git/config"}, goTest, false, "inside .git"},
		{"touch a hook", []string{"touch", ".git/hooks/x"}, goTest, false, "inside .git"},
		{"cat .git is a read", []string{"cat", ".git/config"}, goTest, true, ""},
		{"cp .gitignore", []string{"cp", "a", ".gitignore"}, goTest, true, ""},
		{"cp over Makefile with make test", []string{"cp", "x", "Makefile"}, make_, false, "defines how the tests run"},
		{"cp over Makefile with go test", []string{"cp", "x", "Makefile"}, goTest, true, ""},
		{"cp over conftest with pytest", []string{"cp", "x", "tests/conftest.py"}, []string{"pytest"}, false, "defines how the tests run"},
		{"cat Makefile is a read", []string{"cat", "Makefile"}, make_, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CheckCommand(root, root, c.argv, c.test)
			if got.Safe != c.safe {
				t.Fatalf("safe = %v (reason %q), want %v", got.Safe, got.Reason, c.safe)
			}
			if !c.safe && !strings.Contains(got.Reason, c.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, c.reason)
			}
		})
	}
}
