package sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The labels a home's claim is found by ([sandbox.KubeHomes]).
const keptLabel, keptBoxLabel = "crewlet.ai/kept", "crewlet.ai/kept-box"

// whileBroken answers verb on resource with answer until the function it
// returns is called.
func whileBroken(f *kubeFixture, verb, resource string, answer error) (repair func()) {
	var repaired atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor(verb, resource,
		func(k8stesting.Action) (bool, runtime.Object, error) { return !repaired.Load(), nil, answer })
	return func() { repaired.Store(true) }
}

// whileStarting leaves each pod not ready and runs do once its start waits for it, its
// claim its own by then, until the function it returns is called.
func whileStarting(f *kubeFixture, do func()) (repair func()) {
	starts := func(start func(corev1.Pod)) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.start = start
	}
	starts(func(corev1.Pod) {})
	var repaired atomic.Bool
	onceWatchedAgain(f, func(string) {
		if !repaired.Load() {
			do()
		}
	})
	return func() {
		repaired.Store(true)
		starts(nil)
	}
}

// assertGivenBack fails unless the one home waits, as its keep left it in
// record, for the turn after t1: of record's box, and as old.
func assertGivenBack(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
	t.Helper()
	left := leftHome(t, f, homes)
	if left.Turn != "t1" || left.TakenBy != "" || left.Box != record.Box {
		t.Errorf("the home is %s's, kept for the turn after %q, taken by %q; want %s's, t1's, waiting", left.Box,
			left.Turn, left.TakenBy, record.Box)
	}
	if !left.BoxSince.Equal(record.BoxSince) || !left.KeptAt.Equal(record.KeptAt) {
		t.Errorf("the home's box is dated %s and its keep %s, want %s and %s, as before the take", left.BoxSince,
			left.KeptAt, record.BoxSince, record.KeptAt)
	}
	c, _ := f.cluster.Claim(f.cluster.Claims()[0])
	if len(c.OwnerReferences) != 0 || c.DeletionTimestamp != nil || c.Labels[keptLabel] != "waiting" ||
		c.Labels[keptBoxLabel] != record.Box {
		t.Errorf("the claim is owned by %+v, deleting %v, labelled %v; want it nobody's, waiting, named for %s",
			c.OwnerReferences, c.DeletionTimestamp != nil, c.Labels, record.Box)
	}
	if got := lossOf(t, f, "t1"); got != executorkeep.BoxGone {
		t.Errorf("the record says the home went as %q, want gone until a reason says otherwise", got)
	}
}

