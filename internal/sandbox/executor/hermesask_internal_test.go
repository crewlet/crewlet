package executor

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/shellword/shellwordtest"
)

// THE HERMES THE ENGINE ASKS OF A RUN'S SESSION IS THE ONE THE RUN WAS LAUNCHED
// WITH: the live count and the record's read, each an exec of its own, find it
// in the box's own bin directory, before another the person's profile puts on
// PATH, and through that profile where the box's directory holds none,
// whatever the profile prints.
//
// Mutation: ask off the exec's own PATH, or with the box's directory last, or
// in a shell that reads no profile, and a row goes red.
func TestTheHermesAskedOfASessionIsTheOneItsRunWasLaunchedWith(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		own, profile bool
		want         string
	}{
		"in the box's bin directory alone":          {own: true, want: "own"},
		"there, and another on the profile's PATH":  {own: true, profile: true, want: "own"},
		"only where the person's profile finds one": {profile: true, want: "profile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			real, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = real.Close(t.Context()) })
			box := homeFiles(real)
			paths := PathsFor(box)
			counts := map[string]int{"own": 4, "profile": 9}
			hermes := func(dir, who string) {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				// `--run-module cProfile -o /dev/null <script> <command> <args>`.
				writeHostProgram(t, filepath.Join(dir, "hermes"), []byte("#!/bin/sh\ncase \"$6\" in\n"+
					"requests) echo 'crewlet-carry ok "+string(rune('0'+counts[who]))+"' ;;\n"+
					"dump) printf "+who+" > \"${10}\"; echo 'crewlet-carry ok' ;;\n"+
					"'[\"home\"]') printf 'crewlet-providers {\"by\": \""+who+"\", \"what\": \"%s\"}\\n' \"$7\" ;;\n"+
					"'[\"it'\\''s\"]') echo 'crewlet-providers {\"it'\\''s\": \""+who+"\"}' ;;\nesac\n"), 0o700)
			}
			if c.own {
				hermes(paths.BinDir(), "own")
			}
			if c.profile {
				dir := filepath.Join(paths.Home, "person-bin")
				hermes(dir, "profile")
				if err := box.WriteFile(t.Context(), paths.Home+"/.profile",
					[]byte("PATH="+dir+":\"$PATH\"\necho welcome back\n")); err != nil {
					t.Fatal(err)
				}
			}
			if ids, err := (Hermes{}).providerIDs(t.Context(), box, []string{"it's"}); err != nil || ids["it's"] != c.want {
				t.Errorf("the name is %v's (%v), want the %s Hermes's answer", ids, err, c.want)
			}
			homes, err := (Hermes{}).providerHomes(t.Context(), box, []string{"home"})
			if err != nil || homes["by"] != c.want || homes["what"] != "addresses" {
				t.Errorf("asked where it calls a provider: %v (%v), want the %s Hermes's answer", homes, err, c.want)
			}
			if ids, err := (Hermes{}).providerIDs(t.Context(), box, []string{"no"}); !errors.Is(err, errProvidersAnswer) || ids != nil {
				t.Errorf("a Hermes that says nothing answered %v (%v)", ids, err)
			}
			if err := box.WriteFile(t.Context(), paths.HermesRunStart(), []byte(hermesFixtureTitle+" 0\n")); err != nil {
				t.Fatal(err)
			}
			if n, ok, err := (Hermes{}).storeRequests(t.Context(), box, paths); err != nil || !ok || n.requests != counts[c.want] {
				t.Errorf("the count is %+v, %v (%v); want the %s Hermes's %d", n, ok, err, c.want, counts[c.want])
			}
			record, err := hermesRecordDump(t.Context(), box, hermesFixtureTitle)
			if err != nil {
				t.Fatalf("the record's read: %v; want the %s Hermes's", err, c.want)
			}
			defer func() { _ = record.Close() }()
			if got, err := io.ReadAll(record); err != nil || string(got) != c.want {
				t.Errorf("the record is %q (%v), want the %s Hermes's", got, err, c.want)
			}
		})
	}
}

