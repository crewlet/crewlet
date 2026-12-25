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
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

const homeClass = "gold"

// keptClass is a storage class a home is kept on: bound at its claim's first
// pod, its volume deleted with its claim.
func keptClass(name string, mode storagev1.VolumeBindingMode,
	reclaim corev1.PersistentVolumeReclaimPolicy) storagev1.StorageClass {
	return storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "ebs.csi.aws.com",
		VolumeBindingMode: &mode, ReclaimPolicy: &reclaim}
}

// homes is the kubernetes cell of the node named owner keeping homes on the
// fixture's class.
func (f *kubeFixture) homes(t *testing.T, owner string) *sandbox.KubeHomes {
	t.Helper()
	return f.homesUnder(t, owner, time.Time{})
}

// homesUnder is [kubeFixture.homes] built from a revision activated at.
func (f *kubeFixture) homesUnder(t *testing.T, owner string, activated time.Time) *sandbox.KubeHomes {
	t.Helper()
	return f.homesOver(t, owner, activated, f.uses)
}

// homesOver is [kubeFixture.homesUnder] over the fleet's store uses.
func (f *kubeFixture) homesOver(t *testing.T, owner string, activated time.Time, uses sandbox.KubeUses) *sandbox.KubeHomes {
	t.Helper()
	opts := f.options(owner, uses)
	opts.StorageClass, opts.HomeBytes, opts.Activated = homeClass, 1<<30, activated
	boxes, err := sandbox.NewKubeBoxes(opts)
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	homes, err := sandbox.NewKubeHomes(boxes)
	if err != nil {
		t.Fatalf("NewKubeHomes: %v", err)
	}
	return homes
}

func newKeptKube(t *testing.T) *kubeFixture {
	t.Helper()
	f := newKube(t)
	f.cluster.AddClass(keptClass(homeClass, storagev1.VolumeBindingWaitForFirstConsumer,
		corev1.PersistentVolumeReclaimDelete))
	return f
}

// conversing is a run box's spec for turn of a conversation.
func conversing(turn string) sandbox.Spec {
	return sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: turn, Conversation: "conv-1"}
}

// claimOfPod is the claim pod mounts at its home, "" for none.
func claimOfPod(t *testing.T, f *kubeFixture, pod string) string {
	t.Helper()
	p, ok := f.cluster.Pod(pod)
	if !ok {
		t.Fatalf("no pod %s", pod)
	}
	for _, v := range p.Spec.Volumes {
		if v.Name == "home" && v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

func run(t *testing.T, box sandbox.Sandbox, cmd string) string {
	t.Helper()
	res, err := box.Exec(t.Context(), cmd, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%q in %s = %+v, %v", cmd, box.ID(), res, err)
	}
	return res.Stdout
}

// keepOne makes turn t1's box on homes, writes a file in its home, and keeps
// it with its record: the box's id and the record as a node lists it.
func keepOne(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes) (string, sandbox.KeptBox) {
	t.Helper()
	return keepOneSince(t, f, homes, f.cluster.Now())
}

// keepOneSince is [keepOne] of a box dated since.
func keepOneSince(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, since time.Time) (string, sandbox.KeptBox) {
	t.Helper()
	return keepOneOf(t, homes, sandbox.KeptBox{BoxSince: coord.StoredOn[coord.InRuns](since)})
}

// keepOneFor is [keepOne] of the seat handle's box.
func keepOneFor(t *testing.T, f *kubeFixture, homes *sandbox.KubeHomes, handle string) (string, sandbox.KeptBox) {
	t.Helper()
	return keepOneOf(t, homes, sandbox.KeptBox{Handle: handle, Harness: "claude-code",
		BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
}

// keepOneOf is [keepOne] recorded with record's seat and date.
func keepOneOf(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox) (string, sandbox.KeptBox) {
	t.Helper()
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	run(t, box, "printf kept > notes.txt")
	facts, err := homes.KeepBox(t.Context(), box.ID(), nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	record.Box, record.Turn, record.Placement = box.ID(), "t1", sandbox.Kubernetes
	record.SetupKey, record.Bytes = facts.SetupKey, facts.Bytes
	if err := homes.KeptRecords().Keep(t.Context(), record); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	records, err := homes.KeptRecords().List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	idx := slices.IndexFunc(records, func(r sandbox.KeptBox) bool { return r.Box == box.ID() })
	if idx < 0 {
		t.Fatalf("the kept home's record is not listed: %+v", records)
	}
	return box.ID(), records[idx]
}

// A CONVERSATION'S KUBERNETES BOX KEEPS ITS HOME ON A CLAIM ANY NODE TAKES: the
// box's pod mounts a claim of the class; the keep scans the home of the
// values handed in, ends the pod and leaves the claim with no owner and its
// record; another node's take wins the record once, and its new pod mounts
// the same claim, the home's files in it.
//
// Mutation: mount the pod's own home, keep the claim owned by its pod (the
// collector takes it), let a second take win, or skip the scan, and this goes
// red.
func TestAConversationsKubernetesHomeIsKeptOnAClaimAnotherNodeTakes(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	a, b := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
	box, _, err := a.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	claim := claimOfPod(t, f, box.ID())
	if claim == "" {
		t.Fatal("the conversation's box mounts no claim at its home")
	}
	run(t, box, "printf kept > notes.txt && printf 'sk-test-abcdefgh' > token && mkdir -p cache && "+
		"printf x > 'cache/sk-test-abcdefgh'")
	facts, err := a.KeepBox(t.Context(), box.ID(), []string{"sk-test-abcdefgh"})
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if want := []string{"workspace/cache/(a name in it)", "workspace/token"}; !slices.Equal(facts.Removed, want) {
		t.Errorf("the keep removed %v, want %v", facts.Removed, want)
	}
	if facts.Bytes != int64(len("kept")) {
		t.Errorf("the kept home holds %d bytes, want %d", facts.Bytes, len("kept"))
	}
	if _, ok := f.cluster.Pod(box.ID()); ok {
		t.Error("the kept box's pod is still there")
	}
	held, ok := f.cluster.Claim(claim)
	if !ok || len(held.OwnerReferences) != 0 {
		t.Fatalf("the kept home's claim = %+v (%v), want it held with no owner", held.OwnerReferences, ok)
	}
	if err := a.KeptRecords().Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1",
		Placement: sandbox.Kubernetes, SetupKey: facts.SetupKey}); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	records, err := b.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 || records[0].Box != box.ID() || records[0].Turn != "t1" {
		t.Fatalf("another node lists %+v, %v; want the kept home's record", records, err)
	}
	if lost, err := b.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1"}, "t2", ""); err != nil || lost != "" {
		t.Fatalf("the first take = %q, %v; want it won", lost, err)
	}
	if lost, err := a.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1"}, "t9", ""); err != nil || lost != executorkeep.BoxTaken {
		t.Fatalf("a second take = %q, %v; want it lost", lost, err)
	}
	records, _ = b.KeptRecords().List(t.Context())
	taken, outcome, err := b.TakeBox(t.Context(), records[0], conversing("t2"))
	if err != nil || outcome != executorkeep.BoxInPlace {
		t.Fatalf("TakeBox = %v, %v; want the home in place", outcome, err)
	}
	if taken.ID() == box.ID() || claimOfPod(t, f, taken.ID()) != claim {
		t.Fatalf("the take's box %s mounts %q, want a new pod on claim %s", taken.ID(),
			claimOfPod(t, f, taken.ID()), claim)
	}
	scrubbed := "cat notes.txt; [ -e token ] || [ -e cache/sk-test-abcdefgh ] || echo ' scrubbed'"
	if got := run(t, taken, scrubbed); got != "kept scrubbed\n" {
		t.Errorf("the taken home says %q, want the kept file without what the scan removed", got)
	}
	if held, _ := f.cluster.Claim(claim); len(held.OwnerReferences) != 1 ||
		held.OwnerReferences[0].Name != taken.ID() {
		t.Errorf("the taken claim's owners = %+v, want the new pod", held.OwnerReferences)
	}
}

// A KEPT HOME'S CLAIM HOLDS WHAT IT WAS HANDED FOR ITS TAKER ALONE, on whichever node, and
// a home taken again is scrubbed of it in its new pod, the work left as it is.
//
// Mutations, each red: take over a set the listing did not name; let another turn write
// it; leave the file with the value.
func TestAKeptHomesClaimHoldsWhatItWasHandedAndItsTakeScrubsIt(t *testing.T) {
	t.Parallel()
	const handed = "sk-test-abcdefgh"
	f := newKeptKube(t)
	a, b := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
	box, _, err := a.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	run(t, box, "printf kept > notes.txt && printf 'key "+handed+"' > server.json")
	facts, err := a.KeepBox(t.Context(), box.ID(), nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	kept := sandbox.KeptBox{Box: box.ID(), Turn: "t1", Placement: sandbox.Kubernetes, SetupKey: facts.SetupKey}
	if err = a.KeptRecords().Keep(t.Context(), kept); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if err = a.KeptRecords().Change(t.Context(), kept, handing("early")); err == nil {
		t.Error("a home nobody took was handed something")
	}
	if lost, takeErr := a.KeptRecords().Take(t.Context(), kept, "t2", "first"); takeErr != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, takeErr)
	}
	if lost, takeErr := b.KeptRecords().Take(t.Context(), kept, "t2", "again"); takeErr != nil || lost == "" {
		t.Errorf("a take by the listing of before the last take = %q, %v; want it lost", lost, takeErr)
	}
	theirs := claimedNow(t, b, box.ID())
	theirs.TakenBy = "t9"
	if err = b.KeptRecords().Change(t.Context(), theirs, handing("theirs")); err == nil {
		t.Error("another turn wrote what the home was handed")
	}
	first := claimedNow(t, b, box.ID())
	for range 2 { // ASKED AGAIN, its first answer lost
		if err = b.KeptRecords().Change(t.Context(), first, handing("second")); err != nil {
			t.Fatalf("Change: %v", err)
		}
	}
	if err = a.KeptRecords().Change(t.Context(), first, handing("another launch's")); err == nil {
		t.Error("another launch of the turn wrote over what this one had the home handed")
	}
	records, err := b.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 || records[0].Handed != "second" || records[0].TakenBy != "t2" {
		t.Fatalf("the claim reads back as %+v, %v; want t2's home handed the second set", records, err)
	}
	taken, _, err := b.TakeBox(t.Context(), records[0], conversing("t2"))
	if err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	removed, err := b.ScrubHome(t.Context(), taken, []string{handed})
	if err != nil || len(removed) != 1 || !strings.HasSuffix(removed[0], "server.json") {
		t.Fatalf("ScrubHome = %q, %v; want the one path it removed", removed, err)
	}
	if got := run(t, taken, "cat notes.txt; [ -e server.json ] || echo ' scrubbed'"); got != "kept scrubbed\n" {
		t.Errorf("the taken home says %q, want the work without the file that held the value", got)
	}
	// THE NEW POD OWNS THE CLAIM by now, and the taker's launch still adds to its set.
	if err = b.KeptRecords().Change(t.Context(), claimedNow(t, b, box.ID()), handing("third")); err != nil {
		t.Errorf("Change once its pod is made: %v", err)
	}
	records, err = b.KeptRecords().List(t.Context())
	if err != nil || !sandbox.TookBox(records, "t2", taken.ID()) || sandbox.TookBox(records, "t2", box.ID()) {
		t.Errorf("the claim's record %+v, %v is not that of the box %s that has the home alone", records, err, taken.ID())
	}
}

