package helperbuild_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// EVERY RELEASE ARCHIVE CARRIES THE HELPERS ITS ENGINE'S BOXES RUN, BESIDE THE
// BINARY: an engine from an archive looks beside itself, a container's or a
// pod's box is Linux of its own arch whatever the archive's platform, and a
// direct box is the archive's own platform. So each archive lists each Linux
// build by its exact path, and its own platform's by [helperbuild.File]'s form
// over goreleaser's template, at its root. goreleaser fails on an exact path
// that matches nothing, but an entry deleted fails nothing, so this holds the
// list. Mutation, red: drop one entry, or give it a dst.
func TestEveryReleaseArchiveCarriesTheHelpersItsBoxesRun(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Builds []struct {
			GOOS   []string `yaml:"goos"`
			GOARCH []string `yaml:"goarch"`
		} `yaml:"builds"`
		Archives []struct {
			ID    string      `yaml:"id"`
			Files []yaml.Node `yaml:"files"`
		} `yaml:"archives"`
	}
	if err = yaml.Unmarshal(raw, &release); err != nil {
		t.Fatal(err)
	}
	if len(release.Archives) == 0 {
		t.Fatal(".goreleaser.yaml declares no archives")
	}
	// AN ARCHIVE'S OWN PLATFORM IS ONE A HELPER IS BUILT FOR, or its template
	// names a file the release never made.
	for _, b := range release.Builds {
		for _, goos := range b.GOOS {
			for _, goarch := range b.GOARCH {
				if !slices.Contains(helperbuild.Platforms, helperbuild.Platform{OS: goos, Arch: goarch}) {
					t.Errorf("the release builds %s/%s, which no note helper is built for: add it to "+
						"helperbuild.Platforms", goos, goarch)
				}
			}
		}
	}
	for _, archive := range release.Archives {
		beside := map[string]bool{}
		for _, node := range archive.Files {
			var file struct {
				Src         string `yaml:"src"`
				Dst         string `yaml:"dst"`
				StripParent bool   `yaml:"strip_parent"`
			}
			if node.Kind == yaml.MappingNode {
				if err = node.Decode(&file); err != nil {
					t.Fatal(err)
				}
			}
			beside[file.Src] = file.Src != "" && file.Dst == "" && file.StripParent
		}
		for _, p := range append(helperbuild.ForHost("linux", "amd64"), helperbuild.Platform{OS: "{{ .Os }}",
			Arch: "{{ .Arch }}"}) {
			if src := "build/notehelper/" + helperbuild.File(p); !beside[src] {
				t.Errorf("archive %q does not carry %s at its root (src, strip_parent, no dst)", archive.ID, src)
			}
		}
	}
}
