package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A BOX WHOSE OWN FILES REFUSE ITS LOGIN'S REMOVAL IS NOT GIVEN BACK: no later take could
// take it out either. So it goes with its failed launch, whether the setup's end marked it
// or its sign-in, still the entry's, had nothing dropped; the next turn is told, elsewhere.
//
// Mutation: have it wait as one whose clearing failed.
func TestABoxThatHoldsItsLoginFastIsNotGivenBack(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	for name, marked := range map[string]bool{"its sign-in replaced meanwhile": true, "its sign-in current": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				l, flags := newLinkedLaunch(t, Direct, linkedLogin{at: loginRel}), t.TempDir()
				fast, replaces := filepath.Join(flags, "fast"), filepath.Join(flags, "replaces")
				l.link.step = `if [ -e ` + shellword.Quote(fast) + ` ]; then chmod 500 .claude; fi; if [ -e ` +
					shellword.Quote(replaces) + ` ]; then printf '{"token":"replaced"}' > ` + shellword.Quote(l.shared) + `; fi`
				local := newDirect(t)
				rig, logbook, _, store, meter, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
				turn := func(id string, base executorkeep.TurnRow) error {
					req := l.spec(continuingBase(id, frozenReadOf(logbook, base)))
					req.Session = runnerWrote(t, rig, req.Base, id, nil)
					_, err := rig.coordinator.Launch(t.Context(), m, req)
					return err
				}
				if err := turn("t2", logbook.endedTurn(t, "b1", "s-base", "b1's")); err != nil {
					t.Fatalf("launching t2: %v", err)
				}
				run := rig.get("t2")
				if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
					CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
					t.Fatalf("StampCapture = %v, %v", stamped, err)
				}
				if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) {
					t.Fatal("the first turn's settled ending did not finish")
				}
				layout, err := local.layout(run.SandboxID)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = setDirMode(filepath.Join(layout.home(), ".claude"), 0o700) })
				writeFile(t, fast, "")
				if marked {
					writeFile(t, replaces, "")
				}
				isMarked := !marked
				rig.runner.Begun = func(context.Context) { isMarked = layout.unmarked() != nil }
				rig.runner.ProcessErr = errJobNotStarted
				base := logbook.endedTurn(t, "t2", "s-t2", "t2's")
				if err = turn("t3", base); err == nil {
					t.Fatal("the launch did not fail")
				}
				synctest.Wait()
				if isMarked != marked {
					t.Errorf("the premise: the box was marked by its setup's end: %v, want %v", isMarked, marked)
				}
				r, _ := store.record(run.SandboxID)
				if why := rig.coordinator.undeletedFor(run.SandboxID); r.Gone != executorkeep.BoxFailed && why != executorkeep.BoxFailed {
					t.Errorf("the box is recorded as %+v, to go for %q; want it let go", r, why)
				}
				for _, flag := range []string{fast, replaces} {
					if err = os.RemoveAll(flag); err != nil {
						t.Fatal(err)
					}
				}
				rig.runner.ProcessErr, rig.runner.Begun = nil, nil
				if err = turn("t4", base); err != nil {
					t.Fatalf("launching t4: %v", err)
				}
				if got := rig.get("t4").SandboxID; got == run.SandboxID || !strings.Contains(strings.Join(meter.said(), " "), "fresh/failed") {
					t.Errorf("the next turn runs in %s, counted %q; want a new box, told why", got, meter.said())
				}
			})
		})
	}
}
