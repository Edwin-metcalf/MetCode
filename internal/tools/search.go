package tools

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

const (
	// NumCTX is 8192, so one broad search must not be able to fill the context.
	maxSearchMatches = 50
	// bigger files are almost always generated or data, not code worth searching
	maxSearchFileSize = 1 << 20
	// long lines (minified js, embedded data) get cut so one match stays one line
	maxSearchLineLen = 200
	// same idea as git: a NUL byte near the start means binary
	binarySniffLen = 8000
)

// skipSearchDirs are folders that are never worth searching. Hidden folders
// (.git, .idea, ...) are skipped separately by their leading dot.
var skipSearchDirs = map[string]bool{
	"node_modules": true,
}

// searchFilesHelper finds lines containing pattern as plain text. The match is
// literal on purpose: small models write things like "func main(" that break as
// a regex. Results are "path:line: text" with paths relative to root, so the
// model can pass them straight to read_file.
func searchFilesHelper(call *ollama.ToolCall, root string) ollama.Message {
	pattern, state := stringArg(call.Function.Arguments, "pattern")
	switch state {
	case argMissing:
		return ollama.Message{Role: "tool", Content: "error: no pattern provided. Put the exact text to search for in pattern"}
	case argWrongType:
		return ollama.Message{Role: "tool", Content: "error: pattern must be a string, for example 'func main'"}
	}
	if pattern == "" {
		return ollama.Message{Role: "tool", Content: "error: pattern is empty. Put the exact text to search for in pattern"}
	}

	// small models sometimes send "true" as a string, so accept that too
	ignoreCase := false
	switch v := call.Function.Arguments["ignore_case"].(type) {
	case nil:
	case bool:
		ignoreCase = v
	case string:
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return ollama.Message{Role: "tool", Content: "error: ignore_case must be true or false"}
		}
		ignoreCase = parsed
	default:
		return ollama.Message{Role: "tool", Content: "error: ignore_case must be true or false"}
	}

	target, failure := resolveOptionalPath(call, root)
	if failure != nil {
		return *failure
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ollama.Message{Role: "tool", Content: fmt.Sprintf("error: resolving workspace root: %v", err)}
	}

	needle := pattern
	if ignoreCase {
		needle = strings.ToLower(pattern)
	}

	matches, truncated, walkErr := walkSearch(target.abs, absRoot, needle, ignoreCase)
	if walkErr != nil {
		return ollama.Message{Role: "tool", Content: fmt.Sprintf("error: searching: %v", walkErr)}
	}

	if len(matches) == 0 {
		// not an error: finding nothing is a real answer, and it must not count
		// toward the runaway-loop guard in agent.Turn
		reply := fmt.Sprintf("no matches for %q", pattern)
		if !ignoreCase {
			// a case-sensitive miss may only be a casing slip: count the case
			// insensitive matches and let the model ask for them
			folded, foldedTruncated, err := walkSearch(target.abs, absRoot, strings.ToLower(pattern), true)
			if err == nil && len(folded) > 0 {
				count := strconv.Itoa(len(folded))
				if foldedTruncated {
					count += "+"
				}
				reply += fmt.Sprintf(". %s matches ignoring case; call search_files again with ignore_case true to see them.", count)
				// the text exists in another casing, so a "|" in it was not the
				// problem and the regex hint below would mislead
				return ollama.Message{Role: "tool", Content: reply}
			}
		}
		if strings.Contains(pattern, "|") {
			// small models often send regex alternation, which is searched for literally
			reply += `. The pattern is plain text, not a regex: "|" is searched for literally. Search for one word at a time instead.`
		}
		return ollama.Message{Role: "tool", Content: reply}
	}
	if truncated {
		matches = append(matches, fmt.Sprintf("(stopped after %d matches; use a more specific pattern or a path)", maxSearchMatches))
	}
	return ollama.Message{Role: "tool", Content: strings.Join(matches, "\n")}
}

// walkSearch runs one search under start and returns the matching lines. The
// second result is true when the walk stopped at maxSearchMatches.
func walkSearch(start string, absRoot string, needle string, ignoreCase bool) ([]string, bool, error) {
	var matches []string
	truncated := false
	walkErr := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// an unreadable file or folder should not sink the whole search
			return nil
		}
		// never skip the starting point itself, the model asked for it by name
		isStart := p == start
		if d.IsDir() {
			if !isStart && (strings.HasPrefix(d.Name(), ".") || skipSearchDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		// hidden files like .env can hold secrets, only search them when asked for directly
		if !isStart && strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		// only regular files: a symlinked file would be opened through the link
		// and could read something outside the workspace root
		if !d.Type().IsRegular() {
			return nil
		}

		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		if searchFile(p, filepath.ToSlash(rel), needle, ignoreCase, &matches) {
			truncated = true
			return filepath.SkipAll
		}
		return nil
	})
	return matches, truncated, walkErr
}

// searchFile appends every matching line of the file at path to matches, shown
// under display. It returns true once matches hits maxSearchMatches so the walk
// can stop. Files that are too big or look binary are skipped silently.
func searchFile(path string, display string, needle string, ignoreCase bool, matches *[]string) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxSearchFileSize {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if bytes.IndexByte(data[:min(len(data), binarySniffLen)], 0) >= 0 {
		return false
	}

	for i, line := range strings.Split(string(data), "\n") {
		haystack := line
		if ignoreCase {
			haystack = strings.ToLower(line)
		}
		if !strings.Contains(haystack, needle) {
			continue
		}
		*matches = append(*matches, fmt.Sprintf("%s:%d: %s", display, i+1, trimSearchLine(line)))
		if len(*matches) >= maxSearchMatches {
			return true
		}
	}
	return false
}

// trimSearchLine strips indentation and a windows \r, and cuts long lines on a
// rune boundary so the output stays valid UTF-8.
func trimSearchLine(line string) string {
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= maxSearchLineLen {
		return line
	}
	return string([]rune(line)[:maxSearchLineLen]) + "..."
}
