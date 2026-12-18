package executor_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesCronProbe loads the staged provider as Hermes 0.23.3's loader does (a
// CronScheduler subclass in the directory's __init__.py) against a stand-in of
// its contract: `name` and `start` abstract, as measured. The stand-in's
// cron.scheduler, which holds the tick that reads jobs.json and dispatches them,
// raises if imported. It prints the provider's name, what start did with the
// stop event, and whether the scheduler was imported.
const hermesCronProbe = `import importlib.util, json, os, sys
stand = sys.argv[2]
os.makedirs(os.path.join(stand, "cron"))
with open(os.path.join(stand, "cron", "__init__.py"), "w") as f:
    f.write("")
with open(os.path.join(stand, "cron", "scheduler_provider.py"), "w") as f:
    f.write("""from abc import ABC, abstractmethod
class CronScheduler(ABC):
    @property
    @abstractmethod
    def name(self): ...
    @abstractmethod
    def start(self, stop_event, *, adapters=None, loop=None, interval=60): ...
""")
with open(os.path.join(stand, "cron", "scheduler.py"), "w") as f:
    f.write("raise RuntimeError('the provider read the scheduler')\n")
sys.path.insert(0, stand)
from cron.scheduler_provider import CronScheduler
spec = importlib.util.spec_from_file_location("_hermes_user_cron.provider", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
found = [v for v in vars(m).values() if isinstance(v, type) and issubclass(v, CronScheduler) and v is not CronScheduler]
provider = found[0]()
class Stop:
    waited = 0
    def wait(self, timeout=None):
        Stop.waited += 1
        return True
provider.start(Stop(), adapters=None, loop=None, interval=60, can_dispatch=None)
print(json.dumps({"providers": len(found), "name": provider.name, "waited": Stop.waited,
                  "scheduler": "cron.scheduler" in sys.modules}))
`

