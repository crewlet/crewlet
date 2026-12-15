package kubetest

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest/kubemsg"
)

// The claim model follows Kubernetes v1.37.3, each piece reimplementing the
// source named (the words it copies are kubemsg's): the scheduler's FitError
// message (pkg/scheduler/framework/types.go) and its volume binding reasons
// (plugins/volumebinding/binder.go), preemption's
// (framework/preemption/preemption.go, plugins/defaultpreemption), the quota
// admission's refusal (apiserver's admission/plugin/resourcequota), and the
// pvc-protection controller's hold (pkg/controller/volume/pvcprotection).
const (
	// SelectedNode is the annotation the scheduler sets on a claim of a
	// WaitForFirstConsumer class when it places the claim's first pod.
	SelectedNode = "volume.kubernetes.io/selected-node"
	// PVCProtection is the finalizer the StorageObjectInUseProtection
	// admission plugin adds to every claim at its create.
	PVCProtection = "kubernetes.io/pvc-protection"
	// AffinityConflict is the volume binding filter's reason on a node a pod's
	// bound volume cannot reach, alike in every minor the operator supports
	// (1.36 and 1.37): binder.go:66 at v1.36.8 and at v1.37.3.
	AffinityConflict = "node(s) didn't match PersistentVolume's node affinity"
	// UnboundImmediate is the volume binding PreFilter's reason for a pod
	// whose claim is unbound and not of a WaitForFirstConsumer class, which a
	// class that does not exist is read as: volume_binding.go:378 at v1.36.8
	// and :372 at v1.37.3, component-helpers pv_helpers.go:104 at both.
	UnboundImmediate = "pod has unbound immediate PersistentVolumeClaims"

	notHelpful = "Preemption is not helpful for scheduling"
	noVictims  = "No preemption victims found for incoming pod"
	staleRV    = "the object has been modified; please apply your changes to the latest version and try again"
)

// ClaimQuota is a ResourceQuota over claims: the bytes one storage class's
// claims may request, and how many claims of any class there may be. Every
// claim counts, a deleting one too, until it is removed.
type ClaimQuota struct {
	// Name is the quota's name, as its refusal names it.
	Name string
	// Class is the storage class Bytes bounds.
	Class string
	// Bytes, where above zero, bounds `<Class>.storageclass.storage.k8s.io/requests.storage`.
	Bytes int64
	// Count, where above zero, bounds `persistentvolumeclaims`.
	Count int
}

// claimState is the cluster's claims, nodes and storage classes.
type claimState struct {
	nodes     []string
	full      map[string]string
	classes   map[string]*storagev1.StorageClass
	noClasses bool
	hold      bool
	unit      int64
	quota     ClaimQuota
	refused   int
	claims    map[string]*corev1.PersistentVolumeClaim
	volumeOn  map[string]string
	deletedBy map[string]metav1.Preconditions
}

func newClaimState() claimState {
	return claimState{nodes: []string{"node-1"}, full: map[string]string{},
		classes: map[string]*storagev1.StorageClass{}, claims: map[string]*corev1.PersistentVolumeClaim{},
		volumeOn: map[string]string{}, deletedBy: map[string]metav1.Preconditions{}}
}

// SetNodes sets the cluster's nodes, in the order the scheduler tries them
// (one, node-1, until set). A node left out is gone, and a volume on it with
// it: a pod mounting that volume is refused by every node that is left.
func (c *Cluster) SetNodes(names ...string) {
	c.mu.Lock()
	c.claims.nodes = slices.Clone(names)
	started := c.rescheduleLocked()
	c.mu.Unlock()
	c.kubelet(started)
}

// FillNode has the node named name refuse every new pod with reason, as a
// filter reports it ("Insufficient cpu", which preemption may resolve; any
// other reason, which it may not). Reason "" takes pods again.
func (c *Cluster) FillNode(name, reason string) {
	c.mu.Lock()
	if reason == "" {
		delete(c.claims.full, name)
	} else {
		c.claims.full[name] = reason
	}
	started := c.rescheduleLocked()
	c.mu.Unlock()
	c.kubelet(started)
}

// AddClass stores a storage class, and schedules again the pods waiting on
// one, as a class's add requeues them.
func (c *Cluster) AddClass(class storagev1.StorageClass) {
	c.mu.Lock()
	c.claims.classes[class.Name] = class.DeepCopy()
	started := c.rescheduleLocked()
	c.mu.Unlock()
	c.kubelet(started)
}

