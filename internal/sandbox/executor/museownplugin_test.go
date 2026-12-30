package executor_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// museStoreStandIn is a muse keeping its plugins and their approvals in the files
// 1.4.25 keeps them in: an install writes installed.json, an approval the settings,
// dropping each server's `required` as it rewrites them, and a removal both (all
// measured). `muse exec` leaves both files as it finds them (seen.store, seen.settings)
// and, where $HOME/wait is there, waits until it is gone. $HOME/drop holds how many
// times another box's change drops the plugins of this one before exec starts.
const museStoreStandIn = `
import json, os, sys, time
home, args = os.environ["HOME"], sys.argv[1:]
store, settings = home + "/.local/share/muse/plugins/installed.json", os.environ.get("XDG_CONFIG_HOME", home + "/.config") + "/muse/settings.json"
def read(at, none):
    try:
        with open(at) as f: return json.load(f)
    except FileNotFoundError: return none
def write(at, what):
    os.makedirs(os.path.dirname(at), exist_ok=True)
    with open(at, "w") as f: json.dump(what, f)
def dropping():
    try: left = int(open(home + "/drop").read())
    except FileNotFoundError: return
    if left > 0:
        open(home + "/drop", "w").write(str(left - 1))
        now = read(store, {}); now["plugins"] = {k: v for k, v in now["plugins"].items() if home not in v.get("from", "")}; write(store, now)
with open(home + "/muse-calls", "a") as f: f.write(" ".join(args) + "\n")
if args[0] == "--version": print("Muse Code 1.4.25 (1.4.25-R9361.1)")
elif args[:2] == ["plugins", "install"]:
    manifest = read(args[2] + "/.muse-plugin/plugin.json", None); name = manifest["name"]
    with open(home + "/marked", "a") as f: f.write(str(os.path.exists(os.path.dirname(store) + "/" + name + ".crewlet")) + "\n")
    now = read(store, {"version": 1, "plugins": {}})
    now["plugins"][name] = {"enabled": True, "from": args[2], "hooks": [h["id"] for h in manifest["capabilities"]["hooks"]]}
    write(store, now); print(json.dumps({"installed": {"id": name, "package_sha256": "sha256:" + "0" * 64}}))
elif args[:2] == ["plugins", "approve"]:
    now = read(settings, {})
    for h in read(store, {})["plugins"][args[2]]["hooks"]: now.setdefault("runtime_capabilities", {})["plugin:%s:hook:%s" % (args[2], h)] = {"enabled": True}
    for server in now.get("mcpServers", {}).values(): server.pop("required", None)
    write(settings, now); dropping()
elif args[:2] == ["plugins", "remove"]:
    now = read(store, {"plugins": {}})
    if args[2] not in now["plugins"]: sys.exit(1)
    del now["plugins"][args[2]]; write(store, now)
    now = read(settings, {}); caps = now.get("runtime_capabilities", {})
    for key in [k for k in caps if k.startswith("plugin:%s:" % args[2])]: del caps[key]
    write(settings, now)
elif args[:2] == ["mcp", "add-json"]:
    now = read(settings, {}); now.setdefault("mcpServers", {})[args[2]] = json.loads(args[3]); write(settings, now)
elif args[0] == "exec":
    for name, at in ("store", store), ("settings", settings):
        write(home + "/seen." + name + ".part", read(at, {})); os.rename(home + "/seen." + name + ".part", home + "/seen." + name)
    while os.path.exists(home + "/wait"): time.sleep(0.05)
`

// museStoreBoxes is n boxes whose Muse plugin store is one directory out of every
// home, and where settings says so their Muse settings too; shared is the store.
func museStoreBoxes(t *testing.T, n int, settings bool) (runners []*executor.Runner, boxes []sandbox.Sandbox, shared string) {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the stand-in keeps Muse's plugin store in it", "install python3")
	out := t.TempDir()
	shared = out + "/plugins"
	plantFile(t, shared+"/installed.json", `{"version":1,"plugins":{"theirs":{"enabled":true}}}`)
	plantFile(t, out+"/config/settings.json", `{"schema_version":1}`)
	for range n {
		runner, box := standInBox(t, executor.NewMuse(), map[string]string{"muse": "#!" + python + museStoreStandIn})
		p := executor.PathsFor(box)
		links := map[string]string{filepath.Dir(p.MuseInstalled()): shared}
		if settings {
			links[p.MuseConfig()] = out + "/config"
		}
		for at, to := range links {
			if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(to, at); err != nil {
				t.Fatal(err)
			}
		}
		runners, boxes = append(runners, runner), append(boxes, box)
	}
	return runners, boxes, shared
}

