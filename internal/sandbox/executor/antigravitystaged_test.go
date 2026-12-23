package executor_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// plantAgyWeb puts the checkout web in the workspace of home, where every clone
// goes, with a rule Antigravity CLI loads, and answers a seat's trust of it as it
// stands.
func plantAgyWeb(t *testing.T, home string) sandbox.RepoConfigTrusted {
	t.Helper()
	root := sandbox.Workspace(home) + "/web"
	for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
		".git/refs/heads/main":  strings.Repeat("0", 40) + "\n",
		".git/config":           "[remote \"origin\"]\n\turl = https://github.com/acme/web.git\n",
		".agents/rules/kept.md": "---\ntrigger: always_on\n---\nThe web rule.\n"} {
		plantFile(t, filepath.Join(root, rel), body)
	}
	return sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/web", Digest: agyDigest(t, root)}
}

// agyTrusts is what an Antigravity CLI run whose seat trusts trusted is launched
// with.
func agyTrusts(trusted ...sandbox.RepoConfigTrusted) *sandbox.RepoConfigLaunch {
	return &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{
		Harness: repoconfig.AntigravityCLI, Trusted: trusted}}
}

// agyRootless is an Antigravity CLI run that trusts no checkout.
func agyRootless() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "begin", MCPServers: loadsBridge, RepoConfig: agyTrusts()}
}

// agyHeld is a box whose stand-in agy ([agyGivenHarness]) names conversation
// once $HOME/go is there, its ~/.gemini a link to shared.
func agyHeld(t *testing.T, shared, conversation string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	const names = "printf '{\"event\":\"init\""
	harness := strings.Replace(agyGivenHarness, names, "until [ -e \"$HOME/go\" ]; do sleep 0.01; done\n"+names, 1)
	if harness == agyGivenHarness {
		t.Fatal("the stand-in agy prints no init to hold")
	}
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": harness})
	if err := os.Symlink(shared, filepath.Join(box.Home(), ".gemini")); err != nil {
		t.Fatal(err)
	}
	plantFile(t, filepath.Join(box.Home(), "next-id"), conversation)
	return runner, box
}

// startAgyHeld starts req in an [agyHeld] box and waits for its agy.
func startAgyHeld(t *testing.T, runner *executor.Runner, box sandbox.Sandbox,
	req sandbox.RunRequest) sandbox.RunHandle {
	t.Helper()
	handle, err := runner.Start(t.Context(), box, req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(box.Home(), "observed.brief"), "the run's agy")
	return handle
}

// agyGivenNames is the names of the files where box's conversations' roots are
// recorded.
func agyGivenNames(t *testing.T, box sandbox.Sandbox) []string {
	t.Helper()
	entries, err := os.ReadDir(executor.PathsFor(box).AgyGiven())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// EACH OF TWO AGY RUNS OVER ONE ~/.gemini RECORDS ITS OWN ROOTS, as two boxes
// have where a link leads to one directory: each run writes its roots to a file
// of its own, whichever agy names its conversation first. Neither leaves a file
// no conversation is named for.
//
// Mutation: write the roots to one name every run shares, and both orders go
// red.
func TestTwoAgyRunsOverOneHomeEachRecordTheirRoots(t *testing.T) {
	t.Parallel()
	const first, second = "0b5e0000-0000-4000-8000-0000000000c1", "0b5e0000-0000-4000-8000-0000000000c2"
	for _, order := range []struct {
		name string
		ends []int
	}{{"the first is named first", []int{0, 1}}, {"the second is named first", []int{1, 0}}} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			shared := t.TempDir()
			type run struct {
				runner *executor.Runner
				box    sandbox.Sandbox
				handle sandbox.RunHandle
			}
			runs := make([]run, 2)
			for i, id := range []string{first, second} {
				runs[i].runner, runs[i].box = agyHeld(t, shared, id)
			}
			web := agyRootless()
			web.RepoConfig = agyTrusts(plantAgyWeb(t, runs[0].box.Home()))
			for i, req := range []sandbox.RunRequest{web, agyRootless()} {
				runs[i].handle = startAgyHeld(t, runs[i].runner, runs[i].box, req)
			}
			for _, i := range order.ends {
				r := runs[i]
				plantFile(t, filepath.Join(r.box.Home(), "go"), "")
				awaitOver(t, r.runner, r.box, r.handle, 15*time.Second, "its agy was let go")
				if said := boxFile(t, r.box, executor.PathsFor(r.box).Err()); strings.Contains(said, "could not record") {
					t.Errorf("run %d said:\n%s", i+1, said)
				}
			}
			if names := agyGivenNames(t, runs[0].box); !slices.Equal(names, []string{first, second}) {
				t.Fatalf("the records left are %q, want one for each conversation", names)
			}
			given := executor.PathsFor(runs[0].box).AgyGiven()
			for id, want := range map[string]string{first: sandbox.Workspace(runs[0].box.Home()) + "/web\n", second: ""} {
				if got, err := os.ReadFile(filepath.Join(given, id)); err != nil || string(got) != want {
					t.Errorf("the roots recorded for %s are %q (%v), want its own run's, %q", id, got, err, want)
				}
			}
		})
	}
}

