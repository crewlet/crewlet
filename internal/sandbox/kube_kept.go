package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox/homecache"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A KUBERNETES BOX'S HOME KEPT ON A CLAIM (ADR-0204; docs/concepts/code-sandbox.md,
// "A kubernetes box's home kept on a claim"). A conversation's run box mounts a
// PersistentVolumeClaim at its home, and the claim is the kept box: its pod
// goes at the keep, and any node's next turn takes the claim into a new pod.
// The claim is also its own record, so every node reads the same one, with no
// node named on the turn's end. Every write of a claim after its create holds
// the resourceVersion it read, and every delete too, so a take and a sweep
// racing for one claim cannot both win.

// The labels and annotations of a home claim, and its pod's: the claim it
// mounts and, where the box took a kept home, the turn that left it
// ([KubeBoxes.noteTook]). Both name the epoch of the seat's lease the launch
// that has the home ran under ([homeTaker]).
const (
	kubeAnnotateClaim     = "crewlet.ai/box-claim"
	kubeAnnotateTook      = "crewlet.ai/box-took"
	kubeAnnotateEpoch     = "crewlet.ai/box-seat-epoch"
	kubeLabelFleet        = "crewlet.ai/box-fleet"
	kubeLabelKept         = "crewlet.ai/kept"
	kubeLabelKeptBox      = "crewlet.ai/kept-box"
	kubeAnnotateRecord    = "crewlet.ai/kept-record"
	kubeAnnotateSetup     = "crewlet.ai/kept-setup"
	kubeAnnotateActivated = "crewlet.ai/kept-activated"
	// kubeSelectedNode is the scheduler's annotation on a claim of a
	// WaitForFirstConsumer class naming the node its first pod was placed on.
	kubeSelectedNode = "volume.kubernetes.io/selected-node"
)

// A home claim's state, its kubeLabelKept: mounted by its box's pod, waiting
// for a next turn, or taken by one.
const (
	kubeKeptRunning = "running"
	kubeKeptWaiting = "waiting"
	kubeKeptTaken   = "taken"
)

// kubeAffinityConflict is the scheduler's reason on a node a pod's bound
// volume cannot reach (volumebinding/binder.go's ErrReasonNodeConflict, l.66 at
// v1.36.8 and v1.37.3, the minors crewlet-operator supports): every node saying
// it means the volume's node is gone. One wording, since both minors say it
// alike; a message in any other words waits out the take, never ends it.
const kubeAffinityConflict = "node(s) didn't match PersistentVolume's node affinity"

// kubeClaimTakeWait bounds how long a kept home's new pod may take to run from
// the scheduler's first word on it: the attach/detach controller waits 6
// minutes before it force-detaches a volume still attached to its last node,
// and each CSI sidecar call it waits on times out at 61 s (the EBS CSI driver's
// docs/faq.md), so 6 minutes and two calls, rounded up. Vendor-cited, not
// measured on a cloud.
const kubeClaimTakeWait = 8 * time.Minute

// kubeClaimProvisionWait bounds how long a new home claim may stay unbound
// once the scheduler selected its node: three of the provisioner sidecar's
// 61 s CSI calls (the EBS CSI driver's docs/faq.md). Vendor-cited, not
// measured on a cloud.
const kubeClaimProvisionWait = 3 * time.Minute

// kubeHomeLook is how often a start whose new claim the scheduler has not yet
// placed reads it, so the provisioning wait starts within this of the
// selection: a twelfth of the wait.
const kubeHomeLook = 15 * time.Second

// kubeClaimOrphanAge is how long the sweep sees a claim unchanged with no owner
// and no waiting record before deleting it: 21 minutes, THE LONGEST A LIVE LAUNCH
// LEAVES ONE SO, added up here so that a wait changed moves it, and one pass of
// the sweep more. A keep leaves one so for less (its thirteen calls, its count
// and its note). On the duty node's clock, so a new duty node starts it over:
// later, which errs toward keeping.
const kubeClaimOrphanAge = kubeClaimTakeWait + // a take's write, landed at once and asked again to its bound
	kubeCallBudget + // the read of whose the claim is, then
	kubeCallBudget + // the record's note that the home was taken
	kubeClaimTakeWait + // the wait for a pod to own the claim ([KubeBoxes.asking])
	kubeCountBudget + // that start's undo: its pod counted,
	kubeUndoWait + // the claim looked at for that pod's hold on it,
	kubeCallBudget + // and the pod deleted
	kubeCallBudget + // the give-back ([KubeHomes.GiveBack]): the record's note, then
	kubeUndoWait + // the claim's write
	KubeMeterInterval

// kubeKeepScanTimeout bounds a scan of a home: the largest turn-end home measured
// (4.08 GB, a cold Go build) at 25 MB/s is under three minutes, so five leaves a
// slower volume room. A home it runs out for is not kept, nor continued in where
// a take scans it, whose turn starts in a new box told so. MEASURED on two cores
// with 40 values: 200 MiB takes GNU's tools a second and busybox's five,
// and 10,000 small files each under one, as with 12 private keys. Longer where a
// value's longest run of letters and digits ([redact.Core]) is there, to be read
// by every pattern: for 10,000 names with one in each batch and 12 keys, 10 s and
// 20 to 30; for 20 MiB of a file holding one that is an ordinary word, busybox's
// 29. And busybox's take 58 s for 200 MiB with a NUL at every other byte (UTF-16).
const kubeKeepScanTimeout = 5 * time.Minute

// kubeHomeWaits are a kept home's waits: a take's ([kubeClaimTakeWait]), a
// new claim's provisioning ([kubeClaimProvisionWait]) and its look before
// that starts ([kubeHomeLook]), the sweep's ([kubeClaimOrphanAge]), and the one
// between a teardown's writes of a taken home ([kubeTookRetry]).
type kubeHomeWaits struct {
	take, provision, look, orphan, took time.Duration
}

var kubeHomeWaitsOf = kubeHomeWaits{take: kubeClaimTakeWait, provision: kubeClaimProvisionWait,
	look: kubeHomeLook, orphan: kubeClaimOrphanAge, took: kubeTookRetry}

// errHomeUnprovisioned is a new home claim no provisioner bound within
// [kubeClaimProvisionWait]: the box starts again on its pod's own home.
var errHomeUnprovisioned = errors.New("sandbox: the box's home claim was not provisioned in time")

// claimUnreachable is a kept home no new pod could mount within
// [kubeClaimTakeWait], or at once where no node reaches its volume: the box is
// gone for its next turn ([executorkeep.BoxClaimUnreachable]).
type claimUnreachable struct{ err error }

func (e claimUnreachable) Error() string              { return e.err.Error() }
func (e claimUnreachable) Unwrap() []error            { return []error{e.err, ErrBoxGone} }
func (e claimUnreachable) Loss() executorkeep.BoxLoss { return executorkeep.BoxClaimUnreachable }

// homeTakenMeanwhile is a take's error where the kept home's record names
// another turn by the time its pod would own the claim: it went on with it.
type homeTakenMeanwhile struct{ err error }

func (e homeTakenMeanwhile) Error() string              { return e.err.Error() }
func (e homeTakenMeanwhile) Unwrap() []error            { return []error{e.err, ErrBoxGone} }
func (e homeTakenMeanwhile) Loss() executorkeep.BoxLoss { return executorkeep.BoxTaken }

// KubeHomes is the [Kubernetes] cell keeping a conversation's box home on a
// claim of its storage class, for the conversation's next turn on any node:
// [KubeBoxes] with what keeps a box ([boxKeeper]) and the claims as their own
// records ([SelfRecording]).
type KubeHomes struct {
	*KubeBoxes

	// orphans is each claim the sweep saw with no owner and no waiting
	// record: its version then, and when this node first saw it so
	// ([KubeHomes.sweepClaims]).
	sweepMu sync.Mutex
	orphans map[types.UID]orphanSeen
}

type orphanSeen struct {
	version string
	since   time.Time
}

// NewKubeHomes is boxes keeping homes on claims of its storage class.
func NewKubeHomes(boxes *KubeBoxes) (*KubeHomes, error) {
	if boxes == nil || boxes.opts.StorageClass == "" {
		return nil, errors.New("sandbox: a kubernetes cell keeps homes only on a storage class")
	}
	return &KubeHomes{KubeBoxes: boxes, orphans: map[types.UID]orphanSeen{}}, nil
}

