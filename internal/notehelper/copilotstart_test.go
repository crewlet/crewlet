package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// copilotRig is a Copilot run's working directory holding checkouts, each a
// finished clone of github.com/acme/<name> with an AGENTS.md, a skill of each
// kind and a .mcp.json, beside the config.json its Copilot reads.
type copilotRig struct {
	repoRun
	config string
}

func newCopilotRig(t *testing.T, checkouts ...string) copilotRig {
	t.Helper()
	files := map[string]string{}
	for _, name := range checkouts {
		for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
			".git/refs/heads/main": strings.Repeat("0", 40) + "\n",
			".git/config":          origin("https://github.com/acme/" + name + ".git"),
			"AGENTS.md":            strings.ToUpper(name) + "-AGENTS\n", ".mcp.json": `{"mcpServers":{}}`,
			".github/skills/" + name + "-open/SKILL.md":  "---\nname: " + name + "-open\ndescription: d\n---\n",
			".copilot/skills/" + name + "-held/SKILL.md": "---\nname: " + name + "-held\ndescription: d\n---\n"} {
			files[name+"/"+rel] = body
		}
	}
	r := newRepoRun(t, files)
	return copilotRig{repoRun: r, config: filepath.Join(filepath.Dir(r.work), "config.json")}
}

// trusts is where r's box keeps the folders its Copilot trusts, its home the
// directory config.json stands in.
func (r copilotRig) trusts(person bool) *launchTrusts {
	home := filepath.Dir(r.work)
	return &launchTrusts{File: r.config, Person: person, Home: home, Added: filepath.Join(home, "trust-added.json"),
		Lock: standInLock}
}

// standInLock is a lock's shell that excludes every other of its kind and passes
// no dead holder's (the executor's does, and its tests drive both).
const standInLock = `until ( set -C; printf t > "$1.lock" ) 2> /dev/null; do sleep 0.02; done; ` +
	`echo t; read -r a || :; rm -f "$1.lock"`

// link keeps r's config.json, holding content, in a directory outside its home,
// and is the file there.
func (r copilotRig) link(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "kept.json")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, r.config); err != nil {
		t.Fatal(err)
	}
	return file
}

// trust is the seat's trust in the checkout name's config as it stands.
func (r copilotRig) trust(t *testing.T, name string) launchTrust {
	t.Helper()
	files, err := repoconfig.Walk(os.DirFS(filepath.Join(r.work, name)).(fs.ReadLinkFS), repoconfig.Copilot)
	if err != nil {
		t.Fatal(err)
	}
	d, err := repoconfig.Digest(repoconfig.Copilot, files)
	if err != nil {
		t.Fatal(err)
	}
	return launchTrust{RepoKey: "git:github.com/acme/" + name, Digest: d}
}

// start runs checkout-launch then copilot-launch with args, as a run's script
// does, and is where the attempt starts, whether it carries the mark, and the
// folders config.json trusts after it.
func (r copilotRig) start(t *testing.T, person bool, trusted []launchTrust, first []string, args ...string) (
	start string, marked bool, folders []string) {
	t.Helper()
	raw, err := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, First: first,
		RepoConfig: &launchRepoConfig{Harness: repoconfig.Copilot, Trusted: trusted, RuleMax: 4096,
			Trusts: r.trusts(person)}, checkoutSpec: copilotSpec(r.skills)})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "launch.json")
	if err = os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	if err = checkoutLaunch(t.Context(), config, strings.NewReader(""), &errs, func(string) string { return "" }); err != nil {
		t.Fatalf("checkout-launch: %v\n%s", err, errs.String())
	}
	r.compose(t, config, args...)
	if raw, err = os.ReadFile(r.config); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if folders, err = copilottrust.Folders(raw); err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(filepath.Join(r.state, copilotTrustedFile))
	return read(t, filepath.Join(r.state, startFile)), err == nil, folders
}