// musePlugins is the ids in the plugin store at file.
func musePlugins(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var store struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if err = json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("%s: %v\n%s", file, err, raw)
	}
	ids := []string{}
	for id := range store.Plugins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// museMarkers is the plugins the store in shared has a marker of.
func museMarkers(t *testing.T, shared string) []string {
	t.Helper()
	found, err := filepath.Glob(shared + "/*.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range found {
		found[i] = strings.TrimSuffix(filepath.Base(f), ".crewlet")
	}
	return found
}

// museNotesRun is a run that brings the notes plugin and a server Muse must keep.
func museNotesRun() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "x", Steer: steerWiring,
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: steerWiring.URL, AlwaysLoaded: true}}}
}

// A MUSE RUN'S PLUGIN IN A LINKED STORE OUTLIVES ANOTHER BOX'S RUN: each brings one
// under an id of its own, marked before it is installed, and takes out its own as it
// ends; both over, nothing of either is left, and a person's plugin stays throughout.
//
// Mutations, each red: one id for every box; the marker after the install; no
// release at the end; the release in place of every run's.
func TestAMuseRunsPluginInALinkedStoreOutlivesAnotherBoxsRun(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string]bool{"the store linked": false, "the settings linked too": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runners, boxes, shared := museStoreBoxes(t, 2, settings)
			first, second := executor.PathsFor(boxes[0]).MuseOwnPlugin(), executor.PathsFor(boxes[1]).MuseOwnPlugin()
			plantFile(t, boxes[0].Home()+"/wait", "")
			handle, err := runners[0].Start(t.Context(), boxes[0], museNotesRun())
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			waitForFile(t, boxes[0].Home()+"/seen.settings", "the first run's muse never started")
			runObserved(t, runners[1], boxes[1], museNotesRun())
			if got, want := musePlugins(t, boxes[1].Home()+"/seen.store"), slices.Sorted(slices.Values([]string{first, second, "theirs"})); !slices.Equal(got, want) {
				t.Errorf("the second run started with the plugins %q, want %q", got, want)
			}
			if got, marked := musePlugins(t, shared+"/installed.json"), museMarkers(t, shared); !slices.Equal(got, []string{first, "theirs"}) ||
				!slices.Equal(marked, []string{first}) {
				t.Errorf("the second run over, the store holds %q and marks %q, want the live run's", got, marked)
			}
			if err = os.Remove(boxes[0].Home() + "/wait"); err != nil {
				t.Fatal(err)
			}
			awaitOver(t, runners[0], boxes[0], handle, time.Minute, "its muse waits for nothing more")
			if got, marked := musePlugins(t, shared+"/installed.json"), museMarkers(t, shared); !slices.Equal(got, []string{"theirs"}) || len(marked) != 0 {
				t.Errorf("both runs over, the store holds %q and marks %q, want the person's alone", got, marked)
			}
			for i, box := range boxes {
				if got := boxFile(t, box, box.Home()+"/marked"); strings.Contains(got, "False") {
					t.Errorf("run %d installed its plugin before its marker: %q", i+1, got)
				}
				// Read by this host: a box's own read follows no link out of its home. A home
				// that had no settings has none again.
				if got, err := os.ReadFile(executor.PathsFor(box).MuseSettings()); err != nil && !os.IsNotExist(err) || strings.Contains(string(got), "crewlet-") {
					t.Errorf("run %d leaves its own in the settings (%v): %s", i+1, err, got)
				}
			}
		})
	}
}

// A LAUNCH TAKES OUT WHAT DEAD RUNS LEFT in a linked store, its own box's at once and
// another's once its marker lapsed, and never a live run's; a plugin a person named so
// has no marker and stays.
//
// Mutations, each red: no look at the launch; take every marked one; leave the box's own.
func TestAMuseLaunchTakesOutDeadRunsPlugins(t *testing.T) {
	t.Parallel()
	runners, boxes, shared := museStoreBoxes(t, 1, false)
	own := executor.PathsFor(boxes[0]).MuseOwnPlugin()
	const dead, live, theirs = "crewlet-notes-00000000dead", "crewlet-notes-00000000beef", "crewlet-notes-mine"
	plantFile(t, shared+"/installed.json", fmt.Sprintf(`{"version":1,"plugins":{%q:{"enabled":false},%q:{"enabled":true},%q:{"enabled":true},%q:{"enabled":false}}}`,
		dead, live, theirs, own))
	for _, id := range []string{dead, live, own} {
		plantFile(t, shared+"/"+id+".crewlet", "")
	}
	lapsed := time.Now().Add(-time.Hour)
	if err := os.Chtimes(shared+"/"+dead+".crewlet", lapsed, lapsed); err != nil {
		t.Fatal(err)
	}
	runObserved(t, runners[0], boxes[0], museNotesRun())
	if got, want := musePlugins(t, boxes[0].Home()+"/seen.store"), slices.Sorted(slices.Values([]string{live, own, theirs})); !slices.Equal(got, want) {
		t.Errorf("the run started with the plugins %q, want %q", got, want)
	}
	if got := museMarkers(t, shared); !slices.Equal(got, []string{live}) {
		t.Errorf("the run over, the store marks %q, want the live run's alone", got)
	}
}

