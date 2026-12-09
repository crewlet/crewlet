package checkrun_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// kubeFleet is a fleet whose catalogue's one cell is kubernetes, over a
// stand-in API server whose pods each run a real box helper; the box each
// helper serves is the case's cell's, so a case ends a check's command there
// as in any other.
type kubeFleet struct {
	*fleet
	api     *kubeapitest.Server
	helpers *kubetest.Helpers
}

// newKubeFleet is newFleet's data node and repository, with the company
// running its checks in the kubernetes cell.
func newKubeFleet(t *testing.T) *kubeFleet {
	t.Helper()
	k := &kubeFleet{fleet: newFleet(t), api: kubeapitest.New(t), helpers: kubetest.New()}
	k.api.OnSecret = func(pod kubeapi.Pod, secret kubeapi.Secret) {
		k.helpers.Serve(t, k.api, k.container, pod, secret)
	}
	k.manager = k.newManager(t)
	k.company = &config.Company{Code: config.Code{Backend: config.CodeGitlet},
		Providers: config.Providers{Sandbox: &config.SandboxProvider{DefaultRunIn: config.PlacementKubernetes,
			Kubernetes: &config.KubernetesSandbox{Namespace: "acme-box", Image: kubeImage,
				DefaultSize: config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024},
				Ceiling:     config.BoxSize{CPUMillicores: 2000, MemoryMiB: 4096}, MaxRunSeconds: 21600}}}}
	return k
}

// kubeImage is the box image every case's pods are made from.
var kubeImage = "registry.example/box@sha256:" + strings.Repeat("b", 64)

// newManager is a catalogue over the fleet's cluster, as a node's engine
// builds it.
func (k *kubeFleet) newManager(t *testing.T) *sandbox.Manager {
	t.Helper()
	boxes, err := sandbox.NewKubeBoxes(sandbox.KubeBoxesOptions{Namespace: "acme-box", Image: kubeImage,
		DefaultSize: sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:     sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}, MaxRunSeconds: 21600,
		Owner: "f1eet/node-1", HostGrace: time.Minute, API: k.api.Client(t)})
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	boxes.ReachHelpersAt(k.helpers.URL)
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Kubernetes: boxes},
		DefaultPlacement: sandbox.Kubernetes,
		Runners:          map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return manager
}

// mintedTokens mints as every case's tokens do and keeps what it minted.
type mintedTokens struct {
	tokens
	mu     sync.Mutex
	minted []string
}

func (m *mintedTokens) Mint(k gitlet.CheckKey, repo string, timeout time.Duration) (string, error) {
	token, err := m.tokens.Mint(k, repo, timeout)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.minted = append(m.minted, token)
	return token, err
}

// last is the token minted last, failing t where none was.
func (m *mintedTokens) last(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.minted) == 0 || m.minted[len(m.minted)-1] == "" {
		t.Fatal("no check token was minted")
	}
	return m.minted[len(m.minted)-1]
}

