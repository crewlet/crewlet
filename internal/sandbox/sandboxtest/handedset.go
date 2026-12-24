package sandboxtest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AJobsSetGrowsForItsJobAlone says what a relaunch hands its box joins the set of the job
// that ran there last, whoever else grows the set at once, and never the set of another
// job the row names by then, nor a set that is marked or was never written. stores are
// handles on one store, a node's each: [Run] has one, and the fleet's store is given
// several.
//
// Mutations, each red: read the set and write it in two steps; skip which job it is; grow
// a marked set, or one that is not there.
func AJobsSetGrowsForItsJobAlone(t *testing.T, stores ...sandbox.PendingStore) {
	t.Helper()
	s := stores[0]
	launched := func(turnID, command, sealed string) sandbox.PendingRun {
		t.Helper()
		mustLaunched(t, s, run(turnID))
		if err := s.AttachSandbox(t.Context(), turnID, sandbox.BoxRef{SandboxID: "box-" + turnID, CommandID: command,
			Handed: sealed}, sandbox.Fence{}); err != nil {
			t.Fatalf("AttachSandbox: %v", err)
		}
		return mustGet(t, s, turnID)
	}
	holds := func(of sandbox.PendingRun, want string) {
		t.Helper()
		if got, err := s.Handed(t.Context(), of); err != nil || got != want {
			t.Errorf("the set of job %s reads (%q, %v), want %q", of.LaunchID, got, err, want)
		}
	}
	untouched := func(why string, of sandbox.PendingRun) {
		t.Helper()
		if err := s.JoinHanded(t.Context(), of.TurnID, of.LaunchID, func(sealed string) (string, string) {
			t.Errorf("%s was asked to grow: %q", why, sealed)
			return sealed + ",late", ""
		}); err != nil {
			t.Errorf("JoinHanded on %s: %v", why, err)
		}
	}

	first := launched("t1", "cmd-1", "first")
	var wg sync.WaitGroup
	want := []string{"first"}
	for i := range 4 {
		joined, added := fmt.Sprintf("joined-%d", i), fmt.Sprintf("added-%d", i)
		want = append(want, joined, added)
		wg.Go(func() {
			if err := stores[i%len(stores)].JoinHanded(t.Context(), "t1", first.LaunchID, func(sealed string) (string, string) {
				return sealed + "," + joined, ""
			}); err != nil {
				t.Errorf("JoinHanded: %v", err)
			}
		})
		wg.Go(func() {
			if took, err := stores[(i+1)%len(stores)].AddHanded(t.Context(), first, func(sealed string) (string, string) {
				return sealed + "," + added, ""
			}); err != nil || !took {
				t.Errorf("AddHanded = %v, %v", took, err)
			}
		})
	}
	wg.Wait()
	sealed, err := s.Handed(t.Context(), first)
	got := strings.Split(sealed, ",")
	slices.Sort(got)
	slices.Sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("the set grown by two at once holds %q (%v), want each value once: %q", got, err, want)
	}

	second := launched("t1", "cmd-2", "second")
	untouched("another job's set", first)
	holds(second, "second")

	none := launched("t2", "cmd-1", "")
	untouched("a set never written", none)
	holds(none, "")

	if err := s.JoinHanded(t.Context(), "t1", second.LaunchID, func(string) (string, string) { return "", "past its bound" }); err != nil {
		t.Fatalf("JoinHanded: %v", err)
	}
	if _, err := s.Handed(t.Context(), second); !errors.Is(err, sandbox.ErrHandedIncomplete) || !strings.Contains(err.Error(), "past its bound") {
		t.Errorf("a set that cannot hold what was handed reads (%v), want it marked and why", err)
	}
	untouched("a marked set", second)
}
