package engine

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE BOX METER COUNTS THE KUBERNETES CELL BUILT FROM THE CONFIG, AND ONLY
// UNDER ITS DUTY: a pass that does not hold the duty counts nothing, and one
// that does lands every box pod's figures in the fleet store the cell was
// built over, whichever node made the pod, and answers what the boxes use
// together.
//
// NOT PARALLEL: it stands in for the cluster through kubeAPI.
func TestTheBoxMeterCountsTheCellOnlyUnderItsDuty(t *testing.T) {
	cluster := kubetest.New(t)
	cluster.SetNow(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	inCluster := kubeAPI
	kubeAPI = func() (*sandbox.KubeAPI, error) { return cluster.API(), nil }
	t.Cleanup(func() { kubeAPI = inCluster })

	fleet := coordmem.NewFleet()
	spec := &config.SandboxProvider{Kubernetes: &config.KubernetesSandbox{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		RuntimeClass: "gvisor", DefaultSize: config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling: config.BoxSize{CPUMillicores: 1000, MemoryMiB: 2048}, MaxRunSeconds: 3600,
	}}
	provider, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, nil, boxOwners{fleet: "node-1"}, fleet, time.Time{})
	if err != nil {
		t.Fatalf("build the kubernetes cell: %v", err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Kubernetes: provider},
		DefaultPlacement: sandbox.Kubernetes, Runners: sandboxRunners(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	cluster.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "box-00000000000a", Namespace: "acme-box", Labels: map[string]string{
			"app.kubernetes.io/managed-by": "crewlet", "app.kubernetes.io/component": "box",
			"crewlet.ai/box-owner": "node-2", "crewlet.ai/box-for": "run"},
	}})
	cluster.Ready("box-00000000000a")
	cluster.Advance(time.Minute)

	held := func(yes bool) schedule.DutyFunc {
		return func(context.Context) (bool, error) { return yes, nil }
	}
	pods, failed := meterManager(t.Context(), manager, held(false), nil)
	if pods != nil || failed {
		t.Errorf("a pass without the duty says %+v (failed %v); want nothing", pods, failed)
	}
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 0 {
		t.Fatalf("a pass without the duty counted %+v (%v); want nothing", got, err)
	}
	pods, failed = meterManager(t.Context(), manager, held(true), nil)
	if pods == nil || pods.Runs != 1 || failed {
		t.Errorf("a pass holding the duty says %+v (failed %v); want the one run's box", pods, failed)
	}
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 60_000 {
		t.Fatalf("a pass holding the duty counted %+v (%v); want the pod's minute", got, err)
	}
}

// WHAT THE BOXES ON KUBERNETES USE IS SAID BY THE NODE THAT COUNTS THEM, on its status
// record and by every one of their gauges, and WITHDRAWN from both by the pass that reads
// none, as one is once the duty has moved: its last reading would stand beside the new
// holder's. A figure a reading lacks leaves its gauge no series, never a zero. A quota is
// said as the share of it taken, which is all of one lowered under what is taken, and of
// one that gives nothing.
//
// Mutation: keep the last reading, skip a figure not read rather than unset it, or say a
// share past 1 or of a quota of 0 as nothing, and this is red.
func TestTheNodeThatCountsTheBoxesOnKubernetesSaysWhatTheyUse(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{metrics: rec, boot: &config.Bootstrap{}}
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	defer func() { _, _ = e.mcp.StopAll(context.Background()) }()
	series := func() map[string]float64 { return seriesUnder(rec, "crewlet.box_pods.") }
	whole := &coord.BoxPods{Runs: 5, Checks: 1, Questions: 2, Measured: 4, Cores: new(1.5), Memory: new(int64(3 << 30)),
		Quota: &coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 6, Hard: 8}, RequestsCores: &coord.QuotaTaken{Used: 1, Hard: 4},
			RequestsMemory: &coord.QuotaTaken{Used: 0, Hard: 1 << 40}, LimitsCores: &coord.QuotaTaken{Used: 12, Hard: 9},
			LimitsMemory: &coord.QuotaTaken{Used: 1 << 30, Hard: 1 << 31}}}
	e.sayBoxPods(whole)
	want := map[string]float64{"open run": 5, "open check": 1, "open question": 2, "cpu.used": 1.5, "memory.used_bytes": 3 << 30,
		"quota.taken pods": 0.75, "quota.taken requests.cpu": 0.25, "quota.taken requests.memory": 0,
		"quota.taken limits.cpu": 1, "quota.taken limits.memory": 0.5}
	if got := series(); !maps.Equal(got, want) {
		t.Errorf("a whole reading is exported as %v,\nwant %v", got, want)
	}
	if got := e.statusRecordRows(t.Context()).BoxPods; got != whole {
		t.Errorf("the node's status record says %+v, want the pass's reading", got)
	}

	e.sayBoxPods(&coord.BoxPods{Runs: 2, Quota: &coord.BoxQuota{Pods: &coord.QuotaTaken{Used: 2, Hard: 0}}})
	want = map[string]float64{"open run": 2, "open check": 0, "open question": 0, "quota.taken pods": 1}
	if got := series(); !maps.Equal(got, want) {
		t.Errorf("a reading of boxes none is measured of is exported as %v,\nwant %v", got, want)
	}

	e.sayBoxPods(nil)
	if got := series(); len(got) != 0 {
		t.Errorf("a pass that read none left %v exported, want nothing", got)
	}
	if got := e.statusRecordRows(t.Context()).BoxPods; got != nil {
		t.Errorf("a pass that read none left the status record saying %+v, want nothing", got)
	}
}

// A KUBERNETES CELL KEEPING HOMES IS BUILT UNDER ITS REVISION'S ACTIVATION,
// which each home's claim records beside its setup key, so a node's watch
// leaves a home kept under a later revision than its own.
//
// NOT PARALLEL: it stands in for the cluster through kubeAPI.
func TestAKubernetesHomesCellIsBuiltUnderItsRevisionsActivation(t *testing.T) {
	cluster := kubetest.New(t)
	inCluster := kubeAPI
	kubeAPI = func() (*sandbox.KubeAPI, error) { return cluster.API(), nil }
	t.Cleanup(func() { kubeAPI = inCluster })

	spec := &config.SandboxProvider{Kubernetes: &config.KubernetesSandbox{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		RuntimeClass: "gvisor", DefaultSize: config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling: config.BoxSize{CPUMillicores: 1000, MemoryMiB: 2048}, MaxRunSeconds: 3600,
		StorageClass: "gp3-encrypted",
	}}
	activated := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	provider, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, nil, boxOwners{fleet: "node-1"}, nil, activated)
	if err != nil {
		t.Fatalf("build the kubernetes cell: %v", err)
	}
	homes, ok := provider.(*sandbox.KubeHomes)
	if !ok {
		t.Fatalf("the cell built is a %T, want one keeping homes", provider)
	}
	if !homes.Activated().Equal(activated) {
		t.Errorf("the cell was built under %v, want its revision's activation %v", homes.Activated(), activated)
	}
}