// A LAUNCH THAT ENDS IN ITS TAKE GIVES THE HOME BACK where what ended it says
// nothing of the home: the launch cancelled, no pod made, or one made that owned
// the claim by then, right up to its setup's first step. It ends with that error,
// goes on in no new box, and leaves no pod; and the next launch has the home,
// UNDER ANOTHER TURN'S ID, which a trigger delivered again always has. The home
// is as old as it was, or turns that each fail to take it would keep it for good.
//
// Mutation: delete the home, go on in a new box, leave the taker's name, the
// box's label or the pod's hold on the claim, or date the box or its keep anew,
// and a row goes red.
func TestALaunchThatEndsInItsTakeGivesTheHomeBack(t *testing.T) {
	t.Parallel()
	forbidden := apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("refused"))
	busy := apierrors.NewInternalError(errors.New("failed calling webhook"))
	for name, c := range map[string]struct {
		// ends readies the cluster to end the launch of t2, whose context stop ends,
		// and answers what repairs it; nil where reverted, the answer of its runner
		// bringing the home's memory back ([sandbox.SetupReverter]), which stops it.
		ends func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, record sandbox.KeptBox, stop func()) (
			repair func())
		cancelled bool
		reverted  func() error
		why       sandbox.Why
	}{
		"cancelled while the earlier pod goes": {cancelled: true, ends: func(t *testing.T, f *kubeFixture,
			homes *sandbox.KubeHomes, record sandbox.KeptBox, stop func()) func() {

			first, _, err := takeHome(t, homes, record, "t0")
			if err != nil {
				t.Fatalf("the earlier turn's take: %v", err)
			}
			f.cluster.SetPod(first.ID(), func(p *corev1.Pod) { p.Finalizers = []string{"test/held"} })
			given := record
			given.TakenBy = "t0"
			if err := homes.GiveBack(t.Context(), given, given, first.ID()); err != nil {
				t.Fatalf("the earlier turn's give-back: %v", err)
			}
			onceWatchedAgain(f, func(string) { stop() })
			return func() { f.cluster.Release(first.ID()) }
		}},
		"cancelled while its own pod starts, the claim that pod's": {cancelled: true, ends: func(_ *testing.T,
			f *kubeFixture, _ *sandbox.KubeHomes, _ sandbox.KeptBox, stop func()) func() {
			return whileStarting(f, stop)
		}},
		"cancelled as its memory is brought back, the box made": {cancelled: true,
			reverted: func() error { return context.Canceled }},
		"cancelled right before its first setup step": {cancelled: true, reverted: func() error { return nil }},
		"no right to make a pod": {why: sandbox.WhyConfiguration, ends: func(_ *testing.T, f *kubeFixture,
			_ *sandbox.KubeHomes, _ sandbox.KeptBox, _ func()) func() {
			return whileBroken(f, "create", "pods", forbidden)
		}},
		"no pod made past the wait": {why: sandbox.WhyProviderUnavailable, ends: func(_ *testing.T, f *kubeFixture,
			_ *sandbox.KubeHomes, _ sandbox.KeptBox, _ func()) func() {
			return whileBroken(f, "create", "pods", busy)
		}},
		"no right to list pods, the claim its pod's": {why: sandbox.WhyConfiguration, ends: func(_ *testing.T, f *kubeFixture,
			_ *sandbox.KubeHomes, _ sandbox.KeptBox, _ func()) func() {
			return whileBroken(f, "list", "pods", forbidden)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code",
				MemoryLaunch: "m-1", BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
			f.cluster.Advance(time.Hour) // A DATE WRITTEN FROM HERE ON is another
			if !c.cancelled {
				sandbox.WaitKubeHomesWithin(homes.KubeBoxes, 2*time.Second, time.Hour, time.Second, time.Hour)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			repair := func() {}
			if c.reverted != nil {
				node.RevertsSetup(t, "", func() error { stop(); return c.reverted() })
			} else {
				repair = c.ends(t, f, homes, record, stop)
			}
			// THE CLAIM IS NOBODY'S BEFORE ANY POD GOES, or the collector deletes it.
			f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "pods",
				func(a k8stesting.Action) (bool, runtime.Object, error) {
					claim, _ := f.cluster.Claim(f.cluster.Claims()[0])
					if name := a.(k8stesting.DeleteAction).GetName(); len(claim.OwnerReferences) > 0 &&
						claim.OwnerReferences[0].Name == name {
						t.Errorf("pod %s is deleted as it owns the home's claim", name)
					}
					return false, nil, nil
				})
			has, reason, err := node.TakeUnder(ctx, "t1", "t2", conversing("t2"),
				sandbox.SetupStep{Name: "first", EveryBox: true, Commands: []string{"printf written > first"}})
			if has || err == nil || reason != "" {
				t.Fatalf("the launch has the home %v (%q, %v); want it ended", has, reason, err)
			}
			if why, _ := sandbox.WhyOf(err); why != c.why {
				t.Errorf("the launch ended for %q (%v), want %q", why, err, c.why)
			}
			repair()
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("the launch left pods %v, want none", pods)
			}
			assertGivenBack(t, f, homes, record)
			next := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-2"), f.cluster.Now())
			if has, reason, err := next.TakeUnder(t.Context(), "t1", "t3", conversing("t3")); err != nil || !has {
				t.Fatalf("the next launch has the home: %v (%q, %v); want it", has, reason, err)
			}
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
				t.Errorf("the record says the home went as %q once t3 took it, want taken", got)
			}
		})
	}
}