// RefuseClasses refuses every storage class read, as RBAC refuses one.
func (c *Cluster) RefuseClasses() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims.noClasses = true
}

// RoundVolumes has the provisioner bind each claim to a volume of its request
// rounded up to a whole unit of bytes, as one that allocates in fixed units
// does (a whole GiB, say); 0 binds the request exactly.
func (c *Cluster) RoundVolumes(unit int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims.unit = unit
}

// HoldProvisioning has the provisioner leave a claim the scheduler selected a
// node for unbound until it is released (hold false), its pod unplaced as the
// scheduler's binding cycle leaves it.
func (c *Cluster) HoldProvisioning(hold bool) {
	c.mu.Lock()
	c.claims.hold = hold
	var started []corev1.Pod
	if !hold {
		for _, name := range slices.Sorted(maps.Keys(c.claims.claims)) {
			pvc := c.claims.claims[name]
			if node := pvc.Annotations[SelectedNode]; node != "" && pvc.Spec.VolumeName == "" {
				c.bindLocked(pvc, node)
			}
		}
		started = c.rescheduleLocked()
	}
	c.mu.Unlock()
	c.kubelet(started)
}

// SetClaimQuota sets the cluster's claim quota; a zero [ClaimQuota] bounds
// nothing.
func (c *Cluster) SetClaimQuota(q ClaimQuota) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims.quota = q
}

// ClaimsRefused is how many claim creates the quota refused.
func (c *Cluster) ClaimsRefused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.claims.refused
}

// Claim is the claim named name, false where there is none.
func (c *Cluster) Claim(name string) (corev1.PersistentVolumeClaim, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pvc, ok := c.claims.claims[name]
	if !ok {
		return corev1.PersistentVolumeClaim{}, false
	}
	return *pvc.DeepCopy(), true
}

// Claims are the names of the claims held, sorted.
func (c *Cluster) Claims() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.claims.claims))
}

// AddClaim stores pvc as the API server stores a create, as a person or
// another controller made it, past the quota.
func (c *Cluster) AddClaim(pvc *corev1.PersistentVolumeClaim) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.storeClaimLocked(pvc.DeepCopy())
}

// SetClaim changes the claim named name, as a controller's write does.
func (c *Cluster) SetClaim(name string, change func(*corev1.PersistentVolumeClaim)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if pvc, ok := c.claims.claims[name]; ok {
		change(pvc)
		c.bumpLocked(&pvc.ObjectMeta)
	}
}

// ClaimDeletedBy is the preconditions of the last delete of the claim named
// name, false where it was never deleted.
func (c *Cluster) ClaimDeletedBy(name string) (metav1.Preconditions, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pre, ok := c.claims.deletedBy[name]
	return pre, ok
}

// VolumeNode is the node the claim named name's volume is on, "" while it is
// unbound.
func (c *Cluster) VolumeNode(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.claims.volumeOn[name]
}

// ClaimHome is the directory the claim named name's volume holds: a pod
// mounting it at the box's home has it as its [Cluster.Home]. It goes with the
// claim, as a volume of a class reclaiming by Delete does.
func (c *Cluster) ClaimHome(name string) string { return filepath.Join(c.root, "claims", name) }

