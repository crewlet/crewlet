package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// listensNowhere is the `api` of a settings file whose node takes no requests, and atItsAddress of one whose node does.
const (
	listensNowhere = "api: {auth: {admin: refuse}}"
	atItsAddress   = `api: {port: 8000, external_url: "http://localhost:8000", auth: {admin: serve, tokens: [` +
		"{id: ops, token: a-token-long-enough-to-pass, grants: [admin]}]}}"
)

// ownFile is a settings file in dir that a node can start with, holding more besides, as a node goes by it that was
// started with -debug and tries no change.
func ownFile(t *testing.T, dir, more string) *SettingsFile {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	at := filepath.Join(dir, "crewlet.yaml")
	writeSettings(t, at, "stream: {store_dir: "+strconv.Quote(filepath.Join(dir, "stream"))+"}\n"+
		"secrets: {active_key_id: k1, keys: [{id: k1, material: "+secrets.EncodeKey(key)+"}]}\n"+
		listensNowhere+"\n"+more)
	file, err := settingsfile.Read(at)
	if err != nil {
		t.Fatal(err)
	}
	return &SettingsFile{File: file, Flags: config.FlagSettings{"logging.level": "-debug"},
		Over: func(b *config.Bootstrap) error {
			b.Logging.Level = "debug"
			return nil
		}, Keep: func() error { return nil }}
}

