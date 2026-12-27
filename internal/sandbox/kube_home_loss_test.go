package sandbox_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/retry"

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
			deleteClaims(t, f)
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
			} else if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box, Turn: "t1"}, "t2", ""); err != nil || lost != "" {
				t.Fatalf("Take = %q, %v; want it won", lost, err)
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

// lossUses is a fleet's store whose records of kept homes a case fails or
// races, and which answers no caller gone, as the broker's does not.
type lossUses struct {
	sandbox.KubeUses
	down atomic.Bool
	// reads counts the reads of a kept home's record, refused ones too.
	reads atomic.Int64
	// beforeRead and beforeWrite each run once, at the next read and write.
	beforeRead, beforeWrite func()
}

var errNoQuorum = errors.New("no quorum")

func (u *lossUses) reach(ctx context.Context, hook *func()) error {
	if run := *hook; run != nil {
		*hook = nil
		run()
	}
	if u.down.Load() {
		return errNoQuorum
	}
	return ctx.Err()
}

func (u *lossUses) KeptHome(ctx context.Context, turn string) (coord.KeptHome, bool, error) {
	u.reads.Add(1)
	if err := u.reach(ctx, &u.beforeRead); err != nil {
		return coord.KeptHome{}, false, err
	}
	return u.KubeUses.KeptHome(ctx, turn)
}

func (u *lossUses) CreateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error) {
	if err := u.reach(ctx, &u.beforeWrite); err != nil {
		return false, err
	}
	return u.KubeUses.CreateKeptHome(ctx, h)
}

func (u *lossUses) UpdateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error) {
	if err := u.reach(ctx, &u.beforeWrite); err != nil {
		return false, err
	}
	return u.KubeUses.UpdateKeptHome(ctx, h)
}

// takenBy takes the home read names for turn on homes.
func takenBy(t *testing.T, homes *sandbox.KubeHomes, read sandbox.KeptBox, turn string) {
	t.Helper()
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: read.Box, Turn: read.Turn}, turn, ""); err != nil || lost != "" {
		t.Errorf("Take by %s = %q, %v; want it won", turn, lost, err)
	}
}

// deleteClaims deletes every claim as a person at the API does.
func deleteClaims(t *testing.T, f *kubeFixture) {
	t.Helper()
	for _, claim := range f.cluster.Claims() {
		if err := f.cluster.API().Core.CoreV1().PersistentVolumeClaims(kubeNamespace).Delete(t.Context(), claim,
			metav1.DeleteOptions{}); err != nil {
			t.Errorf("deleting the claim: %v", err)
		}
	}
}

// onClaims runs do at each verb of the claims' API until do answers false; an
// error it returns is the call's answer.
func onClaims(f *kubeFixture, verb string, do func(k8stesting.Action) (bool, error)) {
	var done atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor(verb, "persistentvolumeclaims",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if done.Load() {
				return false, nil, nil
			}
			again, err := do(action)
			done.Store(!again)
			return err != nil, nil, err
		})
}

