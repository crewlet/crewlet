package sandbox_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

const kubeNamespace = "acme-box"

// kubeFixture is a stand-in API server whose box pods each get a real helper
// (kubetest.Helpers over a direct local backend), and the engine's kubernetes
// backend pointed at both.
type kubeFixture struct {
	api     *kubeapitest.Server
	boxes   *sandbox.KubeBoxes
	helpers *kubetest.Helpers

	mu sync.Mutex
	// start decides what a pod does once its Secret exists; nil starts its
	// helper and marks it ready.
	start func(pod kubeapi.Pod, secret kubeapi.Secret)
	// finalizers are what an engine built by [kubeFixture.engine] sets, and
	// budget its start budget (a minute where zero).
	finalizers []string
	budget     time.Duration
	// uses is the fleet's store every engine of the fixture keeps its boxes'
	// uses in; what each pod's helper says its box used is on helpers.
	uses *memory.Fleet
}

func newKube(t *testing.T) *kubeFixture {
	t.Helper()
	f := &kubeFixture{api: kubeapitest.New(t), helpers: kubetest.New(), uses: memory.NewFleet()}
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
		Finalizers: f.finalizers, Uses: f.uses,
	})
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	budget := f.budget
	if budget == 0 {
		budget = time.Minute
	}
	sandbox.ReachKubeBoxesAt(boxes, f.helpers.URL, budget)
	return boxes
}

// serve starts the pod's helper over a direct local backend of its own.
func (f *kubeFixture) serve(t *testing.T, pod kubeapi.Pod, secret kubeapi.Secret) {
	dir := t.TempDir()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: filepath.Join(dir, "state"),
		Home: filepath.Join(dir, "home")})
	if err != nil {
		t.Errorf("NewLocal: %v", err)
		f.api.SetPod(pod.Metadata.Name, func(p *kubeapi.Pod) { p.Status.Phase = kubeapi.PodFailed })
		return
	}
	f.helpers.Serve(t, f.api, local, pod, secret)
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
// a closed box's pod stays deleting, read as gone and left out of the sweep's
// listing, until their owner releases it, and only then do the pod and its
// Secret go.
//
// Mutation: drop the finalizers from the pod, read a deleting pod as running,
// or list it for the sweep, and this fails.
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
	if listed, err := f.boxes.RunBoxes(ctx); err != nil || len(listed) != 0 {
		t.Errorf("RunBoxes while a finalizer holds the pod = %+v, %v; want none", listed, err)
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
// since the quota reopens as a box ends or the ceiling moves, both say the
// cell has no room (ErrNoRoom, which a check runner holds its check on), and
// neither leaves a pod behind.
//
// Mutation: class the quota's refusal as configuration, drop the ceiling's
// name, or leave either refusal unmarked as no room, and this fails.
func TestAFullQuotaHoldsTheRunAndAReachedCeilingSaysWhich(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.api.Quota = 0
	ctx := t.Context()
	_, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-3"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable || !strings.Contains(err.Error(), "no room") ||
		!errors.Is(err, sandbox.ErrNoRoom) {
		t.Fatalf("Create past the quota = %v (%s), want a wait for room", err, why)
	}
	f.api.SetConfigMap(sandbox.KubeLimitsConfigMap, map[string]string{"limits.json": `{"closed":true,` +
		`"ceilings":[{"name":"box-hours","limit":"100","spent":"98","committed":"3","reached":true}]}`})
	_, err = f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-3"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable ||
		!strings.Contains(err.Error(), "box-hours: 98 spent and 3 committed of 100") || !errors.Is(err, sandbox.ErrNoRoom) {
		t.Fatalf("Create past a reached ceiling = %v (%s), want the ceiling named", err, why)
	}
	if pods := f.api.Pods(); len(pods) != 0 {
		t.Errorf("a refused create left pods %v", pods)
	}
}

// A KUBERNETES CELL IS ASKED FOR ROOM WITHOUT A POD BEING MADE: the manager
// reads it as a cell that can run out of room, and its answer is a dry-run
// create's, so a full quota or a reached ceiling is ErrNoRoom as Create's
// refusal is, and no pod or Secret is left. A container cell cannot run out.
//
// Mutation: make a real pod to ask, or answer a full quota as room, and this
// fails.
func TestAKubernetesCellIsAskedForRoomWithoutAPodBeingMade(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	m, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Kubernetes: f.boxes,
			sandbox.Container: sandbox.NewFakeProvider()},
		DefaultPlacement: sandbox.Kubernetes,
		Runners:          map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if bounded, err := m.Room(ctx, sandbox.Kubernetes); !bounded || err != nil {
		t.Fatalf("Room with space = %t, %v; want a bounded cell with room", bounded, err)
	}
	if bounded, err := m.Room(ctx, sandbox.Container); bounded || err != nil {
		t.Errorf("Room of a container cell = %t, %v; want a cell that cannot run out", bounded, err)
	}
	f.api.SetQuota(0)
	if _, err := m.Room(ctx, sandbox.Kubernetes); !errors.Is(err, sandbox.ErrNoRoom) {
		t.Errorf("Room past the quota = %v, want ErrNoRoom", err)
	}
	f.api.SetConfigMap(sandbox.KubeLimitsConfigMap, map[string]string{"limits.json": `{"closed":true,` +
		`"ceilings":[{"name":"box-hours","limit":"100","spent":"98","committed":"3","reached":true}]}`})
	if _, err := m.Room(ctx, sandbox.Kubernetes); !errors.Is(err, sandbox.ErrNoRoom) ||
		!strings.Contains(err.Error(), "box-hours") {
		t.Errorf("Room past a reached ceiling = %v, want ErrNoRoom naming it", err)
	}
	if pods := f.api.Pods(); len(pods) != 0 || f.api.Refused() != 0 || f.api.DryRunsRefused() != 2 {
		t.Errorf("asking left pods %v and refused %d creates and %d dry runs, want no pod and two dry runs",
			pods, f.api.Refused(), f.api.DryRunsRefused())
	}
}

