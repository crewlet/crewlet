package executor

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY REGISTERED RUNNER DECLARES ITS MEMORY STORE: a row of [harnessMemory]
// of a valid state, saying what was measured or read and where. An on row
// names its root, its scopes and a format the log's writer keeps
// ([executorkeep.BuiltinFormats]), no other row any; an on row pins its
// switches or says why it has none (Unswitched), and an off row pins. Every
// row says whether its memory makes calls of its own (a counted one names its
// spend reader); every pin names its layer and what is above it; an on row
// names its stream's web marks, or why it has none (NoWebMarks).
//
// Mutations, each red: drop a row; empty a Why; name an unkept format; scope a
// memoryNone row; leave a background unsaid; give an on row neither pins nor
// Unswitched, or both, or an off row one; drop an on row's WebMarks unsaid.
func TestEveryRegisteredRunnerDeclaresItsMemoryStore(t *testing.T) {
	t.Parallel()
	formats := executorkeep.BuiltinFormats()
	seen := map[string]bool{}
	for _, h := range Registered() {
		name := h.Name()
		seen[name] = true
		row, ok := harnessMemory[name]
		switch {
		case !ok:
			t.Errorf("%s declares no memory store: measure where its release keeps its own memory and add "+
				"its row to harnessMemory, on, off with why, or none", name)
			continue
		case !row.State.Valid():
			t.Errorf("%s's memory store is of state %q, want one of on, off, none", name, row.State)
		case row.Why == "":
			t.Errorf("%s's memory store says nothing of what was measured or read", name)
		case !strings.Contains(row.Why, "measured") && !strings.Contains(row.Why, "read"):
			t.Errorf("%s's memory store says not what was measured or read: %q", name, row.Why)
		}
		on := row.State == memoryOn
		if on != (row.Root != nil) || on != (len(row.Scopes) > 0) || (!on && len(row.Formats) > 0) {
			t.Errorf("%s's %s row names root %v, %d scopes and %d formats: an on row names a root and its "+
				"scopes, no other row any", name, row.State, row.Root != nil, len(row.Scopes), len(row.Formats))
		}
		if on && row.Loader == "" {
			t.Errorf("%s's memory is on and its row says not what its loader reads", name)
		}
		marked, unmarked := len(row.WebMarks) > 0, row.NoWebMarks != ""
		if (on && marked == unmarked) || (!on && (marked || unmarked)) {
			t.Errorf("%s's %s row names %d web marks and says %q of having none: an on row names how its "+
				"stream shows its harness's web tools or says why it cannot, never both, no other row either",
				name, row.State, len(row.WebMarks), row.NoWebMarks)
		}
		switch {
		case on && (len(row.Pins) > 0) == (row.Unswitched != ""):
			t.Errorf("%s's on row pins %d switches and says %q of having none: an on row pins its switches "+
				"or says why it has none, never both", name, len(row.Pins), row.Unswitched)
		case !on && row.Unswitched != "":
			t.Errorf("%s's %s row says %q of having no switch: only an on row may", name, row.State, row.Unswitched)
		case row.State == memoryOff && len(row.Pins) == 0:
			t.Errorf("%s's memory is off and its row pins no switch that keeps it off", name)
		}
		switch {
		case !row.Background.Valid():
			t.Errorf("%s's row says background calls %q, want none, off or counted", name, row.Background)
		case row.Background == backgroundOff && len(row.Pins) == 0:
			t.Errorf("%s's background memory calls are off and its row pins no switch that turns them off", name)
		case (row.Background == backgroundCounted) != (row.CountedBy != ""):
			t.Errorf("%s's background memory calls are %s and its row names %q as their spend reader: counted "+
				"calls name theirs, no other row any", name, row.Background, row.CountedBy)
		}
		for _, p := range row.Pins {
			if p.Setting == "" || !p.Layer.Valid() || p.Above == "" {
				t.Errorf("%s pins %q at layer %q, saying %q of what is above it: a pin names its setting, its "+
					"layer and why no layer above flips it", name, p.Setting, p.Layer, p.Above)
			}
		}
		for file, format := range row.Formats {
			if _, kept := formats[format]; !kept {
				t.Errorf("%s's %s is kept in format %q, which executorkeep.BuiltinFormats does not register",
					name, file, format)
			}
		}
		for _, s := range row.Scopes {
			if !s.Kind.Valid() || (s.Dir != "" && !executorkeep.ValidHarnessPath(s.Dir)) {
				t.Errorf("%s's scope %q is of kind %q: a scope is a clean relative directory of a known kind",
					name, s.Dir, s.Kind)
			}
		}
	}
	for name := range harnessMemory {
		if !seen[name] {
			t.Errorf("harnessMemory has a row for %s, which no runner registers", name)
		}
	}
}