// A STORE THAT CANNOT BE WRITTEN HOLDS UP NO DROP AND NO METER, AND ONE THAT
// CANNOT BE READ IS NO ANSWER: the home goes all the same, and the next turn's
// is counted `failed`, never as a box that was not kept.
//
// Mutation: keep the claim where its reason could not be written, or read a
// failed read as no record, and this goes red.
func TestAKeptHomesLossIsLoggedWhereTheStoreIsDown(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	_, read := keepOne(t, f, f.homes(t, "f1eet/node-1"))
	uses := &lossUses{KubeUses: f.uses}
	uses.down.Store(true)
	homes := f.homesOver(t, "f1eet/node-2", time.Time{}, uses)
	if _, err := homes.Meter(t.Context(), nil); err != nil {
		t.Errorf("the meter's pass = %v, want it to read no record of a kept home", err)
	}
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

// A HOME THAT WENT AFTER ITS LAUNCH READ IT WAITING IS COUNTED BY WHY IT WENT,
// and one another turn took first is taken, whatever its record says yet: the
// winner writes it after its claim, and its pod renames the claim's box.
//
// Mutation: answer taken for a claim gone, read the record of a home another
// turn holds, or find the claim by its box's label, and a case goes red.
func TestAHomeThatWentBeforeItsTakeLandedIsCountedByWhy(t *testing.T) {
	t.Parallel()
	type race struct {
		f     *kubeFixture
		homes *sandbox.KubeHomes
		node  *sandbox.KeptHomesNode
		read  sandbox.KeptBox
	}
	// deaf is a peer whose store answers nothing: what it does to the claim is
	// done, and its record says the keep's `gone`.
	deaf := func(t *testing.T, r race) *sandbox.KubeHomes {
		uses := &lossUses{KubeUses: r.f.uses}
		uses.down.Store(true)
		return r.f.homesOver(t, "f1eet/node-3", time.Time{}, uses)
	}
	for _, tc := range []struct {
		name string
		then func(t *testing.T, r race)
		want executorkeep.BoxLoss
	}{
		{"evicted for the claim quota", func(t *testing.T, r race) {
			r.f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: 1})
			if _, _, err := r.homes.CreateProvisioned(t.Context(), conversing("t9"), nil); err != nil {
				t.Errorf("CreateProvisioned: %v", err)
			}
		}, executorkeep.BoxEvicted},
		// ANOTHER NODE'S: this one's leaves a home its own launch writes in.
		{"aged, by another node's watch", func(t *testing.T, r race) {
			peer := sandbox.NewKeptHomesNode(t, r.f.homes(t, "f1eet/node-2"), r.f.cluster.Now())
			peer.Pass(sandbox.KeptBoxMaxAge)
			peer.Watch(t)
		}, executorkeep.BoxAged},
		{"deleted outside the engine", func(t *testing.T, r race) { deleteClaims(t, r.f) }, executorkeep.BoxGone},
		{"taken, its record unwritten", func(t *testing.T, r race) {
			takenBy(t, deaf(t, r), r.read, "t9")
		}, executorkeep.BoxTaken},
		{"taken into its pod, its record unwritten", func(t *testing.T, r race) {
			peer := deaf(t, r)
			takenBy(t, peer, r.read, "t9")
			taken := r.read
			taken.TakenBy = "t9"
			if _, _, err := peer.TakeBox(t.Context(), taken, conversing("t9")); err != nil {
				t.Errorf("TakeBox: %v", err)
			}
		}, executorkeep.BoxTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, read := keepOneFor(t, f, homes, "swe")
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			raced := false
			node.BeforeTake = func() { raced = true; tc.then(t, race{f, homes, node, read}) }
			loss, counted := node.Take(t, "t1", "t2", conversing("t2"))
			if !raced || loss != tc.want || counted != "fresh/"+string(tc.want) {
				t.Errorf("the take that came after (raced %v) = %q, counted %q; want %q", raced, loss, counted, tc.want)
			}
		})
	}
}

// NOTHING BUT ITS TAKER WRITES OVER A TAKEN HOME'S RECORD: a watch that judged
// the claim still waiting, and writes its reason once another turn took the
// home and its end deleted the claim, leaves it taken, whether the take landed
// before the watch read the record or between its read and its write.
//
// Mutation: let any writer replace taken, or write at whatever version the
// record stands at, and a case goes red.
func TestAWatchThatJudgedAHomeBeforeItsTakeLeavesItTaken(t *testing.T) {
	t.Parallel()
	for name, hook := range map[string]func(u *lossUses, taken func()){
		"taken before the record is read":    func(u *lossUses, taken func()) { u.beforeRead = taken },
		"taken before the reason is written": func(u *lossUses, taken func()) { u.beforeWrite = taken },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, read := keepOne(t, f, homes)
			uses := &lossUses{KubeUses: f.uses}
			raced := false
			hook(uses, func() {
				raced = true
				takenBy(t, homes, read, "t2")
				deleteClaims(t, f)
			})
			node := sandbox.NewKeptHomesNode(t, f.homesOver(t, "f1eet/node-2", time.Time{}, uses), f.cluster.Now())
			node.Drop(t, read, executorkeep.BoxAged)
			if got := lossOf(t, f, "t1"); !raced || got != executorkeep.BoxTaken {
				t.Errorf("the record (raced %v) says the home went as %q, want taken", raced, got)
			}
		})
	}
}