// A CHECK RUNS TO ITS VERDICT IN A KUBERNETES BOX: the node claims it, makes
// it a pod of the company's kubernetes block through the API, reaches the
// pod's helper, hands the box its bases as written (a pod has no name for
// the engine host), its environment riding the pod's Secret, never its spec,
// its token in neither, and records the check passed, the pod gone with its
// box.
//
// Mutation: make a check's box in the container cell whatever its company
// says, or hand the box its token in its environment, and this fails.
func TestACheckRunsToItsVerdictInAKubernetesBox(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	o := k.options("node-1", 1, &order{nodes: []string{"node-1"}})
	minted := &mintedTokens{}
	o.Tokens = minted
	k.runner(o)
	key := k.queue(oidOf("a"), def("unit", time.Minute))

	box := k.container.box(t)
	pods := k.api.Pods()
	if len(pods) != 1 {
		t.Fatalf("pods %v, want the check's one", pods)
	}
	pod, _ := k.api.Pod(pods[0])
	if pod.Metadata.Labels["crewlet.ai/box-for"] != "check" || pod.Spec.Containers[0].Image != kubeImage {
		t.Errorf("the check's pod is labelled %v and made from %q, want a check's box of the block's image",
			pod.Metadata.Labels, pod.Spec.Containers[0].Image)
	}
	if raw, _ := json.Marshal(pod.Spec); strings.Contains(string(raw), "CREWLET_GIT_URL") {
		t.Error("the check's environment is in its pod's spec, want it in the pod's Secret alone")
	}
	env := k.container.spec(0).Env
	if env["CREWLET_GIT_URL"] != gitBase || env["CREWLET_CHECK_API"] != codeBase+"/web" {
		t.Errorf("the box dials %q and reads its commit at %q, want the bases as written (%q, %q)",
			env["CREWLET_GIT_URL"], env["CREWLET_CHECK_API"], gitBase, codeBase+"/web")
	}
	token := minted.last(t)
	secret, _ := k.api.Secret(pods[0])
	for name, value := range secret.Data {
		if strings.Contains(string(value), token) {
			t.Errorf("the check's token is in its pod's Secret (%s), want it written to a file by setup alone", name)
		}
	}
	for name, value := range env {
		if strings.Contains(value, token) {
			t.Errorf("the check's token is in its box's environment (%s), want it in a file alone", name)
		}
	}
	if raw, _ := json.Marshal(pod); strings.Contains(string(raw), token) {
		t.Error("the check's token is in its pod")
	}

	k.container.end(box, 0, "ok\n")
	row := k.ended(key)
	if row.State != gitlet.CheckStatePassed || row.Box != pods[0] {
		t.Fatalf("the attempt ended %s %s in box %q: %q, want passed in pod %s", row.State, row.Reason, row.Box,
			row.Summary, pods[0])
	}
	eventually(t, "the check's pod was removed with its box", func() bool { return len(k.api.Pods()) == 0 })
	if _, held := k.api.Secret(pods[0]); held {
		t.Error("the check's Secret outlived its pod")
	}
}

// A FULL CELL LEAVES ITS CHECKS QUEUED, AND ROOM FOR ONE RUNS ONE AT A TIME:
// with a backlog queued before its runner starts and the namespace's quota
// full, the runner asks for room before each claim (a dry-run create) and
// claims nothing, so no attempt is spent however long the cell stays full.
// Once room for one box opens it runs one check, and the next only once that
// box is gone: no create is refused, so no attempt is held or requeued.
//
// Mutation: claim without asking the cell for room, and this fails.
func TestAFullCellLeavesItsChecksQueuedAndRoomForOneRunsOneAtATime(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	k.api.SetQuota(0)
	keys := []gitlet.CheckKey{k.queue(oidOf("a"), def("unit", time.Minute)),
		k.queue(oidOf("a"), def("lint", time.Minute))}
	k.runner(k.options("node-1", 2, &order{nodes: []string{"node-1"}}))

	eventually(t, "the runner asked the full cell for room again", func() bool { return k.api.DryRunsRefused() >= 3 })
	for _, key := range keys {
		if row, _ := k.row(key); row.State != gitlet.CheckStateQueued {
			t.Fatalf("%s is %s %s: %q, want it queued while the cell has no room", key.Name, row.State, row.Reason,
				row.Summary)
		}
	}

	k.api.SetQuota(1)
	box := k.container.box(t)
	refused := k.api.DryRunsRefused()
	eventually(t, "the runner asked for room for the next check", func() bool {
		return k.api.DryRunsRefused() > refused
	})
	running := 0
	for _, key := range keys {
		if row, _ := k.row(key); row.State == gitlet.CheckStateRunning {
			running++
		}
	}
	if running != 1 {
		t.Fatalf("%d checks run in room for one box, want one, the other queued", running)
	}
	k.container.end(box, 0, "ok\n")
	k.container.end(k.container.box(t), 0, "ok\n")
	for _, key := range keys {
		if row := k.ended(key); row.State != gitlet.CheckStatePassed {
			t.Errorf("%s ended %s %s: %q, want passed", key.Name, row.State, row.Reason, row.Summary)
		}
	}
	if n := k.api.Refused(); n != 0 {
		t.Errorf("%d box creates were refused, want none: the room asked for before each claim", n)
	}
}

