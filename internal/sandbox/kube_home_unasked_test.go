package sandbox_test

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// lookings are the calls by which a launch looks for the home its conversation
// left and takes it, before it makes anything: each failed from failing on.
var lookings = map[string]struct {
	verb   string
	atTake bool
	landed bool
}{
	"the launch's list of the homes":                 {verb: "list"},
	"the take's list":                                {verb: "list", atTake: true},
	"the take's read of the claim":                   {verb: "get", atTake: true},
	"the take's write of the claim":                  {verb: "update", atTake: true},
	"the take's write of the claim, its answer lost": {verb: "update", atTake: true, landed: true},
}

// leftHome is the one home a cluster holds, as its record says.
func leftHome(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes) sandbox.KeptBox {
	t.Helper()
	records, err := homes.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("the homes = %+v, %v (claims %v); want the one", records, err, f.cluster.Claims())
	}
	return records[0]
}

// A LAUNCH HAS ITS CONVERSATION'S HOME THOUGH ONE CALL WAS NOT ANSWERED as it
// looked for the home or took it, carried out or not. Gone on in a new box, its
// turn would be the one the next continues from, and the home nobody's.
//
// Mutation: make the lead's read, the launch's list, or any call of the take,
// once, and its row goes red.
func TestALaunchAsksAgainForTheHomeItsConversationLeft(t *testing.T) {
	t.Parallel()
	for name, c := range lookings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			keepOneFor(t, f, homes, "swe")
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			fail := func() { f.cluster.Fail(c.verb, "persistentvolumeclaims", 1, c.landed) }
			if node.BeforeTake = fail; !c.atTake {
				node.BeforeTake = nil
				fail()
			}
			has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2"))
			if err != nil || !has {
				t.Fatalf("the launch has the home: %v (%q, %v); want it", has, reason, err)
			}
			if n := f.cluster.Failing(); n != 0 {
				t.Errorf("%d calls were never made, so nothing was asked again", n)
			}
		})
	}
	t.Run("the read its lead is written from", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		keepOneFor(t, f, homes, "swe")
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		f.cluster.Fail("list", "persistentvolumeclaims", 1, false)
		if err := node.LeadRead(t, "t1", ""); err != nil || f.cluster.Failing() != 0 {
			t.Errorf("the lead's read = %v, %d calls never made; want it asked again", err, f.cluster.Failing())
		}
	})
}

// A LAUNCH THAT COULD NOT ASK FOR ITS CONVERSATION'S HOME ENDS, and does not go
// on in a new box: it says the provider is unavailable, or what else did not
// answer, makes no pod, and a later launch under another turn's id has the home once the API server is back.
//
// Mutation: read no answer at the list, at the runs' clock or at the take as no
// home, and its rows go red.
func TestALaunchThatCannotAskForItsHomeEnds(t *testing.T) {
	t.Parallel()
	// MORE CALLS THAN THE WAIT HOLDS, four in 3 s as [kubeBackOff] spaces them.
	const wait, away = 3 * time.Second, 6
	for name, c := range lookings {
		if c.landed {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			keepOneFor(t, f, homes, "swe")
			sandbox.WaitKubeHomesWithin(homes.KubeBoxes, wait, time.Hour, time.Second, time.Hour)
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			fail := func() { f.cluster.Fail(c.verb, "persistentvolumeclaims", away, false) }
			if node.BeforeTake = fail; !c.atTake {
				node.BeforeTake = nil
				fail()
			}
			has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2"))
			if why, _ := sandbox.WhyOf(err); has || why != sandbox.WhyProviderUnavailable {
				t.Fatalf("the launch = %v (%q, %v); want it ended, its provider unavailable", has, reason, err)
			}
			if n := away - f.cluster.Failing(); n < 2 {
				t.Errorf("the call was made %d times, want it asked again within the wait", n)
			}
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("the launch made pods %v, want none", pods)
			}
			f.cluster.Fail(c.verb, "persistentvolumeclaims", 0, false)
			if left := leftHome(t, f, homes); left.Turn != "t1" || left.TakenBy != "" {
				t.Errorf("the home is kept for the turn after %q, taken by %q; want t1's, waiting", left.Turn, left.TakenBy)
			}
			if has, reason, err := node.TakeUnder(t.Context(), "t1", "t3", conversing("t3")); err != nil || !has {
				t.Errorf("the next launch has the home: %v (%q, %v); want it", has, reason, err)
			}
		})
	}
	t.Run("the clock its age is read on", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		keepOneFor(t, f, homes, "swe")
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		repair, unread := node.RunsUnread()
		if has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2")); has || !errors.Is(err, unread) {
			t.Fatalf("the launch = %v (%q, %v); want it ended with the store's own error", has, reason, err)
		}
		if left := leftHome(t, f, homes); left.Turn != "t1" || left.TakenBy != "" || len(f.cluster.Pods()) != 0 {
			t.Errorf("the home is kept for the turn after %q, taken by %q, pods %v; want t1's, waiting, no pod",
				left.Turn, left.TakenBy, f.cluster.Pods())
		}
		repair()
		if has, reason, err := node.TakeUnder(t.Context(), "t1", "t3", conversing("t3")); err != nil || !has {
			t.Errorf("the next launch has the home: %v (%q, %v); want it", has, reason, err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		keepOneFor(t, f, homes, "swe")
		onClaims(f, "list", func(k8stesting.Action) (bool, error) {
			return false, apierrors.NewForbidden(corev1.Resource("persistentvolumeclaims"), "", errors.New("refused"))
		})
		// A REFUSAL IS AN ANSWER: an engine with no right to its claims keeps no
		// home, and its launches go on in new boxes.
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		if has, reason, err := node.TakeUnder(t.Context(), "t1", "t2", conversing("t2")); has || err != nil ||
			reason != executorkeep.BoxFailed {
			t.Errorf("the refused launch = %v (%q, %v); want it in a new box", has, reason, err)
		}
	})
}