// A HOME A LAUNCH DATED AS IT WAS BEING EVICTED STAYS, and its record says nobody let it go:
// that launch's new box may be starting beside it. It made no room, so the next home goes.
//
// Mutations: delete it by its turn and taker alone; leave the reason written for it; count it
// as evicted.
func TestAHomeDatedWhileItIsEvictedStays(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	f.cluster.Advance(0) // FROZEN: the two dates below differ by the hours between them alone.
	peer := f.homes(t, "f1eet/node-1")
	box, read := keepOneOf(t, peer, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: 3,
		TriedAt: f.cluster.Now(), BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
	f.cluster.Advance(time.Minute)
	_, next := keepOneOf(t, peer, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: 3,
		TriedAt: f.cluster.Now(), BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
	next.Turn = "t5"
	if err := peer.KeptRecords().Keep(t.Context(), next); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	f.cluster.Advance(2 * time.Hour)
	f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: 2})
	uses, raced := &lossUses{KubeUses: f.uses}, false
	uses.beforeWrite = func() {
		if raced {
			return
		}
		raced = true
		if err := peer.KeptRecords().Return(t.Context(), read, read); err != nil {
			t.Errorf("Return: %v", err)
		}
	}
	made, _, err := f.homesOver(t, "f1eet/node-2", time.Time{}, uses).CreateProvisioned(t.Context(), conversing("t9"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	if claimOfPod(t, f, made.ID()) == "" {
		t.Errorf("the new box has no claim, though %s's home could go", next.Turn)
	}
	if left := leftHome(t, f, peer); !raced || left.Box != box {
		t.Errorf("the home left (raced %v) is %+v, want %s's", raced, left, box)
	}
	if got := lossOf(t, f, "t1"); got != executorkeep.BoxGone {
		t.Errorf("a waiting home's record says %q, want gone until a reason says otherwise", got)
	}
}

// A KEEP THAT FAILED LEAVES NO RECORD, AND ONE THAT LANDED WRITES OVER NONE:
// the record is created once the claim holds the keep, so a home never kept is
// counted `not_kept`, never as deleted outside the engine, and a turn that took
// the home before the keep wrote its record stays its taker.
//
// Mutation: create the record before the claim is written, or write it over a
// record already there, and this goes red.
func TestAKeepRecordsItsHomeOnceItLandedAndOverNoTake(t *testing.T) {
	t.Parallel()
	t.Run("the keep failed", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
		if err != nil {
			t.Fatalf("CreateProvisioned: %v", err)
		}
		if _, err := homes.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
			t.Fatalf("KeepBox: %v", err)
		}
		onClaims(f, "update", func(k8stesting.Action) (bool, error) { return true, errors.New("etcd is full") })
		if err := homes.KeptRecords().Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1"}); err == nil {
			t.Fatal("a keep whose claim could not be written answered no error")
		}
		if got := lossOf(t, f, "t1"); got != "" {
			t.Errorf("a keep that failed recorded its home as %q, want no record", got)
		}
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxUnkept ||
			counted != "fresh/not_kept" {
			t.Errorf("its next turn's take = %q, counted %q; want not_kept", loss, counted)
		}
	})
	t.Run("taken before its record", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		peer := f.homes(t, "f1eet/node-2")
		uses := &lossUses{KubeUses: f.uses}
		raced := false
		uses.beforeRead = func() {
			raced = true
			records, err := peer.KeptRecords().List(t.Context())
			if err != nil || len(records) != 1 {
				t.Errorf("records as the keep writes its own = %+v, %v; want the kept home's", records, err)
				return
			}
			takenBy(t, peer, records[0], "t2")
		}
		keepOne(t, f, f.homesOver(t, "f1eet/node-1", time.Time{}, uses))
		if got := lossOf(t, f, "t1"); !raced || got != executorkeep.BoxTaken {
			t.Errorf("the record (raced %v) says the home went as %q, want taken", raced, got)
		}
	})
}

// A HOME WHOSE DELETE FAILED IS STILL TAKEN: the claim stays beside the reason
// already written, and a later turn takes it and writes it taken.
//
// Mutation: refuse a take whose record names a reason, or leave that reason
// over the take, and this goes red.
func TestAHomeWhoseDeleteFailedIsStillTaken(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, read := keepOneFor(t, f, homes, "swe")
	onClaims(f, "delete", func(k8stesting.Action) (bool, error) { return true, errors.New("the API server is away") })
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	node.Drop(t, read, executorkeep.BoxMismatch)
	if claims, got := f.cluster.Claims(), lossOf(t, f, "t1"); len(claims) != 1 || got != executorkeep.BoxMismatch {
		t.Fatalf("claims %v, the record %q; want the home there and why it was to go", claims, got)
	}
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != "" || counted != "in_place/" {
		t.Errorf("the next turn's take = %q, counted %q; want the home taken", loss, counted)
	}
	if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
		t.Errorf("the record then says %q, want taken", got)
	}
}

