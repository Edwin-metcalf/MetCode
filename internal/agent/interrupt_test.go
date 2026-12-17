package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Edwin-metcalf/MetCode/internal/ollama"
)

// interruptingOllama answers the first `answered` requests with reply, then on
// the next request cancels the turn (what a Ctrl-C does) and hangs until the
// client gives up, so the cancel always lands mid-request.
func interruptingOllama(t *testing.T, cancel context.CancelFunc, answered int, reply ollama.ChatResponse) string {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n <= answered {
			json.NewEncoder(w).Encode(reply)
			return
		}
		// the server only notices the client hanging up once the body is read
		io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A cancel after the turn already ran a tool keeps the partial history and
// notes the interrupt, so the next turn knows the request was cut off.
func TestTurn_InterruptMidTurnKeepsHistoryAndNotes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := interruptingOllama(t, cancel, 1, toolReply("list_directory"))
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	var history []ollama.Message

	_, err := a.Turn(ctx, &history, "what files are here?")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ollama.ErrUnreachable) {
		t.Errorf("err = %v, an interrupt must not read as unreachable", err)
	}
	// user, assistant (tool call), tool result, interrupt note
	if len(history) != 4 {
		t.Fatalf("history has %d messages, want 4: %+v", len(history), history)
	}
	last := history[3]
	if last.Role != "system" || last.Content != interruptedNote {
		t.Errorf("last message = %+v, want the system interrupt note", last)
	}
}

// A cancel on the very first call means nothing happened: history goes back to
// exactly what it was, with no user message and no note.
func TestTurn_InterruptOnFirstCallLeavesHistoryUnchanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := interruptingOllama(t, cancel, 0, ollama.ChatResponse{})
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	history := []ollama.Message{{Role: "system", Content: "sys"}}

	_, err := a.Turn(ctx, &history, "hello")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(history) != 1 || history[0].Content != "sys" {
		t.Errorf("history = %+v, want only the system prompt", history)
	}
}

// A context that is already cancelled stops the turn before any tool runs,
// even if the model reply that asked for the tool came back.
func TestTurn_CancelledContextRunsNoTool(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	host := fakeOllama(t, toolReply("list_directory"))
	a := &Agent{Model: "test", Host: host, Root: t.TempDir(), Quiet: true}
	var history []ollama.Message

	if _, err := a.Turn(ctx, &history, "hi"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for _, m := range history {
		if m.Role == "tool" {
			t.Errorf("a tool ran after the cancel: %+v", history)
		}
	}
}
