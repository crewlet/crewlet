package sandbox

import (
	"context"
	"math"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"

	"github.com/crewlet/crewlet/internal/coord"
)

// A PASS OF THE BOX METER ALSO SAYS WHAT THE BOXES USE NOW, together, and how much
// of the namespace's quota is taken ([coord.BoxPods]): what a node's machine says
// of its own boxes, for boxes on machines no node reads. The pods and their
// samples are the pass's own; the quota is one read more.

// openBox is whether p is a box still open: not ended, nor being deleted.
func openBox(p *corev1.Pod) bool { return !podEnded(p) && kubeBoxID().MatchString(p.Name) }

// usedTogether is what the open boxes of pods, read at the API server's time at,
// use together by their samples.
func (k *KubeBoxes) usedTogether(pods []corev1.Pod, samples map[string]*metricsv1beta1.PodMetrics,
	at time.Time) *coord.BoxPods {
	out := &coord.BoxPods{At: at.UTC()}
	var millicores, mib int64
	for i := range pods {
		p := &pods[i]
		if !openBox(p) || p.Labels[kubeLabelFor] == kubeForTry { // the engine's own, and gone in seconds
			continue
		}
		switch p.Labels[kubeLabelFor] {
		case kubeForCheck:
			out.Checks++
		case kubeForQuestion:
			out.Questions++
		default:
			out.Runs++
		}
		if sample := samples[p.Name]; sample != nil {
			cpu, memory := k.used(sample)
			millicores, mib = millicores+cpu, mib+memory
			out.Measured++
		}
	}
	// NONE OPEN USES NOTHING, whether or not the cluster measures.
	if out.Measured > 0 || out.Runs+out.Checks+out.Questions == 0 {
		out.Cores, out.Memory = new(float64(millicores)/1000), new(mib<<20)
	}
	return out
}

// quota is what the namespace's quotas hold the boxes of pods to, nil where they
// cannot be read. Nothing else of a pass needs it, so an engine whose account may not
// read them goes without.
func (k *KubeBoxes) quota(ctx context.Context, pods []corev1.Pod) *coord.BoxQuota {
	quotas, err := k.quotas(ctx)
	if err != nil {
		return nil
	}
	// A box names no priority class, and the cluster may give it one.
	class := ""
	for i := range pods {
		if openBox(&pods[i]) {
			class = pods[i].Spec.PriorityClassName
		}
	}
	return quotaOf(quotas, class)
}

// quotas lists the namespace's quotas. That they cannot be read is said once as it
// starts and once as it ends, whichever of its callers finds it.
func (k *KubeBoxes) quotas(ctx context.Context) ([]corev1.ResourceQuota, error) {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	list, err := k.api.Core.CoreV1().ResourceQuotas(k.opts.Namespace).List(bounded, metav1.ListOptions{})
	if ctx.Err() != nil {
		return nil, ctx.Err() // The caller ran out, which says nothing of the read.
	}
	switch state, moved := k.sayRead(&k.quotaSaid, err); {
	case !moved:
	case err != nil:
		log.WarnContext(ctx, "kubernetes_box_quota_unread", "namespace", k.opts.Namespace, "reason", state,
			"error", err.Error(), "detail", "how much of the boxes namespace's quota is taken is not shown, "+
				"and no agent begins to wait for room in it, until it can be read, for which the engine's "+
				"account needs list on resourcequotas there; the cluster holds the boxes to it all the same, so "+
				"a run past it is refused and tried again")
	default:
		log.InfoContext(ctx, "kubernetes_box_quota_read", "namespace", k.opts.Namespace)
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// quotaOf is what quotas hold a box of priority class to. Where several bound one
// thing it is the one with the least of it left, which refuses a box first.
func quotaOf(quotas []corev1.ResourceQuota, class string) *coord.BoxQuota {
	out := &coord.BoxQuota{}
	for i := range quotas {
		q := &quotas[i]
		if !boundsBoxes(q.Spec, class) {
			continue
		}
		for _, bound := range []struct {
			name corev1.ResourceName
			held **coord.QuotaTaken
		}{
			{corev1.ResourcePods, &out.Pods}, {"count/pods", &out.Pods},
			{corev1.ResourceRequestsCPU, &out.RequestsCores}, {corev1.ResourceCPU, &out.RequestsCores},
			{corev1.ResourceRequestsMemory, &out.RequestsMemory}, {corev1.ResourceMemory, &out.RequestsMemory},
			{corev1.ResourceLimitsCPU, &out.LimitsCores}, {corev1.ResourceLimitsMemory, &out.LimitsMemory},
		} {
			hard, bounds := q.Status.Hard[bound.name]
			if !bounds {
				continue
			}
			taken := &coord.QuotaTaken{Used: amountOf(q.Status.Used[bound.name]), Hard: amountOf(hard)}
			if held := *bound.held; held == nil || taken.Hard-taken.Used < held.Hard-held.Used {
				*bound.held = taken
			}
		}
	}
	return out
}

// boundsBoxes is whether a quota counts the pod of a box of priority class: one of
// scopes counts only the pods in all of them.
func boundsBoxes(q corev1.ResourceQuotaSpec, class string) bool {
	var scopes []corev1.ScopedResourceSelectorRequirement
	for _, name := range q.Scopes {
		scopes = append(scopes, corev1.ScopedResourceSelectorRequirement{ScopeName: name,
			Operator: corev1.ScopeSelectorOpExists})
	}
	if q.ScopeSelector != nil {
		scopes = append(scopes, q.ScopeSelector.MatchExpressions...)
	}
	for _, s := range scopes {
		if !boxIn(s, class) {
			return false
		}
	}
	return true
}

// boxIn is whether the pod of a box of priority class is in scope s, as Kubernetes
// matches the two: it has a deadline and asks for what it needs ([KubeBoxes.pod]).
func boxIn(s corev1.ScopedResourceSelectorRequirement, class string) bool {
	switch s.ScopeName {
	case corev1.ResourceQuotaScopeTerminating, corev1.ResourceQuotaScopeNotBestEffort:
		return true
	case corev1.ResourceQuotaScopePriorityClass:
		switch s.Operator {
		case corev1.ScopeSelectorOpIn:
			return slices.Contains(s.Values, class)
		case corev1.ScopeSelectorOpNotIn:
			return !slices.Contains(s.Values, class)
		case corev1.ScopeSelectorOpExists:
			return class != ""
		case corev1.ScopeSelectorOpDoesNotExist:
			return class == ""
		}
	}
	return false
}

// amountOf is q as a number, to the thousandth a count of processors is told in.
func amountOf(q resource.Quantity) float64 { return math.Round(q.AsApproximateFloat64()*1000) / 1000 }