// A TAKEN HOME IS RECORDED TAKEN HOWEVER ITS TAKE ENDS: its launch cancelled
// as the claim was written, its claim's write landed though it answered an
// error, the store away until the taker keeps or drops the home, or the taker's
// node gone, its claim left to the sweep. A sibling turn is else told the home
// was deleted outside the engine.
//
// Mutation: write it under the launch's context, answer the failed write as the
// take's, skip the write at the taker's keep or at its drop, or sweep the claim
// with none, and a case goes red.
func TestATakenHomeIsRecordedTakenHoweverItsTakeEnds(t *testing.T) {
	t.Parallel()
	type taker struct {
		f     *kubeFixture
		homes *sandbox.KubeHomes
		uses  *lossUses
		read  sandbox.KeptBox
	}
	for _, tc := range []struct {
		name string
		take func(t *testing.T, r taker)
	}{
		{"its launch cancelled", func(t *testing.T, r taker) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			onClaims(r.f, "update", func(k8stesting.Action) (bool, error) { cancel(); return false, nil })
			if lost, err := r.homes.KeptRecords().Take(ctx, sandbox.KeptBox{Box: r.read.Box, Turn: "t1"}, "t2", ""); err != nil || lost != "" {
				t.Errorf("Take = %q, %v; want it won", lost, err)
			}
			if ctx.Err() == nil {
				t.Error("the launch was never cancelled")
			}
		}},
		{"its write landed unanswered", func(t *testing.T, r taker) {
			onClaims(r.f, "update", func(a k8stesting.Action) (bool, error) {
				sent := a.(k8stesting.UpdateAction).GetObject().(*corev1.PersistentVolumeClaim)
				r.f.cluster.SetClaim(sent.Name, func(c *corev1.PersistentVolumeClaim) {
					c.Labels, c.Annotations = sent.Labels, sent.Annotations
				})
				return false, errors.New("connection reset by peer")
			})
			takenBy(t, r.homes, r.read, "t2")
		}},
		{"the store away until its keep", func(t *testing.T, r taker) {
			r.uses.down.Store(true)
			takenBy(t, r.homes, r.read, "t2")
			box, _, err := r.homes.TakeBox(t.Context(), r.read, conversing("t2"))
			if err != nil {
				t.Fatalf("TakeBox: %v", err)
			}
			r.uses.down.Store(false)
			facts, err := r.homes.KeepBox(t.Context(), box.ID(), nil, nil)
			if err != nil {
				t.Fatalf("KeepBox: %v", err)
			}
			if err := r.homes.KeptRecords().Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t2",
				SetupKey: facts.SetupKey, BoxSince: r.read.BoxSince}); err != nil {
				t.Fatalf("Keep: %v", err)
			}
			if got := lossOf(t, r.f, "t2"); got != executorkeep.BoxGone {
				t.Errorf("the taker's own home is recorded %q, want gone until a reason says otherwise", got)
			}
		}},
		{"the store away until its drop", func(t *testing.T, r taker) {
			r.uses.down.Store(true)
			takenBy(t, r.homes, r.read, "t2")
			r.uses.down.Store(false)
			r.read.TakenBy = "t2"
			if err := r.homes.KeptRecords().Forget(t.Context(), r.read); err != nil || len(r.f.cluster.Claims()) != 0 {
				t.Errorf("Forget = %v, claims %v; want the home gone", err, r.f.cluster.Claims())
			}
		}},
		{"its node gone", func(t *testing.T, r taker) {
			r.uses.down.Store(true)
			takenBy(t, r.homes, r.read, "t2")
			jobStarted(t, r.homes, r.read.Box, "t2")
			r.uses.down.Store(false)
			for range 2 {
				if _, err := r.homes.Meter(t.Context(), nil); err != nil {
					t.Errorf("Meter: %v", err)
				}
			}
			if claims := r.f.cluster.Claims(); len(claims) != 0 {
				t.Errorf("claims %v are left after two passes, want the orphan swept", claims)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			uses := &lossUses{KubeUses: f.uses}
			homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
			sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, 0)
			_, read := keepOne(t, f, homes)
			tc.take(t, taker{f, homes, uses, read})
			if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
				t.Errorf("the record says the home went as %q, want taken", got)
			}
		})
	}
}

// THE TAKER'S OWN REASON STAYS once it wrote it, storage no node reached or a
// last setup not known: its drop again, or a sweep of the claim it left, says no
// more than that.
//
// Mutation: let taken replace either, and this goes red.
func TestAnUnreachableHomeStaysUnreachable(t *testing.T) {
	t.Parallel()
	for _, own := range []executorkeep.BoxLoss{executorkeep.BoxClaimUnreachable, executorkeep.BoxSetupUnknown} {
		t.Run(string(own), func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, read := keepOne(t, f, homes)
			takenBy(t, homes, read, "t2")
			read.TakenBy = "t2"
			for _, reason := range []executorkeep.BoxLoss{own, ""} {
				read.Gone = reason
				if err := homes.KeptRecords().Forget(t.Context(), read); err != nil {
					t.Fatalf("Forget: %v", err)
				}
			}
			if got := lossOf(t, f, "t1"); got != own {
				t.Errorf("the record says the home went as %q, want %q", got, own)
			}
		})
	}
}

// podsMade counts the pods the cluster is asked to make from here on.
func podsMade(f *kubeFixture) *atomic.Int64 {
	var made atomic.Int64
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("create", "pods",
		func(k8stesting.Action) (bool, runtime.Object, error) { made.Add(1); return false, nil, nil })
	return &made
}