// NO MEMORY SCOPE IS A SESSION'S PATH, A PLAN, A SETTINGS FILE, A HOOK OR A
// LOGIN: the reverse of [TestNoPlanPathIsSettingsHooksLoginOrMemory]. A
// memory is the seat's, restored into every box its next turn runs in, so a
// scope may not hold what travels with one session (its record, its plans)
// or what the engine writes for a run or keeps apart (a run's settings,
// hooks and configs, the harness's own settings and held instructions, a
// profile's login). What a launch delivers into a scope at run time is kept
// out by its manifest (harnesscarry.go).
//
// Mutations, each red: carry Claude's whole projects/crewlet/, its tasks/,
// its settings.json or its CLAUDE.md.
func TestNoMemoryScopeIsASessionPathPlanSettingsOrLogin(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-0000000000b1"
	paths := Paths{Home: "/home/crewlet"}
	var apart []string
	v := reflect.ValueOf(paths)
	for i := range v.NumMethod() {
		m, name := v.Method(i), v.Type().Method(i).Name
		if m.Type().NumIn() != 0 || m.Type().NumOut() != 1 || m.Type().Out(0).Kind() != reflect.String ||
			strings.HasSuffix(name, "Dir") {
			continue
		}
		for _, word := range []string{"Settings", "Hook", "Config", "Credential", "Held", "Instructions"} {
			if strings.Contains(name, word) {
				apart = append(apart, m.Call(nil)[0].String())
				break
			}
		}
	}
	for _, name := range harnessprofile.ExecutorRunners() {
		prof, ok := harnessprofile.Builtin(name)
		if !ok {
			t.Fatalf("no built-in profile %s", name)
		}
		for _, rel := range append(prof.CredentialPaths, prof.HostCredentialPaths...) {
			apart = append(apart, path.Join(paths.Home, rel))
		}
	}
	for _, row := range sessionPlans {
		if row.Kind != PlanFiles {
			continue
		}
		for _, p := range row.Paths {
			apart = append(apart, path.Join(row.Root(paths), strings.ReplaceAll(p.Pattern, sessionToken, session)))
		}
	}
	claude := paths.ClaudeConfigDir()
	apart = append(apart, claude+"/projects/"+claudeProjectDir+"/"+session+".jsonl",
		claude+"/projects/"+claudeProjectDir+"/"+session, claude+"/tasks/"+session, claude+"/settings.json",
		claude+"/settings.local.json", claude+"/hooks", claude+"/plugins", claude+"/CLAUDE.md",
		claude+"/.credentials.json", paths.Home+"/.claude.json")
	if len(apart) < 20 {
		t.Fatalf("found %d paths to keep apart; the sweep reads nothing", len(apart))
	}
	scopes := memoryScopePaths(paths)
	if len(scopes) == 0 {
		t.Fatal("no runner carries a memory scope; the sweep reads nothing")
	}
	for _, scope := range scopes {
		for _, k := range apart {
			if pathsOverlap(scope, k) {
				t.Errorf("memory scope %s lies in or around %s, which travels with a session or is the "+
					"engine's", scope, k)
			}
		}
	}
}

// memoryScopePaths is every carried scope of every memoryOn row, as a path in
// a box at paths.
func memoryScopePaths(paths Paths) []string {
	var out []string
	for _, row := range harnessMemory {
		if row.State != memoryOn {
			continue
		}
		for _, s := range row.Scopes {
			out = append(out, path.Join(row.Root(paths), s.Dir))
		}
	}
	return out
}

