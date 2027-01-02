package harness

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// doctorEntry builds an entry driving the named harness over the `custom`
// profile's probes, so the diagnosis runs without any harness on the host.
func doctorEntry(t *testing.T, agent string) *Provider {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	overrides := map[string]any{
		"binary": "crewlet-no-such-cli-binary", "complete_args": []any{"-p"},
		// A text stream has no events to tell apart, so a profile that
		// picks its answer out of one by event type drops the filter too.
		"output": "text", "event_type_path": []any{}, "text_events": []any{},
		"model_args": []any{},
	}
	// And everything else that reads such a stream: its requests, its
	// failure events, its structured limit and sign-in reports, the cap's
	// signature in it.
	overrides["limit_events"] = nil
	overrides["limit_reports"] = nil
	overrides["auth_events"] = nil
	if builtin, _ := harnessprofile.Builtin(agent); builtin.MCP != nil {
		overrides["requests"] = nil
		overrides["cap"] = nil
		overrides["mcp"] = map[string]any{"failure_events": []any{}}
	}
	p, err := New(Config{
		Key: "sub", Harness: agent, StateDir: dir,
		Timeout: time.Second, MaxConcurrent: 1, Overrides: overrides,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

// AN EXECUTOR NEEDS A BRIDGE THE BOX CAN DIAL, AND THE FAILURE HAS NO EARLIER
// SYMPTOM. A container box has a network of its own and does not share the
// node's loopback, so it dials an address of the fleet's: where none is known
// every launch there is refused, and a harness with none of
// the seat's tools could not answer anybody or submit its work even if one
// started. `doctor` is what a deploy script gates on, so it is the last place
// to catch it before an agent is waiting.
//
// Mutation: drop the bridge check, and the problem disappears.
func TestDoctorFaultsAnExecutorEntryWithNoBridge(t *testing.T) {
	t.Parallel()
	p := doctorEntry(t, "claude-code")
	d := p.Diagnose(t.Context(), DiagnoseOptions{
		ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"claude-code"},
		Cell: "container",
	})
	joined := strings.Join(d.Problems, "\n")
	for _, want := range []string{bridgeURLVar, "api.external_url", "container"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the report does not name %s:\n%s", want, joined)
		}
	}
	if !strings.Contains(joined, "providers.llm.sub") {
		t.Errorf("the problem does not name the entry it refuses launches on:\n%s", joined)
	}
	if !strings.Contains(strings.Join(d.Executor, "\n"), "tool bridge: unset") {
		t.Errorf("the executor lines do not report the gap: %v", d.Executor)
	}
}

// WHAT A RUNNING NODE KNOWS OF ITS BOXES' REACH IS THE REPORT, whatever the
// addresses say: the entry's launches are refused there, in the words of the
// refusal, a direct box's too, whose general line would say that it dials the
// node's own listener.
//
// Mutation: judge the gap after the direct cell, or leave it a line and no problem.
func TestDoctorReportsWhyARunningNodeRefusesTheEntrysLaunches(t *testing.T) {
	t.Parallel()
	const gap = "nothing answers at https://crewlet.example.com. Have that address lead to the fleet from here"
	for _, cell := range []string{"direct", "container"} {
		d := doctorEntry(t, "claude-code").Diagnose(t.Context(), DiagnoseOptions{
			ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"claude-code"},
			Cell: cell, BridgeURL: "https://crewlet.example.com", BridgeOwn: true, BridgeGap: gap,
		})
		if !strings.Contains(strings.Join(d.Executor, "\n"), "tool bridge: none") || d.Healthy() {
			t.Errorf("%s: the executor lines are %q and the entry reads as healthy: %v, want no bridge and a problem",
				cell, d.Executor, d.Healthy())
		}
		if joined := strings.Join(d.Problems, "\n"); !strings.Contains(joined, gap) || !strings.Contains(joined, "providers.llm.sub") {
			t.Errorf("%s: no problem says why the launches on providers.llm.sub are refused:\n%s", cell, joined)
		}
	}
}

// THE FLEET'S OWN ADDRESS IS SAID TO BE THAT, beside a value the variable names:
// whoever reads the report knows which setting to change where a box doesn't
// reach it.
//
// Mutation: print the address alone.
func TestDoctorSaysThatABoxDialsTheFleetsOwnAddress(t *testing.T) {
	t.Parallel()
	for own, want := range map[bool]string{true: "tool bridge: https://crewlet.example.com, the fleet's own address",
		false: "tool bridge: https://crewlet.example.com"} {
		d := doctorEntry(t, "claude-code").Diagnose(t.Context(), DiagnoseOptions{
			ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"claude-code"},
			Cell: "container", BridgeURL: "https://crewlet.example.com", BridgeOwn: own,
		})
		if !slices.Contains(d.Executor, want) {
			t.Errorf("the executor lines are %q, want %q among them", d.Executor, want)
		}
	}
}