// A HOME WHOSE LAST SETUP IS UNKNOWN ENDS WITH THE BOX THAT TOOK IT, if one was
// made. One kept with no memory record is let go by its taker before any pod is
// made over it. One whose record proves not the engine's is by then in a new
// pod, so the drop ends that one, not the one the home was kept from, and the
// claim goes after it. Why is written once, for every turn that asks later.
//
// Mutation: take a home with no record, and a pod is made; drop a taken one
// under the id of the box it was kept from, and the new pod runs on over a
// deleted claim; have the box's end write taken, and the reason needs a second
// write of its own.
func TestAHomeWhoseLastSetupIsUnknownEndsWithTheBoxThatTookIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		record string // the memory record the home was kept with
		away   bool   // the store refuses throughout
		made   int64
	}{
		"no record":                           {},
		"no record, no store":                 {away: true},
		"a record not the engine's":           {record: "m-1", made: 1},
		"a record not the engine's, no store": {record: "m-1", away: true, made: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			uses := &lossUses{KubeUses: f.uses}
			homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
			sandbox.RetryKubeTooksEvery(homes.KubeBoxes, time.Millisecond)
			old, _ := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code",
				MemoryLaunch: tc.record, BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			node.RevertsSetup(t, "m-1", nil)
			made := podsMade(f)
			uses.down.Store(tc.away)
			uses.reads.Store(0)
			if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxSetupUnknown ||
				counted != "fresh/setup_unknown" {
				t.Errorf("the launch = %q, counted %q; want setup_unknown", loss, counted)
			}
			if got := made.Load(); got != tc.made {
				t.Errorf("the launch made %d pods over the home of %s, want %d", got, old, tc.made)
			}
			if pods, claims := f.cluster.Pods(), f.cluster.Claims(); len(pods) != 0 || len(claims) != 0 {
				t.Errorf("pods %v and claims %v are left, want any box that took the home ended and its claim gone",
					pods, claims)
			}
			if tc.away {
				want := int64(retry.DefaultBackoff.Steps + sandbox.KubeTookTries)
				if got := uses.reads.Load(); got != want {
					t.Errorf("the launch tried the record %d times, want %d: the take's and one end's", got, want)
				}
				return
			}
			if loss, counted := node.Take(t, "t1", "t3", conversing("t3")); loss != executorkeep.BoxSetupUnknown ||
				counted != "fresh/setup_unknown" {
				t.Errorf("a sibling's take after it = %q, counted %q; want setup_unknown", loss, counted)
			}
		})
	}
}

// A BOX KEPT ON A NODE'S DISK IS NEVER ASKED OF THE KUBERNETES CELL: a cluster
// that does not answer fails neither its lead's read nor its count, and is not
// asked. A turn whose end named no node may have left a home there, so that
// cluster's silence is the read's error; and a next turn whose lead was read
// before the home was kept is counted `failed`.
//
// Mutation: ask the cell whatever the end named, at the lead's read or at the
// take, or count a launch with no lead for a home waiting there `not_kept`, and
// this goes red.
func TestABoxKeptOnANodesDiskIsNotAskedOfTheCell(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	keepOneFor(t, f, homes, "swe")
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	node.NoLead = true
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxFailed ||
		counted != "fresh/failed" {
		t.Errorf("a launch with no lead for the home waiting = %q, counted %q; want failed", loss, counted)
	}
	node.NoLead = false
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, 2*time.Second, time.Hour, time.Second, time.Hour)
	var asked atomic.Int64
	onClaims(f, "list", func(k8stesting.Action) (bool, error) {
		asked.Add(1)
		return true, errors.New("the API server is away")
	})
	if err := node.LeadRead(t, "t1", "node-9"); err != nil {
		t.Errorf("the lead's read of a box node-9 keeps = %v, want the cell not asked", err)
	}
	node.KeptOn = "node-9"
	if loss, counted := node.Take(t, "t1", "t3", conversing("t3")); loss != executorkeep.BoxElsewhere ||
		counted != "fresh/elsewhere" {
		t.Errorf("the take of a box node-9 keeps = %q, counted %q; want elsewhere", loss, counted)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the cell was asked %d times for a box node-9 keeps, want never", n)
	}
	if err := node.LeadRead(t, "t1", ""); err == nil || asked.Load() == 0 {
		t.Errorf("the lead's read of a home the cell could not be asked for = %v after %d calls, want its error",
			err, asked.Load())
	}
}

// A BOX WAITING ON THIS NODE'S DISK FITS NO KUBERNETES LAUNCH: its conversation
// moved to the cluster, so no turn continues in it, and it is let go and counted
// `mismatch` rather than left to hold disk until its age.
//
// Mutation: look for it among the cell's homes, which hold none, and it is
// counted `not_kept` with its box left; this goes red.
func TestABoxWaitingOnThisNodeIsLetGoWhenItsConversationMovesToTheCluster(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	node := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-1"), f.cluster.Now())
	onDisk := node.KeepOnDisk(t, "t1")
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxMismatch ||
		counted != "fresh/mismatch" {
		t.Errorf("the launch on the cluster = %q, counted %q; want mismatch", loss, counted)
	}
	if r, there := onDisk(); there || r.Gone != executorkeep.BoxMismatch {
		t.Errorf("the box is there %v, its record gone as %q; want it let go as mismatch", there, r.Gone)
	}
}

