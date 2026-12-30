package sandbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/keylock"
)

// The kubernetes backend (ADR-0192): each box is a pod of the plain box
// image the engine starts in the namespace it is given, through the API of the
// cluster it runs in, and drives through the API server's pods/exec
// (kube_exec.go). The pod's name is the box's id. The run's environment rides
// each command's stdin, never the pod's spec or an exec's URL.
// Nothing in the box keeps it alive or ends it: its pod's deadline bounds it,
// the node that made it deletes it, and the box meter's sweep deletes one
// whose node left the fleet (kube_sweep.go).

// What the engine and a box pod agree on.
const (
	// KubeBoxStateDir is the engine's own directory in a box, outside its
	// home: where a job's process group is recorded.
	KubeBoxStateDir = "/var/lib/crewlet"
	// KubeBoxUser is the user and group every process of a box runs as.
	KubeBoxUser = 10001
)

// The labels and annotations of a box pod.
const (
	kubeLabelManagedBy = "app.kubernetes.io/managed-by"
	kubeLabelComponent = "app.kubernetes.io/component"
	kubeLabelOwner     = "crewlet.ai/box-owner"
	kubeLabelFor       = "crewlet.ai/box-for"
	kubeAnnotateTurn   = "crewlet.ai/box-turn"
	kubeAnnotateCheck  = "crewlet.ai/box-check"
	kubeAnnotateSeat   = "crewlet.ai/box-seat"
	// What kubeLabelFor says a box is for: an agent's run, a change's check, a question to
	// Ask Crewlet, in a box with no network (kube_closed.go), or a look at what the first two
	// reach (kube_try.go).
	kubeForRun      = "run"
	kubeForCheck    = "check"
	kubeForQuestion = "question"
	kubeForTry      = "try"
)

// KubeStartBudget bounds how long a box's pod may take to be ready: a node
// the cluster adds for it, and its image's pull.
const KubeStartBudget = 10 * time.Minute

// ErrUnplaced is that no machine of the cluster took a box's pod within
// [KubeStartBudget]: each is full or shut to new pods, or the one it asked for is gone.
var ErrUnplaced = errors.New("sandbox: no machine of the cluster took the box's pod")

// unplaced is the sentence that says so, which is also [ErrUnplaced].
type unplaced struct{ err error }

func (u unplaced) Error() string   { return u.err.Error() }
func (u unplaced) Unwrap() []error { return []error{u.err, ErrUnplaced} }

