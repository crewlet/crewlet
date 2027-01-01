package executor_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/envfile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// releaseTeller is a harness a box is asked the release of.
type releaseTeller interface {
	executor.Harness
	VersionCommand() string
}

// releaseReadBox is a real box whose stand-in for h's binary (named binary)
// answers `--version` with printed, and a point question (Claude Code's `-p`,
// Qwen Code's and Copilot's `--acp`) with nothing, keeping the environment either
// was asked in at [releaseReadEnv]; anything else it is asked exits 0 saying nothing. Its
// profile sets every name h's launch unsets or pins to a value of its own, as an
// image or a seat's profile may.
func releaseReadBox(t *testing.T, h releaseTeller, binary, printed string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	_, box := realBox(t)
	p := executor.PathsFor(box)
	writeBoxStandIn(t, box, p.BinDir()+"/"+binary, "#!/bin/sh\n"+
		`case "$1" in --version | -p | --acp) env > "$HOME/`+releaseReadEnv+`" ;; esac`+"\n"+
		`[ "$1" != --version ] || echo `+shellword.Quote(printed)+"\nexit 0\n")
	if binary == "qwen" {
		realNodeIn(t, box) // its point question runs under it
	}
	names := slices.Clone(h.Output(p).Unset)
	for _, pin := range h.Pins(t.Context(), sandbox.RunRequest{}, p) {
		names = append(names, pin.Name)
	}
	var profile strings.Builder
	for _, name := range names {
		line, err := envfile.FormatAssignment(name, "from-the-profile")
		if err != nil {
			t.Fatalf("the profile's %s: %v", name, err)
		}
		profile.WriteString(line + "\n")
	}
	if err := box.WriteFile(t.Context(), box.Home()+"/.profile", []byte(profile.String())); err != nil {
		t.Fatalf("write the profile: %v", err)
	}
	return executor.New(h), box
}

// releaseReadEnv is the file under the box's home a stand-in keeps the
// environment of its `--version` or point question in ([releaseReadBox]).
const releaseReadEnv = "release-read.env"

// EVERY READ OF A BOX'S RELEASE RUNS UNDER ITS LAUNCH'S SWITCHES, for every
// runner: the carry check's, the copy-continue check's and, for a harness whose
// point its box says, the point read's, asked with no release in hand (Claude
// Code's, Qwen Code's and Copilot's ask for the point itself). Each sees every pin the
// launch sets at the launch's value and none of the names the launch unsets,
// over a profile that sets them all; taken from the runner's own Pins and
// Output, so a switch added to a launch is held here too. A row for a read its
// runner does not make passes by asking nothing, and goes red if a read the
// runner says it made asked the box nothing.
//
// Mutation: run the version command bare in any read (as it ran before), or
// take the pins without the unsets, and that runner's row goes red.
func TestEveryReleaseReadRunsUnderItsLaunchsSwitches(t *testing.T) {
	t.Parallel()
	for h, binary := range map[releaseTeller]string{executor.ClaudeCode{}: "claude", executor.Codex{}: "codex",
		executor.QwenCode{}: "qwen", executor.OpenCode{}: "opencode",
		executor.Copilot{}: "copilot", executor.Grok{}: "grok", executor.Muse{}: "muse", executor.Kimi{}: "kimi",
		executor.Hermes{}: "hermes", executor.Pi{}: "pi"} {
		// Each read, and whether the runner says it asked the box's release:
		// a copy-continue check of a harness that holds no release to its copy
		// continues it unasked, and a box that says no point is not read.
		reads := map[string]func(*testing.T, *executor.Runner, sandbox.Sandbox) (bool, error){
			"carry check": func(t *testing.T, r *executor.Runner, b sandbox.Sandbox) (bool, error) {
				_, err := r.CheckCarry(t.Context(), b, sandbox.SessionArchive{})
				return true, err
			},
			"copy-continue check": func(t *testing.T, r *executor.Runner, b sandbox.Sandbox) (bool, error) {
				c, err := r.CheckInPlace(t.Context(), b)
				return !c.Continues || c.Why != "" || c.Version != "", err
			},
			"point read": func(t *testing.T, r *executor.Runner, b sandbox.Sandbox) (bool, error) {
				p, err := r.ReadBoxPoint(t.Context(), b, sandbox.PointAsk{Model: "anthropic/claude-sonnet-4-5"})
				return !strings.Contains(p.Why, "compacts at no point its box says"), err
			},
		}
		for read, ask := range reads {
			t.Run(h.Name()+"/"+read, func(t *testing.T) {
				t.Parallel()
				runner, b := releaseReadBox(t, h, binary, "1.0.0")
				asked, err := ask(t, runner, b)
				if err != nil {
					t.Fatalf("the %s: %v", read, err)
				}
				// A box reads a missing file as empty.
				saw := boxFile(t, b, b.Home()+"/"+releaseReadEnv)
				if saw == "" {
					if asked {
						t.Fatalf("the %s asked the box nothing", read)
					}
					return
				}
				env := map[string]string{}
				for line := range strings.Lines(saw) {
					if name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "="); ok {
						env[name] = value
					}
				}
				p := executor.PathsFor(b)
				pinned := map[string]bool{}
				for _, pin := range h.Pins(t.Context(), sandbox.RunRequest{}, p) {
					pinned[pin.Name] = true
					want := pin.Value
					switch {
					case pin.Name == "HERMES_HOME":
						// Asked in a home of the question's own, whose settings
						// have it wait on no update check.
						want = p.HermesReleaseHome()
					case read != "point read":
					case pin.Name == "QWEN_SYSTEM_IDENTITY_MD":
						// Asked before the run's files are written, and a
						// missing identity file is refused.
						want = "false"
					case pin.Name == "QWEN_CODE_SYSTEM_SETTINGS_PATH":
						// Nor are its settings written: the question has a file of its own.
						want = p.WorkDir() + "/qwen-point-settings.json"
					case pin.Name == "COPILOT_HOME":
						// Asked in a home of the question's own, which holds
						// its extension beside the person's settings.
						want = p.CopilotPoint() + "/home"
					}
					if got, ok := env[pin.Name]; !ok || got != want {
						t.Errorf("the %s ran with %s=%q, want the launch's %q", read, pin.Name, got, want)
					}
				}
				for _, name := range h.Output(p).Unset {
					if got, ok := env[name]; ok && !pinned[name] {
						t.Errorf("the %s ran with %s=%q, which the launch unsets", read, name, got)
					}
				}
			})
		}
	}
}

