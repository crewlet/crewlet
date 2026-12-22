package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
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
	raw, err := json.Marshal(launchConfig{State: r.state, Agents: r.agents, First: first,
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
	if err = checkoutLaunch(config, r.work, strings.NewReader(""), &errs, func(string) string { return "" }); err != nil {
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
// itself (the workspace, another checkout, its home) each leave no entry the
// seat's trust does not give, and the login beside them stays. The person's
// own entry above the workspace counts on a box that is theirs.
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
		{name: "entries the run added", adds: []string{app, work, home}, start: app},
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

// WHAT COPILOT READS OF ITS START ITSELF IS NOT HANDED TOO: the start's
// instructions and the skills it lists are left to it, the ones it lists only
// where it trusts the folder handed where it does not, and every other
// checkout is handed as ever, the run told which config did not load and why.
// A start whose set is dropped is the working directory, that checkout then
// named by its line, and a session records it, so its resume starts there too.
//
// Mutations, each red: hand the start's section as well; hand no skill of an
// untrusted start; leave out the list; start in the checkout with its set
// dropped; start there on the resume.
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
	check("its instructions", read(t, r.agents), []string{"for `app` with root " + work + "/app" + copilotPointer}, nil)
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

// checkout-start names the checkout a launch would start in, and nothing where
// no clone has finished, so the engine asks Copilot of its settings there.
//
// Mutations, each red: name an unfinished clone; ignore the hand order.
func TestCheckoutStartNamesTheCheckoutALaunchStartsIn(t *testing.T) {
	r := newCopilotRig(t, "app", "lib")
	r.add(t, map[string]string{"aaa/.git/index.lock": ""})
	ask := func(dir string, first ...string) string {
		t.Helper()
		raw, _ := json.Marshal(launchConfig{State: r.state, First: first})
		config := filepath.Join(t.TempDir(), "launch.json")
		if err := os.WriteFile(config, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		var out, errs bytes.Buffer
		if code, ok := runOnce(context.Background(), []string{"-adapter", "checkout-start", "-config", config}, os.Getenv,
			strings.NewReader(""), &out, &errs); !ok || code != exitDone {
			t.Fatalf("checkout-start exited %d (%v): %s", code, ok, errs.String())
		}
		return strings.TrimSpace(out.String())
	}
	work := r.workdir(t)
	for _, tc := range []struct{ got, want string }{{ask(r.work), work + "/app"}, {ask(r.work, "lib"), work + "/lib"},
		{ask(t.TempDir()), ""}} {
		if tc.got != tc.want {
			t.Errorf("a launch starts in %q, want %q", tc.got, tc.want)
		}
	}
}
