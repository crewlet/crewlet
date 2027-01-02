package executor

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
)

// EVERY REGISTERED RUNNER DECLARES ITS MEMORY STORE ([harnessMemory]): what was measured
// or read; an on row's root, scopes, web marks and a kept format
// ([executorkeep.BuiltinFormats]), no other row any; an on row's pins or why none
// (Unswitched), an off row's pins; a vendor's memory beside files every home keeps; its
// memory's own calls; each pin's layer and what is above it; a carried path a Never glob
// names; a file scope never keyed, placed, shared or the root ([memoryScope.File]).
// Mutations, each red: drop a row; empty a Why or an on row's Name; name an unkept format;
// scope a none row; leave a background unsaid; give an on row neither pins nor Unswitched,
// or both, or an off row one; drop WebMarks or Told; name a vendor's memory where no file is
// kept, in some home or in any, or leave out its Kept; carry a path no glob names; share a
// file scope.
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
		if on != (row.Name != "") {
			t.Errorf("%s's %s row is named %q: an on row names its harness for the seat's prompt, no other row",
				name, row.State, row.Name)
		}
		if on && row.Loader == "" {
			t.Errorf("%s's memory is on and its row says not what its loader reads", name)
		}
		if !on && row.Told != "" {
			t.Errorf("%s's %s row tells the seat %q: only an on row tells of what the box keeps", name, row.State, row.Told)
		}
		if v := row.Vendor; v != nil && (len(v.Pins) == 0 || v.Loader == "" || v.Told == "" || len(v.Tools) == 0 ||
			v.Kept == "" || !strings.Contains(v.Why, "measured")) {
			t.Errorf("%s's vendor keeps a memory of which its row leaves something out: the switch that turns it on, what is "+
				"read of it into a run, what the seat and who reads its memory are told of where it is, the tools that are "+
				"the one way to it, and what was measured: %+v", name, *v)
		}
		if row.Vendor != nil && (!on || row.HomeOff != nil) {
			t.Errorf("%s's vendor keeps a memory, and its %s row keeps no file in every home: the seat's prompt tells of such a "+
				"memory beside what the box keeps (prompts.SeatMemory)", name, row.State)
		}
		if on != (len(row.WebMarks) > 0) {
			t.Errorf("%s's %s row names %d web marks: an on row names how its stream shows its harness's web "+
				"tools, no other row any", name, row.State, len(row.WebMarks))
		}
		switch {
		case on && (len(row.Pins) > 0) == (row.Unswitched != ""):
			t.Errorf("%s's on row pins %d switches and says %q of having none: an on row pins its switches or says "+
				"why it has none, never both", name, len(row.Pins), row.Unswitched)
		case !on && row.Unswitched != "":
			t.Errorf("%s's %s row says %q of having no switch: only an on row may", name, row.State, row.Unswitched)
		case row.State == memoryOff && len(row.Pins) == 0:
			t.Errorf("%s's memory is off and its row pins no switch that keeps it off", name)
		}
		switch {
		case !row.Background.Valid():
			t.Errorf("%s's row says background calls %q, want none, off, counted or uncounted", name, row.Background)
		case row.Background == backgroundOff && len(row.Pins) == 0:
			t.Errorf("%s's background memory calls are off and its row pins no switch that turns them off", name)
		}
		pins := row.Pins
		if row.Vendor != nil {
			pins = slices.Concat(pins, row.Vendor.Pins)
		}
		for _, p := range pins {
			if p.Setting == "" || !p.Layer.Valid() || p.Above == "" {
				t.Errorf("%s pins %q at layer %q, saying %q of what is above it: a pin names its setting, its "+
					"layer and why no layer above flips it", name, p.Setting, p.Layer, p.Above)
			}
		}
		for _, c := range row.Carried {
			if !slices.ContainsFunc(row.Never, func(n string) bool {
				return globMatch(strings.Split(n, "/"), strings.Split(c, "/"))
			}) {
				t.Errorf("%s carries %s, which no Never glob names: Carried excepts only what a glob names", name, c)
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
			if s.File && (s.Dir == "" || s.placed() || s.Refuses != nil || s.Dir == row.StatedScope || s.Dir == row.Announces) {
				t.Errorf("%s's file scope %q is keyed, placed, stated, announced or the root: each names a "+
					"directory, and a file scope is one file", name, s.Dir)
			}
			if s.Part != nil && (!s.File || !s.Shared || row.Formats[s.stored()] == "") {
				t.Errorf("%s's scope %q is a part of no shared file, or without a format: a part is what of one file is the "+
					"seat's, by its entries", name, s.Dir)
			}
			if _, parted := row.Layered[s.stored()]; s.File && s.Shared && s.Part == nil && !parted &&
				s.Kind != executorkeep.FileInstructions && !within(s.Dir, sandbox.WorkspaceSubdir) {
				t.Errorf("%s's scope %q is a file shared whole outside the workspace: what its harness keeps in one beside "+
					"the seat's is told apart by its entries or by a part, and only in instructions it keeps nothing", name, s.Dir)
			}
		}
	}
	for name := range harnessMemory {
		if !seen[name] {
			t.Errorf("harnessMemory has a row for %s, which no runner registers", name)
		}
	}
}

// NO MEMORY SCOPE HOLDS A SESSION'S PATH, A PLAN, A SETTINGS FILE, A RUN'S HOOK
// OR A LOGIN: the reverse of [TestNoPlanPathIsSettingsHooksLoginOrMemory]. A memory is
// the seat's, restored into every box its next turn runs in, so a scope may not hold what
// travels with one session (its record, its plans) or what the engine writes for a run or
// keeps apart (its hooks and configs, the instructions it holds, a profile's login). A
// launch's own is kept out by its manifest; a harness's instructions and hook scripts are in a
// folder around the others or a file by themselves, its settings are the seat's one at a
// time ([layeredFile]), and of its state, which holds an account, a part ([memoryScope.Part]).
//
// Mutations, each red: carry Claude's whole projects/crewlet/, its tasks/ or, as a memory, its
// CLAUDE.md; drop sessions, tasks or settings.local.json from the folder's own; keep its
// settings.json as a file, no row taking it apart; keep its state whole.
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
		claude+"/settings.local.json", claude+"/plugins", claude+"/.credentials.json", paths.Home+"/.claude.json")
	if len(apart) < 20 {
		t.Fatalf("found %d paths to keep apart; the sweep reads nothing", len(apart))
	}
	for _, k := range apart {
		if folder := folderHolding(paths, k); folder != "" {
			t.Errorf("%s would be kept as one of %s's files, and travels with a session or is the engine's", k, folder)
		}
	}
	apart = append(apart, claude+"/hooks")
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
	for name, row := range harnessMemory {
		for _, s := range row.Scopes {
			if s.Kind == executorkeep.FileMemory && pathsOverlap(path.Join(row.Root(paths), s.Dir), claude+"/CLAUDE.md") {
				t.Errorf("%s's memory %s holds Claude Code's instructions, which are no memory", name, s.Dir)
			}
		}
	}
}