// A CLAIM A LATER BUILD WROTE THE RECORD OF IS LEFT AS IT IS by a take and by a launch's set.
//
// Mutation: have either pass over the build that wrote it.
func TestALaterBuildsClaimIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	rewritten := func(old, later string) string {
		t.Helper()
		var now string
		f.cluster.SetClaim(record.ClaimName(), func(c *corev1.PersistentVolumeClaim) {
			now = strings.Replace(c.Annotations[recordAnnotation], old, later, 1)
			if now == c.Annotations[recordAnnotation] {
				t.Errorf("the premise: the record %s holds no %s", now, old)
			}
			c.Annotations[recordAnnotation] = now
		})
		return now
	}
	unwritten := func(what, want string) {
		t.Helper()
		if c, _ := f.cluster.Claim(record.ClaimName()); c.Annotations[recordAnnotation] != want {
			t.Errorf("after %s the record is %s, want %s", what, c.Annotations[recordAnnotation], want)
		}
	}
	later := rewritten(`"Version":1`, `"Version":2,"AlsoHeld":"x"`)
	if lost, err := homes.KeptRecords().Take(t.Context(), record, "t2", "set"); err != nil || lost == "" {
		t.Errorf("a take of a later build's home = %q, %v; want it lost", lost, err)
	}
	unwritten("the take", later)
	later = rewritten(`"Version":2`, `"TakenBy":"t2","Version":2`)
	if err := homes.KeptRecords().Change(t.Context(), claimedNow(t, homes, record.Box), handing("set")); !sandbox.LaterBuild(err) {
		t.Errorf("a set written over a later build's record: %v", err)
	}
	unwritten("the set's write", later)
}

// A KEEP THAT FAILS SAYS WHERE, NEVER A HANDED VALUE: its error is logged, and a
// file's name may hold one.
//
// Mutation, red: put what the scan said in the error as it stands.
func TestAFailedKeepNamesTheDirectoryAndNoValue(t *testing.T) {
	t.Parallel()
	const handed = "sk-test-abcdefgh"
	homes := newKeptKube(t).homes(t, "f1eet/node-1")
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	// A directory named by the value holds one that cannot be entered.
	run(t, box, "mkdir -p "+handed+"/closed && printf x > "+handed+"/closed/file && chmod 400 "+handed+"/closed")
	t.Cleanup(func() {
		_, _ = box.Exec(context.WithoutCancel(t.Context()), "chmod 700 "+handed+"/closed", sandbox.ExecOptions{})
	})
	_, err = homes.KeepBox(t.Context(), box.ID(), []string{handed})
	if err == nil || !strings.Contains(err.Error(), "/closed cannot be entered") ||
		strings.Contains(err.Error(), handed) {
		t.Errorf("the failed keep says %v, want the directory named and no value", err)
	}
}

// A BOX NO NEXT TURN CONTINUES KEEPS ITS HOME ON ITS POD: one serving no
// conversation makes no claim, and nothing of it is kept.
//
// Mutation: claim a home for every run box, and this goes red.
func TestABoxServingNoConversationKeepsItsHomeOnItsPod(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	box, _, err := homes.CreateProvisioned(t.Context(),
		sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "t1"}, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	if claim := claimOfPod(t, f, box.ID()); claim != "" || len(f.cluster.Claims()) != 0 {
		t.Fatalf("the box mounts %q among claims %v, want none", claim, f.cluster.Claims())
	}
	if _, err := homes.KeepBox(t.Context(), box.ID(), nil); err == nil {
		t.Error("a box on its pod's own home was kept")
	}
}

// A STORAGE CLASS KEEPS A HOME ONLY WHERE IT BINDS AT ITS CLAIM'S FIRST POD AND
// DELETES A RELEASED VOLUME; one the engine may not read is taken on trust.
//
// Mutation: skip the class check, or refuse an unread class, and this goes red.
func TestAHomeIsClaimedOnlyOnAClassThatFitsAKeptHome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		class  *storagev1.StorageClass
		refuse bool
		claims bool
	}{
		"waiting, deleting": {class: new(keptClass(homeClass, storagev1.VolumeBindingWaitForFirstConsumer,
			corev1.PersistentVolumeReclaimDelete)), claims: true},
		"immediate": {class: new(keptClass(homeClass, storagev1.VolumeBindingImmediate,
			corev1.PersistentVolumeReclaimDelete))},
		"retaining": {class: new(keptClass(homeClass, storagev1.VolumeBindingWaitForFirstConsumer,
			corev1.PersistentVolumeReclaimRetain))},
		"missing": {},
		"unread under RBAC": {class: new(keptClass(homeClass, storagev1.VolumeBindingWaitForFirstConsumer,
			corev1.PersistentVolumeReclaimDelete)), refuse: true, claims: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			if tc.class != nil {
				f.cluster.AddClass(*tc.class)
			}
			if tc.refuse {
				f.cluster.RefuseClasses()
			}
			box, _, err := f.homes(t, "f1eet/node-1").CreateProvisioned(t.Context(), conversing("t1"), nil)
			if err != nil {
				t.Fatalf("CreateProvisioned: %v", err)
			}
			if claimed := claimOfPod(t, f, box.ID()) != ""; claimed != tc.claims {
				t.Errorf("the box's home is a claim: %v, want %v", claimed, tc.claims)
			}
		})
	}
}

