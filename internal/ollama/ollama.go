// ollama package this holds all the stuff that deals with the ollama server
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// requestTimeout bounds a single call to ollama. http.DefaultClient has no
// timeout, so without this a hung server stalls a bench run forever. It has to
// clear a cold model load plus a full generation, so it is generous.
const requestTimeout = 2 * time.Minute

var (
	// Client is used for every chat call to ollama. It is a var so a test can
	// swap in a short timeout.
	Client = &http.Client{Timeout: requestTimeout}

	// ErrUnreachable means the request never got an answer: refused, no route,
	// or DNS failure. It is a harness problem, not model behavior.
	ErrUnreachable = errors.New("ollama is unreachable")

	// ErrTimeout means the server accepted the request but did not finish in
	// time.
	ErrTimeout = errors.New("ollama request timed out")
)

type Message struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"tool_calls"`
}

type ToolCall struct {
	Function CalledFunction `json:"function"`
}

type CalledFunction struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type ChatRequest struct {
	Messages []Message `json:"messages"`
	Model    string    `json:"model"`
	Stream   bool      `json:"stream"`
	Tools    []Tool    `json:"tools"`
	Options  Options   `json:"options"`
}

type ChatResponse struct {
	Message            Message `json:"message"`
	LoadDuration       int64   `json:"load_duration"`
	PromptEvalCount    int     `json:"prompt_eval_count"`
	PromptEvalDuration int64   `json:"prompt_eval_duration"`
	EvalCount          int     `json:"eval_count"`
	EvalDuration       int64   `json:"eval_duration"`
	TotalDuration      int64   `json:"total_duration"`
}

type Options struct {
	Temperature float64 `json:"temperature"`
	NumCtx      int     `json:"num_ctx"`
	// 0 is left out of the request so ollama picks a random seed, same as before
	Seed int `json:"seed,omitempty"`
}

type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Parameters  Parameters `json:"parameters"`
}

type Parameters struct {
	Type       string         `json:"type"`
	Required   []string       `json:"required"`
	Properties map[string]any `json:"properties"`
}

type models struct {
	Name string `json:"name"`
}

type modelWrapper struct {
	Models []models `json:"models"`
}

type version struct {
	Version string `json:"version"`
}

// Chat sends one chat request. Cancelling ctx aborts the request; the error then
// wraps context.Canceled, so callers can tell an interrupt from a dead server.
func Chat(ctx context.Context, req ChatRequest, host string) (ChatResponse, error) {
	// this is probably not needed but whatever
	b, err := json.Marshal(req)
	if err != nil {
		return ChatResponse{}, fmt.Errorf("serializing request error %v: ", err)
	}

	body := bytes.NewBuffer(b)
	url := host + "/api/chat"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return ChatResponse{}, fmt.Errorf("building request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := Client.Do(httpReq)
	if err != nil {
		// checked first: a cancelled request would otherwise fall through to
		// ErrUnreachable and a Ctrl-C would read as a dead server
		if errors.Is(err, context.Canceled) {
			return ChatResponse{}, fmt.Errorf("%w: %s", context.Canceled, url)
		}
		// a failed dial means the server was never reached, even when the dial
		// itself timed out, so it is unreachable rather than a slow answer
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return ChatResponse{}, fmt.Errorf("%w: %s: %v", ErrUnreachable, url, err)
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return ChatResponse{}, fmt.Errorf("%w: %s: %v", ErrTimeout, url, err)
		}
		return ChatResponse{}, fmt.Errorf("%w: %s: %v", ErrUnreachable, url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return ChatResponse{}, fmt.Errorf("ollama returned %s: %s", resp.Status, msg)
	}
	var output ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&output); err != nil {
		return ChatResponse{}, fmt.Errorf("error decoding response: %w", err)
	}
	return output, nil
}

// ListModels returns the names of the models the ollama server has available.
// Failures are returned to the caller so it can decide how to recover.
func ListModels(host string) ([]string, error) {
	resp, err := Client.Get(host + "/api/tags")
	if err != nil {
		return nil, fmt.Errorf("call to get ollama ls failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("ollama returned %s: %s", resp.Status, msg)
	}
	var modelOutput modelWrapper
	if err := json.NewDecoder(resp.Body).Decode(&modelOutput); err != nil {
		return nil, fmt.Errorf("failed to get model output: %w", err)
	}

	stringOutput := make([]string, len(modelOutput.Models))
	for i := 0; i < len(modelOutput.Models); i++ {
		stringOutput[i] = modelOutput.Models[i].Name
	}
	return stringOutput, nil
}

// Version returns the ollama server's version string, e.g. "0.5.1". Like
// ListModels, failures are returned to the caller so it can decide how to
// recover.
func Version(host string) (string, error) {
	resp, err := Client.Get(host + "/api/version")
	if err != nil {
		return "", fmt.Errorf("call to get ollama version failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("ollama returned %s: %s", resp.Status, msg)
	}
	var out version
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("failed to decode ollama version: %w", err)
	}
	return out.Version, nil
}
