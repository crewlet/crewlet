package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// A SIGN-IN KEPT PAST ITS BOX OUTSTAYS NO MOVE OFF THE NODE'S HOST: one waits here past its
// week, under a company whose boxes are all in a cluster, and goes as the node starts; the
// next goes with its sweep. Nothing else looks there: such a company has no backend to.
//
// NOT PARALLEL: it stands in for the cluster through kubeAPI.
//
// Mutations: have the sandbox's waiter alone try them; wait for the first sweep; read the
// default box root whatever the company names.
func TestALoginKeptPastItsBoxGoesWithoutALocalCell(t *testing.T) {
	cluster := kubetest.New(t)
	inCluster := kubeAPI
	kubeAPI = func() (*sandbox.KubeAPI, error) { return cluster.API(), nil }
	t.Cleanup(func() { kubeAPI = inCluster })
	root := t.TempDir()
	kept := filepath.Join(root, "logins", "box-1")
	keep := func() {
		record := filepath.Join(kept, "records", "credentials.json")
		if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(record, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-8 * 24 * time.Hour)
		if err := os.Chtimes(record, old, old); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(when string) {
		t.Helper()
		if _, err := os.Lstat(kept); !os.IsNotExist(err) {
			t.Errorf("%s the login kept past its week lies there still: %v", when, err)
		}
	}
	keep()
	e := newSandboxNode(t, parseCompany(t, fmt.Sprintf(`
name: Nimbus
providers:
  sandbox:
    local: {state_dir: %q}
    kubernetes:
      namespace: acme-box
      image: registry.example/box@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
      runtime_class: gvisor
      default_size: {cpu_millicores: 500, memory_mib: 1024}
      ceiling: {cpu_millicores: 2000, memory_mib: 4096}
      max_run_seconds: 21600
    default_run_in: kubernetes
roles:
  - name: Founder
    handle: founder
    kind: human
`, root)))
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := e.sandboxManager().Placements(); !slices.Equal(got, []sandbox.Placement{sandbox.Kubernetes}) {
		t.Fatalf("the premise: the company's cells are %v, want the cluster alone", got)
	}
	gone("once the node started,")
	keep()
	if _, err := jobNamed(t, e.maintenanceJobs(), "sandbox_kept_logins").Run(t.Context(), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	gone("after a sweep,")
}
