package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUN THAT CONTINUES A SESSION IS ENDED BEFORE ITS FIRST REQUEST WHERE PI
// HOLDS NOTHING OF IT: pi opened another session, or one with no message but
// its own system text. It says so in words the runner reads as a refused
// resume. A new session, one pi holds, and a pi that does not say what it holds
// go on; so does a session opened later in the run.
//
// Mutation: ask a new session too, count the system text as a message, or ask
// at every session_start: a case goes red.
func TestThePiExtensionEndsARunWhoseSessionPiHoldsNothingOf(t *testing.T) {
	t.Parallel()
	const id, other = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	type held struct {
		id    string
		roles []string
	}
	for name, tc := range map[string]struct {
		continued string
		// opened are the sessions pi opens, in order; nil says nothing of them.
		opened []*held
		ends   bool
	}{
		"held":                         {"yes", []*held{{id, []string{"system", "user", "assistant"}}}, false},
		"compacted":                    {"yes", []*held{{id, []string{"system", "compactionSummary"}}}, false},
		"no message":                   {"yes", []*held{{id, []string{}}}, true},
		"the system text alone":        {"yes", []*held{{id, []string{"system"}}}, true},
		"another session":              {"yes", []*held{{other, []string{"user"}}}, true},
		"a new session":                {"no", []*held{{id, []string{}}}, false},
		"a pi that says nothing":       {"yes", []*held{nil}, false},
		"a later session of the run's": {"yes", []*held{{id, []string{"user"}}, {other, []string{}}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "session")
			if err := os.WriteFile(record, []byte("id "+id+"\ncontinued "+tc.continued+"\nwhy \nunchecked \nrelease 1.6.0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			p := startPiProbe(t, piExtensionSettings{Record: record})
			p.expect("loaded")
			for _, s := range tc.opened {
				if s != nil {
					p.send(map[string]any{"op": "session", "id": s.id, "roles": s.roles})
				}
				p.event("session_start", nil)
				if !tc.ends {
					p.expect("handled")
				}
			}
			if !tc.ends {
				return
			}
			select {
			case r, more := <-p.reports:
				if more {
					t.Fatalf("the run went on, reporting %+v", r)
				}
			case <-time.After(10 * time.Second): //fixedwait:liveness
				t.Fatal("waited 10s for the run to end")
			}
			said, err := os.ReadFile(p.stderr)
			if err != nil {
				t.Fatal(err)
			}
			if !refusedIn(Pi{}.resumeRefusals(), string(said)) || !strings.Contains(string(said), id) {
				t.Errorf("the run ended saying %q, which is no refused resume of %s", said, id)
			}
		})
	}
}

// THE SCRIPT LEAVES IT TO THE EXTENSION: a pi that loads none runs a continued
// session on, as before.
//
// Mutation: end the run from the script where the extension said nothing: this
// goes red.
func TestAPiThatLoadsNoExtensionRunsItsSessionOn(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "22222222-2222-4222-8222-222222222222"
	paths := Paths{Home: t.TempDir()}
	bin := t.TempDir()
	for _, dir := range []string{paths.WorkDir(), paths.PiSessions()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(paths.PiSessionFile(id), piFixture(t, "steered.session.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, filepath.Join(bin, "pi"), []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo "+
		piSupported()+"; exit; fi\necho \"ran $*\"\n"), 0o700)
	session := Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported())
	cmd := exec.Command("sh", "-c", piScript(sandbox.RunRequest{}, session, paths, "/e.mjs", time.Second)) //nolint:gosec // the runner's own script
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+paths.Home)
	out, err := cmd.CombinedOutput()
	record, _ := os.ReadFile(paths.SessionRecord())
	if err != nil || !strings.Contains(string(out), "ran ") || !strings.Contains(string(out), id) ||
		!strings.Contains(string(record), "continued yes") {
		t.Fatalf("the run ended %v, its record\n%s\nand said\n%s", err, record, out)
	}
}