// A KEPT HOME NO NODE REACHES IS UNREACHABLE AT ONCE, AND ONE A NODE MAY YET
// TAKE IS WAITED FOR: every node naming the volume's affinity ends the take
// without its wait; a node short of capacity beside them holds it for the
// take's wait, and a node freed within it runs the take. A take that fails
// leaves its claim with no owner and no pod.
//
// Mutation: judge unreachable on any affinity reason, wait on an all-affinity
// refusal, or leave the failed take's pod owning the claim, and this goes red.
// takeHome takes record for turn as the coordinator does: its record first,
// then its box.
func takeHome(t *testing.T, homes *sandbox.KubeHomes, record sandbox.KeptBox, turn string) (
	sandbox.Sandbox, executorkeep.BoxOutcome, error) {
	t.Helper()
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, turn, ""); err != nil || lost != "" {
		t.Fatalf("taking the record = %q, %v; want it won", lost, err)
	}
	jobStarted(t, homes, record.Box, turn)
	return homes.TakeBox(t.Context(), record, conversing(turn))
}

// jobStarted has box's record say a job of the turn that took it started there, so the
// home is that turn's: one no job started in waits again however its pod ends.
func jobStarted(t *testing.T, homes *sandbox.KubeHomes, box, turn string) {
	t.Helper()
	if err := homes.KeptRecords().Change(t.Context(), claimedNow(t, homes, box), func(r *sandbox.KeptBox) { r.Cut = 0 }); err != nil {
		t.Fatalf("recording that %s's job started: %v", turn, err)
	}
}

func TestAKeptHomeNoNodeReachesIsUnreachableAndOneANodeMayTakeIsWaitedFor(t *testing.T) {
	t.Parallel()
	t.Run("volume's node gone", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, time.Hour)
		_, record := keepOne(t, f, homes)
		f.cluster.SetNodes("node-2", "node-3")
		_, _, err := takeHome(t, homes, record, "t2")
		var lost interface{ Loss() executorkeep.BoxLoss }
		if !errors.Is(err, sandbox.ErrBoxGone) || !errors.As(err, &lost) ||
			lost.Loss() != executorkeep.BoxClaimUnreachable || !strings.Contains(err.Error(), "no node reaches") {
			t.Fatalf("TakeBox = %v; want the home unreachable at once", err)
		}
		assertUnowned(t, f)
	})
	t.Run("a node full", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		sandbox.WaitKubeHomesWithin(homes.KubeBoxes, 300*time.Millisecond, time.Hour, time.Second, time.Hour)
		_, record := keepOne(t, f, homes)
		f.cluster.SetNodes("node-1", "node-2")
		f.cluster.FillNode("node-1", "Insufficient cpu")
		_, _, err := takeHome(t, homes, record, "t2")
		if !errors.Is(err, sandbox.ErrBoxGone) || !strings.Contains(err.Error(), "ran within 300ms") {
			t.Fatalf("TakeBox = %v; want the home unreachable past the take's wait", err)
		}
		assertUnowned(t, f)
	})
	t.Run("a node freed", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, time.Hour)
		_, record := keepOne(t, f, homes)
		f.cluster.SetNodes("node-1", "node-2")
		f.cluster.FillNode("node-1", "Insufficient cpu")
		go func() {
			for unschedulablePod(f) == "" && t.Context().Err() == nil {
				time.Sleep(5 * time.Millisecond) //fixedwait:liveness
			}
			f.cluster.FillNode("node-1", "")
		}()
		taken, _, err := takeHome(t, homes, record, "t2")
		if err != nil {
			t.Fatalf("TakeBox = %v; want the home taken once its node is free", err)
		}
		if got := run(t, taken, "cat notes.txt"); got != "kept" {
			t.Errorf("the taken home holds %q", got)
		}
	})
}

// unschedulablePod is a pod the scheduler refused, "" for none.
func unschedulablePod(f *kubeFixture) string {
	for _, name := range f.cluster.Pods() {
		p, _ := f.cluster.Pod(name)
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
				return name
			}
		}
	}
	return ""
}

// assertUnowned checks every claim is held with no owner and no pod is left.
// A KEPT HOME IS MOUNTED ONLY BY THE TURN THAT TOOK IT: a start whose turn
// lost the record's take finds its box gone and leaves the claim to the turn
// that won it, unowned. Let a start own a claim its record names another
// taker of, and two pods share one home: this goes red.
func TestAKeptHomeIsMountedOnlyByTheTurnThatTookIt(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil || lost != "" {
		t.Fatalf("taking the record = %q, %v; want it won", lost, err)
	}
	_, _, err := homes.TakeBox(t.Context(), record, conversing("t3"))
	var lost interface{ Loss() executorkeep.BoxLoss }
	if !errors.Is(err, sandbox.ErrBoxGone) || !errors.As(err, &lost) || lost.Loss() != executorkeep.BoxTaken {
		t.Fatalf("TakeBox by the turn that lost = %v; want its box gone with another turn", err)
	}
	assertUnowned(t, f)
	records, err := homes.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 || records[0].TakenBy != "t2" {
		t.Fatalf("records after the lost start = %+v, %v; want the one t2 took", records, err)
	}
}

// ONE LAUNCH OF A TURN WORKS IN A TAKEN HOME AT A TIME, whichever nodes they run
// on: a turn whose seat moved while a launch readied the home is launched again
// on another node, and its take ends the first launch's pod and uses its own
// only once that is gone. One that stays past the take's wait leaves the home
// unreachable, never shared.
//
// Mutation: leave the first pod running, or use the second before the first is
// gone, and a case goes red.
func TestALaterLaunchOfATurnEndsTheEarlierOnesPodOnItsHome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ stays bool }{"goes": {}, "stays": {stays: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			a, b := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
			_, record := keepOne(t, f, a)
			first, _, err := takeHome(t, a, record, "t2")
			if err != nil {
				t.Fatalf("the first launch's take: %v", err)
			}
			claim := claimOfPod(t, f, first.ID())
			if tc.stays {
				sandbox.WaitKubeHomesWithin(b.KubeBoxes, 300*time.Millisecond, time.Hour, time.Second, time.Hour)
				f.cluster.SetPod(first.ID(), func(p *corev1.Pod) { p.Finalizers = []string{"test/held"} })
			}
			second, _, err := takeHome(t, b, record, "t2")
			if _, werr := first.Exec(t.Context(), "printf late > notes.txt", sandbox.ExecOptions{}); werr == nil {
				t.Error("the first launch still writes in the home the second took")
			}
			if tc.stays {
				if !errors.Is(err, sandbox.ErrBoxGone) || !strings.Contains(err.Error(), "did not end within 300ms") {
					t.Fatalf("the take beside a pod that stays = %v; want the home unreachable", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the second launch's take: %v", err)
			}
			if _, there := f.cluster.Pod(first.ID()); there || claimOfPod(t, f, second.ID()) != claim {
				t.Errorf("the first launch's pod is there (%v), the second's on %q; want it gone and %q", there,
					claimOfPod(t, f, second.ID()), claim)
			}
			if got := run(t, second, "cat notes.txt"); got != "kept" {
				t.Errorf("the home the second launch took holds %q, want what was kept", got)
			}
		})
	}
}

