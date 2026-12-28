package standintest

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A TAKEN RUN MAKES THE CALL ITS CASE NAMES, ONCE, AND LISTS ITS TABS WHERE
// NONE IS NAMED: the file is removed as it is read, so the call after it
// lists the tabs again, and a file that names no call fails the run naming
// it, rather than making a call nobody named.
//
// Mutations, each red: ignore the file; leave it in place; read a file naming
// no tool, or a key a call lacks, as a list of the tabs.
func TestATakenRunMakesTheCallItsCaseNames(t *testing.T) {
	t.Parallel()
	release := filepath.Join(t.TempDir(), "release")
	list := BrowserCall{Tool: "browser_tabs", Arguments: map[string]any{"action": "list"}}
	if call, err := nextCall(release); err != nil || !reflect.DeepEqual(call, list) {
		t.Errorf("a run named no call made %+v (%v), want %+v", call, err, list)
	}
	name := func(raw string) {
		t.Helper()
		if err := os.WriteFile(NextCall(release), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name(`{"tool": "browser_evaluate", "arguments": {"function": "() => new Promise(() => {})"}}`)
	want := BrowserCall{Tool: "browser_evaluate", Arguments: map[string]any{"function": "() => new Promise(() => {})"}}
	if call, err := nextCall(release); err != nil || !reflect.DeepEqual(call, want) {
		t.Errorf("a run named %+v made %+v (%v)", want, call, err)
	}
	if call, err := nextCall(release); err != nil || !reflect.DeepEqual(call, list) {
		t.Errorf("the call after a named one made %+v (%v), want %+v", call, err, list)
	}
	for _, raw := range []string{`{"arguments": {}}`, `{"tool": "browser_tabs", "args": {"action": "new"}}`,
		`browser_tabs`} {
		name(raw)
		if call, err := nextCall(release); err == nil || !strings.Contains(err.Error(), NextCall(release)) {
			t.Errorf("a file of %s made %+v (%v), want the run failed naming the file", raw, call, err)
		}
	}
}

// A TAKEN RUN KNOWS THE BRIEF OF A BROWSER A PERSON CAN TAKE, whoever leads its seat,
// from one nobody can: a run that does not ends before it opens a page, and its case,
// in a container, says only that it waited.
//
// Mutation: reword the brief, or takesTold, alone.
func TestATakenRunKnowsTheBriefOfABrowserAPersonCanTake(t *testing.T) {
	t.Parallel()
	for major, want := range map[int]bool{browser.MinChromiumMajor: true, browser.MinChromiumMajor - 1: false} {
		for _, leads := range [][]string{nil, {"jane-founder"}} {
			ready := sandbox.BrowserOutcome{}
			ready.Record.State, ready.Record.ChromiumMajor = browser.EnsureReady, major
			file := filepath.Join(t.TempDir(), "system.md")
			if err := os.WriteFile(file, []byte(ready.Brief(nil, sandbox.AskBrief{Leads: leads})), 0o600); err != nil {
				t.Fatal(err)
			}
			if told, err := toldOfTakes(codingArgs{systemFile: file}); err != nil || told != want {
				t.Errorf("on Chromium %d, led by %q, the run is told a person can take its browser: %t (%v), want %t",
					major, leads, told, err, want)
			}
		}
	}
}
