package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// kimiStandIns is a Kimi Code run whose harness answers its release and
// exits at once, and grokStandIn a Grok Build one alike: a launch that starts.
var (
	kimiStandIns = map[string]string{
		"kimi": "#!/bin/sh\ncase \"$1\" in --version) echo 2.7.2; exit 0;; esac\nexit 1\n",
		"node": "#!/bin/sh\nexit 0\n",
	}
	grokStandIn = "#!/bin/sh\ncase \"$1\" in --version) echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) " +
		"[unified]'; exit 0;; inspect) exit 1;; esac\nexit 0\n"
)

// launched starts runner's run in box and waits it out: the launch's error,
// nil once the run ended.
func launched(t *testing.T, runner *executor.Runner, box sandbox.Sandbox) error {
	t.Helper()
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work"})
	if err != nil {
		return err
	}
	awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
	return nil
}

// recordsLeft is what stands in the home writes' records directory.
func recordsLeft(t *testing.T, box sandbox.Sandbox) []string {
	t.Helper()
	entries, err := os.ReadDir(executor.PathsFor(box).WorkDir() + "/home-staged")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A HOME WRITE KILLED BETWEEN ITS STAGE AND ITS RENAME LEAVES THE PERSON'S
// FILE WHOLE, AND THE NEXT LAUNCH, OF ANY HARNESS, REMOVES ITS STAGE AND ITS
// RECORD before it writes the home: the clear before a launch is the one
// clear of staged writes ([executor.Runner.Start]).
//
// Mutation: leave the staged clear out of the launch's clear, and this goes
// red.
func TestAKilledHomeWriteLeavesNoStrayPastTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
	file := filepath.Join(box.Home(), "dotfiles", "notes.md")
	plantFile(t, file, "the person's own\n")
	if err := os.Symlink(file, filepath.Join(box.Home(), ".notes.md")); err != nil {
		t.Fatal(err)
	}
	stage := sandboxtest.KilledHomeWrite(t, box, box.Home()+"/.notes.md", "half a run's")
	if !filepath.IsAbs(stage) {
		stage = filepath.Join(box.Home(), stage)
	}
	if _, err := os.Stat(stage); err != nil || len(recordsLeft(t, box)) == 0 {
		t.Fatalf("the killed write left no stage (%v) or no record (%v), so this case shows nothing", err,
			recordsLeft(t, box))
	}
	if got := hostFile(t, file); got != "the person's own\n" {
		t.Fatalf("the killed write left the person's file as %q, want it whole", got)
	}
	if err := launched(t, runner, box); err != nil {
		t.Fatalf("the next launch: %v", err)
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Errorf("the killed write's stage %s outlived the next launch (%v)", stage, err)
	}
	if left := recordsLeft(t, box); len(left) != 0 {
		t.Errorf("the killed write's records %v outlived the next launch", left)
	}
	if got := hostFile(t, file); got != "the person's own\n" {
		t.Errorf("the next launch left the person's file as %q, want it whole", got)
	}
}

// A CLEAR OF STAGED WRITES THE HOME REFUSES NEVER FAILS A LAUNCH: a run may
// leave a link out of the work directory where the records lie, or a pipe
// among them; each launch says so and starts, the next one too, rather than
// refuse every later turn in the box.
//
// Mutation: fail the launch on a refused clear, or read a record that is no
// regular file, and a case goes red.
func TestARefusedClearOfStagedWritesNeverFailsALaunch(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, records string){
		"records linked out": func(t *testing.T, records string) {
			out := t.TempDir()
			plantFile(t, filepath.Join(out, "kept"), "elsewhere\n")
			if err := os.Symlink(out, records); err != nil {
				t.Fatal(err)
			}
		},
		"a pipe for a record": func(t *testing.T, records string) {
			if err := os.MkdirAll(records, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(records, "pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
			plant(t, executor.PathsFor(box).WorkDir()+"/home-staged")
			for i := range 2 {
				if err := launched(t, runner, box); err != nil {
					t.Fatalf("launch %d: %v", i+1, err)
				}
			}
		})
	}
}

