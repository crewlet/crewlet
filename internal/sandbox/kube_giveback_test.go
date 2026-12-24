package sandbox_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

// whileStarting runs do as each pod starts, until the function it returns is
// called.
func whileStarting(f *kubeFixture, do func()) (repair func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.start = func(corev1.Pod, corev1.Secret) { do() }
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.start = nil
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
			if err := homes.GiveBack(t.Context(), given, first.ID()); err != nil {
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
		"no Secret made, the claim its pod's": {why: sandbox.WhyConfiguration, ends: func(_ *testing.T, f *kubeFixture,
			_ *sandbox.KubeHomes, _ sandbox.KeptBox, _ func()) func() {
			return whileBroken(f, "create", "secrets", forbidden)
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

// A HOME A SETUP BEGAN IN IS NOT GIVEN BACK, whatever ended the launch: it may
// hold a credential the setup wrote. It is deleted with the launch's box, for a
// setup of this launch's and for one an earlier launch of its turn, which took
// the home before, may have begun.
//
// Mutation: give the home back once the setup began, or whoever took it before,
// and a row goes red.
func TestAHomeASetupBeganInIsNotGivenBack(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes,
		record sandbox.KeptBox, stop func()) []sandbox.SetupStep{
		"cancelled once its first setup step wrote": func(t *testing.T, _ *kubeFixture, _ *sandbox.KubeHomes,
			_ sandbox.KeptBox, stop func()) []sandbox.SetupStep {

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
			if has || err != nil || reason != executorkeep.BoxFailed {
				t.Errorf("the launch has the home %v (%q, %v); want it without, failed", has, reason, err)
			}
			if pods, claims := f.cluster.Pods(), f.cluster.Claims(); len(pods) != 0 || len(claims) != 0 {
				t.Errorf("the launch left pods %v and claims %v, want the home gone", pods, claims)
			}
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
				t.Errorf("the record says the home went as %q, want taken", got)
			}
		})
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
// one the pod of a later launch of the same turn owns, and one kept again since
// stay as they are.
//
// Mutation: clear the taker whoever it is, or the owner whichever pod it names,
// and a row goes red.
func TestAHomeNoLongerThisTakesIsNotGivenBack(t *testing.T) {
	t.Parallel()
	for name, since := range map[string]func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox){
		"another turn's by now": func(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) {
			if err := homes.GiveBack(t.Context(), record, ""); err != nil {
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
				t.Fatal(err)
			}
			record.TakenBy = "t2"
			since(t, homes, record)
			before, _ := f.cluster.Claim(f.cluster.Claims()[0])
			for _, box := range []string{"", "box-0000000000a7"} {
				if err := homes.GiveBack(t.Context(), record, box); err != nil {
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
	var broken atomic.Bool // FROM THE SECRET ON, the claim its pod's by then
	core := f.cluster.API().Core.(*fake.Clientset)
	core.PrependReactor("update", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return broken.Load(), nil, refused
	})
	repair := whileBroken(f, "create", "secrets", refused)
	core.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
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
					if err := homes.GiveBack(t.Context(), given, ""); err != nil {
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
