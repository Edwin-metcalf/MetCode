package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

const (
	goodAdd = "package fixture\nfunc Add(a, b int) int { return a + b }\n"
	badAdd  = "package fixture\nfunc Add(a, b int) int { return a - b }\n"
	addFail = "--- FAIL: TestAdd (0.00s)\n    add_test.go:9: Add(2, 3) = -1; want 5\nFAIL"
)

var iterationRe = regexp.MustCompile(`iteration (\d+) of`)

// ralphServer is a fake ollama that answers from the request itself, so the
// script does not depend on how many calls verify and nudges add. reply gets
// the iteration number (from the harness note) and the last message.
type ralphServer struct {
	mu   sync.Mutex
	reqs []ollama.ChatRequest
}

func (s *ralphServer) start(t *testing.T, reply func(iter int, last ollama.Message) ollama.ChatResponse) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollama.ChatRequest
		json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		s.reqs = append(s.reqs, req)
		s.mu.Unlock()
		iter := 0
		if len(req.Messages) > 1 {
			if m := iterationRe.FindStringSubmatch(req.Messages[1].Content); m != nil {
				iter, _ = strconv.Atoi(m[1])
			}
		}
		json.NewEncoder(w).Encode(reply(iter, req.Messages[len(req.Messages)-1]))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// addTests passes exactly when add.go holds the fix, like a real go test would.
func addTests(root string) verify.Result {
	b, _ := os.ReadFile(filepath.Join(root, "add.go"))
	if string(b) == goodAdd {
		return verify.Result{Command: []string{"go", "test", "./..."}, Passed: true}
	}
	return verify.Result{Command: []string{"go", "test", "./..."}, Output: addFail}
}

func ralphAgent(t *testing.T, host string) *Agent {
	t.Helper()
	fakeApproval(t, true)
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	a.SetTestCommand([]string{"go", "test", "./..."}, true)
	return a
}

// after a tool result or a harness system message the model just wraps up
func wrapUp(last ollama.Message) (ollama.ChatResponse, bool) {
	if last.Role != "user" {
		return textReply("done"), true
	}
	return ollama.ChatResponse{}, false
}

func TestRalph_PassesOnSecondIteration(t *testing.T) {
	var s ralphServer
	host := s.start(t, func(iter int, last ollama.Message) ollama.ChatResponse {
		if r, ok := wrapUp(last); ok {
			return r
		}
		// two spellings of one file: Changed must list it once
		if iter == 1 {
			return editReply("./add.go", badAdd)
		}
		return editReply("add.go", goodAdd)
	})
	a := ralphAgent(t, host)
	var iters []RalphIteration

	res, err := a.Ralph(context.Background(), RalphConfig{
		Goal: "fix Add", SystemPrompt: "worker", RunTests: addTests,
		OnIteration: func(it RalphIteration) { iters = append(iters, it) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopPass || res.Iterations != 2 || len(res.Histories) != 2 {
		t.Fatalf("stop=%s iterations=%d histories=%d, want pass after 2", res.Stop, res.Iterations, len(res.Histories))
	}
	if !slices.Equal(res.Changed, []string{"add.go"}) {
		t.Errorf("Changed = %v, want [add.go] once", res.Changed)
	}
	if len(iters) != 2 || iters[0].TestsPassed || !iters[1].TestsPassed {
		t.Errorf("iteration reports = %+v", iters)
	}

	// every iteration starts fresh: worker prompt, then goal + note
	for i, h := range res.Histories {
		if h[0].Role != "system" || h[0].Content != "worker" || h[1].Role != "user" || !strings.HasPrefix(h[1].Content, "fix Add\n\n") {
			t.Errorf("history %d does not start with worker prompt + goal: %+v", i, h[:2])
		}
	}

	note := res.Histories[1][1].Content
	for _, want := range []string{
		"iteration 2 of 5",
		"Files changed so far: add.go",
		"Last iteration: edited add.go; tests still fail.",
		"First failure: add_test.go:9: Add(2, 3) = -1; want 5",
		"Test output:\n--- FAIL: TestAdd",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note is missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "go test") {
		t.Errorf("note names the test command:\n%s", note)
	}
	first := res.Histories[0][1].Content
	if strings.Contains(first, "Last iteration") || !strings.Contains(first, "Files changed so far: none yet") {
		t.Errorf("first note is wrong:\n%s", first)
	}
}

func TestRalph_StopsAtTheCap(t *testing.T) {
	var s ralphServer
	host := s.start(t, func(iter int, last ollama.Message) ollama.ChatResponse {
		if r, ok := wrapUp(last); ok {
			return r
		}
		return editReply("add.go", badAdd)
	})
	a := ralphAgent(t, host)

	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "fix Add", RunTests: addTests, MaxIterations: 3})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopCap || res.Iterations != 3 {
		t.Errorf("stop=%s iterations=%d, want cap at 3", res.Stop, res.Iterations)
	}
}

func TestRalph_StallsWithoutEdits(t *testing.T) {
	var s ralphServer
	host := s.start(t, func(int, ollama.Message) ollama.ChatResponse { return textReply("it is fixed") })
	a := ralphAgent(t, host)

	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "fix Add", RunTests: addTests})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopStall || res.Iterations != 3 {
		t.Errorf("stop=%s iterations=%d, want stall after 3", res.Stop, res.Iterations)
	}
	if note := res.Histories[1][1].Content; !strings.Contains(note, "Last iteration: made no edit; tests still fail.") {
		t.Errorf("note does not report the missing edit:\n%s", note)
	}
}