// A PLUGIN ANOTHER BOX'S CHANGE DROPPED IS PUT IN ONCE MORE before Muse starts, the
// run's servers as it added them; dropped again, the run goes on and says it has none.
//
// Mutations, each red: no look before the start; say nothing.
func TestAMuseRunsDroppedPluginIsPutInOnceMore(t *testing.T) {
	t.Parallel()
	const none = "crewlet: the run's notes plugin could not be installed"
	for name, c := range map[string]struct {
		drops string
		there bool
	}{"dropped once": {"1", true}, "dropped twice": {"2", false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runners, boxes, _ := museStoreBoxes(t, 1, false)
			box, p := boxes[0], executor.PathsFor(boxes[0])
			plantFile(t, box.Home()+"/drop", c.drops)
			runObserved(t, runners[0], box, museNotesRun())
			if got := slices.Contains(musePlugins(t, box.Home()+"/seen.store"), p.MuseOwnPlugin()); got != c.there {
				t.Errorf("muse started with the run's plugin there: %v, want %v", got, c.there)
			}
			if got := strings.Count(boxFile(t, box, p.Err()), none); got != map[bool]int{true: 0, false: 1}[c.there] {
				t.Errorf("the run says %d times that it has no plugin, its plugin there: %v", got, c.there)
			}
			if got := boxFile(t, box, box.Home()+"/seen.settings"); !strings.Contains(got, `"required": true`) {
				t.Errorf("muse started with a server it need not have: %s", got)
			}
		})
	}
}