// A KEPT HOME OUTLASTS AN API SERVER THAT IS AWAY FOR A MOMENT, whichever call of
// its take meets it, carried out or not: the take makes the call again and has
// the home, on one pod, the earlier launch's ended.
//
// Mutation: make any one of these calls once, or make its create again without
// looking for the first, and its row goes red.
func TestAKeptHomeOutlastsAnAPIServerAwayForAMoment(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		verb, resource string
		landed         bool
		// again readies the cluster to go on once the pod is watched again.
		again func(f *kubeFixture, earlier string)
	}{
		"reading the claim":                       {"get", "persistentvolumeclaims", false, nil},
		"making the pod":                          {"create", "pods", false, nil},
		"making the pod, its answer lost":         {"create", "pods", true, nil},
		"giving it the claim":                     {"update", "persistentvolumeclaims", false, nil},
		"giving it the claim, its answer lost":    {"update", "persistentvolumeclaims", true, nil},
		"listing the pods on the home":            {"list", "pods", false, nil},
		"reading or ending the earlier pod":       {"get", "pods", false, nil},
		"ending the earlier pod":                  {"delete", "pods", false, nil},
		"ending the earlier pod, its answer lost": {"delete", "pods", true, nil},
		"making the Secret":                       {"create", "secrets", false, nil},
		"making the Secret, its answer lost":      {"create", "secrets", true, nil},
		"waiting for the earlier pod to go": {"watch", "pods", false, func(f *kubeFixture, earlier string) {
			f.cluster.SetPod(earlier, func(p *corev1.Pod) { p.Finalizers = []string{"test/held"} })
			onceWatchedAgain(f, f.cluster.Release)
		}},
		"waiting for its own pod to be ready": {"watch", "pods", false, func(f *kubeFixture, _ string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.start = func(corev1.Pod, corev1.Secret) {}
			onceWatchedAgain(f, f.cluster.Ready)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			earlier, _, err := takeHome(t, homes, record, "t2")
			if err != nil {
				t.Fatalf("the earlier launch's take: %v", err)
			}
			if c.again != nil {
				c.again(f, earlier.ID())
			}
			f.cluster.Fail(c.verb, c.resource, 1, c.landed)
			box, _, err := homes.TakeBox(t.Context(), record, conversing("t2"))
			if err != nil {
				t.Fatalf("the take = %v; want the home, the API server being back", err)
			}
			if n := f.cluster.Failing(); n != 0 {
				t.Fatalf("%d calls were never made, so nothing was asked again", n)
			}
			if got := run(t, box, "cat notes.txt"); got != "kept" {
				t.Errorf("the home taken holds %q, want what was kept", got)
			}
			if pods := f.cluster.Pods(); !slices.Equal(pods, []string{box.ID()}) {
				t.Errorf("pods after the take = %v, want its own alone and not %s", pods, earlier.ID())
			}
		})
	}
}

// onceWatchedAgain runs do on a pod watched once no call is left to fail.
func onceWatchedAgain(f *kubeFixture, do func(pod string)) {
	f.cluster.API().Core.(*fake.Clientset).PrependWatchReactor("pods",
		func(action k8stesting.Action) (bool, watch.Interface, error) {
			if pod, ok := action.(k8stesting.WatchAction).GetWatchRestrictions().Fields.
				RequiresExactMatch("metadata.name"); ok && f.cluster.Failing() == 0 {
				do(pod)
			}
			return false, nil, nil
		})
}

// AN API SERVER AWAY PAST THE TAKE'S WAIT ENDS THE TAKE AND SAYS NOTHING OF THE
// HOME, which it never called unreachable; a refusal of what the engine may do or
// a launch stopped meanwhile ends it at its first call, and none leaves a pod.
//
// Mutation: go on past the wait, call the home unreachable there, make a refused
// call again, or wait out a stopped launch, and a case goes red.
func TestATakeAsksAnAPIServerAgainOnlyWhileItMayAnswer(t *testing.T) {
	t.Parallel()
	// MORE CALLS THAN THE WAIT HOLDS, four in 3 s as [kubeBackOff] spaces them, and
	// an end to them: a take that goes on past its wait is told, never hangs.
	const wait, away = 3 * time.Second, 6
	for name, c := range map[string]struct{ verb, resource string }{
		"reading the claim":            {"get", "persistentvolumeclaims"},
		"making the pod":               {"create", "pods"},
		"giving it the claim":          {"update", "persistentvolumeclaims"},
		"listing the pods on the home": {"list", "pods"},
		"making the Secret":            {"create", "secrets"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
				t.Fatal(err)
			}
			sandbox.WaitKubeHomesWithin(homes.KubeBoxes, wait, time.Hour, time.Second, time.Hour)
			f.cluster.Fail(c.verb, c.resource, away, false)
			_, _, err := homes.TakeBox(t.Context(), record, conversing("t2"))
			if f.cluster.Failing() == 0 {
				t.Fatalf("the take asked for the call %d times and then went on (%v), want it ended with its wait of %s",
					away, err, wait)
			}
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable || errors.Is(err, sandbox.ErrBoxGone) {
				t.Fatalf("the take of an API server that stays away = %v (%q); want the provider unavailable", err, why)
			}
			if n := away - f.cluster.Failing(); n < 2 {
				t.Errorf("the call was made %d times, want it asked again within the wait", n)
			}
			if pods := f.cluster.Pods(); len(pods) != 0 {
				t.Errorf("the failed take left pods %v", pods)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		_, record := keepOne(t, f, homes)
		var made atomic.Int32
		f.cluster.API().Core.(*fake.Clientset).PrependReactor("create", "pods",
			func(a k8stesting.Action) (bool, runtime.Object, error) {
				made.Add(1)
				return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("refused"))
			})
		sandbox.WaitKubeHomesWithin(homes.KubeBoxes, 5*time.Second, time.Hour, time.Second, time.Hour)
		_, _, err := takeHome(t, homes, record, "t2")
		if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration || made.Load() != 1 {
			t.Errorf("the refused take = %v (%s) after %d tries; want configuration at the first", err, why, made.Load())
		}
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		_, record := keepOne(t, f, homes)
		if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var made atomic.Int32
		f.cluster.API().Core.(*fake.Clientset).PrependReactor("create", "pods",
			func(a k8stesting.Action) (bool, runtime.Object, error) {
				stop()
				if made.Add(1) > 1 { // which ends the take, for the count to say why
					return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("refused"))
				}
				return true, nil, apierrors.NewServiceUnavailable("restarting")
			})
		// ONLY ITS OWN END: the take's wait is an hour here.
		sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, time.Hour)
		if _, _, err := homes.TakeBox(ctx, record, conversing("t2")); err == nil || errors.Is(err, sandbox.ErrBoxGone) ||
			made.Load() != 1 {
			t.Errorf("the stopped take = %v after %d tries; want it ended at the first, the home not called gone", err, made.Load())
		}
	})
}

// A LAUNCH WHOSE TURN WAS LAUNCHED AGAIN MEANWHILE LEAVES THE HOME TO THAT ONE:
// its pod gets no claim another launch's pod came to own since it read it, and
// neither its undo nor its drop of the box takes the claim from that pod,
// though the record names their one turn as its taker.
//
// Mutation: own a claim another pod owns by now, clear any owner in the undo,
// or forget by the record alone, and a check goes red.
func TestALaunchLeavesAHomeItsTurnsLaterLaunchHas(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	claim := f.cluster.Claims()[0]
	f.cluster.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "later", Namespace: kubeNamespace}})
	later, _ := f.cluster.Pod("later")
	owned := []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: later.Name, UID: later.UID}}
	var once atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("update", "persistentvolumeclaims",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			pvc, ok := action.(k8stesting.UpdateAction).GetObject().(*corev1.PersistentVolumeClaim)
			if ok && len(pvc.OwnerReferences) > 0 && once.CompareAndSwap(false, true) {
				f.cluster.SetClaim(claim, func(c *corev1.PersistentVolumeClaim) { c.OwnerReferences = owned })
			}
			return false, nil, nil
		})
	_, _, err := takeHome(t, homes, record, "t2")
	var lost interface{ Loss() executorkeep.BoxLoss }
	if !errors.As(err, &lost) || lost.Loss() != executorkeep.BoxTaken {
		t.Fatalf("TakeBox of a home the turn's later launch has = %v; want it taken", err)
	}
	record.TakenBy = "t2"
	if err := homes.KeptRecords().Forget(t.Context(), record); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if c, ok := f.cluster.Claim(claim); !ok || c.DeletionTimestamp != nil || len(c.OwnerReferences) != 1 ||
		c.OwnerReferences[0].Name != "later" {
		t.Errorf("the claim is held %v, deleting %v, owned by %+v; want the later launch's pod's still", ok,
			c.DeletionTimestamp != nil, c.OwnerReferences)
	}
}