func writeSettings(t *testing.T, at, text string) {
	t.Helper()
	if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runsWith is what says gives the setting at path as.
func runsWith(t *testing.T, says NodeSettings, path string) config.SettingInForce {
	t.Helper()
	at := slices.IndexFunc(says.Effective, func(s config.SettingInForce) bool { return s.Path == path })
	if at < 0 {
		return config.SettingInForce{}
	}
	return says.Effective[at]
}

// A NODE SAYS WHAT ITS FILE GIVES NOW AND WHAT IT RUNS WITH, which are two things once somebody edited the file.
// Where its engine is down the next one goes by the file as it is, so what stands in for it says that, and that
// nobody has started with it yet is no reason to leave it alone.
//
// Mutations: say what it was started with for what the file gives; say what the file gives now for what runs;
// refuse a change of a file that a node that is down goes by for its having been edited.
func TestANodeSaysWhatItsFileGivesAndWhatItRunsWith(t *testing.T) {
	t.Parallel()
	s := ownFile(t, t.TempDir(), "node: {id: node-a, max_concurrent: 2}\n")
	said := func(runs bool) NodeSettings {
		t.Helper()
		says, err := s.says(settingsReader{node: "node-a", runs: runs})
		if err != nil {
			t.Fatal(err)
		}
		if says.Node != "node-a" || says.File != s.File.Path() {
			t.Errorf("says %s of %s, want its own file", says.Node, says.File)
		}
		return says
	}
	turns := func(from any) config.SettingInForce {
		return config.SettingInForce{Path: "node.max_concurrent", Value: from, From: config.FromFile}
	}
	debug := config.SettingInForce{Path: "logging.level", Value: "debug", From: config.FromFlag, By: "-debug"}
	for _, runs := range []bool{true, false} {
		says := said(runs)
		if node := says.Settings["node"]; !reflect.DeepEqual(node, map[string]any{"id": "node-a", "max_concurrent": int64(2)}) ||
			runsWith(t, says, "node.max_concurrent") != turns(int64(2)) || runsWith(t, says, "logging.level") != debug {
			t.Errorf("running (%t), it says %+v", runs, says)
		}
		if says.Refusal != nil {
			t.Errorf("running (%t), a file of its own isn't changed: %v", runs, says.Refusal)
		}
	}
	writeSettings(t, s.File.Path(), strings.Replace(string(s.File.Text()), "max_concurrent: 2", "max_concurrent: 3", 1))
	for runs, now := range map[bool]any{true: int64(2), false: int64(3)} {
		says := said(runs)
		if node := says.Settings["node"]; !reflect.DeepEqual(node, map[string]any{"id": "node-a", "max_concurrent": int64(3)}) ||
			runsWith(t, says, "node.max_concurrent") != turns(now) {
			t.Errorf("edited, running (%t), it says %+v", runs, says)
		}
		if edited := says.Refusal != nil && says.Refusal.Code == SettingsEdited; edited != runs {
			t.Errorf("edited, running (%t), it says %+v of a change", runs, says.Refusal)
		}
	}
	// One that couldn't start with it runs with nothing.
	writeSettings(t, s.File.Path(), strings.Replace(string(s.File.Text()), "max_concurrent: 2", "max_concurrent: -1", 1))
	if says := said(false); len(says.Effective) != 0 || says.Settings == nil {
		t.Errorf("down, with a file it can't start with, it says %+v", says)
	}
	if says := said(true); runsWith(t, says, "node.max_concurrent") != turns(int64(2)) {
		t.Errorf("running, with a file it couldn't start with again, it says %+v", says)
	}
}

// WHAT SOMEBODY SET FOR THE WHOLE FLEET WINS OVER THE NODE'S OWN FILE, which says what it says, and no reader is told that nothing
// moved once somebody has. What stands in for an engine that is down asks the fleet for it, and says what it can where nobody
// answers.
//
// Mutations: say what the file gives for what is in force, or the other way round; leave out what the file says nothing of; keep
// the tag; ask on behalf of a running engine alone, or fail with the question.
func TestWhatTheFleetHasSetWinsOverANodesFile(t *testing.T) {
	t.Parallel()
	s := ownFile(t, t.TempDir(), "node: {id: node-a}\n")
	writeSettings(t, s.File.Path(), strings.Replace(string(s.File.Text()), "stream: {", "stream: {replicas: 1, ", 1))
	var err error
	if s.File, err = settingsfile.Read(s.File.Path()); err != nil {
		t.Fatal(err)
	}
	const fleet = `{"stream": {"replicas": 3, "event_retention_hours": 24}}`
	says := func(by settingsReader) NodeSettings {
		t.Helper()
		out, err := s.says(by)
		if err != nil {
			t.Fatal(err)
		}
		if stream, _ := out.Settings["stream"].(map[string]any); stream["replicas"] != int64(1) {
			t.Errorf("it says that the file gives %+v", out.Settings["stream"])
		}
		return out
	}
	set, err := config.ReadFleetSettings(json.RawMessage(fleet))
	if err != nil {
		t.Fatal(err)
	}
	copies := func(value int64, from config.SettingFrom) config.SettingInForce {
		return config.SettingInForce{Path: copiesPath, Value: value, From: from}
	}
	age := config.SettingInForce{Path: agePath, Value: int64(24), From: config.FromFleet}
	for _, runs := range []bool{true, false} {
		own, over := says(settingsReader{node: "node-a", runs: runs}), says(settingsReader{node: "node-a", runs: runs, fleet: set})
		if runsWith(t, own, copiesPath) != copies(1, config.FromFile) || runsWith(t, own, agePath).From == config.FromFleet {
			t.Errorf("running (%t), with nothing set for the fleet, it runs with %+v", runs, own.Effective)
		}
		if runsWith(t, over, copiesPath) != copies(3, config.FromFleet) || runsWith(t, over, agePath) != age {
			t.Errorf("running (%t), it runs with %+v", runs, over.Effective)
		}
		if own.Tag == over.Tag {
			t.Errorf("running (%t), its tag is the same before and after", runs)
		}
	}
	for name, tc := range map[string]struct {
		reached *fleetReached
		want    config.SettingInForce
	}{
		"nobody is reached": {nil, copies(1, config.FromFile)},
		"nobody answers": {&fleetReached{settings: func(context.Context) (coord.FleetSettings, error) {
			return coord.FleetSettings{}, errStoreDown
		}}, copies(1, config.FromFile)},
		"the fleet answers": {&fleetReached{settings: func(context.Context) (coord.FleetSettings, error) {
			return coord.FleetSettings{Settings: json.RawMessage(fleet)}, nil
		}}, copies(3, config.FromFleet)},
	} {
		n := &DownNode{id: "node-a", settings: s, fleet: tc.reached}
		out, err := n.Settings(t.Context())
		if got := runsWith(t, out, copiesPath); err != nil || got != tc.want {
			t.Errorf("down, where %s, it would run with %+v (%v), want %+v", name, got, err, tc.want)
		}
	}
}

// changesIt changes the file for node as the process of that node does before it goes down for it.
func changesIt(t *testing.T, s *SettingsFile, node, more string) {
	t.Helper()
	if err := s.File.Make(node, s.File.Text(), append(slices.Clone(s.File.Text()), more...), settingsfile.Asked{
		By: ada.Name, ByKind: ada.Kind, OperatorID: ada.OperatorID, At: time.Now().UTC(),
		Settings: []string{"node.max_concurrent"}}); err != nil {
		t.Fatal(err)
	}
}

// triesIt has an engine of node start with the file as it is.
func triesIt(t *testing.T, s *SettingsFile, node string) *settingsfile.File {
	t.Helper()
	file, _, err := s.File.Begin(node)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// WHY A FILE ISN'T CHANGED IS THE FIRST THING THAT SOMEBODY HAS TO PUT RIGHT, in words they can act on: that a
// tool writes it, before that the node couldn't; and what the node puts right by itself, before what only a
// restart does.
//
// Mutations: drop a case; say one after another that comes later; take what couldn't be told for a yes; change a
// file whose last change is being tried; take one that no engine was started with yet for an edit.
func TestWhatKeepsASettingsFileAsItIs(t *testing.T) {
	t.Parallel()
	shares := func(t *testing.T, s *SettingsFile, node string) {
		t.Helper()
		other, err := settingsfile.Read(s.File.Path())
		if err != nil {
			t.Fatal(err)
		}
		if err = other.Hold(t.Context(), node); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(other.Release)
	}
	edit := func(t *testing.T, s *SettingsFile) {
		t.Helper()
		writeSettings(t, s.File.Path(), string(s.File.Text())+"# Edited.\n")
	}
	for name, tc := range map[string]struct {
		more string
		does func(*testing.T, *SettingsFile)
		code SettingsRefusalCode
		why  string
	}{
		"its own": {"", func(t *testing.T, s *SettingsFile) { shares(t, s, "node-a") }, "", ""},
		"a tool's, and shared, and edited": {"node: {managed_by: ansible}\n",
			func(t *testing.T, s *SettingsFile) { shares(t, s, "node-b"); edit(t, s) },
			SettingsManaged, "ansible writes the file, and would write over a change made here"},
		"gone": {"node: {managed_by: ansible}\n",
			func(t *testing.T, s *SettingsFile) {
				if err := os.Remove(s.File.Path()); err != nil {
					t.Fatal(err)
				}
			}, SettingsUnreadable, "the file can't be read as it is now: open "},
		"no YAML": {"", func(t *testing.T, s *SettingsFile) { writeSettings(t, s.File.Path(), "node: [") },
			SettingsUnreadable, "the file can't be read as it is now: "},
		"shared, and edited": {"", func(t *testing.T, s *SettingsFile) { shares(t, s, "node-b"); edit(t, s) },
			SettingsShared, `"node-b" reads the same file, and would go by what is changed here as well`},
		"shared by two": {"", func(t *testing.T, s *SettingsFile) { shares(t, s, "node-c"); shares(t, s, "node-b") },
			SettingsShared, `"node-b" and "node-c" read the same file, and would go by what is changed here as well`},
		"edited":  {"", edit, SettingsEdited, "the file was edited since the node started, so what it says now was never tried"},
		"changed": {"", func(t *testing.T, s *SettingsFile) { changesIt(t, s, "node-a", "# Changed.\n") }, "", ""},
		"changed, and tried": {"", func(t *testing.T, s *SettingsFile) {
			changesIt(t, s, "node-a", "# Changed.\n")
			triesIt(t, s, "node-a")
		}, SettingsChanging, "the file was changed, and the node hasn't got to work with that yet"},
		"changed, tried, and to be kept": {"", func(t *testing.T, s *SettingsFile) {
			changesIt(t, s, "node-a", "# Changed.\n")
			s.File = triesIt(t, s, "node-a")
			s.File.AwaitsKeeping(time.Now().Add(time.Minute))
		}, SettingsChanging, "the node is at work with its last change, and goes back to what it had unless somebody has it keep that"},
		"changed, tried, and shared": {"", func(t *testing.T, s *SettingsFile) {
			changesIt(t, s, "node-a", "# Changed.\n")
			triesIt(t, s, "node-a")
			shares(t, s, "node-b")
		}, SettingsShared, `"node-b" reads the same file`},
		"changed, and edited since": {"", func(t *testing.T, s *SettingsFile) {
			changesIt(t, s, "node-a", "# Changed.\n")
			edit(t, s)
		}, SettingsEdited, "the file was edited since the node started"},
		"changed for who knows whom": {"", func(t *testing.T, s *SettingsFile) {
			writeSettings(t, filepath.Join(filepath.Dir(s.File.Path()), ".crewlet.yaml@node-a.change"), "{")
			edit(t, s)
		}, SettingsUndecided, "whether the file can be changed couldn't be told: settingsfile: read what was changed in "},
		"shared by who can't be told": {"", func(t *testing.T, s *SettingsFile) {
			lock := filepath.Join(filepath.Dir(s.File.Path()), ".crewlet.yaml@node-b.lock")
			if err := os.Symlink(filepath.Base(lock), lock); err != nil {
				t.Fatal(err)
			}
		}, SettingsUndecided, "whether the file can be changed couldn't be told: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ownFile(t, t.TempDir(), tc.more)
			tc.does(t, s)
			says, err := s.says(settingsReader{node: "node-a", runs: true})
			if err != nil {
				t.Fatal(err)
			}
			if tc.code == "" {
				if says.Refusal != nil {
					t.Errorf("isn't changed: %v", says.Refusal)
				}
				return
			}
			if r := says.Refusal; r == nil || r.Code != tc.code || !strings.HasPrefix(r.Why(), tc.why) ||
				!strings.Contains(r.Error(), r.Why()) {
				t.Errorf("isn't changed for %+v, want %s: %s", r, tc.code, tc.why)
			}
		})
	}
	// Root writes to any folder, and there is no other way to have one that this process can't write to.
	dir := t.TempDir()
	s := ownFile(t, dir, "")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	_, tried := os.CreateTemp(dir, "")
	says, err := s.says(settingsReader{node: "node-a", runs: true})
	if err != nil {
		t.Fatal(err)
	}
	if fixed := says.Refusal != nil && says.Refusal.Code == SettingsUnwritable; fixed != errors.Is(tried, fs.ErrPermission) ||
		fixed && !strings.Contains(says.Refusal.Why(), "may not write to its folder, "+dir) {
		t.Errorf("in a folder it can't write to (%v), it isn't changed for %+v", tried, says.Refusal)
	}
}

// asJSON is v as whoever is sent it reads it.
func asJSON(t *testing.T, v any) (out any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A NODE SAYS WHAT BECAME OF THE LAST CHANGE OF ITS FILE, whether its engine runs or what stands in for it, and of a
// change that is settled no less: that is where somebody finds why it was taken back.
//
// Mutations: say it only while it keeps the file from being changed; say one that another node of the machine had made.
func TestANodeSaysWhatBecameOfItsLastChange(t *testing.T) {
	t.Parallel()
	s := ownFile(t, t.TempDir(), "")
	says := func(runs bool) *settingsfile.Change {
		t.Helper()
		says, err := s.says(settingsReader{node: "node-a", runs: runs})
		if err != nil {
			t.Fatal(err)
		}
		return says.Change
	}
	if is := says(true); is != nil {
		t.Errorf("of a file that it never changed it says %+v", is)
	}
	changesIt(t, s, "node-b", "")
	if is := says(true); is != nil {
		t.Errorf("of a change for another node it says %+v", is)
	}
	changesIt(t, s, "node-a", "# Changed.\n")
	engine := triesIt(t, s, "node-a")
	if err := engine.Failed("node-a", "port 8000 is taken"); err != nil {
		t.Fatal(err)
	}
	s.File = triesIt(t, s, "node-a")
	for _, runs := range []bool{true, false} {
		if is := says(runs); is == nil || is.State != settingsfile.ChangePutBack || is.Why != "port 8000 is taken" ||
			is.By != ada.Name {
			t.Errorf("running (%t), it says of a change that was taken back %+v", runs, is)
		}
	}
}

// WHOEVER IS ASKED ANSWERS WITH WHAT THE NODE ITSELF SAYS, its engine or, where that is down, what stands in for
// it; and nothing is done by asking.
//
// Mutations: answer with the asked node's own file; leave a node that is down without an answer; take the question
// for an order.
func TestANodesSettingsAreReadFromAnyOther(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]bool{"its engine": false, "what stands in for it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ownFile(t, t.TempDir(), "node: {managed_by: ansible, labels: {zone: eu}, max_concurrent: 2}\n")
			changesIt(t, s, "node-a", "# Changed.\n")
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				b := f.started(t, "node-b", nil)
				b.settingsFile = ownFile(t, t.TempDir(), "")
				var own func() (NodeSettings, error)
				if down {
					n := into(f).stopped(t, "stand-in")
					n.settings = s
					n.Start(t.Context())
					synctest.Wait()
					own = func() (NodeSettings, error) { return n.Settings(t.Context()) }
				} else {
					a := f.started(t, "node-a", nil)
					a.settingsFile = s
					own = func() (NodeSettings, error) { return a.FleetNodes().Settings(t.Context(), "node-a") }
				}
				want, err := own()
				if err != nil {
					t.Fatal(err)
				}
				before, _ := f.says(t, "node-a")
				got, err := b.FleetNodes().Settings(t.Context(), "node-a")
				if err != nil {
					t.Fatal(err)
				}
				if got.Node != "node-a" || got.File != s.File.Path() || got.Refusal == nil || got.Change == nil ||
					len(got.Effective) == 0 || !reflect.DeepEqual(asJSON(t, got), asJSON(t, want)) {
					t.Errorf("node-b is told %+v, and node-a says %+v", got, want)
				}
				if after, _ := f.says(t, "node-a"); !reflect.DeepEqual(after, before) {
					t.Errorf("asking has the record say %+v, and it said %+v", after, before)
				}
			})
		})
	}
}

// A NODE THAT CAN'T TELL SAYS SO, and one that nothing answers for is said to be that.
//
// Mutation: answer with an empty file.
func TestNoSettingsAreMadeUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		for _, e := range []*Engine{a, b} {
			if says, err := e.FleetNodes().Settings(t.Context(), "node-a"); err == nil ||
				!strings.Contains(err.Error(), "started with no settings file") {
				t.Errorf("asked through %s, a node with no file says %+v (%v)", e.id, says, err)
			}
		}
		for _, node := range []string{"node-z", "no node.>"} {
			if _, err := b.FleetNodes().Settings(t.Context(), node); !errors.Is(err, ErrNodeNotRunning) {
				t.Errorf("%q, which is nobody's: %v", node, err)
			}
		}
	})
}