// A COPILOT RUN STARTS IN ITS FIRST CHECKOUT WHATEVER ITS TRUST, AND EVERY
// START SETS WHAT COPILOT TRUSTS TO WHAT THE SEAT TRUSTS NOW: one box's starts
// in turn, each on the config.json the one before left. A trust withdrawn, a
// config changed since, another first checkout and an entry the run added
// itself (the workspace, another checkout, its home, a folder elsewhere) each
// leave no entry the seat's trust does not give, and the login beside them
// stays. The person's own entry counts on a box that is theirs.
//
// Mutations, each red: only ever add the start's entry; keep the home's on a
// box that is not the person's; start in the workspace where the first
// checkout is not trusted; mark a start whose config does not load.
func TestACopilotRunStartsInItsFirstCheckoutTrustedAsItsSeatSaysNow(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app", "lib")
	work := r.workdir(t)
	home, app, lib := filepath.Dir(work), filepath.Join(work, "app"), filepath.Join(work, "lib")
	const login = `"copilotTokens":{"https://github.com:u":"gho_placeholder"}`
	if err := os.WriteFile(r.config, []byte("{"+login+"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trusts := []launchTrust{r.trust(t, "app")}
	both := append([]launchTrust{r.trust(t, "lib")}, trusts...)
	for _, step := range []struct {
		name    string
		trusted []launchTrust
		first   []string
		person  bool
		adds    []string // what the run before added itself
		change  string   // a file changed since the seat's read
		start   string
		marked  bool
		folders []string
	}{
		{name: "never trusted", start: app},
		{name: "trusted", trusted: trusts, start: app, marked: true, folders: []string{app}},
		{name: "trust withdrawn", start: app},
		{name: "another first checkout", trusted: both, first: []string{"lib"}, start: lib, marked: true,
			folders: []string{lib}},
		{name: "the first one again, not trusted", trusted: both[:1], start: app},
		{name: "entries the run added", adds: []string{app, work, home, "/srv/other"}, start: app},
		{name: "the person's own home", adds: []string{home}, person: true, start: app, marked: true,
			folders: []string{home}},
		{name: "the same home, not the person's", start: app},
		{name: "changed since it was trusted", trusted: trusts, change: "app/.mcp.json", start: app},
	} {
		if len(step.adds) > 0 {
			raw, err := os.ReadFile(r.config)
			if err != nil {
				t.Fatal(err)
			}
			if raw, _, err = copilottrust.Set(raw, step.adds); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(r.config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if step.change != "" {
			r.add(t, map[string]string{step.change: `{"mcpServers":{"new":{"command":"true"}}}`})
		}
		start, marked, folders := r.start(t, step.person, step.trusted, step.first)
		if start != step.start || marked != step.marked || strings.Join(folders, " ") != strings.Join(step.folders, " ") {
			t.Errorf("%s: starts in %q, marked %t, trusting %q; want %q, %t, %q", step.name, start, marked, folders,
				step.start, step.marked, step.folders)
		}
		if raw := read(t, r.config); !strings.Contains(raw, login) {
			t.Errorf("%s: the login is gone from config.json: %s", step.name, raw)
		}
	}
}

// A START THAT IS A LINK IS TRUSTED WHERE IT LEADS, BUT NEVER THE WORKSPACE OR A
// FOLDER ABOVE IT, whose trust would cover every checkout: such a start keeps no
// entry in any box, the run is told why, and checkout-start names none.
//
// Mutations, each red: trust it wherever it leads; refuse every link; refuse it
// on a box that is no person's alone.
func TestACopilotStartThatIsALinkIsNeverTrustedAboveTheCheckouts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		to      func(work string) string
		trusted bool
	}{
		{"the home", filepath.Dir, false},
		{"the workspace itself", func(work string) string { return work }, false},
		{"a folder elsewhere", func(work string) string { return filepath.Join(filepath.Dir(work), "elsewhere") }, true},
	} {
		for _, person := range []bool{false, true} {
			r := newCopilotRig(t, "app", "lib")
			work := r.workdir(t)
			app, to := filepath.Join(work, "app"), tc.to(work)
			trusted := []launchTrust{r.trust(t, "app")}
			if err := os.MkdirAll(to, 0o700); err != nil {
				t.Fatal(err)
			}
			held, err := os.ReadDir(app)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range held {
				if err = os.Rename(filepath.Join(app, e.Name()), filepath.Join(to, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.Remove(app); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(to, app); err != nil {
				t.Fatal(err)
			}
			want, named := "", ""
			if tc.trusted {
				want, named = to, app
			}
			start, marked, folders := r.start(t, person, trusted, []string{"app"})
			if start != app || marked != tc.trusted || strings.Join(folders, " ") != want {
				t.Errorf("a link to %s (person %t): starts in %q, marked %t, trusting %q; want %q, %t, %q", tc.name, person,
					start, marked, folders, app, tc.trusted, want)
			}
			if told := strings.Contains(read(t, r.agents), "is a link to the workspace or a folder above it"); told == tc.trusted {
				t.Errorf("a link to %s (person %t): the run is told why it is not trusted: %t", tc.name, person, told)
			}
			raw, err := json.Marshal(launchConfig{Workdir: r.work, State: r.state, First: []string{"app"}, RepoConfig: &launchRepoConfig{
				Harness: repoconfig.Copilot, Trusted: trusted, RuleMax: 4096, Trusts: r.trusts(person)}})
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(t.TempDir(), "launch.json")
			if err = os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := loadedStart(config, "", io.Discard); err != nil || got != named {
				t.Errorf("a link to %s (person %t): checkout-start names %q (%v), want %q", tc.name, person, got, err, named)
			}
		}
	}
}

// WHAT COPILOT READS OF ITS START ITSELF IS NOT HANDED TOO: the start's
// instructions and the skills it lists are left to it, the ones it lists only
// where it trusts the folder handed where it does not, and every other
// checkout is handed as ever, the run told which config did not load and why.
// A start whose set is dropped is the working directory, that checkout then
// named by its line and the list saying its config did not load, trusted or
// not; and a session records it, so its resume starts there too.
//
// Mutations, each red: give the attempt that leaves the start the other's list;
// hand the start's section as well; hand no skill of an untrusted start; leave
// out the list; start in the checkout with its set dropped; start there on the
// resume.
func TestACopilotStartIsHandedOnlyWhatCopilotDoesNotRead(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app", "lib")
	work := r.workdir(t)
	copies := func() string {
		dirs, err := os.ReadDir(r.skills)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var all []string
		for _, d := range dirs {
			all = append(all, read(t, filepath.Join(r.skills, d.Name(), "SKILL.md")))
		}
		return strings.Join(all, "\n")
	}
	check := func(what, in string, has, lacks []string) {
		t.Helper()
		for _, want := range has {
			if !strings.Contains(in, want) {
				t.Errorf("%s lacks %q:\n%s", what, want, in)
			}
		}
		for _, not := range lacks {
			if strings.Contains(in, not) {
				t.Errorf("%s holds %q:\n%s", what, not, in)
			}
		}
	}
	start, _, _ := r.start(t, false, nil, nil)
	if start != filepath.Join(work, "app") {
		t.Fatalf("the run starts in %q, want app", start)
	}
	check("the instructions", read(t, r.agents), []string{"LIB-AGENTS", "`app` (", "`lib` ("}, []string{"APP-AGENTS"})
	check("the copied skills", copies(), []string{"app-held", "lib-open", "lib-held"}, []string{"app-open"})

	if err := os.RemoveAll(r.skills); err != nil {
		t.Fatal(err)
	}
	r.start(t, false, []launchTrust{r.trust(t, "app")}, nil)
	check("a trusted start's instructions", read(t, r.agents), []string{"LIB-AGENTS", "`lib` ("},
		[]string{"APP-AGENTS", "`app` ("})
	check("a trusted start's copied skills", copies(), []string{"lib-open"}, []string{"app-open", "app-held"})

	start, marked, _ := r.start(t, false, []launchTrust{r.trust(t, "app")}, nil, "-keep", "0")
	if start != "" || marked {
		t.Errorf("a start whose set was dropped is %q, marked %t, want the working directory, unmarked", start, marked)
	}
	const left = "is trusted, and loads only in a run that starts in it: this one starts in the workspace"
	check("its instructions", read(t, r.agents), []string{"for `app` with root " + work + "/app" + copilotPointer,
		"- `app` (" + work + "/app): its copilot config " + left}, []string{"starts in `app`"})
	both := []launchTrust{r.trust(t, "app"), r.trust(t, "lib")}
	r.start(t, false, both, nil)
	check("a second trusted checkout's line", read(t, r.agents), []string{"- `lib` (", "this one starts in `app`"}, []string{left})
	r.start(t, false, both, nil, "-keep", "0")
	check("its line once the start is left", read(t, r.agents), []string{"- `app` (", "- `lib` (", left}, []string{"starts in `app`"})
	kept := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(kept, []byte(read(t, filepath.Join(r.state, copilotKeptFile))), 0o600); err != nil {
		t.Fatal(err)
	}
	if start, _, _ = r.start(t, false, nil, nil, "-kept", kept); start != "" {
		t.Errorf("the session's resume starts in %q, want the working directory it had room for", start)
	}
	if err := os.WriteFile(kept, []byte("lib\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if start, _, _ = r.start(t, false, nil, nil, "-kept", kept); start != filepath.Join(work, "app") {
		t.Errorf("a session that never saw app resumes in %q, want app", start)
	}
}

// A START WITH NO INSTRUCTIONS CAN BE LEFT TOO, since what else it holds counts
// toward Copilot's budget: it is a set of its launch, which a relaunch drops
// and a resume names, with no line pointing at instructions it has not got.
//
// Mutation: count a start only where it has instructions, and this is red.
func TestACopilotStartWithNoInstructionsCanBeLeft(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app")
	if err := os.Remove(filepath.Join(r.work, "app", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	trusted := []launchTrust{r.trust(t, "app")}
	if start, marked, _ := r.start(t, false, trusted, nil); start != filepath.Join(r.workdir(t), "app") || !marked {
		t.Fatalf("the run starts in %q, marked %t, want app, trusted", start, marked)
	}
	if sets := read(t, filepath.Join(r.state, copilotSetsFile)); sets != "app\n" {
		t.Errorf("the launch's sets are %q, want its start", sets)
	}
	if start, marked, _ := r.start(t, false, trusted, nil, "-keep", "0"); start != "" || marked {
		t.Errorf("the relaunch starts in %q, marked %t, want the working directory, unmarked", start, marked)
	}
	if told := read(t, r.agents); strings.Contains(told, copilotPointer) || !strings.Contains(told, "- `app` (") {
		t.Errorf("the relaunch is told %q, want why app's config did not load and no instructions of it", told)
	}
	if kept := read(t, filepath.Join(r.state, copilotKeptFile)); kept != copilotNotStarted+"app\n" {
		t.Errorf("the session keeps %q, want app not started in", kept)
	}
}

// THE FILE OF THE TRUSTED FOLDERS IS THE LOGIN'S: a start reads it whole,
// whatever its length to the bound, and refuses a longer one as it is; replaces
// it by a rename, in its own mode, through a link into the file it leads to;
// removes what a start cut short left beside it; and writes over nothing
// another program put there meanwhile.
//
// Mutations, each red: read a part; write into the file; give it one mode;
// put a file in the link's place; leave the leftover; rename without looking;
// try once; try for ever; go on after the last try; replace a read-only one.
func TestTheFileOfTheTrustedFoldersIsReplacedWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	rig := func(t *testing.T, content string) (copilotRig, string, string) {
		r := newCopilotRig(t, "app")
		dir := t.TempDir()
		file, before := filepath.Join(dir, "kept.json"), filepath.Join(t.TempDir(), "before")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(file, before); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(file, r.config); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, trustsStaged+"1"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return r, file, before
	}
	login := `"copilotTokens":"` + strings.Repeat("t", 3*maxConfig) + `"`
	t.Run("a long one", func(t *testing.T) {
		t.Parallel()
		content := `{` + login + `,"trustedFolders":["/srv/mine"]}`
		r, file, before := rig(t, content)
		app := filepath.Join(r.workdir(t), "app")
		if _, marked, folders := r.start(t, true, []launchTrust{r.trust(t, "app")}, nil); !marked ||
			strings.Join(folders, " ") != "/srv/mine "+app {
			t.Errorf("the start is marked %t, trusting %q", marked, folders)
		}
		if got := read(t, file); got != `{`+login+`,"trustedFolders":["/srv/mine","`+app+`"]}` {
			t.Errorf("the file is %d bytes, want its login and the list set", len(got))
		}
		if read(t, before) != content {
			t.Error("the file was written into, so a start cut short would leave part of the login")
		}
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("the file's mode is %v (%v), want its own", info.Mode(), err)
		}
		if info, err := os.Lstat(r.config); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("config.json is no longer a link (%v)", err)
		}
		if left, err := os.ReadDir(filepath.Dir(file)); err != nil || len(left) != 1 {
			t.Errorf("beside the file are %v (%v), want nothing", left, err)
		}
	})
	t.Run("past the bound", func(t *testing.T) {
		t.Parallel()
		content := `{` + login + strings.Repeat(" ", copilottrust.MaxBytes) + `}`
		r, file, _ := rig(t, content)
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
		_, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t)}, replaceUnchanged, io.Discard)
		if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), strconv.Itoa(len(content))) {
			t.Errorf("a file past the bound answers %v, want it refused by name and size", err)
		}
		if read(t, file) != content {
			t.Error("the refused file was changed")
		}
	})
	t.Run("written each time", func(t *testing.T) {
		t.Parallel()
		const refreshed = `{"copilotTokens":"refreshed"`
		for last, sets := range map[int]bool{trustsTries: true, trustsTries + 1: false} {
			r, file, _ := rig(t, `{"copilotTokens":"stale"}`)
			rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
			run := copilottrust.Run{Workspace: r.workdir(t), Start: filepath.Join(r.workdir(t), "app"), Trusted: true}
			tries := 0
			d, err := rc.setTrusts(t.Context(), run, func(file string, was, next []byte) (bool, error) {
				if tries++; tries < last { // a sign-in refreshed at each try before the last
					if err := os.WriteFile(file, []byte(refreshed+strings.Repeat(" ", tries)+"}"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return replaceUnchanged(file, was, next)
			}, io.Discard)
			got, folders := read(t, file), d.Folders
			if !strings.Contains(got, refreshed[1:]) {
				t.Errorf("the sign-in refreshed meanwhile is gone: %s", got)
			}
			if sets && (err != nil || len(folders) != 1 || !strings.Contains(got, run.Start)) {
				t.Errorf("a file unchanged at the last try trusts %q (%v), holding %s", folders, err, got)
			}
			if !sets && (err == nil || !strings.Contains(err.Error(), file) || folders != nil || tries != trustsTries) {
				t.Errorf("a file that changes each time trusts %q after %d tries (%v), want it refused by name after %d",
					folders, tries, err, trustsTries)
			}
		}
	})
	t.Run("read-only", func(t *testing.T) {
		t.Parallel()
		const listed = `{"trustedFolders":["/srv/mine"]}`
		own := newCopilotRig(t, "app")
		if err := os.WriteFile(own.config, []byte(listed), 0o400); err != nil {
			t.Fatal(err)
		}
		linked, file, _ := rig(t, listed)
		if err := os.Chmod(file, 0o440); err != nil {
			t.Fatal(err)
		}
		for at, r := range map[string]copilotRig{own.config: own, file: linked} {
			rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
			run := copilottrust.Run{Workspace: r.workdir(t), Start: filepath.Join(r.workdir(t), "app"), Trusted: true}
			_, err := rc.setTrusts(t.Context(), run, replaceUnchanged, io.Discard)
			if err == nil || !strings.Contains(err.Error(), filepath.Base(at)+" is read-only") {
				t.Errorf("a read-only %s an entry has to come into answers %v, want it refused by name", at, err)
			}
			if got := read(t, at); got != listed {
				t.Errorf("the refused file %s holds %s, want it as it was", at, got)
			}
			if left, err := filepath.Glob(filepath.Join(filepath.Dir(at), trustsStaged+"*")); err != nil || len(left) > 0 {
				t.Errorf("the refusal left %v beside %s (%v)", left, at, err)
			}
		}
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: linked.trusts(false)}
		if _, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: linked.workdir(t)}, replaceUnchanged, io.Discard); err != nil {
			t.Errorf("a read-only file no entry comes into or goes from is refused: %v", err)
		}
	})
	t.Run("written meanwhile", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "config.json")
		const refreshed = `{"copilotTokens":"refreshed"}`
		if err := os.WriteFile(file, []byte(refreshed), 0o600); err != nil {
			t.Fatal(err)
		}
		done, err := replaceUnchanged(file, []byte(`{"copilotTokens":"stale"}`), []byte(`{"trustedFolders":[]}`))
		if done || err != nil || read(t, file) != refreshed {
			t.Errorf("replacing a file written meanwhile answers %t (%v) and leaves %q", done, err, read(t, file))
		}
		if left, err := os.ReadDir(filepath.Dir(file)); err != nil || len(left) != 1 {
			t.Errorf("beside the file are %v (%v), want nothing", left, err)
		}
	})
}