// kubeBoxID is the shape of every box id this backend makes.
var kubeBoxID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^box-[0-9a-f]{12}$`) })

// KubeSize is a box's CPU and memory.
type KubeSize struct {
	CPUMillicores int
	MemoryMiB     int
}

// KubeBoxesOptions configure the kubernetes backend.
type KubeBoxesOptions struct {
	// Namespace is where the boxes run.
	Namespace string
	// Image is the box image, pinned by digest, holding a POSIX sh and the
	// harnesses.
	Image string
	// RuntimeClass is the RuntimeClass every box pod runs under.
	RuntimeClass string
	// NodeSelector and Tolerations place the boxes on their node pool.
	NodeSelector map[string]string
	Tolerations  []corev1.Toleration
	// DefaultSize is the least a box requests, and Ceiling its limit and the
	// most it requests ([KubeBoxes.sizeFor]).
	DefaultSize, Ceiling KubeSize
	// Uses keeps what each seat's boxes used; nil keeps it in this backend's
	// memory.
	Uses KubeUses
	// MaxRunSeconds is the hard limit on a box pod's life.
	MaxRunSeconds int
	// Owner names the node that makes and drives a box, unique across every
	// fleet the namespace serves: a node lists and sweeps the boxes made under
	// it, so two nodes sharing a name would reclaim each other's. The engine
	// derives it as the fleet's prefix, '/', the node; a bare node id, which
	// every fleet's first node shares, is refused.
	Owner string
	// HostGrace is how long a box's node may be gone from the fleet before
	// the meter's sweep ends its boxes ([DefaultHostGrace] where zero).
	HostGrace time.Duration
	// StorageClass, where set, is the class a conversation's box home is
	// claimed in, so its next turn continues in it ([KubeHomes]); HomeBytes
	// is each claim's size.
	StorageClass string
	HomeBytes    int64
	// Activated is the activation instant of the revision these options were
	// built from ([coord.ActivationAt]), recorded on each home claim beside
	// its setup key ([KubeHomes.Activated]); zero where no activation named it.
	Activated time.Time
	// API reaches the Kubernetes API of the cluster the engine runs in.
	API *KubeAPI
	// Admit is asked of each box for a run or a check once its pod is up, and before anything of
	// an agent's is in it: a box that it refuses is taken away. Nil admits every one.
	Admit Admit
}

// KubeBoxes is the backend of the [Kubernetes] cell.
type KubeBoxes struct {
	opts  KubeBoxesOptions
	api   *KubeAPI
	owner string // the label value naming opts.Owner
	uses  KubeUses

	// keeping is each seat's lock on its record ([KubeBoxes.appendUse]).
	keeping keylock.Lock[uuid.UUID]

	mu sync.Mutex
	// ungranted is when each seat's learned size was last not granted
	// ([KubeBoxes.noteUngranted]).
	ungranted map[uuid.UUID]time.Time
	// metricsSaid and quotaSaid are how the last read of the resource metrics API
	// and of the namespace's quotas went ([KubeBoxes.sayRead]).
	metricsSaid, quotaSaid string
	// extras is what the cluster gave the last box this node made, or the newest it
	// found, nil until it knows of one ([KubeBoxes.boxExtras]).
	extras *podExtras

	// homeWaits are a kept home's waits ([kubeHomeWaitsOf]), a field for a test.
	homeWaits kubeHomeWaits

	// classSaid is what the home claims' storage class was last found to be
	// ([KubeBoxes.classFits]), and classChecked whether it was read at all.
	classSaid    string
	classChecked bool
}

var _ Provider = (*KubeBoxes)(nil)

// BoxHome is every pod box's home, its fixed one ([Manager.BoxHome]).
func (k *KubeBoxes) BoxHome() string { return DefaultHome }

// defaultNodeID is the node id a node takes when it names none
// (config.DefaultNodeID, which this package cannot import).
const defaultNodeID = "node-0"

// NewKubeBoxes validates the options.
func NewKubeBoxes(opts KubeBoxesOptions) (*KubeBoxes, error) {
	switch {
	case opts.Namespace == "" || opts.Image == "":
		return nil, errors.New("sandbox: a kubernetes box needs its namespace and its image")
	case strings.TrimSpace(opts.Owner) == "" || opts.Owner == defaultNodeID:
		return nil, errors.New("sandbox: a kubernetes box is made under the name of the node that drives it, " +
			"unique across fleets, and none was given")
	case opts.DefaultSize.CPUMillicores <= 0 || opts.DefaultSize.MemoryMiB <= 0 ||
		opts.Ceiling.CPUMillicores < opts.DefaultSize.CPUMillicores ||
		opts.Ceiling.MemoryMiB < opts.DefaultSize.MemoryMiB:
		return nil, errors.New("sandbox: a kubernetes box's default size is positive and within its ceiling")
	case opts.MaxRunSeconds <= 0:
		return nil, errors.New("sandbox: a kubernetes box needs its hard time limit")
	case opts.API == nil || opts.API.Core == nil || opts.API.Metrics == nil || opts.API.Exec == nil:
		return nil, errors.New("sandbox: a kubernetes box needs the Kubernetes API to reach")
	case opts.StorageClass != "" && opts.HomeBytes <= 0:
		return nil, errors.New("sandbox: a kept kubernetes home needs its claim's size")
	}
	if opts.HostGrace <= 0 {
		opts.HostGrace = DefaultHostGrace
	}
	sum := sha256.Sum256([]byte(opts.Owner))
	uses := opts.Uses
	if uses == nil {
		uses = &kubeUseMemory{uses: map[uuid.UUID]coord.SeatBoxUse{},
			keptHomeMemory: keptHomeMemory{kubeMeterMemory: kubeMeterMemory{shards: map[int]coord.BoxMeterShard{}}}}
	}
	return &KubeBoxes{
		opts: opts, api: opts.API, owner: hex.EncodeToString(sum[:16]), uses: uses,
		homeWaits: kubeHomeWaitsOf,
	}, nil
}

// pods is the boxes namespace's pods.
func (k *KubeBoxes) pods() podClient { return k.api.Core.CoreV1().Pods(k.opts.Namespace) }

// podClient is the namespace's pods as client-go reaches them.
type podClient interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error)
	List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error)
	Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error)
	Create(ctx context.Context, pod *corev1.Pod, opts metav1.CreateOptions) (*corev1.Pod, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
}

// Create starts a pod for spec's run or check, sized for its seat, and waits
// for it to be ready. A pod that does not come up is removed. A learned size
// the cluster does not grant is asked for once more at the default size, so a
// seat whose uses outgrew the namespace or its nodes still gets a box, and the
// seat's boxes start at the default for [kubeUngrantedFor]. A quota's refusal
// is noted only once the default box was granted: a quota with no room at any
// size, full or closed by the cluster's operator, says nothing of the seat's
// size, and asking for that size again costs one refused call.
func (k *KubeBoxes) Create(ctx context.Context, spec Spec) (Sandbox, error) {
	return k.create(ctx, spec, nil)
}

// create is [KubeBoxes.Create] for a box whose home is home's claim: one it
// makes for the box, or a kept one it takes ([KubeHomes]); nil is the pod's
// own. A new claim no provisioner binds in time gives way to a box on the
// pod's own home, kept by nobody.
func (k *KubeBoxes) create(ctx context.Context, spec Spec, home *kubeHome) (Sandbox, error) {
	if spec.Placement != Kubernetes {
		return nil, fmt.Errorf("sandbox: the kubernetes backend makes boxes in the %q cell, not %q",
			Kubernetes, spec.Placement)
	}
	if refused := refuseHostLogin(spec, "a kubernetes box"); refused != nil {
		return nil, refused
	}
	seat := kubeSeat(spec)
	size := k.sizeFor(ctx, seat)
	box, err := k.startHome(ctx, spec, seat, size, home)
	var refused notGranted
	if err == nil || size == k.opts.DefaultSize || !errors.As(err, &refused) {
		return box, err
	}
	log.WarnContext(ctx, "kubernetes_box_size_not_granted", "seat", seat.String(),
		"cpu_millicores", size.CPUMillicores, "memory_mib", size.MemoryMiB, "error", err.Error(),
		"detail", "the box is asked for once more at the default size, and the seat's boxes start at it for an hour")
	quota := errors.Is(err, ErrNoRoom)
	if !quota {
		k.noteUngranted(seat)
	}
	box, err = k.startHome(ctx, spec, seat, k.opts.DefaultSize, home)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the cluster did not grant the box at its seat's learned size of %dm CPU "+
			"and %d MiB (%v), and at the default size: %w", size.CPUMillicores, size.MemoryMiB, refused.err, err)
	}
	if quota {
		k.noteUngranted(seat)
	}
	return box, nil
}

// startHome is [KubeBoxes.start], once more on the pod's own home where a new
// home claim was not provisioned in time ([kubeClaimProvisionWait]).
func (k *KubeBoxes) startHome(ctx context.Context, spec Spec, seat uuid.UUID, size KubeSize,
	home *kubeHome) (Sandbox, error) {
	box, err := k.start(ctx, spec, seat, size, home)
	if !errors.Is(err, errHomeUnprovisioned) {
		return box, err
	}
	log.WarnContext(ctx, "kubernetes_box_home_unprovisioned", "seat", seat.String(), "error", err.Error(),
		"detail", "the box starts on its pod's own home, and its conversation's next turn starts in a new box")
	return k.start(ctx, spec, seat, size, nil)
}

// start makes one box for spec at size: its home's claim first where home
// asks for one (ADR-0204's order, [KubeHomes]), its pod, the claim then owned
// by the pod, then the wait for the pod to be ready, and last whether it may be
// used ([KubeBoxesOptions.Admit]). Taking a kept home, it makes each call again
// while the API server is away ([kubeHome.ask]).
func (k *KubeBoxes) start(ctx context.Context, spec Spec, seat uuid.UUID, size KubeSize,
	home *kubeHome) (_ Sandbox, err error) {
	env := spec.boxEnv()
	if err = handable(env); err != nil {
		return nil, err
	}
	name, err := kubeBoxName()
	if err != nil {
		return nil, err
	}
	claim := k.homeClaim(ctx, name, spec, home)
	asking, stop := k.asking(ctx, home)
	defer stop()
	made, err := k.createPod(asking, home, k.pod(name, spec, seat, size, claim))
	if err != nil {
		cleanup := context.WithoutCancel(ctx)
		k.unclaim(cleanup, home, claim, name, "")
		if kubeAway(err) {
			k.remove(cleanup, name, "") // ITS ANSWER LOST, it may have landed
		}
		return nil, k.createRefusal(asking, err)
	}
	k.noteExtras(made)
	defer func() {
		if err != nil {
			cleanup := context.WithoutCancel(ctx)
			if _, counted := k.countEndOf(cleanup, name); counted != nil {
				log.Warn("kubernetes_box_end_not_counted", "sandbox_id", name, "error", counted.Error())
			}
			// UNCLAIMED FIRST: a kept home taken goes back to no owner before its
			// pod goes, or the collector would delete it with the pod.
			if k.unclaim(cleanup, home, claim, name, made.UID) {
				k.remove(cleanup, name, made.UID)
			}
		}
	}()
	if claim != nil {
		var taker homeTaker
		if home.taking() {
			taker = homeTaker{turn: spec.TurnID, epoch: spec.SeatEpoch}
		}
		if err = k.ownClaim(asking, home, claim, made, taker); err != nil {
			return nil, err
		}
		if home.taking() {
			if err = k.endOthersOn(ctx, home, claim.Name, made.Name, taker); err != nil {
				return nil, err
			}
		}
	}
	ready, err := k.awaitReady(ctx, made, home, claim)
	if err != nil {
		return nil, err
	}
	box := k.boxOf(ready)
	if k.opts.Admit != nil {
		if err = k.opts.Admit(ctx, box.inside(ready)); err != nil {
			return nil, err
		}
	}
	box.env = env
	return box, nil
}

// Connect reaches a box by id, resuming its job where it was paused.
func (k *KubeBoxes) Connect(ctx context.Context, sandboxID string) (Sandbox, error) {
	pod, err := k.reach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	box := k.boxOf(pod)
	if err := box.control(ctx, "resume its job", kubeResume()); err != nil {
		log.WarnContext(ctx, "kubernetes_box_job_not_resumed", "sandbox_id", sandboxID, "error", err.Error())
	}
	return box, nil
}

// Attach reaches a box by id without resuming it: a paused box reads as any
// other, its job stopped.
func (k *KubeBoxes) Attach(ctx context.Context, sandboxID string) (Sandbox, error) {
	pod, err := k.reach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return k.boxOf(pod), nil
}

// boxOf is the box of pod as the API server held it.
func (k *KubeBoxes) boxOf(pod *corev1.Pod) *kubeBox {
	return &kubeBox{id: pod.Name, boxes: k, nodeNetwork: pod.Spec.HostNetwork}
}

// Kill deletes a box's pod without resuming it. One
// already gone is no error. The box is counted to its end, and what it used
// kept for its seat, first. A home the box took and started no job in waits again
// ([KubeBoxes.unstartedHome]), whoever ends the box.
func (k *KubeBoxes) Kill(ctx context.Context, sandboxID string) error {
	_, err := k.endTaken(ctx, sandboxID, "", executorkeep.BoxTaken)
	return err
}

// endTaken is [KubeBoxes.Kill] writing loss as why the home turn left went
// ([KubeBoxes.noteTook]), where the box took that one, and answering whether it
// did. A box that took another is written taken, as any end does; one gone
// already, or that took none, writes nothing.
func (k *KubeBoxes) endTaken(ctx context.Context, sandboxID, turn string, loss executorkeep.BoxLoss) (bool, error) {
	if !kubeBoxID().MatchString(sandboxID) {
		return false, nil
	}
	pod, at, err := k.getAt(ctx, sandboxID)
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, kubeRefusal(ctx, "read the box's pod", err)
	}
	// COUNTED TO NOW BEFORE IT GOES. A kill stops a box all the same where
	// the count fails: the meter has counted it to its last pass.
	peak, err := k.countEnd(ctx, pod, at)
	if err != nil {
		log.WarnContext(ctx, "kubernetes_box_end_not_counted", "sandbox_id", sandboxID, "error", err.Error())
	}
	noted := turn != "" && pod.Annotations[kubeAnnotateTook] == turn
	if !noted {
		loss = executorkeep.BoxTaken
	}
	if turn != "" { // LET GO BY ITS TAKER
		return noted, k.retire(ctx, pod, peak, loss)
	}
	return noted, k.givingHome(ctx, pod, func(loss executorkeep.BoxLoss) error {
		return k.retire(ctx, pod, peak, loss)
	})
}

// RunBoxes lists the box pods this node made for a run, for its host's sweep
// ([Manager.HostBoxes]).
func (k *KubeBoxes) RunBoxes(ctx context.Context) ([]HostBox, error) {
	pods, err := k.list(ctx, kubeForRun)
	if err != nil {
		return nil, err
	}
	out := make([]HostBox, 0, len(pods))
	for _, p := range pods {
		if turn := p.Annotations[kubeAnnotateTurn]; turn != "" {
			out = append(out, HostBox{SandboxID: p.Name, TurnID: turn, Placement: Kubernetes})
		}
	}
	return out, nil
}

// CheckBoxes lists the box pods this node made for a check attempt.
func (k *KubeBoxes) CheckBoxes(ctx context.Context) ([]CheckBox, error) {
	pods, err := k.list(ctx, kubeForCheck)
	if err != nil {
		return nil, err
	}
	out := make([]CheckBox, 0, len(pods))
	for _, p := range pods {
		if check := p.Annotations[kubeAnnotateCheck]; check != "" {
			out = append(out, CheckBox{SandboxID: p.Name, Check: check, Placement: Kubernetes})
		}
	}
	return out, nil
}

func (k *KubeBoxes) list(ctx context.Context, purpose string) ([]corev1.Pod, error) {
	selector := kubeLabelManagedBy + "=crewlet," + kubeLabelComponent + "=box," +
		kubeLabelOwner + "=" + k.owner + "," + kubeLabelFor + "=" + purpose
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	pods, err := k.pods().List(bounded, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, kubeRefusal(ctx, "list the boxes' pods", err)
	}
	out := pods.Items[:0]
	for _, p := range pods.Items {
		// A deleting pod is a box already gone, which a sweep would
		// otherwise delete again until its containers stop.
		if kubeBoxID().MatchString(p.Name) && p.DeletionTimestamp == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// getAt reads the pod named name and the API server's time as it answered.
func (k *KubeBoxes) getAt(ctx context.Context, name string) (*corev1.Pod, time.Time, error) {
	var pod *corev1.Pod
	at, err := k.api.dated(ctx, func(ctx context.Context) error {
		var err error
		pod, err = k.pods().Get(ctx, name, metav1.GetOptions{})
		return err
	})
	return pod, at, err
}

// reach is the pod of a box this node made and that still runs, as just read;
// any other id is a box that is gone. A pod that ended is deleted at once.
func (k *KubeBoxes) reach(ctx context.Context, id string) (*corev1.Pod, error) {
	if !kubeBoxID().MatchString(id) {
		return nil, boxGone{fmt.Errorf("sandbox: %q is no kubernetes box's id", id)}
	}
	pod, at, err := k.getAt(ctx, id)
	switch {
	case apierrors.IsNotFound(err):
		return nil, boxGone{errors.New("sandbox: the box's pod is gone")}
	case err != nil:
		return nil, kubeRefusal(ctx, "read the box's pod", err)
	case pod.Labels[kubeLabelOwner] != k.owner:
		return nil, boxGone{errors.New("sandbox: the box's pod belongs to another node")}
	case podEnded(pod):
		k.ended(ctx, pod, at)
		if podOutOfMemory(pod) {
			return nil, outOfMemory{fmt.Errorf("sandbox: the box's pod ended: %s", k.podEndSaid(pod))}
		}
		return nil, boxGone{fmt.Errorf("sandbox: the box's pod ended (%s)", k.podEndSaid(pod))}
	case !podReady(pod):
		return nil, Because(WhyProviderUnavailable, fmt.Errorf("sandbox: the box's pod is not ready (%s)",
			podWaitSaid(pod)))
	}
	return pod, nil
}

// lost is an exec of box id that did not run to its exit, judged by its pod
// read again: a pod that ended or went is the box gone; one that runs is a
// stream the API server dropped, waited on. One that ran out of time is no answer.
func (k *KubeBoxes) lost(ctx context.Context, id string, err error) error {
	if ctx.Err() != nil {
		return unanswered(ctx, err)
	}
	if _, gone := k.reach(ctx, id); gone != nil {
		return gone
	}
	return unanswered(ctx, fmt.Errorf("sandbox: the Kubernetes API did not run the command in box %s to its "+
		"end: %w", id, err))
}

// ended counts a box whose pod ended to its end and deletes the pod, keeping
// what it used for its seat ([KubeBoxes.retire]).
func (k *KubeBoxes) ended(ctx context.Context, pod *corev1.Pod, at time.Time) {
	// COUNTED IN FULL BEFORE IT GOES: a pod whose end could not be counted
	// is kept, and both are done when it is next reached.
	peak, err := k.countEnd(ctx, pod, at)
	if err != nil {
		log.WarnContext(ctx, "kubernetes_box_end_not_counted", "sandbox_id", pod.Name, "error", err.Error(),
			"detail", "the ended pod is kept until its end is counted")
		return
	}
	if err := k.givingHome(ctx, pod, func(loss executorkeep.BoxLoss) error {
		return k.retire(ctx, pod, peak, loss)
	}); err != nil {
		log.WarnContext(ctx, "kubernetes_box_not_removed", "sandbox_id", pod.Name, "error", err.Error())
	}
}

// retire deletes a counted box's pod by its UID and keeps peak, the most it
// was seen to use, for its seat: all of its ceiling's memory where the kernel
// ended it for its memory, even if nothing was read of it. Only the delete
// that takes a pod not yet deleting keeps it, so a box is kept once. Why a home
// the pod took went is written first, as loss ([KubeBoxes.noteTook]): its claim
// goes with the pod.
func (k *KubeBoxes) retire(ctx context.Context, pod *corev1.Pod, peak coord.BoxUse, loss executorkeep.BoxLoss) error {
	k.noteTook(ctx, pod, loss)
	err := k.delete(ctx, pod.Name, pod.UID)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsConflict(err):
		return nil
	case err != nil:
		return kubeRefusal(ctx, "delete the box's pod", err)
	case pod.DeletionTimestamp != nil:
		return nil
	}
	if podOutOfMemory(pod) {
		peak = mostOf(peak, coord.BoxUse{MemoryMiB: int64(k.opts.Ceiling.MemoryMiB)})
	}
	seat, _ := uuid.Parse(pod.Annotations[kubeAnnotateSeat])
	k.keepUse(ctx, seat, peak)
	return nil
}

// delete deletes the pod named name where its UID is uid (any where empty).
func (k *KubeBoxes) delete(ctx context.Context, name string, uid types.UID) error {
	opts := metav1.DeleteOptions{}
	if uid != "" {
		opts.Preconditions = &metav1.Preconditions{UID: &uid}
	}
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	return k.pods().Delete(bounded, name, opts)
}

// remove deletes a pod a create gave up on, logged where it stays.
func (k *KubeBoxes) remove(ctx context.Context, name string, uid types.UID) {
	if err := k.delete(ctx, name, uid); err != nil && !apierrors.IsNotFound(err) {
		log.Warn("kubernetes_box_not_removed", "sandbox_id", name, "error", err.Error())
	}
}

// awaitReady watches pod until it is ready, bounded by the start budget. A
// pod that ended, was deleted or cannot start as written is refused at once; an
// API server away is asked again ([kubeBackOff]).
// A pod mounting claim also waits on it, home's wait on top of the budget
// ([kubeHomeWait]).
func (k *KubeBoxes) awaitReady(ctx context.Context, pod *corev1.Pod, home *kubeHome,
	claim *corev1.PersistentVolumeClaim) (*corev1.Pod, error) {
	budget := KubeStartBudget
	var wait *kubeHomeWait
	if claim != nil {
		wait = &kubeHomeWait{boxes: k, claim: claim.Name, taking: home.taking()}
		budget += wait.extra()
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	name, last := pod.Name, pod
	var err error
	away := 0
	for {
		var stalled error
		if wait != nil && err == nil && !podReady(last) && !podEnded(last) {
			stalled = wait.judge(bounded, last)
		}
		switch {
		case podReady(last):
			return last, nil
		case stalled != nil:
			return nil, stalled
		case podStuck(last) != "":
			return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box's pod cannot start: %s; check "+
				"providers.sandbox.kubernetes", podStuck(last)))
		case podEnded(last):
			return nil, Because(WhyProviderUnavailable,
				fmt.Errorf("sandbox: the box's pod ended before it was ready (%s)", k.podEndSaid(last)))
		case apierrors.IsNotFound(err):
			return nil, Because(WhyProviderUnavailable, errors.New("sandbox: the box's pod was deleted before it was ready"))
		case cancelledBy(ctx):
			return nil, ctx.Err()
		case bounded.Err() != nil:
			late := Because(WhyProviderUnavailable, fmt.Errorf("sandbox: the box's pod was not ready within %s (%s)",
				budget, podWaitSaid(last)))
			if podUnscheduled(last) {
				return nil, notGranted{unplaced{late}}
			}
			return nil, late
		case apierrors.IsResourceExpired(err) || apierrors.IsGone(err) || kubeAway(err):
			// The watch's version is too old, or the server went away: read the
			// pod again, and decide on what it says before watching from there.
			if kubeAway(err) {
				if away++; !kubeBackOff(bounded, away) {
					continue // THE BUDGET ENDED, or the caller, as decided above
				}
			}
			read, rcancel := context.WithTimeout(bounded, kubeCallBudget)
			fresh, rerr := k.pods().Get(read, name, metav1.GetOptions{})
			rcancel()
			if rerr != nil && !apierrors.IsNotFound(rerr) && !kubeAway(rerr) {
				return nil, kubeRefusal(ctx, "read the box's pod", rerr)
			}
			if rerr == nil {
				last = fresh
			}
			err = rerr
			continue
		case err != nil:
			return nil, kubeRefusal(ctx, "watch the box's pod", err)
		}
		watching, stop := bounded, context.CancelFunc(func() {})
		if next := wait.next(); !next.IsZero() {
			watching, stop = context.WithDeadline(bounded, next)
		}
		// A HOME'S WAIT also reads the scheduler's every new word on the pod.
		said := wait.said(last)
		var seen *corev1.Pod
		seen, err = k.watchPod(watching, name, last.ResourceVersion, func(p *corev1.Pod) bool {
			return podReady(p) || podEnded(p) || podStuck(p) != "" || wait.said(p) != said
		})
		stop()
		if seen != nil {
			last = seen
		}
		if wait != nil && bounded.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			err = nil // ITS HOME'S NEXT LOOK, not the budget's end
		}
		if err == nil {
			away = 0
		}
	}
}

// watchPod watches the pod named name from version rv until done says so of
// it, answering its last state seen: nil error where the watch closed first,
// a NotFound where the pod was deleted, the watch's own refusal otherwise.
func (k *KubeBoxes) watchPod(ctx context.Context, name, rv string, done func(*corev1.Pod) bool) (*corev1.Pod, error) {
	w, err := k.pods().Watch(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", name).String(), ResourceVersion: rv,
	})
	if err != nil {
		return nil, err
	}
	defer w.Stop()
	var last *corev1.Pod
	for {
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case ev, open := <-w.ResultChan():
			if !open {
				return last, nil
			}
			switch ev.Type {
			case watch.Deleted:
				return last, apierrors.NewNotFound(corev1.Resource("pods"), name)
			case watch.Error:
				return last, apierrors.FromObject(ev.Object)
			case watch.Added, watch.Modified:
				if p, ok := ev.Object.(*corev1.Pod); ok {
					last = p
					if done(p) {
						return p, nil
					}
				}
			}
		}
	}
}

// kubePod is what a box's pod is made with beside what every one has ([KubeBoxes.podOf]).
type kubePod struct {
	name, purpose string
	annotations   map[string]string
	command       []string
	env           []corev1.EnvVar
	// dir is its command's directory, "" for the image's own.
	dir string
	// grace is how many seconds its processes have to end once it is deleted.
	grace            int64
	requests, limits KubeSize
	volumes          []corev1.Volume
	mounts           []corev1.VolumeMount
}

func (p *kubePod) mount(v corev1.Volume, at string) {
	p.volumes = append(p.volumes, v)
	p.mounts = append(p.mounts, corev1.VolumeMount{Name: v.Name, MountPath: at})
}

// podOf is p as the API server is asked for it, as docs/reference/box-pods.md in the
// operator writes it: the plain box image under the pod's pause process, which shares its
// process namespace so it reaps what a box's exec leaves behind.
func (k *KubeBoxes) podOf(p kubePod) *corev1.Pod {
	yes, no := true, false
	user := int64(KubeBoxUser)
	deadline := int64(k.opts.MaxRunSeconds)
	p.annotations[kubeLabelOwner] = k.opts.Owner
	var runtimeClass *string
	if k.opts.RuntimeClass != "" {
		runtimeClass = &k.opts.RuntimeClass
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: p.name, Annotations: p.annotations, Labels: map[string]string{
			kubeLabelManagedBy: "crewlet", kubeLabelComponent: "box", kubeLabelOwner: k.owner, kubeLabelFor: p.purpose,
		}},
		Spec: corev1.PodSpec{
			RuntimeClassName: runtimeClass, NodeSelector: k.opts.NodeSelector, Tolerations: k.opts.Tolerations,
			ActiveDeadlineSeconds: &deadline, RestartPolicy: corev1.RestartPolicyNever,
			AutomountServiceAccountToken: &no, EnableServiceLinks: &no, ShareProcessNamespace: &yes,
			TerminationGracePeriodSeconds: &p.grace,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: &yes, RunAsUser: &user, RunAsGroup: &user, FSGroup: &user,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: kubeContainer, Image: k.opts.Image, Command: p.command, WorkingDir: p.dir, Env: p.env,
				Resources: corev1.ResourceRequirements{Requests: kubeQuantities(p.requests), Limits: kubeQuantities(p.limits)},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: p.mounts,
			}},
			Volumes: p.volumes,
		},
	}
}

// pod is the box pod named name for spec, sized size for seat, sleeping out its deadline.
func (k *KubeBoxes) pod(name string, spec Spec, seat uuid.UUID, size KubeSize,
	claim *corev1.PersistentVolumeClaim) *corev1.Pod {
	purpose, annotations := kubeForRun, map[string]string{}
	if spec.Check != "" {
		purpose = kubeForCheck
		annotations[kubeAnnotateCheck] = spec.Check
	} else {
		annotations[kubeAnnotateTurn] = spec.TurnID
	}
	if seat != uuid.Nil {
		annotations[kubeAnnotateSeat] = seat.String()
	}
	empty := func(name string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	}
	homeVolume := empty("home")
	if claim != nil {
		annotations[kubeAnnotateClaim] = claim.Name
		if r, ok := claimRecord(claim); ok && r.TakenBy != "" {
			annotations[kubeAnnotateTook] = r.Turn
		}
		if spec.SeatEpoch > 0 {
			annotations[kubeAnnotateEpoch] = strconv.FormatInt(spec.SeatEpoch, 10)
		}
		homeVolume = corev1.Volume{Name: "home", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.Name}}}
	}
	pod := kubePod{
		name: name, purpose: purpose, annotations: annotations,
		command: []string{"sleep", strconv.Itoa(k.opts.MaxRunSeconds)},
		env:     []corev1.EnvVar{{Name: "HOME", Value: DefaultHome}},
		grace:   10, requests: size, limits: k.opts.Ceiling,
	}
	pod.mount(homeVolume, DefaultHome)
	pod.mount(empty("tmp"), "/tmp")
	pod.mount(empty("state"), KubeBoxStateDir)
	return k.podOf(pod)
}

// kubeSeat is the seat spec's box is sized for: a run's, never a check's,
// which belongs to no seat.
func kubeSeat(spec Spec) uuid.UUID {
	if spec.Check != "" {
		return uuid.Nil
	}
	seat, err := uuid.Parse(spec.Seat)
	if err != nil {
		return uuid.Nil
	}
	return seat
}

func kubeQuantities(s KubeSize) corev1.ResourceList {
	return corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(s.CPUMillicores), resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(int64(s.MemoryMiB)<<20, resource.BinarySI),
	}
}

// notGranted is a box the cluster did not grant at the size it asked for: a
// quota with no room for it, or no node that took its pod within the start
// budget.
type notGranted struct{ err error }

func (e notGranted) Error() string { return e.err.Error() }
func (e notGranted) Unwrap() error { return e.err }

// createRefusal classes a refused pod create. A quota with no room holds the
// run until a box ends or the quota is raised, whether it is full or closed by
// the cluster's operator, which tells the company why through a notice on its
// limits record (ADR-0198), never through the engine.
func (k *KubeBoxes) createRefusal(ctx context.Context, err error) error {
	if !kubeQuotaExceeded(err) {
		return kubeRefusal(ctx, "create the box's pod", err)
	}
	return notGranted{Because(WhyProviderUnavailable, noRoom{fmt.Errorf("sandbox: the boxes namespace %s has no "+
		"room for another box now: the run waits until a box ends or the namespace's quota is raised",
		k.opts.Namespace)})}
}

// kubeQuotaExceeded reports a create a ResourceQuota refused: Forbidden, with
// the quota admission's own words, which no other refusal of a create says.
func kubeQuotaExceeded(err error) bool {
	return apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota")
}

// Room asks whether the boxes namespace has room for another box now without
// making one: a box pod's create as a dry run, which the API server's
// admission, quota among it, answers as it would the create, refused as
// Create's would be ([ErrNoRoom] where the quota is full or closed).
func (k *KubeBoxes) Room(ctx context.Context) error {
	name, err := kubeBoxName()
	if err != nil {
		return err
	}
	spec := Spec{Placement: Kubernetes, Check: "room"}
	seat := kubeSeat(spec)
	bounded, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	if _, err := k.pods().Create(bounded, k.pod(name, spec, seat, k.sizeFor(ctx, seat), nil),
		metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		return k.createRefusal(ctx, err)
	}
	return nil
}

// kubeWord is s clipped to a short run of printable ASCII.
func kubeWord(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return -1
		}
		return r
	}, s)
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		return "?"
	}
	return s
}

// kubeRefusal classes a refused call to the Kubernetes API: a refusal of the
// engine's right or of what it wrote is configuration; a server that did not
// answer, or answered busy, is waited on.
func kubeRefusal(ctx context.Context, what string, err error) error {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return unanswered(ctx, fmt.Errorf("sandbox: the Kubernetes API did not %s: %w", what, err))
	}
	wrapped := fmt.Errorf("sandbox: the Kubernetes API refused to %s: %w", what, err)
	if kubeBusy(status) {
		return Because(WhyProviderUnavailable, wrapped)
	}
	return Because(WhyConfiguration, wrapped)
}

// kubeBusy is an answer of the Kubernetes API that the same call may get past a
// little later: it was busy, or another write landed first.
func kubeBusy(status apierrors.APIStatus) bool {
	code := status.Status().Code
	return code == http.StatusTooManyRequests || code >= 500 || code == http.StatusConflict
}

// refuseHostLogin refuses a spec that hands an off-host box a login file of
// the engine host.
func refuseHostLogin(spec Spec, box string) error {
	if len(spec.CredentialFiles) == 0 {
		return nil
	}
	return Because(WhyConfiguration, fmt.Errorf("sandbox: %s takes no login file of the engine host: sign its "+
		"harness in with a credential its entry names", box))
}

func podReady(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning || p.Status.PodIP == "" || p.DeletionTimestamp != nil {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func podEnded(p *corev1.Pod) bool { return podStopped(p) || p.DeletionTimestamp != nil }

// podStopped is a pod whose processes have all ended: a deleting one's run on
// for its grace.
func podStopped(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// podStuck is why p can never start as written, or "".
func podStuck(p *corev1.Pod) string {
	for _, c := range p.Status.ContainerStatuses {
		if w := c.State.Waiting; w != nil {
			switch w.Reason {
			case "InvalidImageName", "CreateContainerConfigError", "CreateContainerError":
				return kubeWord(w.Reason)
			}
		}
		// Under restartPolicy Never a container the runtime could not start
		// ends at once, its pod Failed.
		if t := c.State.Terminated; t != nil {
			switch t.Reason {
			case "StartError", "ContainerCannotRun":
				return kubeWord(t.Reason)
			}
		}
	}
	return ""
}

// podOutOfMemory reports whether the kernel ended p's box for its memory.
func podOutOfMemory(p *corev1.Pod) bool {
	for _, c := range p.Status.ContainerStatuses {
		if t := c.State.Terminated; t != nil && t.Reason == "OOMKilled" {
			return true
		}
	}
	return false
}

// podEndSaid is why p ended: its memory ceiling first, which a deletion that
// follows must not hide.
func (k *KubeBoxes) podEndSaid(p *corev1.Pod) string {
	switch {
	case podOutOfMemory(p) && p.Labels[kubeLabelFor] == kubeForQuestion:
		return fmt.Sprintf("the box reached its limit of %d MiB of memory and the kernel ended it",
			kubeMiB(*p.Spec.Containers[0].Resources.Limits.Memory()))
	case podOutOfMemory(p):
		return fmt.Sprintf("the box reached its memory ceiling of %d MiB (providers.sandbox.kubernetes.ceiling) "+
			"and the kernel ended it", k.opts.Ceiling.MemoryMiB)
	case p.DeletionTimestamp != nil:
		return "deleted"
	case p.Status.Reason != "":
		return kubeWord(p.Status.Reason)
	}
	for _, c := range p.Status.ContainerStatuses {
		if t := c.State.Terminated; t != nil {
			return fmt.Sprintf("%s, exit %d", kubeWord(t.Reason), t.ExitCode)
		}
	}
	return strings.ToLower(string(p.Status.Phase))
}

func podWaitSaid(p *corev1.Pod) string {
	for _, c := range p.Status.ContainerStatuses {
		if w := c.State.Waiting; w != nil && w.Reason != "" {
			return "its container waits: " + kubeWord(w.Reason)
		}
	}
	if podUnscheduled(p) {
		return "no node took it"
	}
	return "phase " + kubeWord(string(p.Status.Phase))
}

// podUnscheduled reports whether the scheduler has said no node takes p.
func podUnscheduled(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// kubeBoxName is a new box's name.
func kubeBoxName() (string, error) {
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("sandbox: drawing a box's name: %w", err)
	}
	return "box-" + hex.EncodeToString(id[:]), nil
}