// claimOf is the claim pod mounts, "" for none.
func claimOf(pod *corev1.Pod) string {
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

// homeLocked is the directory pod's box home is: the claim it mounts there,
// else its own.
func (c *Cluster) homeLocked(pod string) string {
	if p, ok := c.pods[pod]; ok {
		for _, ctr := range p.Spec.Containers {
			for _, m := range ctr.VolumeMounts {
				if m.MountPath != sandbox.DefaultHome {
					continue
				}
				for _, v := range p.Spec.Volumes {
					if v.Name == m.Name && v.PersistentVolumeClaim != nil {
						return c.ClaimHome(v.PersistentVolumeClaim.ClaimName)
					}
				}
			}
		}
	}
	return filepath.Join(c.root, pod, "home")
}

// placedLocked reports whether the kubelet may start pod: it mounts no claim,
// or the scheduler placed it.
func placedLocked(pod *corev1.Pod) bool { return claimOf(pod) == "" || pod.Spec.NodeName != "" }

// rescheduleLocked tries every unplaced pod that mounts a claim again, as the
// scheduler does when a node or volume changes, and answers those placed.
func (c *Cluster) rescheduleLocked() []corev1.Pod {
	var placed []corev1.Pod
	for _, name := range slices.Sorted(maps.Keys(c.pods)) {
		if p := c.pods[name]; c.scheduleLocked(p) {
			placed = append(placed, *p.DeepCopy())
		}
	}
	return placed
}

// scheduleLocked places pod, which mounts a claim, as the scheduler does,
// true where it placed it: a WaitForFirstConsumer claim on the first node
// taking pods, which it names on the claim before its provisioner binds it;
// a bound one only where its volume is. A pod no node takes is told why.
func (c *Cluster) scheduleLocked(pod *corev1.Pod) bool {
	name := claimOf(pod)
	if name == "" || pod.Spec.NodeName != "" || pod.DeletionTimestamp != nil ||
		pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return false
	}
	pvc, ok := c.claims.claims[name]
	switch {
	case !ok:
		return c.unschedulableLocked(pod, c.fitError(fmt.Sprintf("persistentvolumeclaim %q not found", name), nil))
	case pvc.DeletionTimestamp != nil:
		return c.unschedulableLocked(pod,
			c.fitError(fmt.Sprintf("persistentvolumeclaim %q is being deleted", name), nil))
	}
	reasons := map[string]int{}
	on, bound := c.claims.volumeOn[name]
	if !bound && c.classOfLocked(pvc) == nil {
		return c.unschedulableLocked(pod, c.fitError(UnboundImmediate, nil))
	}
	if !bound {
		if pvc.Annotations[SelectedNode] != "" {
			return false // its provisioner holds it, and the binding cycle waits
		}
		for _, node := range c.claims.nodes {
			if why := c.claims.full[node]; why != "" {
				reasons[why]++
				continue
			}
			metav1.SetMetaDataAnnotation(&pvc.ObjectMeta, SelectedNode, node)
			c.bumpLocked(&pvc.ObjectMeta)
			if c.claims.hold {
				return false
			}
			c.bindLocked(pvc, node)
			return c.placeLocked(pod, node)
		}
		return c.unschedulableLocked(pod, c.fitError("", reasons))
	}
	for _, node := range c.claims.nodes {
		switch why := c.claims.full[node]; {
		case node != on:
			reasons[AffinityConflict]++
		case why != "":
			reasons[why]++
		default:
			return c.placeLocked(pod, node)
		}
	}
	return c.unschedulableLocked(pod, c.fitError("", reasons))
}

func (c *Cluster) placeLocked(pod *corev1.Pod, node string) bool {
	pod.Spec.NodeName = node
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue,
		LastTransitionTime: metav1.NewTime(c.clockLocked())}}
	c.bumpLocked(&pod.ObjectMeta)
	return true
}

// unschedulableLocked tells pod why no node takes it, false.
func (c *Cluster) unschedulableLocked(pod *corev1.Pod, msg string) bool {
	cond := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable, Message: msg, LastTransitionTime: metav1.NewTime(c.clockLocked())}
	if len(pod.Status.Conditions) == 1 && pod.Status.Conditions[0].Message == msg {
		return false
	}
	pod.Status.Conditions = []corev1.PodCondition{cond}
	c.bumpLocked(&pod.ObjectMeta)
	return false
}

// fitError is the scheduler's message for a pod no node takes: what a
// PreFilter refused it for, else each node's filter reason counted, then
// preemption's own, a FitError of its own (preemption.go:137), which finds no
// victim on a node short of a resource and does not help on any other.
func (c *Cluster) fitError(preFilter string, reasons map[string]int) string {
	n := len(c.claims.nodes)
	preempt := map[string]int{}
	if preFilter != "" {
		preempt[notHelpful] = n
	}
	for why, count := range reasons {
		if strings.HasPrefix(why, "Insufficient ") {
			preempt[noVictims] += count
		} else {
			preempt[notHelpful] += count
		}
	}
	return kubemsg.FitError(n, preFilter, reasons, "preemption: "+kubemsg.FitError(n, "", preempt, ""))
}

// bindLocked binds pvc to a volume on node, as its provisioner and the PV
// controller do.
func (c *Cluster) bindLocked(pvc *corev1.PersistentVolumeClaim, node string) {
	c.claims.volumeOn[pvc.Name] = node
	pvc.Spec.VolumeName = "pvc-" + string(pvc.UID)
	metav1.SetMetaDataAnnotation(&pvc.ObjectMeta, "pv.kubernetes.io/bind-completed", "yes")
	metav1.SetMetaDataAnnotation(&pvc.ObjectMeta, "pv.kubernetes.io/bound-by-controller", "yes")
	if class := c.classOfLocked(pvc); class != nil {
		metav1.SetMetaDataAnnotation(&pvc.ObjectMeta, "volume.kubernetes.io/storage-provisioner", class.Provisioner)
	}
	capacity := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	if unit := c.claims.unit; unit > 0 {
		capacity = *resource.NewQuantity((capacity.Value()+unit-1)/unit*unit, resource.BinarySI)
	}
	pvc.Status = corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: pvc.Spec.AccessModes,
		Capacity: corev1.ResourceList{corev1.ResourceStorage: capacity}}
	c.bumpLocked(&pvc.ObjectMeta)
}