// A KEPT HOME GOES TO THE NEWEST LEASE'S LAUNCH OF ITS TURN, whichever comes
// last, as the kept record would let either take it. The older lease's gets no
// claim the newer one has, ends no pod of it, not even one yet to own the claim,
// and holds the claim against it no longer than the newer one's next write. A
// lease counted from one again (its coordination store lost) is an older one
// here: told the home is taken, its launch starts in a new box
// ([sandbox.Coordinator]), and the home goes with the pod that has it.
//
// Mutation: judge a taker by who owned the claim when it read it, or end every
// other pod whatever its lease, and a case goes red.
func TestAKeptHomeGoesToTheNewestLeasesLaunch(t *testing.T) {
	t.Parallel()
	const (
		epoch    = "crewlet.ai/box-seat-epoch"
		stalePod = "box-0000000000a7"
		newerPod = "box-0000000000b8"
	)
	under := func(lease int64) sandbox.Spec {
		spec := conversing("t2")
		spec.SeatEpoch = lease
		return spec
	}
	taken := func(t *testing.T, err error) {
		t.Helper()
		var lost interface{ Loss() executorkeep.BoxLoss }
		if !errors.As(err, &lost) || lost.Loss() != executorkeep.BoxTaken {
			t.Fatalf("the stale launch's take = %v; want the home taken", err)
		}
	}
	// onFirstOwn runs do as the first write giving the claim an owner goes out.
	onFirstOwn := func(f *kubeFixture, do func()) {
		var once atomic.Bool
		f.cluster.API().Core.(*fake.Clientset).PrependReactor("update", "persistentvolumeclaims",
			func(action k8stesting.Action) (bool, runtime.Object, error) {
				pvc, ok := action.(k8stesting.UpdateAction).GetObject().(*corev1.PersistentVolumeClaim)
				if ok && len(pvc.OwnerReferences) > 0 && once.CompareAndSwap(false, true) {
					do()
				}
				return false, nil, nil
			})
	}
	pod := func(f *kubeFixture, name, claim, lease string) *corev1.Pod {
		f.cluster.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kubeNamespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "crewlet",
				"app.kubernetes.io/component": "box", "crewlet.ai/box-for": "run"},
			Annotations: map[string]string{"crewlet.ai/box-claim": claim, "crewlet.ai/box-turn": "t2", epoch: lease}}})
		p, _ := f.cluster.Pod(name)
		return &p
	}
	t.Run("the stale launch comes after it", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		stale, newer := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
		_, record := keepOne(t, f, newer)
		if _, err := newer.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
			t.Fatal(err)
		}
		claim := f.cluster.Claims()[0]
		has, _, err := newer.TakeBox(t.Context(), record, under(8))
		if err != nil {
			t.Fatalf("the newer lease's take: %v", err)
		}
		_, _, err = stale.TakeBox(t.Context(), record, under(7))
		taken(t, err)
		if got := run(t, has, "cat notes.txt"); got != "kept" {
			t.Errorf("the newer launch's home holds %q, want what was kept", got)
		}
		if c, ok := f.cluster.Claim(claim); !ok || len(c.OwnerReferences) != 1 || c.OwnerReferences[0].Name != has.ID() {
			t.Errorf("the claim is owned by %+v, want the newer launch's pod %s", c.OwnerReferences, has.ID())
		}
	})
	t.Run("the stale launch's pod came to own it first", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-2")
		_, record := keepOne(t, f, homes)
		if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
			t.Fatal(err)
		}
		claim := f.cluster.Claims()[0]
		onFirstOwn(f, func() {
			p := pod(f, stalePod, claim, "7")
			f.cluster.SetClaim(claim, func(c *corev1.PersistentVolumeClaim) {
				c.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: p.Name, UID: p.UID}}
				c.Annotations[epoch] = "7"
			})
		})
		has, _, err := homes.TakeBox(t.Context(), record, under(8))
		if err != nil {
			t.Fatalf("the newer lease's take = %v; want the stale launch to give way", err)
		}
		if _, there := f.cluster.Pod(stalePod); there || claimOfPod(t, f, has.ID()) != claim {
			t.Errorf("the stale launch's pod is there (%v), want it ended and the home the newer one's", there)
		}
	})
	t.Run("its pod does not own the claim yet", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		homes := f.homes(t, "f1eet/node-1")
		_, record := keepOne(t, f, homes)
		if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
			t.Fatal(err)
		}
		claim := f.cluster.Claims()[0]
		onFirstOwn(f, func() { pod(f, newerPod, claim, "8") })
		_, _, err := homes.TakeBox(t.Context(), record, under(7))
		taken(t, err)
		if p, there := f.cluster.Pod(newerPod); !there || p.DeletionTimestamp != nil {
			t.Error("the stale launch ended the newer launch's pod")
		}
	})
	t.Run("its leases are counted from one again", func(t *testing.T) {
		t.Parallel()
		f := newKeptKube(t)
		before, after := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
		_, record := keepOne(t, f, before)
		if _, err := before.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
			t.Fatal(err)
		}
		claim := f.cluster.Claims()[0]
		has, _, err := before.TakeBox(t.Context(), record, under(9))
		if err != nil {
			t.Fatalf("the take before the count was lost: %v", err)
		}
		_, _, err = after.TakeBox(t.Context(), record, under(1))
		taken(t, err)
		jobStarted(t, before, record.Box, "t2")
		if got := len(f.cluster.Claims()); got != 1 {
			t.Errorf("%d claims stand after the refused take, want the home's alone", got)
		}
		if err := after.Kill(t.Context(), has.ID()); err != nil {
			t.Fatalf("ending the pod that has the home: %v", err)
		}
		if _, ok := f.cluster.Claim(claim); ok {
			t.Error("the home stands with no pod and no turn that can take it")
		}
	})
}

// A HOME KEPT AGAIN NAMES NO LEASE, so its next turn's take is judged by its own
// launches alone: a seat whose coordination store was lost counts its leases
// from one again. The last turn's pod may still be ending as the next one takes
// the home: it is waited for, never read as a newer launch.
//
// Mutation: leave the last taker's epoch on a kept claim, name none on its
// taker's pod, or tell any turn's pod by its lease, and this goes red.
func TestAHomeKeptAgainNamesNoLease(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
		t.Fatal(err)
	}
	spec := conversing("t2")
	spec.SeatEpoch = 9
	box, _, err := homes.TakeBox(t.Context(), record, spec)
	if err != nil {
		t.Fatal(err)
	}
	const epoch = "crewlet.ai/box-seat-epoch"
	claim := claimOfPod(t, f, box.ID())
	if c, _ := f.cluster.Claim(claim); c.Annotations[epoch] != "9" {
		t.Fatalf("the taken claim names lease %q, want its taker's, 9", c.Annotations[epoch])
	}
	if p, _ := f.cluster.Pod(box.ID()); p.Annotations[epoch] != "9" {
		t.Errorf("its taker's pod names lease %q, want 9", p.Annotations[epoch])
	}
	f.cluster.SetPod(box.ID(), func(p *corev1.Pod) { p.Finalizers = []string{"test/held"} })
	facts, err := homes.KeepBox(t.Context(), box.ID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	again := sandbox.KeptBox{Box: box.ID(), Turn: "t2", Placement: sandbox.Kubernetes, SetupKey: facts.SetupKey,
		Bytes: facts.Bytes, BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())}
	if err := homes.KeptRecords().Keep(t.Context(), again); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.cluster.Claim(claim); c.Annotations[epoch] != "" {
		t.Errorf("the home kept again names lease %q, want none", c.Annotations[epoch])
	}
	records, err := homes.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("the kept home's records = %+v, %v; want its one", records, err)
	}
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t2"}, "t3", ""); err != nil || lost != "" {
		t.Fatalf("the next turn's take = %q, %v; want it won", lost, err)
	}
	if p, there := f.cluster.Pod(box.ID()); !there || p.DeletionTimestamp == nil {
		t.Fatalf("the last turn's pod is there %v; want it still ending", there)
	}
	onceWatchedAgain(f, f.cluster.Release) // IT GOES ONCE WAITED FOR, never before
	next := conversing("t3")
	next.SeatEpoch = 1
	has, _, err := homes.TakeBox(t.Context(), records[0], next)
	if err != nil {
		t.Fatalf("the next turn's take under lease 1 = %v; want the home, its last pod gone", err)
	}
	if got := run(t, has, "cat notes.txt"); got != "kept" {
		t.Errorf("the home taken again holds %q, want what was kept", got)
	}
}

