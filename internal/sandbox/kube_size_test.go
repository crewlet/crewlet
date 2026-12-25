package sandbox_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// use has one meter pass of boxes read a sample of box using cpu millicores
// and memory MiB, a second after the last; nothing where both are zero.
func (f *kubeFixture) use(t *testing.T, boxes *sandbox.KubeBoxes, box sandbox.Sandbox, cpu, memory int64) {
	t.Helper()
	if cpu == 0 && memory == 0 {
		return
	}
	f.cluster.Advance(time.Second)
	f.cluster.SetMetrics(box.ID(), strconv.FormatInt(cpu, 10)+"m", strconv.FormatInt(memory, 10)+"Mi",
		15*time.Second)
	if _, err := boxes.Meter(t.Context(), nil); err != nil {
		t.Fatalf("Meter: %v", err)
	}
	f.cluster.ClearMetrics()
}

// millis and mebis are q as the cases write a request: "500m", "1024Mi".
func millis(q resource.Quantity) string { return strconv.FormatInt(q.MilliValue(), 10) + "m" }
func mebis(q resource.Quantity) string  { return strconv.FormatInt(q.Value()>>20, 10) + "Mi" }

// requested is what box's pod requests.
func (f *kubeFixture) requested(t *testing.T, box sandbox.Sandbox) (cpu, memory string) {
	t.Helper()
	pod, ok := f.cluster.Pod(box.ID())
	if !ok {
		t.Fatalf("no pod named %s", box.ID())
	}
	r := pod.Spec.Containers[0].Resources
	if millis(*r.Limits.Cpu()) != "2000m" || mebis(*r.Limits.Memory()) != "4096Mi" {
		t.Errorf("the pod's limits = %v, want the ceiling", r.Limits)
	}
	return millis(*r.Requests.Cpu()), mebis(*r.Requests.Memory())
}

// runBox makes a box for seat's run, has the meter find it used cpu and
// memory, and ends it.
func (f *kubeFixture) runBox(t *testing.T, boxes *sandbox.KubeBoxes, seat uuid.UUID, cpu, memory int64) {
	t.Helper()
	ctx := t.Context()
	box, err := boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: uuid.NewString(),
		Seat: seat.String()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.use(t, boxes, box, cpu, memory)
	if err := box.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// next is what the next box of seat requests.
func (f *kubeFixture) next(t *testing.T, boxes *sandbox.KubeBoxes, spec sandbox.Spec) (cpu, memory string) {
	t.Helper()
	spec.Placement = sandbox.Kubernetes
	if spec.Check == "" {
		spec.TurnID = uuid.NewString()
	}
	box, err := boxes.Create(t.Context(), spec)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return f.requested(t, box)
}

// A KUBERNETES BOX ASKS FOR WHAT ITS SEAT'S BOXES USED: its first box the
// default size, each next one the most its last boxes used, plus the margin and
// rounded up to its step, held within the default size and the ceiling, CPU
// and memory each on its own. Another seat and a check ask the default, a box
// nothing was read of keeps the seat's size, and another node of the fleet asks
// the same.
//
// Mutation: request the default whatever the seat used, size a check by its
// seat, drop the clamp at either end, or keep a box nothing was read of as a
// box that used nothing, and this fails.
func TestAKubernetesBoxAsksWhatItsSeatsBoxesUsed(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	swe, qa, tiny := uuid.New(), uuid.New(), uuid.New()
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: swe.String()}); cpu != "500m" || memory != "1024Mi" {
		t.Fatalf("a seat's first box requests %s and %s, want the default size", cpu, memory)
	}

	f.runBox(t, f.boxes, swe, 1200, 3000)
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: swe.String()}); cpu != "1400m" || memory != "3456Mi" {
		t.Fatalf("after a box used 1200m and 3000 MiB the next requests %s and %s, want 1400m and 3456Mi", cpu, memory)
	}
	other := f.engine(t)
	if cpu, memory := f.next(t, other, sandbox.Spec{Seat: swe.String()}); cpu != "1400m" || memory != "3456Mi" {
		t.Errorf("another node asks %s and %s for the seat's next box, want what this node asks", cpu, memory)
	}
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: qa.String()}); cpu != "500m" || memory != "1024Mi" {
		t.Errorf("another seat's box requests %s and %s, want the default size", cpu, memory)
	}
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Check: "check-1", Seat: swe.String()}); cpu != "500m" ||
		memory != "1024Mi" {
		t.Errorf("a check's box requests %s and %s, want the default size", cpu, memory)
	}

	f.runBox(t, f.boxes, swe, 100, 4000)
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: swe.String()}); cpu != "1400m" || memory != "4096Mi" {
		t.Fatalf("after a box used 4000 MiB the next requests %s and %s, want the earlier box's CPU and the "+
			"ceiling's memory", cpu, memory)
	}
	f.runBox(t, f.boxes, swe, 0, 0)
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: swe.String()}); cpu != "1400m" || memory != "4096Mi" {
		t.Errorf("after a box nothing was read of the next requests %s and %s, want the last size", cpu, memory)
	}
	if kept, _, _ := f.uses.SeatBoxUse(t.Context(), swe); len(kept.Boxes) != 2 {
		t.Errorf("the seat keeps %d boxes, want the two that were read", len(kept.Boxes))
	}

	f.runBox(t, f.boxes, tiny, 10, 100)
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: tiny.String()}); cpu != "500m" || memory != "1024Mi" {
		t.Errorf("after a box used almost nothing the next requests %s and %s, want the default size", cpu, memory)
	}
}

