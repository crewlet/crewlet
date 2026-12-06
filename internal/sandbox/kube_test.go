package sandbox_test

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

const kubeNamespace = "acme-box"

// kubeFixture is a stand-in API server whose box pods each get a real helper
// ([boxserve.One] over a direct local backend), served over TLS with the
// certificate the engine put in the box's Secret, and the engine's kubernetes
// backend pointed at both.
type kubeFixture struct {
	api   *kubeapitest.Server
	boxes *sandbox.KubeBoxes

	mu      sync.Mutex
	helpers map[string]string
	ones    map[string]*boxserve.One
	// start decides what a pod does once its Secret exists; nil starts its
	// helper and marks it ready.
	start func(pod kubeapi.Pod, secret kubeapi.Secret)
	// finalizers are what an engine built by [kubeFixture.engine] sets.
	finalizers []string
}

func newKube(t *testing.T) *kubeFixture {
	t.Helper()
	f := &kubeFixture{api: kubeapitest.New(t), helpers: map[string]string{}, ones: map[string]*boxserve.One{}}
	f.api.OnSecret = func(pod kubeapi.Pod, secret kubeapi.Secret) {
		f.mu.Lock()
		start := f.start
		f.mu.Unlock()
		if start != nil {
			start(pod, secret)
			return
		}
		f.serve(t, pod, secret)
	}
	f.boxes = f.engine(t)
	return f
}

// engine is a kubernetes backend of a node, as a fresh engine builds it.
func (f *kubeFixture) engine(t *testing.T) *sandbox.KubeBoxes {
	t.Helper()
	boxes, err := sandbox.NewKubeBoxes(sandbox.KubeBoxesOptions{
		Namespace: kubeNamespace, Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		RuntimeClass: "gvisor", NodeSelector: map[string]string{"pool": "boxes"},
		Tolerations:   []kubeapi.Toleration{{Key: "boxes", Operator: "Exists", Effect: "NoSchedule"}},
		DefaultSize:   sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:       sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096},
		MaxRunSeconds: 3600, Owner: "f1eet/node-1", HostGrace: time.Minute, API: f.api.Client(t),
		Finalizers: f.finalizers,
	})
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	sandbox.ReachKubeBoxesAt(boxes, func(pod string) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.helpers[pod]
	}, time.Minute)
	return boxes
}

// serve starts the pod's helper from its Secret, as `crewlet box-serve` does,
// and marks the pod ready; a helper that cannot start ends its pod.
func (f *kubeFixture) serve(t *testing.T, pod kubeapi.Pod, secret kubeapi.Secret) {
	if !f.helper(t, pod, secret) {
		f.api.SetPod(pod.Metadata.Name, func(p *kubeapi.Pod) { p.Status.Phase = kubeapi.PodFailed })
	}
}

func (f *kubeFixture) helper(t *testing.T, pod kubeapi.Pod, secret kubeapi.Secret) bool {
	var req boxproto.CreateBox
	if err := json.Unmarshal(secret.Data[sandbox.KubeBoxCreate], &req); err != nil {
		t.Errorf("the box's %s: %v", sandbox.KubeBoxCreate, err)
		return false
	}
	cert, err := tls.X509KeyPair(secret.Data[sandbox.KubeBoxCert], secret.Data[sandbox.KubeBoxKey])
	if err != nil {
		t.Errorf("the box's certificate: %v", err)
		return false
	}
	dir := t.TempDir()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: filepath.Join(dir, "state"),
		Home: filepath.Join(dir, "home")})
	if err != nil {
		t.Errorf("NewLocal: %v", err)
		return false
	}
	one, err := boxserve.NewOne(t.Context(), local, pod.Metadata.Name, req, string(secret.Data[sandbox.KubeBoxToken]), nil)
	if err != nil {
		t.Errorf("NewOne: %v", err)
		return false
	}
	srv := httptest.NewUnstartedServer(one.Handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	f.mu.Lock()
	f.helpers[pod.Metadata.Name], f.ones[pod.Metadata.Name] = srv.URL, one
	f.mu.Unlock()
	f.api.Ready(pod.Metadata.Name, "127.0.0.1")
	return true
}

