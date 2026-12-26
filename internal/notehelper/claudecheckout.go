package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// runClaudeNested is one firing of a Claude Code run's PostToolUse hook
// (internal/sandbox/executor's claudeCheckoutsPlugin): it claims each checkout cloned
// since the last firing, once ([handNested]), and hands what it copied and left out
// ([claudeNestedContext]). SKILLS ALONE (launchConfig.NestedSkillsOnly): started above a
// checkout, Claude Code 2.1.310 loads its CLAUDE.md files and rules on the first read
// under it, but lists no skill that comes during a session (measured). A subagent's
// firing, or one whose input does not read, claims nothing. Exit 0 whatever happened.
//
// A RUN THAT STARTED IN A CHECKOUT is also handed, every agent of it, what its reads in
// the others bring ([handRead]), and its main agent that its own changed and was not
// taken up ([takeChange]).
func runClaudeNested(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxHookInput))
	_, _ = io.Copy(io.Discard, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the hook's input: %v\n", err)
		return exitDone
	}
	path := hookRead(raw)
	return runHookNested(ctx, f, bytes.NewReader(raw), stdout, stderr, "PostToolUse", hookRender{
		handed: claudeNestedContext,
		beside: func(c nestedConfig, agent string, said *skips) []string {
			if c.Reads == nil {
				return nil
			}
			var blocks []string
			if agent == "" {
				blocks = appendNonEmpty(blocks, takeChange(c.State))
			}
			if path == "" {
				return blocks
			}
			read, err := handRead(c, agent, path, newListingBudget(), said)
			if err != nil {
				said.say("the instructions around %s could not be handed: %v", path, err)
			}
			return appendNonEmpty(blocks, read)
		}})
}

// hookRender is how one harness's firing answers: the checkouts handed and what was left
// out, and what it says beside them to any agent, nil for nothing.
type hookRender struct {
	handed func([]handedCheckout, []string) string
	beside func(c nestedConfig, agent string, said *skips) []string
}

// runHookNested is one firing of a command hook that hands the checkouts
// cloned since the last ([handNested]) as its additionalContext under event,
// in render's shape: Claude Code's and Qwen Code's hooks read one answer alike
// (measured). A subagent's firing, or one whose input does
// not read within [maxHookInput], claims nothing ([hookAgent]).
func runHookNested(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, event string,
	render hookRender) int {
	agent, err := hookAgent(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the hook's input: %v\n", err)
		return exitDone
	}
	if agent != "" && render.beside == nil {
		return exitDone
	}
	c, err := readNested(f.config)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the nested config: %v\n", err)
		return exitDone
	}
	var blocks []string
	if agent == "" {
		handed, skipped, err := handNested(ctx, c, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "notehelper: handing a checkout: %v\n", err)
		}
		blocks = appendNonEmpty(blocks, render.handed(handed, skipped))
	}
	if render.beside != nil {
		blocks = append(blocks, render.beside(c, agent, &skips{stderr: stderr})...)
	}
	answer := strings.Join(blocks, "\n\n")
	if answer == "" {
		return exitDone
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": event, "additionalContext": answer}})
	_, _ = stdout.Write(append(out, '\n'))
	return exitDone
}

// claudeNestedContext is the checkouts handed as a Claude Code firing hands
// them: each one's skills listed ([skillsListing]), then what the firing left
// out ([skippedListing]), within one listing's bound
// ([listingBudget.listings]).
func claudeNestedContext(handed []handedCheckout, skipped []string) string {
	skills, left := newListingBudget().listings(handed, skipped)
	return strings.Join(appendNonEmpty(appendNonEmpty(nil, skills...), left), "\n\n")
}

// hookAgent is the agent_id a Claude Code hook's input names, "" for the main
// agent's, read within [maxHookInput]: its top-level keys in turn, each other
// value read past, so an agent_id ahead of a long tool_response ends the read
// at once. An input that does not read whole within the bound, or is no JSON
// object, is an error, which claims nothing.
func hookAgent(stdin io.Reader) (string, error) {
	r := io.LimitReader(stdin, maxHookInput)
	defer func() { _, _ = io.Copy(io.Discard, r) }()
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	if tok != json.Delim('{') {
		return "", errors.New("it is not a JSON object")
	}
	for dec.More() {
		if tok, err = dec.Token(); err != nil {
			return "", err
		}
		if tok == "agent_id" {
			var agent string
			if err = dec.Decode(&agent); err != nil {
				return "", err
			}
			if agent != "" {
				return agent, nil
			}
			continue
		}
		var skip json.RawMessage
		if err = dec.Decode(&skip); err != nil {
			return "", err
		}
	}
	if _, err = dec.Token(); err != nil {
		return "", err
	}
	return "", nil
}