// Meter is [KubeBoxes.Meter], whose answer it hands on, then one read of the
// fleet's home claims, at the API server's time, that the box home meter counts
// ([KubeBoxes.meterHomes]) and the sweep of the claims a node left with no
// owner and no waiting record reads ([KubeHomes.sweepClaims]).
func (h *KubeHomes) Meter(ctx context.Context, roster NodeRoster) (*coord.BoxPods, error) {
	together, boxes := h.KubeBoxes.Meter(ctx, roster)
	counting, cancel := context.WithTimeout(ctx, kubeCountBudget)
	defer cancel()
	var list *corev1.PersistentVolumeClaimList
	at, err := h.api.dated(counting, func(ctx context.Context) error {
		var err error
		list, err = h.claims().List(ctx, metav1.ListOptions{LabelSelector: h.homeSelector()})
		return err
	})
	if err != nil {
		return together, errors.Join(boxes, kubeRefusal(ctx, "list the kept homes' claims to count and sweep them", err))
	}
	counted := h.meterHomes(counting, list.Items, at)
	h.sweepClaims(ctx, list.Items)
	return together, errors.Join(boxes, counted)
}

// sweepClaims deletes each of the fleet's claims seen unchanged for
// [kubeClaimOrphanAge], on this node's clock, with no owner and no waiting
// record: its box's node died between the claim's writes. One whose taker started no
// job in it waits again instead. A claim written
// since it was seen so starts over, and the delete holds the version seen. One
// a turn took before its node died is written taken first, for a sibling turn
// ([kubeClaims.noteLoss]); one with no record names no turn to tell.
func (h *KubeHomes) sweepClaims(ctx context.Context, claims []corev1.PersistentVolumeClaim) {
	now := time.Now()
	h.sweepMu.Lock()
	defer h.sweepMu.Unlock()
	seen := map[types.UID]orphanSeen{}
	for i := range claims {
		c := &claims[i]
		r, ok := claimRecord(c)
		if c.DeletionTimestamp != nil || len(c.OwnerReferences) > 0 || ok && r.waiting() {
			continue
		}
		was, known := h.orphans[c.UID]
		if !known || was.version != c.ResourceVersion {
			seen[c.UID] = orphanSeen{version: c.ResourceVersion, since: now}
			continue
		}
		if now.Sub(was.since) < h.homeWaits.orphan {
			seen[c.UID] = was
			continue
		}
		if ok && r.unstarted() {
			// ITS TAKER'S LAUNCH DIED BEFORE A POD OWNED IT: the next turn's again.
			back := r
			back.TakenBy = ""
			err := (&kubeClaims{boxes: h.KubeBoxes}).Return(ctx, r, back)
			if err != nil && !errors.Is(err, errNotTaken) {
				seen[c.UID] = was
				log.WarnContext(ctx, "kubernetes_home_orphan_kept", "claim", c.Name, "error", err.Error())
			}
			continue
		}
		if ok && r.TakenBy != "" {
			(&kubeClaims{boxes: h.KubeBoxes}).noteLoss(ctx, r.Turn, executorkeep.BoxTaken, true)
		}
		switch err := h.deleteClaim(ctx, c.Name, c.ResourceVersion); {
		case err == nil:
			log.InfoContext(ctx, "kubernetes_home_orphan_deleted", "claim", c.Name, "detail", "it had no box "+
				"and no record for "+kubeClaimOrphanAge.String())
		case !apierrors.IsNotFound(err) && !apierrors.IsConflict(err):
			seen[c.UID] = was
			log.WarnContext(ctx, "kubernetes_home_orphan_kept", "claim", c.Name, "error", err.Error())
		}
	}
	h.orphans = seen
}

var (
	_ homeKeeper    = (*KubeHomes)(nil)
	_ SelfRecording = (*KubeHomes)(nil)
	_ takenEnder    = (*KubeHomes)(nil)
	_ homeProvider  = (*KubeHomes)(nil)
)

// kubeHome is the claim a box's start mounts at its home: a new one, made
// under setupKey, or a kept one taken.
type kubeHome struct {
	setupKey string
	taken    *corev1.PersistentVolumeClaim
	// ownBy is when a taken claim's pod owns it, or the take gives up
	// ([KubeBoxes.asking]).
	ownBy time.Time
}

func (h *kubeHome) taking() bool { return h != nil && h.taken != nil }

// claims is the boxes namespace's claims.
func (k *KubeBoxes) claims() claimClient {
	return k.api.Core.CoreV1().PersistentVolumeClaims(k.opts.Namespace)
}

// claimClient is the namespace's claims as client-go reaches them.
type claimClient interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.PersistentVolumeClaim, error)
	List(ctx context.Context, opts metav1.ListOptions) (*corev1.PersistentVolumeClaimList, error)
	Create(ctx context.Context, pvc *corev1.PersistentVolumeClaim, opts metav1.CreateOptions) (
		*corev1.PersistentVolumeClaim, error)
	Update(ctx context.Context, pvc *corev1.PersistentVolumeClaim, opts metav1.UpdateOptions) (
		*corev1.PersistentVolumeClaim, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
}

// fleet is the label value naming the fleet whose nodes share the claims: its
// prefix of [KubeBoxesOptions.Owner], hashed.
func (k *KubeBoxes) fleet() string {
	prefix, _, _ := strings.Cut(k.opts.Owner, "/")
	sum := sha256.Sum256([]byte(prefix))
	return hex.EncodeToString(sum[:16])
}

// homeSelector selects the fleet's home claims.
func (k *KubeBoxes) homeSelector() string {
	return kubeLabelManagedBy + "=crewlet," + kubeLabelComponent + "=home," + kubeLabelFleet + "=" + k.fleet()
}

// CreateProvisioned is [KubeBoxes.Create] for a run's box: one serving a
// conversation mounts a new claim at its home, made under the setup key steps
// make ([KubeHomes.SetupKey]), where its storage class keeps homes. It caches
// none of steps.
func (h *KubeHomes) CreateProvisioned(ctx context.Context, spec Spec, steps []SetupStep) (Sandbox, int, error) {
	if spec.Check != "" || spec.Conversation == "" || !h.classFits(ctx) {
		box, err := h.Create(ctx, spec)
		return box, 0, err
	}
	key, _, err := h.SetupKey(ctx, spec, steps)
	if err != nil {
		box, cerr := h.Create(ctx, spec)
		return box, 0, cerr
	}
	box, err := h.create(ctx, spec, &kubeHome{setupKey: key})
	return box, 0, err
}

// classFits reports whether the storage class keeps a home as a kept box
// needs: bound at its claim's first pod, so the volume is made where the box
// runs, and deleted with its claim, so a released home frees its volume. A
// class the engine may not read is taken on trust, said once.
func (k *KubeBoxes) classFits(ctx context.Context) bool {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	class, err := k.api.Core.StorageV1().StorageClasses().Get(bounded, k.opts.StorageClass, metav1.GetOptions{})
	why := ""
	switch {
	case apierrors.IsForbidden(err):
		why = "unread"
	case err != nil:
		why = "unreachable: " + err.Error()
	case class.VolumeBindingMode == nil || *class.VolumeBindingMode != storagev1.VolumeBindingWaitForFirstConsumer:
		why = "binds before its claim's first pod (volumeBindingMode is not WaitForFirstConsumer)"
	case class.ReclaimPolicy == nil || *class.ReclaimPolicy != corev1.PersistentVolumeReclaimDelete:
		why = "keeps a released claim's volume (reclaimPolicy is not Delete)"
	}
	k.mu.Lock()
	said := k.classChecked && k.classSaid == why
	k.classChecked, k.classSaid = true, why
	k.mu.Unlock()
	switch {
	case why == "":
		return true
	case why == "unread":
		if !said {
			log.WarnContext(ctx, "kubernetes_home_class_unread", "storage_class", k.opts.StorageClass,
				"detail", "the engine may not read storage classes, so it keeps homes on the class unchecked; "+
					"grant it get on storageclasses to have it checked")
		}
		return true
	case !said:
		log.ErrorContext(ctx, "kubernetes_home_class_unfit", "storage_class", k.opts.StorageClass, "detail",
			"no home is kept: the class "+why+"; fix providers.sandbox.kubernetes.storage_class")
	}
	return false
}