// Tests that pass before any work prove nothing: without an edit the loop must
// not report pass. One edit later, the pass counts.
func TestRalph_PreRunPassNeedsAnEdit(t *testing.T) {
	pass := func(string) verify.Result { return verify.Result{Passed: true} }

	var s ralphServer
	host := s.start(t, func(int, ollama.Message) ollama.ChatResponse { return textReply("nothing to do") })
	a := ralphAgent(t, host)
	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "add Sub", RunTests: pass})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop == StopPass || !res.PreRunPassed {
		t.Errorf("stop=%s preRunPassed=%v, want no pass without an edit", res.Stop, res.PreRunPassed)
	}
	if note := res.Histories[0][1].Content; !strings.Contains(note, "Tests currently pass; make the change the goal asks for.") {
		t.Errorf("first note does not say the tests already pass:\n%s", note)
	}

	var s2 ralphServer
	host2 := s2.start(t, func(iter int, last ollama.Message) ollama.ChatResponse {
		if r, ok := wrapUp(last); ok {
			return r
		}
		return editReply("sub.go", "package fixture\n")
	})
	a2 := ralphAgent(t, host2)
	res2, err := a2.Ralph(context.Background(), RalphConfig{Goal: "add Sub", RunTests: pass})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Stop != StopPass || res2.Iterations != 1 {
		t.Errorf("stop=%s iterations=%d, want pass after the first edit", res2.Stop, res2.Iterations)
	}
}

func TestRalph_ToolLimitIsAFailedIterationNotAnAbort(t *testing.T) {
	var s ralphServer
	host := s.start(t, func(iter int, last ollama.Message) ollama.ChatResponse {
		if iter == 1 {
			return toolReply("list_directory") // forever, until ErrMaxRounds
		}
		if r, ok := wrapUp(last); ok {
			return r
		}
		return editReply("add.go", goodAdd)
	})
	a := ralphAgent(t, host)

	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "fix Add", RunTests: addTests})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopPass || res.Iterations != 2 {
		t.Errorf("stop=%s iterations=%d, want pass on iteration 2", res.Stop, res.Iterations)
	}
	if note := res.Histories[1][1].Content; !strings.Contains(note, "made no edit, then hit the tool-call limit; tests still fail.") {
		t.Errorf("note does not report the tool limit:\n%s", note)
	}
}

func TestRalph_UnreachableAborts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	host := srv.URL
	srv.Close()
	a := ralphAgent(t, host)

	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "fix Add", RunTests: addTests})
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
	if res.Stop != StopError || res.Iterations != 1 {
		t.Errorf("stop=%s iterations=%d, want error after 1", res.Stop, res.Iterations)
	}
}

