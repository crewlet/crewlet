package artifactupload_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/static"
)

// THE EMBEDDED ARTIFACT TREE SERVES WHAT THE DASHBOARD BUILDS.
//
// The artifact origin serves the page runtime from `artifacts/runtime/<contract>/`,
// out of this package's embed, and the upload pipeline pins every new version to
// the newest contract embedded (artifactupload.ReleasesIn). So an engine built
// from one source and a runtime from another would leave the bridge telling a
// page one contract while the origin serves another. This reads the contract the
// source declares and holds the embed to it.
func TestTheEmbeddedArtifactTreeServesWhatTheDashboardBuilds(t *testing.T) {
	t.Parallel()
	contract, err := clientsource.Scalar(clientsource.Tree(t), "RUNTIME_CONTRACT")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(static.FS(), "artifacts/runtime/"+contract+"/runtime.js"); err != nil {
		prereqtest.Missing(t, "no build of page runtime contract "+contract+", which the dashboard's "+
			"source declares, is embedded, and this case reads it", "run `make dashboard`")
	}
	runtimes, err := fs.Sub(static.FS(), "artifacts/runtime")
	if err != nil {
		t.Fatal(err)
	}
	set, err := artifactupload.ReleasesIn(runtimes)
	if err != nil {
		t.Fatal(err)
	}
	if latest := set.Latest(); latest != contract {
		t.Errorf("a new version would pin contract %s, the newest embedded, and the "+
			"dashboard's bridge speaks %s", latest, contract)
	}
}

// THE EMBED HOLDS THE KIT THE DASHBOARD PINS, which is committed, so a source
// that moved the pin without its directory would have the engine tell every seat
// to link an older kit than the dashboard previews with.
func TestTheEmbeddedArtifactTreeHoldsTheKitTheDashboardPins(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(clientsource.Tree(t)), "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("dashboard/package.json: %v", err)
	}
	kit := manifest.Dependencies["@crewlethq/artifact-kit"]
	if kit == "" {
		t.Fatal("dashboard/package.json pins no @crewlethq/artifact-kit, so the kit the " +
			"origin serves is pinned by nothing")
	}
	for _, file := range []string{"kit.js", "kit.css", "theme.js"} {
		if _, err := fs.Stat(static.FS(), "artifacts/kit/"+kit+"/"+file); err != nil {
			t.Errorf("the dashboard pins kit %s and the embed holds no %s for it: %v "+
				"(run `make dashboard` and commit static/artifacts/kit/%s)", kit, file, err, kit)
		}
	}
}