func (c *Cluster) classOfLocked(pvc *corev1.PersistentVolumeClaim) *storagev1.StorageClass {
	if pvc.Spec.StorageClassName == nil {
		return nil
	}
	return c.claims.classes[*pvc.Spec.StorageClassName]
}

// storeClaimLocked stamps and stores pvc as the API server does, with the
// pvc-protection finalizer its admission adds. A claim of an Immediate class
// is bound at once, on the first node.
func (c *Cluster) storeClaimLocked(pvc *corev1.PersistentVolumeClaim) {
	pvc.UID = types.UID("uid-" + pvc.Name)
	pvc.CreationTimestamp = metav1.NewTime(c.clockLocked())
	pvc.Status = corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}
	if !slices.Contains(pvc.Finalizers, PVCProtection) {
		pvc.Finalizers = append(pvc.Finalizers, PVCProtection)
	}
	c.bumpLocked(&pvc.ObjectMeta)
	c.claims.claims[pvc.Name] = pvc
	class := c.classOfLocked(pvc)
	if class != nil && class.VolumeBindingMode != nil && *class.VolumeBindingMode == storagev1.VolumeBindingImmediate &&
		!c.claims.hold && len(c.claims.nodes) > 0 {
		c.bindLocked(pvc, c.claims.nodes[0])
	}
}

// overQuotaLocked is the quota's refusal of pvc, nil where it fits: every
// bound it would pass, as the quota admission names them.
func (c *Cluster) overQuotaLocked(pvc *corev1.PersistentVolumeClaim) error {
	q := c.claims.quota
	requested, used, limited := corev1.ResourceList{}, corev1.ResourceList{}, corev1.ResourceList{}
	if q.Count > 0 && len(c.claims.claims)+1 > q.Count {
		requested[corev1.ResourcePersistentVolumeClaims] = *resource.NewQuantity(1, resource.DecimalSI)
		used[corev1.ResourcePersistentVolumeClaims] = *resource.NewQuantity(int64(len(c.claims.claims)), resource.DecimalSI)
		limited[corev1.ResourcePersistentVolumeClaims] = *resource.NewQuantity(int64(q.Count), resource.DecimalSI)
	}
	if q.Bytes > 0 && pvc.Spec.StorageClassName != nil && *pvc.Spec.StorageClassName == q.Class {
		key := corev1.ResourceName(q.Class + ".storageclass.storage.k8s.io/requests.storage")
		asks := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
		total := resource.NewQuantity(0, resource.BinarySI)
		for _, held := range c.claims.claims {
			if held.Spec.StorageClassName != nil && *held.Spec.StorageClassName == q.Class {
				total.Add(held.Spec.Resources.Requests[corev1.ResourceStorage])
			}
		}
		sum := total.DeepCopy()
		sum.Add(asks)
		if sum.Value() > q.Bytes {
			requested[key], used[key] = asks, *total
			limited[key] = *resource.NewQuantity(q.Bytes, resource.BinarySI)
		}
	}
	if len(limited) == 0 {
		return nil
	}
	return apierrors.NewForbidden(corev1.Resource("persistentvolumeclaims"), pvc.Name,
		fmt.Errorf("exceeded quota: %s, requested: %s, used: %s, limited: %s", q.Name,
			kubemsg.ResourceList(requested), kubemsg.ResourceList(used), kubemsg.ResourceList(limited)))
}

// deleteClaimLocked marks pvc deleting, and removes it where nothing holds it.
func (c *Cluster) deleteClaimLocked(pvc *corev1.PersistentVolumeClaim) {
	if pvc.DeletionTimestamp == nil {
		now := metav1.NewTime(c.clockLocked())
		pvc.DeletionTimestamp = &now
		c.bumpLocked(&pvc.ObjectMeta)
	}
	c.protectLocked()
}

