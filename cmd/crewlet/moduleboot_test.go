package main

import (
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// trackerPackage is a module's package and how settings name it when it was
// added as a file, so no case here can be saved by a registry.
func trackerPackage(t *testing.T) ([]byte, config.Module) {
	t.Helper()
	definition, err := os.ReadFile("../../internal/module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := pack.Write(pack.Files{Definition: definition, Logo: []byte("<svg/>"),
		Readme: []byte("# Tracker\n"), Licence: []byte("MIT\n")})
	if err != nil {
		t.Fatal(err)
	}
	_, d, _, err := (&modulekeep.Packages{Dir: t.TempDir()}).Add(archive)
	if err != nil {
		t.Fatal(err)
	}
	return archive, config.Module{Version: d.Version, Digest: pack.Digest(archive)}
}

// withTracker is a company with the module installed and nobody in it, so no
// case waits on what a seat needs.
func withTracker(m config.Module) string {
	return `{"name":"Live","modules":{"tracker":{"version":"` + m.Version + `","digest":"` + m.Digest + `"}}}`
}

// anotherNode is the packages as another node of e's company reaches them.
func anotherNode(t *testing.T, e *engine.Engine) *modulekeep.Packages {
	t.Helper()
	mine := e.Modules()
	return &modulekeep.Packages{Dir: t.TempDir(), Rows: mine.Rows, Objects: mine.Objects, Log: quiet()}
}

func runsTracker(t *testing.T, e *engine.Engine) {
	t.Helper()
	if name, _ := running(e); name != "Live" {
		t.Fatalf("the node serves %q, want Live", name)
	}
	if _, ok := e.Company().Config.Module("tracker"); !ok {
		t.Error("the company runs without its module's definition")
	}
}

// A NODE WHOSE FOLDER LOST A PACKAGE STARTS, and applies its company from the
// object store, which it reaches only once its engine is up. Until the package
// can be had it serves no company; refusing the start would leave it no way to
// get it.
func TestANodeWithoutAModulesPackageAppliesItOnceItIsReached(t *testing.T) {
	t.Parallel()
	archive, m := trackerPackage(t)
	cfg := bootstrapForStore(t, brokertest.TempDir(t))
	boot := storedBoot(t, cfg)
	serveStored(t, cfg, withTracker(m))

	e, plan := bootDecided(t, cfg, boot, tierBSeed{})
	if name, _ := running(e); name != "" {
		t.Fatalf("the engine started on %q, without the module it names", name)
	}
	reconciler, err := startReconciler(t.Context(), e, boot, plan, e.Cipher(), quiet())
	if err != nil {
		t.Fatalf("a package nobody has yet stopped the start: %v", err)
	}
	if name, _ := running(e); name != "" {
		t.Fatalf("the node serves %q, without the module it names", name)
	}

	peer := anotherNode(t, e)
	if _, _, _, err := peer.Add(archive); err != nil {
		t.Fatal(err)
	}
	if err := peer.Keep(t.Context(), map[string]config.Module{"tracker": m}); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.Tick(t.Context()); err != nil {
		t.Fatalf("the tick after the package arrived: %v", err)
	}
	runsTracker(t, e)
}

// A NODE WITH ITS OWN COPY STARTS ON ITS COMPANY, before anything outside its
// disk has answered.
func TestANodeStartsOnTheModulesInItsFolder(t *testing.T) {
	t.Parallel()
	archive, m := trackerPackage(t)
	cfg := bootstrapForStore(t, brokertest.TempDir(t))
	boot := storedBoot(t, cfg)
	serveStored(t, cfg, withTracker(m))
	if _, _, _, err := (&modulekeep.Packages{Dir: modulekeep.Dir(boot.Store.Path)}).Add(archive); err != nil {
		t.Fatal(err)
	}

	e, _ := bootDecided(t, cfg, boot, tierBSeed{})
	runsTracker(t, e)
}

// A FILE'S MODULES ARE KEPT FOR THE COMPANY before the fleet is pointed at it:
// a node that joins later has no other way to a package added as a file.
func TestAFirstBootsFileHasItsModulesKept(t *testing.T) {
	t.Parallel()
	archive, m := trackerPackage(t)
	cfg := bootstrapForStore(t, brokertest.TempDir(t))
	boot := storedBoot(t, cfg)
	company, err := config.DecodeCompany([]byte(withTracker(m)))
	if err != nil {
		t.Fatal(err)
	}

	// WITH THE PACKAGE NOWHERE, the import is refused and names the module.
	e, plan := bootDecided(t, cfg, boot, seedOf(company))
	_, err = startReconciler(t.Context(), e, boot, plan, e.Cipher(), quiet())
	if err == nil || !strings.Contains(err.Error(), "modules.tracker") {
		t.Fatalf("a file naming a module nobody has says %v", err)
	}
	if _, pointed, err := e.Backends().Fleet.Target(t.Context()); err != nil || pointed {
		t.Fatalf("a refused file is what the fleet runs (%v, %v)", pointed, err)
	}

	if _, _, _, err := e.Modules().Add(archive); err != nil {
		t.Fatal(err)
	}
	if _, err := startReconciler(t.Context(), e, boot, plan, e.Cipher(), quiet()); err != nil {
		t.Fatalf("startReconciler: %v", err)
	}
	runsTracker(t, e)
	if _, err := e.Modules().Rows.Module(t.Context(), objstore.HashOf(archive),
		statelog.Freshness{Level: statelog.ReadSession}); err != nil {
		t.Errorf("the company keeps no copy (%v is what none reads as)", artifactsdomain.ErrModuleNotKept)
	}
	if _, err := anotherNode(t, e).Definition(t.Context(), "tracker", m); err != nil {
		t.Errorf("another node can't read the module: %v", err)
	}
}
