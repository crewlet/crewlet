// Package kubetest is TEST-ONLY: a stand-in cluster for the kubernetes cell's
// suites, behind client-go's own fake clientsets, so the cell drives it as it
// drives a real one. It holds pods and their Secrets in memory with a pod
// and memory quota, finalizers that hold a deleted pod until [Cluster.Release],
// owner-reference collection of a removed pod's Secrets, a delete's UID
// precondition, dry runs that store nothing, watches that answer each change,
// the namespace's quotas and what is taken of them, the resource metrics API's
// pod metrics, and the API server's clock. Its
// kubelet marks a pod ready once its Secret exists ([Cluster.OnSecret]) and,
// for a pod mounting a claim, the scheduler has placed it. Claims, nodes and
// storage classes are claims.go's: binding at a claim's first pod, the
// scheduler's refusals, a claim quota, pvc-protection and owner collection.
//
// An exec runs the real command in /bin/sh on this machine, under the pod's
// own reaper (reaper.go), with the box's paths ([sandbox.DefaultHome],
// [sandbox.KubeBoxDir], [sandbox.KubeBoxStateDir]) moved under a directory of
// the pod's own, the box's environment file written there from its Secret.
// Every exec's argv is recorded, and a pod that ended takes none.
package kubetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest/kubemsg"
)

// Cluster is the stand-in cluster.
type Cluster struct {
	// Quota, where at least zero, is how many pods that have not ended the
	// namespace may hold; a create past it is refused as a ResourceQuota
	// refuses it. Set it before the cluster is used, or with [Cluster.SetQuota].
	Quota int
	// RequestsMemoryMiB, where above zero, is how much memory the requests of
	// the pods that have not ended may add up to, in MiB.
	RequestsMemoryMiB int
	// Admit, where set, changes each pod as its create is admitted, before a quota
	// judges it: a runtime class's overhead and a priority class are set so. It runs
	// under the cluster's lock, and is set before the cluster is used.
	Admit func(pod *corev1.Pod)
	// OnSecret, where set, is told each Secret once it is created and the pod
	// it belongs to, in place of the kubelet's [Cluster.Ready]. It runs on its
	// own goroutine, as a kubelet starts a pod apart from the create: the fake
	// clientset holds one lock over every reaction, so a hook that waits
	// inside one would stop every other call.
	OnSecret func(pod corev1.Pod, secret corev1.Secret)
	// Bin, where set, is a directory put first on every exec's PATH: a
	// suite's stand-ins for the programs a box's image holds.
	Bin string
	// Moves, where set, are paths of the box beside its own and where each is
	// moved to, in pairs: files a pod's scripts see elsewhere than this host's
	// at the same path. Set it before a pod runs.
	Moves []string

	t    testing.TB
	root string
	api  *sandbox.KubeAPI

	mu         sync.Mutex
	now        time.Time
	metrics    map[string]metricsv1beta1.PodMetrics
	noMetrics  int
	quotas     []corev1.ResourceQuota
	noQuotas   int
	expire     int
	watches    int
	noSecrets  bool
	refused    int
	dryRefused int
	rv         int
	pods       map[string]*corev1.Pod
	secrets    map[string]*corev1.Secret
	deletedBy  map[string]string
	changed    chan struct{}
	argvs      [][]string
	failing    map[string]*away
	reapers    map[string]*reaperConn
	reaperErrs []error
	claims     claimState
	hooks      sync.WaitGroup
	done       chan struct{}
}

// reaperConn is a pod's reaper as the suite reaches it.
type reaperConn struct {
	sock *net.UnixConn
	cmd  *exec.Cmd
	ends podEnds
}

