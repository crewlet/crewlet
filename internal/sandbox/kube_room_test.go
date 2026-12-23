package sandbox_test

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// unbounded is what is left of a thing no quota holds a box to.
const unbounded = math.MaxInt64

// A NAMESPACE HAS WHAT ITS QUOTAS HAVE LEFT, of each thing by the one with the least; none
// bounds a thing no quota names, nor anything as far as an engine knows that may not read
// them, whose boxes the cluster still refuses past one. A list that was not answered is an
// error, which is no word on the room.
//
// Mutations, each red: say what is used or allowed for what is left; bound what no quota
// does; take a list not answered for one with room, or one the engine may not read for an
// error.
func TestANamespaceHasWhatItsQuotasHaveLeft(t *testing.T) {
	t.Parallel()
	none := [5]int64{unbounded, unbounded, unbounded, unbounded, unbounded}
	for name, tc := range map[string]struct {
		quotas []corev1.ResourceQuota
		code   int
		want   [5]int64
		fails  bool
	}{
		"no quota": {want: none},
		"every bound": {quotas: []corev1.ResourceQuota{quota(map[corev1.ResourceName][2]string{
			"pods": {"3", "8"}, "requests.cpu": {"1500m", "16"}, "requests.memory": {"3Gi", "64Gi"},
			"limits.cpu": {"6", "32"}, "limits.memory": {"12Gi", "128Gi"}})},
			want: [5]int64{5, 14500, 61 << 30, 26000, 116 << 30}},
		"the least of two": {quotas: []corev1.ResourceQuota{
			quota(map[corev1.ResourceName][2]string{"pods": {"3", "8"}, "requests.cpu": {"1", "2"}}),
			quota(map[corev1.ResourceName][2]string{"pods": {"17", "19"}})},
			want: [5]int64{2, 1000, unbounded, unbounded, unbounded}},
		"lowered below what is used": {quotas: []corev1.ResourceQuota{
			quota(map[corev1.ResourceName][2]string{"pods": {"9", "8"}})},
			want: [5]int64{-1, unbounded, unbounded, unbounded, unbounded}},
		"none it may read":      {code: http.StatusForbidden, want: none},
		"a list never answered": {code: http.StatusInternalServerError, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			f.cluster.SetQuotas(tc.quotas...)
			f.cluster.RefuseQuotas(tc.code)
			left, _, _, err := sandbox.KubeRoom(t.Context(), f.boxes, coord.BoxUse{}, false)
			if (err != nil) != tc.fails || errors.Is(err, sandbox.ErrNoRoom) {
				t.Fatalf("reading the room = %v, want an error: %v", err, tc.fails)
			}
			if left != tc.want {
				t.Errorf("the namespace has %v left, want %v", left, tc.want)
			}
		})
	}
}

// A BOX IS COUNTED AT WHAT ITS POD TAKES OF THE QUOTA: what it asks for and may grow to, at
// its seat's learned size or the least, and beside it what the cluster adds of its own
// accord, as it added to the last one: its runtime class's overhead.
//
// Mutations, each red: leave out the pod, its limits or the overhead; count every box at
// the least size.
func TestABoxIsCountedAtWhatItsPodTakesOfTheQuota(t *testing.T) {
	t.Parallel()
	for name, used := range map[string]coord.BoxUse{
		"at the least size": {}, "at the size its seat has learned": {CPUMillicores: 1200, MemoryMiB: 3000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, seat := newKube(t), uuid.New()
			f.cluster.Admit = func(p *corev1.Pod) {
				p.Spec.Overhead = corev1.ResourceList{"cpu": resource.MustParse("250m"), "memory": resource.MustParse("120Mi")}
			}
			f.runBox(t, f.boxes, seat, used.CPUMillicores, used.MemoryMiB)
			pod, _ := f.cluster.Pod(f.kubeBox(t, sandbox.Spec{Seat: seat.String()}).ID())
			asks, may := pod.Spec.Containers[0].Resources.Requests, pod.Spec.Containers[0].Resources.Limits
			want := [5]int64{1, asks.Cpu().MilliValue() + 250, asks.Memory().Value() + 120<<20,
				may.Cpu().MilliValue() + 250, may.Memory().Value() + 120<<20}
			if _, next, _, err := sandbox.KubeRoom(t.Context(), f.boxes, used, false); err != nil || next != want {
				t.Errorf("the seat's next box is counted at %v (%v), want %v as its pod takes", next, err, want)
			}
		})
	}
}

