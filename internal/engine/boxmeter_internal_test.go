package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/schedule"
)

// THE BOX METER COUNTS THE KUBERNETES CELL BUILT FROM THE CONFIG, AND ONLY
// UNDER ITS DUTY: a pass that does not hold the duty counts nothing, and one
// that does lands every box pod's figures in the fleet store the cell was
// built over, whichever node made the pod.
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
	provider, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, nil, "node-1", fleet, time.Time{})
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
	meterManager(t.Context(), manager, held(false), nil)
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 0 {
		t.Fatalf("a pass without the duty counted %+v (%v); want nothing", got, err)
	}
	meterManager(t.Context(), manager, held(true), nil)
	if got, err := coord.BoxMeterTotals(t.Context(), fleet); err != nil || got.BoxMS != 60_000 {
		t.Fatalf("a pass holding the duty counted %+v (%v); want the pod's minute", got, err)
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
	provider, err := buildSandboxProvider(spec, nil, config.PlacementKubernetes, nil, nil, "node-1", nil, activated)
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