// A POD THAT CANNOT START AS WRITTEN IS REFUSED AT ONCE AND REMOVED, whether
// its container waits on what can never start or ended as the runtime failed
// to start it, and a login file of the engine host is refused before any pod
// is made.
//
// Mutation: wait out the start budget on an invalid image, read a container
// that could not start as a pod that ended, or keep the pod, and this fails.
func TestAPodThatCannotStartIsRefusedAndRemoved(t *testing.T) {
	t.Parallel()
	for reason, state := range map[string]func(*kubeapi.Pod){
		"InvalidImageName": func(p *kubeapi.Pod) {
			p.Status.Containers = []kubeapi.ContainerStatus{{Name: "box",
				State: kubeapi.ContainerState{Waiting: &kubeapi.ContainerWaiting{Reason: "InvalidImageName"}}}}
		},
		"StartError": func(p *kubeapi.Pod) {
			p.Status.Phase = kubeapi.PodFailed
			p.Status.Containers = []kubeapi.ContainerStatus{{Name: "box",
				State: kubeapi.ContainerState{Terminated: &kubeapi.ContainerTerminated{Reason: "StartError", ExitCode: 128}}}}
		},
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			f.start = func(pod kubeapi.Pod, _ kubeapi.Secret) { f.api.SetPod(pod.Metadata.Name, state) }
			_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, Check: "check-1"})
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), reason) {
				t.Fatalf("Create = %v (%s), want a configuration refusal naming %s", err, why, reason)
			}
			if pods := f.api.Pods(); len(pods) != 0 {
				t.Errorf("the refused pod was kept: %v", pods)
			}
		})
	}
	f := newKube(t)
	_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-4",
		CredentialFiles: map[string]string{"/home/user/.login": "/engine/login"}})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
		t.Errorf("Create with a host login = %v, want a configuration refusal", err)
	}
}