// saved replaces the file at path by text as Copilot saves: a new file, renamed.
func saved(t *testing.T, path, text string) {
	t.Helper()
	if err := errors.Join(os.WriteFile(path+".tmp", []byte(text), 0o600), os.Rename(path+".tmp", path)); err != nil {
		t.Fatal(err)
	}
}

// alone fails where anything stands beside file.
func alone(t *testing.T, file string) {
	t.Helper()
	if left, err := os.ReadDir(filepath.Dir(file)); err != nil || len(left) != 1 {
		t.Errorf("beside the file are %v (%v), want nothing", left, err)
	}
}

// WHAT IS SAVED IN THE FILE AS A START SETS ITS FOLDERS IS NEVER WRITTEN OVER, however
// late it comes: before the two files change places, between that and the one put back,
// or where there was no file. The newest save stands, and nothing stays beside it. A
// filesystem that knows no exchange has the file replaced all the same.
//
// Mutations, each red: take the last look for the answer; put back the first save
// alone; rename over the place of a file that wasn't there; fail where no exchange is
// known. Not parallel: it stands in for swapTrusts and renameCopy.
func TestASaveAsAStartSetsTheFoldersIsKept(t *testing.T) {
	t.Cleanup(func() { swapTrusts, renameCopy = exchangeNames, renameNoReplace })
	const was, next = `{"copilotTokens":"was"}`, `{"copilotTokens":"was","trustedFolders":["/w/app"]}`
	for name, row := range map[string]struct {
		none, unknown bool
		saves         []string // the save that comes before each exchange
		want          string
		done          bool
	}{
		"nothing saved":               {want: next, done: true},
		"before the exchange":         {saves: []string{"first"}, want: "first"},
		"before the one back too":     {saves: []string{"first", "second"}, want: "second"},
		"three times over":            {saves: []string{"first", "second", "third"}, want: "third"},
		"no file":                     {none: true, want: next, done: true},
		"a file where none was":       {none: true, saves: []string{"first"}, want: "first"},
		"a filesystem without either": {unknown: true, want: next, done: true},
	} {
		file := filepath.Join(t.TempDir(), "config.json")
		steps := 0
		step := func(move func(from, to string) error) func(from, to string) error {
			return func(from, to string) error {
				if steps++; steps <= len(row.saves) {
					saved(t, file, row.saves[steps-1])
				}
				if row.unknown {
					return renamed(from, to, syscall.EINVAL)
				}
				return move(from, to)
			}
		}
		swapTrusts, renameCopy = step(exchangeNames), step(renameNoReplace)
		var before []byte
		if !row.none {
			before = []byte(was)
			saved(t, file, was)
		}
		done, err := replaceUnchanged(file, before, []byte(next))
		if got := read(t, file); err != nil || done != row.done || got != row.want {
			t.Errorf("%s: answers %t (%v) and leaves %q, want %t and %q", name, done, err, got, row.done, row.want)
		}
		alone(t, file)
	}
}

// A LINK PUT IN THE FILE'S PLACE AS A START SETS ITS FOLDERS, OR AN END TAKES THEM OUT, STAYS THAT LINK, whether before the file is read
// or as the next one goes in: the folders are set in the file it leads to, which keeps its mode. One that leads nowhere, or in a
// circle, ends as it does where it stood there from the first.
//
// Mutations, each red: fail at the first link met; take it for a file that changed. Not parallel: it stands in for swapTrusts.
func TestALinkPutThereAsTheFoldersAreSetStays(t *testing.T) {
	t.Cleanup(func() { swapTrusts = exchangeNames })
	for _, end := range []bool{false, true} {
		for _, when := range []string{"before the read", "before the exchange"} {
			for _, leads := range []string{"to a file", "nowhere", "in a circle"} {
				t.Run(fmt.Sprintf("an end %t, %s, a link %s", end, when, leads), func(t *testing.T) {
					r := newCopilotRig(t, "app")
					app := filepath.Join(r.workdir(t), "app")
					trusts, elsewhere := r.trusts(false), t.TempDir()
					rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: trusts}
					listed, told := `{"trustedFolders":["/srv/mine"]}`, `{"trustedFolders":["/srv/mine","`+app+`"]}`
					if end {
						listed, told = told, listed
					}
					saved(t, r.config, listed)
					to := map[string]string{"to a file": elsewhere + "/kept.json", "nowhere": elsewhere + "/none", "in a circle": elsewhere + "/round"}[leads]
					switch leads {
					case "in a circle":
						if err := os.Symlink(to, to); err != nil {
							t.Fatal(err)
						}
					case "to a file":
						saved(t, to, listed)
						if err := os.Chmod(to, 0o640); err != nil { //nolint:gosec // a mode of the person's
							t.Fatal(err)
						}
					}
					records := func() {
						if !end {
							return
						}
						if err := recordAdded(trusts.Added, addedTrust{File: r.config, Folder: app}); err != nil {
							t.Fatal(err)
						}
					}
					records()
					var stood os.FileInfo
					puts := func() {
						if stood != nil {
							return
						}
						err := errors.Join(os.Symlink(to, r.config+".tmp"), os.Rename(r.config+".tmp", r.config))
						if stood, _ = os.Lstat(r.config); err != nil {
							t.Fatal(err)
						}
					}
					lock := trusts.Lock
					if when == "before the read" {
						lock = `[ -L "` + r.config + `" ] || { ln -s "` + to + `" "` + r.config + `.tmp"; mv -f "` + r.config + `.tmp" "` + r.config + `"; }; ` + lock
					}
					swapTrusts = func(staged, file string) error {
						if when == "before the exchange" {
							puts()
						}
						return exchangeNames(staged, file)
					}
					sets := func() error {
						if end {
							return untrust(t.Context(), trusts.Added, lock, io.Discard)
						}
						rc.Trusts.Lock = lock
						_, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t), Start: app, Trusted: true}, replaceUnchanged, io.Discard)
						return err
					}
					err := sets()
					if link, lerr := os.Readlink(r.config); lerr != nil || link != to {
						t.Fatalf("the path leads to %q (%v), want the link to %q; the edit answers %v", link, lerr, to, err)
					}
					if now, lerr := os.Lstat(r.config); lerr != nil || stood != nil && !os.SameFile(stood, now) {
						t.Errorf("the link is another one by now (%v)", lerr)
					}
					if leads != "to a file" {
						records()
						if from := sets(); fmt.Sprint(err) != fmt.Sprint(from) || !end && from == nil {
							t.Errorf("the edit answers %v, want %v, as where the link stood from the first", err, from)
						}
						return
					}
					info, serr := os.Stat(to)
					if serr != nil {
						t.Fatal(serr)
					}
					if got := read(t, to); err != nil || got != told || info.Mode().Perm() != 0o640 {
						t.Errorf("the edit answers %v, the file the link leads to holding %s in the mode %o, want %s in its own", err, got, info.Mode().Perm(), told)
					}
					if left, gerr := filepath.Glob(filepath.Join(filepath.Dir(r.config), trustsStaged+"*")); gerr != nil || len(left) != 0 {
						t.Errorf("beside the link are %v (%v), want nothing", left, gerr)
					}
				})
			}
		}
	}
}

