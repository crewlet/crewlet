package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/kubeapi"
	"github.com/crewlet/crewlet/internal/kubeapi/kubeapitest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/schedule"
)

// THE BOX METER COUNTS THE KUBERNETES CELL BUILT FROM THE CONFIG, AND ONLY
// UNDER ITS DUTY: a pass that does not hold the duty counts nothing, and one
// that does lands every box pod's figures in the fleet store the cell was
// built over, whichever node made the pod.
//
// NOT PARALLEL: it stands in for the cluster through kubeAPI.
func TestTheBoxMeterCountsTheCellOnlyUnderItsDuty(t *testing.T) {
	api := kubeapitest.New(t)
	api.SetNow(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	inCluster := kubeAPI
	kubeAPI = func() (*kubeapi.Client, error) { return api.Client(t), nil }
	t.Cleanup(func() { kubeAPI = inCluster })

	fleet := coordmem.NewFleet()
	spec := &config.SandboxProvider{Kubernetes: &config.KubernetesSandbox{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		RuntimeClass: "gvisor", DefaultSize: config.BoxSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling: config.BoxSize{CPUMillicores: 1000, MemoryMiB: 2048}, MaxRunSeconds: 3600,
	}}
	provider, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, "node-1", fleet)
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
	if _, err := api.Client(t).CreatePod(t.Context(), "acme-box", &kubeapi.Pod{Metadata: kubeapi.ObjectMeta{
		Name: "box-00000000000a", Labels: map[string]string{"app.kubernetes.io/managed-by": "crewlet",
			"app.kubernetes.io/component": "box", "crewlet.ai/box-owner": "node-2", "crewlet.ai/box-for": "run"},
	}}); err != nil {
		t.Fatal(err)
	}
	api.Ready("box-00000000000a", "10.0.0.9")
	api.Advance(time.Minute)

	held := func(yes bool) schedule.DutyFunc {
		return func(context.Context) (bool, error) { return yes, nil }
	}
	meterManager(t.Context(), manager, held(false))
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 0 {
		t.Fatalf("a pass without the duty counted %+v (%v); want nothing", got, err)
	}
	meterManager(t.Context(), manager, held(true))
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 60_000 {
		t.Fatalf("a pass holding the duty counted %+v (%v); want the pod's minute", got, err)
	}
}
