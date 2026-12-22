package executor

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// mapWatch is what a case's extension watches the mapping /work/map by, its
// mark in a directory of the case's.
func mapWatch(t *testing.T, del, leave time.Duration) *copilotMapWatch {
	t.Helper()
	return &copilotMapWatch{Var: copilotMapVar, Dir: "/work/map", Seen: filepath.Join(t.TempDir(), "seen"),
		DeleteMs: del.Milliseconds(), LeaveMs: leave.Milliseconds()}
}

// mapProbe starts the extension of a run watching mapping, with env added to
// its environment, and calls its hook as a session of source starts.
func mapProbe(t *testing.T, mapping *copilotMapWatch, source string, env ...string) *copilotProbe {
	t.Helper()
	dir := t.TempDir()
	p := startCopilotProbe(t, copilotExtensionSettings{Helper: "/no/helper", Nested: "/no/nested.json",
		Kept: filepath.Join(dir, "kept"), Sessions: filepath.Join(dir, "sessions"), Mapping: mapping}, env...)
	p.expect("joined")
	p.expectArmed()
	p.hook("onSessionStart", map[string]any{"source": source})
	return p
}

// mapLeaked is this run's mapping in the extension's environment.
const mapLeaked = copilotMapVar + "=/work/map/drawn/git"

// AN EXTENSION THAT HOLDS THE RUN'S MAPPING ENDS THE LAUNCH before its first
// model request: it leaves the mark the script reads, deletes a new session and
// never a resumed one, and ends Copilot. Where the variable is not there, names
// a configuration of the seat's own, or the run was handed none, the session
// goes on.
//
// Mutation: skip the mark, the delete or the signal, delete a resumed session,
// look for no variable, or take any value for a leak.
func TestTheCopilotExtensionEndsALaunchThatLeaksItsGitConfiguration(t *testing.T) {
	for name, tc := range map[string]struct {
		source, env             string
		unmapped, ends, deletes bool
	}{
		"a new session":                 {source: "new", env: mapLeaked, ends: true, deletes: true},
		"a resumed session":             {source: "resume", env: mapLeaked, ends: true},
		"the variable kept from it":     {source: "new", env: "OTHER=1"},
		"the seat's own configuration":  {source: "new", env: copilotMapVar + "=/seat/config"},
		"one beside the mapping's":      {source: "new", env: copilotMapVar + "=/work/map-of-the-seat/git"},
		"a run handed no configuration": {source: "new", env: mapLeaked, unmapped: true},
	} {
		t.Run(name, func(t *testing.T) {
			mapping := mapWatch(t, copilotMapDelete, copilotMapLeave)
			handed := mapping
			if tc.unmapped {
				handed = nil
			}
			p := mapProbe(t, handed, tc.source, tc.env)
			if !tc.ends {
				p.expect("hooked")
				p.quiet(300*time.Millisecond, "the extension ended a session with nothing leaked")
				if _, err := os.Stat(mapping.Seen); !os.IsNotExist(err) {
					t.Fatalf("the mark is there (%v), and nothing leaked", err)
				}
				return
			}
			if tc.deletes {
				p.expect("client")
				p.expect("bulkDelete")
			}
			p.expect("terminated")
			if _, err := os.Stat(mapping.Seen); err != nil {
				t.Fatalf("the script is left no mark: %v", err)
			}
		})
	}
}

// A LEAKING COPILOT THAT STAYS IS KILLED, AND ITS HOOK ANSWERED ONLY THEN: it
// would otherwise work on in a session already deleted. A delete it never
// answers holds up neither signal: only there may the signal come before the
// delete is reported.
//
// Mutation: answer the hook in the kill's place, or wait for the delete.
func TestTheCopilotExtensionKillsALeakingLaunchThatStays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		del time.Duration
		env []string
	}{
		"it ignores SIGTERM":   {del: copilotMapDelete},
		"its delete hangs too": {del: 2 * time.Second, env: []string{"PROBE_DELETE_HANGS=1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mapProbe(t, mapWatch(t, tc.del, 4*time.Second), "new", append(tc.env, mapLeaked, "PROBE_STAYS=1")...)
			if tc.env == nil {
				p.expect("client")
				p.expect("bulkDelete")
				p.expect("terminated")
				p.expect("hooked")
			} else {
				p.expectPast("terminated", "client", "bulkDelete")
				p.expectPast("hooked", "client", "bulkDelete")
			}
			// THE EXTENSION OUTLIVES ITS PARENT HERE, and holds its output.
			_ = p.stdin.Close()
			_ = p.cmd.Wait()
			if status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() ||
				status.Signal() != syscall.SIGKILL {
				t.Fatalf("Copilot ended with %s, want it killed", p.cmd.ProcessState)
			}
		})
	}
}

// expectPast waits for the report op, past any of others.
func (p *copilotProbe) expectPast(op string, others ...string) {
	p.t.Helper()
	bound := time.After(30 * time.Second) //fixedwait:liveness
	for {
		select {
		case r, ok := <-p.reports:
			switch {
			case ok && r.Op == op:
				return
			case !ok || !slices.Contains(others, r.Op):
				p.t.Fatalf("the probe reported %q (%+v), want %s", r.Op, r, op)
			}
		case <-bound:
			p.t.Fatalf("waited 30s for the probe to report %s", op)
		}
	}
}

// A LEAKING LAUNCH IS OVER WELL BEFORE COPILOT GIVES A HOOK UP: past that its
// first request goes, in a session already deleted. 1.0.129 gave the prompt's
// hook up after 136 s; how long it holds the session start's was not measured.
func TestALeakingLaunchIsEndedWithinCopilotsOwnWait(t *testing.T) {
	t.Parallel()
	if held := copilotMapDelete + copilotMapLeave; held > 60*time.Second {
		t.Errorf("a leaking launch may hold its hook %s, want at most half of the 136 s Copilot held another", held)
	}
}