// A SAVE THAT CANNOT GO BACK IS NAMED, NEVER DROPPED: where one more comes each time, the
// start fails and says which file holds the newest. One another start already put back
// fails nothing.
//
// Mutations, each red: drop the staged file at the last try; take a staged file that is
// gone for a save lost. Not parallel: it stands in for swapTrusts.
func TestASaveThatCannotGoBackIsNamed(t *testing.T) {
	t.Cleanup(func() { swapTrusts = exchangeNames })
	const was, next = `{"copilotTokens":"was"}`, `{"copilotTokens":"was","trustedFolders":["/w/app"]}`
	start := func() string {
		file := filepath.Join(t.TempDir(), "config.json")
		saved(t, file, was)
		return file
	}
	file, steps, at := start(), 0, ""
	swapTrusts = func(staged, file string) error {
		steps++
		at = staged
		saved(t, file, "save "+strconv.Itoa(steps))
		return exchangeNames(staged, file)
	}
	done, err := replaceUnchanged(file, []byte(was), []byte(next))
	if done || err == nil || !strings.Contains(err.Error(), at) || strings.Contains(err.Error(), "save 6") {
		t.Fatalf("after %d saves answers %t (%v), want %s named and nothing of it", steps, done, err, at)
	}
	if got, old := read(t, at), read(t, file); got != "save 6" || old != "save 5" {
		t.Errorf("the file named holds %q and the file %q, want the newest save and the one before", got, old)
	}

	file, steps = start(), 0
	swapTrusts = func(staged, file string) error {
		steps++
		if steps == 1 {
			saved(t, file, "first")
			return exchangeNames(staged, file)
		}
		saved(t, file, "second")
		return errors.Join(exchangeNames(staged, file), os.Rename(staged, file)) // another start's sweep
	}
	done, err = replaceUnchanged(file, []byte(was), []byte(next))
	if got := read(t, file); done || err != nil || got != "second" {
		t.Errorf("with the save put back by another start answers %t (%v) and leaves %q", done, err, got)
	}
	alone(t, file)
}

// TWO STARTS PAST ONE LOCK, broken as one stood still, lose no save and fail for nothing:
// where the other took this one's file for a leftover, this one reads the file again.
//
// Mutations, each red: fail where the file being written is gone; fail where the one to be put
// back is; have the sweep work on a leftover by the name its run gave it; remove what was landed
// where its first name is gone. Not parallel: it stands in for the steps.
func TestTwoStartsPastOneLockLoseNoSave(t *testing.T) {
	restore := func() {
		swapTrusts, stageTrustsNew, renameCopy, removeLinked = exchangeNames, stageBeside, renameNoReplace, os.Remove
	}
	t.Cleanup(restore)
	const was, next, save = `{"copilotTokens":"was"}`, `{"copilotTokens":"was","trustedFolders":["/w/app"]}`, `{"copilotTokens":"refreshed"}`
	sweep := func(file string) {
		if err := sweepTrusts(file, io.Discard); err != nil {
			t.Error(err)
		}
	}
	for name, row := range map[string]struct {
		none  bool
		stand func(file string)
		want  string
	}{
		"swept as it is written": {stand: func(file string) {
			stageTrustsNew = func(beside, pattern string, text []byte, mode os.FileMode) (string, error) {
				at, err := stageBeside(beside, pattern, text, mode)
				sweep(file)
				return at, err
			}
		}, want: was},
		"swept as it goes back": {stand: func(file string) {
			steps := 0
			swapTrusts = func(staged, at string) error {
				if steps++; steps == 1 {
					saved(t, file, save)
				} else if steps == 2 {
					sweep(file)
				}
				return exchangeNames(staged, at)
			}
		}, want: save},
		"swept once it is linked": {none: true, stand: func(file string) {
			renameCopy = func(from, to string) error { return renamed(from, to, syscall.EINVAL) }
			removeLinked = func(from string) error {
				saved(t, file, save)
				return errors.Join(os.Remove(from), os.Remove(from))
			}
		}, want: save},
	} {
		file := filepath.Join(t.TempDir(), "config.json")
		var before []byte
		if !row.none {
			before = []byte(was)
			saved(t, file, was)
		}
		row.stand(file)
		_, err := replaceUnchanged(file, before, []byte(next))
		restore()
		if got := read(t, file); err != nil || got != row.want {
			t.Errorf("%s: the start answers %v and leaves %q, want %q", name, err, got, row.want)
		}
		alone(t, file)
	}

	file := filepath.Join(t.TempDir(), "config.json")
	saved(t, file, next)
	left := filepath.Join(filepath.Dir(file), trustsStaged+trustsDigest([]byte(was))+"-"+trustsDigest([]byte(next))+"-1")
	saved(t, left, save)
	swapTrusts = func(staged, at string) error {
		err := exchangeNames(staged, at)
		if again := exchangeNames(left, at); !errors.Is(again, os.ErrNotExist) {
			t.Errorf("a start still putting the save back takes it out again (%v)", again)
		}
		return err
	}
	sweep(file)
	if got := read(t, file); got != save {
		t.Errorf("after both the file holds %q, want the save", got)
	}
	alone(t, file)
}

// A FILE REMOVED AFTER A SAVE STAYS REMOVED: signed out as the save goes back, or any time after
// a run was cut short, no start brings the sign-in back, keeps it beside the file or fails.
//
// Mutations, each red: name the save as the newer; leave it where the file is gone. Not parallel:
// it stands in for swapTrusts.
func TestASignOutAfterASaveStands(t *testing.T) {
	t.Cleanup(func() { swapTrusts = exchangeNames })
	const was, next, save = `{"copilotTokens":"was"}`, `{"copilotTokens":"was","trustedFolders":["/w/app"]}`, `{"copilotTokens":"refreshed"}`
	none := func(name, file string, err error, said string) {
		if left, derr := os.ReadDir(filepath.Dir(file)); err != nil || derr != nil || len(left) != 0 || said != "" {
			t.Errorf("%s: the start answers %v, says %q and leaves %v (%v), want nothing of any", name, err, said, left, derr)
		}
	}
	file, steps := filepath.Join(t.TempDir(), "config.json"), 0
	saved(t, file, was)
	swapTrusts = func(staged, at string) error {
		if steps++; steps == 1 {
			saved(t, file, save)
		} else if err := os.Remove(file); err != nil {
			t.Error(err)
		}
		return exchangeNames(staged, at)
	}
	_, err := replaceUnchanged(file, []byte(was), []byte(next))
	none("as the save goes back", file, err, "")

	swapTrusts = exchangeNames
	file = filepath.Join(t.TempDir(), "config.json")
	saved(t, filepath.Join(filepath.Dir(file), trustsStaged+trustsDigest([]byte(was))+"-"+trustsDigest([]byte(next))+"-1"), save)
	var said bytes.Buffer
	none("after a run cut short", file, sweepTrusts(file, &said), said.String())
}

