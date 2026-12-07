package sandbox

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/kubeapi"
)

// The kubernetes backend (ADR-0192): each box is a pod the engine starts in
// the namespace it is given, through the Kubernetes API of the cluster it runs
// in, and drives over the remote box protocol served by the helper inside it
// (`crewlet box-serve`). The pod's name is the box's id. The run's
// environment, the helper's token and its TLS key ride the box's Secret,
// never the pod's spec. The helper ends its box, and so its pod, once the
// engine stops touching it ([leasedCreate]); the operator removes pods that
// finished or never started (docs/reference/box-pods.md in the operator).

// What the engine and the helper inside a box agree on.
const (
	// KubeBoxDir is where the box's Secret is mounted in its pod.
	KubeBoxDir = "/run/crewlet/box"
	// KubeBoxCreate is the Secret's key holding the box as the protocol
	// makes it (boxproto.CreateBox), its environment included.
	KubeBoxCreate = "create.json"
	// KubeBoxToken is the Secret's key holding the bearer token the helper
	// knows the engine by.
	KubeBoxToken = "token"
	// KubeBoxCert and KubeBoxKey are the helper's TLS certificate, which the
	// engine pins, and its key.
	KubeBoxCert = "tls.crt"
	KubeBoxKey  = "tls.key"
	// KubeBoxPort is the port the helper serves the protocol on.
	KubeBoxPort = 8443
	// KubeBoxStateDir is the helper's own directory, outside the box's home.
	KubeBoxStateDir = "/var/lib/crewlet"
	// KubeBoxUser is the user and group every process of a box runs as.
	KubeBoxUser = 10001
)

// The labels and annotations of a box pod and its Secret.
const (
	kubeLabelManagedBy = "app.kubernetes.io/managed-by"
	kubeLabelComponent = "app.kubernetes.io/component"
	kubeLabelOwner     = "crewlet.ai/box-owner"
	kubeLabelFor       = "crewlet.ai/box-for"
	kubeAnnotateTurn   = "crewlet.ai/box-turn"
	kubeAnnotateCheck  = "crewlet.ai/box-check"
	kubeAnnotateSeat   = "crewlet.ai/box-seat"
)

// KubeLimitsConfigMap is the ConfigMap the operator writes the boxes
// namespace's ceilings into, and kubeLimitsKey its key.
const (
	KubeLimitsConfigMap = "crewlet-box-limits"
	kubeLimitsKey       = "limits.json"
)

// kubeStartBudget bounds how long a box's pod may take to be ready: a node
// the cluster adds for it, and its image's pull.
const kubeStartBudget = 10 * time.Minute

// kubeBoxID is the shape of every box id this backend makes.
var kubeBoxID = regexp.MustCompile(`^box-[0-9a-f]{12}$`)

// KubeSize is a box's CPU and memory.
type KubeSize struct {
	CPUMillicores int
	MemoryMiB     int
}

// KubeBoxesOptions configure the kubernetes backend.
type KubeBoxesOptions struct {
	// Namespace is where the boxes run.
	Namespace string
	// Image is the box image, pinned by digest, holding the harnesses and
	// the helper.
	Image string
	// RuntimeClass is the RuntimeClass every box pod runs under.
	RuntimeClass string
	// NodeSelector and Tolerations place the boxes on their node pool.
	NodeSelector map[string]string
	Tolerations  []kubeapi.Toleration
	// DefaultSize is the least a box requests, and Ceiling its limit and the
	// most it requests ([KubeBoxes.sizeFor]).
	DefaultSize, Ceiling KubeSize
	// Uses keeps what each seat's boxes used; nil keeps it in this backend's
	// memory.
	Uses KubeUses
	// MaxRunSeconds is the hard limit on a box pod's life.
	MaxRunSeconds int
	// Owner names the node that makes and drives a box, as for a remote box
	// ([BoxServiceOptions.Owner]).
	Owner string
	// HostGrace is how long a running box may go untouched before its
	// helper ends it ([DefaultHostGrace] where zero).
	HostGrace time.Duration
	// API reaches the Kubernetes API of the cluster the engine runs in.
	API *kubeapi.Client
}

