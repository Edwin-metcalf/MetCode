package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Edwin-metcalf/MetCode/internal/conversation"
	"github.com/Edwin-metcalf/MetCode/internal/ollama"
	"github.com/Edwin-metcalf/MetCode/internal/verify"
)

func (c *CLI) handleCommand(command string, history *[]ollama.Message) {
	if command == "/verify" {
		c.showVerify()
		return
	}
	if command == "/verify off" {
		c.Agent.Verify = nil
		c.VerifyCommand = nil
		fmt.Println("verification disabled")
		// run_tests falls back to what the project files say, asking first again
		detected, marker := verify.Detect(c.Agent.Root)
		c.Agent.SetTestCommand(detected, false)
		c.TestsFrom = marker
		c.showTests()
		return
	}
	if strings.HasPrefix(command, "/verify ") {
		c.setVerify(strings.TrimSpace(strings.TrimPrefix(command, "/verify ")))
		return
	}
	if command == "/ralph" || strings.HasPrefix(command, "/ralph ") {
		c.handleRalph(strings.TrimPrefix(command, "/ralph"), history)
		return
	}

	switch command {
	case "/change-model":
		c.Agent.Model = c.chooseModel()
	case "/save":
		if err := c.handleSave(history); err != nil {
			fmt.Println("error saving:", err)
		}
	case "/load":
		loaded, err := c.handleLoad()
		if err != nil {
			fmt.Println("error loading:", err)
			return
		}
		if loaded != nil {
			*history = *loaded
		}
	case "/clear":
		*history = []ollama.Message{c.SystemPrompt}
		c.Agent.Plan = nil
		fmt.Println("conversation history cleared")
	case "/compact":
		compacted, err := c.handleCompact(history)
		if errors.Is(err, context.Canceled) {
			fmt.Println("compact interrupted, history unchanged")
			return
		}
		if err != nil {
			fmt.Println("error compacting:", err)
			return
		}
		*history = *compacted

	case "/help":
		fmt.Println(`Available Commands
	- /help - Displays help menu
	- /change-model - Changes the model your using
	- /clear - clears the history of the conversation back to the system prompt, and the current plan
	- /compact - compacts the current conversation into a smaller summary
	- /load - Load a past conversation
	- /save - Save the current conversation to a new conversation or an old one
	- /verify <command...> - Run a command after edits and use it for run_tests; /verify off disables it
	- /ralph <goal> - Rerun a goal in fresh contexts until the tests pass (/ralph @file reads the goal from a file)
	- /ralph mode [confirm|start|auto] - How much /ralph asks before acting; /ralph status shows the settings
	- /exit or /quit - Leave MetCode, same as typing exit or quit
			`)
	default:
		fmt.Println("That is not a command I currently have try /help")
	}
}

func (c *CLI) setVerify(value string) {
	parts := strings.Fields(value)
	if len(parts) == 0 {
		fmt.Println("usage: /verify <command...> or /verify off")
		return
	}
	c.Agent.Verify = verify.Runner{Command: parts}.Run
	c.VerifyCommand = parts
	c.Agent.SetTestCommand(parts, true)
	c.TestsFrom = "/verify"
	fmt.Println("verification set to:", strings.Join(parts, " "))
}

// showTests prints what run_tests will run, or that it is off, and why.
func (c *CLI) showTests() {
	cmd := c.Agent.TestCommand()
	if len(cmd) == 0 {
		fmt.Println("tests: no test command found; set one with /verify <command> to let the model run tests")
		return
	}
	note := "will ask before the first run"
	if c.TestsFrom == "--verify" || c.TestsFrom == "/verify" {
		note = "set by you, runs without asking"
	}
	fmt.Printf("tests: %s (from %s, %s)\n", strings.Join(cmd, " "), c.TestsFrom, note)
}

func (c *CLI) showVerify() {
	if len(c.VerifyCommand) == 0 {
		fmt.Println("verification is off")
		return
	}
	fmt.Println("verification is set to:", strings.Join(c.VerifyCommand, " "))
}

func (c *CLI) chooseModel() string {
	models, err := ollama.ListModels(c.Agent.Host)
	if err != nil {
		fmt.Println("error listing models:", err)
		if c.Agent.Model != "" {
			return c.Agent.Model
		}
		fmt.Println("no model available; exiting")
		os.Exit(1)
	}
	fmt.Println("Available models to choose from")

	for i, model := range models {
		label := model
		if c.Agent.Model != "" && model == c.Agent.Model {
			label += "  (current)"
		}
		fmt.Printf("%d: %s\n", i+1, label)
	}
	if !c.Scanner.Scan() {
		return c.Agent.Model
	}
	modelChosen := strings.TrimSpace(c.Scanner.Text())

	if !slices.Contains(models, modelChosen) {
		modelNum, err := strconv.Atoi(modelChosen)
		if err != nil {
			// what error should I throw here?
			fmt.Printf("Invalif input '%s' keeping current model", modelChosen)
			return c.Agent.Model
		}

		if 1 <= modelNum && modelNum <= len(models) {
			modelChosen = models[modelNum-1]
		} else {
			fmt.Println("No model associated with that number keeping old")
			return c.Agent.Model
		}
	}
	return modelChosen
}

func (c *CLI) handleLoad() (*[]ollama.Message, error) {
	dir, err := conversation.DefaultDir()
	if err != nil {
		return nil, err
	}

	names, err := conversation.List(dir)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		fmt.Println("No conversations saved!")
		return nil, nil
	}
	for i, n := range names {
		fmt.Printf("%d: %s\n", i+1, n)
	}

	if !c.Scanner.Scan() {
		return nil, fmt.Errorf("error scanning input")
	}
	choice := strings.TrimSpace(c.Scanner.Text())

	name := choice
	if n, err := strconv.Atoi(choice); err == nil {
		if n < 1 || n > len(names) {
			return nil, fmt.Errorf("no conversation numbered %d", n)
		}
		name = names[n-1]
	}

	loaded, err := conversation.Load(dir, name)
	if err != nil {
		return nil, err
	}
	c.Conversation = name
	return &loaded, nil
}

func (c *CLI) handleSave(history *[]ollama.Message) error {
	dir, err := conversation.DefaultDir()
	if err != nil {
		return err
	}

	name := c.Conversation
	if name == "" {
		fmt.Println("What would you like the conversation to be named?")
		if !c.Scanner.Scan() {
			return fmt.Errorf("error scanning")
		}
		name = strings.TrimSpace(c.Scanner.Text())
	}

	saved, err := conversation.Save(dir, name, *history)
	if err != nil {
		return err
	}
	c.Conversation = saved
	fmt.Println("saved conversation as", saved)
	return nil
}

func (c *CLI) handleCompact(history *[]ollama.Message) (*[]ollama.Message, error) {
	fmt.Println("compacting please wait")
	var compactedString string
	var err error
	interruptible(func(ctx context.Context) {
		compactedString, err = c.Agent.CompactHistory(ctx, history)
	})
	if err != nil {
		return nil, err
	}

	compactedMessage := ollama.Message{Role: "user", Content: compactedString, ToolCalls: []ollama.ToolCall{}}

	newHistory := []ollama.Message{c.SystemPrompt, compactedMessage}
	fmt.Println("compacted!")

	return &newHistory, nil
}
