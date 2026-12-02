package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		name       string
		files      map[string]string
		wantCmd    string
		wantMarker string
	}{
		{"go", map[string]string{"go.mod": "module x\n"}, "go test ./...", "go.mod"},
		{"rust", map[string]string{"Cargo.toml": "[package]\n"}, "cargo test", "Cargo.toml"},
		{"npm with tests", map[string]string{"package.json": `{"scripts": {"test": "jest"}}`}, "npm test", "package.json"},
		{"npm placeholder is not tests", map[string]string{"package.json": `{"scripts": {"test": "echo \"Error: no test specified\" && exit 1"}}`}, "", ""},
		{"npm without scripts", map[string]string{"package.json": `{"name": "x"}`}, "", ""},
		{"broken package.json", map[string]string{"package.json": `{not json`}, "", ""},
		{"pyproject", map[string]string{"pyproject.toml": "[project]\n"}, "python -m pytest", "pyproject.toml"},
		{"pytest.ini", map[string]string{"pytest.ini": "[pytest]\n"}, "python -m pytest", "pytest.ini"},
		{"tests folder alone is not python", map[string]string{"tests/a.txt": "x"}, "", ""},
		{"makefile with test target", map[string]string{"Makefile": "build:\n\tgo build\n\ntest:\n\tgo test\n"}, "make test", "Makefile"},
		{"makefile without test target", map[string]string{"Makefile": "build:\n\tgo build\n"}, "", ""},
		{"makefile test-ish target", map[string]string{"Makefile": "testdata:\n\techo\n"}, "", ""},
		{"nothing", map[string]string{"README.md": "hi"}, "", ""},
		{"go wins over makefile", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n\tgo test\n"}, "go test ./...", "go.mod"},
		{"npm without tests falls through to python", map[string]string{"package.json": `{}`, "pyproject.toml": ""}, "python -m pytest", "pyproject.toml"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range c.files {
				full := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			cmd, marker := Detect(root)

			if got := strings.Join(cmd, " "); got != c.wantCmd || marker != c.wantMarker {
				t.Errorf("Detect = %q from %q, want %q from %q", got, marker, c.wantCmd, c.wantMarker)
			}
		})
	}
}

// the repo runs its own tests with go test, so detection on it must say so
func TestDetect_ThisRepo(t *testing.T) {
	cmd, marker := Detect(filepath.Join("..", ".."))
	if strings.Join(cmd, " ") != "go test ./..." || marker != "go.mod" {
		t.Errorf("Detect(repo root) = %q from %q", cmd, marker)
	}
}
