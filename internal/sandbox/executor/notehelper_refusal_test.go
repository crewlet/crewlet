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
	built, err := os.ReadFile(filepath.Join(os.Getenv(helperbuild.DirEnv), helperbuild.File(helperbuild.Platform{OS: "linux", Arch: "amd64"})))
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

// A BOX THE HELPER HAS NO BUILD FOR REFUSES CODEX, ANTIGRAVITY CLI AND A HELD
// OPENCODE RUN, CLEARLY, AND NOTHING ELSE: a container's or a pod's box is
// asked its kernel and machine, and runs a Linux build on x86_64 or aarch64
// alone, so one that says another kernel, one that can say neither (no uname,
// and a kernel before 6.1 naming no arch) and one of another machine each
// refuse a Codex run, an Antigravity CLI run and an OpenCode run that asks how
// it ends, which need the helper, naming what the box answered, while every
// other run starts there without it.
//
// Mutations: drop the kernel's check, and the other kernel's box takes the
// Linux build; start a held OpenCode run or an agy run without the helper.
func TestABoxTheHelperHasNoBuildForRefusesCodexAgyAndAHeldOpenCodeRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer sandbox.ExecResult
		said   string
	}{
		{"another kernel's", sandbox.ExecResult{Stdout: "FreeBSD amd64\n"}, `kernel is "FreeBSD"`},
		{"one that can say neither", sandbox.ExecResult{ExitCode: 2,
			Stderr: "sh: 1: cannot open /proc/sys/kernel/arch: No such file\n"}, `runs one built for "linux/amd64" and "linux/arm64")`},
		{"another machine's", sandbox.ExecResult{Stdout: "Linux riscv64\n"}, `machine is "riscv64"`},
		{"one whose uname says its kernel alone", sandbox.ExecResult{Stdout: "Linux\n"}, "not its kernel and machine"},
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
				needs := h.Name() == executor.CodexName || h.Name() == executor.AntigravityCLIName
				switch {
				case needs && (err == nil || !strings.Contains(err.Error(), tc.said)):
					t.Errorf("%s in %s box: WriteConfig answered %v, want a refusal saying %s", h.Name(), tc.name, err, tc.said)
				case !needs && err != nil:
					t.Errorf("%s in %s box: WriteConfig answered %v, want it started without the helper", h.Name(), tc.name, err)
				}
				if h.Name() != executor.OpenCodeName {
					continue
				}
				req.Hold = "http://127.0.0.1:9/mcp/tok/hold"
				_, err = h.WriteConfig(t.Context(), box, req, h.Session(req), executor.PathsFor(box))
				if err == nil || !strings.Contains(err.Error(), tc.said) || !strings.Contains(err.Error(), "note helper") {
					t.Errorf("a held OpenCode run in %s box: WriteConfig answered %v, want a refusal naming the helper, saying %s",
						tc.name, err, tc.said)
				}
			}
		})
	}
}

// A DIRECT BOX TAKES THE ENGINE'S OWN PLATFORM'S BUILD, ASKED NOTHING: it runs
// on the engine's host, so a macOS host's takes the macOS build for its arch,
// never a Linux one, whatever the host's tools say.
//
// Mutations: ask a direct box its uname; take a direct box's build for Linux.
func TestADirectBoxTakesTheEnginesOwnPlatformsBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ goos, goarch, says string }{
		{"linux", "amd64", ""},
		{"darwin", "arm64", "no note helper for a darwin/arm64 box"},
	} {
		box := &hostFake{FakeSandbox: sandbox.NewFakeSandbox("box-direct"), goos: tc.goos, goarch: tc.goarch}
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == executor.NoteHelperUname {
				t.Errorf("a direct box on %s/%s was asked its kernel and machine", tc.goos, tc.goarch)
			}
			return sandbox.ExecResult{}, nil
		}
		req := sandbox.RunRequest{Brief: "x"}
		codex := executor.Codex{}
		_, err := codex.WriteConfig(t.Context(), box, req, codex.Session(req), executor.PathsFor(box))
		switch {
		case tc.says == "" && err != nil:
			t.Errorf("a direct box on %s/%s: %v, want this host's Linux build", tc.goos, tc.goarch, err)
		case tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)):
			t.Errorf("a direct box on %s/%s: %v, want a refusal saying %q (this suite builds Linux's alone)",
				tc.goos, tc.goarch, err, tc.says)
		}
	}
}

// hostFake is a fake direct box: on the engine's host, of goos and goarch.
type hostFake struct {
	*sandbox.FakeSandbox
	goos, goarch string
}

func (b *hostFake) HostPlatform() (goos, goarch string) { return b.goos, b.goarch }
