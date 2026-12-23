package harnesscheck

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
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

func readCheckJob(t *testing.T) checkJob {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harnesses.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct{ Jobs struct{ Check checkJob } }
	if err = yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow.Jobs.Check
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

// A LEG WHOSE INSTALLER FAILED ENDS THERE, saying nothing of its harness: gone
// on, it finds none on PATH, and its vendor's newest release is told as broken.
// The step runs here as GitHub runs one, which sets pipefail only for a step
// that names bash as its shell.
//
// Mutation: drop the step's `shell: bash`, or the pipefail it runs the install
// line under.
func TestALegWhoseInstallerFailedEndsThere(t *testing.T) {
	t.Parallel()
	bash := prereqtest.OnPath(t, "bash", "a leg's install step is one of its scripts", "install bash")
	steps := readCheckJob(t).Steps
	i := slices.IndexFunc(steps, func(s jobStep) bool { return s.Env["INSTALL"] != "" })
	if i < 0 {
		t.Fatal("no step of the check job runs its leg's install line")
	}
	dir := t.TempDir()
	step, vendor := filepath.Join(dir, "step.sh"), filepath.Join(dir, "as-vendor")
	writeFile(t, step, steps[i].Run)
	writeFile(t, vendor, "#!/bin/sh\nexec \"$@\"\n")
	if err := os.Chmod(vendor, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"-e", step}
	if steps[i].Shell == "bash" {
		args = []string{"--noprofile", "--norc", "-eo", "pipefail", step}
	}
	for install, fails := range map[string]bool{"echo installed": false, "echo half of it; exit 7": true, "exit 7 | cat": true} {
		cmd := exec.CommandContext(t.Context(), bash, args...)
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "AS_TEXT=s/^/| /", "INSTALL="+install)
		if out, err := cmd.CombinedOutput(); (err != nil) != fails {
			t.Errorf("an install line of %q failed its step: %t, want %t (%v)\n%s", install, err != nil, fails, err, out)
		}
	}
}