// KubeBoxes is the backend of the [Kubernetes] cell.
type KubeBoxes struct {
	opts  KubeBoxesOptions
	api   *kubeapi.Client
	owner string // the label value naming opts.Owner
	uses  KubeUses

	mu      sync.Mutex
	remotes map[string]kubeRemote
	// keeping is each seat's lock on its record ([KubeBoxes.lockSeat]).
	keeping map[uuid.UUID]chan struct{}
	// ungranted is when each seat's learned size was last not granted
	// ([KubeBoxes.noteUngranted]).
	ungranted map[uuid.UUID]time.Time
	// metricsSaid is the resource metrics API's state as the meter last said
	// it ([KubeBoxes.meterSamples]).
	metricsSaid string

	// boxURL is where a pod's helper is reached; a test points it at its own
	// listener. startBudget is [kubeStartBudget], a field for a test.
	boxURL      func(*kubeapi.Pod) string
	startBudget time.Duration
}

// kubeRemote is the protocol client of one box pod, by the pod's uid, with
// the seat the box is sized for and the most its helper said it used.
type kubeRemote struct {
	uid    string
	remote *BoxService
	seat   uuid.UUID
	used   coord.BoxUse
}

var _ Provider = (*KubeBoxes)(nil)

// ReachHelpersAt points k at each pod's helper through url rather than at the
// pod's address, for a suite whose helpers listen on loopback; it pins each
// helper's certificate as ever. Called before k makes or reaches a box.
func (k *KubeBoxes) ReachHelpersAt(url func(pod string) string) {
	k.boxURL = func(p *kubeapi.Pod) string { return url(p.Metadata.Name) }
}

// NewKubeBoxes validates the options and reaches the cluster's API.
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
	case opts.API == nil:
		return nil, errors.New("sandbox: a kubernetes box needs the Kubernetes API to reach")
	}
	if opts.HostGrace <= 0 {
		opts.HostGrace = DefaultHostGrace
	}
	sum := sha256.Sum256([]byte(opts.Owner))
	uses := opts.Uses
	if uses == nil {
		uses = &kubeUseMemory{uses: map[uuid.UUID]coord.SeatBoxUse{},
			kubeMeterMemory: kubeMeterMemory{shards: map[int]coord.BoxMeterShard{}}}
	}
	return &KubeBoxes{
		opts: opts, api: opts.API, owner: hex.EncodeToString(sum[:16]), uses: uses, remotes: map[string]kubeRemote{},
		boxURL: func(p *kubeapi.Pod) string {
			return "https://" + net.JoinHostPort(p.Status.PodIP, strconv.Itoa(KubeBoxPort))
		},
		startBudget: kubeStartBudget,
	}, nil
}

// Create starts a pod for spec's run or check, sized for its seat, waits for
// its helper, and reaches the box over the protocol. A pod that does not come
// up is removed. A learned size the cluster does not grant is asked for once
// more at the default size, so a seat whose uses outgrew the namespace or its
// nodes still gets a box, and the seat's boxes start at the default for
// [kubeUngrantedFor].
func (k *KubeBoxes) Create(ctx context.Context, spec Spec) (Sandbox, error) {
	if spec.Placement != Kubernetes {
		return nil, fmt.Errorf("sandbox: the kubernetes backend makes boxes in the %q cell, not %q",
			Kubernetes, spec.Placement)
	}
	if refused := refuseHostLogin(spec, "a kubernetes box"); refused != nil {
		return nil, refused
	}
	seat := kubeSeat(spec)
	size := k.sizeFor(ctx, seat)
	box, err := k.start(ctx, spec, seat, size)
	var refused notGranted
	if err == nil || size == k.opts.DefaultSize || !errors.As(err, &refused) {
		return box, err
	}
	log.WarnContext(ctx, "kubernetes_box_size_not_granted", "seat", seat.String(),
		"cpu_millicores", size.CPUMillicores, "memory_mib", size.MemoryMiB, "error", err.Error(),
		"detail", "the box is asked for once more at the default size, and the seat's boxes start at it for an hour")
	k.noteUngranted(seat)
	box, err = k.start(ctx, spec, seat, k.opts.DefaultSize)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the cluster did not grant the box at its seat's learned size of %dm CPU "+
			"and %d MiB (%v), and at the default size: %w", size.CPUMillicores, size.MemoryMiB, refused.err, err)
	}
	return box, nil
}

