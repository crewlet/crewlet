package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE EXECUTOR'S HARNESS: this test binary again, standing in for Claude Code
// inside a real `direct` box, as [standintest.Run] (go doc
// ./internal/e2e/standintest). Only the `claude` on the box's PATH stands in
// ([codingShim]); the model that answers it is the scripted one
// ([scriptedModel.callOnExecute]).

// codingModel is the model the coder entry names ([codingEntry]), which a run
// is handed on its argv.
const codingModel = "claude-golden"

// codingShim is the `claude` a setup step installs on a box's PATH: a script
// re-executing this binary as the stand-in, answering from the model at
// endpoint.
//
// THE SAME FORK-BOMB GUARD as [scriptedEntry]'s: a child that somehow lost
// [standintest.HarnessEnv] falls through to the suite with a filter matching
// nothing.
// And GORACE, for the reason that entry sets it; and the file a case moves the
// release in ([standintest.VersionFileEnv]), versionFile.
func codingShim(endpoint, versionFile string) string {
	return fmt.Sprintf("#!/bin/sh\n"+
		"# The executor's harness: the e2e test binary, standing in for Claude\n"+
		"# Code. See internal/e2e/codingcli_test.go.\n"+
		"exec env %s=%s %s=%s %s=%s %s '-test.run=^$' \"$@\"\n",
		standintest.HarnessEnv, shellword.Quote(endpoint), standintest.VersionFileEnv, shellword.Quote(versionFile),
		procgrouptest.GORACE, shellword.Quote(procgrouptest.StandInRaceOptions()),
		shellword.Quote(scriptedHarnessBinary))
}

// writeCodingShim writes [codingShim] for endpoint under dir and returns its
// path.
func writeCodingShim(dir, endpoint string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "claude")
	return path, os.WriteFile(path, []byte(codingShim(endpoint, codingVersionFile(path))), 0o755)
}

// codingVersionFile is the file the shim at shim answers `claude --version`
// from where it exists ([standintest.VersionFileEnv]): beside the shim, outside
// every box, and none until a case writes it.
func codingVersionFile(shim string) string {
	return filepath.Join(filepath.Dir(shim), "version")
}

// codingSandbox is the providers.sandbox block every company here runs its
// executors under: a `direct` box under boxes, whose one setup step installs
// the shim at shim as the box's `claude` — indented to sit under `providers:`.
//
// `direct` BECAUSE THE POINT IS THE ENGINE'S PROTOCOL: a container would make
// the suite need Docker, and the container argv and the path escape guards
// have their own tests in internal/sandbox.
//
// THE BOX'S BIN DIRECTORY IS ON THE RUN'S PATH: the wrapper prepends
// `$HOME/.crewlet/bin` to the login shell's PATH, so a harness a setup step copies
// there is the `claude` the run's command line names.
func codingSandbox(boxes, shim string) string {
	return fmt.Sprintf(`  sandbox:
    default_run_in: direct
    local:
      state_dir: %q
    setup:
      - name: coding-cli
        commands:
          - %q
        brief: The stand-in harness is installed.
`, boxes, `mkdir -p "$HOME/.crewlet/bin" && cp `+shellword.Quote(shim)+
		` "$HOME/.crewlet/bin/claude" && chmod +x "$HOME/.crewlet/bin/claude"`)
}

// endBoxes ends what the runs and checks of a model's nodes left in its boxes,
// once those nodes are stopped: a `direct` box's job outlives its engine by
// design ([sandbox.Sandbox]'s StartBackground), so a case that ends mid-run
// would leave it writing under the directory the case is about to remove.
//
// AS EACH ENGINE THAT MADE ONE: a backend lists its own engine's boxes alone
// ([sandbox.EngineID]), and one opened without an id finds no node's.
func endBoxes(t *testing.T, boxes string) {
	t.Helper()
	makers, err := boxMakers(boxes)
	if err != nil {
		t.Errorf("read what made the boxes under %s: %v", boxes, err)
	}
	ctx := context.WithoutCancel(t.Context())
	for _, engine := range makers {
		local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: boxes,
			Engine: func() (uuid.UUID, error) { return engine, nil }})
		if err != nil {
			t.Errorf("open the boxes of engine %s under %s: %v", engine, boxes, err)
			continue
		}
		runs, runsErr := local.RunBoxes(ctx)
		checks, checksErr := local.CheckBoxes(ctx)
		if err := errors.Join(runsErr, checksErr); err != nil {
			t.Errorf("list the boxes of engine %s under %s: %v", engine, boxes, err)
		}
		// A container is its own case's to remove, through its runtime.
		var left []string
		for _, box := range runs {
			if box.Placement == sandbox.Direct {
				left = append(left, box.SandboxID)
			}
		}
		for _, box := range checks {
			if box.Placement == sandbox.Direct {
				left = append(left, box.SandboxID)
			}
		}
		for _, id := range left {
			if err := local.Kill(ctx, id); err != nil {
				t.Errorf("end the box %s: %v", id, err)
			}
		}
	}
}