// protectLocked is the pvc-protection controller's pass, then the removal of
// every deleting claim no finalizer holds: it holds a deleting claim while a
// pod the scheduler placed mounts it, whether that pod has ended or not, and
// releases it once there is none.
func (c *Cluster) protectLocked() {
	for _, name := range slices.Sorted(maps.Keys(c.claims.claims)) {
		pvc := c.claims.claims[name]
		if pvc.DeletionTimestamp == nil {
			continue
		}
		used := slices.ContainsFunc(slices.Collect(maps.Values(c.pods)), func(p *corev1.Pod) bool {
			return p.Spec.NodeName != "" && claimOf(p) == name
		})
		if !used && slices.Contains(pvc.Finalizers, PVCProtection) {
			pvc.Finalizers = slices.DeleteFunc(pvc.Finalizers, func(f string) bool { return f == PVCProtection })
			c.bumpLocked(&pvc.ObjectMeta)
		}
		if len(pvc.Finalizers) == 0 {
			c.removeClaimLocked(pvc)
		}
	}
}

// removeClaimLocked removes pvc and its volume's data with it.
func (c *Cluster) removeClaimLocked(pvc *corev1.PersistentVolumeClaim) {
	delete(c.claims.claims, pvc.Name)
	delete(c.claims.volumeOn, pvc.Name)
	if err := os.RemoveAll(c.ClaimHome(pvc.Name)); err != nil {
		c.t.Errorf("removing claim %s's volume: %v", pvc.Name, err)
	}
	c.bumpLocked(&pvc.ObjectMeta)
}

// collectLocked deletes, as the garbage collector does, every claim with
// owners of which none is held (by UID).
func (c *Cluster) collectLocked() {
	for _, name := range slices.Sorted(maps.Keys(c.claims.claims)) {
		pvc := c.claims.claims[name]
		if pvc.DeletionTimestamp != nil || len(pvc.OwnerReferences) == 0 {
			continue
		}
		if !slices.ContainsFunc(pvc.OwnerReferences, func(ref metav1.OwnerReference) bool {
			p, held := c.pods[ref.Name]
			return held && ref.Kind == "Pod" && p.UID == ref.UID
		}) {
			c.deleteClaimLocked(pvc)
		}
	}
}

var claimsResource = schema.GroupResource{Resource: "persistentvolumeclaims"}

// claimReaction answers the claim verbs, as the API server, its admission and
// the controllers after each write answer them.
func (c *Cluster) claimReaction(action k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	obj, started, err := c.claimActionLocked(action)
	c.mu.Unlock()
	c.kubelet(started)
	return true, obj, err
}

func (c *Cluster) claimActionLocked(action k8stesting.Action) (runtime.Object, []corev1.Pod, error) {
	switch action.GetVerb() {
	case "create":
		pvc, ok := action.(k8stesting.CreateAction).GetObject().(*corev1.PersistentVolumeClaim)
		if !ok {
			return nil, nil, apierrors.NewBadRequest("not a claim")
		}
		if _, held := c.claims.claims[pvc.Name]; held {
			return nil, nil, apierrors.NewAlreadyExists(claimsResource, pvc.Name)
		}
		if err := c.overQuotaLocked(pvc); err != nil {
			c.claims.refused++
			return nil, nil, err
		}
		stored := pvc.DeepCopy()
		c.storeClaimLocked(stored)
		return stored.DeepCopy(), c.rescheduleLocked(), nil
	case "get":
		name := action.(k8stesting.GetAction).GetName()
		pvc, ok := c.claims.claims[name]
		if !ok {
			return nil, nil, apierrors.NewNotFound(claimsResource, name)
		}
		return pvc.DeepCopy(), nil, nil
	case "list":
		sel := action.(k8stesting.ListAction).GetListRestrictions().Labels
		list := &corev1.PersistentVolumeClaimList{}
		for _, name := range slices.Sorted(maps.Keys(c.claims.claims)) {
			if pvc := c.claims.claims[name]; sel == nil || sel.Matches(labels.Set(pvc.Labels)) {
				list.Items = append(list.Items, *pvc.DeepCopy())
			}
		}
		return list, nil, nil
	case "update":
		obj, err := c.updateClaimLocked(action.(k8stesting.UpdateAction))
		return obj, nil, err
	case "delete":
		err := c.deleteClaimAction(action.(k8stesting.DeleteAction))
		return nil, c.rescheduleLocked(), err
	}
	return nil, nil, apierrors.NewMethodNotSupported(claimsResource, action.GetVerb())
}

