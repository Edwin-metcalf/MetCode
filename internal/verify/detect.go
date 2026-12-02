package verify

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// npmPlaceholder is the test script npm init writes. It always fails, so a
// project that still has it has no tests to run.
const npmPlaceholder = "no test specified"

// Detect picks a test command for the project in root from the files at its top
// level, and returns the file that decided it so the CLI can say why. It returns
// nil when nothing matches; the caller then leaves run_tests out entirely.
// Only root is checked, so a monorepo needs /verify to pick its command.
func Detect(root string) (command []string, marker string) {
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}

	switch {
	case exists("go.mod"):
		return []string{"go", "test", "./..."}, "go.mod"
	case exists("Cargo.toml"):
		return []string{"cargo", "test"}, "Cargo.toml"
	case hasNpmTestScript(filepath.Join(root, "package.json")):
		return []string{"npm", "test"}, "package.json"
	}

	// a tests/ folder alone is not a marker: a JS project without a test
	// script often has one too, and pytest would be the wrong guess there
	for _, name := range []string{"pyproject.toml", "pytest.ini", "setup.cfg", "tox.ini"} {
		if exists(name) {
			return []string{"python", "-m", "pytest"}, name
		}
	}

	if hasMakeTestTarget(filepath.Join(root, "Makefile")) {
		return []string{"make", "test"}, "Makefile"
	}
	return nil, ""
}

// hasNpmTestScript reports whether package.json defines a real test script.
func hasNpmTestScript(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return false
	}
	script := strings.TrimSpace(pkg.Scripts["test"])
	return script != "" && !strings.Contains(script, npmPlaceholder)
}

// hasMakeTestTarget reports whether the Makefile has a line starting "test:".
func hasMakeTestTarget(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "test:") {
			return true
		}
	}
	// a read error ends the scan early; treating it as "no target" is the safe answer
	return false
}