// A KUBERNETES BOX IS A POD THE ENGINE STARTS AND DRIVES OVER THE PROTOCOL: it
// runs commands and holds files at the protocol's home, its pod is written as
// the contract says (no credential in its spec, the run's environment in its
// Secret), its node lists it, and its Close deletes the pod and the Secret.
//
// Mutation: put the environment in the pod's spec, drop the deadline or the
// runtime class, or let Close leave the pod, and this fails.
func TestAKubernetesBoxIsAPodTheEngineDrivesOverTheProtocol(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1",
		Env: map[string]string{"API_KEY": "s3cret-value"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if box.Home() != boxproto.Home {
		t.Errorf("home %q, want the protocol's %q", box.Home(), boxproto.Home)
	}
	res, err := box.Exec(ctx, `printf %s "$API_KEY" > key && cat key`, sandbox.ExecOptions{})
	if err != nil || res.Stdout != "s3cret-value" {
		t.Fatalf("Exec = %+v, %v; want the run's environment echoed", res, err)
	}
	if err := box.WriteFile(ctx, boxproto.Home+"/note", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got, err := box.ReadFile(ctx, boxproto.Home+"/note"); err != nil || string(got) != "hello" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}

	pod, ok := f.api.Pod(box.ID())
	if !ok {
		t.Fatalf("no pod named %s", box.ID())
	}
	raw, _ := json.Marshal(pod.Spec)
	if strings.Contains(string(raw), "s3cret-value") {
		t.Errorf("the pod's spec holds the run's credential: %s", raw)
	}
	spec := pod.Spec
	c := spec.Containers[0]
	switch {
	case spec.RuntimeClassName != "gvisor" || spec.NodeSelector["pool"] != "boxes" || len(spec.Tolerations) != 1:
		t.Errorf("placement = %q %v %v", spec.RuntimeClassName, spec.NodeSelector, spec.Tolerations)
	case spec.ActiveDeadlineSeconds == nil || *spec.ActiveDeadlineSeconds != 3600:
		t.Errorf("activeDeadlineSeconds = %v, want 3600", spec.ActiveDeadlineSeconds)
	case spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken:
		t.Error("the box pod mounts a service account token")
	case c.Resources.Requests["cpu"] != "500m" || c.Resources.Limits["memory"] != "4096Mi":
		t.Errorf("resources = %+v, want the default size requested and the ceiling as limit", c.Resources)
	case c.SecurityContext == nil || c.SecurityContext.AllowPrivilegeEscalation == nil ||
		*c.SecurityContext.AllowPrivilegeEscalation:
		t.Error("the box's container may escalate its privileges")
	case pod.Metadata.Annotations["crewlet.ai/box-turn"] != "turn-1":
		t.Errorf("annotations = %v, want the turn named", pod.Metadata.Annotations)
	}
	secret, ok := f.api.Secret(box.ID())
	if !ok || len(secret.Metadata.OwnerReferences) != 1 || secret.Metadata.OwnerReferences[0].UID != pod.Metadata.UID ||
		!strings.Contains(string(secret.Data[sandbox.KubeBoxCreate]), "s3cret-value") {
		t.Errorf("the box's Secret = %+v, want the run's environment, owned by its pod", secret.Metadata)
	}

	listed, err := f.boxes.RunBoxes(ctx)
	if err != nil || len(listed) != 1 || listed[0].SandboxID != box.ID() || listed[0].TurnID != "turn-1" ||
		listed[0].Placement != sandbox.Kubernetes {
		t.Errorf("RunBoxes = %+v, %v; want the box and its turn", listed, err)
	}
	if checks, err := f.boxes.CheckBoxes(ctx); err != nil || len(checks) != 0 {
		t.Errorf("CheckBoxes = %+v, %v; want none", checks, err)
	}

	if err := box.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, ok := f.api.Pod(box.ID()); ok {
		t.Error("Close left the box's pod")
	}
	if _, ok := f.api.Secret(box.ID()); ok {
		t.Error("Close left the box's Secret")
	}
	if _, err := f.boxes.Connect(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Connect after Close = %v, want the box gone", err)
	}
}

// A BOX POD CARRIES THE FINALIZERS IT IS GIVEN, and the engine removes none:
// a closed box's pod stays deleting, read as gone, until their owner releases
// it, and only then do the pod and its Secret go.
//
// Mutation: drop the finalizers from the pod, or read a deleting pod as
// running, and this fails.
func TestABoxPodCarriesItsFinalizersAndIsGoneWhileTheyHoldIt(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.finalizers = []string{"meter.example.com/usage"}
	f.boxes = f.engine(t)
	ctx := t.Context()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-f"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if pod, _ := f.api.Pod(box.ID()); !slices.Equal(pod.Metadata.Finalizers, f.finalizers) {
		t.Fatalf("the pod's finalizers = %v, want %v", pod.Metadata.Finalizers, f.finalizers)
	}
	if err := box.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	pod, held := f.api.Pod(box.ID())
	if !held || pod.Metadata.DeletionTimestamp == nil || !slices.Equal(pod.Metadata.Finalizers, f.finalizers) {
		t.Fatalf("after Close the pod is %+v (held %v), want it deleting with its finalizers", pod.Metadata, held)
	}
	if _, err := f.engine(t).Attach(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of a deleting pod = %v, want gone", err)
	}
	f.api.Release(box.ID())
	if _, held := f.api.Pod(box.ID()); held {
		t.Error("the released pod is still held")
	}
	if _, held := f.api.Secret(box.ID()); held {
		t.Error("the released pod's Secret is still held")
	}
}