// A LAUNCH CANCELLED AS ITS HOME WENT IS STILL TOLD WHY: the claim was read gone
// past the cancellation, so its reason is too.
//
// Mutation: read the reason under the launch's context and this goes red.
func TestALaunchCancelledAsItsHomeWentReadsWhy(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	_, read := keepOne(t, f, f.homes(t, "f1eet/node-1"))
	homes := f.homesOver(t, "f1eet/node-2", time.Time{}, &lossUses{KubeUses: f.uses})
	kept, _, err := f.uses.KeptHome(t.Context(), "t1")
	if err != nil {
		t.Fatalf("KeptHome: %v", err)
	}
	kept.Loss = string(executorkeep.BoxAged)
	if wrote, err := f.uses.UpdateKeptHome(t.Context(), kept); err != nil || !wrote {
		t.Fatalf("UpdateKeptHome = %v, %v", wrote, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	onClaims(f, "get", func(action k8stesting.Action) (bool, error) {
		cancel()
		return true, apierrors.NewNotFound(corev1.Resource("persistentvolumeclaims"),
			action.(k8stesting.GetAction).GetName())
	})
	lost, err := homes.KeptRecords().Take(ctx, sandbox.KeptBox{Box: read.Box, Turn: read.Turn}, "t2", "")
	if err != nil || lost != executorkeep.BoxAged || ctx.Err() == nil {
		t.Errorf("Take = %q, %v (cancelled %v); want aged", lost, err, ctx.Err() != nil)
	}
}

// tookWhileAway has t2 take the home t1 left into a new pod while the store
// answers nothing, so its record still says gone. It answers the taker's homes,
// their store, up again, and the new box.
func tookWhileAway(t *testing.T, f *kubeFixture) (*sandbox.KubeHomes, *lossUses, sandbox.Sandbox) {
	t.Helper()
	uses := &lossUses{KubeUses: f.uses}
	homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
	_, read := keepOneFor(t, f, homes, "swe")
	uses.down.Store(true)
	takenBy(t, homes, read, "t2")
	box, _, err := homes.TakeBox(t.Context(), read, conversing("t2"))
	if err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	jobStarted(t, homes, read.Box, "t2")
	uses.down.Store(false)
	if got := lossOf(t, f, "t1"); got != executorkeep.BoxGone {
		t.Fatalf("the record says the home went as %q, want gone: the store was away at the take", got)
	}
	return homes, uses, box
}

// A TAKEN HOME IS RECORDED TAKEN BY WHATEVER ENDS ITS BOX, before the pod goes
// and its claim with it, where the store was away at the take: the node that
// took it, another once that one restarted, or the meter removing the ended pod
// its node left. Until then its claim says so, and a sibling reads it there.
//
// Mutation: name no turn on the pod, write nothing at any of these ends, or
// write it once the pod is deleted, and a case goes red.
func TestATakenHomeIsRecordedTakenByWhateverEndsItsBox(t *testing.T) {
	t.Parallel()
	kill := func(t *testing.T, homes *sandbox.KubeHomes, box sandbox.Sandbox) {
		if err := homes.Kill(t.Context(), box.ID()); err != nil {
			t.Errorf("Kill: %v", err)
		}
	}
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, f *kubeFixture, taker *sandbox.KubeHomes, box sandbox.Sandbox)
	}{
		{"its own node", func(t *testing.T, _ *kubeFixture, taker *sandbox.KubeHomes, box sandbox.Sandbox) {
			kill(t, taker, box)
		}},
		{"another node", func(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, box sandbox.Sandbox) {
			kill(t, f.homes(t, "f1eet/node-2"), box)
		}},
		{"the meter, of a pod its node left", func(t *testing.T, f *kubeFixture, _ *sandbox.KubeHomes, box sandbox.Sandbox) {
			f.cluster.End(box.ID(), corev1.PodFailed, "Error")
			f.cluster.Advance(sandbox.KubeEndedGrace + time.Minute)
			if _, err := f.homes(t, "f1eet/node-2").Meter(t.Context(), nil); err != nil {
				t.Errorf("Meter: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			taker, _, box := tookWhileAway(t, f)
			node := sandbox.NewKeptHomesNode(t, f.homes(t, "f1eet/node-3"), f.cluster.Now())
			if loss, counted := node.Take(t, "t1", "t3", conversing("t3")); loss != executorkeep.BoxTaken ||
				counted != "fresh/taken" {
				t.Errorf("a sibling's take while the box lives = %q, counted %q; want taken", loss, counted)
			}
			var atDelete atomic.Value
			f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "pods",
				func(k8stesting.Action) (bool, runtime.Object, error) {
					kept, _, _ := f.uses.KeptHome(context.Background(), "t1")
					atDelete.CompareAndSwap(nil, kept.Loss)
					return false, nil, nil
				})
			tc.end(t, f, taker, box)
			if _, held := f.cluster.Pod(box.ID()); held || len(f.cluster.Claims()) != 0 {
				t.Fatalf("the pod is held %v, claims %v; want both gone", held, f.cluster.Claims())
			}
			if got := atDelete.Load(); got != string(executorkeep.BoxTaken) {
				t.Errorf("at the pod's delete the record said %v, want taken", got)
			}
			if loss, counted := node.Take(t, "t1", "t4", conversing("t4")); loss != executorkeep.BoxTaken ||
				counted != "fresh/taken" {
				t.Errorf("a sibling's take once the box ended = %q, counted %q; want taken", loss, counted)
			}
		})
	}
}

// A LAUNCH THAT DROPS THE HOME IT TOOK IS HELD FOR ONE END'S WRITES, NOT TWO, where the store is away: the box's teardown makes them, so the take's
// drop after it makes none. Where the pod was gone already and no teardown ran,
// or it wrote another turn's home, the drop makes them.
//
// Mutation: have the drop write whatever the teardown did and the first case
// goes red; have it never write and the second does; have it skip for a
// teardown that wrote any home and the third does.
func TestATakesDropWritesTheTakenHomeOnce(t *testing.T) {
	t.Parallel()
	t.Run("its memory record not the engine's", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		uses := &lossUses{KubeUses: f.uses}
		homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
		sandbox.RetryKubeTooksEvery(homes.KubeBoxes, time.Millisecond)
		old, _ := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code",
			MemoryLaunch: "m-1", BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		node.RevertsSetup(t, "m-1", nil)
		uses.down.Store(true)
		uses.reads.Store(0)
		loss, counted := node.Take(t, "t1", "t2", conversing("t2"))
		if loss != executorkeep.BoxSetupUnknown || counted != "fresh/setup_unknown" {
			t.Errorf("the launch = %q, counted %q; want setup_unknown", loss, counted)
		}
		if claims := f.cluster.Claims(); len(claims) != 0 {
			t.Errorf("claims %v are left of %s, want its home gone", claims, old)
		}
		if got, want := uses.reads.Load(), int64(retry.DefaultBackoff.Steps+sandbox.KubeTookTries); got != want {
			t.Errorf("the launch tried the record %d times, want %d: the take's and one end's", got, want)
		}
	})
	t.Run("its pod gone first", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes, _, box := tookWhileAway(t, f)
		if err := f.cluster.API().Core.CoreV1().Pods(kubeNamespace).Delete(t.Context(), box.ID(),
			metav1.DeleteOptions{}); err != nil {
			t.Fatalf("deleting the pod: %v", err)
		}
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		node.Drop(t, sandbox.KeptBox{Box: box.ID(), Turn: "t1", TakenBy: "t2", Placement: sandbox.Kubernetes}, "")
		if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
			t.Errorf("the record says the home went as %q, want taken", got)
		}
	})
	t.Run("its pod names another turn's home", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes, _, box := tookWhileAway(t, f)
		node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
		node.Drop(t, sandbox.KeptBox{Box: box.ID(), Turn: "t0", TakenBy: "t2", Placement: sandbox.Kubernetes}, "")
		for _, turn := range []string{"t0", "t1"} { // THE DROP'S, AND THE POD'S
			if got := lossOf(t, f, turn); got != executorkeep.BoxTaken {
				t.Errorf("%s's record says its home went as %q, want taken", turn, got)
			}
		}
	})
}