// THE ROOTS OF AN AGY RUN KILLED OUTRIGHT GO WITH ITS BOX'S NEXT CLEAR, whichever
// harness runs next, and no other run's do: the clear removes the one file the
// run recorded.
//
// Mutations, each red: record the name only once the file is made whole and
// named, or remove the record before it is read, and the file stays; remove by
// a pattern, and the other run's goes too.
func TestAKilledAgyRunsRootsGoWithTheNextClear(t *testing.T) {
	t.Parallel()
	runner, box := agyHeld(t, t.TempDir(), "0b5e0000-0000-4000-8000-0000000000c3")
	p := executor.PathsFor(box)
	const others = "next.0123456789abcdef"
	plantFile(t, filepath.Join(p.AgyGiven(), others), "/srv/api\n")
	startAgyHeld(t, runner, box, agyRootless())
	names := agyGivenNames(t, box)
	names = slices.DeleteFunc(names, func(n string) bool { return n == others })
	if len(names) != 1 || !regexp.MustCompile(`^next\.[0-9a-f]{16}$`).MatchString(names[0]) {
		t.Fatalf("a run whose agy has named no conversation holds its roots in %q, want one next.<random>", names)
	}
	if got := boxFile(t, box, p.AgyGivenStaged()); got != names[0]+"\n" {
		t.Fatalf("the run recorded the name %q, want %q", got, names[0])
	}
	killJob(t, p.BinDir()+"/agy")
	if left := agyGivenNames(t, box); !slices.Contains(left, names[0]) {
		t.Fatalf("the killed run left %q, want its file there for the clear", left)
	}
	if _, err := executor.NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	if names := agyGivenNames(t, box); !slices.Equal(names, []string{others}) {
		t.Errorf("the clear left %q, want the other run's roots alone", names)
	}
	if _, err := os.Lstat(p.AgyGivenStaged()); !os.IsNotExist(err) {
		t.Errorf("the clear left the record of the name (%v)", err)
	}
}

// THE CLEAR PASSES OVER A NAME OF ANOTHER SHAPE: it removes a file by the name
// the record holds only where that is one a run draws, in a record that is a
// file.
//
// Mutations, each red: drop the shape's check, its length, or the look at the
// record.
func TestTheClearPassesOverARecordedNameOfAnotherShape(t *testing.T) {
	t.Parallel()
	const drawn, conversation = "next.0123456789abcdef", "0b5e0000-0000-4000-8000-0000000000c4"
	for _, c := range []struct{ name, record, stands string }{
		{"a conversation's", conversation + "\n", conversation},
		{"a path out of the directory", "../conversations/" + conversation + ".db\n", "../conversations/" + conversation + ".db"},
		{"a path after a drawn name's start", "next./../" + conversation + "\n", conversation},
		{"digits too few", "next.0123456789abcde\n", "next.0123456789abcde"},
		{"digits too many", drawn + "0\n", drawn + "0"},
		{"a letter that is no digit", "next.0123456789abcdeg\n", "next.0123456789abcdeg"},
		{"no random part", "next.\n", "next."},
		{"a record that is a link", "", drawn},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewAntigravityCLI(), nil)
			p := executor.PathsFor(box)
			stands := filepath.Join(p.AgyGiven(), c.stands)
			plantFile(t, filepath.Join(p.AgyGiven(), "kept"), "")
			if strings.HasPrefix(c.record, "next./") {
				plantFile(t, filepath.Join(p.AgyGiven(), "next.", "kept"), "")
			}
			plantFile(t, stands, "/srv/api\n")
			if c.record != "" {
				plantFile(t, p.AgyGivenStaged(), c.record)
			} else {
				away := filepath.Join(box.Home(), "away")
				plantFile(t, away, drawn+"\n")
				if err := os.Symlink(away, p.AgyGivenStaged()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
				t.Fatalf("ClearArtifacts: %v", err)
			}
			if _, err := os.Stat(stands); err != nil {
				t.Errorf("a record of %q had the clear remove %s (%v)", c.record, c.stands, err)
			}
			if _, err := os.Lstat(p.AgyGivenStaged()); !os.IsNotExist(err) {
				t.Errorf("the clear left the record (%v)", err)
			}
		})
	}
}

// AN AGY RUN THAT DRAWS NO WHOLE NAME DOES NOT START, and leaves no file: a name
// without its random part is one another run would draw too.
//
// Mutation: drop the shape's check from the start, and agy runs.
func TestAnAgyRunThatDrawsNoNameForItsRootsDoesNotStart(t *testing.T) {
	t.Parallel()
	for name, od := range map[string]string{"nothing drawn": "#!/bin/sh\nexit 1\n",
		"cut short": "#!/bin/sh\nprintf ' 0a 1b'\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": agyGivenHarness, "od": od})
			plantFile(t, filepath.Join(box.Home(), "next-id"), "0b5e0000-0000-4000-8000-0000000000c5")
			plantFile(t, filepath.Join(executor.PathsFor(box).AgyGiven(), "kept"), "")
			_, res := runToEnd(t, runner, box, agyRootless())
			if res.Success || !strings.Contains(res.Error, "could not record which repositories") {
				t.Errorf("the run read success %v, error %q; want it refused over its roots", res.Success, res.Error)
			}
			if _, err := os.Stat(filepath.Join(box.Home(), "observed.argv")); !os.IsNotExist(err) {
				t.Errorf("agy was started with no name for its roots (%v)", err)
			}
			if names := agyGivenNames(t, box); !slices.Equal(names, []string{"kept"}) {
				t.Errorf("the refused start left %q", names)
			}
		})
	}
}
