package helperbuild_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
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

// A RELEASE STAMPS ITS HELPERS WITH ITS TAG AND ITS ENGINE WITH THEIR SOURCE:
// the before hook builds the helpers stamped with the version the engine
// records (internal/version.value's template), for `go install …@<tag>` to
// take them, and writes their digest to the file the engine's own -X reads,
// so a release engine takes its archive's helpers and no other source's.
// goreleaser fails on a file that is missing, but a hook or ldflag deleted
// fails nothing until an executor launch. Mutations, red: drop the hook's
// -release or -digest-file, or the engine's digest stamp; read another file;
// let the hook inherit the build's GOOS.
func TestAReleaseStampsItsHelpersWithItsTagAndItsEngineWithTheirSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Before struct {
			Hooks []struct {
				Cmd string   `yaml:"cmd"`
				Env []string `yaml:"env"`
			} `yaml:"hooks"`
		} `yaml:"before"`
		Builds []struct {
			ID      string   `yaml:"id"`
			LDFlags []string `yaml:"ldflags"`
		} `yaml:"builds"`
	}
	if err = yaml.Unmarshal(raw, &release); err != nil {
		t.Fatal(err)
	}
	var hook, env []string
	for _, h := range release.Before.Hooks {
		if f := strings.Fields(h.Cmd); len(f) > 2 && f[0] == "go" && f[2] == "./scripts/notehelper" {
			hook, env = f, h.Env
		}
	}
	// THE HOOK RUNS FOR THE HOST: `make image` sets GOOS=linux for goreleaser,
	// and a hook inheriting it builds a helper builder its host cannot run.
	for _, want := range []string{"GOOS={{ .Runtime.Goos }}", "GOARCH={{ .Runtime.Goarch }}"} {
		if !slices.Contains(env, want) {
			t.Errorf("the helpers' hook sets %q, without %s", env, want)
		}
	}
	flag := func(name string) string {
		if i := slices.Index(hook, name); i >= 0 && i+1 < len(hook) {
			return hook[i+1]
		}
		return ""
	}
	digestFile := flag("-digest-file")
	if hook == nil || digestFile == "" {
		t.Fatalf("no before hook runs ./scripts/notehelper with -digest-file: %+v", release.Before.Hooks)
	}
	for _, b := range release.Builds {
		if b.ID != "crewlet" {
			continue
		}
		stamps := map[string]string{}
		for _, ld := range b.LDFlags {
			if v, ok := strings.CutPrefix(ld, "-X "); ok {
				name, value, _ := strings.Cut(v, "=")
				stamps[name] = value
			}
		}
		if want := `{{ mustReadFile "` + digestFile + `" }}`; stamps[helpersource.DigestVar] != want {
			t.Errorf("the engine stamps %s with %q, want %q, the digest the hook writes", helpersource.DigestVar,
				stamps[helpersource.DigestVar], want)
		}
		const version = "github.com/crewlet/crewlet/internal/version.value"
		if got := strings.Join(hook[slices.Index(hook, "-release")+1:], " "); stamps[version] == "" ||
			!strings.HasPrefix(got, stamps[version]+" ") {
			t.Errorf("the helpers are stamped with -release %q, want the engine's version %q", got, stamps[version])
		}
		return
	}
	t.Fatal(".goreleaser.yaml declares no build crewlet")
}
