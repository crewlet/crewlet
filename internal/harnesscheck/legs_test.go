package harnesscheck

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// checkJob is what these tests read of the job harnesses.yml checks a harness in.
type checkJob struct {
	Strategy struct {
		Matrix struct {
			Include []struct{ Harness, Install string }
		}
	}
	Steps []jobStep
}

type jobStep struct {
	Shell, Run string
	Env        map[string]string
}

// issuesJob is what they read of the one that keeps the issues of the harnesses that broke.
type issuesJob struct {
	Steps []struct{ With struct{ Script string } }
}

func readCheckJob(t *testing.T) checkJob {
	t.Helper()
	check, _ := readJobs(t)
	return check
}

func readJobs(t *testing.T) (checkJob, issuesJob) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harnesses.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs struct {
			Check  checkJob
			Issues issuesJob
		}
	}
	if err = yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow.Jobs.Check, workflow.Jobs.Issues
}

// WHAT BROKE IS READ OFF THE REPORT'S OWN LINE, whatever word a fact goes by: a line the workflow can't
// read is a leg that could not tell, and its harness breaks every day without an issue. NOTHING BUT NAMES
// IS READ SO, since a vendor's program could write a report too.
//
// Mutations, each red: read names of letters alone; read a line of any text; head the line another way.
func TestTheWorkflowReadsEveryFactThatBroke(t *testing.T) {
	t.Parallel()
	_, issues := readJobs(t)
	var reads *regexp.Regexp
	for _, step := range issues.Steps {
		if m := regexp.MustCompile(`\[, broken\] = /(.+)/m\.exec\(report\)`).FindStringSubmatch(step.With.Script); m != nil {
			reads = regexp.MustCompile("(?m)" + m[1])
		}
	}
	if reads == nil {
		t.Fatal("no step of the issues job reads what broke off the report")
	}
	c, facts := &check{}, []string{"host", "agent-left-near-cap", "own_folder2"}
	for _, name := range facts {
		c.add(finding{fact: name, words: "it does so no more"})
	}
	want := strings.Join(facts, ", ")
	if got := reads.FindStringSubmatch(c.listed("broken", false)); got == nil || got[1] != want {
		t.Errorf("of the facts %q the workflow reads %q", want, got)
	}
	for _, forged := range []string{"host, @somebody", "`host`", "host <b>", "[host](https://example.com)"} {
		if got := reads.FindStringSubmatch("\nbroken: " + forged + "\n"); got != nil {
			t.Errorf("the workflow reads %q as facts that broke", got)
		}
	}
}

// EVERY HARNESS THIS BUILD DRIVES HAS A LEG THAT INSTALLS IT, and a rig to
// drive it with: one added to the runners alone would never be checked, and
// nothing would say so.
//
// Mutation: delete a leg of the workflow's matrix, or a rig.
func TestEveryHarnessHasALegThatInstallsIt(t *testing.T) {
	t.Parallel()
	var legs []string
	for _, leg := range readCheckJob(t).Strategy.Matrix.Include {
		legs = append(legs, leg.Harness)
		if strings.TrimSpace(leg.Install) == "" {
			t.Errorf("the %s leg installs nothing", leg.Harness)
		}
	}
	want := slices.Sorted(slices.Values(executor.Names()))
	slices.Sort(legs)
	if !slices.Equal(legs, want) {
		t.Errorf("the workflow's legs are %q, and this build drives %q", legs, want)
	}
	if got := slices.Sorted(maps.Keys(rigs)); !slices.Equal(got, want) {
		t.Errorf("the rigs are %q, and this build drives %q", got, want)
	}
}

// A LEG WHOSE INSTALLER KEEPS FAILING ENDS THERE, saying nothing of its harness:
// gone on, it finds none on PATH, and its vendor's newest release is told as
// broken. One a later try installs goes on, since a vendor's site turns a leg
// away now and then. The step runs here as GitHub runs one, which sets pipefail
// only for a step that names bash as its shell, its pauses taking no time.
//
// Mutation: drop the step's `shell: bash`, the pipefail it runs the install line
// under, a try, or a pause.
func TestALegWhoseInstallerFailedEndsThere(t *testing.T) {
	t.Parallel()
	bash := prereqtest.OnPath(t, "bash", "a leg's install step is one of its scripts", "install bash")
	steps := readCheckJob(t).Steps
	i := slices.IndexFunc(steps, func(s jobStep) bool { return s.Env["INSTALL"] != "" })
	if i < 0 {
		t.Fatal("no step of the check job runs its leg's install line")
	}
	for install, want := range map[string]struct {
		tries int
		fails bool
	}{
		"echo installed":               {tries: 1},
		`test "$(wc -l <tries)" -eq 2`: {tries: 2},
		`test "$(wc -l <tries)" -eq 3`: {tries: 3},
		"echo half of it; exit 7":      {tries: 3, fails: true},
		"exit 7 | cat":                 {tries: 3, fails: true},
	} {
		dir := t.TempDir()
		step := filepath.Join(dir, "step.sh")
		writeFile(t, step, steps[i].Run)
		for program, script := range map[string]string{"as-vendor": "echo >>tries\nexec \"$@\"", "sleep": "echo >>pauses"} {
			at := filepath.Join(dir, program)
			writeFile(t, at, "#!/bin/sh\n"+script+"\n")
			if err := os.Chmod(at, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"-e", step}
		if steps[i].Shell == "bash" {
			args = []string{"--noprofile", "--norc", "-eo", "pipefail", step}
		}
		cmd := exec.CommandContext(t.Context(), bash, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"AS_TEXT=s/^/| /", "INSTALL="+install)
		if out, err := cmd.CombinedOutput(); (err != nil) != want.fails {
			t.Errorf("an install line of %q failed its step: %t, want %t (%v)\n%s", install, err != nil, want.fails, err, out)
		}
		if tries, pauses := linesIn(t, dir, "tries"), linesIn(t, dir, "pauses"); tries != want.tries || pauses != tries-1 {
			t.Errorf("an install line of %q was tried %d times over %d pauses, want %d times and a pause between two",
				install, tries, pauses, want.tries)
		}
	}
}

// linesIn is how many lines the file name in dir holds, none where there is none.
func linesIn(t *testing.T, dir, name string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return bytes.Count(raw, []byte("\n"))
}
