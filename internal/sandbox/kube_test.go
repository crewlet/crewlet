package sandbox_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

const kubeNamespace = "acme-box"

// kubeFixture is a stand-in cluster whose box pods run each exec's real shell
// (kubetest), and the engine's kubernetes backend pointed at it.
type kubeFixture struct {
	cluster *kubetest.Cluster
	boxes   *sandbox.KubeBoxes

	mu sync.Mutex
	// start decides what a pod its kubelet starts does; nil marks it
	// ready, as its kubelet does.
	start func(pod corev1.Pod)
	// uses is the fleet's store every engine of the fixture keeps its boxes'
	// uses and counts in.
	uses *memory.Fleet
}

func newKube(t *testing.T) *kubeFixture {
	t.Helper()
	f := &kubeFixture{cluster: kubetest.New(t), uses: memory.NewFleet()}
	f.cluster.OnPod = func(pod corev1.Pod) {
		f.mu.Lock()
		start := f.start
		f.mu.Unlock()
		if start != nil {
			start(pod)
			return
		}
		f.cluster.Ready(pod.Name)
	}
	f.boxes = f.engine(t)
	return f
}

// engine is a kubernetes backend of a node, as a fresh engine builds it.
func (f *kubeFixture) engine(t *testing.T) *sandbox.KubeBoxes {
	t.Helper()
	return f.engineOf(t, "f1eet/node-1", f.uses)
}

// engineOf is the kubernetes backend of the node named owner, keeping its
// boxes' uses and counting them in uses.
func (f *kubeFixture) engineOf(t *testing.T, owner string, uses sandbox.KubeUses) *sandbox.KubeBoxes {
	t.Helper()
	boxes, err := sandbox.NewKubeBoxes(f.options(owner, uses))
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	return boxes
}

// options are the kubernetes backend's of the node named owner, as an engine
// maps its block.
func (f *kubeFixture) options(owner string, uses sandbox.KubeUses) sandbox.KubeBoxesOptions {
	return sandbox.KubeBoxesOptions{
		Namespace: kubeNamespace, Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		RuntimeClass: "gvisor", NodeSelector: map[string]string{"pool": "boxes"},
		Tolerations: []corev1.Toleration{{Key: "boxes", Operator: corev1.TolerationOpExists,
			Effect: corev1.TaintEffectNoSchedule}},
		DefaultSize:   sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:       sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096},
		MaxRunSeconds: 3600, Owner: owner, HostGrace: time.Minute, API: f.cluster.API(), Uses: uses,
	}
}

// kubeBox is a box of the fixture's engine for spec, a run's where it names
// neither a turn nor a check.
func (f *kubeFixture) kubeBox(t *testing.T, spec sandbox.Spec) sandbox.Sandbox {
	t.Helper()
	spec.Placement = sandbox.Kubernetes
	if spec.TurnID == "" && spec.Check == "" {
		spec.TurnID = "turn-" + strconv.Itoa(len(f.cluster.Pods()))
	}
	box, err := f.boxes.Create(t.Context(), spec)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return box
}

// kubePoll waits for done, failing the case past ten seconds: a hang detector
// for what a signal sent to a box's process brings about once delivered.
func kubePoll(t *testing.T, done func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatal(msg)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// A KUBERNETES BOX KEEPS THE FILE CONTRACT, its reads and writes execs of the
// box image's own tools, a read telling what became of its file by path
// across execs and reading its range again by path.
func TestAKubernetesBoxKeepsTheFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.Box(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		f := newKube(t)
		box := f.kubeBox(t, sandbox.Spec{})
		edit := hostEdits(box.Home(), f.cluster.Home(box.ID()))
		edit.AgainByPath = true
		return sandbox.CapReads(box, sandboxtest.ReadCap), edit
	})
}