// A HOME FILE A LAUNCH COULD NEVER PUT BACK FAILS THAT LAUNCH BY NAME WITH
// NOTHING HELD, AND THE NEXT LAUNCH OF ANOTHER HARNESS STARTS: Kimi Code's
// mcp.json linked into the engine's own directory, or to a read-only file, is
// refused before its hold ([sandbox.HomeFiles.Writable]), its link and target
// kept as they were.
//
// Mutation: hold before the check, and the held copy stays to fail the clear.
func TestAHomeFileALaunchCouldNotPutBackFailsItWithNothingHeld(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		target  func(box sandbox.Sandbox) string
		refusal sandbox.PathRefusal
	}{
		"into the engine's directory": {func(box sandbox.Sandbox) string {
			return executor.PathsFor(box).WorkDir() + "/mine.json"
		}, sandbox.PathEngineDir},
		"to a read-only file": {func(box sandbox.Sandbox) string {
			return box.Home() + "/dotfiles/kimi/mcp.json"
		}, sandbox.PathDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewKimi(), kimiStandIns)
			p := executor.PathsFor(box)
			const own = `{"mcpServers":{"home":{"command":"h"}}}`
			target := c.target(box)
			plantFile(t, target, own)
			if c.refusal == sandbox.PathDenied {
				if err := os.Chmod(target, 0o444); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(p.KimiMCPConfig()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p.KimiMCPConfig()); err != nil {
				t.Fatal(err)
			}
			err := launched(t, runner, box)
			var refused *sandbox.PathRefusedError
			if !errors.As(err, &refused) || refused.Refusal != c.refusal ||
				!strings.Contains(err.Error(), p.KimiMCPConfig()) {
				t.Fatalf("the launch answered %v, want refused as %s naming %s", err, c.refusal, p.KimiMCPConfig())
			}
			if left, _ := filepath.Glob(p.KimiHomeMCPConfig() + "*"); len(left) != 0 {
				t.Errorf("the refused launch held %v", left)
			}
			grok := executor.NewGrok()
			if err := grok.Install(t.Context(), box); err != nil {
				t.Fatalf("Install: %v", err)
			}
			writeBoxStandIn(t, box, p.BinDir()+"/grok", grokStandIn)
			if err := launched(t, grok, box); err != nil {
				t.Fatalf("the next launch, of Grok Build: %v", err)
			}
			if at, err := os.Readlink(p.KimiMCPConfig()); err != nil || at != target {
				t.Errorf("the link is %q (%v), want it kept to %s", at, err, target)
			}
			if got := hostFile(t, target); got != own {
				t.Errorf("the link's target holds %q, want the person's own", got)
			}
		})
	}
}

// hostFile is the file at path as the host reads it, "" where there is none.
func hostFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own box
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// A START THAT FAILS PAST ITS HOLD PUTS THE HOME FILE BACK AND HOLDS NOTHING:
// for each runner holding a home file through the shared hold, a launch
// refused after its hold (by what the home's own file says) leaves the file
// as the person has it and no held copy, so the person's next edit is what the
// next run starts on and what its end puts back, never the refused run's copy.
//
// Mutation: arm the launch's put-back only once WriteConfig has answered, and
// each case goes red.
func TestAStartThatFailsPastItsHoldPutsTheHomeFileBack(t *testing.T) {
	t.Parallel()
	muse := "#!/bin/sh\ncase \"$1\" in --version) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)';; esac\n"
	for _, c := range []struct {
		name           string
		runner         func() *executor.Runner
		standIns       map[string]string
		planted        map[string]string
		file, held     func(executor.Paths) string
		refusing, edit string
		req            sandbox.RunRequest
	}{
		{"kimi", executor.NewKimi, kimiStandIns, nil, executor.Paths.KimiMCPConfig,
			executor.Paths.KimiHomeMCPConfig, "not json\n", `{"mcpServers":{"home":{"command":"h"}}}`,
			sandbox.RunRequest{Brief: "go"}},
		{"grok", executor.NewGrok, map[string]string{"grok": grokInspectStandIn},
			map[string]string{"inspect.json": grokInspect("", [2]string{"NAME", ""})},
			executor.Paths.GrokConfig, executor.Paths.GrokConfigBox,
			"[skills]\ndisabled = [\"crewlet-mcp-github\"]\n", "model = \"grok-4.6\"\n",
			sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Skills: handedSkills(), SkillLoads: skillWiring()}},
		{"muse", executor.NewMuse, map[string]string{"muse": muse}, nil, executor.Paths.MuseSettings,
			executor.Paths.MuseHeldSettings,
			`{"run":{"system_prompt_append":"` + strings.Repeat("h", 65536-4) + `"}}`, `{"schema_version":1}`,
			sandbox.RunRequest{Brief: "go", System: "xxxxx"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, c.runner(), c.standIns)
			plant(t, box, c.planted)
			paths := executor.PathsFor(box)
			file, held := c.file(paths), c.held(paths)
			plantFile(t, file, c.refusing)
			if _, err := runner.Start(t.Context(), box, c.req); err == nil {
				t.Fatal("the launch the home's file refuses started, so this case shows nothing")
			}
			if got := hostFile(t, file); got != c.refusing {
				t.Errorf("the refused launch left the home's file as %q, want the person's own %q", got, c.refusing)
			}
			if _, err := os.Lstat(held); !os.IsNotExist(err) {
				t.Errorf("the refused launch left its held copy %s (%v)", held, err)
			}
			plantFile(t, file, c.edit)
			if err := launched(t, runner, box); err != nil {
				t.Fatalf("the launch after the person's edit: %v", err)
			}
			if got := hostFile(t, file); got != c.edit {
				t.Errorf("the next run left the home's file as %q, want the person's edit %q", got, c.edit)
			}
		})
	}
}