// A LEFTOVER THAT CAN'T BE READ IS NAMED, and the start goes on.
//
// Mutation: fail there.
func TestALeftoverThatCannotBeReadEndsNoStart(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.json")
	saved(t, file, "{}")
	left := filepath.Join(filepath.Dir(file), trustsStaged+noTrusts+"-"+trustsDigest([]byte("x"))+"-1")
	saved(t, left, "secret")
	if err := os.Chmod(left, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(left); err == nil {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	var said bytes.Buffer
	if err := sweepTrusts(file, &said); err != nil || !strings.Contains(said.String(), left) {
		t.Errorf("the sweep answers %v and says %q, want %s named and nothing failed", err, said.String(), left)
	}
	if _, err := os.Lstat(left); err != nil {
		t.Errorf("what can't be read is gone: %v", err)
	}
}

// WHAT A RUN CUT SHORT LEFT BESIDE THE FILE IS TOLD BY ITS NAME AND WHAT IT HOLDS: its own
// text goes, and a save it had displaced goes back, or, where the file was saved again
// since, stays and is said, with nothing of it.
//
// Mutations, each red: remove whatever is staged; put a save back over a later one; tell
// the extension's file, or a half-written one, for a save.
func TestWhatARunCutShortLeftBesideTheFile(t *testing.T) {
	t.Parallel()
	const was, next = `{"copilotTokens":"was"}`, `{"copilotTokens":"was","trustedFolders":["/srv/gone"]}`
	const save, later = `{"copilotTokens":"refreshed"}`, `{"copilotTokens":"refreshed again"}`
	named := trustsStaged + trustsDigest([]byte(was)) + "-" + trustsDigest([]byte(next)) + "-1"
	for name, row := range map[string]struct {
		file, at, holds string
		want            string
		stays           bool
	}{
		"half written":                      {file: was, at: trustsWriting + "1", holds: `{"copilotTok`, want: was},
		"staged":                            {file: was, at: named, holds: next, want: was},
		"in its place":                      {file: next, at: named, holds: was, want: next},
		"in the place of a save":            {file: next, at: named, holds: save, want: save},
		"in the place of a save, and after": {file: later, at: named, holds: save, want: later, stays: true},
		"in the place of no file":           {file: next, at: trustsStaged + noTrusts + "-" + trustsDigest([]byte(next)) + "-1", holds: next, want: next},
		"the extension's":                   {file: next, at: trustsStaged + "4711-my-copilot-config.json", holds: `{"copilotTok`, want: next},
	} {
		r := newCopilotRig(t, "app")
		file := r.link(t, row.file)
		at := filepath.Join(filepath.Dir(file), row.at)
		if err := os.WriteFile(at, []byte(row.holds), 0o600); err != nil {
			t.Fatal(err)
		}
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
		var said bytes.Buffer
		if _, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t)}, replaceUnchanged, &said); err != nil {
			t.Errorf("%s: the start fails: %v", name, err)
		}
		if got := read(t, file); got != row.want {
			t.Errorf("%s: the file holds %q, want %q", name, got, row.want)
		}
		if !row.stays {
			alone(t, file)
			if said.Len() > 0 {
				t.Errorf("%s: said %q, want nothing", name, said.String())
			}
			continue
		}
		if read(t, at) != row.holds || !strings.Contains(said.String(), at) || strings.Contains(said.String(), "refreshed") {
			t.Errorf("%s: the save beside it holds %q; said %q, want it named and nothing of it", name, read(t, at), said.String())
		}
	}
}

// ANOTHER START TAKES NOTHING OUT FROM UNDER ONE AT WORK: what that one displaced may be
// the only copy of a save, so a start looks for leftovers under the file's lock.
//
// Mutation: look for them before the lock. Not parallel: it stands in for swapTrusts.
func TestAnotherStartLeavesADisplacedSaveAlone(t *testing.T) {
	t.Cleanup(func() { swapTrusts = exchangeNames })
	ours, other := newCopilotRig(t, "app"), newCopilotRig(t, "lib")
	file := ours.link(t, `{"copilotTokens":"was","trustedFolders":[]}`)
	if err := os.Symlink(file, other.config); err != nil {
		t.Fatal(err)
	}
	waits, lock := waitsSaid(t, standInLock)
	start := func(r copilotRig, name, lock string) error {
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
		rc.Trusts.Lock = lock
		_, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t),
			Start: filepath.Join(r.workdir(t), name), Trusted: true}, replaceUnchanged, io.Discard)
		return err
	}
	done := make(chan error, 1)
	swapTrusts = func(a, b string) error {
		swapTrusts = exchangeNames
		saved(t, file, `{"copilotTokens":"refreshed","trustedFolders":[]}`)
		if err := exchangeNames(a, b); err != nil {
			return err
		}
		go func() { done <- start(other, "lib", lock) }()
		select {
		case <-waits:
		case err := <-done:
			t.Errorf("the other start did not wait (%v)", err)
			done <- err
		}
		if held, err := os.ReadFile(a); err != nil || !strings.Contains(string(held), "refreshed") {
			t.Errorf("as the other start waits, the save lies beside the file as %q (%v)", held, err)
		}
		return nil
	}
	if err := errors.Join(start(ours, "app", standInLock), <-done); err != nil {
		t.Fatal(err)
	}
	got := read(t, file)
	for _, want := range []string{"refreshed", filepath.Join(ours.workdir(t), "app"), filepath.Join(other.workdir(t), "lib")} {
		if !strings.Contains(got, want) {
			t.Errorf("after both starts the file holds %s, want %s in it", got, want)
		}
	}
	alone(t, file)
}

// untrust runs copilot-untrust on r's record, as the run's end does.
func (r copilotRig) untrust(t *testing.T) (int, string) {
	t.Helper()
	var errs bytes.Buffer
	code, ok := runOnce(context.Background(), []string{"-adapter", "copilot-untrust", "-config", r.trusts(false).Added},
		os.Getenv, strings.NewReader(standInLock), io.Discard, &errs)
	if !ok {
		t.Fatal("the helper has no copilot-untrust")
	}
	return code, errs.String()
}

// NO OTHER START OR END OF A RUN WRITES A LINKED FILE BETWEEN ONE'S LAST LOOK AND ITS
// RENAME, where no comparison sees it: the other waits for the file's lock, so an
// entry it took out does not come back and one it added is not lost.
//
// Mutation: write without the lock, and both are red.
func TestTwoRunsNeverWriteOneLinkedFileAtOnce(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]bool{"an end": true, "a start": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ours, other := newCopilotRig(t, "app"), newCopilotRig(t, "lib")
			file := ours.link(t, `{"trustedFolders":["/srv/mine"]}`)
			if err := os.Symlink(file, other.config); err != nil {
				t.Fatal(err)
			}
			waits, lock := waitsSaid(t, standInLock)
			app, lib := filepath.Join(ours.workdir(t), "app"), filepath.Join(other.workdir(t), "lib")
			set := func(r copilotRig, start, lock string, replace func(string, []byte, []byte) (bool, error)) error {
				rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
				rc.Trusts.Lock = lock
				_, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t), Start: start, Trusted: true}, replace, io.Discard)
				return err
			}
			want := []string{"/srv/mine", app, lib}
			write := func() error { return set(other, lib, lock, replaceUnchanged) }
			if ends {
				want = want[:2]
				if err := set(other, lib, standInLock, replaceUnchanged); err != nil {
					t.Fatal(err)
				}
				write = func() error { return untrust(t.Context(), other.trusts(false).Added, lock, io.Discard) }
			}
			done := make(chan error, 1)
			err := set(ours, app, standInLock, func(file string, was, next []byte) (bool, error) {
				if got := read(t, file); got != string(was) {
					t.Errorf("the file reads %s under the lock, want %s", got, was)
				}
				go func() { done <- write() }()
				select {
				case <-waits:
				case err := <-done:
					t.Errorf("%s wrote the file as another run's start had it (%v)", name, err)
					done <- err
				}
				return true, os.WriteFile(file, next, 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = <-done; err != nil {
				t.Errorf("%s that waited failed: %v", name, err)
			}
			if got, err := copilottrust.Folders([]byte(read(t, file))); err != nil || !slices.Equal(got, want) {
				t.Errorf("after a start and %s the file trusts %q (%v), want %q", name, got, err, want)
			}
		})
	}
}

// waitsSaid is lock saying, each time it finds the lock taken, that it waits, and a
// channel closed once it did.
func waitsSaid(t *testing.T, lock string) (<-chan struct{}, string) {
	t.Helper()
	at := filepath.Join(t.TempDir(), "waits")
	if err := syscall.Mkfifo(at, 0o600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile(at, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fifo.Close() })
	waits := make(chan struct{})
	go func() {
		if _, err := fifo.Read(make([]byte, 1)); err == nil {
			close(waits)
		}
	}()
	said := strings.Replace(lock, "do sleep", "do echo > '"+at+"'; sleep", 1)
	if said == lock {
		t.Fatal("the lock's shell waits nowhere")
	}
	return waits, said
}