// homeClaim is the claim a box named name for spec mounts at its home, nil for
// its pod's own: home's taken claim, or a new one. A new claim the quota
// refuses makes room by evicting the fleet's home kept longest ago, once; one
// still refused, or refused otherwise, leaves the box on its pod's own home.
func (k *KubeBoxes) homeClaim(ctx context.Context, name string, spec Spec,
	home *kubeHome) *corev1.PersistentVolumeClaim {
	switch {
	case home == nil:
		return nil
	case home.taken != nil:
		return home.taken
	}
	class := k.opts.StorageClass
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "home-" + name, Labels: map[string]string{
			kubeLabelManagedBy: "crewlet", kubeLabelComponent: "home", kubeLabelFleet: k.fleet(),
			kubeLabelKept: kubeKeptRunning, kubeLabelKeptBox: name,
		}, Annotations: map[string]string{kubeAnnotateSetup: home.setupKey,
			kubeAnnotateActivated: strconv.FormatInt(configplane.ActivationStamp(k.opts.Activated), 10)}},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &class,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: *resource.NewQuantity(k.opts.HomeBytes, resource.BinarySI)}},
		},
	}
	made, err := k.createClaim(ctx, claim)
	if err != nil && kubeQuotaExceeded(err) && k.evictOldest(ctx) {
		made, err = k.createClaim(ctx, claim)
	}
	if err != nil {
		log.WarnContext(ctx, "kubernetes_box_home_unclaimed", "sandbox_id", name, "turn_id", spec.TurnID,
			"error", err.Error(), "detail", "the box starts on its pod's own home, and its conversation's next "+
				"turn starts in a new box")
		return nil
	}
	return made
}

func (k *KubeBoxes) createClaim(ctx context.Context, claim *corev1.PersistentVolumeClaim) (
	*corev1.PersistentVolumeClaim, error) {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	return k.claims().Create(bounded, claim, metav1.CreateOptions{})
}

// ownClaim gives claim to pod, its sole owner, so the collector deletes it
// with a box that ends unkept. The owner does not block the pod's deletion: a
// keep disowns the claim before its pod goes.
// A taken claim goes to pod only while its record still names taker's turn, and
// never from a launch of that turn made under a newer lease ([homeTaker]).
func (k *KubeBoxes) ownClaim(ctx context.Context, home *kubeHome, claim *corev1.PersistentVolumeClaim,
	pod *corev1.Pod, taker homeTaker) error {
	read, again := claimOwner(claim), false
	was, _ := claimRecord(claim)
	var updated *corev1.PersistentVolumeClaim
	err := home.ask(ctx, func() (err error) {
		updated, err = k.rewriteClaim(ctx, claim.Name, func(c *corev1.PersistentVolumeClaim) error {
			if taker.turn != "" {
				r, ok := claimRecord(c)
				if r.newer() {
					return errClaimMoved // A LATER BUILD'S, never written as this one's
				}
				// GIVEN BACK MEANWHILE by an earlier launch of this turn, whose taker's
				// name was this one's too: taken again, by this write.
				if ok && r.waiting() && r.Turn == was.Turn {
					r.TakenBy, again = taker.turn, true // STILL SO ONCE ITS LANDED WRITE IS READ AGAIN
					if recordErr := setClaimRecord(c, r); recordErr != nil {
						return recordErr
					}
				}
				if !ok || r.TakenBy != taker.turn || !taker.mayOwn(c, read, pod.UID) {
					return errClaimMoved
				}
			}
			if taker.epoch > 0 {
				metav1.SetMetaDataAnnotation(&c.ObjectMeta, kubeAnnotateEpoch, strconv.FormatInt(taker.epoch, 10))
			}
			c.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}}
			c.Labels[kubeLabelKeptBox] = pod.Name
			return nil
		})
		return err
	})
	switch {
	case taker.turn != "" && apierrors.IsNotFound(err):
		return claimUnreachable{fmt.Errorf("sandbox: the kept home's claim %s was deleted meanwhile", claim.Name)}
	case taker.turn != "" && errors.Is(err, errClaimMoved):
		return homeTakenMeanwhile{fmt.Errorf("sandbox: the kept home's claim %s was taken meanwhile", claim.Name)}
	case errors.Is(err, errClaimMoved):
		return Because(WhyProviderUnavailable, fmt.Errorf("sandbox: the box's home claim %s was deleted as it "+
			"started", claim.Name))
	case err != nil:
		return kubeRefusal(ctx, "give the box's home claim to its pod", err)
	}
	if again {
		(&kubeClaims{boxes: k}).noteLoss(ctx, was.Turn, executorkeep.BoxTaken, true)
	}
	*claim = *updated
	return nil
}

// homeTaker is the launch taking a kept home: its turn, "" for a new home's, and
// the epoch of the lease it runs under, 0 for none. BY THE LEASE, not by who
// came last: the kept record lets its turn take it a second time, and a node's
// fence knows its own leases alone, so nothing else would order two launches of
// one turn, which a seat that moved while the first readied the home makes.
type homeTaker struct {
	turn  string
	epoch int64
}

// mayOwn reports whether t's pod may own c: the newer lease's launch has it,
// and where the leases do not part them the pod that owned it when the take
// read it, or none, gives way.
func (t homeTaker) mayOwn(c *corev1.PersistentVolumeClaim, read, pod types.UID) bool {
	if held := epochOf(c); t.epoch > 0 && held > 0 && held != t.epoch {
		return t.epoch > held
	}
	owner := claimOwner(c)
	return owner == "" || owner == read || owner == pod
}

// epochOf is the lease epoch a claim or a pod names, 0 for none.
func epochOf(o metav1.Object) int64 {
	epoch, err := strconv.ParseInt(o.GetAnnotations()[kubeAnnotateEpoch], 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

// claimOwner is the UID of the pod that owns c, "" for none.
func claimOwner(c *corev1.PersistentVolumeClaim) types.UID {
	for _, o := range c.OwnerReferences {
		return o.UID
	}
	return ""
}

// endOthersOn ends every pod but the one named mine that mounts claim, and
// waits until all are gone, once mine owns it: an earlier launch of the turn
// may still work in the home from the node its seat left, and a volume one
// cluster node holds is mounted by every pod there. A pod of a newer lease,
// which comes to own the claim, is never ended: the home is that launch's. ONLY
// THE TAKER'S OWN TURN'S LEASES are told apart: any other turn's pod is one
// whose keep let the home go, whatever lease it names, since a seat that lost
// its coordination store counts its leases from one again. One still there past
// the take's wait ([kubeClaimTakeWait]), which bounds the whole, leaves the
// home unreachable.
func (k *KubeBoxes) endOthersOn(ctx context.Context, home *kubeHome, claim, mine string, taker homeTaker) error {
	bounded, stop := context.WithTimeout(ctx, k.homeWaits.take)
	defer stop()
	var pods *corev1.PodList
	if err := home.ask(bounded, func() (err error) {
		one, cancel := context.WithTimeout(bounded, kubeCallBudget)
		defer cancel()
		pods, err = k.pods().List(one, metav1.ListOptions{LabelSelector: kubeLabelManagedBy + "=crewlet," +
			kubeLabelComponent + "=box," + kubeLabelFor + "=run"})
		return err
	}); err != nil {
		return kubeRefusal(ctx, "list the pods on the kept home", err)
	}
	var others []*corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Name == mine || p.Annotations[kubeAnnotateClaim] != claim || podStopped(p) {
			continue
		}
		if p.Annotations[kubeAnnotateTurn] == taker.turn && taker.epoch > 0 && epochOf(p) > taker.epoch {
			return homeTakenMeanwhile{fmt.Errorf("sandbox: the kept home's claim %s is taken by box %s, "+
				"launched under a newer lease of the seat", claim, p.Name)}
		}
		others = append(others, p)
	}
	for _, p := range others {
		log.InfoContext(ctx, "kubernetes_home_earlier_box_ended", "turn_id", taker.turn, "claim", claim,
			"sandbox_id", mine, "epoch", taker.epoch, "earlier_sandbox_id", p.Name, "earlier_epoch", epochOf(p),
			"earlier_turn_id", p.Annotations[kubeAnnotateTurn], "detail", "one box works in a kept home at a time; "+
				"the launch waits until the earlier one's pod is gone")
		if err := home.ask(bounded, func() error { return k.Kill(bounded, p.Name) }); err != nil {
			return err
		}
	}
	for _, p := range others {
		if err := k.awaitGone(bounded, p); err != nil {
			return err
		}
	}
	return nil
}

// awaitGone watches pod until it is gone or ended, so nothing of it runs any
// more, within ctx, the take's wait. An API server away is asked again, and one
// still away as the wait ends has not said that the pod did not end.
func (k *KubeBoxes) awaitGone(ctx context.Context, pod *corev1.Pod) error {
	away := 0
	for {
		read, done := context.WithTimeout(ctx, kubeCallBudget)
		p, err := k.pods().Get(read, pod.Name, metav1.GetOptions{})
		done()
		unread := err != nil
		if err == nil && p.UID == pod.UID && !podStopped(p) {
			_, err = k.watchPod(ctx, p.Name, p.ResourceVersion, podStopped)
			if err == nil || apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
				away = 0
				continue // THE WATCH CLOSED, or its version is too old: read again
			}
		}
		switch {
		case err == nil || apierrors.IsNotFound(err):
			return nil
		case cancelledBy(ctx):
			return ctx.Err()
		case ctx.Err() != nil && unread:
			return kubeRefusal(ctx, "read the kept home's last pod", err)
		case ctx.Err() != nil:
			return claimUnreachable{fmt.Errorf("sandbox: the kept home's last pod %s did not end within %s",
				pod.Name, k.homeWaits.take)}
		case !kubeAway(err):
			return kubeRefusal(ctx, "watch the kept home's last pod", err)
		}
		away++
		kubeBackOff(ctx, away) // CTX'S END is the next read's to say
	}
}