// A BOX ANOTHER ENGINE MADE IS SIZED FOR ITS SEAT ALL THE SAME: the seat rides
// the pod and the peaks ride the fleet's box meter, so an engine that
// restarted keeps the most each sample said the box used, CPU and memory
// each from the sample that read it highest.
//
// Mutation: keep the seat in the making engine's memory alone, keep the last
// sample rather than the peaks, or keep the peaks in memory, and this fails.
func TestABoxAnotherEngineMadeIsSizedForItsSeat(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	seat := uuid.New()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-r", Seat: seat.String()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if pod, _ := f.cluster.Pod(box.ID()); pod.Annotations["crewlet.ai/box-seat"] != seat.String() {
		t.Fatalf("the pod's annotations = %v, want its seat named", pod.Annotations)
	}
	f.use(t, f.boxes, box, 1, 2000)
	restarted := f.engine(t)
	f.use(t, restarted, box, 900, 1500)
	if err := restarted.Kill(ctx, box.ID()); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if cpu, memory := f.next(t, restarted, sandbox.Spec{Seat: seat.String()}); cpu != "1100m" || memory != "2304Mi" {
		t.Errorf("the seat's next box requests %s and %s, want the first sample's memory and the second's CPU",
			cpu, memory)
	}
}

// A BOX THE KERNEL ENDED FOR ITS MEMORY SAYS IT REACHED ITS CEILING, naming
// the setting, on every reach while its pod is held (here, while its end
// cannot be counted), and the seat's next box asks for the whole ceiling,
// kept once for the one box as its pod goes.
//
// Mutation: say the pod's end without its memory, let a deletion hide it, or
// keep the box's use on every reach, and this fails.
func TestABoxTheKernelEndedForItsMemorySaysItReachedItsCeiling(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	refusing := &refusingMeters{Fleet: f.uses}
	f.boxes = f.engineOf(t, "f1eet/node-1", refusing)
	ctx := t.Context()
	seat := uuid.New()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-o", Seat: seat.String()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.cluster.SetPod(box.ID(), func(p *corev1.Pod) {
		ended := p.Status.StartTime.Add(time.Minute)
		p.Status.Phase = corev1.PodFailed
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "box", State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137,
				FinishedAt: metav1.NewTime(ended)}}}}
	})
	f.cluster.Advance(2 * time.Minute)
	for i := range 3 {
		refusing.ok = i == 2
		_, err := f.boxes.Attach(ctx, box.ID())
		if !errors.Is(err, sandbox.ErrBoxGone) || !errors.Is(err, sandbox.ErrBoxOutOfMemory) ||
			!strings.Contains(err.Error(), "memory ceiling of 4096 MiB (providers.sandbox.kubernetes.ceiling)") {
			t.Fatalf("Attach of a box the kernel ended for its memory = %v, want it gone at its ceiling", err)
		}
		if _, held := f.cluster.Pod(box.ID()); held != (i < 2) {
			t.Fatalf("reach %d: the pod held = %v, want it held until its end is counted", i, held)
		}
	}
	if kept, _, _ := f.uses.SeatBoxUse(ctx, seat); len(kept.Boxes) != 1 || kept.Boxes[0].MemoryMiB != 4096 {
		t.Fatalf("the seat keeps %+v, want the one box at its whole ceiling", kept.Boxes)
	}
	if _, memory := f.next(t, f.engine(t), sandbox.Spec{Seat: seat.String()}); memory != "4096Mi" {
		t.Errorf("the seat's next box requests %s of memory, want the ceiling", memory)
	}
}