// backPastATake has uses, which is down, answer again once it refused as many
// reads as a take makes.
func backPastATake(uses *lossUses) {
	reads := 0
	var read func()
	read = func() {
		if reads++; reads > retry.DefaultBackoff.Steps {
			uses.down.Store(false)
			return
		}
		uses.beforeRead = read
	}
	uses.beforeRead = read
}

// A BOX'S END WAITS FOR A STORE THAT COMES BACK, LONGER THAN A TAKE DOES, AND
// ENDS ALL THE SAME FOR ONE THAT DOES NOT: that one leaves the record as it
// was, and says so. The drop of a take that failed waits as long, its home going
// with it. A reason the taker gave already stays.
//
// Mutation: try either as often as a take does, keep the pod where the write
// failed, or write taken over claim_unreachable, and this goes red.
//
// Not parallel: it captures the process-wide logger ([sandbox.CapturedLogs]).
func TestABoxesEndOutwaitsAStoreThatIsAway(t *testing.T) {
	ended := func(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, box sandbox.Sandbox,
		want executorkeep.BoxLoss) {
		t.Helper()
		sandbox.RetryKubeTooksEvery(homes.KubeBoxes, time.Millisecond)
		if err := homes.Kill(t.Context(), box.ID()); err != nil {
			t.Errorf("Kill: %v", err)
		}
		if _, held := f.cluster.Pod(box.ID()); held {
			t.Error("the box's pod is still there")
		}
		if got := lossOf(t, f, "t1"); got != want {
			t.Errorf("the record says the home went as %q, want %q", got, want)
		}
	}
	t.Run("back within it", func(t *testing.T) {
		f := newKeptKube(t)
		homes, uses, box := tookWhileAway(t, f)
		uses.down.Store(true)
		backPastATake(uses)
		ended(t, f, homes, box, executorkeep.BoxTaken)
	})
	t.Run("back within it, for a take that failed", func(t *testing.T) {
		f := newKeptKube(t)
		uses := &lossUses{KubeUses: f.uses}
		homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
		sandbox.RetryKubeTooksEvery(homes.KubeBoxes, time.Millisecond)
		_, read := keepOne(t, f, homes)
		uses.down.Store(true)
		takenBy(t, homes, read, "t2")
		backPastATake(uses)
		read.TakenBy = "t2"
		if err := homes.KeptRecords().Forget(t.Context(), read); err != nil || len(f.cluster.Claims()) != 0 {
			t.Fatalf("the taker's drop = %v, claims %v; want the home gone", err, f.cluster.Claims())
		}
		if got := lossOf(t, f, "t1"); got != executorkeep.BoxTaken {
			t.Errorf("the record says the home went as %q, want taken", got)
		}
	})
	t.Run("never back", func(t *testing.T) {
		f := newKeptKube(t)
		homes, uses, box := tookWhileAway(t, f)
		uses.down.Store(true)
		logs := sandbox.CapturedLogs(t)
		ended(t, f, homes, box, executorkeep.BoxGone)
		if said := logs(); !strings.Contains(said, "kubernetes_home_loss_unrecorded") ||
			!strings.Contains(said, "turn_id=t1") {
			t.Errorf("the end said nothing of the write it lost:\n%s", said)
		}
	})
	t.Run("the taker's reason given", func(t *testing.T) {
		f := newKeptKube(t)
		homes, _, box := tookWhileAway(t, f)
		kept, _, err := f.uses.KeptHome(t.Context(), "t1")
		if err != nil {
			t.Fatalf("KeptHome: %v", err)
		}
		kept.Loss = string(executorkeep.BoxClaimUnreachable)
		if wrote, err := f.uses.UpdateKeptHome(t.Context(), kept); err != nil || !wrote {
			t.Fatalf("UpdateKeptHome = %v, %v", wrote, err)
		}
		ended(t, f, homes, box, executorkeep.BoxClaimUnreachable)
	})
}

