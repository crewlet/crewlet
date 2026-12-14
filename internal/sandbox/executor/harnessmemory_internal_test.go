package executor

import (
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// EVERY REGISTERED RUNNER DECLARES ITS MEMORY STORE: a row of [harnessMemory]
// of a valid state, saying what was measured or read and where. A memoryOn row
// names its root, its scopes and how the box turns it on, and every format it
// names is one the log's writer keeps ([executorkeep.BuiltinFormats]); a row
// that is not on names no root, no scope and no format, and an off or open row
// names why or the piece of #2612 that turns it on. Every row is a registered
// runner's, so a runner added or removed moves the table with it.
//
// Mutations, each red: drop a row; leave a row's Why empty; name a format no
// build keeps; give a memoryNone row a scope.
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
			t.Errorf("%s's memory store is of state %q, want one of on, off, none, open", name, row.State)
		case row.Why == "":
			t.Errorf("%s's memory store says nothing of what was measured or read", name)
		case !strings.Contains(row.Why, "measured") && !strings.Contains(row.Why, "read") &&
			!strings.Contains(row.Why, "#2612") && !strings.Contains(row.Why, "#2621"):
			t.Errorf("%s's memory store says neither what was measured or read nor which piece measures it: %q",
				name, row.Why)
		}
		on := row.State == memoryOn
		if on != (row.Root != nil) || on != (len(row.Scopes) > 0) || (!on && len(row.Formats) > 0) {
			t.Errorf("%s's %s row names root %v, %d scopes and %d formats: an on row names a root and its "+
				"scopes, no other row any", name, row.State, row.Root != nil, len(row.Scopes), len(row.Formats))
		}
		if on && (row.Switch == "" || row.Loader == "") {
			t.Errorf("%s's memory is on and its row says not how it is turned on (%q) or what its loader reads "+
				"(%q)", name, row.Switch, row.Loader)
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
		if row.Kind != planFiles {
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
