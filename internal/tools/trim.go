package tools

import "unicode/utf8"

// TrimMiddle keeps the first and last keep bytes of s once it is longer than
// max. The cut slides onto a rune boundary so a multibyte character is never
// split. run_command, run_tests, and history compaction share it and each
// pass their own limits. keep must leave room for both sides and the marker:
// 2*keep plus len("\n...[truncated]...\n") has to fit in max, or a value just
// over the limit would come back longer than what was cut.
func TrimMiddle(s string, max, keep int) string {
	if len(s) <= max {
		return s
	}

	head, tail := keep, len(s)-keep

	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + "\n...[truncated]...\n" + s[tail:]
}