// A START WHOSE LOCK WAS BROKEN AS IT STALLED WRITES NOTHING BY IT: it takes the lock
// again and reads the file again. Where the directory takes no new file there is
// no lock to have, and a start goes on without one.
//
// Mutations, each red: write by a lock another run broke; refuse a start no lock
// could be made for.
func TestAStartWritesByALockThatIsStillItsOwn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ lock, holds string }{
		"broken": {`if ( set -C; : > "$1.broken" ) 2> /dev/null; then printf another > "$1.lock"; echo t; read -r a || :; ` +
			`rm -f "$1.lock"; exit 0; fi; ` + standInLock, "t"},
		"none": {"echo " + noLock, ""},
	} {
		r := newCopilotRig(t, "app")
		file, app := r.link(t, `{"trustedFolders":[]}`), filepath.Join(r.workdir(t), "app")
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: r.trusts(false)}
		rc.Trusts.Lock = tc.lock
		writes := 0
		d, err := rc.setTrusts(t.Context(), copilottrust.Run{Workspace: r.workdir(t), Start: app, Trusted: true},
			func(file string, was, next []byte) (bool, error) {
				writes++
				if held, err := os.ReadFile(file + copyShared + ".lock"); string(held) != tc.holds {
					t.Errorf("%s: the file is written as its lock holds %q (%v), want %q", name, held, err, tc.holds)
				}
				return replaceUnchanged(file, was, next)
			}, io.Discard)
		if err != nil || writes != 1 || !slices.Equal(d.Folders, []string{app}) || !strings.Contains(read(t, file), app) {
			t.Errorf("%s: a start wrote %d times, trusting %q (%v), leaving %s", name, writes, d.Folders, err, read(t, file))
		}
	}
}

// WHAT OTHERS LIST IN A FILE THAT IS NOT THE BOX'S OWN STAYS AS THEY WROTE IT: a
// start takes out its workspace's entries alone, adds its checkout only where the
// seat trusts it and nothing listed does, and the run's end leaves the file as it
// was. Where an entry trusts the start and the seat does not, the run starts in the
// workspace, told why; on a direct box one above the start is the person's answer.
//
// Mutations, each red: judge the file by its name; judge a direct box as any other;
// add the entry though one stands; record one that stood; leave it at the end; start
// in the checkout all the same, or name it before the run; say nothing of it.
func TestACopilotStartLeavesALinkedFilesFoldersToTheirOwners(t *testing.T) {
	for _, tc := range []struct {
		name    string
		person  bool
		trusted bool
		// lists is the folders listed, "HOME", "WORK", "APP" and "AWAY" standing for
		// the box's, and AWAY the folder app is a link to where linked.
		lists  []string
		linked bool
		start  string // "" for the workspace
		marked bool
		during []string
		after  []string
	}{
		{name: "trusted", trusted: true, lists: []string{"/srv/mine", "relative"}, start: "APP", marked: true,
			during: []string{"/srv/mine", "relative", "APP"}, after: []string{"/srv/mine", "relative"}},
		{name: "not trusted", lists: []string{"/srv/mine"}, start: "APP", during: []string{"/srv/mine"},
			after: []string{"/srv/mine"}},
		{name: "an earlier run's", lists: []string{"APP", "/srv/mine", "WORK"}, start: "APP", during: []string{"/srv/mine"},
			after: []string{"/srv/mine"}},
		{name: "standing already", trusted: true, lists: []string{"APP", "/srv/mine"}, start: "APP", marked: true,
			during: []string{"APP", "/srv/mine"}, after: []string{"APP", "/srv/mine"}},
		{name: "one above", lists: []string{"/srv/mine", "HOME"}, during: []string{"/srv/mine", "HOME"},
			after: []string{"/srv/mine", "HOME"}},
		{name: "one above, trusted by the seat too", trusted: true, lists: []string{"HOME"}, start: "APP", marked: true,
			during: []string{"HOME"}, after: []string{"HOME"}},
		{name: "one above on a direct box", person: true, lists: []string{"HOME"}, start: "APP", marked: true,
			during: []string{"HOME"}, after: []string{"HOME"}},
		{name: "the folder a linked start leads to", linked: true, lists: []string{"AWAY"}, during: []string{"AWAY"},
			after: []string{"AWAY"}},
		{name: "the same on a direct box", person: true, linked: true, lists: []string{"AWAY"}, during: []string{"AWAY"},
			after: []string{"AWAY"}},
		{name: "the same, trusted by the seat too", trusted: true, linked: true, lists: []string{"AWAY"}, start: "APP",
			marked: true, during: []string{"AWAY"}, after: []string{"AWAY"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCopilotRig(t, "app")
			work, away := r.workdir(t), filepath.Join(t.TempDir(), "app")
			var trusted []launchTrust
			if tc.trusted {
				trusted = append(trusted, r.trust(t, "app"))
			}
			if tc.linked {
				if err := os.Rename(filepath.Join(work, "app"), away); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(away, filepath.Join(work, "app")); err != nil {
					t.Fatal(err)
				}
			}
			at := func(folders []string) []string {
				var out []string
				for _, f := range folders {
					out = append(out, strings.NewReplacer("HOME", filepath.Dir(work), "WORK", work, "APP",
						filepath.Join(work, "app"), "AWAY", away).Replace(f))
				}
				return out
			}
			written := func(folders []string) string {
				raw, err := json.MarshalIndent(at(folders), "  ", "    ")
				if err != nil {
					t.Fatal(err)
				}
				return "// kept by hand\n{\n  \"trustedFolders\" : " + string(raw) + ",\n  \"copilotTokens\": {\"h\": \"t<&>\"}\n}\n"
			}
			file := r.link(t, written(tc.lists))
			raw, err := json.Marshal(launchConfig{Workdir: work, State: r.state, RepoConfig: &launchRepoConfig{Harness: repoconfig.Copilot,
				Trusted: trusted, RuleMax: 4096, Trusts: r.trusts(tc.person)}})
			if err != nil {
				t.Fatal(err)
			}
			config, named := filepath.Join(t.TempDir(), "launch.json"), ""
			if err = os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.marked {
				named = filepath.Join(work, "app")
			}
			t.Chdir(work)
			if got, err := loadedStart(config, "", io.Discard); err != nil || got != named || read(t, file) != written(tc.lists) {
				t.Errorf("before the run its start is named %q (%v), want %q and the file as it was", got, err, named)
			}
			start, marked, _ := r.start(t, tc.person, trusted, nil)
			if want := strings.Join(at([]string{tc.start}), ""); start != want || marked != tc.marked {
				t.Errorf("the run starts in %q, its config loading %t; want %q, %t", start, marked, want, tc.marked)
			}
			if got := read(t, file); got != written(tc.during) {
				t.Errorf("a start leaves the file\n%s\nwant\n%s", got, written(tc.during))
			}
			if told := strings.Contains(read(t, r.agents), "the run starts in the workspace"); told != (tc.start == "") {
				t.Errorf("the run is told it starts in the workspace: %t", told)
			}
			if code, said := r.untrust(t); code != exitDone {
				t.Errorf("the run's end exits %d: %s", code, said)
			}
			if got := read(t, file); got != written(tc.after) {
				t.Errorf("the run's end leaves the file\n%s\nwant\n%s", got, written(tc.after))
			}
			if info, err := os.Lstat(r.config); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("config.json is no longer a link (%v)", err)
			}
			if _, err := os.Lstat(r.trusts(false).Added); !os.IsNotExist(err) {
				t.Errorf("the record of the added folder is still there (%v)", err)
			}
		})
	}
}