// memoryScopePaths is every carried scope of every memoryOn row, as a path in
// a box at paths, but for a folder around others ([folderHolding]) and a part of
// a file, which is none of the rest of it.
func memoryScopePaths(paths Paths) []string {
	var out []string
	for _, row := range harnessMemory {
		if row.State != memoryOn {
			continue
		}
		for _, s := range row.Scopes {
			if !s.Around && s.Part == nil {
				out = append(out, path.Join(row.Root(paths), s.Dir))
			}
		}
	}
	return out
}

// folderHolding is the folder around others that would keep p, a path or a glob in a box at
// paths, as a file of the seat's; "" for none.
func folderHolding(paths Paths, p string) string {
	for _, row := range harnessMemory {
		if row.State != memoryOn {
			continue
		}
		rel, below := strings.CutPrefix(p, row.Root(paths)+"/")
		if _, apart := row.Layered[rel]; apart {
			continue
		}
		if s, in := row.scopeOf(paths, rel); below && in && s.Around {
			return s.stored()
		}
	}
	return ""
}

// EVERY MEMORY PIN IS WHERE ITS LAYER SAYS: each switch a row of
// [harnessMemory] pins is in what its runner's launch writes at that layer,
// at the row's value: Qwen Code's system-tier settings and its defaults file,
// Codex's `-c` command line, Copilot's and Grok's command lines, Grok's settings
// file and Hermes's managed overlay. A row's word for its layer is thus the
// launch's, not a claim beside it.
//
// Mutations, each red: drop `features.memories=false` from codexPosture,
// `--enable-memory` from copilotScript, `--memory-flush` from grokScript,
// memory_v2.enabled from grokConfig or enableManagedAutoMemory from
// qwenSettings; write Qwen Code's enableAutoSkill false; pin a switch at a layer
// its launch does not write.
func TestEveryMemoryPinIsWhereItsLayerSays(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/crewlet"}
	req := sandbox.RunRequest{Brief: "x", Model: "m"}
	written := map[string]map[memoryLayer]map[string]string{
		QwenCodeName: {layerSettingsFile: flatSettings(t, qwenSettings(req, paths, false, true)),
			layerDefaults: flatSettings(t, qwenDefaults())},
		CodexName:   {layerCLIFlag: codexOverrides(codexServerFlags(t, req, paths))},
		CopilotName: {layerCLIFlag: copilotFlags(t, copilotScript(req, Session{ID: "s"}, paths, "", sandbox.JobStopGrace))},
		HermesName:  {layerManaged: flatSettings(t, hermesOverlayOf(t))},
		GrokName: {layerCLIFlag: grokFlags(t, grokScript(req, Session{ID: "s"}, paths, sandbox.JobStopGrace)),
			layerSettingsFile: flatSettings(t, grokSettingsOf(t))},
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

// codexServerFlags is the flags a Codex run's script starts its server with
// where the launch has it pin the memory feature by its old name.
func codexServerFlags(t *testing.T, req sandbox.RunRequest, paths Paths) []string {
	t.Helper()
	for line := range strings.Lines(codexScript(req, Session{ID: "s"}, paths, codexRunTimes())) {
		if flags, ok := strings.CutPrefix(line, "set -- "); ok && strings.Contains(flags, `${mt:+-c "$mt"}`) {
			flags = strings.Replace(flags, `${mt:+-c "$mt"}`, "-c "+codexMemoryToolOff, 1)
			return strings.Fields(flags)
		}
	}
	t.Fatal("a Codex run's script starts no server")
	return nil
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

// grokFlags is each `--` flag of the grok command line in a Grok run's
// script, valued "": a pin at Grok's command line is a flag the launch passes.
func grokFlags(t *testing.T, script string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for line := range strings.Lines(script) {
		if !strings.Contains(line, "grok --output-format") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if strings.HasPrefix(f, "--") {
				out[f] = ""
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("a Grok run's script runs no grok command line")
	}
	return out
}

// backgroundReaderSaid is what is wrong with row's word for the readers of its
// background calls' spend, or "": counted calls name the reader that counts
// them and no marker; uncounted ones the reader that marks the figure cut, and
// the counter of those that are counted where some are; none and off name
// neither.
func backgroundReaderSaid(row memoryStore) string {
	var ok bool
	switch row.Background {
	case backgroundCounted:
		ok = row.CountedBy != "" && row.MarkedBy == ""
	case backgroundUncounted:
		ok = row.MarkedBy != ""
	default:
		ok = row.CountedBy == "" && row.MarkedBy == ""
	}
	if !ok {
		return fmt.Sprintf("its background calls are %s and it names %q as their counter and %q as their marker: "+
			"counted calls name their counter and no marker, uncounted ones their marker (and a counter where "+
			"some are counted), none and off neither", row.Background, row.CountedBy, row.MarkedBy)
	}
	return ""
}

// EVERY ROW NAMES THE READER THAT ANSWERS FOR ITS BACKGROUND CALLS' SPEND: a
// counted row the reader that counts them, an uncounted row the reader that
// marks the run's figure cut wherever they may have run, and a runner whose
// row is uncounted can mark it (types.SpendWhyMemoryUncounted among its spend
// gaps), so a call no stream counts is never charged unsaid. The rule is held
// on each answer, then on every row.
//
// Mutations, each red: let a counted row name a marker, an uncounted row no
// marker, or a none or off row either; drop Grok's MarkedBy; drop
// SpendWhyMemoryUncounted from an uncounted runner's gaps.
func TestEveryMemoryBackgroundNamesItsReader(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		row  memoryStore
		ok   bool
	}{
		{"counted, its counter named", memoryStore{Background: backgroundCounted, CountedBy: "c"}, true},
		{"counted, no counter", memoryStore{Background: backgroundCounted}, false},
		{"counted, a marker beside", memoryStore{Background: backgroundCounted, CountedBy: "c", MarkedBy: "m"}, false},
		{"uncounted, its marker named", memoryStore{Background: backgroundUncounted, MarkedBy: "m"}, true},
		{"uncounted, some counted", memoryStore{Background: backgroundUncounted, CountedBy: "c", MarkedBy: "m"}, true},
		{"uncounted, no marker", memoryStore{Background: backgroundUncounted, CountedBy: "c"}, false},
		{"none, a marker", memoryStore{Background: backgroundNone, MarkedBy: "m"}, false},
		{"off, a counter", memoryStore{Background: backgroundOff, CountedBy: "c"}, false},
		{"none", memoryStore{Background: backgroundNone}, true},
		{"off", memoryStore{Background: backgroundOff}, true},
	} {
		if said := backgroundReaderSaid(c.row); (said == "") != c.ok {
			t.Errorf("%s: the rule says %q, want it to hold: %v", c.name, said, c.ok)
		}
		if !c.row.Background.Valid() {
			t.Errorf("%s: %q is no answer Valid takes", c.name, c.row.Background)
		}
	}
	for name, row := range harnessMemory {
		if said := backgroundReaderSaid(row); said != "" {
			t.Errorf("%s's memory row: %s", name, said)
		}
		if row.Background == backgroundUncounted &&
			!slices.Contains(spendGapRows[name].Cases, types.SpendWhyMemoryUncounted) {
			t.Errorf("%s's background memory calls are uncounted, and its spend read never marks a run %q",
				name, types.SpendWhyMemoryUncounted)
		}
	}
}

// EVERY MEMORY THE LAUNCH KEEPS OFF SAYS WHY: a row whose store is off, whose
// background calls are off, or one of whose pins keeps a pass off names what it
// keeps off and why (Off), and no other row says it, so each switch ADR-0211's
// amendment has yet to turn on is stated where its row is read.
//
// Mutation, red: empty a row's Off, or set one on a row keeping nothing off.
func TestEveryMemoryTheLaunchKeepsOffSaysWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		row  memoryStore
		want bool
	}{
		{"off store, said", memoryStore{State: memoryOff, Off: "why"}, true},
		{"off store, unsaid", memoryStore{State: memoryOff}, false},
		{"off calls, unsaid", memoryStore{State: memoryOn, Background: backgroundOff}, false},
		{"a pass pinned false, unsaid", memoryStore{State: memoryOn, Background: backgroundCounted,
			Pins: []memoryPin{{Setting: "dream", Value: "false", Off: true}}}, false},
		{"a pass pinned off, said", memoryStore{State: memoryOn, Pins: []memoryPin{{Setting: "nudge", Value: "0",
			Off: true}}, Off: "why"}, true},
		{"a store pinned on with a 0, unsaid", memoryStore{State: memoryOn,
			Pins: []memoryPin{{Setting: "DISABLE", Value: "0"}}}, true},
		{"nothing off, said", memoryStore{State: memoryOn, Background: backgroundUncounted,
			Pins: []memoryPin{{Setting: "on", Value: "true"}}, Off: "why"}, false},
		{"nothing off, unsaid", memoryStore{State: memoryOn, Background: backgroundNone}, true},
	} {
		if got := offSaid(c.row); got != c.want {
			t.Errorf("%s: a row's Off read as said where due %v, want %v", c.name, got, c.want)
		}
	}
	for name, row := range harnessMemory {
		if !offSaid(row) {
			t.Errorf("%s keeps %q off by its row (State %s, Background %s), and its Off says %q: say what it "+
				"keeps off and why, exactly where something is", name, keptOff(row), row.State, row.Background, row.Off)
		}
	}
}

// keptOff is the pins of row that keep something off.
func keptOff(row memoryStore) []string {
	var off []string
	for _, p := range row.Pins {
		if p.Off {
			off = append(off, p.Setting)
		}
	}
	return off
}

// offSaid reports whether row's Off is set exactly where it keeps something
// off.
func offSaid(row memoryStore) bool {
	due := row.State == memoryOff || row.Background == backgroundOff || len(keptOff(row)) > 0
	return due == (row.Off != "")
}

// grokSettingsOf is a Grok run's settings file in a box whose own sets no
// memory key, decoded.
func grokSettingsOf(t *testing.T) map[string]any {
	t.Helper()
	own, err := grokConfig(nil, "n", "/rules", "", true)
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := grokMergeConfig(nil, own)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{}
	if _, err := toml.Decode(string(merged), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

// copilotFlags is each `--` flag of the copilot command line in a Copilot
// run's script, and of the line adding --enable-memory to it, valued "": a pin
// at Copilot's command line is a flag the launch passes.
func copilotFlags(t *testing.T, script string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for line := range strings.Lines(script) {
		if !strings.Contains(line, "copilot --output-format") && !strings.Contains(line, `set -- "$@" --enable-`) {
			continue
		}
		for _, f := range strings.Fields(line) {
			if strings.HasPrefix(f, "--") {
				out[f] = ""
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("a Copilot run's script runs no copilot command line")
	}
	return out
}

// hermesOverlayOf is a Hermes run's overlay with no server, as JSON.
func hermesOverlayOf(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := hermesOverlay(nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A BOX'S OWN HERMES MEMORY SETTINGS STAND, as a person's own config.yaml's
// would: the run's managed scope, the top layer, states none of Hermes's
// memory, review or curator switches, so a box's managed scope setting each
// away from Hermes's default leaves it there, and its home's config.yaml is
// left to decide what the managed scope does not state.
//
// Mutation: put back any pin of a memory, review or curator switch in the
// overlay, or merge the run's keys under the box's, and a case goes red.
func TestABoxsHermesMemorySettingsStand(t *testing.T) {
	t.Parallel()
	box := map[string]any{
		"memory":    map[string]any{"memory_enabled": false, "user_profile_enabled": false, "nudge_interval": 3},
		"skills":    map[string]any{"creation_nudge_interval": 4},
		"auxiliary": map[string]any{"background_review": map[string]any{"enabled": false}},
		"curator":   map[string]any{"enabled": false, "consolidate": true},
	}
	raw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	want := flatSettings(t, box)
	run := flatSettings(t, hermesOverlayOf(t))
	for k := range want {
		if v, ok := run[k]; ok {
			t.Errorf("the run's overlay pins %s=%s over a box's own setting", k, v)
		}
	}
	overlay, _, _ := hermesInstalled(t, nil, map[string][]byte{"config.yaml": raw}, raw, false, nil)
	got := flatSettings(t, json.RawMessage(overlay))
	for k, v := range want {
		if got[k] != v {
			t.Errorf("beside a box's managed %s=%s the run's scope says %q", k, v, got[k])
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

// A CHAIN'S MEMORY NOTE NAMES EACH CARRYING HARNESS ONCE, in chain order:
// whichever member a launch picks finds its own note, a chain naming one
// harness twice is told once, and a harness whose memory is not carried, or
// that needs no note, adds nothing a run of it could act on wrongly; a
// vendor's note is told apart ([memoryElsewhere]), never as a keeper's. WHAT
// HOLDS OF EVERY FOLDER KEPT IS SAID ONCE, after the notes that name one.
//
// Mutations, each red: end every folder's note with it; say it to a chain that
// keeps none, or of a folder of skills.
func TestAChainsMemoryNoteNamesEachCarryingHarnessOnceInOrder(t *testing.T) {
	t.Parallel()
	folder := func(kind executorkeep.FileKind) []memoryScope {
		return []memoryScope{{Dir: ".x", Kind: kind, Folder: &memoryFolder{}}}
	}
	rows := map[string]memoryStore{
		"folder":  {State: memoryOn, Told: "FOLDER keeps ~/.x.", Scopes: folder(executorkeep.FileConfig)},
		"another": {State: memoryOn, Told: "ANOTHER keeps ~/.x.", Scopes: folder(executorkeep.FileConfig)},
		"skills":  {State: memoryOn, Told: "SKILLS keeps some.", Scopes: folder(executorkeep.FileSkill)},
		"told":    {State: memoryOn, Told: "TOLD keeps it here."},
		"second":  {State: memoryOn, Told: "SECOND keeps it there."},
		"silent":  {State: memoryOn},
		"off":     {State: memoryOff, Told: "OFF would say this."},
		"vendor":  {State: memoryNone, Vendor: &vendorMemory{Told: "VENDOR keeps it elsewhere."}},
		"homed":   {State: memoryOn, Told: "HOMED keeps it.", HomeOff: func(m MemoryMember) bool { return m.Home == "/scratch" }},
	}
	for _, tc := range []struct {
		chain []string
		want  string
	}{
		{[]string{"told"}, "TOLD keeps it here."},
		{[]string{"silent"}, ""},
		{[]string{"told", "told"}, "TOLD keeps it here."},
		{[]string{"second", "silent", "told", "second"}, "SECOND keeps it there.\nTOLD keeps it here."},
		{[]string{"off", "unknown"}, ""},
		{[]string{"homed"}, "HOMED keeps it."},
		{[]string{"homed@/scratch"}, ""},
		{[]string{"vendor", "told"}, "TOLD keeps it here."},
		{[]string{"folder", "told", "another"}, "FOLDER keeps ~/.x.\nTOLD keeps it here.\nANOTHER keeps ~/.x.\n" + memoryFoldersTold},
		{[]string{"skills", "told"}, "SKILLS keeps some.\nTOLD keeps it here."},
	} {
		if got := memoryNotes(rows, membersOf(tc.chain)); got != tc.want {
			t.Errorf("chain %v: note %q, want %q", tc.chain, got, tc.want)
		}
	}
}

// membersOf is a chain's members, each `runner` or `runner@home`.
func membersOf(chain []string) []MemoryMember {
	members := make([]MemoryMember, len(chain))
	for i, m := range chain {
		runner, home, _ := strings.Cut(m, "@")
		members[i] = MemoryMember{Runner: runner, Home: home}
	}
	return members
}

// GROK BUILD KEEPS NO MEMORY FOR A CELL WHOSE BOX HOMES LIE IN A TEMPORARY
// DIRECTORY (measured: memory off under /tmp, /var/tmp and TMPDIR), so the
// seat's prompt names it no keeper there, and names it in a container's home
// or a direct cell's under the operator's home. Each side is also read
// resolved on the engine host: a link to a temporary directory is one.
//
// Mutation, red: drop Grok's HomeOff, match /tmpfoo, drop /var/tmp, pass over
// the runs' TMPDIR, or read either side as written alone.
func TestGrokKeepsNoMemoryInACellWhoseHomesAreTemporary(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		home, tmpdir string
		kept         bool
	}{
		{sandbox.DefaultHome, "", true},
		{"/home/op/.crewlet/sandboxes/boxes", "", true},
		{"/tmpfoo/boxes", "", true},
		{"", "", true},
		{"/tmp", "", false},
		{"/tmp/crewlet/boxes", "", false},
		{"/var/tmp/boxes", "", false},
		{"/home/op/boxes", "/home/op", false},
		{"/home/op/boxes", "/home/op/boxes/b/.tmp", true},
	} {
		keepers, _, _ := MemoryKeepers([]MemoryMember{{Runner: GrokName, Home: c.home, TempDir: c.tmpdir}})
		if got := slices.Contains(keepers, "Grok Build"); got != c.kept {
			t.Errorf("a cell whose homes lie at %q, TMPDIR %q: Grok Build named a keeper %v, want %v", c.home,
				c.tmpdir, got, c.kept)
		}
	}
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ home, tmpdir string }{
		{link + "/boxes", target},
		{target + "/boxes", link},
	} {
		if !grokTempCellIn(c.home, c.tmpdir, nil) {
			t.Errorf("homes at %s, TMPDIR %s: not read as temporary, the link resolved", c.home, c.tmpdir)
		}
	}
	if grokTempCellIn(target+"x/boxes", link, nil) {
		t.Errorf("homes beside a resolved TMPDIR read as under it")
	}
}

// A CHAIN'S KEEPERS ARE EACH CARRYING HARNESS ONCE, in chain order, by the
// name its model knows, and a member whose memory does not travel with the
// seat (off, none, its vendor's alone, or a runner with no row) makes the chain one a run
// can start without the seat's memory on.
func TestAChainsMemoryKeepersNameEachCarryingHarnessOnceAndSayWhereNone(t *testing.T) {
	t.Parallel()
	rows := map[string]memoryStore{
		"a":      {State: memoryOn, Name: "A Code"},
		"b":      {State: memoryOn, Name: "B Agent"},
		"off":    {State: memoryOff},
		"vendor": {State: memoryNone, Vendor: &vendorMemory{Told: "VENDOR keeps it elsewhere."}},
		"both":   {State: memoryOn, Name: "Both", Vendor: &vendorMemory{Told: "BOTH's vendor keeps more."}},
		"none":   {State: memoryNone},
		"homed":  {State: memoryOn, Name: "Homed", HomeOff: func(m MemoryMember) bool { return m.Home == "/scratch" }},
	}
	for _, tc := range []struct {
		chain          []string
		keepers        []string
		unkept, inCell bool
	}{
		{[]string{"a"}, []string{"A Code"}, false, false},
		{[]string{"a", "b", "a"}, []string{"A Code", "B Agent"}, false, false},
		{[]string{"b", "off", "a"}, []string{"B Agent", "A Code"}, true, false},
		{[]string{"none"}, nil, true, false},
		{[]string{"a", "vendor"}, []string{"A Code"}, true, false},
		{[]string{"both", "a"}, []string{"Both", "A Code"}, false, false},
		{[]string{"unknown", "a"}, []string{"A Code"}, true, false},
		{[]string{"homed@/home/user", "a"}, []string{"Homed", "A Code"}, false, false},
		{[]string{"homed@/scratch", "a"}, []string{"A Code"}, true, false},
		{[]string{"homed@/scratch", "homed@/home/user"}, []string{"Homed"}, false, true},
		{[]string{"homed@/home/user", "off", "homed@/scratch"}, []string{"Homed"}, true, true},
	} {
		keepers, unkept, inCell := memoryKeepers(rows, membersOf(tc.chain))
		if !slices.Equal(keepers, tc.keepers) || unkept != tc.unkept || inCell != tc.inCell {
			t.Errorf("chain %v: keepers %q, unkept %v, in a cell %v; want %q, %v, %v", tc.chain, keepers, unkept,
				inCell, tc.keepers, tc.unkept, tc.inCell)
		}
	}
}

// A CHAIN'S ELSEWHERE NOTE NAMES EACH HARNESS WHOSE VENDOR KEEPS A MEMORY,
// once and in chain order, whatever else the chain holds and whatever the box
// keeps of it: a run on it writes to its vendor's store, so the seat is told
// where that is and who can see and delete it; a keeper's own note never rides here.
//
// Mutation, each red: read what the box keeps into it; drop the once-each guard.
func TestAChainsElsewhereNoteNamesEachVendorHarnessOnceInOrder(t *testing.T) {
	t.Parallel()
	rows := map[string]memoryStore{
		"v1":   {State: memoryNone, Vendor: &vendorMemory{Told: "V1 keeps it at its vendor."}},
		"v2":   {State: memoryOn, Told: "V2 keeps files here.", Vendor: &vendorMemory{Told: "V2 keeps it at its vendor."}},
		"told": {State: memoryOn, Told: "TOLD keeps it here."},
		"none": {State: memoryNone},
	}
	for _, tc := range []struct {
		chain []string
		want  string
	}{
		{[]string{"v1"}, "V1 keeps it at its vendor."},
		{[]string{"told", "none"}, ""},
		{[]string{"v2", "told", "v1", "v2"}, "V2 keeps it at its vendor.\nV1 keeps it at its vendor."},
	} {
		if got := memoryElsewhere(rows, tc.chain); got != tc.want {
			t.Errorf("chain %v: elsewhere %q, want %q", tc.chain, got, tc.want)
		}
	}
}

// COPILOT'S MEMORY IS GITHUB'S, AND ITS NOTE LETS THE SEAT JUDGE EXPOSURE: a
// run started above its checkouts is offered store_memory's "user" scope only,
// one inside a github.com checkout "repository" too (measured, measured.txt),
// and the prompt is written before the box exists, so the note says both and
// where each is kept, that a preference is the sign-in's account, which other
// seats share, who recalls and reads it, and that others wrote its recall too,
// each said of what Copilot saves for a run of any member.
//
// Mutation, each red: drop what Copilot saves, either scope or where
// "repository" is offered, the shared account, an audience or the recall's
// writers; say "repository" is never offered, or "this run"; carry what GitHub keeps.
func TestCopilotsMemoryIsGitHubsAndItsNoteLetsTheSeatJudgeExposure(t *testing.T) {
	t.Parallel()
	row := harnessMemory[CopilotName]
	if row.Vendor == nil {
		t.Fatal("Copilot's row names no memory of its vendor's: GitHub keeps one")
	}
	told := row.Vendor.Told
	for _, c := range []struct{ want, why string }{
		{"What GitHub Copilot CLI saves to its memory", "that it says what becomes of what Copilot saves"},
		{"outside the company", "that the memory leaves the company"},
		{`A "user" preference`, "the one scope a run is offered, by its name in the tool"},
		{`A "repository" one, offered only to a run started inside a checkout of a github.com repository or one mirrored there`, "where the other scope is offered"},
		{"kept for everyone who can read that GitHub repository", "who a repository fact reaches"},
		{"GitHub account a Copilot run signs in as", "whose a preference is"},
		{"shared with other seats", "that seats signed in as one account share it"},
		{"every seat and person on that account recalls it", "who recalls a preference"},
		{"its organization's admins can read it", "who else reads a preference"},
		{"<memories>", "what the recall is called in the prompt"},
		{"not only this seat", "that others wrote what it recalls"},
	} {
		if !strings.Contains(told, c.want) {
			t.Errorf("Copilot's memory note lacks %q (%s): %q", c.want, c.why, told)
		}
	}
	for _, never := range []string{"never offered", "collaborators", "write access"} {
		if strings.Contains(told, never) {
			t.Errorf("Copilot's memory note says %q, which neither measured case bears out: %q", never, told)
		}
	}
	if strings.Contains(told, "this run") {
		t.Errorf("Copilot's memory note says \"this run\", which a run of any member of the chain reads as "+
			"itself: %q", told)
	}
	if got := MemoryElsewhere([]string{ClaudeCodeName, CopilotName}); got != told {
		t.Errorf("a chain holding Copilot is told %q of memory kept elsewhere, want Copilot's note", got)
	}
}

// A COPILOT ENTRY ON A PROVIDER OF ITS OWN IS OFFERED NO MEMORY, so its seat is
// told none: a run with COPILOT_PROVIDER_BASE_URL had no memory tool, signed in
// to GitHub or not, nor had one naming no model beside COPILOT_PROVIDERS_CONFIG,
// while a model named there, by --model or COPILOT_MODEL, a providers file's
// `<provider>/<id>` too, was offered it (measured on 1.0.129, measured.txt); a
// GitHub-signed entry keeps the note.
//
// Mutation, each red: drop OffWhen or OffModel; refuse on the providers file's
// variable beside a model; leave COPILOT_MODEL unread; offer one where no vendor
// keeps any.
func TestACopilotEntryOnItsOwnProviderIsToldOfNoMemory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runner, model string
		env           map[string]string
		want          bool
	}{
		{CopilotName, "gpt-5.2", map[string]string{"COPILOT_GITHUB_TOKEN": "x"}, true},
		{CopilotName, "gpt-5.2", nil, true},
		{CopilotName, "gpt-5.2", map[string]string{"COPILOT_PROVIDER_BASE_URL": "http://127.0.0.1:1/v1", "GH_TOKEN": "x"}, false},
		{CopilotName, "claude-sonnet-4.5", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json", "GH_TOKEN": "x"}, true},
		{CopilotName, "standin/gpt-4.1", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json", "GH_TOKEN": "x"}, true},
		{CopilotName, "standin/gpt-4.1", map[string]string{"GH_TOKEN": "x"}, true},
		{CopilotName, "", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json", "COPILOT_MODEL": "standin/gpt-4.1"}, true},
		{CopilotName, "claude-sonnet-4.5", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json",
			"COPILOT_MODEL": "standin/gpt-4.1"}, true},
		{CopilotName, "", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json", "COPILOT_MODEL": "claude-sonnet-4.5"}, true},
		{CopilotName, "", map[string]string{"COPILOT_PROVIDERS_CONFIG": "/p.json"}, false},
		{CopilotName, "", map[string]string{"GH_TOKEN": "x"}, true},
		{ClaudeCodeName, "opus", nil, false},
		{"no such runner", "m", nil, false},
	} {
		if got := OffersVendorMemory(tc.runner, tc.env, tc.model); got != tc.want {
			t.Errorf("%s on %v with model %q: offered vendor memory %v, want %v", tc.runner, tc.env, tc.model,
				got, tc.want)
		}
	}
}

// EVERY MEMORY TOOL A ROW NAMES WAS MEASURED OR READ, as its Why says, the
// vendor's memory's by the vendor's: the seat's prompt may never name one
// (TestTheSeatsMemorySectionNamesNoToolALaunchDecides), and a tool no
// measurement found would sweep for a name no harness offers.
//
// Mutation, red: declare a tool its Why does not name.
func TestEveryMemoryToolARowNamesIsMeasuredOrRead(t *testing.T) {
	t.Parallel()
	held := func(name, why string, tools []string) {
		for _, tool := range tools {
			if !strings.Contains(why, tool) {
				t.Errorf("%s's row declares %s a memory tool, which its Why does not say was measured or read",
					name, tool)
			}
		}
	}
	for name, row := range harnessMemory {
		held(name, row.Why, row.Tools)
		if v := row.Vendor; v != nil {
			held(name, v.Why, v.Tools)
		}
	}
}

// NOTHING THE SEAT'S PROMPT SAYS OF ITS CHAIN NAMES A TOOL A LAUNCH DECIDES
// (ADR-0214): the prompt is written before a launch picks the chain's member,
// so a run of every member reads each note and the "## Your memory" section
// around them. Each runner's note, and the section for every runner alone,
// every pair and the whole roster, a Grok member in a temporary cell beside
// each, name no tool a runner declares (its memory's, its plans', those its
// launch turns on or off) and none the engine offers a model
// (toolnametest.Names).
//
// Mutation, red: put back "Where GitHub Copilot CLI offers you store_memory".
func TestTheSeatsMemorySectionNamesNoToolALaunchDecides(t *testing.T) {
	t.Parallel()
	declared := slices.Concat(toolnametest.Names(t), agyBuiltins, agyRefused(true), claudeAskingTools,
		claudeWorkflowTools, copilotWorkflowTools, grokDenied, kimiAskingTools, kimiGoalTools, kimiWebTools,
		kimiWorkflowTools, qwenDenied)
	for _, row := range harnessMemory {
		declared = append(declared, row.Tools...)
		if row.Vendor != nil {
			declared = append(declared, row.Vendor.Tools...)
		}
	}
	for _, row := range sessionPlans {
		declared = append(declared, row.Tools...)
	}
	slices.Sort(declared)
	declared = slices.Compact(declared)
	for _, premise := range []string{"store_memory", "add_memory", "TodoWrite", "CreateGoal", toolname.SubmitWork} {
		if !slices.Contains(declared, premise) {
			t.Fatalf("the premise: the tools swept lack %s, which a runner or the engine declares", premise)
		}
	}
	namers := make([]func(string) bool, len(declared))
	for i, tool := range declared {
		namers[i] = namesTool(tool)
	}
	named := func(text string) []string {
		var out []string
		for i, names := range namers {
			if names(text) {
				out = append(out, declared[i])
			}
		}
		return out
	}
	for runner, row := range harnessMemory {
		for _, told := range row.tells() {
			if tools := named(told); len(tools) > 0 {
				t.Errorf("%s's note names %v, which a run of another member of the chain is not offered: %q",
					runner, tools, told)
			}
		}
	}
	runners, temp := Names(), GrokName+"@/tmp/crewlet/boxes"
	chains := [][]string{runners, append(slices.Clone(runners), temp)}
	for _, a := range runners {
		chains = append(chains, []string{a}, []string{temp, a})
		for _, b := range runners {
			chains = append(chains, []string{a, b})
		}
	}
	sections := map[string][]string{}
	for _, chain := range chains {
		if section := memorySectionOf(t, membersOf(chain)); sections[section] == nil {
			sections[section] = chain
		}
	}
	for section, chain := range sections {
		if tools := named(section); len(tools) > 0 {
			t.Errorf("a chain of %v is told of its memory naming %v, which a run of another member is not "+
				"offered:\n%s", chain, tools, section)
		}
	}
}

// namesTool is whether a text names tool as a word of its own: a name with an
// underscore or a capital past its first letter (store_memory, CreateGoal)
// wherever it stands, a plain word ("memory", "Write") only where the text
// marks it as code, in backticks or called, as internal/toolname's walk reads
// one, so prose about memory or writing names no tool.
func namesTool(tool string) func(text string) bool {
	word := `(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(tool)
	if strings.Contains(tool, "_") || strings.ToLower(tool[1:]) != tool[1:] {
		whole := regexp.MustCompile(word + `($|[^A-Za-z0-9_])`)
		return func(text string) bool { return strings.Contains(text, tool) && whole.MatchString(text) }
	}
	called := regexp.MustCompile(word + `\(`)
	return func(text string) bool {
		return strings.Contains(text, tool) && (strings.Contains(text, "`"+tool+"`") || called.MatchString(text))
	}
}

// memorySectionOf is the "## Your memory" section the seat's executor prompt
// carries for a chain of members, as the engine builds it, a vendor member's
// run judged offered its memory.
func memorySectionOf(t *testing.T, members []MemoryMember) string {
	t.Helper()
	runners := make([]string, len(members))
	for i, m := range members {
		runners[i] = m.Runner
	}
	keepers, unkept, unkeptCell := memoryKeepers(harnessMemory, members)
	p := prompts.BuildExecutor(prompts.Seat{}, prompts.ExecutorInput{Memory: prompts.SeatMemory{Keepers: keepers,
		Unkept: unkept, UnkeptCell: unkeptCell, Note: memoryNotes(harnessMemory, members),
		Elsewhere: memoryElsewhere(harnessMemory, runners)}})
	at := 0
	for _, s := range p.Sections {
		if s.Key == prompts.KeyYourMemory {
			return p.Text[at : at+s.Bytes]
		}
		at += s.Bytes
	}
	t.Fatalf("the executor prompt renders no %q section", prompts.KeyYourMemory)
	return ""
}

// EVERY RUNNER'S NOTE SAYS ITS FACTS OF ITS HARNESS, NEVER OF "YOU": a run of
// every member of the chain reads each note under "## Your memory", whose own
// words say "you" to that run, so a note saying "you" tells a run of another
// harness what only its own does, as Antigravity CLI's "Anything you write
// elsewhere lasts only for this turn" told a Claude Code run, whose memory
// outlasts it.
//
// Mutation, red: say "you" or "your" in a note.
func TestEveryRunnersNoteSaysItsFactsOfItsHarnessNeverOfYou(t *testing.T) {
	t.Parallel()
	you := regexp.MustCompile(`(?i)\byou(r|rs|rself)?\b`)
	for runner, row := range harnessMemory {
		for _, told := range row.tells() {
			if word := you.FindString(told); word != "" {
				t.Errorf("%s's note says %q, which a run of every member of the chain reads as itself: say it of "+
					"the harness: %q", runner, word, told)
			}
		}
	}
}

// tells is each note row hands the seat's prompt: of what the box keeps, and of
// what the harness's vendor does.
func (row memoryStore) tells() []string {
	if row.Vendor == nil {
		return []string{row.Told}
	}
	return []string{row.Told, row.Vendor.Told}
}

// EVERY RUNNER'S NOTE, TOGETHER, FITS THE ROOM THE PROMPT'S BUDGET CHARGES
// ([prompts.MemoryNoteTokens]): a chain may name every harness with a note, a
// keeper's or a vendor's, and a longer note added later fails here rather than
// past the executor prompt's budget, which is measured with that room and no
// more. Antigravity CLI's: its two places, their frontmatter, the
// 20,000-token rules budget it measured (testdata/agy/1.5.30/memory) and what
// else its run writes; GitHub Copilot CLI's: the scopes it may be offered and
// where, whose account that is, who reads it and wrote its recall.
func TestEveryRunnersMemoryNoteFitsThePromptsRoomTogether(t *testing.T) {
	t.Parallel()
	all := memoryNotes(harnessMemory, membersOf(Names())) + "\n" + memoryElsewhere(harnessMemory, Names())
	if !prompts.MemoryNoteFits(all) {
		t.Errorf("the runners' memory notes together are ~%d code points, past the %d tokens the "+
			"executor prompt's budget charges for them (prompts.MemoryNoteTokens): shorten a note, "+
			"or raise the room with its reason", len([]rune(all)), prompts.MemoryNoteTokens)
	}
	t.Logf("the runners' memory notes together: ~%d tokens (room %d)", len([]rune(all))/4, prompts.MemoryNoteTokens)
}

// EVERY RUNNER THAT KEEPS MEMORY FITS THE ROOM THE PROMPT'S BUDGET CHARGES ITS
// NAME ([prompts.MemoryKeepersRunes]): a chain may name every keeper, so a
// runner turned on later fails here rather than past the executor prompt's
// budget, which is measured with the reference's keepers and no more. The
// roll is memoryKeepers' own, held to name every memoryOn row.
//
// Mutation, red: add a memoryOn row the reference does not name.
func TestEveryRunnerThatKeepsMemoryFitsThePromptsRoom(t *testing.T) {
	t.Parallel()
	keepers, _, _ := memoryKeepers(harnessMemory, membersOf(Names()))
	var on int
	for _, row := range harnessMemory {
		if row.State == memoryOn {
			on++
		}
	}
	if len(keepers) != on {
		t.Fatalf("the chain of every runner names %d keepers %q, but %d rows keep memory", len(keepers), keepers, on)
	}
	if !prompts.MemoryKeepersFit(keepers) {
		t.Errorf("the runners that keep memory, %q, are past the %d runes the executor prompt's budget "+
			"charges for their names (prompts.MemoryKeepersRunes): name the new keeper in the budget's "+
			"reference and re-measure it", keepers, prompts.MemoryKeepersRunes)
	}
}

// EVERY RUNNER KEEPS ITS SKILLS IN A FOLDER OF A NAME THAT SAYS SO, which is how the log, the page
// and a delete tell that folder from a skill ([executorkeep.IsSkillFile]): under another, a
// SKILL.md straight in it would be a skill whose delete takes that folder's loose files.
//
// Mutation, red: keep a runner's skills in a folder of another name.
func TestEveryRunnerKeepsItsSkillsInAFolderOfSkills(t *testing.T) {
	t.Parallel()
	seen := 0
	for name, row := range harnessMemory {
		for _, sc := range row.Scopes {
			if sc.Kind != executorkeep.FileSkill {
				continue
			}
			seen++
			if executorkeep.IsSkillFile(sc.Dir+"/"+executorkeep.SkillFile) ||
				!executorkeep.IsSkillFile(sc.Dir+"/deploy/"+executorkeep.SkillFile) {
				t.Errorf("%s keeps its skills in %q: a skill's directory cannot be told from it", name, sc.Dir)
			}
		}
	}
	if seen == 0 {
		t.Error("no runner's memory holds skills: the test reads nothing")
	}
}

// AGY CARRIES THE RULES AND SKILLS IT WRITES FOR ITSELF, AND NOTHING ELSE IT
// LOADS: a rule file and every file of a skill's directory under
// ~/.gemini/config are the seat's; a hook or server file, a discovery index
// (which may point anywhere), agy's own settings and session state, and the
// sign-in are never carried, wherever a scope holds them; and what agy loads
// from outside ~/.gemini/config lasts only its turn.
//
// Mutations, each red: drop any Never entry this lists; carry ~/.gemini
// whole; give the row a third scope, `agents`.
func TestAgyCarriesItsOwnRulesAndSkillsAndNothingElse(t *testing.T) {
	t.Parallel()
	row, on := memoryOf(AntigravityCLIName)
	if !on {
		t.Fatal("Antigravity CLI's memory is not carried")
	}
	paths := Paths{Home: "/home/crewlet"}
	for _, rel := range []string{"rules/build.md", "rules/.hidden.md", "skills/deploy/SKILL.md",
		"skills/deploy/scripts/go.sh", "skills/deploy/docs/notes.md"} {
		if _, ok := row.scopeOf(paths, rel); !ok {
			t.Errorf("%s is not carried; it is a rule or a skill agy writes for itself", rel)
		}
	}
	for _, rel := range []string{"skills/deploy/hooks.json", "skills/deploy/mcp_config.json", "rules/rules.json",
		"skills/skills.json", "skills/p/plugins.json", "skills/a/agents.json", "skills/a/.agents/agents/x.md",
		"config.json", "projects/default-cli-project.json", "hooks.json", "mcp_config.json", "agents/x.md",
		"plugins/p/plugin.json", "workflows/w.md", "../skills/s/SKILL.md", "../AGENTS.md", "../GEMINI.md"} {
		if _, ok := row.scopeOf(paths, rel); ok {
			t.Errorf("%s is carried; agy loads code or configuration from it, or it is not agy's own", rel)
		}
	}
	for _, home := range []string{".gemini/antigravity-cli/settings.json", ".gemini/antigravity-cli/conversations/c.pb",
		".gemini/antigravity-cli/brain/c/task.md", ".config/gcloud/application_default_credentials.json",
		".gemini/config/hooks.json", ".gemini/config/mcp_config.json", ".gemini/config/projects/p.json",
		".gemini/config/config.json", ".gemini/config/.migrated", ".gemini/config/rules/rules.json",
		".gemini/config/skills/s/hooks.json"} {
		if !row.neverCarried(home) {
			t.Errorf("~/%s is not held never carried", home)
		}
	}
}

// THE PLACES AGY'S NOTE NAMES ARE THE ONES ITS ROW CARRIES, AND A HOME HOLDING
// ONLY THEM LOADS THEM: the fixture is the first request of an agy start, as a
// box starts it, from a home holding nothing but one always-on rule and one
// skill (testdata/agy/1.5.30/memory), so the carried set rests on nothing
// uncarried. The rule's body is inlined in its frame, the skill listed by its
// description and its body left to be read.
//
// Mutations, each red: point the note at ~/.gemini/rules; rename a scope.
func TestAgyLoadsWhatItsNoteNamesFromAHomeHoldingNothingElse(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/agy/1.5.30/memory/system-instruction.txt")
	if err != nil {
		t.Fatal(err)
	}
	fixture := string(raw)
	frame := regexp.MustCompile(`<RULE\[(/\S+)/\.gemini/config/rules/build\.md\]>\s*RULEBODY-ALWAYS`).
		FindStringSubmatch(fixture)
	if frame == nil {
		t.Fatalf("the fixture inlines no always-on rule from ~/.gemini/config/rules:\n%s", fixture)
	}
	row := harnessMemory[AntigravityCLIName]
	root := row.Root(Paths{Home: frame[1]})
	listed := "- deploy-steps (" + root + "/skills/deploy-steps/SKILL.md): SKILLDESC-DEPLOY"
	if !strings.Contains(fixture, listed) || strings.Contains(fixture, "SKILLBODY-DEPLOY") {
		t.Errorf("the fixture does not list the skill by its description alone (%q):\n%s", listed, fixture)
	}
	for _, s := range row.Scopes {
		if !strings.Contains(fixture, root+"/"+s.Dir+"/") {
			t.Errorf("agy loaded nothing from the carried scope %q", s.Dir)
		}
		if !strings.Contains(row.Told, "`~/.gemini/config/"+s.Dir+"/") {
			t.Errorf("agy's note does not name the carried scope %q: %q", s.Dir, row.Told)
		}
	}
}

// A `**` INSIDE A NEVER GLOB MATCHES ANY RUN OF NAMES, as a leading one does:
// `.hermes/**/.*` keeps a skill's .git and Hermes's .hub/lock.json out at any
// depth under .hermes, never the SKILL.md beside them nor .hermes itself; a
// glob still names a path and everything under it. Claude Code's row keeps out
// what a killed write of its own leaves, and carries all else its scope holds.
//
// Mutations, each red: let `**` match one name alone, or none never; name every
// hidden file in Claude Code's row, or either of its two no more.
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
	claude := harnessMemory[ClaudeCodeName]
	for name, never := range map[string]bool{
		"MEMORY.md":                      false,
		"deploys.md":                     false,
		".hidden.md":                     false,
		".git/HEAD":                      false,
		"notes.tmp":                      false,
		"deploys.md.tmp.4711.17660":      true,
		"team/deploys.md.tmp.4711.17660": true,
		"team/deploy.sh.tmp.4711.0a1b2c": true,
		".MEMORY.md.backfill-4711.tmp":   true,
	} {
		if got := claude.neverCarried(claudeAutoMemoryStored + "/" + name); got != never {
			t.Errorf("Claude Code's %s is never carried: %v, want %v", name, got, never)
		}
	}
}

// A CARRIED PATH IS EXEMPT ONLY ITSELF: Hermes's curator files, hidden names
// its row's `.hermes/**/.*` names, are carried, while the glob still judges
// every name under them (an archived skill's .git, a temporary write beside
// them) and every hidden name the row does not carry.
//
// Mutation: exempt a carried path's whole tree, match the carried list by
// prefix, or drop a curator file from it, and a case goes red.
func TestACarriedPathIsExemptOnlyItself(t *testing.T) {
	t.Parallel()
	row := harnessMemory[HermesName]
	for rel, never := range map[string]bool{
		".hermes/skills/.usage.json":                 false,
		".hermes/skills/.curator_state":              false,
		".hermes/skills/.curator_suppressed":         false,
		".hermes/skills/.archive/old/SKILL.md":       false,
		".hermes/skills/.archive/old/scripts/run.sh": false,
		".hermes/skills/.archive/old/.git/HEAD":      true,
		".hermes/skills/.archive/old/.env":           true,
		".hermes/skills/.usage_tmp1234":              true,
		".hermes/skills/.usage.json.lock":            true,
		".hermes/skills/.curator_ledger.jsonl":       true,
		".hermes/skills/.curator_state.bak":          true,
		".hermes/skills/.hub/lock.json":              true,
		".hermes/skills/deploy/.usage.json":          true,
		".hermes/.archive/x":                         true,
	} {
		if got := row.neverCarried(rel); got != never {
			t.Errorf("%s is never carried: %v, want %v", rel, got, never)
		}
	}
}

// A GROK OBSERVATION IS A FILE ITS HARNESS NEVER LOADS, in either scope and
// whatever the workspace's key, and a topic is one it loads, so a full set
// gives an observation's room to a topic ([memoryStore.Unloaded]).
//
// Mutation, red: drop either Unloaded path, or match its pattern as text.
func TestGrokObservationsAreFilesItNeverLoads(t *testing.T) {
	t.Parallel()
	row, p := harnessMemory[GrokName], Paths{Home: "/home/user"}
	for rel, unloaded := range map[string]bool{
		"global/observations/_inbox/s__t1.md":                true,
		"workspaces/user-0a1b2c3d/observations/_inbox/s.md":  true,
		"workspaces/user-0a1b2c3d/topics/deploys.md":         false,
		"global/topics/release-owner.md":                     false,
		"workspaces/user-0a1b2c3d/observationsx/_inbox/s.md": false,
	} {
		if got := row.unloaded(p, rel); got != unloaded {
			t.Errorf("Grok's %s is read as unloaded %v, want %v", rel, got, unloaded)
		}
	}
}
