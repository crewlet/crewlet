package harnessprofile

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// hookCommands is every command a seed file's hooks run, by the file's path:
// each string under `command` in an object whose `type` is `command`, in a
// seed whose content is JSON.
func hookCommands(t *testing.T, p Profile) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			if command, ok := v["command"].(string); ok && v["type"] == "command" {
				out[path] = append(out[path], command)
			}
			for _, child := range v {
				walk(path, child)
			}
		case []any:
			for _, child := range v {
				walk(path, child)
			}
		}
	}
	seeds := append(append([]SeedFile(nil), p.SeedFiles...), p.KeySeedFiles...)
	if p.MCP != nil {
		seeds = append(seeds, p.MCP.Seed...)
	}
	for _, f := range seeds {
		var doc any
		if json.Unmarshal([]byte(f.Content), &doc) == nil {
			walk(f.Path, doc)
		}
	}
	return out
}

// printed runs one hook command as its harness does, through the shell, and
// reads the refusal it prints.
func printed(t *testing.T, command string) (Refusal, error) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sh", "-c", command).Output() //nolint:gosec // the profile's own hook
	if err != nil {
		return Refusal{}, err
	}
	var r Refusal
	return r, json.Unmarshal(out, &r)
}

// EVERY HOOK A PROFILE SHIPS PRINTS ITS ANSWER WHOLE: run as its harness runs
// it, each command a built-in profile's seed files hand a hook prints a
// refusal that decodes, with its decision and its reason.
//
// Mutation: write a profile's hook by hand with a quote in its reason, and it
// is red.
func TestEveryHookAProfileShipsPrintsItsAnswerWhole(t *testing.T) {
	t.Parallel()
	seen := 0
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		for path, commands := range hookCommands(t, p) {
			for _, command := range commands {
				seen++
				r, err := printed(t, command)
				if err != nil || r.Decision == "" || r.Reason == "" {
					t.Errorf("%s's %s runs %q, which printed %+v (%v), want a decision and its reason",
						name, path, command, r, err)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no profile ships a hook, so this read nothing")
	}
}

// A REFUSAL'S REASON REACHES THE MODEL AS WRITTEN, whatever it holds: a seed's
// `{deny_command_json:<key>}` is filled with a command that prints the
// reason's refusal, an apostrophe, a double quote and a backslash in it
// included, and a reason an override sets reaches the command.
//
// Mutation: fill the placeholder with a printf written by hand, and the quote
// rows are red; fill the table's copy at decode, and the override row is.
func TestARefusalsReasonReachesTheModelAsWritten(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		"plain words",
		"use the crewlet server's tools",
		`read it with "read_resource"`,
		`a back\slash`,
	} {
		p := Profile{DenyReasons: map[string]string{"r": reason}, SeedFiles: []SeedFile{{
			Path: ".agents/hooks.json", Content: `{"h":[{"type":"command","command":{deny_command_json:r}}]}`}}}
		if err := p.fillRefusals(); err != nil {
			t.Fatalf("fill: %v", err)
		}
		commands := hookCommands(t, p)[".agents/hooks.json"]
		if len(commands) != 1 {
			t.Fatalf("the seed reads %q, want one hook command", p.SeedFiles[0].Content)
		}
		if r, err := printed(t, commands[0]); err != nil || r != (Refusal{Decision: "deny", Reason: reason}) {
			t.Errorf("a refusal for %q printed %+v (%v)", reason, r, err)
		}
	}

	const reason = "an operator's own reason"
	p, err := Load("antigravity-cli", map[string]any{"deny_reasons": map[string]any{"builtin": reason}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	found := false
	for _, command := range hookCommands(t, p)[".agents/hooks.json"] {
		if r, err := printed(t, command); err == nil && r.Reason == reason {
			found = true
		}
	}
	if !found {
		t.Errorf("an overridden deny_reasons.builtin reached no hook: %s", p.SeedFiles[0].Content)
	}
}

// A PLACEHOLDER NAMING NO REASON IS REFUSED, naming the key: a hook with no
// reason would print the placeholder as its command.
func TestAPlaceholderNamingNoReasonIsRefused(t *testing.T) {
	t.Parallel()
	p := Profile{SeedFiles: []SeedFile{{Path: "h.json", Content: `{"command":{deny_command_json:missing}}`}}}
	if err := p.fillRefusals(); err == nil || !strings.Contains(err.Error(), "deny_reasons.missing") {
		t.Errorf("fill = %v, want a refusal naming deny_reasons.missing", err)
	}
}