// A HOME A SETUP BEGAN IN IS GIVEN BACK CLEARED, whatever ended the launch: of what the
// launch handed it, or, where no pod is left to clear it in, with that set on its record
// for the next take to clear. For a setup of this launch's and for one an earlier launch
// of its turn may have begun.
//
// Mutation: delete the home with the launch's box, or leave it its taker's, and a row
// goes red.
func TestAHomeASetupBeganInIsGivenBackCleared(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes,
		record sandbox.KeptBox, stop func()) []sandbox.SetupStep{
		"cancelled once its first setup step wrote": func(t *testing.T, _ *kubeFixture, _ *sandbox.KubeHomes,
			_ sandbox.KeptBox, stop func()) []sandbox.SetupStep {

			return stopsInSetup(t, stop)
		},
		"cancelled as its pod starts, an earlier launch of its turn having taken it": func(t *testing.T,
			f *kubeFixture, homes *sandbox.KubeHomes, record sandbox.KeptBox, stop func()) []sandbox.SetupStep {

			if _, _, err := takeHome(t, homes, record, "t2"); err != nil {
				t.Fatalf("the earlier launch's take: %v", err)
			}
			whileStarting(f, stop)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOneFor(t, f, homes, "swe")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			steps := ends(t, f, homes, record, stop)
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			has, reason, err := node.TakeUnder(ctx, "t1", "t2", conversing("t2"), steps...)
			if ctx.Err() == nil {
				t.Fatal("the launch was not cancelled in its take")
			}
			if has || err == nil || reason != "" {
				t.Errorf("the launch has the home %v (%q, %v); want it ended", has, reason, err)
			}
			node.GivenBack()
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("the launch left pods %v, want none", pods)
			}
			if left := leftHome(t, f, homes); left.Turn != "t1" || left.TakenBy != "" {
				t.Errorf("the home is kept for the turn after %q, taken by %q; want t1's, waiting", left.Turn, left.TakenBy)
			}
			whileStarting(f, func() {})() // PODS START AGAIN
			next := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-2"), f.cluster.Now())
			if has, reason, err := next.TakeUnder(t.Context(), "t1", "t3", conversing("t3")); err != nil || !has {
				t.Fatalf("the next launch has the home: %v (%q, %v); want it", has, reason, err)
			}
		})
	}
}

// stopsInSetup is a setup whose first step writes in the home and then calls stop.
func stopsInSetup(t *testing.T, stop func()) []sandbox.SetupStep {
	t.Helper()
	began := filepath.Join(t.TempDir(), "began")
	go func() {
		for t.Context().Err() == nil {
			if _, err := os.Stat(began); err == nil {
				stop()
				return
			}
			time.Sleep(5 * time.Millisecond) //fixedwait:liveness
		}
	}()
	return []sandbox.SetupStep{{Name: "first", EveryBox: true,
		Commands: []string{"printf written > first; touch '" + began + "'; sleep 30"}}}
}

// A HOME WHOSE SET DOES NOT OPEN IS DELETED, NEVER GIVEN BACK, said in the log with why, and
// its conversation's next turn is told on any node: nobody could tell what it still holds.
//
// Not parallel: it captures the process-wide logger ([sandbox.CaptureLogs]).
//
// Mutations, each red: give it back with nothing scrubbed; delete it with no word of why.
func TestAHomeWhoseSetDoesNotOpenIsDeletedAndTold(t *testing.T) {
	logs := sandbox.CaptureLogs(t)
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	keepOneFor(t, f, homes, "swe")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	node.OpensNoSet(errors.New("no key of the ring opens it"))
	if has, reason, err := node.TakeUnder(ctx, "t1", "t2", conversing("t2"), stopsInSetup(t, stop)...); has || err == nil {
		t.Fatalf("the launch has the home %v (%q, %v); want it ended in its setup", has, reason, err)
	}
	node.GivenBack()
	if said := logs.String(); !strings.Contains(said, "sandbox_kept_not_given_back") ||
		!strings.Contains(said, "no key of the ring opens it") {
		t.Errorf("the log does not say why the home was not given back:\n%s", said)
	}
	next := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-2"), f.cluster.Now())
	if r, found := next.Left(t, "t1"); !found || r.Gone != executorkeep.BoxFailed {
		t.Errorf("the next turn's opening reads %+v (%v), want the home gone as %q", r, found, executorkeep.BoxFailed)
	}
	if has, reason, err := next.TakeUnder(t.Context(), "t1", "t3", conversing("t3")); err != nil || has ||
		reason != executorkeep.BoxFailed {
		t.Errorf("the next turn has the home %v (%q, %v), want a new box told %q", has, reason, err, executorkeep.BoxFailed)
	}
}