// NOTHING A LOGIN PROFILE PRINTS PASSES FOR A PROVIDER OR ITS ADDRESS, one that prints an
// answer's own words neither.
//
// Mutations, each red: start the login shell without its mark; take the first line that
// reads as an answer.
func TestAProvidersAddressIsHermessAnswerWhateverAProfilePrints(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	real, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = real.Close(t.Context()) })
	box := homeFiles(real)
	paths := PathsFor(box)
	if err := os.MkdirAll(paths.BinDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, filepath.Join(paths.BinDir(), "hermes"), []byte("#!/bin/sh\necho 'crewlet-providers {\"home\": \"hermes\"}'\n"), 0o700)
	profiles := maps.Clone(shellwordtest.PrintingProfiles)
	const other = `echo 'crewlet-providers {"home": "profile"}'`
	profiles["an answer"], profiles["an answer as it ends"] = other+"\n", `trap "`+strings.ReplaceAll(other, `"`, `\"`)+`" EXIT`+"\n"
	for prints, profile := range profiles {
		if err := box.WriteFile(t.Context(), paths.Home+"/.profile", []byte(profile)); err != nil {
			t.Fatal(err)
		}
		ids, idsErr := (Hermes{}).providerIDs(t.Context(), box, []string{"home"})
		homes, homesErr := (Hermes{}).providerHomes(t.Context(), box, []string{"home"})
		if idsErr != nil || homesErr != nil || ids["home"] != "hermes" || homes["home"] != "hermes" {
			t.Errorf("a profile printing %s: the provider is %v (%v) and its address %v (%v), want Hermes's answers",
				prints, ids, idsErr, homes, homesErr)
		}
	}
}

// hermesTableStandIn is Hermes's table of providers: each address is what the process that
// reads it finds around it when asked, but for the one a provider's profile alone holds, and the
// one no table does.
var hermesTableStandIn = map[string]string{
	"hermes_cli/__init__.py": "",
	"hermes_cli/auth.py": `import json, os
class Row:
    @property
    def inference_base_url(self):
        return json.dumps([os.environ["HERMES_HOME"], os.environ["HOME"], os.path.samefile(".", os.environ["HERMES_HOME"]), os.listdir("."), sorted(os.environ)])
PROVIDER_REGISTRY = {"deepseek": Row(), "anthropic": None}
def _plugin_aliases():
    return {"claude": "Anthropic"}
def is_runtime_provider_routable(name):
    return name != "nonesuch"
`,
	"providers.py": `class Profile:
    base_url = "https://api.anthropic.example"
def get_provider_profile(name):
    return Profile() if name == "anthropic" else None
`,
	"agent/__init__.py":    "",
	"agent/gemini_urls.py": "DEFAULT_GEMINI_BASE_URL = \"https://gemini.example\"\n",
}

