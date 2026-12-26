package sandbox_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// roster is a fleet's roster the case sets, counting what it is asked.
type roster struct {
	mu      sync.Mutex
	present map[string]bool
	missed  map[string]time.Time
	now     func() time.Time
	fail    bool
	asked   []string
}

func (r *roster) Present(_ context.Context, node string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, node)
	if r.fail {
		return false, coord.ErrUnavailable
	}
	return r.present[node], nil
}

// Silent is how long node has been gone by the clock r is given, from the first question that
// finds it so.
func (r *roster) Silent(_ context.Context, node string) (time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, node)
	switch {
	case r.fail:
		return 0, coord.ErrUnavailable
	case r.present[node]:
		delete(r.missed, node)
		return 0, nil
	case r.missed == nil:
		r.missed = map[string]time.Time{}
	}
	if _, missed := r.missed[node]; !missed {
		r.missed[node] = r.now()
	}
	return r.now().Sub(r.missed[node]), nil //fixedwait:stated the cluster's own clock
}

// pass runs one meter pass with r as the roster, and answers who it asked.
func (r *roster) pass(t *testing.T, boxes *sandbox.KubeBoxes) []string {
	t.Helper()
	r.mu.Lock()
	r.asked = nil
	r.mu.Unlock()
	if _, err := boxes.Meter(t.Context(), r); err != nil {
		t.Fatalf("Meter: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

// A BOX WHOSE NODE LEFT THE FLEET IS ENDED BY THE METER once the node has been
// gone for the host grace and four polls, by the API server's clock, and
// deleted by its UID. A node back in the meantime starts its
// absence over; a node the roster cannot answer for is not judged; a box of
// another fleet (whose node may share a name) and this node's own are never
// judged; and each node is asked about once a pass however many boxes it has.
//
// Mutation: sweep at the host grace alone, judge an unanswered node absent,
// keep the absence across a return, or judge another fleet's box, and this
// fails.
func TestABoxWhoseNodeLeftTheFleetIsEndedByTheMeter(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	gone := []string{"box-0000000000d1", "box-0000000000d2"}
	for _, name := range gone {
		f.boxPod(t, name, "f1eet/node-gone")
	}
	f.boxPod(t, "box-0000000000d3", "f1eet/node-back")
	f.boxPod(t, "box-0000000000d4", "0ther/node-gone")
	f.boxPod(t, "box-0000000000d5", "f1eet/node-1")
	r := &roster{present: map[string]bool{}, now: f.cluster.Now}
	after := time.Minute + 4*sandbox.DefaultPollInterval // the fixture's host grace and four polls

	if asked := r.pass(t, f.boxes); !slices.Equal(asked, []string{"node-back", "node-gone"}) {
		t.Fatalf("the pass asked the roster about %v, want each of this fleet's other nodes once", asked)
	}
	f.cluster.Advance(after / 2)
	r.present["node-back"] = true
	r.pass(t, f.boxes)
	r.present["node-back"] = false
	f.cluster.Advance(after/2 - time.Second)
	r.pass(t, f.boxes)
	r.fail = true
	f.cluster.Advance(2 * time.Second)
	r.pass(t, f.boxes)
	if pods := f.cluster.Pods(); len(pods) != 5 {
		t.Fatalf("pods %v left before any node was judged gone for long enough, want all five", pods)
	}

	r.fail = false
	r.pass(t, f.boxes)
	held := f.cluster.Pods()
	for _, name := range gone {
		if slices.Contains(held, name) {
			t.Errorf("box %s of a node gone for %s is still held", name, after+time.Second)
		}
		if uid, _ := f.cluster.DeletedBy(name); uid != "uid-"+name {
			t.Errorf("box %s was deleted with UID precondition %q, want its own", name, uid)
		}
	}
	for _, name := range []string{"box-0000000000d3", "box-0000000000d4", "box-0000000000d5"} {
		if !slices.Contains(held, name) {
			t.Errorf("box %s was swept, want it kept: its node came back, is of another fleet, or is this one",
				name)
		}
	}
}

// A SWEPT BOX'S PEAKS ARE KEPT FOR ITS SEAT, as any ended box's are.
//
// Mutation: retire a swept box without its peaks, and this fails.
func TestASweptBoxsPeaksAreKeptForItsSeat(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	gone := f.engineOf(t, "f1eet/node-gone", f.uses)
	seat := "5ea7d8a4-6c8e-4e8e-9f3a-0123456789ab"
	box, err := gone.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-s", Seat: seat})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.cluster.Advance(time.Second)
	f.cluster.SetMetrics(box.ID(), "1200m", "3000Mi", 15*time.Second)
	r := &roster{present: map[string]bool{}, now: f.cluster.Now}
	r.pass(t, f.boxes)
	f.cluster.Advance(time.Minute + 4*sandbox.DefaultPollInterval)
	r.pass(t, f.boxes)
	if _, held := f.cluster.Pod(box.ID()); held {
		t.Fatal("the abandoned box is still held")
	}
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: seat}); cpu != "1400m" || memory != "3456Mi" {
		t.Errorf("the seat's next box requests %s and %s, want the swept box's peaks grown by the margin",
			cpu, memory)
	}
}
