package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT CLAUDE CODE ASKS THE PERSON AT ITS TERMINAL it asks a tool of the bridge's
// under `-p`, where `--permission-prompt-tool` names one: before a step a setting's
// `permissions.ask` names, before a deletion of its home directory, and to leave plan
// mode, its bypassed permissions holding back none of the three. Without the flag each
// is refused as a step nobody is there to approve, and plan mode is never offered. Measured on 2.1.163, 2.1.207, 2.1.250, 2.1.310 and 2.1.358
// (testdata/claude/2.1.358/prompts): the tool takes `{tool_name, input, tool_use_id}`,
// a subagent's step like the main agent's, and answers one text of JSON.

// claudeToolPlan is the tool by which a session leaves plan mode, its plan put to a
// person first; claudeToolQuestion the one that asks a person a question of its own.
const (
	claudeToolPlan     = "ExitPlanMode"
	claudeToolQuestion = "AskUserQuestion"
)

// claudePromptFlag is the flag naming the tool Claude Code hands its prompts, for a
// run whose bridge serves one; nothing for any other run. PASSED ONLY WHERE THE
// SERVER LISTS IT: with a connected server that does not, the harness exits at the
// first step of any tool.
func claudePromptFlag(req sandbox.RunRequest) []string {
	if _, wired := req.MCPServers[req.Prompts.Server]; !wired || !req.Prompts.Set() {
		return nil
	}
	return []string{"--permission-prompt-tool",
		claudeToolPrefix(req.Prompts.Server) + "__" + claudeMCPName(req.Prompts.Tool)}
}

// Prompts reads and answers what Claude Code would ask at its terminal
// ([sandbox.Prompter]).
func (ClaudeCode) Prompts() sandbox.Prompts { return claudePrompts{} }

type claudePrompts struct{}

// claudeActs is how a step of one of Claude Code's own tools is said to a person
// ([sandbox.PromptAsked.Act]), and the field of its input saying what it acts on.
var claudeActs = map[string]struct{ act, on string }{
	"Bash":         {"run", "command"},
	"Monitor":      {"run", "command"},
	"PowerShell":   {"run", "command"},
	"Edit":         {"edit", "file_path"},
	"Write":        {"write", "file_path"},
	"NotebookEdit": {"edit", "notebook_path"},
	"Read":         {"read", "file_path"},
	"WebFetch":     {"fetch", "url"},
	"WebSearch":    {"search the web for", "query"},
	"Skill":        {"use the skill", "skill"},
}

// claudeShellTools are the tools whose step is a shell command, and claudeHowFields
// the fields of such a step that say how it is run or described, not what it runs: an
// agent asking for the same command again words them afresh, so they are no part of
// which step it is. `dangerouslyDisableSandbox` is, for it lifts a bound.
var (
	claudeShellTools = map[string]bool{"Bash": true, "Monitor": true, "PowerShell": true}
	claudeHowFields  = []string{"description", "timeout", "run_in_background"}
)

// Read is [sandbox.Prompts].
func (claudePrompts) Read(args json.RawMessage) (sandbox.PromptAsked, error) {
	var in struct {
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"input"`
		Call  string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return sandbox.PromptAsked{}, fmt.Errorf("executor: reading what Claude Code asks a person: %w", err)
	}
	if in.Tool == "" {
		return sandbox.PromptAsked{}, errors.New("executor: Claude Code asked a person about a step and named no tool")
	}
	// NUMBERS AS THEY WERE SPELLED, so two that differ past a float's precision are
	// two steps.
	of := map[string]any{}
	read := json.NewDecoder(bytes.NewReader(in.Input))
	read.UseNumber()
	if err := read.Decode(&of); err != nil {
		return sandbox.PromptAsked{}, fmt.Errorf("executor: reading the %s step Claude Code asks a person about: %w",
			in.Tool, err)
	}
	asked := sandbox.PromptAsked{Kind: sandbox.PromptStep, Call: in.Call, Tool: in.Tool, Input: in.Input}
	if said := claudeActs[in.Tool]; said.act != "" {
		if on, _ := of[said.on].(string); strings.TrimSpace(on) != "" {
			asked.Act, asked.On = said.act, on
		}
	}
	switch {
	case in.Tool == claudeToolPlan:
		// BY ITS WORDS ALONE: the file it was written in says nothing of it.
		asked.Kind = sandbox.PromptPlan
		asked.Plan, _ = of["plan"].(string)
		of = map[string]any{"plan": asked.Plan}
	case claudeShellTools[in.Tool]:
		for _, how := range claudeHowFields {
			delete(of, how)
		}
	}
	canonical, err := json.Marshal(of) // its keys sorted, so the order they came in names no other step
	if err != nil {
		return sandbox.PromptAsked{}, fmt.Errorf("executor: naming the %s step Claude Code asks a person about: %w",
			in.Tool, err)
	}
	asked.Step = sandbox.StepID(in.Tool, canonical)
	return asked, nil
}

// Allow is [sandbox.Prompts]. WITH THE STEP'S INPUT ALWAYS, as it was asked about:
// 2.1.163 refuses an answer without one, and what is allowed is what a person read.
func (claudePrompts) Allow(asked sandbox.PromptAsked) string {
	return claudePromptAnswer(map[string]any{"behavior": "allow", "updatedInput": asked.Input})
}

// Deny is [sandbox.Prompts]: why reaches the agent whole, as the step's own answer.
// NEVER `interrupt`, which ends the run failed and drops why.
func (claudePrompts) Deny(why string) string {
	return claudePromptAnswer(map[string]any{"behavior": "deny", "message": why})
}

// claudePromptAnswer is an answer as Claude Code reads it: one text of JSON.
func claudePromptAnswer(answer map[string]any) string {
	raw, err := json.Marshal(answer)
	if err != nil {
		// UNREACHABLE: a string, or an input that was read as JSON. A deny, since the
		// harness refuses what it cannot read without a word its agent understands.
		return `{"behavior":"deny","message":"The engine could not write its answer, so this was not done."}`
	}
	return string(raw)
}