// WHICH QUOTAS HOLD A BOX, AND WHAT ONE TAKES BESIDE ITS SIZE, IS READ OFF THE LAST ONE
// MADE, by what the cluster gave it: this node's own, and until it has made one, as after a
// restart, the newest there of any node's. So a full quota on the class the cluster gives
// every pod holds a node that has just started. Boxes that were not listed say nothing.
//
// Mutations, each red: judge a box as one of no class; know the class by this node's own
// boxes alone, or by the first or the last listed; take a list not answered for one of none.
func TestWhatTheClusterGivesABoxIsReadOffTheLastOneMade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		own, others []string // The priority class of each box made, in order.
		unlisted    bool     // Whether a list of the boxes goes unanswered.
		pods        int64
		fails       bool
	}{
		"none there":                        {pods: unbounded},
		"its own":                           {own: []string{"gold"}, pods: 5},
		"another's, before it has made one": {others: []string{"gold"}, pods: 5},
		"the newest of others'":             {others: []string{"", "", "gold"}, pods: 5},
		"the newest of others', of none":    {others: []string{"gold", "gold", ""}, pods: unbounded},
		"others', not listed":               {others: []string{"gold"}, unlisted: true, fails: true},
		"its own, others' not listed":       {own: []string{"gold"}, unlisted: true, pods: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			of := quota(map[corev1.ResourceName][2]string{"pods": {"3", "8"}})
			of.Spec.ScopeSelector = &corev1.ScopeSelector{MatchExpressions: []corev1.ScopedResourceSelectorRequirement{{
				ScopeName: corev1.ResourceQuotaScopePriorityClass, Operator: corev1.ScopeSelectorOpIn, Values: []string{"gold"}}}}
			f.cluster.SetQuotas(of)
			var class string
			gives := func(p *corev1.Pod) {
				p.Spec.PriorityClassName = class
				p.Spec.Overhead = corev1.ResourceList{"cpu": resource.MustParse("250m")}
			}
			f.cluster.Admit = gives
			for i, given := range tc.others {
				// THE NEWEST IS LISTED BETWEEN THE OLDER ONES, by its name.
				class = given
				box := []string{"box-000000000001", "box-0000000000ff", "box-000000000077"}[i]
				f.boxPod(t, box, "f1eet/node-2")
				f.cluster.SetPod(box, gives)
				f.cluster.Advance(time.Second)
			}
			for _, class = range tc.own {
				f.kubeBox(t, sandbox.Spec{})
			}
			if tc.unlisted {
				f.cluster.API().Core.(*fake.Clientset).PrependReactor("list", "pods",
					func(k8stesting.Action) (bool, runtime.Object, error) {
						return true, nil, apierrors.NewServiceUnavailable("no pod is listed")
					})
			}
			left, next, _, err := sandbox.KubeRoom(t.Context(), f.boxes, coord.BoxUse{}, false)
			if (err != nil) != tc.fails || errors.Is(err, sandbox.ErrNoRoom) {
				t.Fatalf("reading the room = %v, want an error: %v", err, tc.fails)
			}
			requests := int64(500)
			if len(tc.own)+len(tc.others) > 0 {
				requests += 250
			}
			if err == nil && (left[0] != tc.pods || next[1] != requests) {
				t.Errorf("the namespace has %d pods left and a box requests %dm of it, want %d and %dm", left[0], next[1],
					tc.pods, requests)
			}
		})
	}
}

// A BOX MADE WHILE THE ROOM IS READ IS NEVER MISSED: the quota has counted it, and its turn
// is not listed yet, so it counts twice until the next reading rather than not at all.
//
// Mutation: list the pods after the quotas, and it goes red.
func TestABoxMadeWhileTheRoomIsReadIsNeverMissed(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.cluster.SetQuota(4)
	listed, _ := f.cluster.Pod(f.kubeBox(t, sandbox.Spec{TurnID: "turn-1"}).ID())
	lists := 0
	f.cluster.API().Core.(*fake.Clientset).PrependReactor("list", "*",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			if lists++; lists == 2 {
				made := listed.DeepCopy()
				made.Name, made.Annotations["crewlet.ai/box-turn"] = "box-0000000000ff", "turn-2"
				f.cluster.Add(made)
			}
			return false, nil, nil
		})
	left, _, made, err := sandbox.KubeRoom(t.Context(), f.boxes, coord.BoxUse{}, true)
	if err != nil || !slices.Equal(made, []string{"turn-1"}) || left[0] != 2 {
		t.Errorf("with a box made between the lists %d pods are left beside those of %v (%v), want 2 beside turn-1's",
			left[0], made, err)
	}
}