// A HOME AN EARLIER LAUNCH OF THE TURN TOOK STAYS THE TURN'S where the cluster
// does not say whether the take again landed: the launch ends, and gives back
// nothing.
//
// Mutation: give it back, or go on in a new box, and this goes red.
func TestAHomeTakenAgainUnansweredStaysItsTurns(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOneFor(t, f, homes, "swe")
	if _, _, err := takeHome(t, homes, record, "t2"); err != nil {
		t.Fatalf("the earlier launch's take: %v", err)
	}
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, 2*time.Second, time.Hour, time.Second, time.Hour)
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	repair := whileBroken(f, "get", "persistentvolumeclaims", apierrors.NewServiceUnavailable("restarting"))
	if has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2")); has || err == nil || reason != "" {
		t.Errorf("the launch has the home %v (%q, %v); want it ended", has, reason, err)
	}
	repair()
	if left := leftHome(t, f, homes); left.TakenBy != "t2" {
		t.Errorf("the home is taken by %q, want t2 still", left.TakenBy)
	}
}

// A HOME IS GIVEN BACK ONLY WHERE IT IS STILL THIS TAKE'S: one another turn took,
// one a later launch of the same turn took, whether its pod owns it yet or not, and one
// kept again since stay as they are.
//
// Mutation: clear the taker whoever it is, the owner whichever pod it names, or the
// take of its own turn's name whichever launch made it, and a row goes red.
func TestAHomeNoLongerThisTakesIsNotGivenBack(t *testing.T) {
	t.Parallel()
	for name, since := range map[string]func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox){
		"another turn's by now": func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
			waits := record
			waits.Cut = 0
			if err := homes.GiveBack(t.Context(), record, waits, ""); err != nil {
				t.Fatalf("GiveBack: %v", err)
			}
			if _, _, err := takeHome(t, homes, record, "t3"); err != nil {
				t.Fatalf("the other turn's take: %v", err)
			}
		},
		"its turn's later launch's": func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
			if _, _, err := homes.TakeBox(t.Context(), record, conversing("t2")); err != nil {
				t.Fatalf("the later launch's take: %v", err)
			}
		},
		"its turn's later launch's, with no pod yet": func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
			if lost, err := homes.KeptRecords().Take(t.Context(), record, "t2", ""); err != nil || lost != "" {
				t.Fatalf("the later launch's take = %q, %v", lost, err)
			}
		},
		"its turn's later launch's, counted alike": func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
			theirs := func(r *sandbox.KeptBox) { r.Handed = "sealed by the later launch" }
			if err := homes.KeptRecords().Change(t.Context(), claimedNow(t, homes, record.Box), theirs); err != nil {
				t.Fatalf("the later launch's write: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
				t.Fatal(err)
			}
			back := record
			record.TakenBy, record.Handed, record.Cut = "t2", "", 1
			since(t, homes, record)
			before, _ := f.cluster.Claim(f.cluster.Claims()[0])
			for _, box := range []string{"", "box-0000000000a7"} {
				if err := homes.GiveBack(t.Context(), record, back, box); err != nil {
					t.Errorf("GiveBack of box %q: %v", box, err)
				}
			}
			after, _ := f.cluster.Claim(before.Name)
			if after.ResourceVersion != before.ResourceVersion {
				t.Errorf("the claim was written: %+v, %v; want it left at %+v, %v", after.OwnerReferences,
					after.Annotations, before.OwnerReferences, before.Annotations)
			}
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
				t.Errorf("the record says the home went as %q, want taken still", got)
			}
		})
	}
}

// A HOME GIVEN BACK BESIDE ITS POD, which could not be ended yet, is not said to be taken
// once the pod goes: it waits, and its record says nothing of why it went.
//
// Mutation: record whatever home an ended pod once took as taken.
func TestAHomeGivenBackBesideItsPodIsNotSaidTaken(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	box, _, err := takeHome(t, homes, record, "t2")
	if err != nil {
		t.Fatalf("the take: %v", err)
	}
	taken := claimedNow(t, homes, record.Box)
	back := taken
	back.TakenBy = ""
	f.cluster.Fail("delete", "pods", 1000, false)
	if err := homes.GiveBack(t.Context(), taken, back, box.ID()); err != nil {
		t.Fatalf("GiveBack: %v", err)
	}
	if pods := f.cluster.Pods(); len(pods) != 1 {
		t.Fatalf("the premise: pods %v are left, want the taker's", pods)
	}
	f.cluster.Fail("delete", "pods", 0, false)
	if err := homes.Kill(t.Context(), box.ID()); err != nil {
		t.Fatalf("the pod's end: %v", err)
	}
	if pods, left := f.cluster.Pods(), leftHome(t, f, homes); len(pods) != 0 || left.TakenBy != "" {
		t.Errorf("pods %v are left and the home is %+v, want no pod and the home waiting", pods, left)
	}
	if got := lossOf(t, f, "t1"); got == executorkeep.BoxTaken {
		t.Error("the home that waits is recorded taken")
	}
}