// A HOME WHOSE KEEP LANDED UNANSWERED STAYS FOR ITS NEXT TURN: the record lies
// on the claim, so an ending that cannot tell whether it landed ends the box and
// leaves the claim, which the next turn takes where the record is there, and the
// orphan sweep deletes where it is not.
//
// Mutation: forget the record as a box's on the node's disk is, and the home
// goes with it.
func TestAHomeWhoseKeepLandedUnansweredStaysForItsNextTurn(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	box, record := keepOneFor(t, f, homes, "swe")
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	if err := node.KeepUnanswered(t, record); err == nil {
		t.Fatal("the premise: a keep nothing answered was said to land")
	}
	// WHAT THE ENDING THEN DOES: the box is reclaimed.
	if err := homes.Kill(t.Context(), box); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if claims := f.cluster.Claims(); len(claims) != 1 {
		t.Fatalf("claims %v are left, want the kept home's", claims)
	}
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != "" {
		t.Errorf("the next turn's take = %q, counted %q; want the kept home", loss, counted)
	}
}

// A HOME WHOSE RECORD CANNOT BE READ STAYS FOR ITS NEXT TURN: an ending run again
// after its keep, the API server listing no claim, retires the pod the keep left
// and nothing else. The record lies on the home, so forgetting it, as a box's on
// the node's disk is forgotten there, would delete the turn's work.
//
// Mutation: forget the record of any cell's box by its turn, and the home goes.
func TestAHomeWhoseRecordCannotBeReadStaysForItsNextTurn(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	// THE KEEP'S OWN END OF THE POD FAILS, so one is left for the ending.
	stuck := true
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "pods",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return stuck, nil, errors.New("the API server is restarting")
		})
	box, record := keepOneFor(t, f, homes, "swe")
	stuck = false
	if pods := f.cluster.Pods(); len(pods) != 1 {
		t.Fatalf("the premise: pods %v are up beside the kept home, want its box's", pods)
	}
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	node.EndUnread(t, record)
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the ending left pods %v of box %s running", pods, box)
	}
	if left, kept := node.Left(t, "t1"); !kept || left.Box != box {
		t.Fatalf("the home's record is %+v (%v), want box %s's still there", left, kept, box)
	}
	if loss, counted := node.Take(t, "t1", "t2", conversing("t2")); loss != "" {
		t.Errorf("the next turn's take = %q, counted %q; want the kept home", loss, counted)
	}
}