// EVERY MEMORY PIN IS WHERE ITS LAYER SAYS: each switch a row of
// [harnessMemory] pins is in what its runner's launch writes at that layer,
// at the row's value: Claude Code's pinned `--settings` copy, Qwen Code's
// system-tier settings, Codex's `-c` command line and Hermes's managed overlay. A row's word for its
// layer is thus the launch's, not a claim beside it.
//
// Mutations, each red: drop `features.memories=false` from codexPosture;
// leave autoDreamEnabled out of Claude Code's pinned copy; pin a row's switch
// at a layer its launch does not write.
func TestEveryMemoryPinIsWhereItsLayerSays(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/crewlet"}
	req := sandbox.RunRequest{Brief: "x", Model: "m"}
	written := map[string]map[memoryLayer]map[string]string{
		ClaudeCodeName: {layerSettingsFile: flatSettings(t,
			newClaudePinnedSettings(claudeSettingsPin(sandbox.ExecutorWindow{Tokens: 200_000})))},
		QwenCodeName: {layerSettingsFile: flatSettings(t, qwenSettings(req, paths, false, true))},
		CodexName:    {layerCLIFlag: codexOverrides(codexPosture(req))},
		HermesName:   {layerManaged: flatSettings(t, hermesOverlayOf(t))},
	}
	pins := 0
	for name, row := range harnessMemory {
		for _, p := range row.Pins {
			pins++
			at, read := written[name][p.Layer]
			if !read {
				t.Errorf("%s pins %s at %s, a layer this case reads nothing of its launch at: read it here",
					name, p.Setting, p.Layer)
				continue
			}
			if got, set := at[p.Setting]; !set || got != p.Value {
				t.Errorf("%s pins %s=%q at %s, and its launch writes %q there (set: %v)", name, p.Setting,
					p.Value, p.Layer, got, set)
			}
		}
	}
	if pins == 0 {
		t.Fatal("no row pins a switch; the sweep reads nothing")
	}
}

// flatSettings is v as JSON, each leaf by its dotted key and its value as
// text: a string as itself, anything else as JSON writes it.
func flatSettings(t *testing.T, v any) map[string]string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				walk(strings.TrimPrefix(prefix+"."+k, "."), child)
			}
		case string:
			out[prefix] = v
		default:
			out[prefix] = fmt.Sprint(v)
		}
	}
	walk("", tree)
	return out
}

// codexOverrides is each `-c` key of a Codex command line and its value,
// unquoted.
func codexOverrides(argv []string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] != "-c" {
			continue
		}
		k, v, _ := strings.Cut(strings.Trim(argv[i+1], "'"), "=")
		out[k] = strings.Trim(v, `"`)
	}
	return out
}

