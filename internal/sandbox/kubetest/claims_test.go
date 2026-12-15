package kubetest

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/crewlet/crewlet/internal/sandbox"
)

const ns = "crewlet-boxes"

// waitingClass is a class binding at its claim's first pod.
func waitingClass(name string) storagev1.StorageClass {
	mode, reclaim := storagev1.VolumeBindingWaitForFirstConsumer, corev1.PersistentVolumeReclaimDelete
	return storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "ebs.csi.aws.com",
		VolumeBindingMode: &mode, ReclaimPolicy: &reclaim}
}

// homeClaim is a claim of size of class, labelled box.
func homeClaim(name, class, size string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"box": "yes"}},
		Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class,
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse(size)}}},
	}
}

// boxPod is a pod mounting claim at the box's home.
func boxPod(name, claim string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "box", VolumeMounts: []corev1.VolumeMount{
			{Name: "home", MountPath: sandbox.DefaultHome}}}},
		Volumes: []corev1.Volume{{Name: "home", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}},
	}}
}

// start creates pod and its Secret, as the cell does, and answers the pod as
// stored then.
func start(t *testing.T, core kubernetes.Interface, cluster *Cluster, pod *corev1.Pod) corev1.Pod {
	t.Helper()
	made, err := core.CoreV1().Pods(ns).Create(t.Context(), pod, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating pod %s: %v", pod.Name, err)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pod.Name, Namespace: ns,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: made.Name, UID: made.UID}}}}
	if _, err := core.CoreV1().Secrets(ns).Create(t.Context(), secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating secret %s: %v", pod.Name, err)
	}
	p, _ := cluster.Pod(pod.Name)
	return p
}

func ready(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

func unschedulable(p corev1.Pod) string {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return c.Message
		}
	}
	return ""
}

// A CLAIM OF A WAITFORFIRSTCONSUMER CLASS BINDS WHERE ITS FIRST POD IS
// PLACED: Pending, with the pvc-protection finalizer, until a pod mounting it
// is placed on the first node taking pods, which the claim then names; its
// pod starts once placed and its Secret is stored. A provisioner that holds
// the claim leaves the pod unplaced and unstarted until it binds.
//
// Mutation: bind at the claim's create, skip a full node, drop the selected
// node, or start an unplaced pod, and this goes red.
func TestAClaimBindsWhereItsFirstPodIsPlaced(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	cluster.AddClass(waitingClass("gold"))
	cluster.SetNodes("node-1", "node-2")
	cluster.FillNode("node-1", "Insufficient cpu")
	made, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim("home-a", "gold", "10Gi"),
		metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating the claim: %v", err)
	}
	if made.Status.Phase != corev1.ClaimPending || made.Spec.VolumeName != "" ||
		!slices.Equal(made.Finalizers, []string{PVCProtection}) || made.Annotations[SelectedNode] != "" {
		t.Fatalf("the claim as created = %+v, want Pending, unbound, protected and unplaced", made)
	}
	pod := start(t, core, cluster, boxPod("box-a", "home-a"))
	pvc, _ := cluster.Claim("home-a")
	if pod.Spec.NodeName != "node-2" || pvc.Annotations[SelectedNode] != "node-2" ||
		cluster.VolumeNode("home-a") != "node-2" {
		t.Fatalf("placed on %q, claim selected %q, volume on %q; want node-2, the first node taking pods",
			pod.Spec.NodeName, pvc.Annotations[SelectedNode], cluster.VolumeNode("home-a"))
	}
	if pvc.Status.Phase != corev1.ClaimBound || pvc.Spec.VolumeName == "" || !ready(pod) {
		t.Fatalf("the claim is %s (volume %q), the pod ready %v; want it bound and the pod started",
			pvc.Status.Phase, pvc.Spec.VolumeName, ready(pod))
	}

	cluster.HoldProvisioning(true)
	if _, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim("home-b", "gold", "10Gi"),
		metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the second claim: %v", err)
	}
	held := start(t, core, cluster, boxPod("box-b", "home-b"))
	pvc, _ = cluster.Claim("home-b")
	if held.Spec.NodeName != "" || ready(held) || unschedulable(held) != "" || pvc.Annotations[SelectedNode] != "node-2" ||
		pvc.Spec.VolumeName != "" {
		t.Fatalf("with its provisioner holding: pod on %q ready %v (%q), claim selected %q volume %q; "+
			"want the claim's node selected, it unbound, and the pod waiting unplaced", held.Spec.NodeName,
			ready(held), unschedulable(held), pvc.Annotations[SelectedNode], pvc.Spec.VolumeName)
	}
	cluster.HoldProvisioning(false)
	if p, _ := cluster.Pod("box-b"); p.Spec.NodeName != "node-2" || !ready(p) {
		t.Fatalf("once provisioned the pod is on %q, ready %v; want it placed and started", p.Spec.NodeName, ready(p))
	}
}