func TestRalph_CancelStopsWithAResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollama.ChatRequest
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &req)
		if strings.Contains(req.Messages[1].Content, "iteration 2 of") {
			cancel()
			<-r.Context().Done()
			return
		}
		json.NewEncoder(w).Encode(textReply("no change"))
	}))
	t.Cleanup(srv.Close)
	a := ralphAgent(t, srv.URL)

	res, err := a.Ralph(ctx, RalphConfig{Goal: "fix Add", RunTests: addTests})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if res.Stop != StopStopped || res.Iterations != 2 || len(res.Histories) != 2 {
		t.Errorf("stop=%s iterations=%d histories=%d, want stopped in iteration 2 with both kept", res.Stop, res.Iterations, len(res.Histories))
	}
}

func TestRalph_NeedsATestCommand(t *testing.T) {
	a := &Agent{Model: "test", Root: t.TempDir(), Quiet: true}
	if _, err := a.Ralph(context.Background(), RalphConfig{Goal: "x"}); !errors.Is(err, ErrNoTestCommand) {
		t.Errorf("err = %v, want ErrNoTestCommand", err)
	}
	a.SetTestCommand([]string{"go", "test"}, false)
	a.testsDeclined = true
	if _, err := a.Ralph(context.Background(), RalphConfig{Goal: "x"}); !errors.Is(err, ErrNoTestCommand) {
		t.Errorf("declined tests: err = %v, want ErrNoTestCommand", err)
	}
}

func TestRalph_TestsThatCannotStartAbort(t *testing.T) {
	a := ralphAgent(t, "http://unused")
	broken := func(string) verify.Result { return verify.Result{Err: errors.New("exec: not found")} }
	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "x", RunTests: broken})
	if err == nil || res.Stop != StopError || res.Iterations != 0 {
		t.Errorf("err=%v stop=%s iterations=%d, want an abort before iteration 1", err, res.Stop, res.Iterations)
	}
}

// The loop borrows agent settings and gives them back; inside, the plan tools
// are gone and each iteration gets the next seed.
func TestRalph_RestoresAgentAndVariesSeeds(t *testing.T) {
	var s ralphServer
	host := s.start(t, func(int, ollama.Message) ollama.ChatResponse { return textReply("no change") })
	a := ralphAgent(t, host)
	a.Seed = 40
	statsCalls := 0
	a.Stats = func(TurnStats) { statsCalls++ }

	res, err := a.Ralph(context.Background(), RalphConfig{Goal: "x", RunTests: addTests, MaxIterations: 2, StallLimit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Iterations != 2 {
		t.Fatalf("iterations = %d, want 2", res.Iterations)
	}

	if a.Verify != nil || a.ExpectEdit || a.Seed != 40 || a.noPlanTools {
		t.Errorf("agent not restored: verify=%v expectEdit=%v seed=%d noPlanTools=%v", a.Verify != nil, a.ExpectEdit, a.Seed, a.noPlanTools)
	}
	if statsCalls != 2 {
		t.Errorf("the caller's Stats hook ran %d times, want once per iteration", statsCalls)
	}

	seeds := map[int]bool{}
	for _, req := range s.reqs {
		seeds[req.Options.Seed] = true
		for _, tool := range req.Tools {
			if tool.Function.Name == "create_plan" || tool.Function.Name == "update_plan" {
				t.Errorf("plan tool %s was offered inside ralph", tool.Function.Name)
			}
		}
	}
	if !seeds[40] || !seeds[41] || len(seeds) != 2 {
		t.Errorf("seeds used = %v, want 40 then 41", seeds)
	}

	hasPlan := false
	for _, tool := range a.requestTools() {
		hasPlan = hasPlan || tool.Function.Name == "create_plan"
	}
	if !hasPlan {
		t.Error("plan tools still missing after ralph returned")
	}
}

func TestRalphNote_StaysUnderTheCap(t *testing.T) {
	long := strings.Repeat("--- FAIL: TestX\n    x_test.go:1: boom\n", 500)
	changed := []string{}
	for i := range 80 {
		changed = append(changed, "pkg/file"+strconv.Itoa(i)+".go")
	}
	note := ralphNote(4, 5, changed, "edited a.go; tests still fail.", verify.Result{Output: long})
	if len(note) > ralphNoteMax {
		t.Errorf("note is %d chars, want at most %d", len(note), ralphNoteMax)
	}
	if !strings.Contains(note, "First failure: x_test.go:1: boom") {
		t.Errorf("note lost the first failure:\n%s", note)
	}
}
