package executor_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