// A CELL THAT CAN RUN OUT OF ROOM MAKES ONE CHECK BOX AT A TIME: a node claims
// its next check only once its last box is answered, so the room it asked for
// is never claimed twice by checks whose pods do not exist yet.
//
// Mutation: claim on while a box is still being made, and this fails.
func TestACellThatCanRunOutOfRoomMakesOneCheckBoxAtATime(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	release, once := make(chan struct{}), sync.Once{}
	open := func() { once.Do(func() { close(release) }) }
	// Opened before the stand-in API server stops, whatever the case did.
	t.Cleanup(open)
	k.api.OnSecret = func(pod kubeapi.Pod, secret kubeapi.Secret) {
		<-release
		k.helpers.Serve(t, k.api, k.container, pod, secret)
	}
	keys := []gitlet.CheckKey{k.queue(oidOf("a"), def("unit", time.Minute)),
		k.queue(oidOf("a"), def("lint", time.Minute))}
	o := k.options("node-1", 2, &order{nodes: []string{"node-1"}})
	var w walks
	w.counting(&o)
	r := k.runner(o)

	eventually(t, "the first check's pod was made", func() bool { return len(k.api.Pods()) > 0 })
	w.walked(t, r, 3)
	if pods := k.api.Pods(); len(pods) != 1 {
		t.Fatalf("pods %v while the first box is still being made, want that one alone", pods)
	}
	open()
	k.container.end(k.container.box(t), 0, "ok\n")
	k.container.end(k.container.box(t), 0, "ok\n")
	for _, key := range keys {
		if row := k.ended(key); row.State != gitlet.CheckStatePassed {
			t.Errorf("%s ended %s %s: %q, want passed", key.Name, row.State, row.Reason, row.Summary)
		}
	}
}

// A KUBERNETES CHECK BOX ITS ATTEMPT LEFT IS RECLAIMED: a pod this node's
// previous process made for an attempt the home's sweep has since ended is
// found by the runner's start through the catalogue, judged, and deleted with
// its Secret, through the backend its record names.
//
// Mutation: list no check pods (KubeBoxes.CheckBoxes), or kill a box through
// any backend but its record's, and this fails.
func TestAKubernetesCheckBoxItsAttemptLeftIsReclaimed(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	key := k.queue(oidOf("a"), def("unit", time.Minute))
	provider, err := k.manager.Provider(sandbox.Kubernetes)
	if err != nil {
		t.Fatalf("Provider: %v", err)
	}
	left, err := provider.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, Check: k.recordOf(key)})
	if err != nil {
		t.Fatalf("make the box the previous process left: %v", err)
	}
	k.claim(key, "node-1", gitlet.PlacementContainer, left.ID(), time.Now().UTC())
	k.lose(key)

	k.runner(k.options("node-1", 1, &order{nodes: []string{"node-1"}}))
	eventually(t, "the left box's pod was reclaimed", func() bool { return len(k.api.Pods()) == 0 })
	if _, held := k.api.Secret(left.ID()); held {
		t.Error("the reclaimed pod's Secret is still held")
	}
}

// A NODE WHOSE GIT BASE NAMES ITS LOOPBACK CLAIMS NO CHECK FOR A POD: a pod
// dials the base as written, so no box of the kubernetes cell could reach it.
// The node reads no queue, claims nothing and makes no pod, says why once,
// and leaves the attempt queued for a node whose base the pods reach.
//
// Mutation: judge a pod's base as a container's (Runner.configured), and the
// node claims the check and makes its pod, red.
func TestANodeWhoseGitBaseIsLoopbackClaimsNoCheckForAPod(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	key := k.queue(oidOf("1"), def("unit", time.Minute))
	reads := &queueReads{Estate: estate{k.d}}
	o := k.options("git-a", 1, &order{nodes: []string{"git-a"}})
	o.Estate, o.GitBase = reads, "http://127.0.0.1:8080/box/git"
	o.Timing.Backstop = time.Hour
	logged := logging(&o)
	var w walks
	w.counting(&o)
	w.walked(t, k.runner(o), 3)
	if n := reads.count(); n != 0 {
		t.Errorf("a node whose base its pods cannot reach read the queue %d times, want none", n)
	}
	if row, _ := k.row(key); row.State != gitlet.CheckStateQueued {
		t.Errorf("the attempt is %s, want it queued for a node whose base the pods reach", row.State)
	}
	if pods := k.api.Pods(); len(pods) != 0 {
		t.Errorf("pods %v were made for a box that could not reach Gitlet", pods)
	}
	if n := logged.count("code_checks_cell_unconfigured"); n != 1 {
		t.Errorf("code_checks_cell_unconfigured was logged %d times, want once", n)
	}
}
