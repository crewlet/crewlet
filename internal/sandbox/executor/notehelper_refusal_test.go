package executor_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// NO RUNNER STARTS WITHOUT THE HELPER ITS BOX HAS A BUILD FOR: every
// registered runner that writes the note helper into an x86_64 box when the
// engine has the build refuses the run, naming where it looked, when the
// engine is missing it. Several runners start without the helper on a machine
// no build exists for; a missing install must never reach that path.
// Mutation, red: answer a missing build as the no-build-for-this-machine error.
func TestNoRunnerStartsWithoutTheHelperItsBoxHasABuildFor(t *testing.T) {
	built, err := os.ReadFile(filepath.Join(os.Getenv(helperbuild.DirEnv), helperbuild.File("amd64")))
	if err != nil {
		t.Fatalf("TestMain's build of the note helper: %v", err)
	}
	var writers []executor.Harness
	for _, h := range executor.Registered() {
		box := x86Box(h.Name())
		req := sandbox.RunRequest{Brief: "x"}
		if _, err = h.WriteConfig(t.Context(), box, req, h.Session(req), executor.PathsFor(box)); err != nil {
			t.Fatalf("%s: WriteConfig with the helper at hand: %v", h.Name(), err)
		}
		for _, f := range box.Files() {
			if got, readErr := box.ReadFile(t.Context(), f); readErr == nil && bytes.Equal(got, built) {
				writers = append(writers, h)
				break
			}
		}
	}
	if len(writers) == 0 {
		t.Fatal("no registered runner wrote the note helper into its box, so this case judges nothing")
	}
	t.Setenv(helperbuild.DirEnv, t.TempDir())
	for _, h := range writers {
		box := x86Box(h.Name())
		req := sandbox.RunRequest{Brief: "x"}
		_, err = h.WriteConfig(t.Context(), box, req, h.Session(req), executor.PathsFor(box))
		if err == nil || !strings.Contains(err.Error(), "no note helper for a linux/amd64 box") {
			t.Errorf("%s with no helper installed: WriteConfig answered %v, want the refusal", h.Name(), err)
		}
	}
}

// x86Box is a fake box whose machine is x86_64, which the engine builds the
// note helper for.
func x86Box(name string) *sandbox.FakeSandbox {
	box := sandbox.NewFakeSandbox("box-" + name)
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd == executor.NoteHelperUname {
			return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	return box
}

// A BOX THE HELPER HAS NO BUILD FOR REFUSES CODEX, CLEARLY, AND NO OTHER RUNNER:
// the helper is built for Linux on x86_64 and aarch64 alone, so a `direct` box
// on a macOS host (its kernel Darwin, on arm64, a machine the helper is built
// for), a box with no uname and one of another machine each refuse a Codex
// run, which needs the helper, naming what the box answered, while every
// other runner starts there without it.
//
// Mutation: drop the kernel's check, and the macOS box takes the Linux build.
func TestABoxTheHelperHasNoBuildForRefusesCodexAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer sandbox.ExecResult
		said   string
	}{
		{"a macOS host's", sandbox.ExecResult{Stdout: "Darwin arm64\n"}, `kernel is "Darwin"`},
		{"one with no uname", sandbox.ExecResult{ExitCode: 127, Stderr: "sh: uname: not found\n"}, "has it no uname?"},
		{"another machine's", sandbox.ExecResult{Stdout: "Linux riscv64\n"}, `machine is "riscv64"`},
		{"one whose uname says its kernel alone", sandbox.ExecResult{Stdout: "Linux\n"}, "has it no uname?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, h := range executor.Registered() {
				box := sandbox.NewFakeSandbox("box-" + h.Name())
				box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
					if cmd == executor.NoteHelperUname {
						return tc.answer, nil
					}
					return sandbox.ExecResult{}, nil
				}
				req := sandbox.RunRequest{Brief: "x"}
				_, err := h.WriteConfig(t.Context(), box, req, h.Session(req), executor.PathsFor(box))
				switch {
				case h.Name() == executor.CodexName && (err == nil || !strings.Contains(err.Error(), tc.said)):
					t.Errorf("codex in %s box: WriteConfig answered %v, want a refusal saying %s", tc.name, err, tc.said)
				case h.Name() != executor.CodexName && err != nil:
					t.Errorf("%s in %s box: WriteConfig answered %v, want it started without the helper", h.Name(), tc.name, err)
				}
			}
		})
	}
}
