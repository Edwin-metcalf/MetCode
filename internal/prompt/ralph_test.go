package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/tools"
)

// The worker prompt must not name a tool: the schema is the only source of
// truth, and a second copy drifts (a stale prompt kept naming build_plan after
// the schema renamed it). It must not name a test command either: llama
// answered a named "go test" by calling a tool called "go test".
func TestRalphPrompt_NamesNoTools(t *testing.T) {
	p := RalphDefault()
	if strings.TrimSpace(p) == "" {
		t.Fatal("embedded ralph prompt is empty")
	}
	for _, tool := range tools.All {
		if strings.Contains(p, tool.Function.Name) {
			t.Errorf("ralph prompt names the tool %q", tool.Function.Name)
		}
	}
	for _, cmd := range []string{"go test", "pytest", "npm test", "cargo test", "make test"} {
		if strings.Contains(p, cmd) {
			t.Errorf("ralph prompt names the test command %q", cmd)
		}
	}
}

func TestLoadRalphPrompt_EmbeddedWhenNoOverride(t *testing.T) {
	home := t.TempDir()
	got, overridden, err := LoadRalphPrompt(home)
	if err != nil {
		t.Fatal(err)
	}
	if got != RalphDefault() || overridden {
		t.Errorf("overridden=%v, want the embedded prompt and no override", overridden)
	}
	// unlike the system prompt, nothing is seeded on disk
	if _, err := os.Stat(filepath.Join(home, ".metcode", "ralph_prompt.md")); !os.IsNotExist(err) {
		t.Errorf("LoadRalphPrompt wrote a file: %v", err)
	}
}

func TestLoadRalphPrompt_UsesTheUsersOverride(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".metcode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ralph_prompt.md"), []byte("my worker"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, overridden, err := LoadRalphPrompt(home)
	if err != nil {
		t.Fatal(err)
	}
	if got != "my worker" || !overridden {
		t.Errorf("got %q overridden=%v, want the user's file", got, overridden)
	}
}
