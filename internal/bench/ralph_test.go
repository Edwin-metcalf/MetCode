package bench

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/prompt"
)

// A Ralph run: iteration 1 makes no edit (and gets its nudge), iteration 2
// fixes Add. The row records the loop, sums the cost, and keeps every
// iteration in the transcript.
func TestRun_RalphRecordsTheLoop(t *testing.T) {
	task, _ := newAddWorkspace(t)
	srv := newFakeOllama(t,
		textReply("Looks fine to me."),  // iteration 1
		textReply("Still fine."),        // iteration 1, after the nudge
		toolReply(toolEdit, fixAddArgs), // iteration 2
		textReply("Fixed Add."),
	)

	res, err := Run(task, Config{Model: "fake-model", Host: srv.URL, GitCommit: "abc123", RalphMax: 3})
	if err != nil {
		t.Fatal(err)
	}

	if !res.Passed || res.RalphMax != 3 || res.IterationsUsed != 2 || res.StopReason != "pass" || res.Ended != "ok" {
		t.Errorf("passed=%v ralph_max=%d iterations=%d stop=%q ended=%q, want a pass on iteration 2 of 3",
			res.Passed, res.RalphMax, res.IterationsUsed, res.StopReason, res.Ended)
	}
	// every reply in the fake reports 10 prompt tokens: 4 calls across both iterations
	if res.PromptTokens != 40 {
		t.Errorf("PromptTokens = %d, want 40 summed over the loop", res.PromptTokens)
	}
	if res.ToolCalls[toolEdit] != 1 {
		t.Errorf("tool calls = %v, want the one edit counted from the whole transcript", res.ToolCalls)
	}
	if res.FinalReply != "Fixed Add." {
		t.Errorf("FinalReply = %q, want the last iteration's answer", res.FinalReply)
	}

	var markers []string
	for _, m := range res.Transcript {
		if strings.HasPrefix(m.Content, "=== iteration") {
			markers = append(markers, m.Content)
		}
		if m.Role == "system" && m.Content == prompt.RalphDefault() {
			t.Error("the worker prompt leaked into the transcript")
		}
	}
	if !slices.Equal(markers, []string{"=== iteration 1 ===", "=== iteration 2 ==="}) {
		t.Errorf("iteration markers = %v", markers)
	}

	sum := sha256.Sum256([]byte(prompt.RalphDefault()))
	if res.PromptHash != hex.EncodeToString(sum[:]) {
		t.Error("prompt_hash is not the worker prompt's hash")
	}
}

// -ralph-prompt: the file's text is the worker prompt, and the hash says so.
func TestRun_RalphUsesTheGivenPrompt(t *testing.T) {
	task, _ := newAddWorkspace(t)
	srv := newFakeOllama(t, toolReply(toolEdit, fixAddArgs), textReply("Fixed Add."))

	res, err := Run(task, Config{Model: "fake-model", Host: srv.URL, RalphMax: 2, RalphPrompt: "one focused fix per attempt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(srv.bodies[0], "one focused fix per attempt") {
		t.Error("the given worker prompt was not sent")
	}
	sum := sha256.Sum256([]byte("one focused fix per attempt"))
	if res.PromptHash != hex.EncodeToString(sum[:]) {
		t.Error("prompt_hash does not match the given worker prompt")
	}
}

func TestRun_RalphRefusesANoToolsTask(t *testing.T) {
	if _, err := Run(Task{Name: "greeting", NoTools: true, Prompt: "hi"}, Config{RalphMax: 3}); err == nil {
		t.Error("a task without tests ran under ralph")
	}
}

func TestSkipNoTools(t *testing.T) {
	kept, skipped := SkipNoTools([]Task{{Name: "add-bug"}, {Name: "greeting", NoTools: true}, {Name: "two-bugs"}})
	if len(kept) != 2 || kept[0].Name != "add-bug" || kept[1].Name != "two-bugs" {
		t.Errorf("kept = %+v", kept)
	}
	if !slices.Equal(skipped, []string{"greeting"}) {
		t.Errorf("skipped = %v", skipped)
	}
}

// Ralph and single-turn rows of the same model and task are separate groups,
// single-turn first, and the table shows the loop columns only for Ralph.
func TestReport_RalphRowsGroupApart(t *testing.T) {
	ralph := func(iters int, stop string) func(*Result) {
		return func(r *Result) { r.RalphMax, r.IterationsUsed, r.StopReason, r.PromptHash = 5, iters, stop, "worker" }
	}
	groups := GroupResults([]Result{
		mkResult("m", "t", ralph(2, "pass")),
		mkResult("m", "t"),
		mkResult("m", "t", ralph(5, "cap")),
		mkResult("m", "t", ralph(3, "stall")),
	})
	if len(groups) != 2 || groups[0].RalphMax != 0 || groups[1].RalphMax != 5 {
		t.Fatalf("groups = %+v, want single-turn then ralph 5", groups)
	}
	if w := groups[1].Warnings(); len(w) != 0 {
		t.Errorf("a ralph group warned about itself: %v", w)
	}

	rows := parseTable(t, FormatMarkdown(groups))
	if rows[0]["Ralph"] != "-" || rows[0]["Iter median (pass/cap/stall/err)"] != "-" {
		t.Errorf("single-turn row = %v", rows[0])
	}
	if rows[1]["Ralph"] != "5" || rows[1]["Iter median (pass/cap/stall/err)"] != "3 (1/1/1/0)" || rows[1]["N"] != "3" {
		t.Errorf("ralph row = %v", rows[1])
	}
}

func TestReport_RalphGroupWarningsNameTheCap(t *testing.T) {
	g := Group{Model: "m", Task: "t", RalphMax: 5, Rows: []Result{
		mkResult("m", "t", func(r *Result) { r.RalphMax = 5 }),
		mkResult("m", "t", func(r *Result) { r.RalphMax, r.PromptHash = 5, "other" }),
	}}
	w := g.Warnings()
	if len(w) != 1 || !strings.HasPrefix(w[0], "m / t / ralph 5: mixed prompt_hash") {
		t.Errorf("warnings = %v", w)
	}
}

// A results file from before Ralph has no ralph_max: it loads as single-turn.
func TestLoadResults_OldRowsAreSingleTurn(t *testing.T) {
	rows, err := LoadResults(strings.NewReader(`{"task":"t","model":"m","passed":true,"ended":"ok"}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].RalphMax != 0 || rows[0].StopReason != "" {
		t.Errorf("old row = %+v, want single-turn", rows[0])
	}
}