// A HOME THAT CANNOT BE GIVEN BACK IS NOT DELETED FOR IT, and the failure is
// said: refused each write of the claim once the pod owned it, the launch leaves
// the pod, which would take the home with it, and the turn launched again has
// the home.
//
// Mutation: remove the pod though its claim is its still, or say nothing, and
// this goes red.
//
// Not parallel: it captures the process-wide logger ([sandbox.CaptureLogs]).
func TestAHomeThatCannotBeGivenBackIsNotDeleted(t *testing.T) {
	logs := sandbox.CaptureLogs(t)
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	keepOneFor(t, f, homes, "swe")
	refused := apierrors.NewForbidden(corev1.Resource("persistentvolumeclaims"), "", errors.New("refused"))
	var once sync.Once
	var broken atomic.Bool // FROM THE LISTING ON, the claim its pod's by then
	core := f.cluster.API().Core.(*fake.Clientset)
	core.PrependReactor("update", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return broken.Load(), nil, refused
	})
	repair := whileBroken(f, "list", "pods", refused)
	core.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		once.Do(func() { broken.Store(true) })
		return false, nil, nil
	})
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	if has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2")); has || err == nil {
		t.Fatalf("the launch has the home %v (%q, %v); want it ended", has, reason, err)
	}
	if left := leftHome(t, f, homes); left.TakenBy != "t2" || len(f.cluster.Pods()) != 1 {
		t.Errorf("the home is taken by %q, on pods %v; want t2's still, its pod not deleted", left.TakenBy, f.cluster.Pods())
	}
	if said := logs.String(); !strings.Contains(said, "kubernetes_box_home_not_undone") {
		t.Errorf("the failed give-back said %q", said)
	}
	repair()
	broken.Store(false)
	if has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2")); err != nil || !has {
		t.Errorf("the turn launched again has the home: %v (%q, %v); want it", has, reason, err)
	}
}

// A HOME AN EARLIER LAUNCH OF ITS TURN GAVE BACK MEANWHILE IS TAKEN AGAIN by the
// launch whose pod was about to own it, and recorded taken.
//
// Mutation: judge the claim by its taker's name alone, or write no reason where
// it is taken again, and this goes red.
func TestAHomeGivenBackUnderItsTurnsLaterLaunchIsTakenAgain(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	given := record
	given.TakenBy = "t2"
	// AS THE POD IS MADE, on a goroutine of its own: a call the reactor made itself
	// would wait for the one it answers. The pod is refused until it is done.
	var once sync.Once
	var done atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("create", "pods",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			once.Do(func() {
				go func() {
					defer done.Store(true)
					if err := homes.GiveBack(t.Context(), given, given, ""); err != nil {
						t.Errorf("GiveBack: %v", err)
					}
					if c, _ := f.cluster.Claim(f.cluster.Claims()[0]); c.Labels[keptLabel] != "waiting" {
						t.Errorf("the claim is %q as the later launch's pod is made, want it given back", c.Labels[keptLabel])
					}
				}()
			})
			return !done.Load(), nil, apierrors.NewServiceUnavailable("restarting")
		})
	box, _, err := takeHome(t, homes, record, "t2")
	if err != nil {
		t.Fatalf("the later launch's take = %v; want the home", err)
	}
	if left := leftHome(t, f, homes); left.TakenBy != "t2" {
		t.Errorf("the home is taken by %q, want t2", left.TakenBy)
	}
	c, _ := f.cluster.Claim(claimOfPod(t, f, box.ID()))
	if len(c.OwnerReferences) != 1 || c.OwnerReferences[0].Name != box.ID() || c.Labels[keptLabel] != "taken" {
		t.Errorf("the claim is owned by %+v, labelled %v; want %s's, taken", c.OwnerReferences, c.Labels, box.ID())
	}
	if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
		t.Errorf("the record says the home went as %q, want taken", got)
	}
}