// errClaimMoved is a claim no longer as its writer read it: deleting, or
// written by another turn.
var errClaimMoved = errors.New("sandbox: the claim changed under its writer")

// rewriteClaim writes change over the claim named name as read now, and again
// on a conflict, as client-go's [retry.DefaultRetry] does (five tries 10 ms
// apart): the scheduler and the volume controllers write a claim too. change
// judges each read afresh; a deleting claim is [errClaimMoved].
func (k *KubeBoxes) rewriteClaim(ctx context.Context, name string,
	change func(*corev1.PersistentVolumeClaim) error) (*corev1.PersistentVolumeClaim, error) {
	var out *corev1.PersistentVolumeClaim
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
		fresh, err := k.claims().Get(bounded, name, metav1.GetOptions{})
		cancel()
		switch {
		case err != nil:
			return err
		case fresh.DeletionTimestamp != nil:
			return errClaimMoved
		}
		if fresh.Labels == nil {
			fresh.Labels = map[string]string{}
		}
		if changeErr := change(fresh); changeErr != nil {
			return changeErr
		}
		out, err = k.updateClaim(ctx, fresh)
		return err
	})
	return out, err
}

func (k *KubeBoxes) updateClaim(ctx context.Context, claim *corev1.PersistentVolumeClaim) (
	*corev1.PersistentVolumeClaim, error) {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	return k.claims().Update(bounded, claim, metav1.UpdateOptions{})
}

// deleteClaim deletes claim name at version, as its caller read it: refused (a
// conflict) where it was written since.
func (k *KubeBoxes) deleteClaim(ctx context.Context, name, version string) error {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	return k.claims().Delete(bounded, name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{ResourceVersion: &version}})
}

// deleteClaimIf deletes claim name where judge holds of it as read now, at the
// version read, and judges it again as read afresh where a write came between
// ([retry.DefaultRetry], as [KubeBoxes.rewriteClaim]). A claim gone, deleting
// or judged otherwise is left, with no error. deleted is this call's own delete.
func (k *KubeBoxes) deleteClaimIf(ctx context.Context, name string,
	judge func(*corev1.PersistentVolumeClaim) bool) (deleted bool, err error) {

	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
		fresh, readErr := k.claims().Get(bounded, name, metav1.GetOptions{})
		cancel()
		switch {
		case readErr != nil:
			return readErr
		case fresh.DeletionTimestamp != nil || !judge(fresh):
			return nil
		}
		deleteErr := k.deleteClaim(ctx, name, fresh.ResourceVersion)
		deleted = deleteErr == nil
		return deleteErr
	})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return deleted, err
}

// unclaim undoes claim for the start of box that failed: a taken home its pod
// owns goes back to no owner, for its take's caller to give back
// ([KubeHomes.GiveBack]), one another launch's pod owns by now stays that pod's;
// a new one is deleted. pod is the start's, "" for none made, which owns
// nothing. False is a taken home the pod may still own, which must not go yet:
// the collector would delete the home with it.
func (k *KubeBoxes) unclaim(ctx context.Context, home *kubeHome, claim *corev1.PersistentVolumeClaim, box string,
	pod types.UID) bool {

	switch {
	case claim == nil || home.taking() && pod == "":
		return true
	case !home.taking():
		// NAMED FOR THIS BOX AND NEVER KEPT, so nobody else holds it: a write
		// since (the scheduler's selected-node) is read again, not judged.
		if _, err := k.deleteClaimIf(ctx, claim.Name,
			func(*corev1.PersistentVolumeClaim) bool { return true }); err != nil {
			log.WarnContext(ctx, "kubernetes_box_home_not_undone", "claim", claim.Name, "sandbox_id", box,
				"error", err.Error())
		}
		return true
	}
	updated, err := k.disown(ctx, claim.Name, box)
	switch {
	case err == nil:
		// AS NOW WRITTEN, for a start again on it, with a wait of its own.
		home.taken, home.ownBy = updated, time.Now().Add(k.homeWaits.take)
	case !apierrors.IsNotFound(err) && !errors.Is(err, errClaimMoved):
		log.WarnContext(ctx, "kubernetes_box_home_not_undone", "claim", claim.Name, "sandbox_id", box,
			"error", err.Error(), "detail", "the pod stays, since the home would go with it; whatever ends the "+
				"pod later ends the home")
		return false
	}
	return true
}

// triedHomeRests is how long a home tried as often as a kept box is ([maxKeptCuts]) is safe
// from a full claim quota after a launch last gave it back or went on beside it. AN HOUR:
// that launch's new box asks for its home within the 15 minutes a turn waits for boxes
// ([heldBound]), so past it none is being made beside this one. Kept for good, homes that a
// fault common to all left behind would fill the quota, and every other conversation's work
// would go with its pod.
const triedHomeRests = time.Hour

// evictedHome is the one of records, as read at now, that goes for a new home's room, nil
// for none: the waiting home kept longest ago, and only where there is none, of those tried
// as often as a kept box is, the one whose last try is longest ago, once it has rested.
func evictedHome(records []KeptBox, now time.Time) *KeptBox {
	var oldest, tried *KeptBox
	for i := range records {
		switch r := &records[i]; {
		case !r.waiting(): // BEING TAKEN, or its box runs
		case r.Cut < maxKeptCuts:
			if oldest == nil || r.KeptAt.Before(oldest.KeptAt) {
				oldest = r
			}
		case now.Sub(r.TriedAt) > triedHomeRests && (tried == nil || r.TriedAt.Before(tried.TriedAt)):
			tried = r
		}
	}
	if oldest == nil {
		return tried
	}
	return oldest
}

// evictOldest deletes the waiting home [evictedHome] names, as read, and reports whether it
// did: judged on the API server's clock, which every node reads alike ([kubeClaims.Keep]).
// One a write reached first makes no room, so the list is judged again, once.
func (k *KubeBoxes) evictOldest(ctx context.Context) bool {
	claims := &kubeClaims{boxes: k}
	for range 2 {
		var records []KeptBox
		now, err := k.api.dated(ctx, func(ctx context.Context) (err error) {
			records, err = claims.List(ctx)
			return err
		})
		if err != nil {
			log.WarnContext(ctx, "kubernetes_home_eviction_unread", "error", err.Error())
			return false
		}
		oldest := evictedHome(records, now)
		if oldest == nil {
			return false
		}
		oldest.Gone = executorkeep.BoxEvicted
		deleted, err := claims.forget(ctx, *oldest)
		if err != nil {
			log.WarnContext(ctx, "kubernetes_home_not_evicted", "claim", oldest.claim, "error", err.Error())
			return false
		}
		if deleted {
			log.InfoContext(ctx, "kubernetes_home_evicted", "claim", oldest.claim, "turn_id", oldest.Turn, "kept_at",
				oldest.KeptAt, "failed_launches", oldest.Cut, "detail", "the claim quota had no room for a new box's home")
			return true
		}
	}
	return false
}

