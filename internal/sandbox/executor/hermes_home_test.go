package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// hermesLoadsStandIn is the `hermes` a Hermes run's row runs: it answers the
// release and the plugin's enabling as the carry script's `plugon` would, writes
// the run's overlay as its `overlay` would, answers the checkout gate and what
// its gateway connects with none, and for `chat` records its argv, environment
// and brief with the overlay and the skills it was handed, then answers as a
// finished run.
const hermesLoadsStandIn = "#!/bin/sh\n" +
	"case \"$1\" in --version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;; chat) ;;\n" +
	"--run-module) shift 4; [ \"$2\" != connects ] || { echo 'crewlet-carry none'; exit 0; }; [ \"$2\" != gate ] || { echo '{}' > \"$4\"; echo 'crewlet-carry ok'; exit 0; }; [ \"$2\" != plugon ] || { echo 'crewlet-carry ok'; exit 0; }; [ \"$2\" = overlay ] || exit 0; mkdir -p \"$4\" && cp \"$3\" \"$4/config.yaml\" && " +
	"echo 'crewlet-carry ok'; exit 0;;\n" +
	"*) exit 0;; esac\n" +
	"cp \"$HERMES_MANAGED_DIR/config.yaml\" \"$HOME/observed.overlay\"\n" +
	"cp -RL \"$HERMES_HOME/skills\" \"$HOME/observed.skills\" 2> /dev/null\n" + observedRun

// hermesLoads is the Hermes Agent row of TestEveryRunLoadsWhatAPersonsSessionLoads.
// The box home holds a person's Hermes home (config.yaml with its own MCP
// server, .env, SOUL.md, memories, skills, a plugin, hooks, cron) and the
// start directory its instructions: as `hermes chat` starts, every file is as
// the home wrote it, HERMES_HOME is the home's own, the run's settings are an
// overlay naming the bridge, and the run's plugin sits beside the home's, as
// its skill does while Hermes runs. Mutations, each red: pin HERMES_HOME elsewhere; write the run's
// settings into the home's config.yaml; clear the home's skills or plugins.
func hermesLoads(t *testing.T) {
	c := homeCase{kept: []string{".hermes/config.yaml", ".hermes/.env", ".hermes/SOUL.md",
		".hermes/memories/MEMORY.md", ".hermes/skills/kept/SKILL.md", ".hermes/plugins/kept/plugin.yaml",
		".hermes/hooks/kept/HOOK.yaml", ".hermes/cron/jobs.json", ".bashrc", ".profile", "workspace/AGENTS.md",
		"workspace/.hermes.md"}}
	runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": hermesLoadsStandIn})
	above := fillHome(t, box, c)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Skills: loadsSkills,
		SkillLoads: loadsSkillLoads})
	checkHome(t, box, c, above)

	p := executor.PathsFor(box)
	if got := observedEnv(t, box)["HERMES_HOME"]; got != p.HermesHome() {
		t.Errorf("hermes started with HERMES_HOME=%q, want the home's own %s", got, p.HermesHome())
	}
	if overlay := boxFile(t, box, box.Home()+"/observed.overlay"); !strings.Contains(overlay, codexBridgeURL) {
		t.Errorf("the run's overlay names no bridge:\n%s", overlay)
	}
	for _, own := range []string{box.Home() + "/observed.skills/crewlet:deploy/SKILL.md",
		box.Home() + "/observed.skills/kept/SKILL.md", p.HermesPlugin()} {
		if _, err := os.Stat(own); err != nil {
			t.Errorf("the run's own %s is not beside the home's: %v", own, err)
		}
	}
	if left, err := os.ReadDir(p.HermesSkills()); err != nil || len(left) != 1 {
		t.Errorf("after the run the home's skills are %v (%v), want its own alone", left, err)
	}
}