// WHERE HERMES CALLS A PROVIDER IS READ WHERE NOTHING SETS IT: by the interpreter its
// launcher starts, in an empty home that is gone after, with no variable of the box's. The
// launcher itself is started once and in the run's home, as it installs Hermes's packages
// into any other.
//
// Mutations, each red: read it in the launcher's own process; start the launcher in the
// empty home; hand the box's variables on; leave the home there; leave out the one no table has.
func TestWhereHermesCallsAProviderIsReadWhereNothingSetsIt(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the script Hermes is asked with", "install python3")
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	real, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = real.Close(t.Context()) })
	box := homeFiles(real)
	paths := PathsFor(box)
	for name, src := range hermesTableStandIn {
		if err := box.WriteFile(t.Context(), paths.BinDir()+"/py/"+name, []byte(src)); err != nil {
			t.Fatal(err)
		}
	}
	run := "import sys; sys.path.insert(0, " + strconv.Quote(paths.BinDir()+"/py") +
		"); import runpy; sys.argv = sys.argv[1:]; runpy.run_path(sys.argv[0], run_name='__main__')"
	writeHostProgram(t, filepath.Join(paths.BinDir(), "hermes"), []byte("#!/bin/sh\necho \"$HERMES_HOME\" >> "+
		shellword.Quote(paths.Home+"/started")+"\nshift 4\nexec "+shellword.Quote(python)+" -I -c "+shellword.Quote(run)+" \"$@\"\n"), 0o700)
	if err := box.WriteFile(t.Context(), paths.Home+"/.profile", []byte("DEEPSEEK_BASE_URL=https://step.example.com; export DEEPSEEK_BASE_URL\n")); err != nil {
		t.Fatal(err)
	}

	homes, err := (Hermes{}).providerHomes(t.Context(), box, []string{"deepseek", "anthropic", "gemini", "nonesuch"})
	if err != nil {
		t.Fatal(err)
	}
	if at, none := homes["anthropic"], homes["nonesuch"]; at != "https://api.anthropic.example" || none != "" {
		t.Errorf("a profile's address is %q and an unknown provider's %q, want its own and none", at, none)
	}
	if at := homes["gemini"]; at != "https://gemini.example" {
		t.Errorf("the one no table has is %q, want what Hermes says of it", at)
	}
	var found []any
	if err := json.Unmarshal([]byte(homes["deepseek"]), &found); err != nil || len(found) != 5 {
		t.Fatalf("the table answered %q (%v)", homes["deepseek"], err)
	}
	home, _ := found[0].(string)
	if found[1] != home || found[2] != true || len(found[3].([]any)) > 0 || home == paths.Home || home == paths.HermesRunHome() {
		t.Errorf("read in %v, want one empty home of the question's own", found[:4])
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the home it was read in is still there: %v", err)
	}
	if slices.Contains(found[4].([]any), any("DEEPSEEK_BASE_URL")) {
		t.Errorf("read with the variables %v, want none of the box's", found[4])
	}
	if started, err := os.ReadFile(paths.Home + "/started"); err != nil || strings.Count(string(started), "\n") != 1 ||
		strings.TrimSpace(string(started)) == home {
		t.Errorf("Hermes was started in %q (%v), want once, in the run's home", started, err)
	}
	ids, err := (Hermes{}).providerIDs(t.Context(), box, []string{"claude", "deepseek", "nonesuch"})
	if err != nil || len(ids) != 2 || ids["claude"] != "anthropic" || ids["deepseek"] != "deepseek" {
		t.Errorf("the names are %v (%v), want an alias's provider and a provider's own id", ids, err)
	}
}

// THE BOX'S HERMES SAYS ITS OWN RELEASE, whatever a login profile prints before it, and one
// that names none or doesn't start is said to be unknown, never taken for a release.
//
// Mutations, each red: read what the profile prints; answer nothing with no error.
func TestHermessReleaseIsItsOwnWordOrUnknown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ prints, want string }{
		"a release":       {prints: "echo 'Hermes Agent v1.1.1 (2026.12.20)'", want: "1.1.1"},
		"no release":      {prints: "echo 'Hermes Agent dev'"},
		"one that failed": {prints: "exit 3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = box.Close(t.Context()) })
			paths := PathsFor(homeFiles(box))
			if err = os.MkdirAll(paths.BinDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			writeHostProgram(t, filepath.Join(paths.BinDir(), "hermes"), []byte("#!/bin/sh\n"+tc.prints+"\n"), 0o700)
			if err = homeFiles(box).WriteFile(t.Context(), paths.Home+"/.profile", []byte("echo welcome to 9.9.9\n")); err != nil {
				t.Fatal(err)
			}
			got, err := (&Runner{harness: Hermes{}}).HarnessRelease(t.Context(), box)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("the release is %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}