// A LAUNCH THAT ENDS AN EARLIER BOX ON ITS HOME SAYS SO, naming both boxes and
// the lease each was launched under: the box ended may be another node's, whose
// own log says only that its pod went.
//
// Not parallel: it captures the process-wide logger ([sandbox.CaptureLogs]).
//
// Mutation: end it unsaid, and this goes red.
func TestALaunchThatEndsAnEarlierBoxOnItsHomeSaysSo(t *testing.T) {
	logs := sandbox.CaptureLogs(t)
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	if _, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil {
		t.Fatal(err)
	}
	spec := conversing("t2")
	spec.SeatEpoch = 7
	earlier, _, err := homes.TakeBox(t.Context(), record, spec)
	if err != nil {
		t.Fatal(err)
	}
	if said := logs.String(); strings.Contains(said, "kubernetes_home_earlier_box_ended") {
		t.Errorf("the first launch said it ended a box: %s", said)
	}
	spec.SeatEpoch = 8
	later, _, err := homes.TakeBox(t.Context(), record, spec)
	if err != nil {
		t.Fatal(err)
	}
	said := logs.String()
	for _, want := range []string{"kubernetes_home_earlier_box_ended", "turn_id=t2", " sandbox_id=" + later.ID(),
		" epoch=8", "earlier_sandbox_id=" + earlier.ID(), "earlier_epoch=7"} {
		if !strings.Contains(said, want) {
			t.Errorf("the later launch said %q; want it to say %q", said, want)
		}
	}
}

// A TAKE WHOSE START FAILS LEAVES NO POD ON ITS HOME, and the home unowned
// for the turn that took it: refused the claim's owner, or failing after the
// pod owns it, the start removes its pod and gives the claim back to no owner
// first, so the collector does not delete it with the pod.
//
// Mutation: drop the start's undo of the claim or of its pod, and this goes
// red.
func TestATakeWhoseStartFailsLeavesNoPodOnItsHome(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(k8stesting.Action) bool{
		"the claim's owner refused": func(a k8stesting.Action) bool {
			update, ok := a.(k8stesting.UpdateAction)
			if !ok || a.GetVerb() != "update" {
				return false
			}
			pvc, ok := update.GetObject().(*corev1.PersistentVolumeClaim)
			return ok && len(pvc.OwnerReferences) > 0
		},
		"its Secret refused once it owns the claim": func(a k8stesting.Action) bool {
			return a.GetVerb() == "create" && a.GetResource().Resource == "secrets"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			_, record := keepOne(t, f, homes)
			f.cluster.API().Core.(*fake.Clientset).PrependReactor("*", "*",
				func(a k8stesting.Action) (bool, runtime.Object, error) {
					if refuse(a) {
						return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("refused"))
					}
					return false, nil, nil
				})
			if _, _, err := takeHome(t, homes, record, "t2"); err == nil {
				t.Fatal("TakeBox succeeded, though its start was refused")
			}
			claims := f.cluster.Claims()
			if len(claims) != 1 {
				t.Fatalf("claims after the failed take = %v, want the kept home's", claims)
			}
			assertUnowned(t, f)
			if records, err := homes.KeptRecords().List(t.Context()); err != nil || len(records) != 1 ||
				records[0].TakenBy != "t2" {
				t.Errorf("records after the failed take = %+v, %v; want the one t2 took", records, err)
			}
		})
	}
}

// A NEW HOME THE SCHEDULER REFUSES FOR ITS CLAIM GIVES WAY TO THE POD'S OWN
// within the provisioning wait, never read as a size the cluster has no room
// for: a claim whose class is gone (its read refused, so used unchecked) is
// given up, and the box starts on its pod's own home.
//
// Mutation: leave such a refusal to the start budget, and the start fails.
func TestANewHomeTheSchedulerRefusesForItsClaimGivesWayToThePodsOwnHome(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.cluster.RefuseClasses()
	homes := f.homes(t, "f1eet/node-1")
	sandbox.StartKubeBoxesWithin(homes.KubeBoxes, 2*time.Second)
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, 200*time.Millisecond, 20*time.Millisecond, time.Hour)
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned with its claim's class gone = %v; want the pod's own home", err)
	}
	if claim := claimOfPod(t, f, box.ID()); claim != "" {
		t.Errorf("the box mounts claim %s, want its pod's own home", claim)
	}
	if claims := f.cluster.Claims(); len(claims) != 0 {
		t.Errorf("claims %v are left, want the refused one gone", claims)
	}
}

// A KEPT HOME RECORDS THE SETUP KEY ANOTHER NODE'S LAUNCH COMPARES: its claim
// holds the key of the steps its box was made with, so a node launching the
// next turn with the same steps keys it alike and takes it, and one whose
// steps changed keys it otherwise, which the take refuses as a mismatch
// (internal/sandbox's takeKeptBox; the lead it hands,
// TestAKeptHomeWhoseSetupChangedIsToldSoAtItsTake).
//
// Mutation: key a new home without its steps, or record another key on its
// claim, and this goes red.
func TestAKeptHomeRecordsTheSetupKeyAnotherNodesLaunchCompares(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	a, b := f.homes(t, "f1eet/node-1"), f.homes(t, "f1eet/node-2")
	made := []sandbox.SetupStep{{Name: "tools", Commands: []string{"echo tools"}}}
	changed := []sandbox.SetupStep{{Name: "tools", Commands: []string{"echo tools v2"}}}
	box, _, err := a.CreateProvisioned(t.Context(), conversing("t1"), made)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	facts, err := a.KeepBox(t.Context(), box.ID(), nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if err := a.KeptRecords().Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1",
		Placement: sandbox.Kubernetes, SetupKey: facts.SetupKey}); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	records, err := b.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("another node lists %+v, %v; want the kept home's record", records, err)
	}
	same, _, err := b.SetupKey(t.Context(), conversing("t2"), made)
	if err != nil || records[0].SetupKey != same {
		t.Errorf("the record's key %q, the same steps keyed %q (%v) on another node: want them alike",
			records[0].SetupKey, same, err)
	}
	other, _, err := b.SetupKey(t.Context(), conversing("t2"), changed)
	if err != nil || records[0].SetupKey == other {
		t.Errorf("the record's key %q, changed steps keyed %q (%v): want them to differ",
			records[0].SetupKey, other, err)
	}
}

// A KEPT HOME WHOSE CLAIM WENT AFTER ITS TAKE IS UNREACHABLE, never gone
// before it, whose lead would tell the next turn a wrong fact: no pod is
// started for it.
//
// Mutation: answer a claim gone at the take as box_gone, and this goes red.
func TestAKeptHomeWhoseClaimWentAfterItsTakeIsUnreachable(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOne(t, f, homes)
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: record.Box, Turn: record.Turn}, "t2", ""); err != nil || lost != "" {
		t.Fatalf("taking the record = %q, %v; want it won", lost, err)
	}
	claims := f.cluster.Claims()
	if len(claims) != 1 {
		t.Fatalf("claims = %v, want the kept home's", claims)
	}
	if err := f.cluster.API().Core.CoreV1().PersistentVolumeClaims(kubeNamespace).Delete(t.Context(), claims[0],
		metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the claim: %v", err)
	}
	_, _, err := homes.TakeBox(t.Context(), record, conversing("t2"))
	var lost interface{ Loss() executorkeep.BoxLoss }
	if !errors.Is(err, sandbox.ErrBoxGone) || !errors.As(err, &lost) ||
		lost.Loss() != executorkeep.BoxClaimUnreachable {
		t.Fatalf("TakeBox of a home whose claim went = %v; want it unreachable", err)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the take of a home whose claim went started pods %v", pods)
	}
}

