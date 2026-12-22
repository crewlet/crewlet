package docsgate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// publishing is what these gates read of docs-publish.yml.
type publishing struct {
	On struct {
		WorkflowRun struct {
			Workflows []string `yaml:"workflows"`
		} `yaml:"workflow_run"`
	} `yaml:"on"`
	Concurrency struct {
		Group string `yaml:"group"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		If string `yaml:"if"`
	} `yaml:"jobs"`
}

// TestEveryWorkflowTheDocsWaitForExists holds each name docs-publish.yml watches
// to the `name:` of exactly one workflow. GitHub reports nothing when a name
// matches none, so a renamed workflow would stop the docs site's updates with no
// run red anywhere.
func TestEveryWorkflowTheDocsWaitForExists(t *testing.T) {
	t.Parallel()
	dir := workflowsDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]string{}
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); ext != ".yml" && ext != ".yaml" {
			continue
		}
		var named struct {
			Name string `yaml:"name"`
		}
		readWorkflow(t, filepath.Join(dir, entry.Name()), &named)
		files[named.Name] = append(files[named.Name], entry.Name())
	}
	watched := docsPublish(t).On.WorkflowRun.Workflows
	if len(watched) == 0 {
		t.Fatal("docs-publish.yml watches no workflow, so nothing asks the docs site to rebuild")
	}
	for _, name := range watched {
		if got := files[name]; len(got) != 1 {
			t.Errorf("docs-publish.yml watches %q, the name of %d workflows %v: want exactly one",
				name, len(got), got)
		}
	}
}

// TestADocsRunThatDoesNothingCancelsNothing holds the concurrency group of
// docs-publish.yml to the runs its first job takes. GitHub takes the group before
// it reads the job's `if:`, so a run the group counts and the job skips would
// cancel a publish and ask for none.
func TestADocsRunThatDoesNothingCancelsNothing(t *testing.T) {
	t.Parallel()
	workflow := docsPublish(t)
	words := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	const before = "github.repository == 'crewlet/crewlet' && (github.event_name != 'workflow_run' || "
	takes := words(workflow.Jobs["compare"].If)
	counts, ok := strings.CutPrefix(takes, before)
	if !ok || !strings.HasSuffix(counts, "))") {
		t.Fatalf("compare's if: is %q, want %q and then what counts of a watched run", takes, before)
	}
	counts = strings.TrimSuffix(counts, ")")
	want := "publish-docs-${{ github.event_name != 'workflow_run' && 'by hand' || " + counts +
		" && github.event.workflow_run.name || github.run_id }}"
	if got := words(workflow.Concurrency.Group); got != want {
		t.Errorf("the concurrency group is\n\t%s\nand compare's if: takes other runs than it counts: want\n\t%s", got, want)
	}
}

func workflowsDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(sourcetree.Root(t), ".github", "workflows")
}

func docsPublish(t *testing.T) publishing {
	t.Helper()
	var workflow publishing
	readWorkflow(t, filepath.Join(workflowsDir(t), "docs-publish.yml"), &workflow)
	return workflow
}

func readWorkflow(t *testing.T, file string, into any) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
}
