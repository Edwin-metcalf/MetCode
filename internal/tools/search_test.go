package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

func searchCall(args map[string]any) *ollama.ToolCall {
	return &ollama.ToolCall{
		Function: ollama.CalledFunction{Name: "search_files", Arguments: args},
	}
}

// writeFiles creates each file under root, making parent folders as needed.
// Keys use "/" and are converted for the current OS.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSearchFilesHelper(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"main.go":                  "package main\n\nfunc main() {\n\tHelper()\n}\n",
		"internal/tools/files.go":  "package tools\n\n// Helper does things\nfunc Helper() {}\n",
		"internal/tools/notes.txt": "nothing relevant here\r\nHELPER in caps\r\n",
	})

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			"whole project, sorted, indentation trimmed",
			map[string]any{"pattern": "Helper()"},
			"internal/tools/files.go:4: func Helper() {}\nmain.go:4: Helper()",
		},
		{
			"case sensitive by default",
			map[string]any{"pattern": "HELPER"},
			"internal/tools/notes.txt:2: HELPER in caps",
		},
		{
			"ignore_case as bool",
			map[string]any{"pattern": "helper in", "ignore_case": true},
			"internal/tools/notes.txt:2: HELPER in caps",
		},
		{
			"ignore_case as string",
			map[string]any{"pattern": "helper in", "ignore_case": "true"},
			"internal/tools/notes.txt:2: HELPER in caps",
		},
		{
			"folder path",
			map[string]any{"pattern": "package", "path": "internal"},
			"internal/tools/files.go:1: package tools",
		},
		{
			"single file path",
			map[string]any{"pattern": "Helper", "path": "internal/tools/files.go"},
			"internal/tools/files.go:3: // Helper does things\ninternal/tools/files.go:4: func Helper() {}",
		},
		{
			"literal, not regex",
			map[string]any{"pattern": "main("},
			"main.go:3: func main() {",
		},
		{
			"no matches is not an error",
			map[string]any{"pattern": "doesNotExist"},
			`no matches for "doesNotExist"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := searchFilesHelper(searchCall(tt.args), root)
			if result.Role != "tool" {
				t.Errorf("Role is not tool it is %v", result.Role)
			}
			if result.Content != tt.want {
				t.Errorf("expected %q, got %q", tt.want, result.Content)
			}
		})
	}
}

func TestSearchFilesHelper_Errors(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"main.go": "package main\n"})

	tests := []struct {
		name string
		args map[string]any
		want string // expected prefix, the rest of the message may change
	}{
		{"missing pattern", map[string]any{}, "error: no pattern provided"},
		{"nil args", nil, "error: no pattern provided"},
		{"empty pattern", map[string]any{"pattern": ""}, "error: pattern is empty"},
		{"pattern wrong type", map[string]any{"pattern": 5}, "error: pattern must be a string"},
		{"bad ignore_case string", map[string]any{"pattern": "x", "ignore_case": "maybe"}, "error: ignore_case must be true or false"},
		{"bad ignore_case type", map[string]any{"pattern": "x", "ignore_case": 1}, "error: ignore_case must be true or false"},
		{"missing path", map[string]any{"pattern": "x", "path": "nope"}, "error: nope does not exist"},
		{"path wrong type", map[string]any{"pattern": "x", "path": 3}, "error: path must be a string"},
		{"escaping path", map[string]any{"pattern": "x", "path": "../"}, "error"},
		{"absolute path", map[string]any{"pattern": "x", "path": "/etc"}, "error: /etc is an absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := searchFilesHelper(searchCall(tt.args), root)
			if !strings.HasPrefix(result.Content, tt.want) {
				t.Errorf("expected prefix %q, got %q", tt.want, result.Content)
			}
		})
	}
}

func TestSearchFilesHelper_SkipsNoise(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"keep.go":                 "needle\n",
		".git/config":             "needle\n",
		".env":                    "needle\n",
		"sub/.hidden/file.go":     "needle\n",
		"node_modules/pkg/i.js":   "needle\n",
		"web/node_modules/x/i.js": "needle\n",
		"big.txt":                 "needle\n" + strings.Repeat("a", maxSearchFileSize),
		"bin.dat":                 "needle\x00\n",
	})

	result := searchFilesHelper(searchCall(map[string]any{"pattern": "needle"}), root)

	want := "keep.go:1: needle"
	if result.Content != want {
		t.Errorf("expected %q, got %q", want, result.Content)
	}
}

func TestSearchFilesHelper_HiddenFileByName(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".env": "OLLAMA_HOST=x\n"})

	result := searchFilesHelper(searchCall(map[string]any{"pattern": "OLLAMA_HOST", "path": ".env"}), root)

	want := ".env:1: OLLAMA_HOST=x"
	if result.Content != want {
		t.Errorf("expected %q, got %q", want, result.Content)
	}
}

func TestSearchFilesHelper_SkipsSymlinks(t *testing.T) {
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"secret.txt": "needle\n"})
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"keep.go": "needle\n"})

	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlinks not supported here: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Skipf("symlinks not supported here: %v", err)
	}

	result := searchFilesHelper(searchCall(map[string]any{"pattern": "needle"}), root)

	want := "keep.go:1: needle"
	if result.Content != want {
		t.Errorf("expected %q, got %q", want, result.Content)
	}
}

func TestSearchFilesHelper_StopsAtCap(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	for i := 0; i < maxSearchMatches+10; i++ {
		fmt.Fprintf(&b, "needle %d\n", i)
	}
	writeFiles(t, root, map[string]string{"many.txt": b.String()})

	result := searchFilesHelper(searchCall(map[string]any{"pattern": "needle"}), root)

	lines := strings.Split(result.Content, "\n")
	if len(lines) != maxSearchMatches+1 {
		t.Fatalf("expected %d matches plus a note, got %d lines", maxSearchMatches, len(lines))
	}
	if !strings.HasPrefix(lines[len(lines)-1], "(stopped after") {
		t.Errorf("expected a stopped note last, got %q", lines[len(lines)-1])
	}
	if lines[maxSearchMatches-1] != fmt.Sprintf("many.txt:%d: needle %d", maxSearchMatches, maxSearchMatches-1) {
		t.Errorf("unexpected last match %q", lines[maxSearchMatches-1])
	}
}

func TestTrimSearchLine(t *testing.T) {
	long := strings.Repeat("é", maxSearchLineLen+5)
	got := trimSearchLine("\t" + long + "\r")
	want := strings.Repeat("é", maxSearchLineLen) + "..."
	if got != want {
		t.Errorf("expected %d runes plus ..., got %q", maxSearchLineLen, got)
	}
	if got := trimSearchLine("  short\r"); got != "short" {
		t.Errorf("expected %q, got %q", "short", got)
	}
}

func TestSearchFilesHelper_IgnoreCaseHint(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"a.txt": "Shipping fee\nfree SHIPPING\n",
		"b.txt": "shipping label\nShippinG again\n",
	})

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			"hint with the case-insensitive count",
			map[string]any{"pattern": "sHiPpInG"},
			`no matches for "sHiPpInG". 4 matches ignoring case; call search_files again with ignore_case true to see them.`,
		},
		{
			"no matches either way is unchanged",
			map[string]any{"pattern": "refund"},
			`no matches for "refund"`,
		},
		{
			"exact match is unchanged",
			map[string]any{"pattern": "shipping label"},
			"b.txt:1: shipping label",
		},
		{
			"ignore_case already on gives no hint",
			map[string]any{"pattern": "refund", "ignore_case": true},
			`no matches for "refund"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := searchFilesHelper(searchCall(tt.args), root).Content
			if got != tt.want {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestSearchFilesHelper_RegexHint(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.txt": "alpha\nx|y literal\n"})

	tests := []struct {
		name    string
		pattern string
		want    string
	}{
		{
			"pipe with no matches gets the hint",
			"alpha|beta",
			`no matches for "alpha|beta". The pattern is plain text, not a regex: "|" is searched for literally. Search for one word at a time instead.`,
		},
		{
			"pipe that really is in a file matches normally",
			"x|y",
			"a.txt:2: x|y literal",
		},
		{
			"no pipe, no matches is unchanged",
			"beta",
			`no matches for "beta"`,
		},
		{
			"pipe text in another casing gets the case hint, not the regex hint",
			"X|Y",
			`no matches for "X|Y". 1 matches ignoring case; call search_files again with ignore_case true to see them.`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := searchFilesHelper(searchCall(map[string]any{"pattern": tt.pattern}), root).Content
			if got != tt.want {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
			if strings.HasPrefix(got, "error") {
				t.Errorf("reply must not start with error: %q", got)
			}
		})
	}
}