// A HOME-RELATIVE PATH IS THE HOME'S IN A KUBERNETES BOX: a setup step's
// file, a check's Gitlet credential among them, written as "~/x" or "x" is
// read back at the home's absolute path and is the file a command finds
// under $HOME, and a path out of the home is refused. Mutation: resolve "~/"
// against the exec's directory, put the home's files anywhere but $HOME, or
// take a path that climbs out, and a row goes red.
func TestAHomeRelativePathIsTheHomesInAKubernetesBox(t *testing.T) {
	t.Parallel()
	box := newKube(t).kubeBox(t, sandbox.Spec{})
	ctx := t.Context()
	if err := sandbox.ApplySetup(ctx, box, []sandbox.SetupStep{sandbox.GitAccessStep("a-token"),
		{Name: "npm", Files: map[string]string{"~/.npmrc": "registry"}}}, nil); err != nil {
		t.Fatalf("ApplySetup: %v", err)
	}
	for file, want := range map[string]string{sandbox.GitAccessFile: "a-token",
		sandbox.DefaultHome + "/" + sandbox.GitAccessFile: "a-token", "~/.npmrc": "registry",
		sandbox.DefaultHome + "/.npmrc": "registry"} {
		if got, err := box.ReadFile(ctx, file); err != nil || string(got) != want {
			t.Errorf("ReadFile(%s) = %q, %v; want %q", file, got, err, want)
		}
	}
	for file, want := range map[string]string{sandbox.GitAccessFile: "a-token", ".npmrc": "registry"} {
		res, err := box.Exec(ctx, `cat "$HOME/`+file+`"`, sandbox.ExecOptions{})
		if err != nil || res.ExitCode != 0 || res.Stdout != want {
			t.Errorf("cat $HOME/%s = %+v, %v; want %q", file, res, err, want)
		}
	}
	for _, escape := range []string{"../escape", "~/../escape", "workspace/../../escape", "/etc/escape",
		sandbox.DefaultHome + "/../escape"} {
		if err := box.WriteFile(ctx, escape, []byte("x")); err == nil {
			t.Errorf("WriteFile(%s) was taken, want a path out of the home refused", escape)
		}
	}
}

// A KUBERNETES BOX IS A POD THE ENGINE STARTS AND DRIVES OVER EXEC: it runs
// commands and holds files at the box's home, every exec's argv is one of
// two constant frames (the command and the run's words ride stdin), its pod is
// written as the contract says (no credential in its spec, and no Secret), its
// node lists it, and Close deletes it.
//
// Mutation: put the command in argv, the environment in the pod's spec, drop
// the deadline or the runtime class, or let Close leave the pod: each fails.
func TestAKubernetesBoxIsAPodTheEngineDrivesOverExec(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1",
		Env: map[string]string{"API_KEY": "s3cret-value"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if box.Home() != sandbox.DefaultHome {
		t.Errorf("home %q, want %q", box.Home(), sandbox.DefaultHome)
	}
	res, err := box.Exec(ctx, `printf %s "$API_KEY" > key && cat key`, sandbox.ExecOptions{})
	if err != nil || res.Stdout != "s3cret-value" {
		t.Fatalf("Exec = %+v, %v; want the run's environment echoed", res, err)
	}
	if err := box.WriteFile(ctx, sandbox.DefaultHome+"/note", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got, err := box.ReadFile(ctx, sandbox.DefaultHome+"/note"); err != nil || string(got) != "hello" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	for _, argv := range f.cluster.Execs() {
		if len(argv) != 3 || !slices.Equal(argv[:2], []string{"/bin/sh", "-c"}) || !slices.Contains(sandbox.Frames, argv[2]) {
			t.Fatalf("an exec's argv is %q, want a shell running one of the frames %q, naming no command or path",
				argv, sandbox.Frames)
		}
	}

	pod, ok := f.cluster.Pod(box.ID())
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
	case spec.RuntimeClassName == nil || *spec.RuntimeClassName != "gvisor" || spec.NodeSelector["pool"] != "boxes" ||
		len(spec.Tolerations) != 1:
		t.Errorf("placement = %v %v %v", spec.RuntimeClassName, spec.NodeSelector, spec.Tolerations)
	case spec.ActiveDeadlineSeconds == nil || *spec.ActiveDeadlineSeconds != 3600:
		t.Errorf("activeDeadlineSeconds = %v, want 3600", spec.ActiveDeadlineSeconds)
	case spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken:
		t.Error("the box pod mounts a service account token")
	case spec.ShareProcessNamespace == nil || !*spec.ShareProcessNamespace:
		t.Error("the box pod shares no process namespace, so nothing reaps what an exec leaves")
	case c.Resources.Requests.Cpu().MilliValue() != 500 || c.Resources.Limits.Memory().Value() != 4096<<20:
		t.Errorf("resources = %+v, want the default size requested and the ceiling as limit", c.Resources)
	case c.SecurityContext == nil || c.SecurityContext.AllowPrivilegeEscalation == nil ||
		*c.SecurityContext.AllowPrivilegeEscalation:
		t.Error("the box's container may escalate its privileges")
	case pod.Annotations["crewlet.ai/box-turn"] != "turn-1":
		t.Errorf("annotations = %v, want the turn named", pod.Annotations)
	}
	if slices.ContainsFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Secret != nil }) {
		t.Errorf("the pod's volumes = %+v, want none a Secret", spec.Volumes)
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
	if _, ok := f.cluster.Pod(box.ID()); ok {
		t.Error("Close left the box's pod")
	}
	if _, err := f.boxes.Connect(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Connect after Close = %v, want the box gone", err)
	}
}