// New is an empty cluster, stopped with t.
func New(t testing.TB) *Cluster {
	t.Helper()
	c := &Cluster{
		Quota: -1, t: t, root: t.TempDir(), metrics: map[string]metricsv1beta1.PodMetrics{},
		pods: map[string]*corev1.Pod{}, secrets: map[string]*corev1.Secret{}, deletedBy: map[string]string{},
		changed: make(chan struct{}), reapers: map[string]*reaperConn{}, done: make(chan struct{}),
		claims: newClaimState(),
	}
	core := fake.NewClientset()
	core.PrependReactor("*", "pods", c.failingFirst(c.podReaction))
	core.PrependReactor("*", "secrets", c.failingFirst(c.secretReaction))
	core.PrependReactor("*", "persistentvolumeclaims", c.failingFirst(c.claimReaction))
	core.PrependReactor("*", "storageclasses", c.classReaction)
	core.PrependReactor("list", "resourcequotas", c.quotaReaction)
	core.PrependWatchReactor("pods", c.watchReaction)
	metrics := metricsfake.NewSimpleClientset()
	metrics.PrependReactor("list", "pods", c.metricsReaction)
	c.api = &sandbox.KubeAPI{Core: core, Metrics: metrics, Exec: c.exec, Clock: c.Now}
	t.Cleanup(c.stop)
	return c
}

// API is the cluster as the kubernetes cell reaches one.
func (c *Cluster) API() *sandbox.KubeAPI { return c.api }

func (c *Cluster) stop() {
	c.mu.Lock()
	close(c.done)
	names := slices.Collect(maps.Keys(c.reapers))
	c.mu.Unlock()
	for _, name := range names {
		c.endProcesses(name)
	}
	c.hooks.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, err := range c.reaperErrs {
		c.t.Errorf("kubetest: %v", err)
	}
}

// Pod is the pod named name, false where there is none.
func (c *Cluster) Pod(name string) (corev1.Pod, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pods[name]
	if !ok {
		return corev1.Pod{}, false
	}
	return *p.DeepCopy(), true
}

// Secret is the Secret named name, false where there is none.
func (c *Cluster) Secret(name string) (corev1.Secret, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.secrets[name]
	if !ok {
		return corev1.Secret{}, false
	}
	return *s.DeepCopy(), true
}

// Pods are the names of the pods held, sorted.
func (c *Cluster) Pods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.pods))
}

// Add stores pod as the API server stores a create, as another engine or a
// person made it.
func (c *Cluster) Add(pod *corev1.Pod) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := pod.DeepCopy()
	c.stampLocked(p)
	c.pods[p.Name] = p
}

// SetPod changes the pod named name and answers its watchers.
func (c *Cluster) SetPod(name string, change func(*corev1.Pod)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.pods[name]; ok {
		change(p)
		c.bumpLocked(&p.ObjectMeta)
	}
}

// Ready marks the pod named name running and ready, started now where it had
// not started, as its kubelet does once its Secret is mounted.
func (c *Cluster) Ready(name string) {
	c.SetPod(name, func(p *corev1.Pod) {
		now := metav1.NewTime(c.clockLocked())
		p.Status.Phase, p.Status.PodIP = corev1.PodRunning, "10.0.0.1"
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue,
			LastTransitionTime: now}}
		if p.Status.StartTime == nil {
			p.Status.StartTime = &now
		}
	})
}

// End ends the pod named name in phase (Succeeded or Failed), its container
// terminated now with reason, and every process of it with it.
func (c *Cluster) End(name string, phase corev1.PodPhase, reason string) {
	c.SetPod(name, func(p *corev1.Pod) {
		now := metav1.NewTime(c.clockLocked())
		p.Status.Phase = phase
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse,
			LastTransitionTime: now}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "box", State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: reason, FinishedAt: now}}}}
	})
	c.endProcesses(name)
}

// SetNow sets the API server's clock: the time a timed read answers, and the
// instants it stamps. Until it is set the clock is the wall clock.
func (c *Cluster) SetNow(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

// Advance moves the clock [Cluster.SetNow] set by d.
func (c *Cluster) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.clockLocked().Add(d)
}

// Now is the API server's clock.
func (c *Cluster) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clockLocked()
}

// clockLocked is the clock to the second, as the API server stamps an object
// and dates an answer.
func (c *Cluster) clockLocked() time.Time {
	if c.now.IsZero() {
		return time.Now().UTC().Truncate(time.Second)
	}
	return c.now
}