// startRefused is a box whose background start fails: a launch refused once
// its WriteConfig has written the run's entries into the home.
type startRefused struct{ homeBox }

func (startRefused) StartBackground(context.Context, string, sandbox.ExecOptions) (string, error) {
	return "", errors.New("the box would not start the run")
}

// A START THAT FAILS AFTER ITS CONFIGURATION PUTS THE HOME FILE BACK: for each
// runner holding a home file through the shared hold, a launch whose run the
// box will not start, after WriteConfig laid the run's servers into the file,
// leaves the person's own and nothing held, and the next launch starts and
// ends on it.
//
// Mutation: drop a runner's put-back from its clear, which a start that fails
// runs ([executor.Runner.Start]), and its case goes red.
func TestAStartThatFailsAfterItsConfigurationPutsTheHomeFileBack(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, r.runner(), r.standIns)
			file := filepath.Join(box.Home(), r.entry)
			plantFile(t, file, r.own)
			_, err := runner.Start(t.Context(), startRefused{asHomeBox(box)},
				sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err == nil || !strings.Contains(err.Error(), "would not start") {
				t.Fatalf("the launch answered %v, want the box's refusal to start it", err)
			}
			if got := hostFile(t, file); got != r.own {
				t.Errorf("the failed start left the home's file as %q, want the person's own %q", got, r.own)
			}
			if held := r.held(executor.PathsFor(box)); hostFile(t, held) != "" {
				t.Errorf("the failed start left its held copy %s", held)
			}
			plantFile(t, filepath.Join(box.Home(), ".go"), "")
			if err = launched(t, runner, box); err != nil {
				t.Fatalf("the next launch: %v", err)
			}
			if got := hostFile(t, file); got != r.own {
				t.Errorf("the next run left the home's file as %q, want the person's own %q", got, r.own)
			}
		})
	}
}

// orderedStart is a box that says when it is asked to start a run, and when anything
// else is asked of it.
type orderedStart struct {
	homeBox
	steps *[]string
}

func (b orderedStart) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	*b.steps = append(*b.steps, "process")
	return b.homeBox.StartBackground(ctx, cmd, opts)
}

func (b orderedStart) WriteFile(ctx context.Context, p string, content []byte) error {
	*b.steps = append(*b.steps, "prepared")
	return b.homeBox.WriteFile(ctx, p, content)
}

// A JOB IS BEGUN ONCE, WITH ITS BOX READY AND RIGHT BEFORE ITS PROCESS STARTS, and one
// that is refused there starts none and leaves the home as the person had it.
//
// Mutations, each red: begin the job before its scripts are written, after its process
// starts or never; start it though its beginning was refused.
func TestAJobIsBegunRightBeforeItsProcessStarts(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the seat moved")
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, r.runner(), r.standIns)
			file := filepath.Join(box.Home(), r.entry)
			plantFile(t, file, r.own)
			var steps []string
			ordered, answer := orderedStart{homeBox: asHomeBox(box), steps: &steps}, refusal
			req := sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge, Begin: func(context.Context) error {
				steps = append(steps, "begun")
				return answer
			}}
			if _, err := runner.Start(t.Context(), ordered, req); !errors.Is(err, refusal) {
				t.Fatalf("the refused launch answered %v, want %v", err, refusal)
			}
			if at := slices.Index(steps, "begun"); at < 1 || slices.Contains(steps, "process") {
				t.Fatalf("the refused launch went %v, want its box prepared, the job begun and no process", steps)
			}
			if got := hostFile(t, file); got != r.own {
				t.Errorf("the refused launch left the home's file as %q, want the person's own %q", got, r.own)
			}
			plantFile(t, filepath.Join(box.Home(), ".go"), "")
			steps, answer = nil, nil
			handle, err := runner.Start(t.Context(), ordered, req)
			if err != nil {
				t.Fatalf("the next launch: %v", err)
			}
			if n := len(steps); steps[n-2] != "begun" || steps[n-1] != "process" ||
				len(slices.DeleteFunc(slices.Clone(steps), func(s string) bool { return s != "begun" })) != 1 {
				t.Errorf("the launch went %v, want the job begun once, right before its process", steps)
			}
			awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
		})
	}
}
