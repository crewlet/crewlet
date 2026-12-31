package sandbox_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// says is what a pass of boxes says the boxes use together, without the time it
// read them at, which is the cluster's.
func (f *kubeFixture) says(t *testing.T, boxes *sandbox.KubeBoxes) coord.BoxPods {
	t.Helper()
	got, err := boxes.Meter(t.Context(), nil)
	if err != nil || got == nil {
		t.Fatalf("a pass says %+v (%v), want what the boxes use", got, err)
	}
	if !got.At.Equal(f.cluster.Now()) {
		t.Errorf("read at %v, want the cluster's %v", got.At, f.cluster.Now())
	}
	got.At = time.Time{}
	return *got
}

// told is v as a failing test shows it: the numbers, not where they are kept.
func told(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A PASS SAYS WHAT THE BOXES OPEN NOW USE TOGETHER, whichever node made them: how
// many are a run's, a check's and a question's, how many of those the cluster has measured,
// and what these use. A box that ended or is being deleted is in none of it, nor is a
// pod that is no box. Where none is measured the sum is not known, which is not 0; where
// none is open it is.
//
// Mutation: count a pod whatever its state or its name, or say the sum of none
// measured, and a step goes red.
func TestAPassSaysWhatTheBoxesUseTogether(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	step := func(when string, want coord.BoxPods) {
		t.Helper()
		want.Quota = &coord.BoxQuota{}
		if got := f.says(t, f.boxes); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, a pass says %s, want %s", when, told(t, got), told(t, want))
		}
	}
	step("with no box open", coord.BoxPods{Cores: new(0.0), Memory: new(int64(0))})

	f.boxPod(t, "box-0000000000a1", "f1eet/node-1")
	f.boxPod(t, "box-0000000000a2", "f1eet/node-2")
	f.boxPod(t, "box-0000000000a3", "f1eet/node-2")
	f.cluster.SetPod("box-0000000000a3", func(p *corev1.Pod) { p.Labels["crewlet.ai/box-for"] = "check" })
	f.boxPod(t, "somebody-elses", "f1eet/node-2")
	f.cluster.SetMetrics("somebody-elses", "1000m", "1024Mi", 15*time.Second)
	step("with none measured", coord.BoxPods{Runs: 2, Checks: 1})

	f.cluster.SetMetrics("box-0000000000a1", "1250m", "1024Mi", 15*time.Second)
	f.cluster.SetMetrics("box-0000000000a3", "500m", "512Mi", 15*time.Second)
	step("with two of three measured",
		coord.BoxPods{Runs: 2, Checks: 1, Measured: 2, Cores: new(1.75), Memory: new(int64(1536 << 20))})

	f.cluster.End("box-0000000000a1", corev1.PodFailed, "Error")
	step("with a measured one ended",
		coord.BoxPods{Runs: 1, Checks: 1, Measured: 1, Cores: new(0.5), Memory: new(int64(512 << 20))})
	now := metav1.NewTime(f.cluster.Now())
	f.cluster.SetPod("box-0000000000a3", func(p *corev1.Pod) { p.DeletionTimestamp = &now })
	step("with the other being deleted", coord.BoxPods{Runs: 1})

	f.cluster.Delete("box-0000000000a2")
	f.boxPod(t, "box-0000000000a4", "f1eet/node-1")
	f.cluster.SetPod("box-0000000000a4", func(p *corev1.Pod) { p.Labels["crewlet.ai/box-for"] = "question" })
	step("with a question's alone, not measured", coord.BoxPods{Questions: 1})

	// ONE THAT THE ENGINE HAS JUST TO TRY THE NETWORK FROM is nobody's work.
	f.boxPod(t, "box-0000000000a5", "f1eet/node-1")
	f.cluster.SetPod("box-0000000000a5", func(p *corev1.Pod) { p.Labels["crewlet.ai/box-for"] = "try" })
	f.cluster.SetMetrics("box-0000000000a5", "250m", "64Mi", 15*time.Second)
	step("with a try's beside it, measured", coord.BoxPods{Questions: 1})
}

// quota is one as it stands, how much of each thing is used of how much.
func quota(amounts map[corev1.ResourceName][2]string) corev1.ResourceQuota {
	q := corev1.ResourceQuota{Status: corev1.ResourceQuotaStatus{Hard: corev1.ResourceList{}, Used: corev1.ResourceList{}}}
	for name, amount := range amounts {
		q.Status.Used[name], q.Status.Hard[name] = resource.MustParse(amount[0]), resource.MustParse(amount[1])
	}
	return q
}