// A CLAIM WRITE A CONTROLLER RACES IS WRITTEN AGAIN on the claim as it now
// stands: the scheduler and the volume controllers write a box's claim too,
// so a write refused on its stale version reads the claim afresh and retries.
// Write a claim once, and the box's start fails on the conflict: this goes red.
func TestAClaimWriteAControllerRacesIsWrittenAgain(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	var raced atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("update", "persistentvolumeclaims",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if pvc, ok := action.(k8stesting.UpdateAction).GetObject().(*corev1.PersistentVolumeClaim); ok &&
				raced.CompareAndSwap(false, true) {
				f.cluster.SetClaim(pvc.Name, func(c *corev1.PersistentVolumeClaim) {
					metav1.SetMetaDataAnnotation(&c.ObjectMeta, "controller", "wrote")
				})
			}
			return false, nil, nil
		})
	homes := f.homes(t, "f1eet/node-1")
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned with a raced claim write = %v; want the write retried", err)
	}
	held, _ := f.cluster.Claim(claimOfPod(t, f, box.ID()))
	if !raced.Load() || len(held.OwnerReferences) != 1 || held.OwnerReferences[0].Name != box.ID() ||
		held.Annotations["controller"] != "wrote" {
		t.Fatalf("the raced claim = owners %+v, annotations %v; want the pod its owner over the "+
			"controller's write", held.OwnerReferences, held.Annotations)
	}
}

// A CLAIM DELETE A CONTROLLER RACES IS JUDGED AGAIN on the claim as it now
// stands: a delete refused on its stale version reads the claim afresh, and
// a record still the one forgotten is deleted at the version read then.
//
// Mutation: delete once, or with no version, and this goes red.
func TestAClaimDeleteAControllerRacesIsJudgedAgain(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, kept := keepOne(t, f, homes)
	var raced atomic.Bool
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("delete", "persistentvolumeclaims",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if raced.CompareAndSwap(false, true) {
				f.cluster.SetClaim(action.(k8stesting.DeleteAction).GetName(), func(c *corev1.PersistentVolumeClaim) {
					metav1.SetMetaDataAnnotation(&c.ObjectMeta, "controller", "wrote")
				})
			}
			return false, nil, nil
		})
	if err := homes.KeptRecords().Forget(t.Context(), kept); err != nil {
		t.Fatalf("Forget with a raced delete = %v", err)
	}
	if claims := f.cluster.Claims(); !raced.Load() || len(claims) != 0 {
		t.Errorf("claims %v are left after a raced forget (raced %v), want the home deleted", claims, raced.Load())
	}
}

func assertUnowned(t *testing.T, f *kubeFixture) {
	t.Helper()
	for _, name := range f.cluster.Claims() {
		if c, _ := f.cluster.Claim(name); len(c.OwnerReferences) != 0 || c.DeletionTimestamp != nil {
			t.Errorf("claim %s after the failed take: owners %+v, deleting %v", name, c.OwnerReferences,
				c.DeletionTimestamp != nil)
		}
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the failed take left pods %v", pods)
	}
}

// A NEW HOME NO PROVISIONER BINDS IN TIME GIVES WAY TO THE POD'S OWN: past the
// provisioning wait from its node's selection, its claim and pod go and the box
// starts on its pod's own home.
//
// Mutation: wait on the claim past its wait, or leave the claim behind, and
// this goes red.
func TestANewHomeLeftUnprovisionedGivesWayToThePodsOwnHome(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	f.cluster.HoldProvisioning(true)
	homes := f.homes(t, "f1eet/node-1")
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, 200*time.Millisecond, 20*time.Millisecond, time.Hour)
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	if claim := claimOfPod(t, f, box.ID()); claim != "" {
		t.Errorf("the box mounts claim %s, want its pod's own home", claim)
	}
	if claims := f.cluster.Claims(); len(claims) != 0 {
		t.Errorf("claims %v are left, want the unprovisioned one gone", claims)
	}
	if pods := f.cluster.Pods(); len(pods) != 1 {
		t.Errorf("pods %v, want the box's alone", pods)
	}
}

// A FULL CLAIM QUOTA MAKES ROOM BY EVICTING THE HOME KEPT LONGEST AGO, once:
// a new conversation's box gets its claim, and the home idle longest goes,
// though its box is younger, each keep dated on the API server's clock.
//
// Mutation: evict none, the newest, or by the box's age, and this goes red.
func TestAFullClaimQuotaEvictsTheHomeKeptLongestAgo(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	f.cluster.Advance(0) // FROZEN BEFORE THE FIRST KEEP: a live clock can tick a second before the hour is added.
	oldBox, old := keepOneSince(t, f, homes, f.cluster.Now().Add(2*time.Hour))
	f.cluster.Advance(time.Hour)
	newBox, kept := keepOne(t, f, homes)
	if !old.KeptAt.Equal(kept.KeptAt.Add(-time.Hour)) {
		t.Fatalf("the keeps are dated %v and %v, want the API server's times an hour apart", old.KeptAt,
			kept.KeptAt)
	}
	f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: 2})
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t3"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	if claimOfPod(t, f, box.ID()) == "" {
		t.Fatal("the new box has no claim, though the quota could make room")
	}
	records, _ := homes.KeptRecords().List(t.Context())
	if len(records) != 1 || records[0].Box != newBox {
		t.Errorf("the waiting homes are %+v, want %s's alone, %s's evicted", records, newBox, oldBox)
	}
}

// A FULL CLAIM QUOTA TAKES A HOME TRIED THREE TIMES LAST: any other waiting one goes first,
// kept later or not; else the one whose last try is longest ago, and none tried within the hour,
// which a new box may be starting beside. With none to take, the new box has no claim.
//
// Mutations: leave the hour out; turn either order around; never take one tried three times.
func TestAFullClaimQuotaTakesAHomeTriedThreeTimesLast(t *testing.T) {
	t.Parallel()
	// Each home in the order it was kept, an hour apart, and how long ago it was tried last.
	type home struct {
		failed int
		tried  time.Duration
	}
	for name, tc := range map[string]struct {
		homes []home
		goes  int // the index, -1 for none
	}{
		"another home, kept later": {homes: []home{{3, 5 * time.Hour}, {3, 2 * time.Hour}, {2, 0}}, goes: 2},
		"one tried two hours ago":  {homes: []home{{3, 20 * time.Minute}, {3, 2 * time.Hour}}, goes: 1},
		"two past the hour":        {homes: []home{{3, 2 * time.Hour}, {3, 5 * time.Hour}}, goes: 1},
		"all within the hour":      {homes: []home{{3, 20 * time.Minute}, {3, 59 * time.Minute}}, goes: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			homes := f.homes(t, "f1eet/node-1")
			f.cluster.Advance(0) // FROZEN, as above
			end := f.cluster.Now().Add(time.Duration(len(tc.homes)) * time.Hour)
			var want []string
			for i, h := range tc.homes {
				id, _ := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: h.failed,
					TriedAt: end.Add(-h.tried), BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
				if i != tc.goes {
					want = append(want, id)
				}
				f.cluster.Advance(time.Hour)
			}
			f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: len(tc.homes)})
			box, _, err := homes.CreateProvisioned(t.Context(), conversing("t3"), nil)
			if err != nil {
				t.Fatalf("CreateProvisioned: %v", err)
			}
			if claimed := claimOfPod(t, f, box.ID()) != ""; claimed != (tc.goes >= 0) {
				t.Errorf("the new box has a claim: %v, want %v", claimed, tc.goes >= 0)
			}
			records, _ := homes.KeptRecords().List(t.Context())
			var left []string
			for _, r := range records {
				left = append(left, r.Box)
			}
			slices.Sort(left)
			slices.Sort(want)
			if !slices.Equal(left, want) {
				t.Errorf("the homes %v wait, want %v", left, want)
			}
		})
	}
}

// A NEW BOX NEVER TAKES THE ROOM OF THE HOME IT STANDS BESIDE, however long ago that one was
// tried: the launch dates it first.
//
// Mutation: go on beside a home without dating it.
func TestANewBoxLeavesTheHomeItStandsBesideItsRoom(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	f.cluster.Advance(0) // FROZEN, as above
	tried, _ := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: 3,
		TriedAt: f.cluster.Now(), BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
	f.cluster.Advance(30 * time.Hour)
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	if loss, _ := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxUnstartable {
		t.Fatalf("the take = %q, want unstartable", loss)
	}
	f.cluster.SetClaimQuota(kubetest.ClaimQuota{Name: "homes", Count: 1})
	if _, _, err := homes.CreateProvisioned(t.Context(), conversing("t2"), nil); err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	if left := leftHome(t, f, homes); left.Box != tried || left.Cut != 3 || !left.TriedAt.Equal(f.cluster.Now()) {
		t.Errorf("the home left is %+v, want %s's, tried three times, dated %v", left, tried, f.cluster.Now())
	}
}