// A POD WHOSE VOLUME NO NODE CAN REACH IS TOLD SO IN THE SCHEDULER'S OWN
// WORDS: every node naming the affinity conflict where the volume's node is
// gone, and the volume's node its own reason beside the others' conflict
// where it is full. Freed, the node takes the pod.
//
// Mutation: count the volume's node as a conflict, or misorder or misword the
// histogram, and this goes red.
func TestAPodWhoseVolumeNoNodeReachesIsToldWhy(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	cluster.AddClass(waitingClass("gold"))
	cluster.SetNodes("node-1", "node-2", "node-3")
	if _, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim("home-a", "gold", "10Gi"),
		metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the claim: %v", err)
	}
	start(t, core, cluster, boxPod("box-a", "home-a"))
	cluster.Delete("box-a")

	cluster.FillNode("node-1", "Insufficient cpu")
	pod := start(t, core, cluster, boxPod("box-b", "home-a"))
	if got, want := unschedulable(pod), "0/3 nodes are available: 1 Insufficient cpu, 2 "+AffinityConflict+
		". preemption: 0/3 nodes are available: 1 No preemption victims found for incoming pod, 2 "+
		"Preemption is not helpful for scheduling."; got != want {
		t.Fatalf("with the volume's node full the pod is told\n%q\nwant\n%q", got, want)
	}
	cluster.SetNodes("node-2", "node-3")
	pod, _ = cluster.Pod("box-b")
	if got, want := unschedulable(pod), "0/2 nodes are available: 2 "+AffinityConflict+
		". preemption: 0/2 nodes are available: 2 Preemption is not helpful for scheduling."; got != want {
		t.Fatalf("with the volume's node gone the pod is told\n%q\nwant\n%q", got, want)
	}
	cluster.SetNodes("node-1", "node-2", "node-3")
	cluster.FillNode("node-1", "")
	if pod, _ = cluster.Pod("box-b"); pod.Spec.NodeName != "node-1" || !ready(pod) {
		t.Fatalf("with the volume's node back and free the pod is on %q, ready %v", pod.Spec.NodeName, ready(pod))
	}
}

// A POD WHOSE CLAIM'S CLASS IS GONE IS REFUSED AT PREFILTER, in the
// scheduler's words: the claim is read as one of an Immediate class, unbound,
// and no node is counted. With its class back, its first pod binds it.
//
// Mutation: place the pod, or word the refusal as a node's, and this goes red.
func TestAPodWhoseClaimsClassIsGoneIsRefusedAtPreFilter(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	cluster.SetNodes("node-1", "node-2")
	if _, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim("home-a", "gone", "10Gi"),
		metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the claim: %v", err)
	}
	pod := start(t, core, cluster, boxPod("box-a", "home-a"))
	if got, want := unschedulable(pod), "0/2 nodes are available: "+UnboundImmediate+
		". preemption: 0/2 nodes are available: 2 Preemption is not helpful for scheduling."; got != want {
		t.Fatalf("with its claim's class gone the pod is told\n%q\nwant\n%q", got, want)
	}
	cluster.AddClass(waitingClass("gone"))
	if pod, _ = cluster.Pod("box-a"); pod.Spec.NodeName != "node-1" || !ready(pod) {
		t.Fatalf("with the class back the pod is on %q, ready %v", pod.Spec.NodeName, ready(pod))
	}
}