// hermesOverlayOf is a Hermes run's overlay with no server, as JSON.
func hermesOverlayOf(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := hermesOverlay(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A BOX'S OWN HERMES CONFIGURATION DOES NOT MOVE WHAT A LAUNCH PINS: a home
// config.yaml and a box's managed scope each setting every key the Hermes row
// pins the other way (a review every ten turns, the review fork and the
// curator on) leave each at the row's value in the run's managed scope, which
// Hermes merges over the home's per leaf (harnessMemory's Hermes row).
//
// Mutation: drop a pin from the overlay, or merge the box's managed scope over
// the run's keys, and this goes red.
func TestABoxsHermesConfigDoesNotMoveWhatALaunchPins(t *testing.T) {
	t.Parallel()
	other := map[string]any{"0": 10, "false": true}
	asks := map[string]any{}
	pins := harnessMemory[HermesName].Pins
	for _, p := range pins {
		keys := strings.Split(p.Setting, ".")
		at := asks
		for _, k := range keys[:len(keys)-1] {
			next, ok := at[k].(map[string]any)
			if !ok {
				next = map[string]any{}
				at[k] = next
			}
			at = next
		}
		v, ok := other[p.Value]
		if !ok {
			t.Fatalf("Hermes pins %s=%s, which this case has no other value for: add one", p.Setting, p.Value)
		}
		at[keys[len(keys)-1]] = v
	}
	raw, err := json.Marshal(asks)
	if err != nil {
		t.Fatal(err)
	}
	overlay, _, _ := hermesInstalled(t, nil, map[string][]byte{"config.yaml": raw}, raw, false)
	got := flatSettings(t, json.RawMessage(overlay))
	if len(pins) < 4 {
		t.Fatalf("the Hermes row pins %d keys; the sweep reads too little", len(pins))
	}
	for _, p := range pins {
		if got[p.Setting] != p.Value {
			t.Errorf("beside a box setting %s the other way the run's scope says %q, want %q", p.Setting,
				got[p.Setting], p.Value)
		}
	}
}

// NOTHING AGY LOADS AGENTS OR PLUGINS FROM IS EVER CARRIED: its home's agents
// and plugins directories, a plugin's own agents, and an .agents, .agent,
// _agents or _agent directory at any depth of the home are never carried,
// with everything under them, since carrying one would put code or
// configuration into what the next turn loads; a path that only shares a
// name's letters is not one.
//
// Mutation: match a glob against the whole path alone, drop the `**/` reading,
// or a place from the row, and a case goes red.
func TestNothingAgyLoadsAgentsOrPluginsFromIsCarried(t *testing.T) {
	t.Parallel()
	row := harnessMemory[AntigravityCLIName]
	for _, p := range []string{".gemini/config/agents/reviewer.md", ".gemini/config/plugins/p/agents/a.md",
		".gemini/config/plugins/p/plugin.json", ".gemini/antigravity-cli/plugins/p/x", ".agents/rules/r.md",
		"workspace/repo/.agents/skills/s/SKILL.md", "workspace/repo/.agent/a.md", "work/_agents/a.md",
		"work/x/_agent", ".gemini/config/agents"} {
		if !row.neverCarried(p) {
			t.Errorf("%s would be carried; it is where agy loads agents or plugins from", p)
		}
	}
	for _, p := range []string{".gemini/config/rules/r.md", ".gemini/config/skills/s/SKILL.md",
		"workspace/repo/agents.md", "work/my.agents/x", ".gemini/config/agentsx/a.md"} {
		if row.neverCarried(p) {
			t.Errorf("%s is held never carried, though agy loads no agent or plugin from it", p)
		}
	}
}

// A `**` INSIDE A NEVER GLOB MATCHES ANY RUN OF NAMES, as a leading one does:
// `.hermes/**/.*` keeps a skill's .git and Hermes's .hub/lock.json out at any
// depth under .hermes, never the SKILL.md beside them nor .hermes itself; a
// glob still names a path and everything under it, and Claude Code's row,
// which names none, carries all its scope holds.
//
// Mutation: let `**` match one name alone, or none never, and a case goes red.
func TestANeverGlobsDoubleStarMatchesAnyRunOfNames(t *testing.T) {
	t.Parallel()
	row := memoryStore{Never: []string{".hermes/**/.*", "**/*.lock", ".hermes/skills/cache"}}
	for rel, never := range map[string]bool{
		".hermes/skills/deploy/SKILL.md":      false,
		".hermes/skills/deploy/.git/HEAD":     true,
		".hermes/skills/.hub/lock.json":       true,
		".hermes/skills/.bundled_manifest":    true,
		".hermes/.env":                        true,
		".hermes/skills/a/b/c/.cache/x":       true,
		".hermes/skills/deploy/state.lock":    true,
		".local/share/muse/memory/.muse.lock": true,
		".hermes/skills/cache/x/y.md":         true,
		".hermes/skills/cached/SKILL.md":      false,
		".hermes/skills/deploy/notes.lock.md": false,
		".other/.hidden":                      false,
	} {
		if got := row.neverCarried(rel); got != never {
			t.Errorf("%s is never carried: %v, want %v", rel, got, never)
		}
	}
	if claude := harnessMemory[ClaudeCodeName]; len(claude.Never) != 0 {
		t.Errorf("Claude Code's row names Never %v; its scope is carried whole", claude.Never)
	}
}
