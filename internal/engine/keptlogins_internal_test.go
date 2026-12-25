package engine

import (
	"fmt"
	"go/ast"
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

// WHAT WAITS IS TRIED BEFORE THE NODE SIGNS IN: the first check of its sign-ins and the first
// read of their plans would use the login a refresh spent.
//
// Read from the source: both run on loops of their own, so an order that is wrong shows in a
// run only by luck.
//
// Mutation: try them after either is started.
func TestAKeptLoginIsTriedBeforeTheNodeSignsIn(t *testing.T) {
	t.Parallel()
	var calls []string
	for _, file := range enginePackage(t) {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "New" {
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if f, ok := call.Fun.(*ast.SelectorExpr); ok {
							calls = append(calls, f.Sel.Name)
						}
					}
					return true
				})
			}
		}
	}
	tried := slices.Index(calls, "tryKeptLogins")
	for _, after := range []string{"startHostLogins", "startPlanReads"} {
		if at := slices.Index(calls, after); tried < 0 || at < tried {
			t.Errorf("the node's start calls %s at %d and tryKeptLogins at %d, want the kept logins tried first", after, at, tried)
		}
	}
}