// SetMetrics is what the resource metrics API answers of the pod named name:
// its CPU (a quantity such as "250m") and memory working set (such as
// "300Mi") over window, ending at the clock now.
func (c *Cluster) SetMetrics(name, cpu, memory string, window time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.metrics[name] = metricsv1beta1.PodMetrics{
		ObjectMeta: metav1.ObjectMeta{Name: name}, Timestamp: metav1.NewTime(c.clockLocked()),
		Window: metav1.Duration{Duration: window},
		Containers: []metricsv1beta1.ContainerMetrics{{Name: "box", Usage: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)}}},
	}
}

// ClearMetrics forgets every pod's metrics.
func (c *Cluster) ClearMetrics() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.metrics)
}

// RefuseMetrics answers the resource metrics API with code (404 where the
// cluster serves none, 403 where the account may not read it); 0 serves it.
func (c *Cluster) RefuseMetrics(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noMetrics = code
}

// Delete deletes the pod named name, as a delete of it does.
func (c *Cluster) Delete(name string) {
	c.mu.Lock()
	p, ok := c.pods[name]
	if ok {
		c.deleteLocked(p)
	}
	c.mu.Unlock()
	if ok {
		c.endProcesses(name)
	}
}

// ExpireWatches refuses the next n watches as Expired, as the API server
// refuses one from a version it no longer holds.
func (c *Cluster) ExpireWatches(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire = n
}

// Watches is how many watches the cluster was asked for.
func (c *Cluster) Watches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.watches
}

// SetQuota sets [Cluster.Quota] while the cluster is in use.
func (c *Cluster) SetQuota(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Quota = n
}

// SetRequestsMemoryMiB sets [Cluster.RequestsMemoryMiB] while the cluster is
// in use.
func (c *Cluster) SetRequestsMemoryMiB(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.RequestsMemoryMiB = n
}

// SetQuotas has the namespace answer quotas as they stand, beside the one
// [Cluster.Quota] and [Cluster.RequestsMemoryMiB] make. They refuse no pod.
func (c *Cluster) SetQuotas(quotas ...corev1.ResourceQuota) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.quotas = quotas
}

// RefuseQuotas answers a list of the namespace's quotas with code (403 where the
// account may not read them); 0 serves it.
func (c *Cluster) RefuseQuotas(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noQuotas = code
}

// Refused is how many pod creates the quota refused, dry runs apart.
func (c *Cluster) Refused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// DryRunsRefused is how many dry-run pod creates the quota refused.
func (c *Cluster) DryRunsRefused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dryRefused
}

// RefuseSecrets refuses every Secret create, as RBAC refuses one.
func (c *Cluster) RefuseSecrets() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noSecrets = true
}

// DeletedBy is the UID precondition of the last delete of the pod named name,
// "" where it named none, and false where the pod was never deleted.
func (c *Cluster) DeletedBy(name string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid, ok := c.deletedBy[name]
	return uid, ok
}

// Release removes the finalizers of the pod named name, as their owner does,
// and the pod with them where it is deleting.
func (c *Cluster) Release(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pods[name]
	if !ok {
		return
	}
	p.Finalizers = nil
	if p.DeletionTimestamp != nil {
		c.removeLocked(p)
		return
	}
	c.bumpLocked(&p.ObjectMeta)
}

// Execs are the argvs of every exec the cluster was asked for, in order.
func (c *Cluster) Execs() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.argvs)
}

// Home is the directory the pod named name's box home is moved to: the
// pod's own, or the claim's it mounts there ([Cluster.ClaimHome]).
func (c *Cluster) Home(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.homeLocked(name)
}

// moves are the box's paths and where each is moved to in pod's directory.
func (c *Cluster) moves(pod string) []string {
	dir := filepath.Join(c.root, pod)
	return append([]string{sandbox.KubeBoxStateDir, filepath.Join(dir, "state"), sandbox.KubeBoxDir,
		filepath.Join(dir, "run"), sandbox.DefaultHome, c.Home(pod)}, c.Moves...)
}

func (c *Cluster) bumpLocked(m *metav1.ObjectMeta) {
	c.rv++
	m.ResourceVersion = strconv.Itoa(c.rv)
	close(c.changed)
	c.changed = make(chan struct{})
}