// A NEW ENGINE FINDS ITS BOXES AGAIN: a backend with nothing in memory reaches
// a running box by its id, through the token and certificate its Secret
// holds, and a box whose pod ended is gone.
//
// Mutation: cache the client without reading the Secret, or read an ended pod
// as running, and this fails.
func TestANewEngineFindsItsBoxesAgainAndAnEndedPodIsGone(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	again := f.engine(t)
	found, err := again.Connect(ctx, box.ID())
	if err != nil {
		t.Fatalf("Connect from a new engine: %v", err)
	}
	if res, err := found.Exec(ctx, "echo again", sandbox.ExecOptions{}); err != nil || res.Stdout != "again\n" {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	if _, err := again.Attach(ctx, "box-000000000000"); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of a box no pod holds = %v, want gone", err)
	}
	f.api.SetPod(box.ID(), func(p *kubeapi.Pod) {
		p.Status.Phase, p.Status.Reason = kubeapi.PodFailed, kubeapi.ReasonDeadlineExceeded
	})
	if _, err := again.Attach(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of a pod its deadline ended = %v, want gone", err)
	}
	if _, held := f.api.Pod(box.ID()); held {
		t.Error("the ended pod is still held, want it deleted when the engine saw it ended")
	}
	if _, held := f.api.Secret(box.ID()); held {
		t.Error("the ended pod's Secret is still held, want it gone with its pod")
	}
	if err := again.Kill(ctx, box.ID()); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if err := again.Kill(ctx, box.ID()); err != nil {
		t.Errorf("Kill of a box already gone = %v, want no error", err)
	}
}

// A FULL QUOTA HOLDS THE RUN, AND A REACHED CEILING SAYS WHICH: both wait,
// since the quota reopens as a box ends or the ceiling moves, and neither
// leaves a pod behind.
//
// Mutation: class the quota's refusal as configuration, or drop the
// ceiling's name, and this fails.
func TestAFullQuotaHoldsTheRunAndAReachedCeilingSaysWhich(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.api.Quota = 0
	ctx := t.Context()
	_, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-3"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("Create past the quota = %v (%s), want a wait for room", err, why)
	}
	f.api.SetConfigMap(sandbox.KubeLimitsConfigMap, map[string]string{"limits.json": `{"closed":true,` +
		`"ceilings":[{"name":"box-hours","limit":"100","spent":"98","committed":"3","reached":true}]}`})
	_, err = f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-3"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable ||
		!strings.Contains(err.Error(), "box-hours: 98 spent and 3 committed of 100") {
		t.Fatalf("Create past a reached ceiling = %v (%s), want the ceiling named", err, why)
	}
	if pods := f.api.Pods(); len(pods) != 0 {
		t.Errorf("a refused create left pods %v", pods)
	}
}

// A POD THAT CANNOT START AS WRITTEN IS REFUSED AT ONCE AND REMOVED, and a
// login file of the engine host is refused before any pod is made.
//
// Mutation: wait out the start budget on an invalid image, or keep the pod,
// and this fails.
func TestAPodThatCannotStartIsRefusedAndRemoved(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.start = func(pod kubeapi.Pod, _ kubeapi.Secret) {
		f.api.SetPod(pod.Metadata.Name, func(p *kubeapi.Pod) {
			p.Status.Containers = []kubeapi.ContainerStatus{{Name: "box",
				State: kubeapi.ContainerState{Waiting: &kubeapi.ContainerWaiting{Reason: "InvalidImageName"}}}}
		})
	}
	ctx := t.Context()
	_, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, Check: "check-1"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), "InvalidImageName") {
		t.Fatalf("Create with an invalid image = %v (%s), want a configuration refusal naming it", err, why)
	}
	if pods := f.api.Pods(); len(pods) != 0 {
		t.Errorf("the refused pod was kept: %v", pods)
	}
	_, err = f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-4",
		CredentialFiles: map[string]string{"/home/user/.login": "/engine/login"}})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
		t.Errorf("Create with a host login = %v, want a configuration refusal", err)
	}
}