// kubeHomeWait is a start's wait on its pod's home claim ([kubeClaimTakeWait],
// [kubeClaimProvisionWait]), judged on this node's clock from when it first
// saw what it waits on.
type kubeHomeWait struct {
	boxes  *KubeBoxes
	claim  string
	taking bool
	since  time.Time
}

// extra is what the wait adds to the start budget.
func (w *kubeHomeWait) extra() time.Duration {
	if w.taking {
		return w.boxes.homeWaits.take
	}
	return w.boxes.homeWaits.provision
}

// judge is why the start ends now, nil to wait on: a taken home's pod no node
// reaches, or one not running past the take's wait from the scheduler's first
// word on it; a new claim its provisioner left unbound past its wait.
func (w *kubeHomeWait) judge(ctx context.Context, pod *corev1.Pod) error {
	if w.taking {
		said, scheduled := podScheduling(pod)
		switch {
		case !scheduled:
			return nil
		case kubeVolumeUnreachable(said):
			return claimUnreachable{fmt.Errorf("sandbox: no node reaches the kept home's volume: %s", kubeSaid(said))}
		case w.since.IsZero():
			w.since = time.Now()
		case time.Since(w.since) >= w.extra():
			return claimUnreachable{fmt.Errorf("sandbox: no pod mounting the kept home ran within %s (%s)",
				w.extra(), podWaitSaid(pod))}
		}
		return nil
	}
	if said, _ := podScheduling(pod); kubeClaimUnbindable(said) {
		// REFUSED FOR THE CLAIM ITSELF, never a size the cluster has no room
		// for: within the provisioning wait, then the pod's own home.
		switch {
		case w.since.IsZero():
			w.since = time.Now()
		case time.Since(w.since) >= w.extra():
			return fmt.Errorf("%w: the scheduler said for %s: %s", errHomeUnprovisioned, w.extra(), kubeSaid(said))
		}
		return nil
	}
	if pod.Spec.NodeName != "" || podUnscheduled(pod) {
		return nil // PLACED, or the start budget's to judge
	}
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	claim, err := w.boxes.claims().Get(bounded, w.claim, metav1.GetOptions{})
	cancel()
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("sandbox: the box's home claim %s was deleted as its pod started: %w", w.claim, err)
	case err != nil:
		//nolint:nilerr // An unread claim is read again at the next look; the start budget bounds it.
		return nil
	case claim.Annotations[kubeSelectedNode] == "" || claim.Spec.VolumeName != "":
		w.since = time.Time{}
	case w.since.IsZero():
		w.since = time.Now()
	case time.Since(w.since) >= w.extra():
		return fmt.Errorf("%w: unbound %s after its node was selected", errHomeUnprovisioned, w.extra())
	}
	return nil
}

// next is when the wait looks again: at its bound once it started, every
// [kubeHomeLook] while a new claim is not yet selected, and otherwise at the
// pod's next change alone (zero).
func (w *kubeHomeWait) next() time.Time {
	switch {
	case w == nil:
		return time.Time{}
	case !w.since.IsZero():
		return w.since.Add(w.extra())
	case !w.taking:
		return time.Now().Add(w.boxes.homeWaits.look)
	}
	return time.Time{}
}

// said is what the wait judges of pod ([kubeHomeWait.judge]): the scheduler's
// word on it and its node; "" without a wait.
func (w *kubeHomeWait) said(pod *corev1.Pod) string {
	if w == nil {
		return ""
	}
	word, scheduled := podScheduling(pod)
	return fmt.Sprintf("%t %s %s", scheduled, pod.Spec.NodeName, word)
}

// podScheduling is the scheduler's word on pod, and whether it has said one:
// "" where it placed it.
func podScheduling(pod *corev1.Pod) (string, bool) {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled {
			if c.Status == corev1.ConditionTrue {
				return "", true
			}
			return c.Message, true
		}
	}
	return "", pod.Spec.NodeName != ""
}

// The scheduler's reasons for a pod whose claim no volume can be bound to: its
// PreFilter's for a claim not of a WaitForFirstConsumer class, which a class
// gone is read as (component-helpers storage/volume/pv_helpers.go:104,
// volume_binding.go:378 at v1.36.8 and :372 at v1.37.3), and its filter's on a
// node no volume binds on (binder.go:64 at both).
const (
	kubeUnboundImmediate = "pod has unbound immediate PersistentVolumeClaims"
	kubeBindConflict     = "node(s) didn't find available persistent volumes to bind"
)

// kubeClaimUnbindable reports a scheduler's refusal of a pod for its claim
// itself: its PreFilter's [kubeUnboundImmediate], or [kubeBindConflict] on
// every node it counts. A node short of a resource is one the pod may yet
// land on, so such a refusal is not one.
func kubeClaimUnbindable(said string) bool {
	rest, ok := kubeFitReasons(said)
	if !ok {
		return false
	}
	if rest == kubeUnboundImmediate {
		return true
	}
	return kubeEveryNodeSays(rest, kubeBindConflict)
}

// kubeFitReasons is the reasons of a scheduler's FitError message ("0/N nodes
// are available: <reasons>. preemption: ...", framework/types.go's
// FitError.Error at v1.36.8 and v1.37.3), false for another message.
func kubeFitReasons(said string) (string, bool) {
	_, rest, ok := strings.Cut(said, " nodes are available: ")
	if !ok {
		return "", false
	}
	rest, _, _ = strings.Cut(rest, " preemption: ")
	return strings.TrimSuffix(strings.TrimSpace(rest), "."), true
}

// kubeEveryNodeSays reports whether every "<count> <reason>" of reasons is why.
func kubeEveryNodeSays(reasons, why string) bool {
	for _, reason := range strings.Split(reasons, ", ") {
		if _, said, ok := strings.Cut(reason, " "); !ok || said != why {
			return false
		}
	}
	return reasons != ""
}

// kubeSaid is the scheduler's message s for a log or an error: printable ASCII
// with its spaces, clipped at 256 bytes, which holds a FitError of two reasons
// and preemption's own (about 200).
func kubeSaid(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
	if len(s) > 256 {
		s = s[:256]
	}
	return s
}

// kubeVolumeUnreachable reports a scheduler's refusal in which no node can
// reach a pod's volume: every node it counts names [kubeAffinityConflict], or
// its claim is gone or going ([kubeFitReasons]). A node refused for its
// capacity is one the pod may yet land on, so such a refusal is waited out.
func kubeVolumeUnreachable(said string) bool {
	rest, ok := kubeFitReasons(said)
	if !ok {
		return false
	}
	if strings.HasPrefix(rest, "persistentvolumeclaim ") {
		return strings.HasSuffix(rest, " not found") || strings.HasSuffix(rest, " is being deleted")
	}
	return kubeEveryNodeSays(rest, kubeAffinityConflict)
}

// SetupKey is the key of the setup a box made for spec with steps holds, as
// [Local.SetupKey] keys a container box's: the home cache's key of the steps
// that need no credential over the cell's image, pinned by digest, and how many
// of steps it covers.
func (h *KubeHomes) SetupKey(_ context.Context, spec Spec, steps []SetupStep) (string, int, error) {
	env := buildEnv(spec.Env, steps)
	cached := cachedSteps(steps)
	prefix := homecache.CachedPrefix(cached, withheld(spec.Env, env), spec.Secrets)
	key := homecache.KeyOf(homecache.Input{Runtime: string(Kubernetes), ImageID: h.opts.Image, Env: env,
		Steps: cached}, prefix)
	return string(key), prefix, nil
}

// KeptRecords is the fleet's home claims as kept-box records.
func (h *KubeHomes) KeptRecords() KeptBoxes { return &kubeClaims{boxes: h.KubeBoxes} }

