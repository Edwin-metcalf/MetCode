package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTrimMiddle_AtLimitUnchanged(t *testing.T) {
	s := strings.Repeat("a", maxCommandOutput)
	if got := TrimMiddle(s, maxCommandOutput, commandOutputKeep); got != s {
		t.Fatal("text at the limit should pass through unchanged")
	}
}

func TestTrimMiddle_CommandLimitsFitTheBudget(t *testing.T) {
	// One byte over the limit is the worst case: both kept sides plus the
	// marker have to come back shorter than the cap, or the cut does not
	// protect the context window.
	s := strings.Repeat("a", maxCommandOutput+1)
	got := TrimMiddle(s, maxCommandOutput, commandOutputKeep)

	if len(got) > maxCommandOutput {
		t.Fatalf("trimmed output is %d bytes, the cap is %d", len(got), maxCommandOutput)
	}
	if !strings.HasPrefix(got, "a") || !strings.HasSuffix(got, "a") || !strings.Contains(got, "[truncated]") {
		t.Fatalf("head, tail, or marker missing: %q", got)
	}
}

func TestTrimMiddle_DoesNotSplitRunes(t *testing.T) {
	// The leading "a" shifts every "é" onto odd byte offsets, so the raw cut
	// at byte commandOutputKeep lands in the middle of a character.
	s := "a" + strings.Repeat("é", 3000)
	got := TrimMiddle(s, maxCommandOutput, commandOutputKeep)
	if !utf8.ValidString(got) {
		t.Fatal("result is not valid UTF-8: a character was split")
	}
	if !strings.HasPrefix(got, "a") {
		t.Fatal("head was dropped")
	}
}
