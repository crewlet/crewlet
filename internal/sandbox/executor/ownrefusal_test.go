package executor_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A START ITS OWN SCRIPT REFUSES SAYS NOTHING OF THE SESSION, on every runner: the
// box cannot make a directory the script needs, before the session's record is
// written or after it, or cannot answer the harness's release. The run is known not to
// have started and its session never to have been asked for, and a run whose harness
// was launched has asked for it.
//
// Mutation: ask the run's missing records first, record the ask as the script opens, leave it out of the end protocol or
// out of the clear before a launch, or never read it, and a runner's rows go red.
func TestAStartItsOwnScriptRefusesNeverAskedForItsSession(t *testing.T) {
	t.Parallel()
	for _, name := range executor.Names() {
		boxed, ok := creditBoxes[name]
		if !ok {
			t.Errorf("runner %s has no box in creditBoxes, so nothing shows what a start its script refuses says", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := boxed(t)
			p := executor.PathsFor(b)
			if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(":\n")); err != nil {
				t.Fatal(err)
			}
			run := func(what string) sandbox.Result {
				t.Helper()
				handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
					Resume: uuid.NewString()})
				if err != nil {
					t.Fatalf("%s: Start: %v", what, err)
				}
				awaitOver(t, runner, b, handle, time.Minute, "a stand-in that does nothing takes seconds")
				res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
				if err != nil {
					t.Fatalf("%s: Collect: %v", what, err)
				}
				return res
			}
			launched := run("launched")
			if boxFile(t, b, p.SessionAsked()) == "" || launched.SessionUnasked {
				t.Fatalf("a run whose harness was launched never asked for its session (%q):\n%s", launched.Error,
					boxFile(t, b, p.Err()))
			}
			// Once the script has published itself, so the launch's own commands work.
			writeBoxStandIn(t, b, p.BinDir()+"/mkdir", "#!/bin/sh\n[ ! -e "+shellword.Quote(p.JobScript())+
				" ] || { echo 'no room' >&2; exit 1; }\nPATH=/usr/bin:/bin\nexec mkdir \"$@\"\n")
			if res := run("refused"); !res.NotStarted || !res.SessionUnasked || res.ResumeRefused || res.Success {
				t.Errorf("not started %v, its session unasked %v, refused %v, succeeded %v (%q, gap %q), want the first two alone:\n%s",
					res.NotStarted, res.SessionUnasked, res.ResumeRefused, res.Success, res.Error, res.SpendGapWhy,
					boxFile(t, b, p.Err()))
			}
		})
	}
}