// stampLocked stamps a stored pod as the API server does: its UID, creation
// and version, Pending.
func (c *Cluster) stampLocked(p *corev1.Pod) {
	p.UID = types.UID("uid-" + p.Name)
	p.CreationTimestamp = metav1.NewTime(c.clockLocked())
	if p.Status.Phase == "" {
		p.Status.Phase = corev1.PodPending
	}
	c.bumpLocked(&p.ObjectMeta)
}

// podReaction answers the pod verbs the cell uses. The fake hands a reaction
// a copy of the call, so an answer is the object as stored, never the
// caller's.
func (c *Cluster) podReaction(action k8stesting.Action) (bool, runtime.Object, error) {
	if a, ok := action.(k8stesting.DeleteAction); ok && action.GetVerb() == "delete" {
		ended, err := c.deleteAction(a)
		if ended {
			c.endProcesses(a.GetName())
		}
		return true, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch action.GetVerb() {
	case "create":
		obj, err := c.createLocked(action.(k8stesting.CreateAction))
		return true, obj, err
	case "get":
		name := action.(k8stesting.GetAction).GetName()
		p, ok := c.pods[name]
		if !ok {
			return true, nil, apierrors.NewNotFound(corev1.Resource("pods"), name)
		}
		return true, p.DeepCopy(), nil
	case "list":
		list := &corev1.PodList{}
		for _, name := range slices.Sorted(maps.Keys(c.pods)) {
			list.Items = append(list.Items, *c.pods[name].DeepCopy())
		}
		return true, list, nil
	}
	return true, nil, apierrors.NewMethodNotSupported(corev1.Resource("pods"), action.GetVerb())
}

// creating is a create call with its options.
type creating interface {
	k8stesting.CreateAction
	GetCreateOptions() metav1.CreateOptions
}

func (c *Cluster) createLocked(a k8stesting.CreateAction) (runtime.Object, error) {
	p, ok := a.GetObject().(*corev1.Pod)
	if !ok {
		return nil, apierrors.NewBadRequest("not a pod")
	}
	var dry bool
	if o, ok := a.(creating); ok {
		dry = slices.Contains(o.GetCreateOptions().DryRun, metav1.DryRunAll)
	}
	if _, held := c.pods[p.Name]; held {
		return nil, apierrors.NewAlreadyExists(corev1.Resource("pods"), p.Name)
	}
	if c.Admit != nil {
		p = p.DeepCopy()
		c.Admit(p)
	}
	running, requested := c.takenLocked()
	refuse := func(msg string) error {
		if dry {
			c.dryRefused++
		} else {
			c.refused++
		}
		return apierrors.NewForbidden(corev1.Resource("pods"), p.Name, errors.New(msg))
	}
	if c.Quota >= 0 && running >= c.Quota {
		return nil, refuse(fmt.Sprintf("exceeded quota: crewlet-company, requested: pods=1, used: pods=%d, "+
			"limited: pods=%d", running, c.Quota))
	}
	if asks := requestedMiB(p); c.RequestsMemoryMiB > 0 && requested+asks > c.RequestsMemoryMiB {
		return nil, refuse(fmt.Sprintf("exceeded quota: crewlet-company, requested: requests.memory=%dMi, used: "+
			"requests.memory=%dMi, limited: requests.memory=%dMi", asks, requested, c.RequestsMemoryMiB))
	}
	if dry {
		return p.DeepCopy(), nil
	}
	stored := p.DeepCopy()
	stored.Status = corev1.PodStatus{}
	c.stampLocked(stored)
	c.pods[stored.Name] = stored
	c.scheduleLocked(stored)
	return stored.DeepCopy(), nil
}

// takenLocked is what the pods that have not ended take of the quota: how many
// they are, and the memory their requests add up to, in MiB.
func (c *Cluster) takenLocked() (running, requested int) {
	for _, held := range c.pods {
		if held.Status.Phase != corev1.PodSucceeded && held.Status.Phase != corev1.PodFailed {
			running++
			requested += requestedMiB(held)
		}
	}
	return running, requested
}

// requestedMiB is the memory p's containers request, with its runtime class's overhead,
// in MiB.
func requestedMiB(p *corev1.Pod) int {
	total := int(p.Spec.Overhead.Memory().Value() >> 20)
	for _, ctr := range p.Spec.Containers {
		if q, ok := ctr.Resources.Requests[corev1.ResourceMemory]; ok {
			total += int(q.Value() >> 20)
		}
	}
	return total
}

// deleteAction deletes as a's preconditions allow, true where the pod's
// processes are to end.
func (c *Cluster) deleteAction(a k8stesting.DeleteAction) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := a.GetName()
	p, ok := c.pods[name]
	if !ok {
		return false, apierrors.NewNotFound(corev1.Resource("pods"), name)
	}
	uid := ""
	if pre := a.GetDeleteOptions().Preconditions; pre != nil && pre.UID != nil {
		uid = string(*pre.UID)
	}
	c.deletedBy[name] = uid
	if uid != "" && uid != string(p.UID) {
		return false, apierrors.NewConflict(corev1.Resource("pods"), name,
			kubemsg.UIDMismatch("/registry/pods/"+a.GetNamespace()+"/"+name, types.UID(uid), p.UID))
	}
	c.deleteLocked(p)
	return true, nil
}

