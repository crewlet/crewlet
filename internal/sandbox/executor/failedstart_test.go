package executor_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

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
// are no longer person: at the next file it is written (writing), or as its job
// starts, its claim taken first where the job began. wrote is what live then
// held.
type failingLaunch struct {
	sandbox.Sandbox

	t              *testing.T
	live, person   string
	writing, began bool
	wrote          *string
}

func (b failingLaunch) WriteFile(ctx context.Context, at string, body []byte) error {
	if raw, _ := os.ReadFile(b.live); b.writing && *b.wrote == "" && string(raw) != b.person {
		*b.wrote = string(raw)
		return errors.New("the box took no file")
	}
	return b.Sandbox.WriteFile(ctx, at, body)
}

func (b failingLaunch) StartBackground(ctx context.Context, _ string, _ sandbox.ExecOptions) (string, error) {
	if b.writing {
		b.t.Error("the launch reached its job, want it failed at a write")
	}
	raw, _ := os.ReadFile(b.live)
	*b.wrote = string(raw)
	if b.began {
		takeJobClaim(ctx, b.t, b.Sandbox)
	}
	return "", errors.New("the box would not start the job")
}

// A LAUNCH THAT FAILS LEAVES NOTHING OF THE RUN'S IN THE HOME'S SETTINGS, for
// each harness that lays its own into them (Muse Code its standing
// instructions, Grok Build and Kimi Code their servers, the bridge's token
// among them): its caller abandons the box, with no clear to follow, so the
// start takes them out itself, whether its configuration failed part way, its
// job never began, or the job's script begins only later and is refused.
//
// Mutations, each red: put back the held files alone; arm the put-back only
// once the configuration is written.
func TestALaunchThatFailsLeavesNothingOfTheRunsInTheHomesSettings(t *testing.T) {
	t.Parallel()
	asJSON := func(raw string) (v map[string]any, err error) { return v, json.Unmarshal([]byte(raw), &v) }
	asTOML := func(raw string) (v map[string]any, err error) { _, err = toml.Decode(raw, &v); return v, err }
	for name, h := range map[string]struct {
		runner   *executor.Runner
		standIns map[string]string
		live     func(executor.Paths) string
		person   string
		run      string
		read     func(string) (map[string]any, error)
		records  func(executor.Paths) []string
	}{
		"muse": {executor.NewMuse(), map[string]string{"muse": museLoadsStandIn}, executor.Paths.MuseSettings,
			`{"schema_version":1,"run":{"system_prompt_append":"HOME"},"mcpServers":{"home":{"command":"home-server"}}}`,
			"SEAT", asJSON, func(p executor.Paths) []string { return []string{p.MuseHeldSettings(), p.MuseServersAdded()} }},
		"kimi": {executor.NewKimi(), map[string]string{"node": kimiLoadsStandIn,
			"kimi": "#!/bin/sh\ncase \"$1\" in --version) echo 2.7.2; exit 0;; esac\nexit 1\n"}, executor.Paths.KimiMCPConfig,
			`{"mcpServers":{"home-mcp":{"command":"home-mcp"},"crewlet":{"command":"home-crewlet"}},"note":"the home's"}`,
			"TOKEN", asJSON, func(p executor.Paths) []string { return []string{p.KimiHomeMCPConfig(), p.KimiMCPOurs()} }},
		"grok": {executor.NewGrok(), map[string]string{"grok": "#!/bin/sh\ncase \"$1\" in --version) " +
			"echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;; esac\nexit 1\n"}, executor.Paths.GrokConfig,
			"model = \"grok-4.6\"\n\n[mcp_servers.homesrv]\ncommand = \"home-srv\"\n", "TOKEN", asTOML,
			func(p executor.Paths) []string { return []string{p.GrokConfigBox(), p.GrokConfigOurs()} }},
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
				var wrote string
				_, err := runner.Start(t.Context(), failingLaunch{box, t, live, h.person, fails.writing, fails.began, &wrote},
					sandbox.RunRequest{Brief: "work", System: "SEAT", MCPServers: map[string]sandbox.MCPServer{
						"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://engine.example.com/mcp/TOKEN"}}})
				if err == nil || !strings.Contains(err.Error(), "the box ") || strings.Contains(err.Error(), "out of the box home") {
					t.Fatalf("the start answered %v, want its failure alone", err)
				}
				if !strings.Contains(wrote, h.run) {
					t.Fatalf("as the launch failed the home's settings held %q, want the run's own in them", wrote)
				}
				check := func(when string) {
					t.Helper()
					raw := boxFile(t, box, live)
					got, err := h.read(raw)
					want, _ := h.read(h.person)
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("%s the home's settings hold %s (%v), want the person's own %s", when, raw, err, h.person)
					}
					for _, f := range h.records(p) {
						if _, err := os.Lstat(f); !os.IsNotExist(err) {
							t.Errorf("%s the record %s is still there (%v)", when, f, err)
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
