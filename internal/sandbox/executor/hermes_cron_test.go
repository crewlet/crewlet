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