// A HERMES RUN SCHEDULES NOTHING FOR LATER, and no job its box holds fires in
// it: every run disables the `cronjob` toolset (cronjob_manage), and names in
// its overlay's cron.provider the provider its script installs under the home's
// plugins, one that waits for the gateway's stop and dispatches nothing.
// Hermes's ticker has no off setting, so this is how it is stopped (measured on
// 0.23.3: a job seeded in jobs.json fires 4 s into a fresh run, none with it).
//
// Mutations, each red: drop the toolset or the provider from the overlay, name
// another directory, install it elsewhere, have start tick or return before
// the stop, or leave CronScheduler out of the file Hermes's loader scans.
func TestAHermesRunSchedulesNothingAndFiresNoJobItsBoxHolds(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the runner's Hermes cron provider", "install python3")
	box := sandbox.NewFakeSandbox("b")
	p := executor.PathsFor(box)
	req := sandbox.RunRequest{Brief: "x"}
	if _, err := (executor.Hermes{}).WriteConfig(t.Context(), box, req, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	raw, err := box.ReadFile(t.Context(), p.HermesOverlayStaged())
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct {
		Agent struct {
			Disabled []string `json:"disabled_toolsets"`
		} `json:"agent"`
		Cron struct {
			Provider string `json:"provider"`
		} `json:"cron"`
	}
	if err := json.Unmarshal(raw, &overlay); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(overlay.Agent.Disabled, "cronjob") {
		t.Errorf("the overlay disables %v, not the cronjob toolset", overlay.Agent.Disabled)
	}
	if want := filepath.Base(p.HermesCronOff()); overlay.Cron.Provider != want || filepath.Dir(p.HermesCronOff()) != p.HermesHome()+"/plugins" {
		t.Errorf("cron.provider is %q, want %q, the directory %s under the home's plugins", overlay.Cron.Provider, want,
			p.HermesCronOff())
	}
	script := scriptOf(t, commandOf(executor.Hermes{}, req, p, ""))
	if install := "cp -R " + shellword.Quote(p.HermesStage()+"/cron-off") + " " + shellword.Quote(p.HermesCronOff()); !strings.Contains(script, install) {
		t.Errorf("the script does not install the provider (%s):\n%s", install, script)
	}
	source, err := box.ReadFile(t.Context(), p.HermesStage()+"/cron-off/__init__.py")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source[:min(len(source), 8192)]), "CronScheduler") {
		t.Error("the provider's first 8 KiB do not name CronScheduler, which Hermes's loader looks for")
	}
	file := filepath.Join(t.TempDir(), "__init__.py")
	if err := os.WriteFile(file, source, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(python, "-I", "-c", hermesCronProbe, file, t.TempDir()).Output()
	if err != nil {
		t.Fatalf("the probe: %v", err)
	}
	var got struct {
		Providers int    `json:"providers"`
		Name      string `json:"name"`
		Waited    int    `json:"waited"`
		Scheduler bool   `json:"scheduler"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe printed %q: %v", out, err)
	}
	if got.Providers != 1 || got.Name != overlay.Cron.Provider || got.Waited != 1 || got.Scheduler {
		t.Errorf("the provider = %+v, want one named %q that waits for the stop once and never reads the scheduler",
			got, overlay.Cron.Provider)
	}
}

// A HERMES RUN STARTS ONLY WHERE HERMES'S OWN CODE WOULD START THE RUN'S
// SCHEDULER, asked as its gateway asks it: one ticking more than one profile
// home, or unable to find, load or use the run's provider, falls back to the
// built-in ticker, which fires the box's jobs (0.23.3's source), so the run is
// refused, naming why; no answer (a module moved) refuses it too. The real
// 0.23.3 under this script (testdata/hermes/0.23.3/cron-off) started a run
// beside due jobs and fired none, and refused one holding two profiles in the
// words the stand-in's case must give. Mutations, each red: drop the check;
// pass an empty answer; ask the resolver without the profile mode.
func TestAHermesRunStartsOnlyWhereHermesWouldRunTheSchedulerThatFiresNothing(t *testing.T) {
	t.Parallel()
	const refused = "Hermes Agent would fire the scheduled jobs its box holds: "
	measured := hermesCronMeasured(t)
	for name, tc := range map[string]struct {
		plant   map[string]string
		modules map[string]string // stand-in modules replaced, under py/
		fails   []string
	}{
		"Hermes would start the run's scheduler": {plant: map[string]string{".hermes/cron/jobs.json": `{"jobs": []}`}},
		"the box holds two named profiles, so the gateway ticks three homes": {plant: map[string]string{
			".hermes/profiles/work/config.yaml": "{}", ".hermes/profiles/play/config.yaml": "{}"},
			fails: []string{refused, measured}},
		"Hermes could not load the run's provider": {
			modules: map[string]string{"plugins/cron_providers/__init__.py": "def load_cron_scheduler(name):\n    return None\n"},
			fails: []string{refused, `Hermes would run the cron scheduler "builtin", not the run's crewlet_cron_off`,
				"/.hermes/plugins/crewlet_cron_off"}},
		"a release moved the gateway's tick set": {
			modules: map[string]string{"gateway/run.py": "def load_gateway_config_for_runner():\n    return {}\n"},
			fails:   []string{"Hermes Agent's own code did not say which cron scheduler it would start", "ImportError"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, bin := hermesGuardBoxModules(t)
			plant(t, box, tc.plant)
			for module, src := range tc.modules {
				if err := os.WriteFile(filepath.Join(bin, "py", module), []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
			checkSwitchOff(t, box, res, switchOffCase{fails: tc.fails})
		})
	}
}

// hermesCronMeasured is the refusal the real Hermes 0.23.3 gave under this
// change's script for a box holding the profiles work and play, after
// checking its record that a run beside due jobs fired none of them.
func hermesCronMeasured(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "cron-off", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	record := string(raw)
	for _, want := range []string{"model requests carrying a job's prompt: 0\n", "files the script job writes: none\n"} {
		if !strings.Contains(record, want) {
			t.Fatalf("the recorded run beside due jobs does not say %q:\n%s", want, record)
		}
	}
	_, refusal, ok := strings.Cut(record, "\ncrewlet: ")
	if !ok {
		t.Fatalf("the record holds no refusal:\n%s", record)
	}
	return strings.TrimSpace(refusal)
}