// A CLAIM QUOTA REFUSES A CLAIM PAST ITS CLASS'S BYTES in the quota
// admission's words, counts a deleting claim until it is removed, and leaves
// another class's claim alone.
//
// Mutation: count another class, stop counting a deleting claim, or misword
// the refusal, and this goes red.
func TestAClaimQuotaRefusesAClaimPastItsClassesBytes(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	claims := cluster.API().Core.CoreV1().PersistentVolumeClaims(ns)
	cluster.SetClaimQuota(ClaimQuota{Name: "crewlet-box-homes", Class: "gold", Bytes: 25 << 30})
	for _, name := range []string{"home-a", "home-b"} {
		if _, err := claims.Create(t.Context(), homeClaim(name, "gold", "10Gi"), metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}
	if _, err := claims.Create(t.Context(), homeClaim("data", "silver", "100Gi"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("another class's claim was refused: %v", err)
	}
	_, err := claims.Create(t.Context(), homeClaim("home-c", "gold", "10Gi"), metav1.CreateOptions{})
	want := `persistentvolumeclaims "home-c" is forbidden: exceeded quota: crewlet-box-homes, requested: ` +
		`gold.storageclass.storage.k8s.io/requests.storage=10Gi, used: gold.storageclass.storage.k8s.io/` +
		`requests.storage=20Gi, limited: gold.storageclass.storage.k8s.io/requests.storage=25Gi`
	if !apierrors.IsForbidden(err) || err.Error() != want || cluster.ClaimsRefused() != 1 {
		t.Fatalf("the third claim's create = %v (refused %d), want\n%s", err, cluster.ClaimsRefused(), want)
	}
	cluster.SetClaim("home-a", func(pvc *corev1.PersistentVolumeClaim) {
		pvc.Finalizers = append(pvc.Finalizers, "example.com/hold")
	})
	if err := claims.Delete(t.Context(), "home-a", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting home-a: %v", err)
	}
	if _, err := claims.Create(t.Context(), homeClaim("home-c", "gold", "10Gi"), metav1.CreateOptions{}); err == nil {
		t.Fatal("a deleting claim's bytes were freed before it was removed")
	}
	cluster.SetClaim("home-a", func(pvc *corev1.PersistentVolumeClaim) { pvc.Finalizers = nil })
	if err := claims.Delete(t.Context(), "home-a", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting home-a again: %v", err)
	}
	if _, err := claims.Create(t.Context(), homeClaim("home-c", "gold", "10Gi"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the claim was refused once room was made: %v", err)
	}
}

// A CLAIM WRITE ON A STALE VERSION CONFLICTS: an update from a copy read
// before another write, and a delete whose resourceVersion precondition is
// stale, both answer 409 and change nothing; a spec change is refused.
//
// Mutation: ignore the update's version or the delete's precondition, or take
// a spec change, and this goes red.
func TestAClaimWriteOnAStaleVersionConflicts(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	claims := cluster.API().Core.CoreV1().PersistentVolumeClaims(ns)
	read, err := claims.Create(t.Context(), homeClaim("home-a", "gold", "10Gi"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating the claim: %v", err)
	}
	first := read.DeepCopy()
	first.Labels["kept"] = "waiting"
	newer, err := claims.Update(t.Context(), first, metav1.UpdateOptions{})
	if err != nil || newer.Labels["kept"] != "waiting" {
		t.Fatalf("the first update = %+v, %v", newer, err)
	}
	stale := read.DeepCopy()
	stale.Labels["kept"] = "taken"
	if _, err := claims.Update(t.Context(), stale, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("an update from a stale copy = %v, want a conflict", err)
	}
	rv := read.ResourceVersion
	err = claims.Delete(t.Context(), "home-a", metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{ResourceVersion: &rv}})
	if said := `Operation cannot be fulfilled on persistentvolumeclaims "home-a": StorageError: invalid object, ` +
		`Code: 4, Key: /registry/persistentvolumeclaims/` + ns + `/home-a, ResourceVersion: 0, AdditionalErrorMsg: ` +
		`Precondition failed: ResourceVersion in precondition: ` + rv + `, ResourceVersion in object meta: ` +
		newer.ResourceVersion; !apierrors.IsConflict(err) || err.Error() != said {
		t.Fatalf("a delete on a stale version = %v, want the API server's conflict %q", err, said)
	}
	if pvc, ok := cluster.Claim("home-a"); !ok || pvc.DeletionTimestamp != nil || pvc.Labels["kept"] != "waiting" {
		t.Fatalf("after the refused writes the claim is %+v (%v), want it as the first update left it", pvc, ok)
	}
	grown := newer.DeepCopy()
	grown.Spec.VolumeName = "elsewhere"
	if _, err := claims.Update(t.Context(), grown, metav1.UpdateOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("a spec change = %v, want it refused as invalid", err)
	}
	rv = newer.ResourceVersion
	if err := claims.Delete(t.Context(), "home-a", metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{ResourceVersion: &rv}}); err != nil {
		t.Fatalf("a delete on the current version: %v", err)
	}
	if pre, ok := cluster.ClaimDeletedBy("home-a"); !ok || pre.ResourceVersion == nil || *pre.ResourceVersion != rv {
		t.Errorf("the delete was recorded with %+v (%v), want version %s", pre, ok, rv)
	}
	if _, ok := cluster.Claim("home-a"); ok {
		t.Error("an unmounted claim outlived its delete")
	}
}

// PVC-PROTECTION HOLDS A DELETED CLAIM WHILE A PLACED POD MOUNTS IT, ended
// or not: a new pod mounting it is told it is being deleted, and once the pod
// is gone the claim and its volume's data go.
//
// Mutation: release the claim while its pod is held, or keep its data, and
// this goes red.
func TestPVCProtectionHoldsADeletedClaimWhileAPlacedPodMountsIt(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	cluster.AddClass(waitingClass("gold"))
	if _, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim("home-a", "gold", "10Gi"),
		metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the claim: %v", err)
	}
	start(t, core, cluster, boxPod("box-a", "home-a"))
	if home := cluster.Home("box-a"); home != cluster.ClaimHome("home-a") {
		t.Fatalf("the pod's home is %s, want its claim's %s", home, cluster.ClaimHome("home-a"))
	}
	if err := os.MkdirAll(cluster.ClaimHome("home-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	cluster.End("box-a", corev1.PodSucceeded, "Completed")
	if err := core.CoreV1().PersistentVolumeClaims(ns).Delete(t.Context(), "home-a", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the claim: %v", err)
	}
	pvc, ok := cluster.Claim("home-a")
	if !ok || pvc.DeletionTimestamp == nil || !slices.Contains(pvc.Finalizers, PVCProtection) {
		t.Fatalf("the claim of an ended pod still held = %+v (%v), want it deleting and protected", pvc, ok)
	}
	waiting := start(t, core, cluster, boxPod("box-b", "home-a"))
	if got, want := unschedulable(waiting), `0/1 nodes are available: persistentvolumeclaim "home-a" is being `+
		`deleted. preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling.`; got != want {
		t.Fatalf("a pod mounting a deleting claim is told\n%q\nwant\n%q", got, want)
	}
	cluster.Delete("box-a")
	if _, ok := cluster.Claim("home-a"); ok {
		t.Fatal("the claim outlived the last placed pod mounting it")
	}
	if _, err := os.Stat(cluster.ClaimHome("home-a")); !os.IsNotExist(err) {
		t.Errorf("the deleted claim's data stayed: %v", err)
	}
}

// THE COLLECTOR DELETES A CLAIM WITH THE POD THAT OWNS IT, and one naming an
// owner that is gone; a claim whose owners were emptied outlives its pod with
// its data, which a new pod mounting it finds.
//
// Mutation: skip the collection, or collect an ownerless claim, and this goes
// red.
func TestTheCollectorDeletesAClaimWithThePodThatOwnsIt(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	claims := core.CoreV1().PersistentVolumeClaims(ns)
	cluster.AddClass(waitingClass("gold"))
	own := func(claim string, pod corev1.Pod) {
		t.Helper()
		pvc, _ := claims.Get(t.Context(), claim, metav1.GetOptions{})
		pvc.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}}
		if _, err := claims.Update(t.Context(), pvc, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("owning %s: %v", claim, err)
		}
	}
	for _, name := range []string{"home-a", "home-b"} {
		if _, err := claims.Create(t.Context(), homeClaim(name, "gold", "10Gi"), metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
	}
	a := start(t, core, cluster, boxPod("box-a", "home-a"))
	own("home-a", a)
	b := start(t, core, cluster, boxPod("box-b", "home-b"))
	own("home-b", b)
	kept, _ := claims.Get(t.Context(), "home-b", metav1.GetOptions{})
	kept.OwnerReferences = nil
	if _, err := claims.Update(t.Context(), kept, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("emptying home-b's owners: %v", err)
	}
	if err := os.MkdirAll(cluster.Home("box-b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cluster.Home("box-b"), "notes"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster.Delete("box-a")
	cluster.Delete("box-b")
	if _, ok := cluster.Claim("home-a"); ok {
		t.Error("the claim outlived the pod that owned it")
	}
	if _, ok := cluster.Claim("home-b"); !ok {
		t.Fatal("a claim with no owner went with the pod that mounted it")
	}
	start(t, core, cluster, boxPod("box-c", "home-b"))
	if got, err := os.ReadFile(filepath.Join(cluster.Home("box-c"), "notes")); err != nil || string(got) != "kept" {
		t.Fatalf("the new pod found %q (%v) in the kept home, want what its last pod left", got, err)
	}
	own("home-b", corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "box-gone", UID: "uid-box-gone"}})
	if _, ok := cluster.Claim("home-b"); !ok {
		t.Fatal("a claim was removed while a placed pod mounts it")
	}
	if pvc, _ := cluster.Claim("home-b"); pvc.DeletionTimestamp == nil {
		t.Fatal("a claim naming only a gone owner was not collected")
	}
}

// A STORAGE CLASS READ IS ANSWERED, or refused as RBAC refuses one.
//
// Mutation: answer a class read past the refusal, and this goes red.
func TestAStorageClassReadIsRefusedWhereRBACRefusesIt(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	classes := cluster.API().Core.StorageV1().StorageClasses()
	cluster.AddClass(waitingClass("gold"))
	got, err := classes.Get(t.Context(), "gold", metav1.GetOptions{})
	if err != nil || got.VolumeBindingMode == nil ||
		*got.VolumeBindingMode != storagev1.VolumeBindingWaitForFirstConsumer {
		t.Fatalf("reading the class = %+v, %v", got, err)
	}
	if _, err := classes.Get(t.Context(), "silver", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("reading a class not held = %v, want not found", err)
	}
	cluster.RefuseClasses()
	if _, err := classes.Get(t.Context(), "gold", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("reading a class RBAC refuses = %v, want forbidden", err)
	}
}

// A PROVISIONER THAT ALLOCATES IN WHOLE UNITS BINDS A VOLUME OF THE REQUEST
// ROUNDED UP to the next unit, so a claim's capacity once bound may pass its
// request, and the request is never changed.
//
// Mutation: bind the request exactly while a unit is set, round down, or round
// a request already whole, and this goes red.
func TestARoundingProvisionerBindsTheRequestRoundedUpToAWholeUnit(t *testing.T) {
	t.Parallel()
	cluster := New(t)
	core := cluster.API().Core
	cluster.AddClass(waitingClass("gold"))
	cluster.RoundVolumes(1 << 30)
	for name, size := range map[string]string{"home-a": "1500Mi", "home-b": "2Gi"} {
		if _, err := core.CoreV1().PersistentVolumeClaims(ns).Create(t.Context(), homeClaim(name, "gold", size),
			metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating %s: %v", name, err)
		}
		start(t, core, cluster, boxPod("box-"+name, name))
	}
	for name, want := range map[string]string{"home-a": "2Gi", "home-b": "2Gi"} {
		pvc, _ := cluster.Claim(name)
		got := pvc.Status.Capacity[corev1.ResourceStorage]
		if pvc.Status.Phase != corev1.ClaimBound || got.Cmp(resource.MustParse(want)) != 0 {
			t.Errorf("%s bound %s at %s, want Bound at %s", name, pvc.Status.Phase, got.String(), want)
		}
	}
	pvc, _ := cluster.Claim("home-a")
	if asked := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; asked.Cmp(resource.MustParse("1500Mi")) != 0 {
		t.Errorf("the request became %s, want 1500Mi kept", asked.String())
	}
}