// endedAlone ends box's pod by itself, for the meter of another node to find.
func endedAlone(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, box string) {
	t.Helper()
	f.cluster.End(box, corev1.PodFailed, "Error")
	f.cluster.Advance(sandbox.KubeEndedGrace + time.Minute)
	if _, err := f.homes(t, "f1eet/node-2").Meter(t.Context(), nil); err != nil {
		t.Fatalf("Meter: %v", err)
	}
}

// nodeLeft has the node that made box's pod gone from the roster another node's meter reads,
// for long enough.
func nodeLeft(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, _ string) {
	t.Helper()
	left, other := &roster{present: map[string]bool{}, now: f.cluster.Now}, f.homes(t, "f1eet/node-2")
	left.pass(t, other.KubeBoxes)
	f.cluster.Advance(24 * time.Hour)
	left.pass(t, other.KubeBoxes)
}

// A HOME WHOSE TAKER'S ENGINE DIED BEFORE ITS JOB STARTED WAITS AGAIN, whoever ends its pod
// or finds its claim with none: with its set and the launch counted, the third such launch
// as well. One a job started in goes with its pod.
//
// Mutation: delete the claim with the pod or in the sweep, take the set or the count off,
// or delete it by the count, and a row goes red.
func TestAHomeNoJobStartedInWaitsAgainHoweverItsPodEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before  int
		started bool
		podless bool
		end     func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, box string) // nil for a kill
		loss    executorkeep.BoxLoss
	}{
		"its pod ended by itself, met by the meter": {end: endedAlone},
		"its node left the fleet":                   {end: nodeLeft},
		"its node left the fleet, the third":        {end: nodeLeft, before: 2},
		"its pod ended":                             {},
		"no pod made":                               {podless: true},
		"its pod ended, the third":                  {before: 2},
		"no pod made, the third":                    {before: 2, podless: true},
		"its pod ended, a job started":              {started: true, loss: executorkeep.BoxTaken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, 0)
			_, record := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: c.before,
				BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
			if lost, err := homes.KeptRecords().Take(t.Context(), record, "t2", "sealed"); err != nil || lost != "" {
				t.Fatalf("Take = %q, %v", lost, err)
			}
			if c.started {
				jobStarted(t, homes, record.Box, "t2")
			}
			if c.podless {
				for range 2 { // SEEN, then swept
					if _, err := homes.Meter(t.Context(), nil); err != nil {
						t.Fatalf("Meter: %v", err)
					}
				}
			} else {
				box, _, err := homes.TakeBox(t.Context(), leftHome(t, f, homes), conversing("t2"))
				if err != nil {
					t.Fatalf("TakeBox: %v", err)
				}
				if c.end != nil {
					c.end(t, f, homes, box.ID())
				} else if err = homes.Kill(t.Context(), box.ID()); err != nil {
					t.Fatalf("Kill: %v", err)
				}
				if pods := f.cluster.Pods(); len(pods) != 0 {
					t.Fatalf("pods %v are left, want none", pods)
				}
			}
			if c.loss != "" {
				if claims := f.cluster.Claims(); len(claims) != 0 || lossOf(t, f, "t1") != c.loss {
					t.Errorf("claims %v are left, the home recorded %q; want none and %q", claims, lossOf(t, f, "t1"), c.loss)
				}
				return
			}
			left := leftHome(t, f, homes)
			if left.TakenBy != "" || left.Turn != "t1" || left.Handed != "sealed" || left.Cut != c.before+1 {
				t.Errorf("the home's record is %+v; want it waiting for the turn after t1 with its set, 1 counted", left)
			}
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxGone {
				t.Errorf("the home that waits is recorded %q, want gone until a reason says otherwise", got)
			}
		})
	}
}

// WHOSE A HOME IS IS AN ANSWER: where its claim does not read as its pod is ended, the pod
// and the home both stay, for the next end to judge.
//
// Mutation: end the pod where the claim's read fails.
func TestAHomeWhoseClaimDoesNotReadIsNeitherGivenBackNorDeleted(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOneFor(t, f, homes, "swe")
	if lost, err := homes.KeptRecords().Take(t.Context(), record, "t2", "sealed"); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	box, _, err := homes.TakeBox(t.Context(), leftHome(t, f, homes), conversing("t2"))
	if err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	repair := whileBroken(f, "get", "persistentvolumeclaims", apierrors.NewInternalError(errors.New("away")))
	if err = homes.Kill(t.Context(), box.ID()); err == nil {
		t.Error("the box was ended with its home's claim unread")
	}
	repair()
	if left := leftHome(t, f, homes); left.TakenBy != "t2" || !slices.Contains(f.cluster.Pods(), box.ID()) {
		t.Fatalf("the home is taken by %q beside the pods %v; want both as they were", left.TakenBy, f.cluster.Pods())
	}
	if err = homes.Kill(t.Context(), box.ID()); err != nil {
		t.Fatalf("Kill once the claim reads: %v", err)
	}
	if left := leftHome(t, f, homes); left.TakenBy != "" || left.Handed != "sealed" {
		t.Errorf("the home's record is %+v, want it waiting with its set", left)
	}
}