// hermesCronAskStandIn is the slice of Hermes 0.23.3's modules the carry
// script's cronoff reads, its plugin host a child process started in the
// block and stopped on its way out, as transient_plugin_host does (Popen,
// then a kill once its shutdown call goes unanswered). CASE is how the ask
// goes: "ok" answers the run's scheduler at once; "stop slow" too, its host's
// stop taking 6 s; "hangs" never answers; "stop hangs" never answers and the
// host's stop hangs too. A fifo at $D/up is told once the host runs.
var hermesCronAskStandIn = map[string]string{
	"cron/__init__.py": "", "gateway/__init__.py": "", "hermes_cli/__init__.py": "",
	"cron/scheduler_provider.py": `import os, time
class _Ours:
    name = "crewlet_cron_off"
def resolve_cron_scheduler():
    if os.environ["CASE"] not in ("ok", "stop slow"):
        time.sleep(60)
    return _Ours()
def scheduler_for_profile_mode(chosen, multiplex_profiles=False):
    return chosen
`,
	"gateway/run.py": `def load_gateway_config_for_runner():
    return {}
def _cron_tick_profile_homes(config):
    return []
`,
	"hermes_cli/plugin_isolation.py": `import contextlib, os, subprocess, time
@contextlib.contextmanager
def transient_plugin_host(before_stop=None):
    d = os.environ["D"]
    with open(os.path.join(d, "ask"), "w") as f:
        f.write(str(os.getpid()))
    host = subprocess.Popen(["sleep", "60"])
    with open(os.path.join(d, "host"), "w") as f:
        f.write(str(host.pid))
    if os.path.exists(os.path.join(d, "up")):
        with open(os.path.join(d, "up"), "w") as f:
            f.write("up")
    try:
        yield
    finally:
        if os.environ["CASE"] == "stop hangs":
            time.sleep(60)
        if os.environ["CASE"] == "stop slow":
            time.sleep(6)
        host.kill()
        host.wait()
        with open(os.path.join(d, "stopped"), "w") as f:
            f.write("yes")
`,
}

// A HERMES CRON ASK PAST ITS TIME LEAVES NOTHING RUNNING AND REFUSES THE RUN:
// the carry script's cronoff, launched as Hermes launches it (its interpreter
// exec'd), against modules whose plugin host is a child process like 0.23.3's.
// One past its deadline ends the host's block, so Hermes's own stop ends the
// host, and answers late; one whose stop hangs too is killed at the bound with
// its process group, the host in it. Each refuses the run, under every sh a
// box may run, and no process of the ask outlives it; one answering in time
// starts the run, even when its host's stop runs past the deadline. Mutations,
// each red: no deadline; kill the ask's pid alone; start the run on a late
// answer; keep the deadline armed after the answer.
func TestAHermesCronAskPastItsTimeLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	const within, bound = 5 * time.Second, 8 * time.Second
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range []struct {
			name           string
			refused, stops bool // the run refused; the host ended by Hermes's own stop
		}{{"ok", false, true}, {"stop slow", false, true}, {"hangs", true, true}, {"stop hangs", true, false}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir, cmd := hermesCronAskRun(t, sh, tc.name, func(paths executor.Paths) string {
					return executor.HermesCronCheckEnd + executor.HermesCronCheck(paths, within, bound) + "echo LAUNCHED\n"
				})
				out, err := cmd.CombinedOutput()
				if !tc.refused && (err != nil || !strings.HasSuffix(string(out), "LAUNCHED\n")) {
					t.Fatalf("an ask answering in time did not start the run: %v\n%s", err, out)
				}
				const late = "Hermes Agent's own code did not say within 8 s which cron scheduler it would start"
				if tc.refused && (err == nil || strings.Contains(string(out), "LAUNCHED") || !strings.Contains(string(out), late)) {
					t.Fatalf("a late ask: %v, want the run refused saying %q:\n%s", err, late, out)
				}
				if _, err := os.Stat(filepath.Join(dir, "stopped")); (err == nil) != tc.stops {
					t.Errorf("the host ended by Hermes's own stop: %v, want %v", err == nil, tc.stops)
				}
				for _, which := range []string{"ask", "host"} {
					if pid := readIn(t, dir, which); !processGone(t, pid) {
						t.Errorf("the ask's %s (pid %s) outlived the check", which, pid)
					}
				}
			})
		}
	})
}