// boxMakers are the engines that made the boxes under a box root, by the record
// each box holds of it before anything runs in it.
func boxMakers(boxes string) ([]uuid.UUID, error) {
	records, err := filepath.Glob(filepath.Join(boxes, "boxes", "*", "records", "maker.json"))
	if err != nil {
		return nil, err
	}
	var makers []uuid.UUID
	var unread []error
	for _, record := range records {
		var made struct {
			Engine uuid.UUID `json:"engine"`
		}
		raw, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(raw, &made)
		}
		if err != nil {
			unread = append(unread, fmt.Errorf("%s: %w", record, err))
			continue
		}
		if !slices.Contains(makers, made.Engine) {
			makers = append(makers, made.Engine)
		}
	}
	return makers, errors.Join(unread...)
}

// A CASE THAT ENDS MID-RUN LEAVES NOTHING RUNNING IN ITS BOXES, so nothing
// writes under its directory as it is removed: neither a run's nor a check's,
// whichever of its nodes made the box.
//
// Mutation: drop endBoxes from the model's cleanup, open its backend without the
// maker's id, or list runs alone, and a job is still there once its case ended.
func TestACaseThatEndsMidRunEndsItsBoxes(t *testing.T) {
	t.Parallel()
	pids := map[string]int{}
	t.Run("mid-run", func(t *testing.T) {
		m := newScriptedModel(t)
		for name, spec := range map[string]sandbox.Spec{
			"one node's run":     {TurnID: "a-turn-cut-short"},
			"another node's run": {TurnID: "another-turn-cut-short"},
			"a node's check":     {Check: "a-check-cut-short"},
		} {
			// As a node opens it: under an id of its own.
			node := uuid.New()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct,
				StateDir: filepath.Join(m.stateDir, "boxes"),
				Engine:   func() (uuid.UUID, error) { return node, nil }})
			if err != nil {
				t.Fatalf("NewLocal: %v", err)
			}
			box, err := local.Create(t.Context(), spec)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			handle, err := box.StartBackground(t.Context(), "exec sleep 600", sandbox.ExecOptions{})
			if err != nil {
				t.Fatalf("StartBackground: %v", err)
			}
			if pids[name], err = strconv.Atoi(handle); err != nil {
				t.Fatalf("the job's handle is no pid: %v", err)
			}
		}
	})
	if len(pids) != 3 {
		t.Fatalf("%d jobs were started, want 3", len(pids))
	}
	for name, pid := range pids {
		if job, found, err := procgroup.Inspect(pid); err != nil || (found && !job.Zombie) {
			t.Errorf("the job of %s still runs once the case ended: %+v, %v", name, job, err)
		}
	}
}

// codingEntry is the providers.llm entry, under key, every agent seat's
// executor launches on: Claude Code on [codingModel], keeping its homes under
// stateDir — indented to sit under `providers: llm:`.
//
// A VENDOR'S ENTRY WITH NOTHING OVERRIDDEN, because nothing of it runs on this
// host: a seat's chain names it after the scripted entry, so every phase on the host
// takes the scripted harness at the chain's head, and the executor's launch skips
// that member (its harness has no in-box runner) to take this one. What the entry
// decides is what the runner is handed — its harness, its model, its cell.
func codingEntry(key, stateDir string) string {
	return fmt.Sprintf(`    %s:
      harness: claude-code
      model: %s
      state_dir: %q
`, key, codingModel, stateDir)
}