// start makes one box for spec at size, as [KubeBoxes.Create] says.
func (k *KubeBoxes) start(ctx context.Context, spec Spec, seat uuid.UUID, size KubeSize) (_ Sandbox, err error) {
	name, token, err := kubeBoxSecrets()
	if err != nil {
		return nil, err
	}
	certPEM, keyPEM, err := kubeBoxCert(name, time.Duration(k.opts.MaxRunSeconds)*time.Second)
	if err != nil {
		return nil, err
	}
	create, err := json.Marshal(leasedCreate(k.opts.Owner, k.opts.HostGrace, spec))
	if err != nil {
		return nil, fmt.Errorf("sandbox: encoding the box: %w", err)
	}
	made, err := k.api.CreatePod(ctx, k.opts.Namespace, k.pod(name, spec, seat, size))
	if err != nil {
		return nil, k.createRefusal(ctx, err)
	}
	defer func() {
		if err != nil {
			cleanup := context.WithoutCancel(ctx)
			if counted := k.countEndOf(cleanup, name); counted != nil {
				log.Warn("kubernetes_box_end_not_counted", "sandbox_id", name, "error", counted.Error())
			}
			k.remove(cleanup, name, made.Metadata.UID)
		}
	}()
	immutable := true
	if _, err = k.api.CreateSecret(ctx, k.opts.Namespace, &kubeapi.Secret{
		Metadata: kubeapi.ObjectMeta{
			Name: name, Labels: k.labels(spec),
			OwnerReferences: []kubeapi.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: name, UID: made.Metadata.UID}},
		},
		Type: "Opaque", Immutable: &immutable,
		Data: map[string][]byte{
			KubeBoxCreate: create, KubeBoxToken: []byte(token), KubeBoxCert: certPEM, KubeBoxKey: keyPEM,
		},
	}); err != nil {
		return nil, kubeRefusal(ctx, "store the box's Secret", err)
	}
	ready, err := k.awaitReady(ctx, made)
	if err != nil {
		return nil, err
	}
	remote, err := k.remoteFor(ready, token, certPEM)
	if err != nil {
		return nil, err
	}
	box, usage, err := remote.attach(ctx, name)
	if err != nil {
		return nil, err
	}
	k.saw(name, usage)
	return k.boxOf(box, ready), nil
}