// A VARIABLE NO SHELL HANDS ON IS REFUSED BEFORE THE POD IS MADE, never found out by
// the box's first command.
//
// Mutation: make the pod without asking.
func TestAPodIsNotMadeForAVariableNoShellHandsOn(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-v",
		Env: map[string]string{"A-B": "x"}})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
		t.Errorf("Create = %v (%s), want a configuration refusal", err, why)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("pods %v were made", pods)
	}
}

// A BOX POD CARRIES NO FINALIZER: nothing has to read a box before it goes, so
// a closed box's pod goes at once.
//
// Mutation: set any finalizer on the pod, and this fails.
func TestABoxPodCarriesNoFinalizerAndGoesAtOnce(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box, err := f.boxes.Create(ctx, sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-f"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if pod, _ := f.cluster.Pod(box.ID()); len(pod.Finalizers) != 0 {
		t.Fatalf("the pod's finalizers = %v, want none", pod.Finalizers)
	}
	if err := box.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, held := f.cluster.Pod(box.ID()); held {
		t.Error("the closed box's pod is still held")
	}
}

// A NEW ENGINE FINDS ITS BOXES AGAIN: a backend with nothing in memory reaches
// a running box by its id, and a box whose pod ended is gone.
//
// Mutation: reach a box only from the engine's memory, or read an ended pod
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
	f.cluster.SetPod(box.ID(), func(p *corev1.Pod) {
		p.Status.Phase, p.Status.Reason = corev1.PodFailed, "DeadlineExceeded"
	})
	if _, err := again.Attach(ctx, box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of a pod its deadline ended = %v, want gone", err)
	}
	if _, held := f.cluster.Pod(box.ID()); held {
		t.Error("the ended pod is still held, want it deleted when the engine saw it ended")
	}
	if err := again.Kill(ctx, box.ID()); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if err := again.Kill(ctx, box.ID()); err != nil {
		t.Errorf("Kill of a box already gone = %v, want no error", err)
	}
}

