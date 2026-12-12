package store_test

import (
	"encoding/json"
	"go/build"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE RELEASE MATRIX IS THE DRIVER'S MATRIX (ADR-0007), written three times in
// formats that cannot share one list: the Makefile's CROSS_TARGETS, which
// ci.yml's cross job compiles; .goreleaser.yaml's builds, which ship; and its
// notices hook's -targets, whose modules every archive's notices must cover.
// Each must be exactly the platforms on which platform.go leaves the store
// buildable, of every platform the toolchain knows. Mutation, red: drop a pair
// from any of the three, or widen platform.go's constraint.
func TestTheReleaseMatrixIsTheDriversMatrix(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	want := storePlatforms(t, filepath.Join(root, "internal", "store"))
	lists := map[string][]string{"the Makefile's CROSS_TARGETS": crossTargets(t, root)}
	builds, notices := releaseTargets(t, root)
	for id, targets := range builds {
		lists[".goreleaser.yaml's build "+id] = targets
	}
	lists[".goreleaser.yaml's notices hook -targets"] = notices
	for _, name := range slices.Sorted(maps.Keys(lists)) {
		got := slices.Sorted(slices.Values(lists[name]))
		unique := slices.Compact(slices.Clone(got))
		if len(unique) != len(got) {
			t.Errorf("%s names a target twice: %v", name, got)
		}
		if !slices.Equal(unique, want) {
			t.Errorf("%s is %v; the store builds for %v (internal/store/platform.go)", name, unique, want)
		}
	}
}

// storePlatforms is every GOOS/GOARCH pair the toolchain knows on which the
// go command leaves out platform.go, whose constraint names the supported set,
// so the store compiles. The toolchain is the caller's (CREWLET_GO), for the
// reason internal/solo/partition gives at goCommand.
func storePlatforms(t *testing.T, dir string) []string {
	t.Helper()
	goCmd := os.Getenv("CREWLET_GO")
	if goCmd == "" {
		goCmd = "go"
	}
	cmd := exec.CommandContext(t.Context(), goCmd, "tool", "dist", "list", "-json")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s tool dist list: %v\n%s", goCmd, err, stderr.String())
	}
	var known []struct{ GOOS, GOARCH string }
	if err = json.Unmarshal(out, &known); err != nil {
		t.Fatal(err)
	}
	var platforms []string
	for _, p := range known {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = p.GOOS, p.GOARCH, false
		refused, err := ctx.MatchFile(dir, "platform.go")
		if err != nil {
			t.Fatal(err)
		}
		if !refused {
			platforms = append(platforms, p.GOOS+"/"+p.GOARCH)
		}
	}
	slices.Sort(platforms)
	return platforms
}

// crossTargets is the Makefile's CROSS_TARGETS, from its one assignment.
func crossTargets(t *testing.T, root string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	assigned := regexp.MustCompile(`(?m)^CROSS_TARGETS[ \t]*[:?+]?=(.*)$`).FindAllSubmatch(raw, -1)
	if len(assigned) != 1 {
		t.Fatalf("the Makefile assigns CROSS_TARGETS %d times; this test reads one assignment", len(assigned))
	}
	value := string(assigned[0][1])
	if strings.HasSuffix(strings.TrimSpace(value), `\`) {
		t.Fatal("the Makefile's CROSS_TARGETS continues past its line; this test reads one line")
	}
	return strings.Fields(value)
}

// releaseTargets reads .goreleaser.yaml: each build's goos × goarch, by id,
// and the -targets of the before hook that runs scripts/notices.
func releaseTargets(t *testing.T, root string) (builds map[string][]string, notices []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Before struct {
			Hooks []yaml.Node `yaml:"hooks"`
		} `yaml:"before"`
		Builds []struct {
			ID      string      `yaml:"id"`
			GOOS    []string    `yaml:"goos"`
			GOARCH  []string    `yaml:"goarch"`
			Targets []string    `yaml:"targets"`
			Ignore  []yaml.Node `yaml:"ignore"`
		} `yaml:"builds"`
	}
	if err = yaml.Unmarshal(raw, &release); err != nil {
		t.Fatal(err)
	}
	if len(release.Builds) == 0 {
		t.Fatal(".goreleaser.yaml declares no builds")
	}
	builds = map[string][]string{}
	for _, b := range release.Builds {
		// goos × goarch is the one shape read here: goreleaser builds its own
		// defaults for an empty list, and targets or ignore reshape the matrix.
		if len(b.GOOS) == 0 || len(b.GOARCH) == 0 || len(b.Targets) > 0 || len(b.Ignore) > 0 {
			t.Fatalf("build %q must list goos and goarch, and set neither targets nor ignore, for this test to read it", b.ID)
		}
		for _, goos := range b.GOOS {
			for _, goarch := range b.GOARCH {
				builds[b.ID] = append(builds[b.ID], goos+"/"+goarch)
			}
		}
	}
	hooks := 0
	for _, hook := range release.Before.Hooks {
		command := hook.Value
		if hook.Kind == yaml.MappingNode {
			var h struct {
				Cmd string `yaml:"cmd"`
			}
			if err = hook.Decode(&h); err != nil {
				t.Fatal(err)
			}
			command = h.Cmd
		}
		args := strings.Fields(command)
		if !slices.Contains(args, "./scripts/notices") {
			continue
		}
		hooks++
		for i, arg := range args {
			name, value, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			if !strings.HasPrefix(arg, "-") || name != "targets" {
				continue
			}
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			notices = strings.Split(value, ",")
		}
	}
	if hooks != 1 {
		t.Fatalf(".goreleaser.yaml has %d before hooks running ./scripts/notices, want 1", hooks)
	}
	if notices == nil {
		t.Fatal(".goreleaser.yaml's notices hook passes no -targets")
	}
	return builds, notices
}