func (c *Cluster) deleteLocked(p *corev1.Pod) {
	if len(p.Finalizers) == 0 {
		c.removeLocked(p)
		return
	}
	if p.DeletionTimestamp == nil {
		now := metav1.NewTime(c.clockLocked())
		p.DeletionTimestamp = &now
		c.bumpLocked(&p.ObjectMeta)
	}
}

// removeLocked removes p and, as the garbage collector does, every Secret it
// owns.
func (c *Cluster) removeLocked(p *corev1.Pod) {
	delete(c.pods, p.Name)
	for key, s := range c.secrets {
		for _, ref := range s.OwnerReferences {
			if ref.UID == p.UID {
				delete(c.secrets, key)
			}
		}
	}
	c.bumpLocked(&p.ObjectMeta)
	c.collectLocked()
	c.protectLocked()
}

func (c *Cluster) secretReaction(action k8stesting.Action) (bool, runtime.Object, error) {
	switch action.GetVerb() {
	case "create":
		s, ok := action.(k8stesting.CreateAction).GetObject().(*corev1.Secret)
		if !ok {
			return true, nil, apierrors.NewBadRequest("not a secret")
		}
		c.mu.Lock()
		if c.noSecrets {
			c.mu.Unlock()
			return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), s.Name,
				errors.New("cannot create secrets"))
		}
		if _, held := c.secrets[s.Name]; held {
			c.mu.Unlock()
			return true, nil, apierrors.NewAlreadyExists(corev1.Resource("secrets"), s.Name)
		}
		stored := s.DeepCopy()
		c.bumpLocked(&stored.ObjectMeta)
		c.secrets[stored.Name] = stored
		var owner *corev1.Pod
		for _, ref := range stored.OwnerReferences {
			if p, held := c.pods[ref.Name]; held && ref.Kind == "Pod" && p.UID == ref.UID {
				owner = p.DeepCopy()
			}
		}
		on := c.OnSecret
		c.mu.Unlock()
		switch {
		case owner != nil && !placedLocked(owner):
			// UNPLACED, its kubelet is none yet: it starts once placed.
		case owner != nil && on != nil:
			pod, secret := *owner, *stored.DeepCopy()
			c.hooks.Go(func() { on(pod, secret) })
		case owner != nil:
			c.Ready(owner.Name)
		}
		return true, stored.DeepCopy(), nil
	case "get":
		name := action.(k8stesting.GetAction).GetName()
		c.mu.Lock()
		defer c.mu.Unlock()
		s, ok := c.secrets[name]
		if !ok {
			return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), name)
		}
		return true, s.DeepCopy(), nil
	}
	return true, nil, apierrors.NewMethodNotSupported(corev1.Resource("secrets"), action.GetVerb())
}

