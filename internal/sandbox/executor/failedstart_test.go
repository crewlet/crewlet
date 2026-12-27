package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// savesOver is what a stand-in harness saves over its home file as it ends.
const savesOver = "the run's own"

// failsLate is a box whose start answers a failure: with the job never begun,
// or once its harness is at work. pid is that job's.
type failsLate struct {
	homeBox

	t     *testing.T
	entry string
	began bool
	pid   *string
}

func (b failsLate) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	if !b.began {
		plantFile(b.t, filepath.Join(b.Home(), b.entry), savesOver)
		return "", errors.New("the box would not start the job")
	}
	pid, err := b.homeBox.StartBackground(ctx, cmd, opts)
	if err != nil {
		b.t.Fatalf("starting the job: %v", err)
	}
	*b.pid = pid
	waitForFile(b.t, filepath.Join(b.Home(), ".up"), "the harness to work")
	return "", errors.New("the box lost the job's exec once it began")
}

// A START THAT FAILS GIVES THE PERSON'S OWN BACK, for every harness holding a
// home file through the shared hold, through the link they keep: where its job
// never began, and where one had, whose harness saves over the file as it is
// stopped, once that job is ended.
//
// Mutation: put nothing back where the start fails, or put it back before the
// begun job is ended, and a harness's case goes red.
func TestAStartThatFailsGivesEveryHarnesssPersonTheirOwnBack(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		for _, began := range []bool{false, true} {
			t.Run(r.name+map[bool]string{false: ", its job never begun", true: ", its job begun"}[began], func(t *testing.T) {
				t.Parallel()
				working := r
				working.standIns = map[string]string{}
				for name, script := range r.standIns {
					working.standIns[name] = strings.Replace(script, waitGo, `saves() { printf %s "`+savesOver+`" > "$HOME/`+
						r.entry+`"; : > "$HOME/.saved"; exit 1; }; trap saves HUP INT TERM; : > "$HOME/.up"`+"\n"+waitGo, 1)
				}
				target, runners, boxes := working.linked(t)
				runner, box, pid := runners[0], boxes[0], ""
				_, err := runner.Start(t.Context(), failsLate{homeBox: asHomeBox(box), t: t, entry: r.entry, began: began,
					pid: &pid}, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
				if err == nil || !strings.Contains(err.Error(), "the box ") {
					t.Fatalf("the start answered %v, want its failure", err)
				}
				if began {
					awaitOver(t, runner, box, sandbox.RunHandle{CommandID: pid}, time.Minute, "the begun job is stuck")
					if _, err := os.Stat(filepath.Join(box.Home(), ".saved")); err != nil {
						t.Errorf("the harness saved nothing as it was stopped (%v), so this case shows nothing", err)
					}
				}
				if got := hostFile(t, target); got != r.own {
					t.Errorf("after the failed start the file holds %q, want the person's own %q", got, r.own)
				}
				if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
					t.Fatalf("the box's next clear: %v", err)
				}
				if got := hostFile(t, target); got != r.own {
					t.Errorf("after the next clear the file holds %q, want the person's own %q", got, r.own)
				}
				if got, err := os.Readlink(filepath.Join(box.Home(), r.entry)); err != nil || got != target {
					t.Errorf("the home's %s leads to %q (%v), want its link kept", r.entry, got, err)
				}
			})
		}
	}
}

// lapses is a box in which, as the job starts, the hold its launch took has
// lapsed and another run has dropped it.
type lapses struct {
	homeBox

	t      *testing.T
	target string
}

func (b lapses) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	entries, err := filepath.Glob(b.target + ".crewlet-*/*")
	if err != nil || len(entries) == 0 {
		b.t.Fatalf("beside the held file stands no entry (%v), so this case shows nothing", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(e); err != nil {
			b.t.Fatal(err)
		}
	}
	return b.homeBox.StartBackground(ctx, cmd, opts)
}

// A RUN WHOSE HOLD LAPSED AS IT STARTED NEVER STARTS ITS HARNESS, whichever
// harness holds its home file through the shared hold: it would write over
// the person's own with nothing to put it back.
//
// Mutation: leave the check out of a run's prologue, and its harness starts.
func TestARunWhoseHoldLapsedNeverStartsItsHarness(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			working := r
			working.standIns = map[string]string{}
			for name, script := range r.standIns {
				working.standIns[name] = strings.Replace(script, waitGo, `: > "$HOME/.up"`+"\n", 1)
			}
			target, runners, boxes := working.linked(t)
			handle, err := runners[0].Start(t.Context(), lapses{homeBox: asHomeBox(boxes[0]), t: t, target: target},
				sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runners[0], boxes[0], handle, time.Minute, "the refused run is stuck")
			if _, err := os.Stat(filepath.Join(boxes[0].Home(), ".up")); !os.IsNotExist(err) {
				t.Errorf("the harness started over a file its run no longer held (%v)", err)
			}
			said := boxFile(t, boxes[0], executor.PathsFor(boxes[0]).Err())
			if !strings.Contains(said, "was no longer held for the run as it started") {
				t.Errorf("the refused run said %q, want that its hold lapsed", said)
			}
		})
	}
}

// takeJobClaim runs the first statement of the job's wrapper in b, as the job
// would run it: its claim ([executor.Paths.JobClaim]).
func takeJobClaim(ctx context.Context, t *testing.T, b sandbox.Sandbox) {
	t.Helper()
	launch, err := os.ReadFile(executor.PathsFor(b).Launch())
	if err != nil {
		t.Fatal(err)
	}
	first, _, cut := strings.Cut(string(launch), " || exit 1; ")
	if !cut || !strings.Contains(first, "set -C") {
		t.Fatalf("the wrapper takes no claim first: %.200s", launch)
	}
	if res, err := b.Exec(ctx, first, sandbox.ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("the wrapper's first statement took no claim: %v, exit %d", err, res.ExitCode)
	}
}