// updateClaimLocked writes a claim's metadata as the API server does: refused
// on a stale resourceVersion ("" writes whatever is held), a spec change, or a
// finalizer added to a deleting claim; its status kept as stored.
func (c *Cluster) updateClaimLocked(a k8stesting.UpdateAction) (runtime.Object, error) {
	pvc, ok := a.GetObject().(*corev1.PersistentVolumeClaim)
	if !ok || a.GetSubresource() != "" {
		return nil, apierrors.NewBadRequest("the stand-in takes a claim's own updates alone")
	}
	held, ok := c.claims.claims[pvc.Name]
	switch {
	case !ok:
		return nil, apierrors.NewNotFound(claimsResource, pvc.Name)
	case pvc.ResourceVersion != "" && pvc.ResourceVersion != held.ResourceVersion:
		return nil, apierrors.NewConflict(claimsResource, pvc.Name, errors.New(staleRV))
	case !equality.Semantic.DeepEqual(pvc.Spec, held.Spec):
		return nil, apierrors.NewInvalid(schema.GroupKind{Kind: "PersistentVolumeClaim"}, pvc.Name,
			field.ErrorList{field.Forbidden(field.NewPath("spec"), "spec is immutable after creation except "+
				"resources.requests and volumeAttributesClassName for bound claims")})
	case held.DeletionTimestamp != nil && slices.ContainsFunc(pvc.Finalizers, func(f string) bool {
		return !slices.Contains(held.Finalizers, f)
	}):
		return nil, apierrors.NewForbidden(claimsResource, pvc.Name,
			errors.New("no new finalizers can be added if the object is being deleted"))
	}
	held.Labels, held.Annotations = maps.Clone(pvc.Labels), maps.Clone(pvc.Annotations)
	held.OwnerReferences = slices.Clone(pvc.OwnerReferences)
	held.Finalizers = slices.Clone(pvc.Finalizers)
	c.bumpLocked(&held.ObjectMeta)
	out := held.DeepCopy()
	c.collectLocked()
	c.protectLocked()
	return out, nil
}

// deleteClaimAction deletes as a's preconditions allow.
func (c *Cluster) deleteClaimAction(a k8stesting.DeleteAction) error {
	name := a.GetName()
	pvc, ok := c.claims.claims[name]
	if !ok {
		return apierrors.NewNotFound(claimsResource, name)
	}
	var pre metav1.Preconditions
	if p := a.GetDeleteOptions().Preconditions; p != nil {
		pre = *p.DeepCopy()
	}
	c.claims.deletedBy[name] = pre
	key := "/registry/persistentvolumeclaims/" + a.GetNamespace() + "/" + name
	switch {
	case pre.UID != nil && *pre.UID != pvc.UID:
		return apierrors.NewConflict(claimsResource, name, kubemsg.UIDMismatch(key, *pre.UID, pvc.UID))
	case pre.ResourceVersion != nil && *pre.ResourceVersion != pvc.ResourceVersion:
		return apierrors.NewConflict(claimsResource, name,
			kubemsg.VersionMismatch(key, *pre.ResourceVersion, pvc.ResourceVersion))
	}
	c.deleteClaimLocked(pvc)
	return nil
}

var classesResource = schema.GroupResource{Group: "storage.k8s.io", Resource: "storageclasses"}

func (c *Cluster) classReaction(action k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := action.(k8stesting.GetAction)
	switch {
	case !ok:
		return true, nil, apierrors.NewMethodNotSupported(classesResource, action.GetVerb())
	case c.claims.noClasses:
		return true, nil, apierrors.NewForbidden(classesResource, a.GetName(),
			errors.New("cannot get storageclasses at the cluster scope"))
	}
	class, held := c.claims.classes[a.GetName()]
	if !held {
		return true, nil, apierrors.NewNotFound(classesResource, a.GetName())
	}
	return true, class.DeepCopy(), nil
}

// kubelet starts each pod placed whose Secret is already stored, as the
// pod's kubelet does once it may mount it ([Cluster.OnSecret]).
func (c *Cluster) kubelet(placed []corev1.Pod) {
	for _, pod := range placed {
		c.mu.Lock()
		s, ok := c.secrets[pod.Name]
		owned := ok && slices.ContainsFunc(s.OwnerReferences, func(ref metav1.OwnerReference) bool {
			return ref.UID == pod.UID
		})
		var secret corev1.Secret
		if owned {
			secret = *s.DeepCopy()
		}
		on := c.OnSecret
		c.mu.Unlock()
		switch {
		case !owned:
		case on != nil:
			c.hooks.Go(func() { on(pod, secret) })
		default:
			c.Ready(pod.Name)
		}
	}
}