func (c *Cluster) metricsReaction(k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gr := schema.GroupResource{Group: "metrics.k8s.io", Resource: "pods"}
	switch c.noMetrics {
	case 0:
	case 403:
		return true, nil, apierrors.NewForbidden(gr, "", errors.New("cannot list pods.metrics.k8s.io"))
	default:
		return true, nil, apierrors.NewNotFound(gr, "")
	}
	list := &metricsv1beta1.PodMetricsList{}
	for _, name := range slices.Sorted(maps.Keys(c.metrics)) {
		m := c.metrics[name]
		list.Items = append(list.Items, *m.DeepCopy())
	}
	return true, list, nil
}

// quotaReaction lists the namespace's quotas: crewlet-company, where one bounds
// anything, and those of [Cluster.SetQuotas].
func (c *Cluster) quotaReaction(k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch gr := corev1.Resource("resourcequotas"); c.noQuotas {
	case 0:
	case http.StatusForbidden:
		return true, nil, apierrors.NewForbidden(gr, "", errors.New("cannot list resourcequotas"))
	default:
		return true, nil, apierrors.NewInternalError(errors.New("the API server answers no quota"))
	}
	hard, used := corev1.ResourceList{}, corev1.ResourceList{}
	running, requested := c.takenLocked()
	if c.Quota >= 0 {
		hard[corev1.ResourcePods] = *resource.NewQuantity(int64(c.Quota), resource.DecimalSI)
		used[corev1.ResourcePods] = *resource.NewQuantity(int64(running), resource.DecimalSI)
	}
	if c.RequestsMemoryMiB > 0 {
		hard[corev1.ResourceRequestsMemory] = *resource.NewQuantity(int64(c.RequestsMemoryMiB)<<20, resource.BinarySI)
		used[corev1.ResourceRequestsMemory] = *resource.NewQuantity(int64(requested)<<20, resource.BinarySI)
	}
	list := &corev1.ResourceQuotaList{}
	if len(hard) > 0 {
		list.Items = append(list.Items, corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "crewlet-company"},
			Spec: corev1.ResourceQuotaSpec{Hard: hard}, Status: corev1.ResourceQuotaStatus{Hard: hard, Used: used}})
	}
	for i := range c.quotas {
		list.Items = append(list.Items, *c.quotas[i].DeepCopy())
	}
	return true, list, nil
}

func (c *Cluster) watchReaction(action k8stesting.Action) (bool, watch.Interface, error) {
	a, ok := action.(k8stesting.WatchAction)
	if !ok {
		return true, nil, apierrors.NewBadRequest("not a watch")
	}
	restrictions := a.GetWatchRestrictions()
	name, _ := restrictions.Fields.RequiresExactMatch("metadata.name")
	sent, _ := strconv.Atoi(restrictions.ResourceVersion)
	c.mu.Lock()
	c.watches++
	c.mu.Unlock()
	if _, err := c.failed(action); err != nil {
		return true, nil, err
	}
	c.mu.Lock()
	expired := c.expire > 0
	if expired {
		c.expire--
	}
	c.mu.Unlock()
	if expired {
		return true, nil, apierrors.NewResourceExpired("too old resource version")
	}
	w := &podWatch{events: make(chan watch.Event), stop: make(chan struct{})}
	go c.feed(w, name, sent)
	return true, w, nil
}

// podWatch is one watch of one pod.
type podWatch struct {
	events chan watch.Event
	stop   chan struct{}
	once   sync.Once
}

func (w *podWatch) Stop()                          { w.once.Do(func() { close(w.stop) }) }
func (w *podWatch) ResultChan() <-chan watch.Event { return w.events }

// feed sends w every change of the pod named name past version sent, and its
// deletion, until w stops or the cluster does.
func (c *Cluster) feed(w *podWatch, name string, sent int) {
	defer close(w.events)
	for {
		c.mu.Lock()
		p, ok := c.pods[name]
		var snapshot *corev1.Pod
		rv := 0
		if ok {
			snapshot = p.DeepCopy()
			rv, _ = strconv.Atoi(snapshot.ResourceVersion)
		}
		changed := c.changed
		c.mu.Unlock()
		event := watch.Event{}
		switch {
		case !ok:
			event = watch.Event{Type: watch.Deleted, Object: &corev1.Pod{}}
		case rv > sent:
			sent = rv
			event = watch.Event{Type: watch.Modified, Object: snapshot}
		}
		if event.Type != "" {
			select {
			case w.events <- event:
			case <-w.stop:
				return
			case <-c.done:
				return
			}
			if !ok {
				return
			}
		}
		select {
		case <-changed:
		case <-w.stop:
			return
		case <-c.done:
			return
		}
	}
}