// A HOME WHOSE THIRD LAUNCH DIED WITH ITS POD STANDING IS GIVEN BACK to its conversation by
// the same turn, launched again: the pod ends, the home waits, and the launch goes on beside it.
//
// Mutation: go on beside a home its dead launch still holds.
func TestAHomeWhoseThirdLaunchDiedIsGivenBackByItsTurn(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	box, read := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", Cut: 2,
		BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	if lost, err := homes.KeptRecords().Take(t.Context(), read, "t2", ""); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	if _, _, err := homes.TakeBox(t.Context(), read, conversing("t2")); err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	if loss, _ := node.Take(t, "t1", "t2", conversing("t2")); loss != executorkeep.BoxUnstartable {
		t.Fatalf("the turn's next take = %q, want unstartable", loss)
	}
	if left := leftHome(t, f, homes); left.Box != box || left.TakenBy != "" || left.Gone != "" || left.Cut != 3 {
		t.Errorf("the home left is %+v, want %s's waiting, tried three times", left, box)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the pods %v stand, want the dead launch's ended", pods)
	}
}

// A HOME'S CLAIM RECORDS THE REVISION ITS SETUP KEY WAS MADE UNDER, which a
// node's watch compares its own launch's revision with before it drops the
// home for a changed setup; any node reading the record reads it alike.
//
// Mutation: write no activation on the claim, or read none back, and this
// goes red.
func TestAHomesClaimRecordsTheRevisionItsSetupKeyWasMadeUnder(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	activated := time.Date(2026, time.December, 1, 9, 30, 0, 123_000_000, time.UTC)
	homes := f.homesUnder(t, "f1eet/node-1", activated)
	if !homes.Activated().Equal(activated) {
		t.Fatalf("the cell serves the revision of %v, want %v", homes.Activated(), activated)
	}
	_, kept := keepOne(t, f, homes)
	want := configplane.ActivationStamp(activated)
	if kept.KeyActivated() != want {
		t.Fatalf("the kept home's key was made under %d, want %d", kept.KeyActivated(), want)
	}
	if read, _ := f.homes(t, "f1eet/node-2").KeptRecords().List(t.Context()); len(read) != 1 ||
		read[0].KeyActivated() != want {
		t.Errorf("another node reads %+v, want the key's revision %v", read, activated)
	}
}

// A WATCH FORGETS A HOME ONLY AS IT READ IT: a record a take wrote since stays,
// and one forgotten as it stands is deleted with its claim.
//
// Mutation: delete the claim whatever its record says now, and this goes red.
func TestAKeptHomeIsForgottenOnlyAsItWasRead(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	box, read := keepOne(t, f, homes)
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box, Turn: "t1"}, "t2", ""); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
	if err := homes.KeptRecords().Forget(t.Context(), read); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if len(f.cluster.Claims()) != 1 {
		t.Fatal("a home taken since its record was read was deleted")
	}
	read.TakenBy = "t2"
	if err := homes.KeptRecords().Forget(t.Context(), read); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if claims := f.cluster.Claims(); len(claims) != 0 {
		t.Errorf("claims %v are left, want the forgotten home's gone", claims)
	}
}

// THE METER'S SWEEP DELETES A CLAIM A NODE LEFT WITH NO BOX AND NO RECORD once
// it has seen it unchanged for its age, and no other: a waiting home stays,
// and a claim written between two passes starts its age over.
//
// Mutation: sweep a waiting home, a claim on its first sight, or one seen
// unchanged for less than its age, and this goes red.
func TestTheSweepDeletesOnlyAClaimANodeLeftUnchanged(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, time.Hour)
	kept, _ := keepOne(t, f, homes)
	orphan := func() string {
		box, _, err := homes.CreateProvisioned(t.Context(), conversing("t-orphan"), nil)
		if err != nil {
			t.Fatalf("CreateProvisioned: %v", err)
		}
		claim := claimOfPod(t, f, box.ID())
		f.cluster.SetClaim(claim, func(c *corev1.PersistentVolumeClaim) { c.OwnerReferences = nil })
		if err := homes.Kill(t.Context(), box.ID()); err != nil {
			t.Fatalf("Kill: %v", err)
		}
		return claim
	}
	left, written := orphan(), orphan()
	meter := func() {
		if _, err := homes.Meter(t.Context(), nil); err != nil {
			t.Fatalf("Meter: %v", err)
		}
	}
	meter()
	if len(f.cluster.Claims()) != 3 {
		t.Fatalf("claims %v after one pass, want none swept on first sight", f.cluster.Claims())
	}
	meter()
	if len(f.cluster.Claims()) != 3 {
		t.Fatalf("claims %v after a second pass, want none swept before its age", f.cluster.Claims())
	}
	sandbox.WaitKubeHomesWithin(homes.KubeBoxes, time.Hour, time.Hour, time.Second, 0)
	f.cluster.SetClaim(written, func(c *corev1.PersistentVolumeClaim) { c.Annotations["touched"] = "yes" })
	meter()
	claims := f.cluster.Claims()
	if slices.Contains(claims, left) || !slices.Contains(claims, written) || len(claims) != 2 {
		t.Errorf("claims %v after two passes, want %s swept, %s and %s's kept", claims, left, written, kept)
	}
}

// A HOME A LAUNCH TOOK STAYS WHILE THE RUN IS LAUNCHING, though its row names no
// box and the home's record names the old one: the host's sweep leaves the pod
// that owns the home, in the take and until the job starts. Once the run is over
// both are the sweep's to end, and the home's next turn is told it was taken.
//
// Mutation: free a launching run's box ([sandbox.Waiter]'s sweep), and the home
// goes from under its launch.
func TestTheHostsSweepLeavesATakenHomeWhileItsRunIsLaunching(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	_, record := keepOneOf(t, homes, sandbox.KeptBox{Handle: "swe", Harness: "claude-code", MemoryLaunch: "m-1",
		BoxSince: coord.StoredOn[coord.InRuns](f.cluster.Now())})
	node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
	swept := func(when string) {
		t.Helper()
		before := f.cluster.Pods()
		if len(before) != 1 {
			t.Fatalf("pods %v %s, want the launch's alone", before, when)
		}
		node.Sweep(t)
		if pods, claims := f.cluster.Pods(), f.cluster.Claims(); !slices.Equal(pods, before) || len(claims) != 1 {
			t.Errorf("the sweep %s left pods %v and claims %v, want %v on its home", when, pods, claims, before)
		}
	}
	taking := false
	node.RevertsSetup(t, "", func() error { taking = true; swept("in the take"); return nil })
	node.Launching(t, "t2")
	has, reason, err := node.TakeUnder(t.Context(), record.Turn, "t2", conversing("t2"))
	if err != nil || !has || !taking {
		t.Fatalf("the launch has the home %v (%q, %v), swept in its take %v; want both", has, reason, err, taking)
	}
	swept("between the take and the job's start")
	node.Ended(t, "t2")
	node.Sweep(t)
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("the sweep left pods %v of a run that is over, want none", pods)
	}
	if left := leftHome(t, f, homes); left.TakenBy != "" || left.Turn != "t1" || left.Cut != 1 {
		t.Errorf("the home's record is %+v; want it waiting again, no job having started in it", left)
	}
}

// claimedNow is the record of box on its claim as it stands.
func claimedNow(t *testing.T, homes *sandbox.KubeHomes, box string) sandbox.KeptBox {
	t.Helper()
	records, err := homes.KeptRecords().List(t.Context())
	i := slices.IndexFunc(records, func(r sandbox.KeptBox) bool { return r.Box == box })
	if err != nil || i < 0 {
		t.Fatalf("the claims' records %+v, %v hold none of %s", records, err, box)
	}
	return records[i]
}

// handing has a record hold handed as what its box was handed.
func handing(handed string) func(*sandbox.KeptBox) {
	return func(r *sandbox.KeptBox) { r.Handed = handed }
}
