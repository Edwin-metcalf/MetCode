package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/conversation"
	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/plan"
	"github.com/Edwin-metcalf/MetCode/internal/tools"
)

// Both test commands are portable and need no compile: go version always
// passes, an unknown go subcommand always fails.
var (
	passingTests = []string{"go", "version"}
	failingTests = []string{"go", "no-such-subcommand"}
)

func callReply(name string, args map[string]any) ollama.ChatResponse {
	return ollama.ChatResponse{Message: ollama.Message{Role: "assistant",
		ToolCalls: []ollama.ToolCall{{Function: ollama.CalledFunction{Name: name, Arguments: args}}}}}
}

func textMsg(s string) ollama.ChatResponse {
	return ollama.ChatResponse{Message: ollama.Message{Role: "assistant", Content: s}}
}

// scriptedOllama answers from the last message in each request.
func scriptedOllama(t *testing.T, reply func(last ollama.Message) ollama.ChatResponse) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollama.ChatRequest
		json.NewDecoder(r.Body).Decode(&req)
		json.NewEncoder(w).Encode(reply(req.Messages[len(req.Messages)-1]))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// ralphTestEnv points transcripts and the prompt override at temp dirs and
// keeps every approval hook as it was found.
func ralphTestEnv(t *testing.T) (transcripts string) {
	t.Helper()
	transcripts = t.TempDir()
	home := t.TempDir()
	oldDir, oldHome := ralphDir, ralphHome
	ralphDir = func() (string, error) { return transcripts, nil }
	ralphHome = func() (string, error) { return home, nil }
	oldApprove, oldCmd, oldBlock := tools.Approve, tools.ApproveCommand, tools.BlockCommand
	t.Cleanup(func() {
		ralphDir, ralphHome = oldDir, oldHome
		tools.Approve, tools.ApproveCommand, tools.BlockCommand = oldApprove, oldCmd, oldBlock
	})
	return transcripts
}

func TestParseRalphArgs(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "GOAL.md"), []byte("  fix the scores tests\n"), 0o644)
	os.WriteFile(filepath.Join(root, "EMPTY.md"), []byte("\n"), 0o644)

	cases := []struct {
		in      string
		max     int
		mode    ralphMode
		goal    string
		wantErr string
	}{
		{"fix the  scores", 0, modeStart, "fix the  scores", ""},
		{"-n 3 fix it", 3, modeStart, "fix it", ""},
		{"--mode auto fix it", 0, modeAuto, "fix it", ""},
		{"-n 8 --mode confirm fix it", 8, modeConfirm, "fix it", ""},
		{"@GOAL.md", 0, modeStart, "fix the scores tests", ""},
		{"@GOAL.md and more", 0, modeStart, "@GOAL.md and more", ""}, // not a lone @file: plain text
		{"-n 0 fix", 0, "", "", "-n needs"},
		{"-n x fix", 0, "", "", "-n needs"},
		{"--mode yolo fix", 0, "", "", "unknown mode"},
		{"--fast fix", 0, "", "", "unknown flag"},
		{"-n 3", 0, "", "", "no goal"},
		{"", 0, "", "", "no goal"},
		{"@../outside.md", 0, "", "", "inside the project"},
		{"@missing.md", 0, "", "", "cannot read"},
		{"@EMPTY.md", 0, "", "", "is empty"},
	}
	for _, c := range cases {
		got, err := parseRalphArgs(c.in, modeStart, root)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("parseRalphArgs(%q) err = %v, want %q", c.in, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseRalphArgs(%q) err = %v", c.in, err)
			continue
		}
		if got.max != c.max || got.mode != c.mode || got.goal != c.goal {
			t.Errorf("parseRalphArgs(%q) = %+v, want max=%d mode=%s goal=%q", c.in, got, c.max, c.mode, c.goal)
		}
	}
}

func TestHandleRalph_ModeIsASessionSetting(t *testing.T) {
	c := newTestCLI("", "")
	var history []ollama.Message
	out := captureStdout(t, func() { c.handleCommand("/ralph mode", &history) })
	if !strings.Contains(out, "start:") {
		t.Errorf("default mode not shown as start: %q", out)
	}
	captureStdout(t, func() { c.handleCommand("/ralph mode auto", &history) })
	if c.RalphMode != modeAuto {
		t.Errorf("RalphMode = %q, want auto", c.RalphMode)
	}
	out = captureStdout(t, func() { c.handleCommand("/ralph mode yolo", &history) })
	if c.RalphMode != modeAuto || !strings.Contains(out, "unknown mode") {
		t.Errorf("a bad mode changed the setting or was not reported: %q", out)
	}
	if len(history) != 0 {
		t.Errorf("mode commands touched history: %+v", history)
	}
}

// approveRecorder stands in for the user: it records every question asked.
func approveRecorder(t *testing.T, answer bool) *[]string {
	t.Helper()
	asked := []string{}
	tools.Approve = func(kind string) bool { asked = append(asked, kind); return answer }
	return &asked
}

