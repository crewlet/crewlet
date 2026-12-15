package sandbox_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// recordAnnotation is where a kept home's claim holds its record.
const recordAnnotation = "crewlet.ai/kept-record"

// lossOf is what the fleet's store says became of the home turn left, "" for
// no record.
func lossOf(t *testing.T, f *kubeFixture, turn string) executorkeep.BoxLoss {
	t.Helper()
	kept, _, err := f.uses.KeptHome(t.Context(), turn)
	if err != nil {
		t.Fatalf("KeptHome(%s): %v", turn, err)
	}
	return executorkeep.BoxLoss(kept.Loss)
}

// A NEXT TURN IS COUNTED BY WHY ITS KEPT HOME WENT, ON ANY NODE AND HOWEVER
// LONG BEFORE IT COMES: whatever lets a home go deletes its claim and leaves
// why in the fleet's store, and a later turn launched on another node is
// counted `fresh` with that reason and told by its lead's read. A claim
// deleted by nobody here is `gone`, and only a turn that kept no home is
// `not_kept` beside one whose session was released.
//
// Mutation: forget the claim with no record of why (Keep's gone branch or
// evictOldest dropping its reason), write it only once the delete landed, skip
// the keep's own record, or have the take read none, and a case goes red.
func TestANextTurnIsCountedByWhyItsKeptHomeWent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, node *sandbox.KeptHomesNode)
		want executorkeep.BoxLoss
	}{
		{"aged, by the watch", func(t *testing.T, _ *kubeFixture, _ *sandbox.KubeHomes, node *sandbox.KeptHomesNode) {
			node.Pass(sandbox.KeptBoxMaxAge)
			node.Watch(t)
		}, executorkeep.BoxAged},
		{"its session released, by the watch", func(t *testing.T, _ *kubeFixture, _ *sandbox.KubeHomes, node *sandbox.KeptHomesNode) {
			node.Release()
			node.Watch(t)
		}, executorkeep.BoxUnkept},
		{"its setup changed, by the watch", func(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, node *sandbox.KeptHomesNode) {
			node.Relaunched("another-setup", f.cluster.Now())
			node.Watch(t)
		}, executorkeep.BoxMismatch},
		{"its setup changed, by a take", func(t *testing.T, _ *kubeFixture, _ *sandbox.KubeHomes, node *sandbox.KeptHomesNode) {
			if loss, _ := node.Take(t, "t1", "t2", conversing("t2"),
				sandbox.SetupStep{Name: "tools", Commands: []string{"true"}}); loss != executorkeep.BoxMismatch {
				t.Fatalf("the first take = %q, want mismatch", loss)
			}
		}, executorkeep.BoxMismatch},
		{"evicted for the claim quota", func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, _ *sandbox.KeptHomesNode) {
			f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: 1})
			box, _, err := homes.CreateProvisioned(t.Context(), conversing("t9"), nil)
			if err != nil {
				t.Fatalf("CreateProvisioned: %v", err)
			}
			if err := homes.Kill(t.Context(), box.ID()); err != nil {
				t.Fatalf("Kill: %v", err)
			}
		}, executorkeep.BoxEvicted},
		{"on storage no node reached, by a take", func(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, node *sandbox.KeptHomesNode) {
			f.cluster.SetNodes("node-2", "node-3")
			if loss, _ := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxClaimUnreachable {
				t.Fatalf("the first take = %q, want claim_unreachable", loss)
			}
		}, executorkeep.BoxClaimUnreachable},
		{"deleted outside the engine", func(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, _ *sandbox.KeptHomesNode) {
			for _, claim := range f.cluster.Claims() {
				if err := f.cluster.API().Core.CoreV1().PersistentVolumeClaims(kubeNamespace).Delete(t.Context(),
					claim, metav1.DeleteOptions{}); err != nil {
					t.Fatalf("deleting the claim: %v", err)
				}
			}
		}, executorkeep.BoxGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, time.Hour)
			box, record := keepOneFor(t, f, homes, "swe")
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxGone {
				t.Fatalf("a waiting home's record says %q, want gone until a reason says otherwise", got)
			}
			var atDelete atomic.Value
			f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "persistentvolumeclaims",
				func(action k8stesting.Action) (bool, runtime.Object, error) {
					if action.(k8stesting.DeleteAction).GetName() == record.ClaimName() {
						kept, _, _ := f.uses.KeptHome(context.Background(), "t1")
						atDelete.CompareAndSwap(nil, kept.Loss)
					}
					return false, nil, nil
				})
			tc.lose(t, f, homes, sandbox.NewKeptHomesNode(t, homes, f.cluster.Now()))
			if _, ok := f.cluster.Claim(record.ClaimName()); ok {
				t.Fatalf("box %s's home is still there", box)
			}
			if got := atDelete.Load(); got != string(tc.want) {
				t.Errorf("at the claim's delete the fleet's store said the home went as %v, want %q", got, tc.want)
			}
			if got := lossOf(t, f, "t1"); got != tc.want {
				t.Errorf("the fleet's store says the home went as %q, want %q", got, tc.want)
			}
			next := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-2"), f.cluster.Now())
			if left, found := next.Left(t, "t1"); !found || left.Gone != tc.want {
				t.Errorf("the next turn's lead reads %+v (%v), want the home gone as %q", left, found, tc.want)
			}
			if loss, counted := next.Take(t, "t1", "t3", conversing("t3")); loss != tc.want ||
				counted != "fresh/"+string(tc.want) {
				t.Errorf("the next turn's take = %q, counted %q; want %q", loss, counted, tc.want)
			}
			if loss, _ := next.Take(t, "t-other", "t4", conversing("t4")); loss != executorkeep.BoxUnkept {
				t.Errorf("a turn whose last left no home = %q, want not_kept", loss)
			}
		})
	}
}