// Connect reaches a box by id, resuming it where it is paused.
func (k *KubeBoxes) Connect(ctx context.Context, sandboxID string) (Sandbox, error) {
	remote, pod, err := k.reach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	box, err := remote.Connect(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	return k.boxOf(box, pod), nil
}

// Attach reaches a box by id without resuming it, keeping what its helper
// says it has used: every poll of a running run attaches.
func (k *KubeBoxes) Attach(ctx context.Context, sandboxID string) (Sandbox, error) {
	remote, pod, err := k.reach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	box, usage, err := remote.attach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	k.saw(sandboxID, usage)
	return k.boxOf(box, pod), nil
}

// boxOf is the box the protocol reached in pod, as the API server held it.
func (k *KubeBoxes) boxOf(box Sandbox, pod *kubeapi.Pod) *kubeBox {
	return &kubeBox{remoteBox: box.(*remoteBox), boxes: k, nodeNetwork: pod.Spec.HostNetwork}
}

// Kill deletes a box's pod without resuming it; its Secret goes with it. One
// already gone is no error. What the box used, read once more, is kept for its
// seat first.
func (k *KubeBoxes) Kill(ctx context.Context, sandboxID string) error {
	if !kubeBoxID.MatchString(sandboxID) {
		return nil
	}
	k.mu.Lock()
	held, ok := k.remotes[sandboxID]
	k.mu.Unlock()
	if ok && held.seat != uuid.Nil {
		bounded, cancel := context.WithTimeout(ctx, kubeUseReadBudget)
		if answer, err := held.remote.read(bounded, sandboxID); err == nil {
			held.used = mostOf(held.used, kubeUseOf(answer.Usage))
		}
		cancel()
		k.keepUse(ctx, held.seat, held.used)
	}
	// COUNTED TO NOW BEFORE IT GOES. A kill stops a box all the same where
	// the count fails: the meter has counted it to its last pass.
	if err := k.countEndOf(ctx, sandboxID); err != nil {
		log.WarnContext(ctx, "kubernetes_box_end_not_counted", "sandbox_id", sandboxID, "error", err.Error())
	}
	k.forget(sandboxID)
	if err := k.api.DeletePod(ctx, k.opts.Namespace, sandboxID, ""); err != nil {
		return kubeRefusal(ctx, "delete the box's pod", err)
	}
	return nil
}

// RunBoxes lists the box pods this node made for a run, for its host's sweep
// ([Manager.HostBoxes]).
func (k *KubeBoxes) RunBoxes(ctx context.Context) ([]HostBox, error) {
	pods, err := k.list(ctx, "run")
	if err != nil {
		return nil, err
	}
	out := make([]HostBox, 0, len(pods))
	for _, p := range pods {
		if turn := p.Metadata.Annotations[kubeAnnotateTurn]; turn != "" {
			out = append(out, HostBox{SandboxID: p.Metadata.Name, TurnID: turn, Placement: Kubernetes})
		}
	}
	return out, nil
}

// CheckBoxes lists the box pods this node made for a check attempt.
func (k *KubeBoxes) CheckBoxes(ctx context.Context) ([]CheckBox, error) {
	pods, err := k.list(ctx, "check")
	if err != nil {
		return nil, err
	}
	out := make([]CheckBox, 0, len(pods))
	for _, p := range pods {
		if check := p.Metadata.Annotations[kubeAnnotateCheck]; check != "" {
			out = append(out, CheckBox{SandboxID: p.Metadata.Name, Check: check, Placement: Kubernetes})
		}
	}
	return out, nil
}

func (k *KubeBoxes) list(ctx context.Context, purpose string) ([]kubeapi.Pod, error) {
	selector := kubeLabelManagedBy + "=crewlet," + kubeLabelComponent + "=box," +
		kubeLabelOwner + "=" + k.owner + "," + kubeLabelFor + "=" + purpose
	pods, err := k.api.ListPods(ctx, k.opts.Namespace, selector)
	if err != nil {
		return nil, kubeRefusal(ctx, "list the boxes' pods", err)
	}
	out := pods[:0]
	for _, p := range pods {
		// A deleting pod is a box already gone, which a sweep would
		// otherwise delete again until its containers stop.
		if kubeBoxID.MatchString(p.Metadata.Name) && p.Metadata.DeletionTimestamp == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// reach is the protocol client of a box pod this node made and that still
// runs, and the pod as just read; any other id is a box that is gone. A pod
// that ended is deleted at once, so its Secret goes with it.
func (k *KubeBoxes) reach(ctx context.Context, id string) (*BoxService, *kubeapi.Pod, error) {
	if !kubeBoxID.MatchString(id) {
		return nil, nil, boxGone{fmt.Errorf("sandbox: %q is no kubernetes box's id", id)}
	}
	pod, at, err := k.api.GetPodAt(ctx, k.opts.Namespace, id)
	switch {
	case kubeapi.IsNotFound(err):
		k.forget(id)
		return nil, nil, boxGone{errors.New("sandbox: the box's pod is gone")}
	case err != nil:
		return nil, nil, kubeRefusal(ctx, "read the box's pod", err)
	case pod.Metadata.Labels[kubeLabelOwner] != k.owner:
		return nil, nil, boxGone{errors.New("sandbox: the box's pod belongs to another node")}
	case podEnded(pod):
		k.ended(ctx, pod, at)
		if podOutOfMemory(pod) {
			return nil, nil, outOfMemory{fmt.Errorf("sandbox: the box's pod ended: %s", k.podEndSaid(pod))}
		}
		return nil, nil, boxGone{fmt.Errorf("sandbox: the box's pod ended (%s)", k.podEndSaid(pod))}
	}
	k.mu.Lock()
	held, ok := k.remotes[id]
	k.mu.Unlock()
	if ok && held.uid == pod.Metadata.UID {
		return held.remote, pod, nil
	}
	secret, err := k.api.GetSecret(ctx, k.opts.Namespace, id)
	switch {
	case kubeapi.IsNotFound(err):
		return nil, nil, boxGone{errors.New("sandbox: the box's Secret is gone")}
	case err != nil:
		return nil, nil, kubeRefusal(ctx, "read the box's Secret", err)
	}
	remote, err := k.remoteFor(pod, string(secret.Data[KubeBoxToken]), secret.Data[KubeBoxCert])
	return remote, pod, err
}

// ended counts a box whose pod ended to its end, keeps what it used, once, and
// deletes the pod. The kernel ending it for its memory says it used all of its
// ceiling, which is kept even where nothing was read of it before.
func (k *KubeBoxes) ended(ctx context.Context, pod *kubeapi.Pod, at time.Time) {
	id, uid := pod.Metadata.Name, pod.Metadata.UID
	// COUNTED IN FULL BEFORE IT GOES: a pod whose end could not be counted
	// is kept, its use with it, and both are done when it is next reached.
	if err := k.countEnd(ctx, pod, at); err != nil {
		log.WarnContext(ctx, "kubernetes_box_end_not_counted", "sandbox_id", id, "error", err.Error(),
			"detail", "the ended pod is kept until its end is counted")
		return
	}
	k.mu.Lock()
	held, ok := k.remotes[id]
	k.mu.Unlock()
	whole := coord.BoxUse{MemoryMiB: int64(k.opts.Ceiling.MemoryMiB)}
	switch {
	case ok && held.uid == uid && podOutOfMemory(pod):
		k.keepUse(ctx, held.seat, mostOf(held.used, whole))
	case ok && held.uid == uid:
		k.keepUse(ctx, held.seat, held.used)
	case podOutOfMemory(pod) && pod.Metadata.DeletionTimestamp == nil:
		// Not deleting yet, so no sight of it kept this before.
		seat, _ := uuid.Parse(pod.Metadata.Annotations[kubeAnnotateSeat])
		k.keepUse(ctx, seat, whole)
	}
	k.remove(ctx, id, uid)
}

// remoteFor is the protocol client of pod's helper, trusting its certificate
// alone, under the pod's name.
func (k *KubeBoxes) remoteFor(pod *kubeapi.Pod, token string, certPEM []byte) (*BoxService, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		return nil, Because(WhyProviderUnavailable, errors.New("sandbox: the box's Secret holds no certificate"))
	}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: roots, ServerName: pod.Metadata.Name, MinVersion: tls.VersionTLS13},
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	remote, err := NewBoxService(BoxServiceOptions{
		URL: k.boxURL(pod), Token: token, Owner: k.opts.Owner, HostGrace: k.opts.HostGrace,
		Client: &http.Client{Transport: transport},
	})
	if err != nil {
		return nil, Because(WhyProviderUnavailable, err)
	}
	seat, _ := uuid.Parse(pod.Metadata.Annotations[kubeAnnotateSeat])
	k.mu.Lock()
	k.remotes[pod.Metadata.Name] = kubeRemote{uid: pod.Metadata.UID, remote: remote, seat: seat}
	k.mu.Unlock()
	return remote, nil
}

func (k *KubeBoxes) forget(id string) {
	k.mu.Lock()
	if held, ok := k.remotes[id]; ok {
		held.remote.client.CloseIdleConnections()
		delete(k.remotes, id)
	}
	k.mu.Unlock()
}

// remove deletes a pod a create gave up on, logged where it stays.
func (k *KubeBoxes) remove(ctx context.Context, name, uid string) {
	k.forget(name)
	if err := k.api.DeletePod(ctx, k.opts.Namespace, name, uid); err != nil {
		log.Warn("kubernetes_box_not_removed", "sandbox_id", name, "error", err.Error())
	}
}

// awaitReady watches pod until its helper is ready, bounded by the start
// budget. A pod that ended, was deleted or cannot start as written is
// refused at once.
func (k *KubeBoxes) awaitReady(ctx context.Context, pod *kubeapi.Pod) (*kubeapi.Pod, error) {
	bounded, cancel := context.WithTimeout(ctx, k.startBudget)
	defer cancel()
	name, last := pod.Metadata.Name, pod
	var err error
	for {
		switch {
		case podReady(last):
			return last, nil
		case podStuck(last) != "":
			return nil, Because(WhyConfiguration, fmt.Errorf("sandbox: the box's pod cannot start: %s; check "+
				"providers.sandbox.kubernetes", podStuck(last)))
		case podEnded(last):
			return nil, Because(WhyProviderUnavailable,
				fmt.Errorf("sandbox: the box's pod ended before it was ready (%s)", k.podEndSaid(last)))
		case kubeapi.IsNotFound(err):
			return nil, Because(WhyProviderUnavailable, errors.New("sandbox: the box's pod was deleted before it was ready"))
		case cancelledBy(ctx):
			return nil, ctx.Err()
		case bounded.Err() != nil:
			late := Because(WhyProviderUnavailable, fmt.Errorf("sandbox: the box's pod was not ready within %s (%s)",
				k.startBudget, podWaitSaid(last)))
			if podUnscheduled(last) {
				return nil, notGranted{late}
			}
			return nil, late
		case kubeapi.IsReason(err, kubeapi.ReasonExpired) || kubeapi.IsReason(err, kubeapi.ReasonGone):
			// The watch's version is too old: read the pod again, and decide
			// on what it says before watching from there.
			fresh, rerr := k.api.GetPod(bounded, k.opts.Namespace, name)
			if rerr != nil && !kubeapi.IsNotFound(rerr) {
				return nil, kubeRefusal(ctx, "read the box's pod", rerr)
			}
			if fresh != nil {
				last = fresh
			}
			err = rerr
			continue
		case err != nil:
			return nil, kubeRefusal(ctx, "watch the box's pod", err)
		}
		var seen *kubeapi.Pod
		seen, err = k.api.WatchPod(bounded, k.opts.Namespace, name, last.Metadata.ResourceVersion,
			func(p *kubeapi.Pod) bool { return podReady(p) || podEnded(p) || podStuck(p) != "" })
		if seen != nil {
			last = seen
		}
	}
}

// pod is the box pod named name for spec, sized size for seat, as
// docs/reference/box-pods.md in the operator writes it.
func (k *KubeBoxes) pod(name string, spec Spec, seat uuid.UUID, size KubeSize) *kubeapi.Pod {
	yes, no := true, false
	user := int64(KubeBoxUser)
	deadline := int64(k.opts.MaxRunSeconds)
	grace := int64(10)
	mode := int32(0o440)
	annotations := map[string]string{kubeLabelOwner: k.opts.Owner}
	if spec.Check != "" {
		annotations[kubeAnnotateCheck] = spec.Check
	} else {
		annotations[kubeAnnotateTurn] = spec.TurnID
	}
	if seat != uuid.Nil {
		annotations[kubeAnnotateSeat] = seat.String()
	}
	empty := func(name string) kubeapi.Volume {
		return kubeapi.Volume{Name: name, EmptyDir: &kubeapi.EmptyDirVolumeSource{}}
	}
	return &kubeapi.Pod{
		Metadata: kubeapi.ObjectMeta{
			Name: name, Labels: k.labels(spec), Annotations: annotations,
		},
		Spec: kubeapi.PodSpec{
			RuntimeClassName: k.opts.RuntimeClass, NodeSelector: k.opts.NodeSelector, Tolerations: k.opts.Tolerations,
			ActiveDeadlineSeconds: &deadline, RestartPolicy: "Never",
			AutomountServiceAccountToken: &no, EnableServiceLinks: &no, ShareProcessNamespace: &yes,
			TerminationGracePeriodSeconds: &grace,
			SecurityContext: &kubeapi.PodSecurityContext{
				RunAsNonRoot: &yes, RunAsUser: &user, RunAsGroup: &user, FSGroup: &user,
				SeccompProfile: &kubeapi.SeccompProfile{Type: "RuntimeDefault"},
			},
			Containers: []kubeapi.Container{{
				Name: "box", Image: k.opts.Image, Command: []string{"crewlet", "box-serve"},
				Ports: []kubeapi.ContainerPort{{Name: "box", ContainerPort: KubeBoxPort, Protocol: "TCP"}},
				Resources: kubeapi.Resources{
					Requests: kubeQuantities(size),
					Limits:   kubeQuantities(k.opts.Ceiling),
				},
				SecurityContext: &kubeapi.SecurityContext{
					AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
					Capabilities: &kubeapi.Capabilities{Drop: []string{"ALL"}},
				},
				VolumeMounts: []kubeapi.VolumeMount{
					{Name: "run", MountPath: KubeBoxDir, ReadOnly: true},
					{Name: "home", MountPath: "/home/user"},
					{Name: "tmp", MountPath: "/tmp"},
					{Name: "state", MountPath: KubeBoxStateDir},
				},
				ReadinessProbe: &kubeapi.Probe{
					TCPSocket: &kubeapi.TCPSocketAction{Port: KubeBoxPort}, PeriodSeconds: 1,
				},
			}},
			Volumes: []kubeapi.Volume{
				{Name: "run", Secret: &kubeapi.SecretVolumeSource{SecretName: name, DefaultMode: &mode}},
				empty("home"), empty("tmp"), empty("state"),
			},
		},
	}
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

func (k *KubeBoxes) labels(spec Spec) map[string]string {
	purpose := "run"
	if spec.Check != "" {
		purpose = "check"
	}
	return map[string]string{
		kubeLabelManagedBy: "crewlet", kubeLabelComponent: "box", kubeLabelOwner: k.owner, kubeLabelFor: purpose,
	}
}

func kubeQuantities(s KubeSize) map[string]string {
	return map[string]string{"cpu": strconv.Itoa(s.CPUMillicores) + "m", "memory": strconv.Itoa(s.MemoryMiB) + "Mi"}
}

// notGranted is a box the cluster did not grant at the size it asked for: a
// quota with no room for it, or no node that took its pod within the start
// budget.
type notGranted struct{ err error }

func (e notGranted) Error() string { return e.err.Error() }
func (e notGranted) Unwrap() error { return e.err }

// createRefusal classes a refused pod create. A quota with no room holds the
// run until a box ends; a reached ceiling holds it too, naming the ceiling,
// since the operator opens the quota again once the ceiling moves.
func (k *KubeBoxes) createRefusal(ctx context.Context, err error) error {
	if !kubeapi.QuotaExceeded(err) {
		return kubeRefusal(ctx, "create the box's pod", err)
	}
	if reached := k.ceilingsReached(ctx); reached != "" {
		return Because(WhyProviderUnavailable, noRoom{fmt.Errorf("sandbox: the company's box ceiling is reached "+
			"(%s): no box starts until it moves", reached)})
	}
	return notGranted{Because(WhyProviderUnavailable, noRoom{fmt.Errorf("sandbox: the boxes namespace %s has no "+
		"room for another box now: the run waits for a box to end", k.opts.Namespace)})}
}

// Room asks whether the boxes namespace has room for another box now without
// making one: a box pod's create as a dry run, which the API server's
// admission, quota among it, answers as it would the create, refused as
// Create's would be ([ErrNoRoom] where the quota is full or closed).
func (k *KubeBoxes) Room(ctx context.Context) error {
	name, _, err := kubeBoxSecrets()
	if err != nil {
		return err
	}
	spec := Spec{Placement: Kubernetes, Check: "room"}
	seat := kubeSeat(spec)
	if err := k.api.DryRunPod(ctx, k.opts.Namespace, k.pod(name, spec, seat, k.sizeFor(ctx, seat))); err != nil {
		return k.createRefusal(ctx, err)
	}
	return nil
}

// kubeLimits is the operator's ConfigMap of the namespace's ceilings.
type kubeLimits struct {
	Closed   bool `json:"closed"`
	Ceilings []struct {
		Name      string `json:"name"`
		Limit     string `json:"limit"`
		Spent     string `json:"spent"`
		Committed string `json:"committed"`
		Reached   bool   `json:"reached"`
	} `json:"ceilings"`
}

// ceilingsReached names the reached ceilings, or "" where none is or the
// ConfigMap cannot be read: the quota's own refusal then stands.
func (k *KubeBoxes) ceilingsReached(ctx context.Context) string {
	cm, err := k.api.GetConfigMap(ctx, k.opts.Namespace, KubeLimitsConfigMap)
	if err != nil {
		return ""
	}
	var limits kubeLimits
	if json.Unmarshal([]byte(cm.Data[kubeLimitsKey]), &limits) != nil || !limits.Closed {
		return ""
	}
	var said []string
	for _, c := range limits.Ceilings {
		if c.Reached {
			said = append(said, fmt.Sprintf("%s: %s spent and %s committed of %s",
				kubeWord(c.Name), kubeWord(c.Spent), kubeWord(c.Committed), kubeWord(c.Limit)))
		}
	}
	if len(said) == 0 {
		return "the operator closed the quota"
	}
	return strings.Join(said, "; ")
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
	var status *kubeapi.Status
	if !errors.As(err, &status) {
		return unanswered(ctx, fmt.Errorf("sandbox: the Kubernetes API did not %s: %w", what, err))
	}
	wrapped := fmt.Errorf("sandbox: the Kubernetes API refused to %s: %w", what, err)
	if status.Code == http.StatusTooManyRequests || status.Code >= 500 || status.Code == http.StatusConflict {
		return Because(WhyProviderUnavailable, wrapped)
	}
	return Because(WhyConfiguration, wrapped)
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

func podReady(p *kubeapi.Pod) bool {
	if p.Status.Phase != kubeapi.PodRunning || p.Status.PodIP == "" || p.Metadata.DeletionTimestamp != nil {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func podEnded(p *kubeapi.Pod) bool {
	return p.Status.Phase == kubeapi.PodSucceeded || p.Status.Phase == kubeapi.PodFailed ||
		p.Metadata.DeletionTimestamp != nil
}

// podStuck is why p can never start as written, or "".
func podStuck(p *kubeapi.Pod) string {
	for _, c := range p.Status.Containers {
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
func podOutOfMemory(p *kubeapi.Pod) bool {
	for _, c := range p.Status.Containers {
		if t := c.State.Terminated; t != nil && t.Reason == "OOMKilled" {
			return true
		}
	}
	return false
}

// podEndSaid is why p ended: its memory ceiling first, which a deletion that
// follows must not hide.
func (k *KubeBoxes) podEndSaid(p *kubeapi.Pod) string {
	switch {
	case podOutOfMemory(p):
		return fmt.Sprintf("the box reached its memory ceiling of %d MiB (providers.sandbox.kubernetes.ceiling) "+
			"and the kernel ended it", k.opts.Ceiling.MemoryMiB)
	case p.Metadata.DeletionTimestamp != nil:
		return "deleted"
	case p.Status.Reason != "":
		return kubeWord(p.Status.Reason)
	}
	for _, c := range p.Status.Containers {
		if t := c.State.Terminated; t != nil {
			return fmt.Sprintf("%s, exit %d", kubeWord(t.Reason), t.ExitCode)
		}
	}
	return strings.ToLower(p.Status.Phase)
}

func podWaitSaid(p *kubeapi.Pod) string {
	for _, c := range p.Status.Containers {
		if w := c.State.Waiting; w != nil && w.Reason != "" {
			return "its container waits: " + kubeWord(w.Reason)
		}
	}
	if podUnscheduled(p) {
		return "no node took it"
	}
	return "phase " + kubeWord(p.Status.Phase)
}

// podUnscheduled reports whether the scheduler has said no node takes p.
func podUnscheduled(p *kubeapi.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status != "True" {
			return true
		}
	}
	return false
}

// kubeBoxSecrets are a new box's name and the token its helper knows the
// engine by.
func kubeBoxSecrets() (name, token string, err error) {
	var id [6]byte
	var secret [32]byte
	if _, err = rand.Read(id[:]); err == nil {
		_, err = rand.Read(secret[:])
	}
	if err != nil {
		return "", "", fmt.Errorf("sandbox: drawing a box's name and token: %w", err)
	}
	return "box-" + hex.EncodeToString(id[:]), hex.EncodeToString(secret[:]), nil
}

// kubeBoxCert is a self-signed certificate for the helper of the box named
// name, valid past the box's hard time limit, and its key.
func kubeBoxCert(name string, life time.Duration) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: making a box's key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: making a box's certificate: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(life + time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: making a box's certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: encoding a box's key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

// kubeBox is a remote box whose Close deletes its pod. nodeNetwork is its
// pod's hostNetwork as the API server held it when the box was reached.
type kubeBox struct {
	*remoteBox
	boxes       *KubeBoxes
	nodeNetwork bool
}

// SharesNodeNetwork reports whether the box's pod shares its node's network
// namespace, which a seat's browser never runs in (ADR-0196). A pod's spec
// cannot change, so the read that reached the box answers for its life.
func (b *kubeBox) SharesNodeNetwork() bool { return b.nodeNetwork }

// Close deletes the box's pod; the helper ends the box's processes as the
// pod stops.
func (b *kubeBox) Close(ctx context.Context) error { return b.boxes.Kill(ctx, b.id) }
