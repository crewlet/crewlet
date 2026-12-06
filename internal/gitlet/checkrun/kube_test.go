package checkrun_test

import (
	"encoding/json"
	"strings"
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

// A CHECK RUNS TO ITS VERDICT IN A KUBERNETES BOX: the node claims it, makes
// it a pod of the company's kubernetes block through the API, reaches the
// pod's helper, hands the box its bases as written (a pod has no name for
// the engine host), its environment riding the pod's Secret, never its spec,
// and records the check passed, the pod gone with its box.
//
// Mutation: make a check's box in the container cell whatever its company
// says, and this fails.
func TestACheckRunsToItsVerdictInAKubernetesBox(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	k.runner(k.options("node-1", 1, &order{nodes: []string{"node-1"}}))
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

// A FULL CELL HOLDS THE CHECK RATHER THAN FAILING IT: past the namespace's
// quota the attempt asks for its box again every poll, still its first, and
// its runner claims no check queued meanwhile; once a box's worth of room
// opens it runs to its verdict, and the check queued behind it is claimed and
// run after.
//
// Mutation: end an attempt on its first refusal, or let a held runner claim
// on, and this fails.
func TestAFullCellHoldsTheCheckQueuedUntilThereIsRoom(t *testing.T) {
	t.Parallel()
	k := newKubeFleet(t)
	k.api.SetQuota(0)
	k.runner(k.options("node-1", 2, &order{nodes: []string{"node-1"}}))
	first := k.queue(oidOf("a"), def("unit", time.Minute))
	// Asked again, so held: its first refusal comes a moment before its hold.
	eventually(t, "the check asked for its box again", func() bool { return k.api.Refused() >= 2 })
	second := k.queue(oidOf("a"), def("lint", time.Minute))

	// Several polls' worth of refusals, each a walk's chance (a few
	// milliseconds apart) for a runner that claimed on to claim the second.
	held := k.api.Refused()
	eventually(t, "the held check asked for its box again", func() bool { return k.api.Refused() >= held+5 })
	if row, _ := k.row(first); row.State != gitlet.CheckStateRunning {
		t.Fatalf("the held attempt is %s %s: %q, want it running, held for room", row.State, row.Reason, row.Summary)
	}
	if row, _ := k.row(second); row.State != gitlet.CheckStateQueued {
		t.Fatalf("the check behind the held one is %s, want it queued while its runner waits for room", row.State)
	}

	k.api.SetQuota(1)
	k.container.end(k.container.box(t), 0, "ok\n")
	if row := k.ended(first); row.State != gitlet.CheckStatePassed {
		t.Fatalf("the held attempt ended %s %s: %q, want passed once there was room", row.State, row.Reason,
			row.Summary)
	}
	k.container.end(k.container.box(t), 0, "ok\n")
	if row := k.ended(second); row.State != gitlet.CheckStatePassed {
		t.Fatalf("the check behind it ended %s %s: %q, want passed", row.State, row.Reason, row.Summary)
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