// THE SWEEP AND A RELAUNCH'S TAKE CANNOT BOTH HAVE A HOME: where the taker's turn takes it
// again as the sweep writes, the sweep's write is refused and the home stays taken.
//
// Mutation: judge the claim by its taker alone as the sweep's write is made again.
func TestAHomeTakenAgainAsItIsSweptStaysTaken(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, 0)
	_, record := keepOneFor(t, f, homes, "swe")
	if lost, err := homes.KeptRecords().Take(t.Context(), record, "t2", "sealed"); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	if _, err := homes.Meter(t.Context(), nil); err != nil { // SEEN
		t.Fatalf("Meter: %v", err)
	}
	read, taking := leftHome(t, f, homes), false
	onClaims(f, "update", func(k8stesting.Action) (bool, error) {
		if taking {
			return true, nil
		}
		taking = true
		// THE RELAUNCH'S TAKE, written past the API, whose lock this call holds.
		f.cluster.SetClaim(read.ClaimName(), func(c *corev1.PersistentVolumeClaim) {
			c.Annotations[recordAnnotation] = strings.NewReplacer(`"Cut":1`, `"Cut":2`, `"sealed"`, `"sealed again"`).
				Replace(c.Annotations[recordAnnotation])
		})
		return false, apierrors.NewConflict(corev1.Resource("persistentvolumeclaims"), "home", errors.New("written since"))
	})
	if _, err := homes.Meter(t.Context(), nil); err != nil {
		t.Fatalf("Meter: %v", err)
	}
	if left := leftHome(t, f, homes); !taking || left.TakenBy != "t2" || left.Cut != 2 {
		t.Errorf("the home's record is %+v (met: %v), want the relaunch's, its two takes counted", left, taking)
	}
}

// A HOME A LATER BUILD WROTE THE RECORD OF IS LEFT AS IT IS, by a launch that gives it back
// and by one whose pod would own it: neither writes the record as this build's.
//
// Mutations, each red: pass over the build in either.
func TestAHomeALaterBuildWroteIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taker string
		write func(t *testing.T, homes *sandbox.KubeHomes, back, taken sandbox.KeptBox) error
	}{
		"given back": {taker: "t2", write: func(t *testing.T, homes *sandbox.KubeHomes, back, taken sandbox.KeptBox) error {
			return homes.GiveBack(t.Context(), taken, back, "")
		}},
		"owned by a pod": {write: func(t *testing.T, homes *sandbox.KubeHomes, _, taken sandbox.KeptBox) error {
			if box, _, err := homes.TakeBox(t.Context(), taken, conversing("t2")); err == nil {
				return fmt.Errorf("the launch has the home, in %s", box.ID())
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
				t.Fatal(err)
			}
			taken, claim := claimedNow(t, homes, record.Box), f.cluster.Claims()[0]
			f.cluster.SetClaim(claim, func(c *corev1.PersistentVolumeClaim) {
				var r map[string]any
				if err := json.Unmarshal([]byte(c.Annotations[recordAnnotation]), &r); err != nil {
					t.Fatal(err)
				}
				r["Version"], r["TakenBy"] = 1000, tc.taker
				raw, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				c.Annotations[recordAnnotation] = string(raw)
			})
			before, _ := f.cluster.Claim(claim)
			if err := tc.write(t, homes, record, taken); err != nil {
				t.Error(err)
			}
			if after, _ := f.cluster.Claim(claim); after.Annotations[recordAnnotation] != before.Annotations[recordAnnotation] {
				t.Errorf("the record is %s, want it as the later build left it, %s", after.Annotations[recordAnnotation],
					before.Annotations[recordAnnotation])
			}
		})
	}
}