// A LEARNED SIZE THE CLUSTER DOES NOT GRANT IS ASKED FOR AT THE DEFAULT, once:
// where a quota has no room for it, or no node takes its pod within the start
// budget, the box starts at the default size and the ungranted pod is gone.
// The seat's next box on that node starts at the default with no attempt at
// the learned size, though the cluster would now grant it, while another node
// asks for it. Where the default is not granted either, the run's words name
// both, a box at the default is not asked for again, and a quota that had
// room for neither leaves the seat's next box at its learned size.
//
// Mutation: hold the run on the learned size, ask again for a box already at
// the default, keep the ungranted pod, note no refusal, or note a quota's
// refusal of both sizes, and this fails.
func TestALearnedSizeTheClusterDoesNotGrantIsAskedForAtTheDefault(t *testing.T) {
	t.Parallel()
	for name, arm := range map[string]func(t *testing.T, f *kubeFixture){
		"a quota with no room for it": func(_ *testing.T, f *kubeFixture) { f.cluster.SetRequestsMemoryMiB(2048) },
		"no node that takes it": func(_ *testing.T, f *kubeFixture) {
			f.start = func(pod corev1.Pod, _ corev1.Secret) {
				if mebis(*pod.Spec.Containers[0].Resources.Requests.Memory()) == "1024Mi" {
					f.cluster.Ready(pod.Name)
					return
				}
				f.cluster.SetPod(pod.Name, func(p *corev1.Pod) {
					p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled,
						Status: corev1.ConditionFalse}}
				})
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// ON A BUBBLE'S CLOCK the start budget runs out for the pod no node takes and for
			// no other, however slow the machine.
			synctest.Test(t, func(t *testing.T) {
				f := newKube(t)
				seat := uuid.New()
				f.runBox(t, f.boxes, seat, 1200, 3000)
				arm(t, f)
				f.boxes = f.engine(t)
				box, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-g",
					Seat: seat.String()})
				if err != nil {
					t.Fatalf("Create = %v, want the box at the default size", err)
				}
				if cpu, memory := f.requested(t, box); cpu != "500m" || memory != "1024Mi" {
					t.Errorf("the box requests %s and %s, want the default size", cpu, memory)
				}
				if pods := f.cluster.Pods(); len(pods) != 1 || pods[0] != box.ID() {
					t.Errorf("the namespace holds pods %v, want the box's alone", pods)
				}

				f.mu.Lock()
				f.start = nil
				f.mu.Unlock()
				f.cluster.SetRequestsMemoryMiB(0)
				if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: seat.String()}); cpu != "500m" || memory != "1024Mi" {
					t.Errorf("the seat's next box on this node requests %s and %s, want the default", cpu, memory)
				}
				if cpu, memory := f.next(t, f.engine(t), sandbox.Spec{Seat: seat.String()}); cpu != "1400m" || memory != "3456Mi" {
					t.Errorf("the seat's box on another node requests %s and %s, want its learned size", cpu, memory)
				}
			})
		})
	}

	f := newKube(t)
	seat := uuid.New()
	f.runBox(t, f.boxes, seat, 1200, 3000)
	f.cluster.SetRequestsMemoryMiB(512)
	_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-h",
		Seat: seat.String()})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable ||
		!strings.Contains(err.Error(), "learned size of 1400m CPU and 3456 MiB") ||
		!strings.Contains(err.Error(), "no room") {
		t.Errorf("Create with no room for either size = %v (%s), want a wait naming the learned size", err, why)
	}
	_, err = f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-i",
		Seat: uuid.NewString()})
	if err == nil || strings.Contains(err.Error(), "learned size") {
		t.Errorf("Create of a box at the default with no room = %v, want the wait for room alone", err)
	}
	f.cluster.SetRequestsMemoryMiB(0)
	if cpu, memory := f.next(t, f.boxes, sandbox.Spec{Seat: seat.String()}); cpu != "1400m" || memory != "3456Mi" {
		t.Errorf("after a quota with room for neither size, the seat's next box requests %s and %s, "+
			"want its learned size", cpu, memory)
	}
}

// A BOX THE KERNEL ENDED FOR ITS MEMORY IS KEPT BY AN ENGINE THAT DID NOT MAKE
// IT: a node that restarted finds the pod ended, its seat named on it, and
// keeps the whole memory ceiling for that seat.
//
// Mutation: keep nothing for an ended pod this engine holds no remote of, and
// this fails.
func TestABoxTheKernelEndedForItsMemoryIsKeptByAnEngineThatDidNotMakeIt(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	seat := uuid.New()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-k", Seat: seat.String()})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.cluster.SetPod(box.ID(), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodFailed
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "box", State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}}
	})
	if _, err := f.engine(t).Attach(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxOutOfMemory) {
		t.Fatalf("Attach from a restarted engine = %v, want the box gone at its ceiling", err)
	}
	if kept, _, _ := f.uses.SeatBoxUse(ctx, seat); len(kept.Boxes) != 1 || kept.Boxes[0].MemoryMiB != 4096 {
		t.Errorf("the seat keeps %+v, want the one box at its whole ceiling", kept.Boxes)
	}
}
