package sandboxtest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AJobsSetGrowsForItsJobAlone says what a relaunch hands its box joins the set of the job
// that ran there last, whoever else grows the set at once, and never the set of another
// job the row names by then, nor a set that is marked or was never written. stores are
// handles on one store, a node's each: [Run] has one, and the fleet's store is given
// several.
//
// THE FILES JOIN WHATEVER BECOMES OF THE SET, for the next launch in the box to be told: a
// marked one, and one never written, which they never pass off as the whole of it.
//
// Mutations, each red: read the set and write it in two steps; skip which job it is; grow
// a marked set, or one that is not there; leave the files out, or only of a marked set or
// one not there; or call those the whole.
func AJobsSetGrowsForItsJobAlone(t *testing.T, stores ...sandbox.PendingStore) {
	t.Helper()
	s := stores[0]
	launched := func(turnID, command, sealed string) sandbox.PendingRun {
		t.Helper()
		mustLaunched(t, s, run(turnID))
		if err := s.AttachSandbox(t.Context(), turnID, sandbox.BoxRef{SandboxID: "box-" + turnID, CommandID: command,
			Handed: sealed, HandedFiles: sandbox.HandedFiles{Whole: sealed != ""}}, sandbox.Fence{}); err != nil {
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
		if err := s.JoinHanded(t.Context(), of.TurnID, of.LaunchID, sandbox.HandedFiles{}, func(sealed string) (string, string) {
			t.Errorf("%s was asked to grow: %q", why, sealed)
			return sealed + ",late", ""
		}); err != nil {
			t.Errorf("JoinHanded on %s: %v", why, err)
		}
	}

	into := func(name string, i int) sandbox.HandedFiles {
		return sandbox.HandedFiles{Digests: map[string]map[string]time.Time{fmt.Sprintf("%s-%d", name, i): {"digest": {}}}}
	}
	// told is the files the turn's next launch is told of, and whether they are all.
	told := func(turnID string, whole bool, want ...string) {
		t.Helper()
		next, err := s.BeginLaunch(t.Context(), run(turnID), sandbox.Fence{})
		if err != nil {
			t.Fatalf("BeginLaunch: %v", err)
		}
		files := next.Prior.HandedFiles
		if got := slices.Sorted(maps.Keys(files.Digests)); files.Whole != whole || !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("the launch after %s's is told of the files %q (whole: %v), want %q (%v)", turnID, got, files.Whole, want, whole)
		}
	}

	first := launched("t1", "cmd-1", "first")
	var names []string
	for i := range 4 {
		names = append(names, fmt.Sprintf("joined-%d", i), fmt.Sprintf("added-%d", i))
	}
	var wg sync.WaitGroup
	want := []string{"first"}
	for i := range 4 {
		joined, added := fmt.Sprintf("joined-%d", i), fmt.Sprintf("added-%d", i)
		want = append(want, joined, added)
		wg.Go(func() {
			if err := stores[i%len(stores)].JoinHanded(t.Context(), "t1", first.LaunchID, into("joined", i), func(sealed string) (string, string) {
				return sealed + "," + joined, ""
			}); err != nil {
				t.Errorf("JoinHanded: %v", err)
			}
		})
		wg.Go(func() {
			if took, err := stores[(i+1)%len(stores)].AddHanded(t.Context(), first, into("added", i), func(sealed string) (string, string) {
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

	told("t1", true, names...)
	second := launched("t1", "cmd-2", "second")
	untouched("another job's set", first)
	holds(second, "second")

	none := launched("t2", "cmd-1", "")
	untouched("a set never written", none)
	holds(none, "")

	if err := s.JoinHanded(t.Context(), "t1", second.LaunchID, into("marked", 0), func(string) (string, string) { return "", "past its bound" }); err != nil {
		t.Fatalf("JoinHanded: %v", err)
	}
	if _, err := s.Handed(t.Context(), second); !errors.Is(err, sandbox.ErrHandedIncomplete) || !strings.Contains(err.Error(), "past its bound") {
		t.Errorf("a set that cannot hold what was handed reads (%v), want it marked and why", err)
	}
	untouched("a marked set", second)
	if took, err := s.AddHanded(t.Context(), second, into("added", 9), func(string) (string, string) {
		t.Error("a marked set was asked to take a token")
		return "", ""
	}); err != nil || !took {
		t.Errorf("AddHanded on a marked set = %v, %v", took, err)
	}
	told("t1", true, "marked-0", "added-9")

	if err := s.JoinHanded(t.Context(), "t2", none.LaunchID, into("joined", 0), nil); err != nil {
		t.Fatalf("JoinHanded with no set: %v", err)
	}
	holds(none, "")
	told("t2", false, "joined-0")
}
