package sandbox_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// meterStart is the stand-in API server's clock as each meter test begins.
var meterStart = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// newMeter is a fixture whose API server's clock is meterStart.
func newMeter(t *testing.T) *kubeFixture {
	t.Helper()
	f := newKube(t)
	f.api.SetNow(meterStart)
	return f
}

// boxPod makes a box pod named name, as any node's engine makes one, and
// starts it now.
func (f *kubeFixture) boxPod(t *testing.T, name, owner string) {
	t.Helper()
	_, err := f.api.Client(t).CreatePod(t.Context(), kubeNamespace, &kubeapi.Pod{Metadata: kubeapi.ObjectMeta{
		Name: name, Labels: map[string]string{"app.kubernetes.io/managed-by": "crewlet",
			"app.kubernetes.io/component": "box", "crewlet.ai/box-owner": owner, "crewlet.ai/box-for": "run"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.api.Ready(name, "10.0.0.9")
}

// totals is every box's figures the fixture's store holds.
func (f *kubeFixture) totals(t *testing.T) coord.BoxMeterFigures {
	t.Helper()
	got, err := coord.BoxMeterTotals(t.Context(), f.uses)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func meter(t *testing.T, boxes *sandbox.KubeBoxes) {
	t.Helper()
	if err := boxes.Meter(t.Context()); err != nil {
		t.Fatalf("Meter: %v", err)
	}
}

// BOX TIME IS READ OFF THE POD'S OWN RECORD AND COUNTED ONCE: a pass run again
// counts nothing again, a running box counts to the API server's time, and an
// ended one to its container's finish, however late the meter reads it.
//
// Mutation: add a pass's elapsed time rather than raise to the record's span,
// or count an ended pod to the meter's time, and this fails.
func TestBoxTimeIsReadOffThePodsRecordOnce(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-00000000000a", "node-a")
	f.api.Advance(time.Minute)
	meter(t, f.boxes)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != 60_000 {
		t.Fatalf("after a minute, twice metered, box time = %d ms; want 60000", got)
	}
	f.api.Advance(40 * time.Second)
	f.api.End("box-00000000000a", kubeapi.PodSucceeded)
	f.api.Advance(30 * time.Minute)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != 100_000 {
		t.Fatalf("an ended box read half an hour late counts %d ms; want its 100000", got)
	}
}

// A BOX THAT RAN WHILE NO METER DID IS COUNTED IN FULL from its pod's record,
// which waits for the engine.
func TestABoxThatRanWhileNoMeterDidIsCountedInFull(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-00000000000b", "node-a")
	f.api.Advance(40 * time.Minute)
	f.api.End("box-00000000000b", kubeapi.PodFailed)
	f.api.Advance(10 * time.Minute)
	meter(t, f.engine(t))
	if got := f.totals(t).BoxMS; got != 40*60_000 {
		t.Fatalf("box time = %d ms; want the 40 minutes its record states", got)
	}
}

// CPU AND MEMORY ARE CHARGED ABOVE THE DEFAULT SIZE, once per sample over its
// window, each held to the ceiling the pod cannot pass.
//
// Mutation: charge a sample twice, charge the default size, or skip the
// ceiling, and this fails.
func TestCPUAndMemoryAreChargedAboveTheDefaultOncePerSample(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-00000000000c", "node-a")
	f.api.Advance(time.Minute)
	// The default size is 500m and 1024Mi, the ceiling 2000m and 4096Mi.
	f.api.SetMetrics("box-00000000000c", "1500m", "2048Mi", 15*time.Second)
	meter(t, f.boxes)
	meter(t, f.boxes)
	want := coord.BoxMeterFigures{BoxMS: 60_000, CPUMilliMS: 1000 * 15_000, MemoryMiBMS: 1024 * 15_000}
	if got := f.totals(t); got != want {
		t.Fatalf("after one sample metered twice = %+v; want %+v", got, want)
	}
	f.api.Advance(15 * time.Second)
	f.api.SetMetrics("box-00000000000c", "5", "300Mi", 15*time.Second)
	meter(t, f.boxes)
	want.BoxMS, want.CPUMilliMS = 75_000, want.CPUMilliMS+1500*15_000
	if got := f.totals(t); got != want {
		t.Fatalf("a sample past the ceiling and under the default memory = %+v; want %+v", got, want)
	}
}

// NO READING, NO CHARGE: while the cluster serves no pod metrics the CPU and
// memory figures stay still and box time goes on, and a sample after a gap is
// charged over its own window only.
//
// Mutation: charge the gap since the last sample, or stop box time with the
// metrics, and this fails.
func TestAMissedReadingIsNotCharged(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-00000000000d", "node-a")
	f.api.Advance(30 * time.Second)
	f.api.SetMetrics("box-00000000000d", "1500m", "1024Mi", 15*time.Second)
	meter(t, f.boxes)
	charged := f.totals(t).CPUMilliMS
	if charged != 1000*15_000 {
		t.Fatalf("the first sample charged %d; want 15000000", charged)
	}
	f.api.RefuseMetrics(http.StatusNotFound)
	f.api.Advance(5 * time.Minute)
	meter(t, f.boxes)
	got := f.totals(t)
	if got.CPUMilliMS != charged || got.BoxMS != 330_000 {
		t.Fatalf("with no metrics served = %+v; want CPU still at %d and box time at 330000", got, charged)
	}
	f.api.RefuseMetrics(0)
	f.api.SetMetrics("box-00000000000d", "1500m", "1024Mi", 15*time.Second)
	meter(t, f.boxes)
	if got := f.totals(t).CPUMilliMS; got != 2*charged {
		t.Fatalf("a sample after a five-minute gap charged %d in all; want %d (its own window only)", got, 2*charged)
	}
}

// EVERY BOX IS COUNTED ONCE ACROSS A RESTART AND A MOVE OF THE DUTY: another
// node's meter, or this node's after a restart, counts every node's boxes and
// charges no sample or second the first already counted.
//
// Mutation: list only the meter's own node's boxes, or keep what was counted
// in memory rather than the store, and this fails.
func TestEveryBoxIsCountedOnceAcrossARestartAndANodeChange(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000e1", "node-a")
	f.boxPod(t, "box-0000000000e2", "node-b")
	f.api.Advance(30 * time.Second)
	f.api.SetMetrics("box-0000000000e1", "1500m", "1024Mi", 15*time.Second)
	meter(t, f.engineOf(t, "f1eet/node-a", f.uses))
	first := f.totals(t)

	restarted := f.engineOf(t, "f1eet/node-a", f.uses)
	meter(t, restarted)
	if got := f.totals(t); got != first {
		t.Fatalf("a restarted node's pass at the same instant = %+v; want %+v", got, first)
	}
	f.api.Advance(15 * time.Second)
	f.api.SetMetrics("box-0000000000e1", "1500m", "1024Mi", 15*time.Second)
	moved := f.engineOf(t, "f1eet/node-b", f.uses)
	meter(t, moved)
	meter(t, restarted) // the old holder's last pass, as the duty moves
	want := coord.BoxMeterFigures{BoxMS: 2 * 45_000, CPUMilliMS: 2 * 1000 * 15_000}
	if got := f.totals(t); got != want {
		t.Fatalf("after the duty moved = %+v; want %+v", got, want)
	}
}

// AN ENDED BOX IS COUNTED IN FULL BEFORE ITS POD GOES: a kill counts to the
// API server's time with no meter pass between, the gone box stays counted,
// and a pod whose end cannot be counted is kept.
//
// Mutation: delete before counting, or drop a gone box's figures, and this
// fails.
func TestAnEndedBoxIsCountedBeforeItsPodGoes(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000f1", "node-a")
	f.api.Advance(20 * time.Second)
	if err := f.boxes.Kill(t.Context(), "box-0000000000f1"); err != nil {
		t.Fatal(err)
	}
	if _, held := f.api.Pod("box-0000000000f1"); held {
		t.Fatal("the killed box's pod is still held")
	}
	if got := f.totals(t).BoxMS; got != 20_000 {
		t.Fatalf("a killed box counts %d ms; want 20000", got)
	}
	meter(t, f.boxes)
	f.api.Advance(coord.BoxMeterRetention)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != 20_000 {
		t.Fatalf("once folded the gone box counts %d ms; want 20000", got)
	}

	refusing := &refusingMeters{Fleet: f.uses}
	own := f.engineOf(t, "f1eet/node-1", refusing)
	box, err := own.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-m"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.api.Advance(time.Minute)
	f.api.End(box.ID(), kubeapi.PodSucceeded)
	if _, err := own.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Attach of an ended pod = %v; want gone", err)
	}
	if _, held := f.api.Pod(box.ID()); !held {
		t.Fatal("an ended pod whose end could not be counted was deleted")
	}
	refusing.ok = true
	if _, err := own.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Attach of an ended pod = %v; want gone", err)
	}
	if _, held := f.api.Pod(box.ID()); held {
		t.Fatal("an ended pod counted in full was kept")
	}
	if got := f.totals(t).BoxMS; got != 20_000+60_000 {
		t.Fatalf("box time = %d ms; want the killed box's 20000 and the ended one's 60000", got)
	}
}

// refusingMeters is a fleet store whose box meter refuses every write until ok.
type refusingMeters struct {
	*memory.Fleet
	ok bool
}

func (r *refusingMeters) PutBoxMeterShard(ctx context.Context, s coord.BoxMeterShard) (coord.BoxMeterShard, bool, error) {
	if !r.ok {
		return coord.BoxMeterShard{}, false, coord.ErrUnavailable
	}
	return r.Fleet.PutBoxMeterShard(ctx, s)
}