// failingLaunch is a box whose launch fails once the home's settings at live
// are no longer person, or, where only its script writes them, once held stands:
// at the next file it is written (writing), or as its job starts, its claim taken
// first where the job began. wrote is what live then held.
type failingLaunch struct {
	homeBox

	t              *testing.T
	live, person   string
	held           string
	writing, began bool
	wrote          *string
}

func (b failingLaunch) WriteFile(ctx context.Context, at string, body []byte) error {
	raw, _ := os.ReadFile(b.live)
	laid := string(raw) != b.person
	if b.held != "" {
		_, err := os.Stat(b.held)
		laid = err == nil
	}
	if b.writing && *b.wrote == "" && laid {
		*b.wrote = string(raw)
		return errors.New("the box took no file")
	}
	return b.homeBox.WriteFile(ctx, at, body)
}

func (b failingLaunch) StartBackground(ctx context.Context, _ string, _ sandbox.ExecOptions) (string, error) {
	if b.writing {
		b.t.Error("the launch reached its job, want it failed at a write")
	}
	raw, _ := os.ReadFile(b.live)
	*b.wrote = string(raw)
	if b.began {
		takeJobClaim(ctx, b.t, b.homeBox)
	}
	return "", errors.New("the box would not start the job")
}

// A LAUNCH THAT FAILS LEAVES NOTHING OF THE RUN'S IN THE HOME'S SETTINGS, for
// each harness that lays its own into them (Grok Build and Kimi Code their
// servers, the bridge's token among them; Muse Code its standing instructions,
// which only its script writes): its caller abandons the box, with no clear to follow, so the
// start puts the person's own back itself, whether its configuration failed part way, its
// job never began, or the job's script begins only later and is refused.
//
// Mutations, each red: put nothing back; arm the put-back only once the
// configuration is written.
func TestALaunchThatFailsLeavesNothingOfTheRunsInTheHomesSettings(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]struct {
		runner   *executor.Runner
		standIns map[string]string
		live     func(executor.Paths) string
		person   string
		run      string
		held     func(executor.Paths) string
		script   bool // only the run's script writes them
	}{
		"muse": {executor.NewMuse(), map[string]string{"muse": museLoadsStandIn}, executor.Paths.MuseSettings,
			`{"schema_version":1,"run":{"system_prompt_append":"HOME"},"mcpServers":{"home":{"command":"home-server"}}}`,
			"SEAT", executor.Paths.MuseHeldSettings, true},
		"kimi": {executor.NewKimi(), map[string]string{"node": kimiLoadsStandIn,
			"kimi": "#!/bin/sh\ncase \"$1\" in --version) echo 2.7.2; exit 0;; esac\nexit 1\n"}, executor.Paths.KimiMCPConfig,
			`{"mcpServers":{"home-mcp":{"command":"home-mcp"},"crewlet":{"command":"home-crewlet"}},"note":"the home's"}`,
			"TOKEN", executor.Paths.KimiHomeMCPConfig, false},
		"grok": {executor.NewGrok(), map[string]string{"grok": "#!/bin/sh\ncase \"$1\" in --version) " +
			"echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;; esac\nexit 1\n"}, executor.Paths.GrokConfig,
			"model = \"grok-4.6\"\n\n[mcp_servers.homesrv]\ncommand = \"home-srv\"\n", "TOKEN",
			executor.Paths.GrokConfigBox, false},
	} {
		for when, fails := range map[string]struct{ writing, began bool }{
			"its configuration part written": {writing: true},
			"its job never began":            {},
			"its script began after its end": {began: true},
		} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				runner, box := standInBox(t, h.runner, h.standIns)
				p := executor.PathsFor(box)
				live := h.live(p)
				plantFile(t, live, h.person)
				var wrote, held string
				if h.script {
					held = h.held(p)
				}
				_, err := runner.Start(t.Context(), failingLaunch{asHomeBox(box), t, live, h.person, held, fails.writing, fails.began, &wrote},
					sandbox.RunRequest{Brief: "work", System: "SEAT", MCPServers: map[string]sandbox.MCPServer{
						"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://engine.example.com/mcp/TOKEN"}}})
				if err == nil || !strings.Contains(err.Error(), "the box ") || strings.Contains(err.Error(), "putting back") {
					t.Fatalf("the start answered %v, want its failure alone", err)
				}
				if wrote == "" || strings.Contains(wrote, h.run) == h.script {
					t.Fatalf("as the launch failed the home's settings held %q, want the run's own in them: %v", wrote, !h.script)
				}
				check := func(when string) {
					t.Helper()
					if raw := boxFile(t, box, live); raw != h.person {
						t.Errorf("%s the home's settings hold %s, want the person's own %s", when, raw, h.person)
					}
					for _, of := range []string{h.held(p) + "*", live + ".crewlet-*"} {
						if left, _ := filepath.Glob(of); len(left) != 0 {
							t.Errorf("%s the hold's records are still there: %q", when, left)
						}
					}
				}
				check("after the failed start")
				if !fails.began {
					return
				}
				late, err := box.Exec(t.Context(), "sh "+shellword.Quote(p.HarnessScript()), sandbox.ExecOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if late.ExitCode == 0 || !strings.Contains(late.Stderr, "this run's start failed before its script began") {
					t.Errorf("the late script exited %d (%q), want it refused", late.ExitCode, late.Stderr)
				}
				check("after the late script")
			})
		}
	}
}