// A QUOTA WITH NO ROOM HOLDS THE RUN, whether it is full or closed by the
// cluster's operator: the run waits, since the quota reopens as a box ends or
// is raised, the refusal says the cell has no room (ErrNoRoom, which a check
// runner holds its check on), and no pod is left behind.
//
// Mutation: class the quota's refusal as configuration, or leave it unmarked
// as no room, and this fails.
func TestAQuotaWithNoRoomHoldsTheRun(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	f.cluster.SetQuota(0)
	_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-3"})
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable || !strings.Contains(err.Error(), "no room") ||
		!errors.Is(err, sandbox.ErrNoRoom) {
		t.Fatalf("Create past the quota = %v (%s), want a wait for room", err, why)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 {
		t.Errorf("a refused create left pods %v", pods)
	}
}

// A KUBERNETES CELL IS ASKED FOR ROOM WITHOUT A POD BEING MADE: the manager
// reads it as a cell that can run out of room, and its answer is a dry-run
// create's, so a quota with no room is ErrNoRoom as Create's refusal is, and
// no pod or Secret is left. A container cell cannot run out.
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
	f.cluster.SetQuota(0)
	if _, err := m.Room(ctx, sandbox.Kubernetes); !errors.Is(err, sandbox.ErrNoRoom) {
		t.Errorf("Room past the quota = %v, want ErrNoRoom", err)
	}
	if pods := f.cluster.Pods(); len(pods) != 0 || f.cluster.Refused() != 0 || f.cluster.DryRunsRefused() != 1 {
		t.Errorf("asking left pods %v and refused %d creates and %d dry runs, want no pod and one dry run",
			pods, f.cluster.Refused(), f.cluster.DryRunsRefused())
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
	for reason, state := range map[string]func(*corev1.Pod){
		"InvalidImageName": func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "box",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "InvalidImageName"}}}}
		},
		"StartError": func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodFailed
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "box", State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{Reason: "StartError", ExitCode: 128}}}}
		},
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			f.start = func(pod corev1.Pod) { f.cluster.SetPod(pod.Name, state) }
			_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, Check: "check-1"})
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration || !strings.Contains(err.Error(), reason) {
				t.Fatalf("Create = %v (%s), want a configuration refusal naming %s", err, why, reason)
			}
			if pods := f.cluster.Pods(); len(pods) != 0 {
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
// answer, and a watch that expired
// reads the pod again and goes on from what it says. One that no machine took
// says so, apart from one that took too long.
//
// Mutation: class a pod deleted behind an expired watch as configuration,
// watch again after a read that found the pod ready, keep the pod of a
// start that failed, or call every late one unplaced, and this fails.
func TestAStartThatGoesWrongIsHeldOrRefusedAndLeavesNoPod(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		arm  func(*kubeFixture)
		why  sandbox.Why
		said string
	}{
		"not ready within the budget": {func(f *kubeFixture) {
			f.start = func(corev1.Pod) {}
		}, sandbox.WhyProviderUnavailable, "not ready within"},
		"on no machine": {func(f *kubeFixture) {
			f.start = func(pod corev1.Pod) {
				f.cluster.SetPod(pod.Name, func(p *corev1.Pod) {
					p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse}}
				})
			}
		}, sandbox.WhyProviderUnavailable, "no node took it"},
		"deleted while it starts": {func(f *kubeFixture) {
			f.start = func(pod corev1.Pod) { f.cluster.Delete(pod.Name) }
		}, sandbox.WhyProviderUnavailable, "deleted before it was ready"},
		"deleted behind an expired watch": {func(f *kubeFixture) {
			f.start = func(pod corev1.Pod) {
				f.cluster.ExpireWatches(1)
				f.cluster.Delete(pod.Name)
			}
		}, sandbox.WhyProviderUnavailable, "deleted before it was ready"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newKube(t)
				c.arm(f)
				_, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-5"})
				if why, _ := sandbox.WhyOf(err); why != c.why || !strings.Contains(err.Error(), c.said) {
					t.Fatalf("Create = %v (%s), want %s saying %q", err, why, c.why, c.said)
				}
				if errors.Is(err, sandbox.ErrUnplaced) != (name == "on no machine") {
					t.Errorf("Create = %v, which says that no machine took the pod", err)
				}
				if pods := f.cluster.Pods(); len(pods) != 0 {
					t.Errorf("the failed start left pods %v", pods)
				}
			})
		})
	}
	t.Run("ready behind an expired watch", func(t *testing.T) {
		t.Parallel()
		f := newKube(t)
		f.start = func(pod corev1.Pod) {
			f.cluster.Ready(pod.Name)
			f.cluster.ExpireWatches(1)
		}
		box, err := f.boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-6"})
		if err != nil {
			t.Fatalf("Create = %v, want the ready pod found on the read after the watch expired", err)
		}
		if n := f.cluster.Watches(); n != 1 {
			t.Errorf("the start watched %d times, want once: the read after the expired watch found the pod ready", n)
		}
		if err := box.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}

// ANOTHER NODE'S POD IS NO BOX OF THIS NODE'S: a pod labelled for another
// node is a box gone, never driven, and off this node's listing.
//
// Mutation: drop the owner check from reach or from the listing, and this
// fails.
func TestAnotherNodesPodIsNoBoxOfThisNodes(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	mine := f.kubeBox(t, sandbox.Spec{TurnID: "turn-7"})
	other := f.kubeBox(t, sandbox.Spec{TurnID: "turn-8"})
	f.cluster.SetPod(other.ID(), func(p *corev1.Pod) { p.Labels["crewlet.ai/box-owner"] = "another-node" })
	execs := len(f.cluster.Execs())
	if _, err := f.engine(t).Attach(ctx, other.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach of another node's pod = %v, want gone", err)
	}
	if n := len(f.cluster.Execs()); n != execs {
		t.Errorf("reaching another node's pod ran %d execs in it, want none", n-execs)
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
// time ensure runs it. Written through the box, whose home the stand-in
// cluster keeps elsewhere on this machine.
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

// A KUBERNETES BOX'S BROWSER GOES THROUGH ENSURE OVER EXEC: the step writes
// the helper into the box with the cell's Chromium sandbox, runs ensure once
// and reads its answer, ready (the server rooted at the workspace) or
// withheld for the box's reason. A pod on its node's network is withheld as
// host_network before the helper is written or ensure runs, at its create
// and when a new engine reaches it. The box's node is a stand-in on its login
// PATH; the helper's own cases drive a real one (internal/browser/boxhelper).
//
// Mutations, each red: judge a kubernetes box by the host check; drop the
// pod's hostNetwork at create or at Connect; write the helper's settings as
// required whatever the launch hands.
func TestAKubernetesBoxsBrowserGoesThroughEnsureOverExec(t *testing.T) {
	t.Parallel()
	settings := boxhelper.Folder(sandbox.DefaultHome) + "/config.json"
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
			!slices.Contains(out.Server.Args, sandbox.DefaultHome+"/"+sandbox.WorkspaceSubdir) {
			t.Fatalf("the browser is %+v, server %+v; want it ready, served at the box's workspace", out.Record,
				out.Server)
		}
		var written struct {
			Sandbox browser.ChromiumSandbox `json:"sandbox"`
		}
		if err := json.Unmarshal([]byte(boxFile(t, box, strings.TrimPrefix(settings, sandbox.DefaultHome+"/"))),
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
		f.start = func(pod corev1.Pod) {
			f.cluster.SetPod(pod.Name, func(p *corev1.Pod) { p.Spec.HostNetwork = true })
			f.cluster.Ready(pod.Name)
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
		if got := boxFile(t, made, strings.TrimPrefix(settings, sandbox.DefaultHome+"/")); got != "" {
			t.Errorf("the helper was written into a pod on its node's network: %s", got)
		}
		if ran := boxFile(t, made, "ensured"); ran != "" {
			t.Errorf("ensure ran in a pod on its node's network: %q", ran)
		}
	})
}
