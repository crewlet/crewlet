package artifactupload_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/static"
)

// THE ENGINE AND THE DASHBOARD NAME ONE CONTRACT. The build writes the runtime
// of the contract the dashboard's source declares, and the engine publishes on
// its own constant and tells an operator from it whether the runtime is missing
// or the node is old, so a source that moved one alone would refuse every page
// with the wrong advice.
func TestTheEngineAndTheDashboardNameOneContract(t *testing.T) {
	t.Parallel()
	contract, err := clientsource.Scalar(clientsource.Tree(t), "RUNTIME_CONTRACT")
	if err != nil {
		t.Fatal(err)
	}
	if contract != artifacts.RuntimeContract {
		t.Fatalf("the dashboard's source builds page runtime contract %s (RUNTIME_CONTRACT) and "+
			"artifacts.RuntimeContract is %s: move the two together", contract, artifacts.RuntimeContract)
	}
}

// THE EMBEDDED ARTIFACT TREE SERVES WHAT THE DASHBOARD BUILDS: the origin serves
// the page runtime from `artifacts/runtime/<contract>/`, out of this embed, so a
// built engine holds the contract it publishes on, and none newer.
func TestTheEmbeddedArtifactTreeServesWhatTheDashboardBuilds(t *testing.T) {
	t.Parallel()
	contract := artifacts.RuntimeContract
	if _, err := fs.Stat(static.FS(), "artifacts/runtime/"+contract+"/runtime.js"); err != nil {
		prereqtest.Missing(t, "no build of page runtime contract "+contract+", this source's own, "+
			"is embedded, and this case reads it", "run `make dashboard`")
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
		t.Errorf("the newest contract embedded is %s, and a new version pins %s", latest, contract)
	}
}

// THE EMBED HOLDS THE KIT THE DASHBOARD PINS, which is committed, so a source
// that moved the pin without its directory would have the engine tell every seat
// to link an older kit than the dashboard previews with.
func TestTheEmbeddedArtifactTreeHoldsTheKitTheDashboardPins(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(clientsource.Tree(t).Dir()), "package.json"))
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