// A HERMES RUN ENDED DURING ITS CRON CHECK LEAVES NOTHING OF THE CHECK RUNNING:
// the ask leads its own process group, out of the job's, so a run's end
// reaches it only through the script: an end request stops the check and
// skips its answer, the script's own end (quit) ends it, and a job killed
// outright, which no trap sees, leaves an ask that ends its group itself. The
// ask hangs with its plugin host running, under every sh a box may run, and
// the run ends well before the ask's own deadline. Mutations, each red: drop
// endcheck from the end request or the TERM trap; drop the ask's watch on its
// script; drop endcheck from quit (TestAHermesRunsEndStopsItsGateway).
func TestAHermesRunEndedDuringItsCronCheckLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	check := func(paths executor.Paths) string {
		return executor.HermesCronCheckEnd + `endasked=; endask() { endasked=1; }; trap endask USR1; trap 'endcheck; exit 143' TERM
` + executor.HermesCronCheck(paths, time.Minute, time.Minute) + `[ -z "$endasked" ] || { echo ENDED; exit 143; }
echo LAUNCHED
`
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range []struct {
			name string
			end  func(cmd *exec.Cmd) error
		}{
			{"end request", func(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGUSR1) }},
			{"terminated", func(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGTERM) }},
			{"killed outright", func(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir, cmd := hermesCronAskRun(t, sh, "hangs", check)
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // the job's own group, as a box's job has
				up := filepath.Join(dir, "up")
				if err := syscall.Mkfifo(up, 0o600); err != nil {
					t.Fatal(err)
				}
				var out strings.Builder
				cmd.Stdout, cmd.Stderr = &out, &out
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if said, err := os.ReadFile(up); err != nil || string(said) != "up" { // the host runs
					t.Fatalf("the ask's host never came up: %q, %v", said, err)
				}
				if err := tc.end(cmd); err != nil {
					t.Fatal(err)
				}
				ended := make(chan error, 1)
				go func() { ended <- cmd.Wait() }()
				giveUp := time.After(10 * time.Second) //fixedwait:liveness
				var err error
				select {
				case err = <-ended:
				case <-giveUp: // the ask's own deadline is a minute off
					t.Fatalf("the run's end waited on its cron check:\n%s", out.String())
				}
				if err == nil || strings.Contains(out.String(), "LAUNCHED") || strings.Contains(out.String(), "did not say") {
					t.Fatalf("a run ended during its check: %v, want it ended, neither started nor refused:\n%s", err, out.String())
				}
				for _, which := range []string{"ask", "host"} {
					pid := readIn(t, dir, which)
					for !processGone(t, pid) {
						select {
						case <-giveUp:
							t.Fatalf("the ask's %s (pid %s) outlived the run's end", which, pid)
						case <-time.After(20 * time.Millisecond): //fixedwait:liveness
						}
					}
				}
			})
		}
	})
}

// hermesCronAskRun is a run of the script for its paths under sh, against
// [hermesCronAskStandIn] in a directory of its own, the ask going as ask says.
func hermesCronAskRun(t *testing.T, sh boxShell, ask string, script func(executor.Paths) string) (string, *exec.Cmd) {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	dir := t.TempDir()
	paths := executor.Paths{Home: dir}
	for name, src := range hermesCronAskStandIn {
		writeIn(t, filepath.Join(dir, "py"), name, src)
	}
	writeIn(t, dir, strings.TrimPrefix(paths.HermesCarry(), dir+"/"), string(executor.HermesCarryScript))
	run := "import runpy, sys; sys.path.insert(0, " + strconv.Quote(filepath.Join(dir, "py")) +
		"); sys.argv = sys.argv[1:]; runpy.run_path(sys.argv[0], run_name='__main__')"
	launcher := "#!/bin/sh\n[ \"$1 $2 $3 $4\" = '--run-module cProfile -o /dev/null' ] || exit 2\nshift 4\nexec " +
		shellword.Quote(python) + " -I -c " + shellword.Quote(run) + " \"$@\"\n"
	writeIn(t, filepath.Join(dir, "bin"), "hermes", launcher)
	if err := os.Chmod(filepath.Join(dir, "bin", "hermes"), 0o700); err != nil {
		t.Fatal(err)
	}
	argv := append(slices.Clone(sh.argv), "-c", sh.prelude+script(paths))
	if len(sh.argv) == 0 {
		argv = append([]string{"sh"}, argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // the case's own shell
	cmd.Env = append(os.Environ(), "D="+dir, "CASE="+ask, "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	return dir, cmd
}

// processGone reports whether the process pid is gone: no such process, or
// one that exited and waits only to be reaped.
func processGone(t *testing.T, pid string) bool {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(pid))
	if err != nil {
		t.Fatalf("pid %q: %v", pid, err)
	}
	if err := syscall.Kill(n, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(n), "stat"))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	return strings.HasPrefix(rest, "Z")
}

// writeIn writes body to the file rel names under dir, its directories made.
func writeIn(t *testing.T, dir, rel, body string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
