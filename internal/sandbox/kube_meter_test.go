package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// meterStart is the stand-in cluster's clock as each meter test begins.
var meterStart = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// newMeter is a fixture whose cluster's clock is meterStart.
func newMeter(t *testing.T) *kubeFixture {
	t.Helper()
	f := newKube(t)
	f.cluster.SetNow(meterStart)
	return f
}

// boxPod makes a box pod named name, as the engine of the node named owner
// ("<fleet>/<node>") makes one, and starts it now.
func (f *kubeFixture) boxPod(t *testing.T, name, owner string) {
	t.Helper()
	f.cluster.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: kubeNamespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "crewlet",
			"app.kubernetes.io/component": "box", "crewlet.ai/box-owner": owner, "crewlet.ai/box-for": "run"},
		Annotations: map[string]string{"crewlet.ai/box-owner": owner},
	}})
	f.cluster.Ready(name)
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
	if _, err := boxes.Meter(t.Context(), nil); err != nil {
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
	f.cluster.Advance(time.Minute)
	meter(t, f.boxes)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != 60_000 {
		t.Fatalf("after a minute, twice metered, box time = %d ms; want 60000", got)
	}
	f.cluster.Advance(40 * time.Second)
	f.cluster.End("box-00000000000a", corev1.PodSucceeded, "Completed")
	f.cluster.Advance(30 * time.Minute)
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
	f.cluster.Advance(40 * time.Minute)
	f.cluster.End("box-00000000000b", corev1.PodFailed, "Error")
	f.cluster.Advance(10 * time.Minute)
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
	f.cluster.Advance(time.Minute)
	// The default size is 500m and 1024Mi, the ceiling 2000m and 4096Mi.
	f.cluster.SetMetrics("box-00000000000c", "1500m", "2048Mi", 15*time.Second)
	meter(t, f.boxes)
	meter(t, f.boxes)
	want := coord.BoxMeterFigures{BoxMS: 60_000, CPUMilliMS: 1000 * 15_000, MemoryMiBMS: 1024 * 15_000}
	if got := f.totals(t); got != want {
		t.Fatalf("after one sample metered twice = %+v; want %+v", got, want)
	}
	f.cluster.Advance(15 * time.Second)
	f.cluster.SetMetrics("box-00000000000c", "5", "300Mi", 15*time.Second)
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
	f.cluster.Advance(30 * time.Second)
	f.cluster.SetMetrics("box-00000000000d", "1500m", "1024Mi", 15*time.Second)
	meter(t, f.boxes)
	charged := f.totals(t).CPUMilliMS
	if charged != 1000*15_000 {
		t.Fatalf("the first sample charged %d; want 15000000", charged)
	}
	f.cluster.RefuseMetrics(http.StatusNotFound)
	f.cluster.Advance(5 * time.Minute)
	meter(t, f.boxes)
	got := f.totals(t)
	if got.CPUMilliMS != charged || got.BoxMS != 330_000 {
		t.Fatalf("with no metrics served = %+v; want CPU still at %d and box time at 330000", got, charged)
	}
	f.cluster.RefuseMetrics(0)
	f.cluster.SetMetrics("box-00000000000d", "1500m", "1024Mi", 15*time.Second)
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
	f.cluster.Advance(30 * time.Second)
	f.cluster.SetMetrics("box-0000000000e1", "1500m", "1024Mi", 15*time.Second)
	meter(t, f.engineOf(t, "f1eet/node-a", f.uses))
	first := f.totals(t)

	restarted := f.engineOf(t, "f1eet/node-a", f.uses)
	meter(t, restarted)
	if got := f.totals(t); got != first {
		t.Fatalf("a restarted node's pass at the same instant = %+v; want %+v", got, first)
	}
	f.cluster.Advance(15 * time.Second)
	f.cluster.SetMetrics("box-0000000000e1", "1500m", "1024Mi", 15*time.Second)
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
	f.cluster.Advance(20 * time.Second)
	if err := f.boxes.Kill(t.Context(), "box-0000000000f1"); err != nil {
		t.Fatal(err)
	}
	if _, held := f.cluster.Pod("box-0000000000f1"); held {
		t.Fatal("the killed box's pod is still held")
	}
	if got := f.totals(t).BoxMS; got != 20_000 {
		t.Fatalf("a killed box counts %d ms; want 20000", got)
	}
	meter(t, f.boxes)
	f.cluster.Advance(coord.BoxMeterRetention)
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
	f.cluster.Advance(time.Minute)
	f.cluster.End(box.ID(), corev1.PodSucceeded, "Completed")
	if _, err := own.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Attach of an ended pod = %v; want gone", err)
	}
	if _, held := f.cluster.Pod(box.ID()); !held {
		t.Fatal("an ended pod whose end could not be counted was deleted")
	}
	refusing.ok = true
	if _, err := own.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Attach of an ended pod = %v; want gone", err)
	}
	if _, held := f.cluster.Pod(box.ID()); held {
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

// gatedMeters holds the first shard read of a meter pass until release, as a
// pass that stalls once it listed the pods (a slow API server or store, a
// paused process).
type gatedMeters struct {
	*memory.Fleet
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (g *gatedMeters) BoxMeterShard(ctx context.Context, shard int) (coord.BoxMeterShard, error) {
	g.once.Do(func() { close(g.entered); <-g.release })
	return g.Fleet.BoxMeterShard(ctx, shard)
}

// stalledPass starts a pass of another node's meter that lists the pods now
// and stalls before it writes; finish lets it write and waits for it.
func (f *kubeFixture) stalledPass(t *testing.T) (finish func()) {
	t.Helper()
	g := &gatedMeters{Fleet: f.uses, entered: make(chan struct{}), release: make(chan struct{})}
	stale := f.engineOf(t, "f1eet/node-b", g)
	done := make(chan error, 1)
	go func() {
		_, err := stale.Meter(context.Background(), nil)
		done <- err
	}()
	<-g.entered
	return func() {
		t.Helper()
		close(g.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// namesInShard is n box pod names whose UIDs, as the stand-in cluster gives
// them, file in shard.
func namesInShard(shard, n int) []string {
	var out []string
	for i := 0; len(out) < n; i++ {
		name := fmt.Sprintf("box-%012x", i)
		if coord.BoxMeterShardOf("uid-"+name) == shard {
			out = append(out, name)
		}
	}
	return out
}

// A STALE PASS FILES NO FOLDED BOX: a pass that read the pods before a box was
// deleted, and writes only after the box was folded, counts it no second time.
//
// Mutation: let a stale pass file a box, and this fails.
func TestAStalePassFilesNoFoldedBox(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000a1", "node-a")
	f.cluster.Advance(10 * time.Minute)
	meter(t, f.boxes)
	finish := f.stalledPass(t)

	f.cluster.Delete("box-0000000000a1")
	f.cluster.Advance(15 * time.Second)
	meter(t, f.boxes)
	f.cluster.Advance(coord.BoxMeterRetention)
	meter(t, f.boxes)
	folded := f.totals(t).BoxMS
	finish()
	if got := f.totals(t).BoxMS; got != folded {
		t.Fatalf("the stale pass raised box time from %d to %d ms: the folded box is counted twice", folded, got)
	}
}

// A FULL SHARD FOLDS NO BOX EARLY: the box it has no room for waits uncounted
// until a gone box is folded at the retention, and a pass overlapping the
// next one counts no killed box twice.
//
// Mutation: fold gone boxes early to make room, or let an overlapping pass
// file a box, and this fails.
func TestAFullShardFoldsNoBoxEarly(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	names := namesInShard(0, coord.MaxBoxMeterBoxes+1)
	for _, n := range names[:coord.MaxBoxMeterBoxes] {
		f.boxPod(t, n, "node-a")
	}
	f.cluster.Advance(10 * time.Minute)
	meter(t, f.boxes)
	finish := f.stalledPass(t)

	for _, n := range names[:2] {
		if err := f.boxes.Kill(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
	f.boxPod(t, names[coord.MaxBoxMeterBoxes], "node-a")
	f.cluster.Advance(15 * time.Second)
	meter(t, f.boxes)
	f.cluster.Advance(15 * time.Second)
	meter(t, f.boxes)
	settled := f.totals(t).BoxMS
	finish()
	if got := f.totals(t).BoxMS; got != settled {
		t.Fatalf("the overlapping pass raised box time from %d to %d ms: a killed box is counted twice", settled, got)
	}
	// The shard's other boxes ran 10.5 minutes and the two killed 10; the new
	// one is not filed until the killed ones fold.
	running := int64(coord.MaxBoxMeterBoxes - 2)
	want := running*630_000 + 2*600_000
	if settled != want {
		t.Fatalf("box time = %d ms; want %d, the new box uncounted", settled, want)
	}
	f.cluster.Advance(coord.BoxMeterRetention)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != want+running*coord.BoxMeterRetention.Milliseconds()+330_000 {
		t.Fatalf("once the killed boxes folded, box time = %d ms; want the new box's 330000 ms counted", got)
	}
}

// AN ENDED POD NO NODE REMOVES IS REMOVED BY THE METER once it is counted and
// its grace has passed, by its UID; one the meter could not file stays.
//
// Mutation: delete an ended pod before its grace or before it is filed, or
// without its UID, and this fails.
func TestTheMeterRemovesAnEndedPodItsNodeLeft(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000b1", "node-gone")
	f.cluster.Advance(time.Minute)
	f.cluster.End("box-0000000000b1", corev1.PodSucceeded, "Completed")
	f.cluster.Advance(sandbox.KubeEndedGrace - time.Second)
	meter(t, f.boxes)
	if _, held := f.cluster.Pod("box-0000000000b1"); !held {
		t.Fatal("an ended pod was removed within its grace")
	}
	f.cluster.Advance(2 * time.Second)
	meter(t, f.boxes)
	if _, held := f.cluster.Pod("box-0000000000b1"); held {
		t.Fatal("an ended pod past its grace, counted, is still held")
	}
	if uid, _ := f.cluster.DeletedBy("box-0000000000b1"); uid != "uid-box-0000000000b1" {
		t.Fatalf("the ended pod was deleted with UID precondition %q; want its own", uid)
	}
	if got := f.totals(t).BoxMS; got != 60_000 {
		t.Fatalf("the removed pod counts %d ms; want its 60000", got)
	}

	names := namesInShard(1, coord.MaxBoxMeterBoxes+1)
	for _, n := range names[:coord.MaxBoxMeterBoxes] {
		f.boxPod(t, n, "node-a")
	}
	f.cluster.Advance(time.Second)
	meter(t, f.boxes)
	unfiled := names[coord.MaxBoxMeterBoxes]
	f.boxPod(t, unfiled, "node-gone")
	f.cluster.Advance(time.Minute)
	f.cluster.End(unfiled, corev1.PodFailed, "Error")
	f.cluster.Advance(sandbox.KubeEndedGrace + time.Minute)
	meter(t, f.boxes)
	if _, held := f.cluster.Pod(unfiled); !held {
		t.Fatal("an ended pod a full shard could not file was removed uncounted")
	}
}

// AN ENDED POD'S END IS ITS RECORD'S: the earlier of its finish and its
// deletion, and none past what was counted where its record says no end.
//
// Mutation: count a deleting pod to its finish past its deletion, or an
// ended pod with no end to the meter's time, and this fails.
func TestAnEndedPodsEndIsWhatItsRecordSays(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000c1", "node-a")
	f.boxPod(t, "box-0000000000c2", "node-a")
	f.cluster.Advance(time.Minute)
	meter(t, f.boxes)
	deletedAt := metav1.NewTime(f.cluster.Now())
	f.cluster.SetPod("box-0000000000c1", func(p *corev1.Pod) {
		p.Finalizers = []string{"example.com/hold"}
		p.DeletionTimestamp = &deletedAt
	})
	f.cluster.Advance(30 * time.Second)
	f.cluster.End("box-0000000000c1", corev1.PodSucceeded, "Completed")
	f.cluster.SetPod("box-0000000000c2", func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodFailed
		p.Status.Conditions, p.Status.ContainerStatuses = nil, nil
	})
	f.cluster.Advance(time.Minute)
	meter(t, f.boxes)
	if got := f.totals(t).BoxMS; got != 2*60_000 {
		t.Fatalf("box time = %d ms; want each box's 60000: one to its deletion, one as counted", got)
	}
}