// A DIRECT BOX NEEDS NO BRIDGE VARIABLE. It is a process tree on the node's own
// host and dials the node's own listener on loopback, which the node derives
// from the listener it binds — the quickstart's whole company. A doctor that
// faulted the unset variable here would send an operator to set something the
// launch never reads for this cell, and would be red on the shape the
// quickstart runs.
//
// Mutation: fault every unset variable whatever the cell, and this goes red.
func TestDoctorPassesADirectEntryWithNoBridgeVariable(t *testing.T) {
	t.Parallel()
	p := doctorEntry(t, "claude-code")
	d := p.Diagnose(t.Context(), DiagnoseOptions{
		ExecutorSeats: []string{"swe"}, ExecutorHarnesses: []string{"claude-code"},
		Cell: "direct",
	})
	for _, problem := range d.Problems {
		if strings.Contains(problem, bridgeURLVar) {
			t.Errorf("a direct entry was faulted for the variable: %s", problem)
		}
	}
	if !strings.Contains(strings.Join(d.Executor, "\n"), "own listener, on loopback") {
		t.Errorf("the executor lines do not say where a direct box dials: %v", d.Executor)
	}
}

// A harness WITH NO IN-BOX RUNNER IN AN EXECUTOR CHAIN IS REPORTED, NOT FAULTED.
//
// The company refuses an agent seat whose chain holds no runner at all, so a
// harness without one sits beside one that has it: every launch skips it, and it
// still serves the seat's phases on this host. A doctor that went red on it would be
// red on a configuration the engine runs. The line says which harnesses do have
// runners, so the operator knows where the executor actually lands.
//
// Mutation: report the missing runner as a problem, and this goes red.
func TestDoctorReportsANonRunnerExecutorMemberAsSkipped(t *testing.T) {
	t.Parallel()
	p := doctorEntry(t, "grok")
	d := p.Diagnose(t.Context(), DiagnoseOptions{
		ExecutorSeats:     []string{"swe"},
		ExecutorHarnesses: []string{"claude-code", "codex", "opencode"},
	})
	lines := strings.Join(d.Executor, "\n")
	if !strings.Contains(lines, `none for "grok"`) || !strings.Contains(lines, "skipped at launch") {
		t.Errorf("the executor lines do not report the skipped member: %v", d.Executor)
	}
	if !strings.Contains(lines, "claude-code") {
		t.Errorf("the line does not say which harnesses do have runners: %v", d.Executor)
	}
	// A bridge the run would never dial is not this entry's concern.
	for _, problem := range d.Problems {
		if strings.Contains(problem, "runner") || strings.Contains(problem, bridgeURLVar) {
			t.Errorf("a non-runner member was faulted: %s", problem)
		}
	}
}

// A BRIDGE URL THE ENGINE REFUSES IS REPORTED AS REFUSED, never as the bridge.
//
// The engine refuses to boot on a value that is set and that no box could dial
// (sandbox.ParseBoxURL). A doctor that printed that value as a working bridge
// would pass a deploy script's gate that the next boot then fails, so the
// refusal — which names the variable and never the value — is the bridge line
// and a problem, whatever BridgeURL holds beside it and whatever the cell: a
// direct box's loopback listener is never served on an engine that does not
// boot, and the direct line is the one that would print the raw value.
//
// Mutations: drop the refused case, or put it after the direct one, and the
// raw value is printed as the bridge.
func TestTheDoctorReportsARefusedBridgeURL(t *testing.T) {
	t.Parallel()
	const (
		refusal = bridgeURLVar + " is not an absolute URL: it does not start with a scheme and a host"
		// What a caller that read the raw variable would have passed.
		raw = "engine.example.com:8000"
	)
	for _, cell := range []string{"direct", "container"} {
		t.Run(cell, func(t *testing.T) {
			t.Parallel()
			p := doctorEntry(t, "claude-code")
			d := p.Diagnose(t.Context(), DiagnoseOptions{
				ExecutorSeats:     []string{"swe"},
				ExecutorHarnesses: []string{"claude-code"},
				Cell:              cell,
				BridgeURL:         raw,
				BridgeRefused:     refusal,
			})
			lines := strings.Join(d.Executor, "\n")
			if !strings.Contains(lines, "tool bridge: refused — "+refusal) {
				t.Errorf("the bridge line does not carry the refusal: %v", d.Executor)
			}
			if strings.Contains(lines, raw) {
				t.Errorf("the bridge line prints the refused value as the bridge: %v", d.Executor)
			}
			joined := strings.Join(d.Problems, "\n")
			if !strings.Contains(joined, refusal) || !strings.Contains(joined, bridgeURLVar) {
				t.Errorf("no problem carries the refusal naming %s:\n%s", bridgeURLVar, joined)
			}
			if d.Healthy() {
				t.Error("an entry whose engine would refuse to boot reads as healthy")
			}
		})
	}
}

