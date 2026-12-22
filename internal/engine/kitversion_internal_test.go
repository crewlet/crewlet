package engine

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/static"
)

// AN ENGINE BUILT WITHOUT THE PAGE RUNTIME READS NO CONTRACT, AND NO ERROR, from
// what it embeds, so its publish pipeline and its renderer are built and refuse
// only what needs the runtime. A dot-file is embedded (package static's `all:`),
// so the directory may be there holding its .gitignore, or not at all.
func TestAnEngineWithoutThePageRuntimeReadsNoContract(t *testing.T) {
	t.Parallel()
	for name, embedded := range map[string]fstest.MapFS{
		"no artifact tree":     {"dashboard/.gitignore": {}},
		"no runtime directory": {"artifacts/kit/0.1.0/kit.css": {}},
		"only its gitignore":   {"artifacts/runtime/.gitignore": {}},
	} {
		set, err := embeddedReleases(embedded, runtimeTree)
		if err != nil || set.Latest() != "" || len(set.Versions()) != 0 {
			t.Errorf("%s: read contracts %v, %v", name, set.Versions(), err)
		}
	}
}

// EVERY SEAT IS TOLD THE NEWEST KIT THIS BUILD EMBEDS. The artifacts skill
// links `/_crewlet/kit/${crewlet_kit_version}/`, and a page pinned to an older
// kit never reads a newer one's brand slots, so a stale value silently keeps
// agents' pages off the company's brand. It is the embedded tree's newest
// release whatever the company declares, variables of its own or none.
// (static's TestTheNewestKitIsTheLedgersLast holds that release to the
// ledger's end.)
func TestEverySkillIsToldTheNewestEmbeddedKit(t *testing.T) {
	t.Parallel()
	tree, err := fs.Sub(static.FS(), kitTree)
	if err != nil {
		t.Fatal(err)
	}
	kits, err := artifactupload.ReleasesIn(tree)
	if err != nil {
		t.Fatal(err)
	}
	want := kits.Latest()
	if want == "" {
		t.Fatal("the build embeds no artifact kit, so this case certifies nothing")
	}
	if got := kitVersion(); got != want {
		t.Fatalf("kitVersion() = %q, want the newest embedded kit %q", got, want)
	}
	for name, c := range map[string]*Company{
		"a company with no variables": {Config: &config.Company{}},
		"a company with its own":      {Config: &config.Company{SkillVariables: map[string]string{"wiki": "https://wiki.example.com"}}},
	} {
		vars := skillVariables(config.NewResolver(), c, "", kitVersion())
		if got := vars[config.ReservedKitVersionVariable]; got != want {
			t.Errorf("%s: ${%s} = %q, want %q", name, config.ReservedKitVersionVariable, got, want)
		}
	}
}
