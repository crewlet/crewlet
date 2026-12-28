package sandbox

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
)

// A READ'S ERROR STREAM IS GIVEN ONLY WHAT ITS WAIT LEAVES. The host hands its
// collection the instant its read of the run's error stream ends
// ([RunHandle.FailureReadBy]): the read's deadline less what follows the
// collection ([afterCollect]) and the pieces it reads whole
// ([CollectReadWait]). A read that spends both at their bounds still hands its
// take the take's whole budget, whether its asker carried this build's wait or
// an older build's, which held no room for the whole pieces. A read under no
// deadline sets none.
//
// Mutations, each red: hand the collection no FailureReadBy; leave the whole
// pieces' room, or what follows the collection, out of it.
func TestAReadsErrorStreamIsGivenOnlyWhatItsWaitLeaves(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	host := rig.hostOn(t, "node-a", rig.pending)
	traits := ThreadTraitsOf(rig.runner)
	var run PendingRun
	for _, c := range []struct {
		turn     string
		deadline bool
	}{{"t1", true}, {"t2", false}} {
		run = rig.launchedBy(c.turn, "node-a")
		if _, won, err := rig.pending.ClaimForResume(t.Context(), c.turn, CompletionTail(run.LaunchID),
			rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		before := len(rig.runner.Collected())
		ctx, cancel := context.WithCancel(t.Context())
		if c.deadline {
			ctx, cancel = context.WithTimeout(t.Context(), time.Hour)
		}
		AnswerBoxRead(ctx, host, BoxReadRequest{Version: BoxReadWireVersion, ID: "read-" + c.turn, Node: "node-a",
			TurnID: c.turn, LaunchID: run.LaunchID, SandboxID: run.SandboxID, Read: BoxReadCollect})
		cancel()
		handles := rig.runner.Collected()
		if len(handles) != before+1 {
			t.Fatalf("the host's read of %s collected nothing; the case needs one that did", c.turn)
		}
		got, want := handles[len(handles)-1].FailureReadBy, failureReadBy(ctx, run, BoxReadCollect, traits)
		if !got.Equal(want) || want.IsZero() == c.deadline {
			t.Errorf("a read of %s (deadline %v) handed its collection %v to end its error stream's read by, "+
				"want %v", c.turn, c.deadline, got, want)
		}
	}

	budget := BoxReadBudget(run, BoxReadCollect, ThreadTraits{})
	// A VARIABLE, so the quotient is no constant a conversion refuses.
	collect := CollectReadWait
	for name, wait := range map[string]time.Duration{
		"this build's wait": budget,
		"an older build's":  budget - time.Duration(float64(collect)/BoxReadAnswerShare),
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				// A STORE AS SLOW AS ANY NODE'S, so the take's records need
				// all the room the budget gives them.
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) {
					o.Pending = &crossingWrites{PendingStore: o.Pending, crossing: coord.MaxValueCrossing,
						readCrossing: coord.MaxValueReadCrossing, given: map[string][]handed{}}
				})
				share := time.Duration(float64(wait) * BoxReadAnswerShare)
				ctx, cancel := context.WithTimeout(t.Context(), share)
				defer cancel()
				by := failureReadBy(ctx, run, BoxReadCollect, ThreadTraits{})
				// THE COLLECTION SPENDS ALL IT MAY: its error stream to by,
				// then every whole piece at its bound, then the take's reads
				// of the row and of who reads its media.
				until := by.Add(CollectReadWait + RowReadBudget(rig.coordinator.pending, rig.coordinator.recordBudget) +
					MediaReadersRoom)
				if wait := time.Until(until); wait > 0 {
					time.Sleep(wait)
				}
				take, cancelTake, _ := rig.coordinator.takeContext(ctx, atKeptBound)
				defer cancelTake()
				deadline, _ := take.Deadline()
				whole := SessionTakeBudget + rig.coordinator.reserveRoom()
				if left := time.Until(deadline); left < whole-time.Nanosecond {
					t.Errorf("a take after a collection at its bounds is given %v, want its whole %v", left, whole)
				}
			})
		})
	}
}

// A READ OF A BOX COUNTS WHAT IT WITHHOLDS TO THE NODE'S METER: what its
// collection returns withheld ([Result.Withheld]) is counted once, to
// [CoordinatorOptions.Collects], by the node that read the box; a node given
// none counts nothing and still reads.
//
// Mutation: leave the count out, or count a collection's list twice.
func TestAReadOfABoxCountsWhatItWithholdsToTheNodesMeter(t *testing.T) {
	t.Parallel()
	withheld := []Withholding{
		{Piece: WithheldErrorStream, Reason: WithheldPastBound},
		{Piece: WithheldWholePiece, Reason: WithheldChanged},
	}
	meter := &countedMeter{}
	for name, given := range map[string]CollectMeter{"given one": meter, "given none": nil} {
		rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Collects = given })
		rig.runner.Finish(Result{Withheld: withheld})
		run := rig.launchedBy("t1", "")
		if _, _, err := rig.coordinator.readBox(t.Context(), run, BoxReadCollect); err != nil {
			t.Fatalf("%s: readBox: %v", name, err)
		}
	}
	if got := meter.all(); !slices.Equal(got, withheld) {
		t.Errorf("the node given a meter counted %v, want its collection's %v once", got, withheld)
	}
}

// countedMeter is a meter a case hands a node, keeping what it is told.
type countedMeter struct {
	mu    sync.Mutex
	got   []Withholding
	gaps  []types.SpendGap
	subs  []types.SubagentGap
	short []string
}

func (m *countedMeter) ShortResume(harness string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.short = append(m.short, harness)
}

func (m *countedMeter) SubagentGap(gap types.SubagentGap, _ string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subs = append(m.subs, gap)
}

func (m *countedMeter) SpendGap(gap types.SpendGap, _ string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gaps = append(m.gaps, gap)
}

func (m *countedMeter) Withheld(w Withholding) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, w)
}

func (m *countedMeter) all() []Withholding {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.got)
}