// A COMPLETE EXECUTOR ENTRY REPORTS EVERY HALF AND NONE AS A PROBLEM.
//
// A probe that only ever refuses is one an operator cannot satisfy, and the
// lines are what tells them a seat's executor is actually wired — and which
// seats launch on this entry.
func TestDoctorPassesACompleteExecutorEntry(t *testing.T) {
	t.Parallel()
	p := doctorEntry(t, "claude-code")
	d := p.Diagnose(t.Context(), DiagnoseOptions{
		ExecutorSeats:     []string{"swe", "qa"},
		ExecutorHarnesses: []string{"claude-code", "codex", "opencode"},
		BridgeURL:         "https://engine.example.com",
	})
	for _, problem := range d.Problems {
		if strings.Contains(problem, "runner") || strings.Contains(problem, bridgeURLVar) {
			t.Errorf("a complete entry was faulted: %s", problem)
		}
	}
	lines := strings.Join(d.Executor, "\n")
	for _, want := range []string{"swe, qa", "is registered", "https://engine.example.com"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the executor lines do not report %q: %v", want, d.Executor)
		}
	}
}

// AN ENTRY NO EXECUTOR CHAIN HOLDS REPORTS NOTHING ABOUT AN EXECUTOR.
//
// It serves the phases on this host, as a subprocess of this engine, and needs neither a
// runner nor a bridge; faulting it for their absence would make `doctor` red
// on an entry kept for a seat's reviewer or side passes.
func TestDoctorSaysNothingAboutAnExecutorOnAnEntryNoSeatLaunchesOn(t *testing.T) {
	t.Parallel()
	p := doctorEntry(t, "codex")
	d := p.Diagnose(t.Context(), DiagnoseOptions{})
	if len(d.Executor) != 0 {
		t.Errorf("an entry no executor chain holds reported executor lines: %v", d.Executor)
	}
	for _, problem := range d.Problems {
		if strings.Contains(problem, "runner") || strings.Contains(problem, bridgeURLVar) {
			t.Errorf("an entry no executor chain holds was faulted: %s", problem)
		}
	}
}

// THE RENDERED REPORT CARRIES THE EXECUTOR SECTION under its own label, so the
// operator reading `doctor` sees where a seat's run lands without reading the
// company document.
func TestTheReportShowsTheExecutorSection(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	doctorEntry(t, "claude-code").
		Diagnose(t.Context(), DiagnoseOptions{
			ExecutorSeats:     []string{"swe"},
			ExecutorHarnesses: []string{"claude-code"}, BridgeURL: "https://x.example",
		}).Render(&out)
	rendered := out.String()
	if !strings.Contains(rendered, "executor      : seats: swe") {
		t.Errorf("the rendered report has no executor section:\n%s", rendered)
	}
}

// A CLAUDE CODE EXECUTOR A ROOT ENGINE RUNS AS ROOT MAY NEVER LAUNCH, and the
// smoke run cannot show it (it uses the deny-local-tools profile, not the
// executor's bypassPermissions mode), so `doctor` is where it is caught. Every
// cell runs the harness as the engine's user, so every cell is faulted; an
// entry placed in no cell (no providers.sandbox) runs no box and is not.
//
// Mutations: drop the RunsAsRoot case, and `problems: none` comes back; drop
// the cell condition, and the entry in no cell is faulted.
func TestDoctorFaultsAClaudeCodeExecutorThatRunsAsRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cell    string
		root    bool
		harness string
		faulted bool
	}{
		{"direct", true, "claude-code", true},
		{"container", true, "claude-code", true},
		{"direct", false, "claude-code", false},
		{"", true, "claude-code", false},
	} {
		t.Run(tc.cell+"/"+tc.harness, func(t *testing.T) {
			t.Parallel()
			p := doctorEntry(t, tc.harness)
			d := p.Diagnose(t.Context(), DiagnoseOptions{
				ExecutorSeats:     []string{"swe"},
				ExecutorHarnesses: []string{"claude-code", "codex", "opencode"},
				Cell:              tc.cell,
				BridgeURL:         "https://engine.example.com",
				RunsAsRoot:        tc.root,
			})
			joined := strings.Join(d.Problems, "\n")
			if got := strings.Contains(joined, "runs as root"); got != tc.faulted {
				t.Errorf("faulted = %v, want %v:\n%s", got, tc.faulted, joined)
			}
			if tc.faulted && !strings.Contains(joined, "non-root user") {
				t.Errorf("the problem does not name the fix:\n%s", joined)
			}
		})
	}
}
