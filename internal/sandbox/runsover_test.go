package sandbox

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
)

// WHOSE WORDS FROM OUTSIDE THE COMPANY A RUN HAD IS KEPT BEFORE ITS RECORD GOES, and between when it may have
// written: an app tells of what it wrote once it may be gone. A store that does not take it leaves the record and
// the ending to its retry, as one that does not take the delete does, and by either the run is kept once.
//
// Mutations: keep it after the delete; go on where the store refused it; or say it ended when it was kept.
func TestWhoseWordsARunHadIsKeptBeforeItsRecordGoes(t *testing.T) {
	t.Parallel()
	for name, refuses := range map[string][]string{
		"at the first try": nil, "at the retry": {"KeepOver"}, "once, where the delete is tried again": {"Finish"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			tom := types.OutsiderOf(uuid.New())
			run := rig.launchWith("t1", func(run *PendingRun) { run.WorkingFor = tom })
			rig.coordinator.countRun("swe", StatusRunning)
			store := &refusingStore{inner: rig.pending}
			rig.coordinator.pending = store
			rig.resumer.during = func(context.Context, PendingRun) { store.refuse = refuses }
			rig.runner.Finish(Result{Success: true, Text: "done"})
			rig.now = rig.now.Add(time.Hour)
			ended := rig.now
			if err := rig.complete("t1"); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if rig.gone("t1") != (refuses == nil) {
				t.Fatalf("the run's record is gone: %v, with %v refused", rig.gone("t1"), refuses)
			}
			store.refuse, rig.resumer.during = nil, nil
			rig.now = rig.now.Add(time.Minute)
			rig.fireRetries()
			rig.finished("t1")
			over, err := rig.pending.RunsOver(t.Context(), "swe")
			want := coord.RunsOver{Runs: []coord.RunOver{{WordsOf: tom.Login, Began: run.CreatedAt, Ended: ended}}}
			if err != nil || !reflect.DeepEqual(over, want) {
				t.Errorf("the seat's runs that are over read %+v (%v), want %+v", over, err, want)
			}
		})
	}
}

// ONLY A RUN WITH SUCH WORDS ASKS FOR ANYTHING AS IT ENDS, so in a company that nobody outside writes to every
// ending is what it was. Words that a newer build spells as this one reads none are words still, of somebody it
// can't tell: the record that takes them is bounded, and no spelling may hold an ending for good.
//
// Mutations: keep every run, or keep the words as they are spelled.
func TestOnlyARunWithAnOutsidersWordsIsKeptOnceItIsOver(t *testing.T) {
	t.Parallel()
	tom := types.OutsiderOf(uuid.New())
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for name, tc := range map[string]struct {
		whom *types.WorkingFor
		want []string
	}{
		"its own":                {},
		"a colleague's":          {whom: ada},
		"an outsider's":          {whom: tom, want: []string{tom.Login}},
		"hers with his words":    {whom: types.WithWords(ada, "", tom.Login), want: []string{tom.Login}},
		"hers with a newer word": {whom: types.WithWords(ada, "", strings.Repeat("guest:", 20)), want: []string{types.WordsUntold}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runs := &keptWords{Fleet: memory.NewFleet()}
			at := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
			if err := NewCoordStore(runs, fleetOf(time.Now)).KeepOver(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe",
				WorkingFor: tc.whom, CreatedAt: at, Ending: &RecordedEnding{At: at.Add(time.Minute)}}); err != nil {
				t.Fatalf("KeepOver: %v", err)
			}
			if !reflect.DeepEqual(runs.of, tc.want) {
				t.Errorf("the store is asked to keep %q, want %q", runs.of, tc.want)
			}
		})
	}
}

// keptWords is a runs store that notes whose words it is asked to keep.
type keptWords struct {
	*memory.Fleet
	of []string
}

func (k *keptWords) AddRunOver(ctx context.Context, handle string, run coord.RunOver) error {
	k.of = append(k.of, run.WordsOf)
	return k.Fleet.AddRunOver(ctx, handle, run)
}
