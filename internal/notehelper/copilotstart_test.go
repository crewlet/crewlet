package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
			Trusts: &launchTrusts{File: r.config, Person: person}}, checkoutSpec: copilotSpec(r.skills)})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "launch.json")
	if err = os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	if err = checkoutLaunch(config, strings.NewReader(""), &errs, func(string) string { return "" }); err != nil {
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
	return read(t, filepath.Join(r.state, copilotStartFile)), err == nil, folders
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
				Harness: repoconfig.Copilot, Trusted: trusted, RuleMax: 4096, Trusts: &launchTrusts{File: r.config, Person: person}}})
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
// try once; try for ever; go on after the last try.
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
		rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: &launchTrusts{File: r.config}}
		_, err := rc.setTrusts(copilottrust.Run{Workspace: r.workdir(t)}, replaceUnchanged)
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
			rc := launchRepoConfig{Harness: repoconfig.Copilot, Trusts: &launchTrusts{File: r.config}}
			run := copilottrust.Run{Workspace: r.workdir(t), Start: filepath.Join(r.workdir(t), "app"), Trusted: true}
			tries := 0
			folders, err := rc.setTrusts(run, func(file string, was, next []byte) (bool, error) {
				if tries++; tries < last { // a sign-in refreshed at each try before the last
					if err := os.WriteFile(file, []byte(refreshed+strings.Repeat(" ", tries)+"}"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return replaceUnchanged(file, was, next)
			})
			got := read(t, file)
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

// A SEAT WHOSE TRUSTS COULD NOT BE READ LOADS NO CHECKOUT'S CONFIG, AND SAYS SO
// even where the person's own entry loads the start's: the one that loads is
// named, and the rest are not passed over.
//
// Mutation: say nothing where the start is trusted, and this is red.
func TestACopilotRunIsToldItsSeatsTrustsWereNotRead(t *testing.T) {
	t.Parallel()
	r := newCopilotRig(t, "app", "lib")
	rc := launchRepoConfig{Harness: repoconfig.Copilot, Unread: true, RuleMax: 4096,
		Trusts: &launchTrusts{File: r.config, Person: true}}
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
		if _, err := rc.startIn(r.state, r.workdir(t), nil, "", io.Discard); err != nil {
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
	ask := func(dir string, trusts launchTrusts, trusted []launchTrust, first ...string) string {
		t.Helper()
		trusts.File = r.config
		raw, _ := json.Marshal(launchConfig{Workdir: dir, State: r.state, First: first, RepoConfig: &launchRepoConfig{
			Harness: repoconfig.Copilot, Trusted: trusted, RuleMax: 4096, Trusts: &trusts}})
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
	seat, both := launchTrusts{}, []launchTrust{r.trust(t, "app"), r.trust(t, "lib")}
	for _, tc := range []struct{ name, got, want string }{
		{"trusted", ask(r.work, seat, both), work + "/app"},
		{"another first", ask(r.work, seat, both, "lib"), work + "/lib"},
		{"not trusted", ask(r.work, seat, both[1:]), ""},
		{"the person's own", ask(r.work, launchTrusts{Person: true}, nil), work + "/app"},
		{"no checkout", ask(t.TempDir(), seat, both), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: a launch's settings are read in %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
