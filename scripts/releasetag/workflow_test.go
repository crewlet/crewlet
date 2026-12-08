package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// workflow is the part of a GitHub Actions workflow these tests read.
type workflow struct {
	On   yaml.Node `yaml:"on"`
	Jobs map[string]struct {
		Needs needs  `yaml:"needs"`
		Steps []step `yaml:"steps"`
	} `yaml:"jobs"`
}

type step struct {
	Name string `yaml:"name"`
	Uses string `yaml:"uses"`
	Run  string `yaml:"run"`
}

// needs is a job's `needs:`, written as one job or a list of them.
type needs []string

func (n *needs) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		*n = needs{v.Value}
		return nil
	}
	return v.Decode((*[]string)(n))
}

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err = yaml.Unmarshal(raw, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

var (
	verifiesImage = regexp.MustCompile(`releasetag verify\b[^\n]*\s-image\s`)
	runsVerify    = regexp.MustCompile(`releasetag verify\b`)
)

// AN IMAGE TAG MOVES ONLY ONCE EVERY CHECK OF THAT IMAGE HAS PASSED: the job
// that tags it needs the scan, and signs it first; a release's also holds the
// image's binaries to the archives' (releasetag verify -image) before any tag
// names it, since a tag is public the moment it moves.
// Mutation, red: move release.yml's tag step above its verify step, drop the
// scan from a publish job's needs, or move a sign step below its tag step.
func TestAnImageTagMovesOnlyAfterEveryCheckOfThatImage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file          string
		holdsBinaries bool
	}{
		{"release.yml", true},
		{"main-image.yml", false},
	} {
		w := readWorkflow(t, tc.file)
		var tagging int
		for name, job := range w.Jobs {
			tags := slices.IndexFunc(job.Steps, func(s step) bool {
				return strings.Contains(s.Run, "imagetools create")
			})
			if tags < 0 {
				continue
			}
			tagging++
			scanned := slices.ContainsFunc(job.Needs, func(need string) bool {
				return slices.ContainsFunc(w.Jobs[need].Steps, func(s step) bool {
					return strings.HasPrefix(s.Uses, "aquasecurity/trivy-action@")
				})
			})
			if !scanned {
				t.Errorf("%s: job %s tags an image but needs no job that scans it (needs: %v)", tc.file, name, job.Needs)
			}
			before := job.Steps[:tags]
			if !slices.ContainsFunc(before, func(s step) bool {
				return strings.Contains(s.Run, "cosign sign ")
			}) {
				t.Errorf("%s: job %s tags the image before it signs it", tc.file, name)
			}
			if tc.holdsBinaries && !slices.ContainsFunc(before, func(s step) bool {
				return verifiesImage.MatchString(s.Run)
			}) {
				t.Errorf("%s: job %s tags the image before releasetag verify -image holds its binaries to the archives'", tc.file, name)
			}
		}
		if tagging == 0 {
			t.Errorf("%s: no job runs `imagetools create`, so nothing here was checked: follow the tag step", tc.file)
		}
	}
}

// EVERY CHECK OF GORELEASER'S OUTPUT ALSO HOLDS THE IMAGE'S BINARIES TO IT:
// release-check.yml's snapshot makes the comparison on a pull request, so a
// build changed in only one of .goreleaser.yaml and the Makefile fails there,
// and a tag's publish job is never the first to make it.
// Mutation, red: drop -image from either workflow's releasetag verify, or drop
// the verify step from either.
func TestEveryReleaseCheckHoldsTheImageToTheArchives(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"release.yml", "release-check.yml"} {
		w := readWorkflow(t, file)
		var checks int
		for name, job := range w.Jobs {
			for _, s := range job.Steps {
				if !runsVerify.MatchString(s.Run) {
					continue
				}
				checks++
				if !verifiesImage.MatchString(s.Run) {
					t.Errorf("%s: job %s, step %q runs releasetag verify without -image", file, name, s.Name)
				}
			}
		}
		if checks == 0 {
			t.Errorf("%s runs no releasetag verify: its goreleaser output is held to nothing", file)
		}
	}
}

// A `v*` TAG STARTS release.yml AND NOTHING ELSE, AND release.yml STARTS FOR
// NOTHING ELSE: two workflows on one tag race to create its Release, and
// docs-publish.yml reads every successful release.yml run as a published
// version, so another trigger there republishes the site for a release that
// never happened. A push trigger runs for tags unless it filters only branches
// (GitHub's rule for a push with branch or tag filters).
// Mutation, red: add `workflow_dispatch:` or `pull_request:` to release.yml,
// or `tags: ["v*"]` (or a bare `push:`) to another workflow.
func TestOnlyTheReleaseWorkflowRunsForAVersionTag(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(sourcetree.Root(t), ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var read int
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		read++
		triggers := triggersOf(t, e.Name(), readWorkflow(t, e.Name()).On)
		if e.Name() == "release.yml" {
			push, ok := triggers["push"]
			if len(triggers) != 1 || !ok {
				t.Errorf("release.yml runs on %v, want a push of a v* tag alone", slices.Sorted(maps.Keys(triggers)))
				continue
			}
			if want := map[string][]string{"tags": {"v*"}}; !maps.EqualFunc(push, want, slices.Equal) {
				t.Errorf("release.yml's push filters are %v, want %v", push, want)
			}
			continue
		}
		push, ok := triggers["push"]
		if !ok {
			continue
		}
		_, branches := push["branches"]
		_, branchesIgnore := push["branches-ignore"]
		_, tags := push["tags"]
		_, tagsIgnore := push["tags-ignore"]
		if tags || tagsIgnore || (!branches && !branchesIgnore) {
			t.Errorf("%s runs for a pushed tag (push filters %v): only release.yml may", e.Name(), push)
		}
	}
	if read == 0 {
		t.Fatalf("no workflow under %s: nothing was checked", dir)
	}
}

// triggersOf reads a workflow's `on:` in each of its three spellings (an
// event, a list of them, or a map), giving each event its filters: a list of
// patterns per filter key.
func triggersOf(t *testing.T, file string, on yaml.Node) map[string]map[string][]string {
	t.Helper()
	triggers := map[string]map[string][]string{}
	switch on.Kind {
	case yaml.ScalarNode:
		triggers[on.Value] = nil
	case yaml.SequenceNode:
		for _, event := range on.Content {
			triggers[event.Value] = nil
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			filters := map[string][]string{}
			if config := on.Content[i+1]; config.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(config.Content); j += 2 {
					var patterns []string
					if err := config.Content[j+1].Decode(&patterns); err != nil {
						// Not a pattern list (a schedule's or dispatch's inputs).
						patterns = nil
					}
					filters[config.Content[j].Value] = patterns
				}
			}
			triggers[on.Content[i].Value] = filters
		}
	default:
		t.Fatalf("%s: no `on:` this suite can read", file)
	}
	return triggers
}