// TakeRecords is [KubeHomes.KeptRecords] for a launch taking a home: List and
// Take each ask an API server that is away again, for as long as a take's own
// calls do ([kubeClaimTakeWait]).
func (h *KubeHomes) TakeRecords() KeptBoxes {
	return &kubeClaims{boxes: h.KubeBoxes, again: h.homeWaits.take}
}

// Activated is the activation instant of the revision this cell serves.
func (h *KubeHomes) Activated() time.Time { return h.opts.Activated }

// KeepBox keeps box id's home for its conversation's next turn: its job ended,
// every file of its home holding one of secrets removed by the scan
// ([kubeKeepScan]), its claim given back to no owner, then its pod deleted,
// counted to its end as any box's. An error keeps nothing the caller may rely
// on: it reclaims the box, and the claim goes with its pod.
func (h *KubeHomes) KeepBox(ctx context.Context, id string, secrets []string) (KeptFacts, error) {
	pod, err := h.reach(ctx, id)
	if err != nil {
		return KeptFacts{}, err
	}
	name := pod.Annotations[kubeAnnotateClaim]
	if name == "" {
		return KeptFacts{}, fmt.Errorf("sandbox: box %s runs on its pod's own home, so nothing of it is kept", id)
	}
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	claim, err := h.claims().Get(bounded, name, metav1.GetOptions{})
	cancel()
	if err != nil {
		return KeptFacts{}, kubeRefusal(ctx, "read the box's home claim", err)
	}
	removed, bytes, err := scanHome(ctx, h.boxOf(pod), secrets)
	if err != nil {
		return KeptFacts{}, fmt.Errorf("sandbox: scanning box %s's home to keep it: %w", id, err)
	}
	if _, err := h.rewriteClaim(ctx, name, func(c *corev1.PersistentVolumeClaim) error {
		if owner := claimOwner(c); owner != "" && owner != pod.UID {
			return errClaimMoved // ANOTHER LAUNCH'S NOW
		}
		c.OwnerReferences = nil
		return nil
	}); err != nil {
		return KeptFacts{}, fmt.Errorf("sandbox: keeping box %s's home claim from its pod: %w", id, err)
	}
	if err := h.Kill(ctx, id); err != nil {
		log.WarnContext(ctx, "kubernetes_box_not_removed", "sandbox_id", id, "error", err.Error(),
			"detail", "its home is kept; the pod ends at its deadline")
	}
	return KeptFacts{SetupKey: claim.Annotations[kubeAnnotateSetup], ImageID: h.opts.Image, Bytes: bytes,
		Removed: removed}, nil
}

// scanHome removes every file of box's home holding one of secrets ([kubeKeepScan]),
// answering each it removed and the bytes the home holds.
func scanHome(ctx context.Context, box Sandbox, secrets []string) ([]string, int64, error) {
	script, values := kubeKeepScan(secrets)
	res, err := box.Exec(ctx, script, ExecOptions{Cwd: DefaultHome, TimeoutSec: kubeKeepScanTimeout.Seconds(),
		Stdin: strings.NewReader(values)})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, withoutValues(strings.TrimSpace(res.Stderr), secrets))
	}
	if err != nil {
		return nil, 0, err
	}
	return kubeScanSaid(res.Stdout)
}

// ScrubHome implements [homeKeeper]: the keep's scan, in the pod the take made.
func (h *KubeHomes) ScrubHome(ctx context.Context, box Sandbox, secrets []string) ([]string, error) {
	removed, _, err := scanHome(ctx, box, secrets)
	return removed, err
}

// KeepsHomeOnly marks a kept home's take as keeping the home alone
// ([homeKeeper]): the old pod's /tmp and /var/lib/crewlet went with it.
func (h *KubeHomes) KeepsHomeOnly() {}

// TakeBox takes kept's home into a new box for spec: a new pod mounting its
// claim, which the caller already took ([kubeClaims.Take]). A home no pod
// reaches, or whose claim went since the take, is [claimUnreachable]: the
// storage failed the take, where [boxGone] is a home let go before it.
func (h *KubeHomes) TakeBox(ctx context.Context, kept KeptBox, spec Spec) (Sandbox, executorkeep.BoxOutcome, error) {
	home := &kubeHome{taken: &corev1.PersistentVolumeClaim{}, ownBy: time.Now().Add(h.homeWaits.take)}
	asking, stop := h.asking(ctx, home)
	defer stop()
	err := home.ask(asking, func() (err error) {
		bounded, cancel := context.WithTimeout(asking, kubeCallBudget)
		defer cancel()
		home.taken, err = h.claims().Get(bounded, kept.claim, metav1.GetOptions{})
		return err
	})
	switch {
	case apierrors.IsNotFound(err) || err == nil && home.taken.DeletionTimestamp != nil:
		return nil, "", claimUnreachable{fmt.Errorf("sandbox: kept home %s's claim is gone", kept.Box)}
	case err != nil:
		return nil, "", kubeRefusal(asking, "read the kept home's claim", err)
	}
	box, err := h.create(ctx, spec, home)
	if err != nil {
		return nil, "", err
	}
	return box, executorkeep.BoxInPlace, nil
}

// kubeClaims is the fleet's home claims as [KeptBoxes]: a claim's record is
// its annotation, written at its keep.
type kubeClaims struct {
	boxes *KubeBoxes
	// again is how long List and Take ask an API server that is away, 0 for once
	// ([KubeHomes.TakeRecords]).
	again time.Duration
}

// asking bounds a List's or a Take's calls where they are made again.
func (s *kubeClaims) asking(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.again == 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, s.again)
}

// ask makes one call of them, again while the API server is away.
func (s *kubeClaims) ask(ctx context.Context, call func() error) error {
	if s.again == 0 {
		return call()
	}
	return kubeAgain(ctx, call)
}

// List is every claim of the fleet holding a record, as read: a claim whose
// box still runs on it holds none.
func (s *kubeClaims) List(ctx context.Context) ([]KeptBox, error) {
	ctx, stop := s.asking(ctx)
	defer stop()
	var list *corev1.PersistentVolumeClaimList
	if err := s.ask(ctx, func() (err error) {
		bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
		defer cancel()
		list, err = s.boxes.claims().List(bounded, metav1.ListOptions{LabelSelector: s.boxes.homeSelector()})
		return err
	}); err != nil {
		return nil, kubeRefusal(ctx, "list the kept homes' claims", err)
	}
	var out []KeptBox
	for _, c := range list.Items {
		if r, ok := claimRecord(&c); ok {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b KeptBox) int { return strings.Compare(a.Box, b.Box) })
	return out, nil
}

// claimRecord is c's record, false where it holds none or is deleting.
func claimRecord(c *corev1.PersistentVolumeClaim) (KeptBox, bool) {
	raw := c.Annotations[kubeAnnotateRecord]
	if raw == "" || c.DeletionTimestamp != nil {
		return KeptBox{}, false
	}
	var r KeptBox
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return KeptBox{}, false
	}
	r.claim = c.Name
	if len(c.OwnerReferences) > 0 {
		r.pod = c.OwnerReferences[0].Name
	}
	// UNREADABLE IS THE OLDEST: a claim no revision dated yields to any key.
	if stamp, err := strconv.ParseInt(c.Annotations[kubeAnnotateActivated], 10, 64); err == nil {
		r.activated = stamp
	} else {
		r.activated = math.MinInt64
	}
	return r, true
}

// setClaimRecord writes r as c's record, and c's state by it. A waiting home
// names no lease: its next turn's take names its own.
func setClaimRecord(c *corev1.PersistentVolumeClaim, r KeptBox) error {
	r.Version = keptRecordVersion
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	c.Labels[kubeLabelKept] = kubeKeptTaken
	if r.TakenBy == "" {
		c.Labels[kubeLabelKept] = kubeKeptWaiting
		delete(c.Annotations, kubeAnnotateEpoch)
	}
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, kubeAnnotateRecord, string(raw))
	return nil
}