// A HOME TAKEN SINCE IT WAS READ KEEPS ITS CLAIM AND IS TOLD TAKEN: a watch
// that read it waiting and lets it go for its age leaves it to the turn that
// took it, whether the take landed before the drop or between the reason's
// write and the delete, and a sibling turn that comes once the taker's end
// deleted the claim is counted `taken`, never by the drop that lost.
//
// Mutation: delete the claim whatever its record says now, leave the losing
// drop's reason, or have the take record none, and this goes red.
func TestAHomeTakenSinceItWasReadKeepsItsClaimAndIsToldTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		racing bool
	}{{"taken before the drop", false}, {"taken under the delete", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			box, read := keepOne(t, f, homes)
			var raced atomic.Bool
			if tc.racing {
				// THE TAKE'S WRITE OF THE CLAIM ALONE, its own note still to
				// come: what the store says then is the losing drop's to undo.
				f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "persistentvolumeclaims",
					func(k8stesting.Action) (bool, runtime.Object, error) {
						if raced.CompareAndSwap(false, true) {
							f.cluster.SetClaim(read.ClaimName(), func(c *corev1.PersistentVolumeClaim) {
								c.Annotations[recordAnnotation] = strings.Replace(c.Annotations[recordAnnotation],
									`"TakenBy":""`, `"TakenBy":"t2"`, 1)
							})
						}
						return false, nil, nil
					})
			} else if won, err := homes.KeptRecords().Take(t.Context(), box, "t1", "t2"); err != nil || !won {
				t.Fatalf("Take = %v, %v; want it won", won, err)
			}
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			node.Drop(t, read, executorkeep.BoxAged)
			if raced.Load() != tc.racing {
				t.Fatalf("the take raced the delete %v, want %v", raced.Load(), tc.racing)
			}
			if claims := f.cluster.Claims(); len(claims) != 1 {
				t.Fatalf("claims %v, want the home left to the turn that took it", claims)
			}
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
				t.Errorf("the fleet's store says the home went as %q, want taken", got)
			}
			if loss, counted := node.Take(t, "t1", "t3", conversing("t3")); loss != executorkeep.BoxTaken ||
				counted != "fresh/taken" {
				t.Errorf("a sibling's take = %q, counted %q; want taken", loss, counted)
			}
			read.TakenBy = "t2"
			if err := homes.KeptRecords().Forget(t.Context(), read); err != nil || len(f.cluster.Claims()) != 0 {
				t.Fatalf("the taker's forget = %v, claims %v; want the home gone", err, f.cluster.Claims())
			}
			if loss, _ := node.Take(t, "t1", "t4", conversing("t4")); loss != executorkeep.BoxTaken {
				t.Errorf("a sibling's take once the claim went = %q, want taken", loss)
			}
		})
	}
}