// A PERSON'S OFF FOR ANY RUN'S PLUGIN IS ONE FOR EVERY RUN'S while it stands, and the
// refusal names the one that lasts. One for a plugin of the box's own goes with the run
// that brought it.
//
// One for a plugin that is no longer installed was another run's, and counts no more.
//
// Mutations, each red: read the shared id alone; read the held settings alone; leave
// out what lasts; count one for a plugin that is gone.
func TestAMuseRunIsRefusedByAnOffForAnotherRunsPlugin(t *testing.T) {
	t.Parallel()
	const live = "crewlet-notes-00000000beef"
	for name, c := range map[string]struct{ installed, settings string }{
		"disabled":          {`{"version":1,"plugins":{"` + live + `":{"enabled":false}}}`, `{}`},
		"a hook rejected":   {`{"version":1,"plugins":{"` + live + `":{"enabled":true}}}`, `{"runtime_capabilities":{"plugin:` + live + `:hook:stop":{"enabled":false}}}`},
		"its activation":    {`{"version":1,"plugins":{"` + live + `":{"enabled":true}}}`, `{"plugins":{"activation":{"` + live + `":"off"}}}`},
		"the one that last": {`{"version":1,"plugins":{}}`, `{"plugins":{"activation":{"crewlet-notes":"off"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runners, boxes, shared := museStoreBoxes(t, 1, false)
			box, p := boxes[0], executor.PathsFor(boxes[0])
			plantFile(t, shared+"/installed.json", c.installed)
			plantFile(t, shared+"/"+live+".crewlet", "")
			plantFile(t, p.MuseSettings(), c.settings)
			_, err := runners[0].Start(t.Context(), box, museNotesRun())
			if err == nil {
				t.Fatal("the run started over a person's off")
			}
			lasts := strings.Contains(err.Error(), `set plugins.activation.crewlet-notes to "off"`)
			if named := strings.Contains(err.Error(), live); named != (name != "the one that last") || lasts != named {
				t.Errorf("the refusal names the run's plugin: %v, and the off that lasts: %v\n%v", named, lasts, err)
			}
		})
	}
	t.Run("for a plugin that is gone", func(t *testing.T) {
		t.Parallel()
		runners, boxes, shared := museStoreBoxes(t, 1, false)
		plantFile(t, shared+"/installed.json", `{"version":1,"plugins":{}}`)
		plantFile(t, executor.PathsFor(boxes[0]).MuseSettings(), `{"schema_version":1,"plugins":{"activation":{"`+live+`":"off"}}}`)
		runObserved(t, runners[0], boxes[0], museNotesRun())
	})
	// Set while another box's run holds the settings both homes link to, so it stands
	// in the live ones alone.
	t.Run("set while a run works", func(t *testing.T) {
		t.Parallel()
		runners, boxes, _ := museStoreBoxes(t, 2, true)
		working := executor.PathsFor(boxes[0])
		plantFile(t, boxes[0].Home()+"/wait", "")
		handle, err := runners[0].Start(t.Context(), boxes[0], museNotesRun())
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForFile(t, boxes[0].Home()+"/seen.settings", "the first run's muse never started")
		plantFile(t, working.MuseSettings(), `{"plugins":{"activation":{"`+working.MuseOwnPlugin()+`":"off"}}}`)
		if _, err = runners[1].Start(t.Context(), boxes[1], museNotesRun()); err == nil || !strings.Contains(err.Error(), working.MuseOwnPlugin()) {
			t.Errorf("a run beside the one whose plugin a person switched off: %v, want a refusal naming that plugin", err)
		}
		if err = os.Remove(boxes[0].Home() + "/wait"); err != nil {
			t.Fatal(err)
		}
		awaitOver(t, runners[0], boxes[0], handle, time.Minute, "its muse waits for nothing more")
	})
}

// A RUN'S HOOK IN A LINKED STORE ANSWERS IN ITS OWN SESSIONS ALONE, and in any other,
// a person's own among them, takes its input, says nothing and changes nothing.
//
// So does one whose shell fails: here it finds no program to take the input with.
//
// Mutations, each red: drop either question; answer where no session is named; end as
// what failed did.
func TestAMuseRunsLinkedHookAnswersInItsOwnSessionsAlone(t *testing.T) {
	t.Parallel()
	p := executor.Paths{Home: t.TempDir(), Box: "box-1"}
	other := executor.Paths{Home: p.Home, Box: "box-2"}
	const session, record = "0b5e0000-0000-4000-8000-000000000001", "id 0b5e0000-0000-4000-8000-000000000001\ncontinued no\n"
	hook := filepath.Join(t.TempDir(), "own-hook")
	plantFile(t, hook, executor.MuseOwnHookScript(p))
	for name, c := range map[string]struct {
		plugin, session, record string
		answers                 bool
	}{
		"its own":                    {p.MuseOwnPlugin(), session, record, true},
		"another box's plugin":       {other.MuseOwnPlugin(), session, record, false},
		"a person's session":         {p.MuseOwnPlugin(), "0b5e0000-0000-4000-8000-000000000002", record, false},
		"part of the run's id":       {p.MuseOwnPlugin(), "0b5e0000", record, false},
		"no session named":           {p.MuseOwnPlugin(), "", "id \n" + record, false},
		"no plugin named":            {"", session, record, false},
		"no record, its run cleared": {p.MuseOwnPlugin(), session, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(p.SessionRecord())
			if c.record != "" {
				plantFile(t, p.SessionRecord(), c.record)
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", hook, c.plugin, "/bin/sh", "-c", "cat; echo answered > "+p.WorkDir()+"/taken")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "MUSE_SESSION_ID=" + c.session}
			// PAST A PIPE'S ROOM, so a hook that leaves its input unread fails the write.
			input := strings.Repeat("x", 1<<20)
			cmd.Stdin = strings.NewReader(input)
			said, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the hook failed: %v\n%s", err, said[:min(len(said), 400)])
			}
			want := ""
			if c.answers {
				want = input
			}
			if string(said) != want {
				t.Errorf("the hook answered %d bytes, want %d", len(said), len(want))
			}
			if _, err := os.Stat(p.WorkDir() + "/taken"); (err == nil) != c.answers {
				t.Errorf("the hook took from the run's records: %v, want %v", err == nil, c.answers)
			}
			_ = os.Remove(p.WorkDir() + "/taken")
			if c.answers {
				return
			}
			bare := exec.CommandContext(t.Context(), "/bin/sh", hook, c.plugin, "/bin/sh", "-c", "exit 2")
			bare.Env = []string{"PATH=" + t.TempDir(), "MUSE_SESSION_ID=" + c.session}
			if out, err := bare.Output(); err != nil || len(out) != 0 {
				t.Errorf("a hook whose shell fails answered %q and ended %v, want nothing and no failure", out, err)
			}
		})
	}
}