// claimOf is the fleet's claim of box, as read now.
func (s *kubeClaims) claimOf(ctx context.Context, box string) (*corev1.PersistentVolumeClaim, error) {
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	list, err := s.boxes.claims().List(bounded, metav1.ListOptions{
		LabelSelector: s.boxes.homeSelector() + "," + kubeLabelKeptBox + "=" + box})
	if err != nil {
		return nil, kubeRefusal(ctx, "read the kept home's claim", err)
	}
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

// Keep writes box's record onto its claim, kept at the API server's time as
// it read the claim, which every node's eviction orders alike; the keeping
// node's own clock would order two nodes' keeps by their skew. A record of a
// box gone is its claim's deletion, as the record was read, its reason kept
// where the claim's end leaves it ([coord.KeptHomes]). A taken home's keep
// writes the turn that left it taken again before it writes over that turn's
// record, whose only trace it is where the take could not write it.
func (s *kubeClaims) Keep(ctx context.Context, box KeptBox) error {
	if box.Gone != "" {
		return s.Forget(ctx, box)
	}
	var claim *corev1.PersistentVolumeClaim
	at, err := s.boxes.api.dated(ctx, func(ctx context.Context) error {
		var readErr error
		claim, readErr = s.claimOf(ctx, box.Box)
		return readErr
	})
	switch {
	case err != nil:
		return err
	case claim == nil:
		return fmt.Errorf("sandbox: box %s has no home claim to keep it on", box.Box)
	}
	if r, ok := claimRecord(claim); ok && r.TakenBy != "" && r.Turn != box.Turn {
		s.noteLoss(ctx, r.Turn, executorkeep.BoxTaken, true)
	}
	box.KeptAt = at
	_, err = s.boxes.rewriteClaim(ctx, claim.Name, func(c *corev1.PersistentVolumeClaim) error {
		if c.Labels[kubeLabelKeptBox] != box.Box {
			return errClaimMoved
		}
		return setClaimRecord(c, box)
	})
	if err != nil {
		return fmt.Errorf("sandbox: writing kept box %s's record on its claim: %w", box.Box, err)
	}
	if box.TakenBy == "" {
		s.noteKept(ctx, box.Turn)
	}
	return nil
}

// Take records by as the turn that took kept, where its claim's record names its
// turn, no other taker and the set kept names: one write, as read, so of two takes
// one wins, and the home the turn left is then taken, for a sibling turn that comes
// later ([kubeClaims.noteLoss]). Found by its record, not its box's label, which a
// winner's pod rewrites. A claim gone went for the reason its record says; one
// another turn took is taken, and that record is not read: the winner may not
// have written it yet.
func (s *kubeClaims) Take(ctx context.Context, kept KeptBox, by, handed string) (executorkeep.BoxLoss, error) {
	box, turn := kept.Box, kept.Turn
	ctx, stop := s.asking(ctx)
	defer stop()
	records, err := s.List(ctx)
	if err != nil {
		return "", err
	}
	idx := slices.IndexFunc(records, func(r KeptBox) bool { return r.Box == box && r.Turn == turn })
	if idx < 0 {
		return s.wentAs(ctx, turn)
	}
	name := records[idx].claim
	// won is the claim saying this take already, its answer lost: by the text it sealed,
	// which no other launch of the turn wrote. lost is another's.
	var won, lost bool
	judge := func(c *corev1.PersistentVolumeClaim) KeptBox {
		r, ok := claimRecord(c)
		won = ok && r.Turn == turn && r.TakenBy == by && r.Handed == handed && r.Cut == kept.Cut+1 && r.Gone == ""
		lost = !won && (!ok || r.Turn != turn || !r.WaitsFor(by) || r.newer() || r.Handed != kept.Handed || r.Cut != kept.Cut)
		return r
	}
	err = s.ask(ctx, func() error {
		_, writeErr := s.boxes.rewriteClaim(ctx, name, func(c *corev1.PersistentVolumeClaim) error {
			r := judge(c)
			if won || lost {
				return errClaimMoved
			}
			r.TakenBy, r.Handed, r.Cut = by, handed, r.Cut+1
			return setClaimRecord(c, r)
		})
		return writeErr
	})
	if err != nil && !won && !lost {
		// GONE, OR ITS ANSWER LOST: a write that failed may have landed, so the
		// claim says whose it is.
		read, cancel := context.WithTimeout(context.WithoutCancel(ctx), kubeCallBudget)
		defer cancel()
		c, readErr := s.boxes.claims().Get(read, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(readErr) || readErr == nil && c.DeletionTimestamp != nil:
			return s.wentAs(read, turn)
		case readErr == nil:
			judge(c)
		}
	}
	switch {
	case lost:
		return executorkeep.BoxTaken, nil
	case err != nil && !won:
		return "", kubeRefusal(ctx, "take the kept home on its claim", err)
	}
	s.noteLoss(ctx, turn, executorkeep.BoxTaken, true)
	return "", nil
}

// Change implements [KeptBoxes] on the claim, found as [kubeClaims.Take]
// finds it: the winner's pod has the label by now.
func (s *kubeClaims) Change(ctx context.Context, read KeptBox, change func(*KeptBox)) error {
	ctx, stop := s.asking(ctx)
	defer stop()
	records, err := s.List(ctx)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(records, func(r KeptBox) bool { return r.Box == read.Box })
	if idx < 0 {
		return fmt.Errorf("%w: box %s", errNotTaken, read.Box)
	}
	landed := false
	err = s.ask(ctx, func() error {
		_, writeErr := s.boxes.rewriteClaim(ctx, records[idx].claim, func(c *corev1.PersistentVolumeClaim) error {
			r, ok := claimRecord(c)
			if !ok {
				return fmt.Errorf("%w: box %s", errNotTaken, read.Box)
			}
			var changeErr error
			if r, landed, changeErr = r.changedFrom(read, change); landed {
				return errClaimMoved
			} else if changeErr != nil {
				return changeErr
			}
			return setClaimRecord(c, r)
		})
		return writeErr
	})
	if landed {
		return nil
	}
	if err != nil && !errors.Is(err, errNotTaken) && !errors.Is(err, errLaterBuild) {
		return kubeRefusal(ctx, "rewrite the taken home's record on its claim", err)
	}
	return err
}

// wentAs is why the home turn left went, once its claim is gone: not kept where
// nothing recorded it.
func (s *kubeClaims) wentAs(ctx context.Context, turn string) (executorkeep.BoxLoss, error) {
	kept, _, err := s.boxes.uses.KeptHome(ctx, turn)
	if err != nil {
		return "", fmt.Errorf("sandbox: reading why the kept home went: %w", err)
	}
	return cmp.Or(executorkeep.BoxLoss(kept.Loss), executorkeep.BoxUnkept), nil
}

// Forget deletes box's claim where its record is still box's (its turn and its
// taker), at the version read and judged again on each write between: a claim a take
// wrote since stays, as does a waiting one dated since ([KeptBox.TriedAt]) and one the
// pod of another launch of the same taker owns by now. Every node's watch forgets
// alike, so one delete of a record as read wins.
//
// WHY IT WENT IS WRITTEN FIRST ([kubeClaims.noteLoss]): box's reason, else a home
// released with its session, not kept. The taker's own drop writes it (or taken, where
// it has none and its box's end did not, [KeptBox.noted]) before it looks for the claim,
// which may be gone already; any other only where the claim is still box's, and gives it
// back to taken, or to waiting, where a write won in between.
func (s *kubeClaims) Forget(ctx context.Context, box KeptBox) error {
	_, err := s.forget(ctx, box)
	return err
}

// forget is [kubeClaims.Forget], reporting whether this call deleted the claim.
func (s *kubeClaims) forget(ctx context.Context, box KeptBox) (deleted bool, err error) {
	if box.TakenBy != "" && !box.noted {
		s.noteEnd(ctx, box.Turn, cmp.Or(box.Gone, executorkeep.BoxTaken))
	}
	name := box.claim
	if name == "" {
		claim, readErr := s.claimOf(ctx, box.Box)
		if readErr != nil || claim == nil {
			return false, readErr
		}
		name = claim.Name
	}
	noted := box.TakenBy != ""
	deleted, err = s.boxes.deleteClaimIf(ctx, name, func(c *corev1.PersistentVolumeClaim) bool {
		r, ok := claimRecord(c)
		another := box.TakenBy != "" && len(c.OwnerReferences) > 0 && c.OwnerReferences[0].Name != box.runs()
		dated := box.TakenBy == "" && !r.TriedAt.Equal(box.TriedAt)
		switch held := ok && r.Turn == box.Turn && r.TakenBy == box.TakenBy && !another && !dated; {
		case held && !noted:
			s.noteLoss(ctx, box.Turn, cmp.Or(box.Gone, executorkeep.BoxUnkept), false)
			noted = true
			return true
		case !held && noted && box.TakenBy == "":
			s.noteLoss(ctx, box.Turn, executorkeep.BoxTaken, true)
			if ok && r.waiting() { // DATED SINCE, OR TAKEN AND GIVEN BACK: gone by nobody's hand yet
				s.noteBack(ctx, box.Turn)
			}
			return false
		default:
			return held
		}
	})
	if err != nil {
		return false, kubeRefusal(ctx, "delete the kept home's claim", err)
	}
	return deleted, nil
}

// kubeScanMark is how the keep's scan says what it removed and what stays.
const (
	kubeScanRemoved = "removed "
	kubeScanBytes   = "bytes "
)

// kubeKeepScan is the keep's script, run in the box as its own user, and what it
// reads on stdin: the job's group ended, then every file, link and directory of
// the home whose name, link or contents hold one of secrets ([valueLines]), as it
// is or as any JSON encoder writes it ([redact.Pattern]), removed, each said
// relative to the home ("(a name in it)" where its name holds one), and the bytes
// of the regular files that stay. It covers every file of the home whatever their
// number, and fails where it cannot ([shellword.OverFound]). The values come on
// stdin, since a command's argument holds 128 KiB, and stand in the box's state
// directory, never its home, for the scan alone. The scan is hygiene, not a
// boundary: the box's own code wrote the home and may hide a value in any encoding
// it likes.
func kubeKeepScan(secrets []string) (script, values string) {
	var patterns, cores []string
	for _, v := range valueLines(secrets) {
		patterns, cores = append(patterns, redact.Pattern(v)), append(cores, redact.Core(v))
	}
	q := shellword.Quote
	var b strings.Builder
	b.WriteString(kubeSweep(sweepEnd))
	b.WriteString("H=" + q(DefaultHome) + "; P=" + q(KubeBoxStateDir+"/keep-scan") + "\n")
	if len(patterns) > 0 {
		values = strings.Join(slices.Concat(patterns, cores), "\n") + "\n"
		n := strconv.Itoa(len(patterns))
		b.WriteString("C=\"$P-cores\"\ntrap 'rm -f \"$P\" \"$C\"' EXIT\nLC_ALL=C; export LC_ALL\n" +
			// The patterns, then as many cores, counted as they were written: a list
			// cut short fails it. The counts are compared as text, which no shell's
			// integers can wrap.
			`awk -v n=` + n + ` -v p="$P" 'NR <= n { print > p; next } { print }' > "$C" || exit 1
[ "$(wc -l < "$P" | tr -d ' ')" = ` + n + ` ] && [ "$(wc -l < "$C" | tr -d ' ')" = ` + n + ` ] || exit 1` + "\n" +
			// A pattern grep refuses would read as every file holding it; busybox's
			// reads its patterns only once it has a line.
			`echo | grep -qE -f "$P"; [ $? -le 1 ] || exit 1` + "\n")
		// Names first, deepest first, so a directory's own name is judged after
		// what it holds, and links by their target: one the scan cannot read
		// fails it, and it says where. A batch's names at once for the cores, and
		// each alone unless every name was handed over and none holds one, as the
		// contents are below.
		b.WriteString(shellword.OverFound(`find "$H" -depth ! -path "$H" -print0`, `sh -c '`+kubeScanGone+`
P=$1; C=$2; H=$3; shift 3
holds() {
  printf "%s\n" "$1" | grep -qF -f "$C"; s=$?
  if [ "$s" -eq 0 ]; then printf "%s\n" "$1" | grep -qE -f "$P"; s=$?; fi
  return "$s"
}
any=$({ { for f; do printf "%s\n" "${f##*/}" || exit 1; done; printf "%s " "$?" >&3; } |
  grep -qF -f "$C"; printf "%s " "$?" >&3; } 3>&1 2> /dev/null)
for f; do
  n=${f##*/}; d=${f%/*}; r=${d#"$H"}; r=${r#/}
  if ! [ -e "$f" ] && ! [ -L "$f" ]; then [ -x "$d" ] || fail "$d cannot be entered"; continue; fi
  s=1; if [ "$any" != "0 1 " ]; then holds "$n"; s=$?; fi
  case $s in 0) gone "$f" "${r:+$r/}(a name in it)"; continue ;; 1) ;; *) fail "a name in $d could not be judged" ;; esac
  [ -L "$f" ] || continue
  l=$(readlink "$f" 2> /dev/null) || fail "a link in $d could not be read"
  holds "$l"
  case $? in 0) gone "$f" "${f#"$H"/}" ;; 1) ;; *) fail "a link in $d could not be judged" ;; esac
done' sh "$P" "$C" "$H"`) + " || exit 1\n")
		// Then files by their contents: a batch at once, since most hold nothing
		// and each program started costs more than a small file's bytes; then each
		// of a batch that is not clean, for the patterns only where a value's core
		// is: busybox's grep reads a hundred times slower by -E than by -F. A file
		// that cannot be read whole goes too.
		b.WriteString(shellword.OverFound(`find "$H" -type f -print0`, `sh -c '`+kubeScanGone+kubeScanHeld+`
P=$1; C=$2; H=$3; shift 3
held -F "$C" "$@"; [ $? -eq 1 ] && exit 0
for f; do
  held -F "$C" "$f"; s=$?
  if [ "$s" -eq 0 ]; then held -E "$P" "$f"; s=$?; fi
  if [ "$s" -ne 1 ]; then gone "$f" "${f#"$H"/}"; fi
done' sh "$P" "$C" "$H"`) + " || exit 1\n")
	}
	// POSIX ls -n's fifth field is a file's size: no du or stat in the image.
	b.WriteString(shellword.OverFoundInto(`find "$H" -type f -print0`, `ls -ln`,
		`awk '/^-/ { t += $5 } END { printf "bytes %.0f\n", t }'`) + " || exit 1\n")
	return b.String(), values
}

// kubeScanGone is what [kubeKeepScan]'s passes remove a path by, and fail by.
const kubeScanGone = `
fail() { printf "%s\n" "$1" >&2; exit 1; }
gone() { rm -rf "$1" 2> /dev/null || fail "$2 could not be removed"; printf "removed %s\n" "$2" || exit 1; }`

// kubeScanHeld is [kubeKeepScan]'s look at files: held BY LIST FILE... answers 0
// where a line of them holds one of LIST's by grep's option BY, 1 where they were
// read to their end and none does, and 2 where that cannot be said. A RUN OF NULS
// IS READ AS A LINE'S END, so every grep takes a file with one alike; and each
// program of the pipeline answers for itself, so a file is clean only where it was
// read whole.
const kubeScanHeld = `
held() {
  by=$1; list=$2; shift 2
  r=$({ { cat "$@"; printf "%s " "$?" >&3; } | { tr -s "\000" "\n"; printf "%s " "$?" >&3; } |
    grep -q "$by" -f "$list"; printf "%s " "$?" >&3; } 3>&1 2> /dev/null)
  case $r in "0 0 1 ") return 1 ;; *" 0 ") return 0 ;; *) return 2 ;; esac
}`

// kubeScanSaid is what [kubeKeepScan] said: the paths it removed, sorted, and
// the bytes that stay.
func kubeScanSaid(out string) ([]string, int64, error) {
	var removed []string
	bytes := int64(-1)
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, kubeScanRemoved):
			if p := strings.TrimPrefix(line, kubeScanRemoved); !slices.Contains(removed, p) {
				removed = append(removed, p)
			}
		case strings.HasPrefix(line, kubeScanBytes):
			n, err := strconv.ParseInt(strings.TrimPrefix(line, kubeScanBytes), 10, 64)
			if err != nil {
				return nil, 0, fmt.Errorf("it said %q of the bytes that stay", line)
			}
			bytes = n
		}
	}
	if bytes < 0 {
		return nil, 0, errors.New("it said nothing of the bytes that stay: it did not run to its end")
	}
	slices.Sort(removed)
	return removed, bytes, nil
}
