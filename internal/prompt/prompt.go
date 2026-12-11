// Package prompt loads MetCode's system prompt, seeding ~/.metcode/system_prompt.md on first run.
package prompt

import (
	_ "embed"
	"os"
	"path/filepath"
)

//go:embed system_prompt.md
var defaultSystemPrompt string

// default returns the embedded system prompt withouttouching disk
// mainly for the bench harness
func Default() string { return defaultSystemPrompt }

func LoadOrCreateSystemPrompt(home string) (string, error) {
	path := filepath.Join(home, ".metcode", "system_prompt.md")
	content, err := os.ReadFile(path)

	if err == nil {
		return string(content), nil
	}

	if !os.IsNotExist(err) {
		return "", err
	}

	dir := filepath.Dir(path)
	err = os.MkdirAll(dir, 0o755)
	if err != nil {
		return "", err
	}

	err = os.WriteFile(path, []byte(defaultSystemPrompt), 0o644)
	if err != nil {
		return "", err
	}

	return defaultSystemPrompt, nil
}

// ralphPrompt is the worker prompt every Ralph iteration starts from. It is
// standalone (it restates the tool-call rules) and names no tools: the schema
// is the only source of truth for tool names, and TestRalphPrompt_NamesNoTools
// keeps it that way.
//
// Open bench question: rule 3 says "Make the fix", which lets one iteration
// edit several places. "Make one focused fix per attempt" (canonical Ralph)
// may suit 7-8B models better at the cost of more iterations on multi-bug
// tasks like four-bugs. Run it as a bench variant before switching.
//
//go:embed ralph_prompt.md
var ralphPrompt string

// RalphDefault returns the embedded worker prompt without touching disk. The
// bench always uses it, so a local override never skews a run.
func RalphDefault() string { return ralphPrompt }

// LoadRalphPrompt returns ~/.metcode/ralph_prompt.md when the user created
// one, and the embedded prompt otherwise. Unlike LoadOrCreateSystemPrompt it
// never writes the file: a seeded copy goes stale silently when the embedded
// prompt changes (a stale system_prompt.md kept naming build_plan after the
// schema renamed it). overridden tells the caller to say an override is in use.
func LoadRalphPrompt(home string) (text string, overridden bool, err error) {
	content, err := os.ReadFile(filepath.Join(home, ".metcode", "ralph_prompt.md"))
	if err == nil {
		return string(content), true, nil
	}
	if os.IsNotExist(err) {
		return ralphPrompt, false, nil
	}
	return "", false, err
}