func TestInstallRalphHooks(t *testing.T) {
	ralphTestEnv(t)
	root := t.TempDir()
	safe := []string{"ls"}
	caught := []string{"rm", "a.go"}

	t.Run("auto refuses caught commands and asks nothing", func(t *testing.T) {
		asked := approveRecorder(t, false)
		restore := installRalphHooks(modeAuto, root, passingTests)
		if reason := tools.BlockCommand(root, caught); !strings.Contains(reason, "not on the allowlist") {
			t.Errorf("caught command not blocked: %q", reason)
		}
		if reason := tools.BlockCommand(root, safe); reason != "" {
			t.Errorf("safe command blocked: %q", reason)
		}
		if !tools.Approve("edit") || !tools.ApproveCommand(root, safe) {
			t.Error("auto mode did not approve an edit or a safe command")
		}
		if len(*asked) != 0 {
			t.Errorf("auto mode asked the user %v", *asked)
		}
		restore()
		if tools.BlockCommand != nil {
			t.Error("BlockCommand not restored")
		}
	})

	t.Run("start runs safe commands, asks for caught ones", func(t *testing.T) {
		asked := approveRecorder(t, true)
		restore := installRalphHooks(modeStart, root, passingTests)
		var ok1, ok2, ok3 bool
		captureStdout(t, func() {
			ok1 = tools.Approve("edit")
			ok2 = tools.ApproveCommand(root, safe)
			ok3 = tools.ApproveCommand(root, caught)
		})
		if !ok1 || !ok2 || !ok3 {
			t.Errorf("edit=%v safe=%v caught(user yes)=%v, want all true", ok1, ok2, ok3)
		}
		if len(*asked) != 1 || (*asked)[0] != "command" {
			t.Errorf("asked %v, want exactly one command question (the caught one)", *asked)
		}
		restore()
		tools.Approve("edit")
		if len(*asked) != 2 {
			t.Error("Approve not restored: an edit after the run did not ask")
		}
	})

	t.Run("confirm asks for everything and warns on caught ones", func(t *testing.T) {
		asked := approveRecorder(t, true)
		restore := installRalphHooks(modeConfirm, root, passingTests)
		defer restore()
		out := captureStdout(t, func() {
			tools.Approve("edit")
			tools.ApproveCommand(root, safe)
			tools.ApproveCommand(root, caught)
		})
		if len(*asked) != 3 {
			t.Errorf("asked %v, want every edit and command asked", *asked)
		}
		if !strings.Contains(out, "[ralph] warning: rm is not on the allowlist") {
			t.Errorf("no warning for the caught command: %q", out)
		}
	})
}

// run_command under auto mode answers with an error the failure guard counts.
func TestRalphAuto_RunCommandBlockedReply(t *testing.T) {
	ralphTestEnv(t)
	root := t.TempDir()
	restore := installRalphHooks(modeAuto, root, passingTests)
	defer restore()
	oldQuiet := tools.Quiet
	tools.Quiet = true
	defer func() { tools.Quiet = oldQuiet }()

	var p []plan.Item
	got := tools.Handle(callReply("run_command", map[string]any{"command": "rm", "arguments": []any{"a.go"}}).Message.ToolCalls[0], root, &p)
	if !strings.HasPrefix(got.Content, "error: command blocked: rm is not on the allowlist") {
		t.Errorf("reply = %q", got.Content)
	}
}

func TestRunRalph_AutoNeedsApprovedTests(t *testing.T) {
	ralphTestEnv(t)
	c := newTestCLI("", "")
	c.Agent.Root = t.TempDir()
	c.Agent.SetTestCommand(passingTests, false) // detected, never approved
	var history []ollama.Message

	out := captureStdout(t, func() { c.handleCommand("/ralph --mode auto fix it", &history) })
	if !strings.Contains(out, "auto mode only runs a test command you set or already approved") || len(history) != 0 {
		t.Errorf("auto started without approved tests: out=%q history=%d", out, len(history))
	}
}

func TestRunRalph_NeedsATestCommand(t *testing.T) {
	ralphTestEnv(t)
	c := newTestCLI("", "")
	c.Agent.Root = t.TempDir()
	var history []ollama.Message
	out := captureStdout(t, func() { c.handleCommand("/ralph fix it", &history) })
	if !strings.Contains(out, "needs a test command") || len(history) != 0 {
		t.Errorf("out=%q history=%d", out, len(history))
	}
}

func TestRunRalph_DecliningTheGateChangesNothing(t *testing.T) {
	transcripts := ralphTestEnv(t)
	c := newTestCLI("", "n\n")
	c.Agent.Root = t.TempDir()
	c.Agent.SetTestCommand(passingTests, false)
	c.TestsFrom = "go.mod"
	var history []ollama.Message

	out := captureStdout(t, func() { c.handleCommand("/ralph fix it", &history) })
	for _, want := range []string{"Ralph loop", "tests: go version (from go.mod)", "mode:  start:", "not a git repository", "not a sandbox", "Start? (y/n)", "ralph canceled"} {
		if !strings.Contains(out, want) {
			t.Errorf("gate output missing %q:\n%s", want, out)
		}
	}
	if len(history) != 0 || c.Agent.TestsApproved() {
		t.Errorf("declined gate changed state: history=%d approved=%v", len(history), c.Agent.TestsApproved())
	}
	if entries, _ := os.ReadDir(transcripts); len(entries) != 0 {
		t.Errorf("declined gate wrote a transcript: %v", entries)
	}
}