// exec runs argv in the pod named pod, as the API server's exec does: refused
// for a pod that is not running.
func (c *Cluster) exec(ctx context.Context, _, pod string, argv []string, stdin io.Reader,
	stdout, stderr io.Writer) (int, error) {
	c.mu.Lock()
	c.argvs = append(c.argvs, slices.Clone(argv))
	p, ok := c.pods[pod]
	running := ok && p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil
	var r *reaperConn
	var err error
	if running {
		r, err = c.reaperLocked(pod)
	}
	c.mu.Unlock()
	switch {
	case !ok:
		return 0, apierrors.NewNotFound(corev1.Resource("pods"), pod)
	case !running:
		return 0, apierrors.NewBadRequest("cannot exec into a container in a pod that is not running")
	case err != nil:
		return 0, err
	}
	return c.spawn(ctx, pod, r, argv, stdin, stdout, stderr)
}

// reaperLocked is pod's reaper, started with its directories and its
// environment file, written from its Secret, the first time it is asked for.
func (c *Cluster) reaperLocked(pod string) (*reaperConn, error) {
	if r, ok := c.reapers[pod]; ok {
		return r, nil
	}
	dir := filepath.Join(c.root, pod)
	for _, d := range []string{c.homeLocked(pod), filepath.Join(dir, "run"), filepath.Join(dir, "state"),
		filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	var env []byte
	if s, ok := c.secrets[pod]; ok {
		env = s.Data["env"]
	}
	if err := os.WriteFile(filepath.Join(dir, "run", "env"), env, 0o600); err != nil {
		return nil, err
	}
	r, err := startReaper()
	if err != nil {
		return nil, err
	}
	c.reapers[pod] = r
	return r, nil
}

// startReaper starts a pod's reaper and its runtime, whose pids it waits to
// hear.
func startReaper() (_ *reaperConn, err error) {
	ours, theirs, err := socketPair()
	if err != nil {
		return nil, err
	}
	defer func() { _ = theirs.Close() }()
	cmd := exec.Command(os.Args[0]) //nolint:noctx // the reaper ends when its socket closes
	cmd.Env = append(os.Environ(), reaperEnv+"="+asReaper)
	cmd.ExtraFiles = []*os.File{theirs}
	cmd.Stderr = os.Stderr
	says, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = ours.Close()
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	conn, err := net.FileConn(ours)
	_ = ours.Close()
	if err != nil {
		return nil, err
	}
	ends := podEnds{init: cmd.Process.Pid}
	if _, err = fmt.Fscanln(says, &ends.outside); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("kubetest: the pod's reaper did not say its runtime's pid: %w", err)
	}
	return &reaperConn{sock: conn.(*net.UnixConn), cmd: cmd, ends: ends}, nil
}

// endProcesses ends every process of the pod named name, as its runtime does
// when its container exits, and waits for its reaper.
func (c *Cluster) endProcesses(name string) {
	c.mu.Lock()
	r, ok := c.reapers[name]
	delete(c.reapers, name)
	c.mu.Unlock()
	if !ok {
		return
	}
	_ = r.sock.Close()
	// A REAPER THAT FAILED is the suite's own fault, told at the cluster's stop:
	// its pod's processes may have outlived the pod.
	if err := r.cmd.Wait(); err != nil {
		c.mu.Lock()
		c.reaperErrs = append(c.reaperErrs, fmt.Errorf("pod %s's reaper: %w", name, err))
		c.mu.Unlock()
	}
}