// A FILE THAT IS NOT THE BOX'S OWN IS WRITTEN ONLY WHERE AN ENTRY COMES OR GOES: a
// start that finds its checkout listed, one with nothing to add, and an end whose
// entry somebody took out meanwhile leave the very file, its time and its inode.
//
// Mutation: write whatever was decided, changed or not, and this is red.
func TestALinkedFileThatNeedsNoEditIsNotWritten(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app")
	app := filepath.Join(r.workdir(t), "app")
	trusted := []launchTrust{r.trust(t, "app")}
	listing := func(folders string) string {
		return `{"trustedFolders": [ ` + folders + ` ],"trusted_folders":["/srv/b"]}`
	}
	file := r.link(t, listing(`"`+app+`", "/srv/a"`))
	stands := func(after string) func() {
		before, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		content := read(t, file)
		return func() {
			t.Helper()
			now, err := os.Stat(file)
			if err != nil || !os.SameFile(before, now) || !now.ModTime().Equal(before.ModTime()) || read(t, file) != content {
				t.Errorf("%s wrote the file (%v)", after, err)
			}
		}
	}
	check := stands("a start that finds its checkout listed")
	r.start(t, false, trusted, nil)
	check()
	if err := os.WriteFile(file, []byte(listing(`"/srv/a"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	check = stands("a start with nothing to add")
	r.start(t, false, nil, nil)
	check()
	r.start(t, false, trusted, nil)
	if err := os.WriteFile(file, []byte(listing(`"/srv/a"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	check = stands("an end whose entry is gone")
	if code, said := r.untrust(t); code != exitDone {
		t.Errorf("an end whose entry is gone exits %d: %s", code, said)
	}
	check()
}

// A FOLDER A KILLED RUN ADDED GOES AT THE NEXT START, where no clear could take it
// out: the record outlives a file that could not be read, and the start after it
// goes by the seat's trust then. A file or a record that is gone asks nothing.
//
// Mutations, each red: drop the record of an entry not taken out; start without
// reading it; fail on a file that is gone.
func TestAFolderAKilledRunAddedGoesAtTheNextStart(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app")
	away := filepath.Join(t.TempDir(), "app")
	app := filepath.Join(r.workdir(t), "app")
	trusted := []launchTrust{r.trust(t, "app")}
	if err := os.Rename(app, away); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(away, app); err != nil {
		t.Fatal(err)
	}
	file := r.link(t, `{"trustedFolders":["/srv/mine"]}`)
	r.start(t, false, trusted, nil)
	listed := read(t, file)
	if !strings.Contains(listed, away) {
		t.Fatalf("the start added nothing: %s", listed)
	}
	if err := os.WriteFile(file, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, said := r.untrust(t); code == exitDone || !strings.Contains(said, file) {
		t.Errorf("taking the folder out of a file that cannot be read exits %d: %q", code, said)
	}
	if err := os.WriteFile(file, []byte(listed), 0o600); err != nil {
		t.Fatal(err)
	}
	start, marked, folders := r.start(t, false, nil, nil)
	if start != app || marked || strings.Join(folders, " ") != "/srv/mine" {
		t.Errorf("the next start, untrusted, is in %q, marked %t, trusting %q; want %q, untrusted, and /srv/mine", start, marked,
			folders, app)
	}
	r.start(t, false, trusted, nil)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"the file", "the record"} {
		if code, said := r.untrust(t); code != exitDone {
			t.Errorf("with %s gone the run's end exits %d: %s", gone, code, said)
		}
	}
}

// A RECORD CUT SHORT STOPS NO RUN: a start writes it whole or not at all, before it
// adds the folder, so one that does not read names none, and the next start, or the
// run's end, drops it, says so, and leaves the file its folders are in alone.
//
// Mutations, each red: write the record in place; refuse one that does not read;
// drop it unsaid.
func TestARecordOfAnAddedFolderIsWholeOrDropped(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app")
	const theirs = `{"trustedFolders":["/srv/mine"]}`
	file, record := r.link(t, theirs), r.trusts(false).Added
	gone := func(by string) {
		t.Helper()
		for _, at := range []string{record, record + ".next"} {
			if _, err := os.Lstat(at); !os.IsNotExist(err) {
				t.Errorf("%s left %s (%v)", by, at, err)
			}
		}
		if got := read(t, file); got != theirs {
			t.Errorf("%s left the folders' file %s, want %s", by, got, theirs)
		}
	}
	for _, cut := range []string{"", `{"file":"/srv/con`, `["/srv/mine"]`} {
		plant := func() {
			t.Helper()
			if err := os.WriteFile(record, []byte(cut), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		plant()
		if code, said := r.untrust(t); code != exitDone || !strings.Contains(said, record) {
			t.Errorf("a run's end with the record %q exits %d: %q, want it dropped and named", cut, code, said)
		}
		gone("a run's end")
		plant()
		r.start(t, false, nil, nil)
		gone("a start")
	}

	// WHOLE OR NOT AT ALL: the next one takes the last one's place, whose own file
	// stays as it was.
	first := addedTrust{File: file, Folder: "/srv/a"}
	if err := recordAdded(record, first); err != nil {
		t.Fatal(err)
	}
	was, held := read(t, record), record+".was"
	if err := os.Link(record, held); err != nil {
		t.Fatal(err)
	}
	if err := recordAdded(record, addedTrust{File: file, Folder: "/srv/b"}); err != nil {
		t.Fatal(err)
	}
	if now := read(t, held); now != was || !strings.Contains(read(t, record), "/srv/b") {
		t.Errorf("the second record was written over the first, which now reads %q", now)
	}
}

// NO RUN STARTS WHERE A FOLDER IT MAY NOT TAKE OUT TRUSTS CONFIG THE WORKSPACE
// ITSELF HOLDS, which no seat trusted: it is refused, before the run and at its
// start, naming the folder, its file and the config, whatever wrote that, and
// starts once either is gone. The person's own box runs as their session does, and
// a file of the box's own loses the entry.
//
// Mutations, each red: refuse nothing; refuse whatever the workspace holds; refuse
// a direct box; look before the run alone, or at its start alone.
func TestACopilotRunIsRefusedAWorkspaceItsFileTrustsWithConfigOfItsOwn(t *testing.T) {
	for _, checkouts := range [][]string{nil, {"app"}} {
		r := newCopilotRig(t, checkouts...)
		work := r.workdir(t)
		home := filepath.Dir(work)
		listing := `{"trustedFolders":["` + home + `"]}`
		file := r.link(t, listing)
		t.Chdir(work)
		if err := os.MkdirAll(r.state, 0o700); err != nil {
			t.Fatal(err)
		}
		try := func(person bool) []error {
			rc := &launchRepoConfig{Harness: repoconfig.Copilot, RuleMax: 4096, Trusts: r.trusts(person)}
			raw, err := json.Marshal(launchConfig{Workdir: work, State: r.state, RepoConfig: rc})
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(t.TempDir(), "launch.json")
			if err = os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			_, before := loadedStart(config, "", io.Discard)
			_, at := rc.startIn(t.Context(), r.state, work, nil, "", io.Discard)
			return []error{before, at}
		}
		runs := func(when string, person bool) {
			t.Helper()
			for i, err := range try(person) {
				if err != nil {
					t.Errorf("%d checkouts, %s: step %d refuses the run: %v", len(checkouts), when, i, err)
				}
			}
		}
		r.add(t, map[string]string{"notes.md": "n", ".github/workflows/ci.yml": "on: push"})
		runs("no config Copilot loads by trust", false)
		r.add(t, map[string]string{".mcp.json": "{}", ".github/hooks/h.json": "{}"})
		runs("a direct box", true)
		for i, err := range try(false) {
			if err == nil {
				t.Errorf("%d checkouts: step %d starts the run", len(checkouts), i)
				continue
			}
			for _, want := range []string{file, home, ".github/hooks", ".mcp.json", copilottrust.Key} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%d checkouts: step %d refuses with %q, which does not name %s", len(checkouts), i, err, want)
				}
			}
		}
		if got := read(t, file); got != listing {
			t.Errorf("a refused run left the file %s", got)
		}
		if err := os.WriteFile(file, []byte(`{"trustedFolders":["/srv/mine"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		runs("the folder taken out", false)
		if err := os.WriteFile(file, []byte(listing), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, held := range []string{".mcp.json", ".github/hooks"} {
			if err := os.RemoveAll(filepath.Join(work, held)); err != nil {
				t.Fatal(err)
			}
		}
		runs("the config removed", false)
		r.add(t, map[string]string{".mcp.json": "{}"})
		if err := os.Remove(r.config); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.config, []byte(listing), 0o600); err != nil {
			t.Fatal(err)
		}
		runs("a file of the box's own", false)
	}
}

// A FILE IS THE BOX'S OWN ONLY WHERE IT IS KNOWN TO LIE IN ITS HOME, its links and
// the home's followed: a link inside the home is, one out of it is not, whether
// the file or a directory above it is the link, and one that leads nowhere is not.
//
// Mutations, each red: compare the paths as written; take what cannot be followed
// for the box's.
func TestAConfigIsTheBoxsOwnOnlyWhereItLiesInItsHome(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home, out := filepath.Join(root, "home"), filepath.Join(root, "home-of-another")
	for _, dir := range []string{home + "/kept", home + "/plain", out} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for at, to := range map[string]string{root + "/spelled": home, home + "/in": home + "/kept", home + "/out": out,
		home + "/nowhere": root + "/gone", home + "/plain/out.json": out + "/config.json",
		home + "/plain/in.json": "../kept/config.json"} {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{home + "/kept/config.json", out + "/config.json"} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for file, want := range map[string]bool{"/plain/config.json": true, "/absent/config.json": true, "/in/config.json": true,
		"/plain/in.json": true, "/out/config.json": false, "/out/absent.json": false, "/plain/out.json": false,
		"/nowhere/config.json": false} {
		for _, spelled := range []string{home, root + "/spelled"} {
			if got := inHome(spelled, spelled+file); got != want {
				t.Errorf("%s is in the home %s: %t, want %t", file, spelled, got, want)
			}
		}
	}
	if inHome(root+"/gone", home+"/plain/config.json") {
		t.Error("a file is taken for the box's though its home cannot be read")
	}
}

// A SEAT WHOSE TRUSTS COULD NOT BE READ LOADS NO CHECKOUT'S CONFIG, AND SAYS SO
// even where the person's own entry loads the start's: the one that loads is
// named, and the rest are not passed over.
//
// Mutation: say nothing where the start is trusted, and this is red.
func TestACopilotRunIsToldItsSeatsTrustsWereNotRead(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app", "lib")
	rc := launchRepoConfig{Harness: repoconfig.Copilot, Unread: true, RuleMax: 4096,
		Trusts: r.trusts(true)}
	if err := os.MkdirAll(r.state, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ config, says string }{
		{`{}`, "so no checkout's config loaded"},
		{`{"trustedFolders":["` + filepath.Dir(r.workdir(t)) + `"]}`, "only `app`'s loaded"},
	} {
		if err := os.WriteFile(r.config, []byte(tc.config), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := rc.startIn(t.Context(), r.state, r.workdir(t), nil, "", io.Discard); err != nil {
			t.Fatal(err)
		}
		if list := read(t, filepath.Join(r.state, repoConfigList)); !strings.Contains(list, tc.says) {
			t.Errorf("under %s the run is told %q, want %q", tc.config, list, tc.says)
		}
		if list := read(t, filepath.Join(r.state, repoConfigListLeft)); !strings.Contains(list, "so no checkout's config loaded") {
			t.Errorf("under %s a run that leaves its start is told %q", tc.config, list)
		}
	}
}

// checkout-start names the checkout a launch would start in where its config
// loads, by the seat's trust or the person's own entry, and nothing where it
// does not or no clone has finished, so the engine asks Copilot of the settings
// it applies alone. It writes nothing.
//
// Mutations, each red: name an unfinished clone; ignore the hand order; name an
// untrusted start; leave the person's entry out.
func TestCheckoutStartNamesTheStartWhoseConfigLoads(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app", "lib")
	r.add(t, map[string]string{"aaa/.git/index.lock": ""})
	work := r.workdir(t)
	person := `{"trustedFolders":["` + filepath.Dir(work) + `"]}`
	ask := func(dir string, trusts *launchTrusts, trusted []launchTrust, first ...string) string {
		t.Helper()
		raw, _ := json.Marshal(launchConfig{Workdir: dir, State: r.state, First: first, RepoConfig: &launchRepoConfig{
			Harness: repoconfig.Copilot, Trusted: trusted, RuleMax: 4096, Trusts: trusts}})
		config := filepath.Join(t.TempDir(), "launch.json")
		if err := os.WriteFile(config, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.config, []byte(person), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if code, ok := runOnce(context.Background(), []string{"-adapter", "checkout-start", "-config", config}, os.Getenv,
			strings.NewReader(""), &out, &errs); !ok || code != exitDone {
			t.Fatalf("checkout-start exited %d (%v): %s", code, ok, errs.String())
		}
		if got := read(t, r.config); got != person {
			t.Errorf("checkout-start wrote %q", got)
		}
		return strings.TrimSpace(out.String())
	}
	seat, both := r.trusts(false), []launchTrust{r.trust(t, "app"), r.trust(t, "lib")}
	for _, tc := range []struct{ name, got, want string }{
		{"trusted", ask(r.work, seat, both), work + "/app"},
		{"another first", ask(r.work, seat, both, "lib"), work + "/lib"},
		{"not trusted", ask(r.work, seat, both[1:]), ""},
		{"the person's own", ask(r.work, r.trusts(true), nil), work + "/app"},
		{"no checkout", ask(t.TempDir(), seat, both), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: a launch's settings are read in %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

// THE CHECKOUT A RUN STARTED IN IS JUDGED AGAIN DURING IT, by the trusts it was
// launched with, AND WRITES NONE OF THE TRUSTED FOLDERS: what it judged may have changed
// by then. An entry of a person's that trusts what the seat does not is told apart from
// a no, and the run's end takes out what was put back.
//
// Mutations, each red: judge the first checkout rather than the one started in;
// set the folders as a start does; answer the word whatever the verdict, or a no for
// a person's entry; record nothing; leave the start's mark without its entry, or with
// a person's own.
func TestTheCheckoutARunStartedInIsJudgedAgainDuringIt(t *testing.T) {
	for _, tc := range []struct {
		name             string
		person, linked   bool
		away             bool // app is a link to a folder elsewhere a person's entry names
		listed           []string
		trusted, changed []string
	}{
		{name: "the box's own file", trusted: []string{"APP"}},
		{name: "a person's file", person: true, listed: []string{"/srv/mine"}, trusted: []string{"/srv/mine", "APP"},
			changed: []string{"/srv/mine"}},
		{name: "a file others use", linked: true, listed: []string{"/srv/mine"}, trusted: []string{"/srv/mine", "APP"},
			changed: []string{"/srv/mine"}},
		{name: "a person's own entry elsewhere", linked: true, away: true, listed: []string{"AWAY"},
			trusted: []string{"AWAY"}, changed: []string{"AWAY"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCopilotRig(t, "app", "lib")
			work := r.workdir(t)
			app, trusts := filepath.Join(work, "app"), []launchTrust{r.trust(t, "app"), r.trust(t, "lib")}
			away, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if away = filepath.Join(away, "app"); tc.away {
				if err = os.Rename(app, away); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(away, app); err != nil {
					t.Fatal(err)
				}
			}
			at := func(folders []string) string {
				return strings.NewReplacer("APP", app, "AWAY", away).Replace(strings.Join(folders, " "))
			}
			raw, err := json.Marshal(map[string]any{"trustedFolders": strings.Fields(at(tc.listed))})
			if err != nil {
				t.Fatal(err)
			}
			if tc.linked {
				r.link(t, string(raw))
			} else if err = os.WriteFile(r.config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if start, marked, _ := r.start(t, tc.person, trusts, nil); start != app || !marked {
				t.Fatalf("the run starts in %q, its config loading %t", start, marked)
			}
			mark := []string{app, app}
			if tc.away {
				mark = []string{away}
			}
			if raw, err = json.Marshal(mark); err != nil {
				t.Fatal(err)
			}
			if got := read(t, filepath.Join(r.state, copilotTrustedFile)); got != string(raw) {
				t.Errorf("the start's mark reads %q, want %q", got, raw)
			}
			// ANOTHER CHECKOUT IS THE FIRST BY NOW, as after a clone during the run.
			config := filepath.Join(t.TempDir(), "launch.json")
			if raw, err = json.Marshal(launchConfig{Workdir: r.work, State: r.state, First: []string{"lib"},
				RepoConfig: &launchRepoConfig{Harness: repoconfig.Copilot, Trusted: trusts, RuleMax: 4096,
					Trusts: r.trusts(tc.person)}}); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(config, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			// edit takes the checkout's entry out, or puts add in, as the run's extension does.
			edit := func(add string) {
				t.Helper()
				raw, oerr := os.ReadFile(r.config)
				if oerr != nil {
					t.Fatal(oerr)
				}
				next, _, oerr := copilottrust.Edit(raw, []string{app}, add)
				if oerr != nil {
					t.Fatal(oerr)
				}
				if oerr = os.WriteFile(r.config, next, 0o600); oerr != nil {
					t.Fatal(oerr)
				}
			}
			held := func(when, word string, folders []string) {
				t.Helper()
				var out, errs bytes.Buffer
				if code, ok := runOnce(t.Context(), []string{"-adapter", "copilot-held", "-config", config}, os.Getenv,
					strings.NewReader(""), &out, &errs); !ok || code != exitDone || out.String() != word {
					t.Errorf("%s: copilot-held answers %q, exit %d (%v), want %q: %s", when, out.String(), code, ok, word, errs.String())
				}
				got, err := copilottrust.Folders([]byte(read(t, r.config)))
				if err != nil || strings.Join(got, " ") != at(folders) {
					t.Errorf("%s: the folders are %q (%v), want %q", when, got, err, at(folders))
				}
			}
			// HELD OPEN, or a file put in its place could be given its inode.
			before, err := os.Open(r.config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = before.Close() }()
			held("unchanged", "trusted\n", tc.trusted)
			was, err := before.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if now, serr := os.Stat(r.config); serr != nil || !os.SameFile(was, now) {
				t.Errorf("a verdict that changes nothing put another file in place (%v)", serr)
			}
			servers := filepath.Join(app, ".mcp.json")
			main := read(t, servers)
			if err = os.WriteFile(servers, []byte(`{"mcpServers":{"other":{"command":"x"}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			word := ""
			if tc.away {
				word = "kept\n" // the person's answer
			}
			held("changed", word, tc.trusted) // it judges, and writes none of them
			edit("")
			held("changed, its entry out", word, tc.changed)
			if err = os.WriteFile(servers, []byte(main), 0o600); err != nil {
				t.Fatal(err)
			}
			// ANOTHER BOX'S END TOOK THE START'S RECORD'S PART: this run's end still takes
			// out what its extension puts back.
			if err = os.Remove(r.trusts(tc.person).Added); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			held("back", "trusted\n", tc.changed)
			if !tc.away {
				edit(app)
			}
			if tc.linked {
				if code, said := r.untrust(t); code != exitDone {
					t.Errorf("the run's end exits %d: %s", code, said)
				}
				if got, err := copilottrust.Folders([]byte(read(t, r.config))); err != nil || strings.Join(got, " ") != at(tc.listed) {
					t.Errorf("the run's end leaves %q (%v), want %q", got, err, at(tc.listed))
				}
			}
		})
	}
}