// A PASS SAYS HOW MUCH OF EACH QUOTA ON A BOX IS TAKEN, as the cluster holds a box to
// it: whichever name it limits a thing by, of several on one thing the one with the least
// left, and only one that counts a box's pod, which has a deadline and requests and names
// no priority class, though the cluster may give it one.
//
// Mutation: read a quota by one of its two names, take the first or the fullest of two, or
// count a scope the wrong way, and a case goes red.
func TestAPassSaysHowMuchOfEachQuotaOnABoxIsTaken(t *testing.T) {
	t.Parallel()
	pods := func(used, hard string) corev1.ResourceQuota {
		return quota(map[corev1.ResourceName][2]string{"pods": {used, hard}})
	}
	scoped := func(scopes ...corev1.ScopedResourceSelectorRequirement) corev1.ResourceQuota {
		q := pods("3", "8")
		q.Spec.ScopeSelector = &corev1.ScopeSelector{MatchExpressions: scopes}
		return q
	}
	class := func(op corev1.ScopeSelectorOperator, values ...string) corev1.ResourceQuota {
		return scoped(corev1.ScopedResourceSelectorRequirement{ScopeName: corev1.ResourceQuotaScopePriorityClass,
			Operator: op, Values: values})
	}
	in := func(scopes ...corev1.ResourceQuotaScope) corev1.ResourceQuota {
		q := pods("3", "8")
		q.Spec.Scopes = scopes
		return q
	}
	threeOfEight := coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 3, Hard: 8}}
	for name, c := range map[string]struct {
		quotas []corev1.ResourceQuota
		class  string
		want   coord.BoxQuota
	}{
		"no quota": {},
		"every bound": {quotas: []corev1.ResourceQuota{quota(map[corev1.ResourceName][2]string{
			"pods": {"3", "8"}, "requests.cpu": {"1500m", "16"}, "requests.memory": {"3Gi", "64Gi"},
			"limits.cpu": {"6", "32"}, "limits.memory": {"12Gi", "128Gi"}, "requests.storage": {"1Gi", "2Gi"}})},
			want: coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 3, Hard: 8},
				RequestsCores:  &coord.QuotaTaken{Used: 1.5, Hard: 16},
				RequestsMemory: &coord.QuotaTaken{Used: 3 << 30, Hard: 64 << 30},
				LimitsCores:    &coord.QuotaTaken{Used: 6, Hard: 32},
				LimitsMemory:   &coord.QuotaTaken{Used: 12 << 30, Hard: 128 << 30}}},
		"by their other names": {quotas: []corev1.ResourceQuota{quota(map[corev1.ResourceName][2]string{
			"count/pods": {"3", "8"}, "cpu": {"250m", "1"}, "memory": {"1Gi", "2Gi"}})},
			want: coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 3, Hard: 8},
				RequestsCores:  &coord.QuotaTaken{Used: 0.25, Hard: 1},
				RequestsMemory: &coord.QuotaTaken{Used: 1 << 30, Hard: 2 << 30}}},
		"the least left first": {quotas: []corev1.ResourceQuota{pods("92", "97"), pods("3", "20")},
			want: coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 92, Hard: 97}}},
		"the least left last":            {quotas: []corev1.ResourceQuota{pods("19", "39"), pods("3", "8")}, want: threeOfEight},
		"with a deadline":                {quotas: []corev1.ResourceQuota{in("Terminating", "NotBestEffort")}, want: threeOfEight},
		"with no deadline":               {quotas: []corev1.ResourceQuota{in("NotTerminating")}},
		"with no requests":               {quotas: []corev1.ResourceQuota{in("BestEffort")}},
		"in one scope of two":            {quotas: []corev1.ResourceQuota{in("Terminating", "BestEffort")}},
		"near another namespace's":       {quotas: []corev1.ResourceQuota{in("CrossNamespacePodAffinity")}},
		"of any class, with none":        {quotas: []corev1.ResourceQuota{in("PriorityClass")}},
		"of any class, with one":         {quotas: []corev1.ResourceQuota{in("PriorityClass")}, class: "gold", want: threeOfEight},
		"of no class, with none":         {quotas: []corev1.ResourceQuota{class("DoesNotExist")}, want: threeOfEight},
		"of no class, with one":          {quotas: []corev1.ResourceQuota{class("DoesNotExist")}, class: "gold"},
		"of a class, with none":          {quotas: []corev1.ResourceQuota{class("In", "gold")}},
		"of a class, with it":            {quotas: []corev1.ResourceQuota{class("In", "tin", "gold")}, class: "gold", want: threeOfEight},
		"of a class, with another":       {quotas: []corev1.ResourceQuota{class("In", "tin")}, class: "gold"},
		"of every class but, with none":  {quotas: []corev1.ResourceQuota{class("NotIn", "tin")}, want: threeOfEight},
		"of every class but, with it":    {quotas: []corev1.ResourceQuota{class("NotIn", "gold")}, class: "gold"},
		"of every class but, with other": {quotas: []corev1.ResourceQuota{class("NotIn", "tin")}, class: "gold", want: threeOfEight},
		"selected by its deadline": {quotas: []corev1.ResourceQuota{scoped(corev1.ScopedResourceSelectorRequirement{
			ScopeName: corev1.ResourceQuotaScopeTerminating, Operator: corev1.ScopeSelectorOpExists})}, want: threeOfEight},
	} {
		f := newMeter(t)
		f.boxPod(t, "box-0000000000b1", "f1eet/node-1")
		f.cluster.SetPod("box-0000000000b1", func(p *corev1.Pod) { p.Spec.PriorityClassName = c.class })
		f.cluster.SetQuotas(c.quotas...)
		if got := f.says(t, f.boxes).Quota; !reflect.DeepEqual(got, &c.want) {
			t.Errorf("%s: the quota taken is %s, want %s", name, told(t, got), told(t, c.want))
		}
	}
}