// spawn runs argv in pod under r, the box's script, which its stdin opens with
// after how many lines it has, with the box's paths moved to the pod's directory.
func (c *Cluster) spawn(ctx context.Context, pod string, r *reaperConn, argv []string, stdin io.Reader,
	stdout, stderr io.Writer) (int, error) {
	in := bufio.NewReader(stdin)
	lines, err := in.ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("kubetest: an exec that names no script: %w", err)
	}
	count, err := strconv.Atoi(strings.TrimSuffix(lines, "\n"))
	if err != nil {
		return 0, fmt.Errorf("kubetest: an exec that names no script: %w", err)
	}
	var script string
	for range count {
		line, err := in.ReadString('\n')
		if err != nil {
			return 0, fmt.Errorf("kubetest: an exec whose script is cut off: %w", err)
		}
		script += line
	}
	moves := c.moves(pod)
	script, err = r.ends.inScript(strings.NewReplacer(moves...).Replace(script))
	if err != nil {
		return 0, err
	}
	script = fmt.Sprintf("%d\n%s", strings.Count(script, "\n"), script)

	var pipes [4][2]*os.File // stdin, stdout, stderr, status: [ours, theirs] read/write as each needs
	for i := range pipes {
		rd, wr, pipeErr := os.Pipe()
		if pipeErr != nil {
			return 0, pipeErr
		}
		if i == 0 {
			pipes[i] = [2]*os.File{wr, rd}
		} else {
			pipes[i] = [2]*os.File{rd, wr}
		}
	}
	path := os.Getenv("PATH")
	if c.Bin != "" {
		path = c.Bin + string(os.PathListSeparator) + path
	}
	req, _ := json.Marshal(spawn{Argv: argv, Dir: c.Home(pod), Env: []string{
		"HOME=" + c.Home(pod), "PATH=" + path, "TMPDIR=" + filepath.Join(c.root, pod, "tmp")}})
	theirs := make([]int, 4)
	for i := range pipes {
		theirs[i] = int(pipes[i][1].Fd())
	}
	err = sendSpawn(r.sock, req, theirs)
	for i := range pipes {
		_ = pipes[i][1].Close()
	}
	if err != nil {
		for i := range pipes {
			_ = pipes[i][0].Close()
		}
		return 0, fmt.Errorf("kubetest: the pod's container is gone: %w", err)
	}
	go func() {
		_, _ = io.WriteString(pipes[0][0], script)
		_, _ = io.Copy(pipes[0][0], in)
		_ = pipes[0][0].Close()
	}()
	var copies sync.WaitGroup
	copies.Go(func() { _, _ = io.Copy(stdout, pipes[1][0]) })
	copies.Go(func() { _, _ = io.Copy(stderr, pipes[2][0]) })
	status := make(chan string, 1)
	go func() {
		raw, _ := io.ReadAll(pipes[3][0])
		status <- strings.TrimSpace(string(raw))
	}()
	select {
	case said := <-status:
		copies.Wait()
		for i := 1; i < 4; i++ {
			_ = pipes[i][0].Close()
		}
		code, err := strconv.Atoi(said)
		if err != nil {
			return 0, fmt.Errorf("kubetest: the pod's container ended the exec (%q)", said)
		}
		return code, nil
	case <-ctx.Done():
		for i := range pipes {
			_ = pipes[i][0].Close()
		}
		copies.Wait()
		return 0, ctx.Err()
	}
}

// Env is the environment a box's Secret sets: what a shell that sources it
// exports beyond what an empty shell does.
func Env(t testing.TB, secret corev1.Secret) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(file, secret.Data["env"], 0o600); err != nil {
		t.Fatal(err)
	}
	exported := func(script string) map[string]string {
		out, err := exec.Command("env", "-i", "/bin/sh", "-c", script, "sh", file).Output() //nolint:noctx // one short shell
		if err != nil {
			t.Fatalf("the Secret's env does not source: %v", err)
		}
		env := map[string]string{}
		for _, kv := range strings.Split(string(out), "\x00") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
		}
		return env
	}
	empty, sourced := exported("env -0"), exported(`. "$1" && env -0`)
	for k, v := range empty {
		if sourced[k] == v {
			delete(sourced, k)
		}
	}
	return sourced
}
