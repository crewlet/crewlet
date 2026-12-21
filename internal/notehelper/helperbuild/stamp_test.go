package helperbuild_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
)

// A HELPER BUILD CARRIES THE SOURCE IT WAS BUILT FROM, AND A RELEASE'S ITS TAG:
// the engine finds the stamp it requires in a helper's bytes
// (internal/sandbox/executor's sameSource), and is itself stamped with the
// digest Build returns, so the two must be the source as it stands. A build
// for no release carries no tag's stamp. Mutations, red: drop either -X from
// Build; return a digest other than the source's.
func TestAHelperBuildCarriesItsSourceAndARelease(t *testing.T) {
	t.Parallel()
	source, err := helperbuild.SourceDigest(t.Context(), helperbuild.GoCommand())
	if err != nil {
		t.Fatal(err)
	}
	const tag = "v0.0.0-stamp.1"
	for _, release := range []string{tag, ""} {
		dir := t.TempDir()
		p := helperbuild.Platforms[0]
		digest, err := helperbuild.Build(t.Context(), helperbuild.GoCommand(), dir, []helperbuild.Platform{p}, release)
		if err != nil {
			t.Fatal(err)
		}
		if digest != source {
			t.Errorf("Build answered the digest %s, but the helper's source is %s", digest, source)
		}
		helper, err := os.ReadFile(filepath.Join(dir, helperbuild.File(p)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(helper, []byte(source)) {
			t.Errorf("the %s build for release %q does not carry its source digest %s", p, release, source)
		}
		if got := bytes.Contains(helper, []byte(helpersource.ReleaseStamp(tag))); got != (release == tag) {
			t.Errorf("the %s build for release %q carries %s's stamp: %t", p, release, tag, got)
		}
	}
}