// A RUN WHOSE HERMES HOME IS A LINK OUT OF THE BOX GETS A HOME AND A GATEWAY OF
// ITS OWN, so its launch never edits the session store the link leads to: a
// whole run's Hermes, its plugin there, writes its store in the box, the linked
// home's is byte for byte what it was, and the box's next run finds the home of
// its own kept.
//
// Mutations, each red: run in the linked home; install the runner's plugin
// there; let the clear remove the box's own home.
func TestAHermesRunNeverEditsTheStoreItsHomeLinksTo(t *testing.T) {
	t.Parallel()
	const store = "the linked home's store"
	runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": strings.Replace(hermesLoadsStandIn,
		observedRun, "echo 'the run' > \"$HERMES_HOME/state.db\"\ncat \"$HERMES_HOME/config.yaml\" > \"$HOME/observed.config\"\n"+observedRun, 1)})
	p, linked := executor.PathsFor(box), t.TempDir()
	for name, body := range map[string]string{"state.db": store, "config.yaml": "display: {}\n"} {
		if err := os.WriteFile(filepath.Join(linked, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(linked, p.HermesHome()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
		if got := observedEnv(t, box)["HERMES_HOME"]; got != p.HermesRunHome() {
			t.Fatalf("hermes started with HERMES_HOME=%q, want the box's own home %s", got, p.HermesRunHome())
		}
		if got := boxFile(t, box, box.Home()+"/observed.config"); got != "display: {}\n" {
			t.Errorf("the run's Hermes reads the configuration %q, want the linked home's", got)
		}
		if raw, err := os.ReadFile(filepath.Join(linked, "state.db")); err != nil || string(raw) != store {
			t.Errorf("the linked home's store reads %q after the run (%v), want it as it was", raw, err)
		}
		if _, err := os.Stat(filepath.Join(linked, "plugins", filepath.Base(p.HermesPlugin()))); !os.IsNotExist(err) {
			t.Errorf("the run installed its plugin in the linked home (%v)", err)
		}
		if err := os.WriteFile(p.HermesRunHome()+"/kept", nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
	if _, err := os.Stat(p.HermesRunHome() + "/kept"); err != nil {
		t.Errorf("the box's own Hermes home was made anew between runs: %v", err)
	}
}

// A `hermes` THAT RUNS NO MODULE IS REFUSED BY NAME, never as a failed plugin:
// the refusal holds the program's path, its own words and, where a launcher that
// does run one is beside its checkout, that launcher's folder. A failure of a
// `hermes` that runs modules keeps the plugin's words, and a launch that goes
// well never asks.
//
// Mutations, each red: judge by the path; name the folder unseen; ask before
// the first call fails.
func TestAHermesThatRunsNoModuleIsRefusedByName(t *testing.T) {
	t.Parallel()
	const (
		said    = "hermes: 'cProfile' is not a `hermes` command."
		noRun   = "does not run a Python module"
		plugins = "could not be added to the plugins"
		version = "[ \"$1\" != --version ] || { echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0; }\n"
		own     = "#!/bin/sh\n" + version + "echo \"" + "hermes: 'cProfile' is not a \\`hermes\\` command." + "\" >&2\necho 'Did you mean: profile?' >&2\nexit 2\n"
		modules = "#!/bin/sh\n" + version + "[ \"$1 $2\" != '--run-module this' ] || { : > \"$HOME/asked\"; echo 'The Zen of Python, by Tim Peters'; exit 0; }\n"
	)
	for _, tc := range []struct {
		name, first, launcher string
		want, never           []string
		asked, runs           bool
	}{
		{name: "the launcher beside it", first: own, launcher: modules + "exit 1\n",
			want: []string{noRun, said, "/checkout/venv/bin/hermes", "put CHECKOUT/.hermes/bin first on PATH"}, never: []string{plugins}, asked: true},
		{name: "no launcher", first: own,
			want: []string{noRun, said, "the launcher that `hermes pm install` writes"}, never: []string{plugins, ".hermes/bin"}},
		{name: "a launcher that runs none either", first: own, launcher: own,
			want: []string{noRun, "the launcher that `hermes pm install` writes"}, never: []string{plugins, ".hermes/bin"}},
		{name: "one that runs modules, whatever its path", first: modules + "exit 1\n",
			want: []string{plugins}, never: []string{noRun}, asked: true},
		{name: "a launch that goes well", first: modules + strings.TrimPrefix(hermesLoadsStandIn, "#!/bin/sh\n"), runs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewHermes(), nil)
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			checkout += "/checkout"
			for path, script := range map[string]string{"/venv/bin/hermes": tc.first, "/.hermes/bin/hermes": tc.launcher} {
				if script == "" {
					continue
				}
				if err = os.MkdirAll(filepath.Dir(checkout+path), 0o700); err != nil {
					t.Fatal(err)
				}
				executor.WriteHostProgram(t, checkout+path, script)
			}
			// ON PATH THROUGH A LINK, as an install's folder of commands holds it.
			if err = os.Symlink(checkout+"/venv/bin/hermes", executor.PathsFor(box).BinDir()+"/hermes"); err != nil {
				t.Fatal(err)
			}
			runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
			res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			for _, want := range tc.want {
				if want = strings.ReplaceAll(want, "CHECKOUT", checkout); !strings.Contains(res.Error, want) {
					t.Errorf("the run's error lacks %q:\n%s", want, res.Error)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(res.Error, never) {
					t.Errorf("the run's error says %q:\n%s", never, res.Error)
				}
			}
			if _, err = os.Stat(box.Home() + "/asked"); (err == nil) != tc.asked {
				t.Errorf("asked whether a hermes runs a module: %v, want %v", err == nil, tc.asked)
			}
			if _, err = os.Stat(box.Home() + "/observed.overlay"); (err == nil) != tc.runs {
				t.Errorf("the run's Hermes started: %v, want %v", err == nil, tc.runs)
			}
		})
	}
}
