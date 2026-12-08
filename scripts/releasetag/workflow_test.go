package main

import (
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
// the snapshot job and the tag dry run make the comparison on a pull request,
// so a build changed in only one of .goreleaser.yaml and the Makefile fails
// there, and a tag's publish job is never the first to make it.
// Mutation, red: drop -image from any job's releasetag verify.
func TestEveryReleaseCheckHoldsTheImageToTheArchives(t *testing.T) {
	t.Parallel()
	w := readWorkflow(t, "release.yml")
	var checks int
	for name, job := range w.Jobs {
		for _, s := range job.Steps {
			if !runsVerify.MatchString(s.Run) {
				continue
			}
			checks++
			if !verifiesImage.MatchString(s.Run) {
				t.Errorf("release.yml: job %s, step %q runs releasetag verify without -image", name, s.Name)
			}
		}
	}
	if checks < 3 {
		t.Errorf("release.yml runs releasetag verify in %d steps, want the snapshot job's, the tag dry run's and the publish job's", checks)
	}
}