// A START THAT GOES WRONG HOLDS THE RUN OR REFUSES IT, AND LEAVES NO POD: a pod
// not ready within the start budget or deleted while it starts (seen on the
// watch, or on the read after a watch expired) is a provider that did not
// answer, a Secret the API refuses is configuration, and a watch that expired
// reads the pod again and goes on from what it says.
//
// Mutation: class a pod deleted behind an expired watch as configuration,
// watch again after a read that found the pod ready, or keep the pod of a
// start that failed, and this fails.
func TestAStartThatGoesWrongIsHeldOrRefusedAndLeavesNoPod(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		arm  func(*kubeFixture)
		why  sandbox.Why
		said string
	}{
		"not ready within the budget": {func(f *kubeFixture) {
			f.budget = 50 * time.Millisecond
			f.start = func(kubeapi.Pod, kubeapi.Secret) {}
		}, sandbox.WhyProviderUnavailable, "not ready within"},
		"deleted while it starts": {func(f *kubeFixture) {
			f.start = func(pod kubeapi.Pod, _ kubeapi.Secret) { f.api.Delete(pod.Metadata.Name) }
		}, sandbox.WhyProviderUnavailable, "deleted before it was ready"},
		"deleted behind an expired watch": {func(f *kubeFixture) {
			f.start = func(pod kubeapi.Pod, _ kubeapi.Secret) {
				f.api.ExpireWatches(1)
				f.api.Delete(pod.Metadata.Name)
			}
		}, sandbox.WhyProviderUnavailable, "deleted before it was ready"},
		"its Secret refused": {func(f *kubeFixture) { f.api.RefuseSecrets() },
			sandbox.WhyConfiguration, "refused to"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			c.arm(f)
			f.boxes = f.engine(t)
			_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-5"})
			if why, _ := sandbox.WhyOf(err); why != c.why || !strings.Contains(err.Error(), c.said) {
				t.Fatalf("Create = %v (%s), want %s saying %q", err, why, c.why, c.said)
			}
			if pods := f.api.Pods(); len(pods) != 0 {
				t.Errorf("the failed start left pods %v", pods)
			}
		})
	}
	t.Run("ready behind an expired watch", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		f.start = func(pod kubeapi.Pod, secret kubeapi.Secret) {
			f.serve(t, pod, secret)
			f.api.ExpireWatches(1)
		}
		box, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-6"})
		if err != nil {
			t.Fatalf("Create = %v, want the ready pod found on the read after the watch expired", err)
		}
		if n := f.api.Watches(); n != 1 {
			t.Errorf("the start watched %d times, want once: the read after the expired watch found the pod ready", n)
		}
		if err := box.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

// ANOTHER NODE'S POD AND ANOTHER POD'S CERTIFICATE ARE REFUSED: a pod labelled
// for another node is a box gone and off this node's listing, and a helper
// that answers with any certificate but its own pod's (a pod address reused
// by another box) is never trusted, nor sent the box's token.
//
// Mutation: drop the owner check from reach, or trust any certificate the
// pool holds without the pod's name, and this fails.
func TestAnotherNodesPodAndAnotherPodsCertificateAreRefused(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	mine, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-7"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	other, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-8"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	secret, _ := f.api.Secret(mine.ID())
	bearer := "Bearer " + string(secret.Data[sandbox.KubeBoxToken])
	f.helpers.Point(mine.ID(), f.helpers.URL(other.ID()))
	if _, err := f.engine(t).Attach(ctx, mine.ID()); err == nil {
		t.Fatal("Attach through another pod's helper succeeded, want its certificate refused")
	}
	if slices.Contains(f.helpers.Sent(other.ID()), bearer) {
		t.Error("the box's token was sent to another pod's helper")
	}

	f.api.SetPod(other.ID(), func(p *kubeapi.Pod) { p.Metadata.Labels["crewlet.ai/box-owner"] = "another-node" })
	if _, err := f.engine(t).Attach(ctx, other.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of another node's pod = %v, want gone", err)
	}
	listed, err := f.boxes.RunBoxes(ctx)
	if err != nil || len(listed) != 1 || listed[0].SandboxID != mine.ID() {
		t.Errorf("RunBoxes = %+v, %v; want this node's box alone", listed, err)
	}
}

// kubeEnsureReady is ensure's ready line for a box whose Chromium sandbox is
// waived, and kubeEnsureSeccomp a withheld one, as a pod's default seccomp
// profile refuses Chromium's own sandbox.
const (
	kubeEnsureReady = "crewlet-browser-ensure/1 ready helper=0123456789abcdef pin=0.0.86 node=22.23.5 " +
		"chromium=" + browser.ExpectedChromiumVersion + " build=expected sandbox=waived supervisor=started"
	kubeEnsureSeccomp = "crewlet-browser-ensure/1 withheld reason=chromium_sandbox_unavailable cause=seccomp"
)

// standInNode puts a node on box's login PATH that answers ensure's version
// probe as Node 22 and ensure itself with line, appending to ~/ensured each
// time ensure runs it. Written through the protocol, since the box's helper
// keeps the box's home where its command names cannot reach it.
func standInNode(t *testing.T, box sandbox.Sandbox, line string) {
	t.Helper()
	ctx := t.Context()
	for name, body := range map[string]string{
		".profile":    "PATH=\"$HOME/bin:$PATH\"\n",
		"bin/node":    "#!/bin/sh\n[ \"$1\" = -p ] && { echo 22.23.5; exit 0; }\necho ran >> \"$HOME/ensured\"\ncat \"$HOME/ensure.line\"\n",
		"ensure.line": line + "\n",
	} {
		if err := box.WriteFile(ctx, box.Home()+"/"+name, []byte(body)); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	if res, err := box.Exec(ctx, `chmod +x "$HOME/bin/node"`, sandbox.ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("chmod = %+v, %v", res, err)
	}
}

// kubeBrowser runs the launch's browser step in box, a kubernetes box, with
// Chromium's sandbox waived.
func kubeBrowser(t *testing.T, box sandbox.Sandbox) sandbox.BrowserOutcome {
	t.Helper()
	out, err := sandbox.EnsureBrowser(t.Context(), box, sandbox.BrowserStep{Placement: sandbox.Kubernetes,
		Browser: sandbox.BrowserLaunch{Sandbox: browser.SandboxWaived}, LaunchID: "launch-1", ProviderKey: "main",
		Harness: "claude-code"})
	if err != nil {
		t.Fatalf("EnsureBrowser: %v", err)
	}
	return out
}

// boxFile is the file at rel under box's home, empty where there is none.
func boxFile(t *testing.T, box sandbox.Sandbox, rel string) string {
	t.Helper()
	raw, err := box.ReadFile(t.Context(), box.Home()+"/"+rel)
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(raw)
}

// A KUBERNETES BOX'S BROWSER GOES THROUGH ENSURE OVER THE PROTOCOL: the step
// writes the helper through the pod's helper with the cell's Chromium sandbox,
// runs ensure once and reads its answer, ready (the server rooted at the
// workspace) or withheld for the box's reason. A pod on its node's network is
// withheld as host_network before the helper is written or ensure runs, at its
// create and when a new engine reaches it. The box's node is a stand-in on its login PATH; the
// helper's own cases drive a real one (internal/browser/boxhelper).
//
// Mutations, each red: judge a kubernetes box by the host check; drop the
// pod's hostNetwork at create or at Connect; write the helper's settings as
// required whatever the launch hands.
func TestAKubernetesBoxsBrowserGoesThroughEnsureOverTheProtocol(t *testing.T) {
	t.Parallel()
	settings := boxhelper.Folder(boxproto.Home) + "/config.json"
	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		box, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-b1"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		standInNode(t, box, kubeEnsureReady)
		out := kubeBrowser(t, box)
		if out.Record.State != browser.EnsureReady || out.Server == nil ||
			!slices.Contains(out.Server.Args, boxproto.Home+"/"+sandbox.WorkspaceSubdir) {
			t.Fatalf("the browser is %+v, server %+v; want it ready, served at the box's workspace", out.Record,
				out.Server)
		}
		var written struct {
			Sandbox browser.ChromiumSandbox `json:"sandbox"`
		}
		if err := json.Unmarshal([]byte(boxFile(t, box, strings.TrimPrefix(settings, boxproto.Home+"/"))),
			&written); err != nil || written.Sandbox != browser.SandboxWaived {
			t.Errorf("the helper's settings name Chromium's sandbox %q (%v), want waived", written.Sandbox, err)
		}
		if ran := boxFile(t, box, "ensured"); ran != "ran\n" {
			t.Errorf("ensure ran %q, want once", ran)
		}
	})
	t.Run("withheld by the box", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		box, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-b2"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		standInNode(t, box, kubeEnsureSeccomp)
		out := kubeBrowser(t, box)
		if out.Record.State != browser.EnsureWithheld || out.Server != nil ||
			out.Record.Reason != browser.ReasonChromiumSandboxUnavailable || out.Record.Cause != browser.CauseSeccomp {
			t.Errorf("the browser is %+v, want withheld chromium_sandbox_unavailable seccomp, unserved", out.Record)
		}
	})
	t.Run("on its node's network", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		f.start = func(pod kubeapi.Pod, secret kubeapi.Secret) {
			f.api.SetPod(pod.Metadata.Name, func(p *kubeapi.Pod) { p.Spec.HostNetwork = true })
			f.serve(t, pod, secret)
		}
		made, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-b3"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		standInNode(t, made, kubeEnsureReady)
		again, err := f.engine(t).Connect(t.Context(), made.ID())
		if err != nil {
			t.Fatalf("Connect from a new engine: %v", err)
		}
		for name, box := range map[string]sandbox.Sandbox{"made": made, "reached again": again} {
			out := kubeBrowser(t, box)
			if out.Record.State != browser.EnsureWithheld || out.Record.Reason != browser.ReasonHostNetwork ||
				out.Record.Cause != browser.CauseLoopback || out.Server != nil {
				t.Errorf("%s: the browser is %+v, want withheld host_network loopback", name, out.Record)
			}
		}
		if got := boxFile(t, made, strings.TrimPrefix(settings, boxproto.Home+"/")); got != "" {
			t.Errorf("the helper was written into a pod on its node's network: %s", got)
		}
		if ran := boxFile(t, made, "ensured"); ran != "" {
			t.Errorf("ensure ran in a pod on its node's network: %q", ran)
		}
	})
}