// A whole run in start mode: gate yes, tests already pass, one edit, pass.
func TestRunRalph_StartModeRunToPass(t *testing.T) {
	transcripts := ralphTestEnv(t)
	asked := approveRecorder(t, false) // a question would be a failure: nothing should ask
	host := scriptedOllama(t, func(last ollama.Message) ollama.ChatResponse {
		if last.Role == "user" {
			return callReply("edit_file", map[string]any{"path": "sub.go", "content": "package x\n"})
		}
		return textMsg("added sub.go")
	})
	c := newTestCLI(host, "y\n")
	c.Agent.Root = t.TempDir()
	c.Agent.Quiet = true
	c.Agent.SetTestCommand(passingTests, false)
	history := []ollama.Message{c.SystemPrompt}

	out := captureStdout(t, func() { c.handleCommand("/ralph add a sub file", &history) })

	if len(*asked) != 0 {
		t.Errorf("start mode asked %v after the gate", *asked)
	}
	if _, err := os.Stat(filepath.Join(c.Agent.Root, "sub.go")); err != nil {
		t.Errorf("the edit did not land: %v", err)
	}
	summary := "Ralph: 1/5 iterations, tests pass. Changed: sub.go."
	for _, want := range []string{"[ralph] tests already pass before any change: a pass will only count after an edit", "[ralph] iteration 1/5 · changed so far: none", "[ralph] iteration 1/5: edited sub.go; tests pass.", summary, "transcript:"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "apply this edit? (y/n)") {
		t.Errorf("an auto-approved edit printed a y/n question:\n%s", out)
	}

	if len(history) != 3 || history[1].Content != "/ralph add a sub file" || history[2].Role != "assistant" || history[2].Content != summary {
		t.Errorf("history = %+v, want system + the /ralph pair", history)
	}

	entries, _ := os.ReadDir(transcripts)
	if len(entries) != 1 {
		t.Fatalf("transcripts = %v, want one file", entries)
	}
	msgs, err := conversation.Load(transcripts, entries[0].Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msgs[0].Content, "Ralph run\ngoal: add a sub file") || msgs[1].Content != "=== iteration 1 ===" {
		t.Errorf("transcript does not start with header + marker: %+v", msgs[:2])
	}
	if tools.BlockCommand != nil {
		t.Error("hooks not restored after the run")
	}
}

// auto mode: a caught command is refused with an error, the model moves on,
// and failing tests stop the run at the cap.
func TestRunRalph_AutoModeBlocksAndCaps(t *testing.T) {
	ralphTestEnv(t)
	asked := approveRecorder(t, false)
	host := scriptedOllama(t, func(last ollama.Message) ollama.ChatResponse {
		switch {
		case last.Role == "user":
			return callReply("run_command", map[string]any{"command": "rm", "arguments": []any{"a.go"}})
		case strings.HasPrefix(last.Content, "error: command blocked"):
			return callReply("edit_file", map[string]any{"path": "a.go", "content": "package x\n"})
		}
		return textMsg("done")
	})
	c := newTestCLI(host, "")
	c.Agent.Root = t.TempDir()
	c.Agent.Quiet = true
	c.Agent.SetTestCommand(failingTests, true)
	var history []ollama.Message

	out := captureStdout(t, func() { c.handleCommand("/ralph -n 2 --mode auto fix a", &history) })

	if len(*asked) != 0 {
		t.Errorf("auto mode asked %v", *asked)
	}
	if strings.Contains(out, "Start? (y/n)") {
		t.Error("auto mode showed the launch gate question")
	}
	if !strings.Contains(out, "[ralph] tests fail before the first iteration") {
		t.Errorf("no pre-run line for failing tests:\n%s", out)
	}
	if !strings.Contains(out, "Ralph: 2/2 iterations, stopped at the iteration cap with tests still failing. Changed: a.go.") {
		t.Errorf("summary missing:\n%s", out)
	}
}

func TestDebugf_OnlyWithMetcodeDebug(t *testing.T) {
	t.Setenv("METCODE_DEBUG", "")
	if out := captureStdout(t, func() { debugf("x=%d", 1) }); out != "" {
		t.Errorf("debugf printed without METCODE_DEBUG: %q", out)
	}
	t.Setenv("METCODE_DEBUG", "1")
	if out := captureStdout(t, func() { debugf("x=%d", 1) }); out != "[ralph-debug] x=1\n" {
		t.Errorf("debugf = %q, want one [ralph-debug] line", out)
	}
}