// A BOX TAKEN IS SEEN IN THE QUOTA THE CLUSTER HOLDS IT TO: what a pass says is left is
// what the cluster refuses the next box by.
//
// Mutation: say the quota's bound for what is used of it, and this fails.
func TestAFullQuotaIsSaidFull(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.cluster.SetQuota(1)
	if got := f.says(t, f.boxes).Quota.Pods; got == nil || got.Share() != 0 {
		t.Errorf("before any box %s of the quota's pods is taken, want none", told(t, got))
	}
	f.boxPod(t, "box-0000000000c1", "f1eet/node-1")
	if got := f.says(t, f.boxes).Quota.Pods; got == nil || got.Share() != 1 {
		t.Errorf("with its one box open %s of the quota's pods is taken, want all", told(t, got))
	}
	if _, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-c"}); !errors.Is(err,
		sandbox.ErrNoRoom) {
		t.Errorf("a second box is refused by %v, want no room", err)
	}
}

// A QUOTA THAT CANNOT BE READ IS NOT SAID TO BE NONE, and costs a pass nothing else: the
// rest of what it says stands, and the pass has not failed, which would give its duty up.
// The log says it once as it starts and once as it ends, whatever the passes between.
//
// Not parallel: it captures the process-wide logger ([sandbox.CaptureLogs]).
//
// Mutation: answer an empty quota for one that was refused, fail the pass, or log each
// refusal, and a step goes red.
func TestAQuotaThatCannotBeReadIsNotSaidToBeNone(t *testing.T) {
	f := newMeter(t)
	f.cluster.SetQuota(4)
	f.boxPod(t, "box-0000000000d1", "f1eet/node-1")
	for _, c := range []struct {
		code   int
		reason string
	}{{http.StatusForbidden, "forbidden"}, {http.StatusInternalServerError, "unreachable"}} {
		logs := sandbox.CaptureLogs(t)
		f.cluster.RefuseQuotas(c.code)
		for range 3 {
			if got := f.says(t, f.boxes); got.Quota != nil || got.Runs != 1 {
				t.Errorf("%s: a pass says %s, want its one run and no word of the quota", c.reason, told(t, got))
			}
		}
		f.cluster.RefuseQuotas(0)
		for range 2 {
			if got := f.says(t, f.boxes).Quota; got == nil || !reflect.DeepEqual(got.Pods, &coord.QuotaTaken{Used: 1, Hard: 4}) {
				t.Errorf("%s: once it is read again the quota is %s, want one pod of four", c.reason, told(t, got))
			}
		}
		out := logs.String()
		if n := strings.Count(out, "kubernetes_box_quota_unread"); n != 1 || !strings.Contains(out, "reason="+c.reason) {
			t.Errorf("%s: three refusals are logged %d times, want once with the reason:\n%s", c.reason, n, out)
		}
		if n := strings.Count(out, "kubernetes_box_quota_read "); n != 1 {
			t.Errorf("%s: its return is logged %d times, want once:\n%s", c.reason, n, out)
		}
	}
}

// WHAT A PASS READ STANDS THOUGH IT FAILED AFTER, since the boxes use it all the same;
// a pass that could not read the pods has nothing to say, which is not that none is open.
//
// Mutation: answer nothing beside an error, or something beside a refused list, and a
// step goes red.
func TestAPassThatFailedSaysWhatItRead(t *testing.T) {
	t.Parallel()
	f := newMeter(t)
	f.boxPod(t, "box-0000000000e1", "f1eet/node-1")
	f.cluster.Advance(time.Minute) // So that the pass has box time to file.
	boxes := f.engineOf(t, "f1eet/node-1", &refusingMeters{Fleet: f.uses})
	if got, err := boxes.Meter(t.Context(), nil); !errors.Is(err, coord.ErrUnavailable) || got == nil || got.Runs != 1 {
		t.Errorf("a pass whose store failed says %+v (%v), want its one run beside the failure", got, err)
	}
	refused := errors.New("the API server is away")
	f.cluster.Clientset().PrependReactor("list", "pods",
		func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
	if got, err := f.boxes.Meter(t.Context(), nil); !errors.Is(err, refused) || got != nil {
		t.Errorf("a pass that read no pods says %+v (%v), want nothing beside the failure", got, err)
	}
}