// A CACHED NEWER COPILOT PACKAGE MOVES NEITHER READ OF A COPILOT BOX'S
// RELEASE. Copilot 1.0.129 runs a newer package from its cache in place of its
// own unless COPILOT_AUTO_UPDATE is `false` (measured); the stand-in does the
// same, with a profile that turns it on. The carry check and the copy-continue
// check each read the release the run runs, 1.0.129, and continue the session
// it wrote, never refusing it as one an older release would continue.
//
// Mutation: drop COPILOT_AUTO_UPDATE from Copilot's Pins, or run either read
// without the launch's pins: the box reads 1.0.131 and refuses the session.
func TestACachedNewerCopilotPackageMovesNeitherRead(t *testing.T) {
	t.Parallel()
	_, b := realBox(t)
	p := executor.PathsFor(b)
	writeBoxStandIn(t, b, p.BinDir()+"/copilot", "#!/bin/sh\n"+
		`[ "$1" = --version ] || exit 1`+"\n"+
		`if [ "$COPILOT_AUTO_UPDATE" = false ]; then echo 'GitHub Copilot CLI 1.0.129.'; `+
		`else echo 'GitHub Copilot CLI 1.0.131.'; fi`+"\n")
	if err := b.WriteFile(t.Context(), b.Home()+"/.profile", []byte("export COPILOT_AUTO_UPDATE=true\n")); err != nil {
		t.Fatalf("write the profile: %v", err)
	}
	record := "id s-1\ncontinued yes\nwhy \nrelease GitHub Copilot CLI 1.0.129.\n"
	if err := b.WriteFile(t.Context(), p.SessionRecord(), []byte(record)); err != nil {
		t.Fatal(err)
	}
	runner := executor.NewCopilot()
	carried, err := runner.CheckCarry(t.Context(), b, sandbox.SessionArchive{Harness: executor.CopilotName,
		SessionID: "s-1", Format: executor.Copilot{}.ArchiveFormat(), Version: "1.0.129"})
	if err != nil || carried.Version != "1.0.129" || !carried.Continues {
		t.Errorf("the carry check read %+v, %v; want 1.0.129, continuing the session it wrote", carried, err)
	}
	kept, err := runner.CheckInPlace(t.Context(), b)
	if err != nil || kept.Version != "1.0.129" || !kept.Continues {
		t.Errorf("the copy-continue check read %+v, %v; want 1.0.129, continuing its copy", kept, err)
	}
}