// losslessUses is a fleet's store that answers nothing of kept homes.
type losslessUses struct{ sandbox.KubeUses }

var errNoQuorum = errors.New("no quorum")

func (losslessUses) KeptHome(context.Context, string) (coord.KeptHome, bool, error) {
	return coord.KeptHome{}, false, errNoQuorum
}

func (losslessUses) PutKeptHome(context.Context, coord.KeptHome) error { return errNoQuorum }

// A STORE THAT CANNOT BE WRITTEN HOLDS UP NO DROP, AND ONE THAT CANNOT BE READ
// IS NO ANSWER: the home goes all the same, and the next turn's is counted
// `failed`, never as a box that was not kept.
//
// Mutation: keep the claim where its reason could not be written, or read a
// failed read as no record, and this goes red.
func TestAKeptHomesLossIsLoggedWhereTheStoreIsDown(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	_, read := keepOne(t, f, f.homes(t, "f1eet/node-1"))
	homes := f.homesOver(t, "f1eet/node-2", time.Time{}, losslessUses{f.uses})
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	node.Drop(t, read, executorkeep.BoxAged)
	if claims := f.cluster.Claims(); len(claims) != 0 {
		t.Fatalf("claims %v are left, want the aged home gone", claims)
	}
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxFailed ||
		counted != "fresh/failed" {
		t.Errorf("the next turn's take = %q, counted %q; want failed", loss, counted)
	}
}

// THE METER'S PASS REMOVES WHY A HOME WENT ONCE THE AGE A BOX IS CONTINUED IN
// HAS PASSED SINCE IT WAS WRITTEN, on the store's own clock, and never before.
//
// Mutation: remove none, or one younger than the age, and this goes red.
func TestAKeptHomesLossIsRemovedPastTheAgeABoxIsContinuedIn(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	now := f.cluster.Now()
	f.uses.Clock = func() time.Time { return now }
	put := func(turn string) {
		t.Helper()
		if err := f.uses.PutKeptHome(t.Context(), coord.KeptHome{Turn: turn, Loss: "evicted"}); err != nil {
			t.Fatalf("PutKeptHome: %v", err)
		}
	}
	left := func() []string {
		t.Helper()
		// A NODE OF ITS OWN EACH TIME, whose first pass sweeps.
		if err := f.homes(t, "f1eet/node-1").Meter(t.Context(), nil); err != nil {
			t.Fatalf("Meter: %v", err)
		}
		records, err := f.uses.ListKeptHomes(t.Context())
		if err != nil {
			t.Fatalf("ListKeptHomes: %v", err)
		}
		var turns []string
		for _, r := range records {
			turns = append(turns, r.Turn)
		}
		return turns
	}
	put("t1")
	now = now.Add(sandbox.KeptBoxMaxAge - time.Second)
	put("t2")
	if got := left(); !slices.Equal(got, []string{"t1", "t2"}) {
		t.Fatalf("a second short of the age the records are of %v, want both", got)
	}
	now = now.Add(time.Second)
	if got := left(); !slices.Equal(got, []string{"t2"}) {
		t.Errorf("at the age the records are of %v, want t2's alone", got)
	}
}
