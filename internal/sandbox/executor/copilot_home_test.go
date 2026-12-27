package executor_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// copilotLoadsStandIn is the `copilot` a Copilot run's row runs: it answers
// the release check and the guard's asks (its JSON listing the home's
// settings, or an empty object), then records where it started, its argv and environment,
// the MCP file its argv names, the home's settings and config, the run's
// instructions and every file under the box home as the harness starts, and
// under --experimental saves it into the home's settings, as Copilot does.
const copilotLoadsStandIn = `#!/bin/sh
` + copilotReads + `case " $* " in *" config --list --json"*) while [ "$1" != config ]; do shift; done;; esac
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; config) [ "$3" != --json ] || if [ -z "$4" ] && [ -s "$COPILOT_HOME/settings.json" ]; then printf '%s\n' "$(cat "$COPILOT_HOME/settings.json")"; else echo '{}'; fi; exit 0;; esac
s="$HOME/seen"; mkdir -p "$s"
pwd > "$s/pwd"; printf '%s\n' "$@" > "$s/argv"; env > "$s/env"
for a in "$@"; do case "$a" in @*) cat "${a#@}" > "$s/mcp";; esac; done
cat "$COPILOT_HOME/settings.json" > "$s/settings"; cat "$COPILOT_HOME/config.json" > "$s/config"
reads > "$s/instructions"
(cd "$HOME" && find . -path ./seen -prune -o -type f -print) | sort > "$s/files"
for a; do [ "$a" != --experimental ] || printf '{\n  "experimental": true\n}\n' > "$COPILOT_HOME/settings.json"; done
`

// copilotLoads is the Copilot row of TestEveryRunLoadsWhatAPersonsSessionLoads.
// The checkout it starts in, which its seat trusts, holds a repository's instructions,
// settings, hooks, extension, skills and MCP servers, and the Copilot home a
// person's own of each and more: as `copilot` starts every one is there, the
// home's settings as it has them under --experimental, its MCP file keeping its
// entries beside the run's, the notes extension beside the home's, the
// switch the run's script sets on, the added instruction and skill
// directories reaching it, the checkout trusted. A later run without notes or a cap gets its
// own extension for its checkouts, the earlier run's instructions gone.
// Mutations, each red: clear any of the home's places again; unset
// COPILOT_SKILLS_DIRS; leave that switch off; write the settings again;
// trust a directory other than the one copilot starts in.
func copilotLoads(t *testing.T) {
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	p := executor.PathsFor(box)
	home, h := box.Home(), p.CopilotHome()
	start := home + "/workspace/app"

	planted := map[string]string{
		"the repository's AGENTS.md":               start + "/AGENTS.md",
		"the repository's copilot-instructions.md": start + "/.github/copilot-instructions.md",
		"the repository's instruction file":        start + "/.github/instructions/repo.instructions.md",
		"the repository's settings":                start + "/.github/copilot/settings.json",
		"the repository's hook":                    start + "/.github/hooks/repo.json",
		"the repository's extension":               start + "/.github/extensions/repo/extension.mjs",
		"the repository's skill":                   start + "/.github/skills/repo/SKILL.md",
		"the repository's .agents skill":           start + "/.agents/skills/repo-agents/SKILL.md",
		"the repository's MCP servers":             start + "/.mcp.json",
		"the home's instruction file":              h + "/instructions/home.instructions.md",
		"the home's hook":                          h + "/hooks/home.json",
		"the home's extension":                     h + "/extensions/home/extension.mjs",
		"the home's .agents skill":                 home + "/.agents/skills/home-agents/SKILL.md",
		"the home's skill":                         h + "/skills/home/SKILL.md",
		"the home's MCP servers":                   h + "/mcp-config.json",
		"the home's agent":                         h + "/agents/home.agent.md",
		"the home's plugin":                        h + "/installed-plugins/_direct/home/plugin.json",
		"the home's language server":               h + "/lsp-config.json",
		"the home's saved provider":                h + "/providers.json",
		"an instruction directory the run names":   home + "/more/instructions/AGENTS.md",
		"a skill directory the run names":          home + "/more/skills/extra/SKILL.md",
		"the login":                                h + "/config.json",
	}
	for _, file := range planted {
		plantFile(t, file, "planted\n")
	}
	plantCopilotClone(t, start)
	trusts := copilotTrusts(t, start)
	plantFile(t, h+"/config.json", `{"copilotTokens":{"https://github.com:u":"gho_placeholder"}}`)
	plantFile(t, h+"/settings.json", `{"model":"home-model"}`)
	plantFile(t, h+"/mcp-config.json", `{"mcpServers":{"home-mcp":{"type":"local","command":"home-mcp"}}}`)

	run := func(req sandbox.RunRequest) (files []string, env map[string]string) {
		t.Helper()
		handle, err := runner.Start(t.Context(), box, req)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		awaitOver(t, runner, box, handle, time.Minute, "the stand-in only records, so the run is stuck")
		if got := strings.TrimSpace(boxFile(t, box, home+"/seen/pwd")); got != start {
			t.Fatalf("copilot started in %q, want the start directory %q:\n%s", got, start, boxFile(t, box, p.Err()))
		}
		env = map[string]string{}
		for _, line := range strings.Split(boxFile(t, box, home+"/seen/env"), "\n") {
			if name, value, ok := strings.Cut(line, "="); ok {
				env[name] = value
			}
		}
		return strings.Split(strings.TrimSpace(boxFile(t, box, home+"/seen/files")), "\n"), env
	}
	present := func(t *testing.T, files []string, place, file string) {
		t.Helper()
		if !slices.Contains(files, "."+strings.TrimPrefix(file, home)) {
			t.Errorf("%s (%s) was not there as copilot started, so the run did not load it", place, file)
		}
	}

	added := map[string]string{"COPILOT_CUSTOM_INSTRUCTIONS_DIRS": home + "/more/instructions",
		"COPILOT_SKILLS_DIRS": home + "/more/skills"}
	files, env := run(sandbox.RunRequest{Brief: "work", System: "Work well.", Env: added, RepoConfig: trusts,
		Limits: sandbox.Limits{MaxTurns: 3}, MCPServers: map[string]sandbox.MCPServer{
			"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://engine.example.com/mcp/t"}}})
	for place, file := range planted {
		t.Run(place, func(t *testing.T) { present(t, files, place, file) })
	}
	t.Run("Crewlet's own beside the home's", func(t *testing.T) {
		present(t, files, "the run's notes extension", p.CopilotExtension()+"/extension.mjs")
		present(t, files, "the run's standing instructions", p.CopilotRunInstructions())
		if got := boxFile(t, box, home+"/seen/instructions"); !strings.Contains(got, "Work well.") {
			t.Errorf("the run's instructions are %q, want its own", got)
		}
		if raw := boxFile(t, box, home+"/seen/settings"); raw != `{"model":"home-model"}` {
			t.Errorf("the home's settings as copilot started are %s, want the home's own, byte for byte", raw)
		}
		if raw := boxFile(t, box, h+"/mcp-config.json"); !strings.Contains(raw, `"home-mcp"`) {
			t.Errorf("the home's MCP servers are %s, want its own server kept", raw)
		}
		if raw := boxFile(t, box, home+"/seen/mcp"); !strings.Contains(raw, `"crewlet"`) ||
			strings.Contains(raw, "home-mcp") {
			t.Errorf("the run's own MCP file is %s, want Crewlet's server alone beside the home's", raw)
		}
		argv := strings.Split(boxFile(t, box, home+"/seen/argv"), "\n")
		if !slices.Contains(argv, "--additional-mcp-config") || slices.Contains(argv, "--enable-mcp-server") {
			t.Errorf("Crewlet's server is not added, or a person's disabling of a server is undone: %q", argv)
		}
		if !slices.Contains(argv, "--experimental") {
			t.Errorf("copilot started without --experimental, so it loads no extension: %q", argv)
		}
	})
	t.Run("the start directory trusted where Copilot reads trust", func(t *testing.T) {
		var config map[string]any
		raw := boxFile(t, box, home+"/seen/config")
		want := map[string]any{"copilotTokens": map[string]any{"https://github.com:u": "gho_placeholder"},
			"trustedFolders": []any{start}}
		if json.Unmarshal([]byte(raw), &config) != nil || !reflect.DeepEqual(config, want) {
			t.Errorf("the home's config.json as copilot started is %s, want the login trusting %s", raw, start)
		}
	})
	t.Run("the switches a person's session loads by", func(t *testing.T) {
		if got := env["GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS"]; got != "true" {
			t.Errorf("GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS = %q, want the script's true", got)
		}
		for name, want := range added {
			if name == "COPILOT_CUSTOM_INSTRUCTIONS_DIRS" {
				want += "," + executor.PathsFor(box).CopilotInstructionsDir()
			}
			if env[name] != want {
				t.Errorf("%s = %q, want the run's %q", name, env[name], want)
			}
		}
	})

	files, _ = run(sandbox.RunRequest{Brief: "work", RepoConfig: trusts})
	t.Run("a later run in the same box", func(t *testing.T) {
		// ITS OWN EXTENSION, which hands its checkouts: wired to no notes and no cap.
		if ext := boxFile(t, box, p.CopilotExtension()+"/extension.mjs"); !strings.Contains(ext, `"url":"","cap":0,`) {
			t.Errorf("the later run's extension is not its own, wired to no notes and no cap:\n%.300s", ext)
		}
		if got := boxFile(t, box, home+"/seen/instructions"); strings.Contains(got, "Work well.") {
			t.Errorf("the run's instructions still hold the earlier run's: %q", got)
		}
		for place, file := range planted {
			present(t, files, place, file)
		}
		if _, err := os.Stat(h + "/extensions/home/extension.mjs"); err != nil {
			t.Errorf("the home's extension went with the run's: %v", err)
		}
	})
}

// plantCopilotClone makes the directory at root a finished clone of
// github.com/acme/app.
func plantCopilotClone(t *testing.T, root string) {
	t.Helper()
	for rel, body := range map[string]string{"HEAD": "ref: refs/heads/main\n", "index": "DIRC",
		"refs/heads/main": strings.Repeat("0", 40) + "\n",
		"config":          "[remote \"origin\"]\n\turl = https://github.com/acme/app.git\n"} {
		plantFile(t, root+"/.git/"+rel, body)
	}
}

// copilotTrusts is a launch's read of a seat that trusts the clone at root as
// it stands ([plantCopilotClone]).
func copilotTrusts(t *testing.T, root string) *sandbox.RepoConfigLaunch {
	t.Helper()
	return &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.Copilot,
		Trusted: []sandbox.RepoConfigTrusted{{RepoKey: "git:github.com/acme/app",
			Digest: configDigest(t, repoconfig.Copilot, root)}}}}
}

// A COPILOT RUN STARTS IN ITS CHECKOUT TRUSTED ONLY WHILE ITS SEAT TRUSTS IT:
// one box's runs in turn, trusted then withdrawn, each start in the checkout,
// the second with no folder trusted, the script's own switch gone and the run
// told why its config did not load; a switch the seat's env sets reaches
// neither. The guard asks Copilot of the repository's settings where they load,
// so a trusted one that switches the bridge off refuses the run naming its
// file, and an untrusted one's stop nothing.
//
// Mutations, each red: start in the workspace; leave the first run's entry;
// set the script's switch whatever the mark; keep the seat's; ask the guard in
// the workspace; ask it whatever the trust.
func TestACopilotRunStartsInItsCheckoutTrustedOnlyWhileItsSeatTrustsIt(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	home, h := box.Home(), executor.PathsFor(box).CopilotHome()
	start := home + "/workspace/app"
	plantFile(t, start+"/.mcp.json", `{"mcpServers":{}}`)
	plantCopilotClone(t, start)
	plantFile(t, h+"/config.json", "{}")
	const own = "GITHUB_COPILOT_PROMPT_MODE_EXTENSIONS=true"
	env := map[string]string{"COPILOT_ALLOW_ALL": "true", "GITHUB_COPILOT_PROMPT_MODE_REPO_HOOKS": "true"}
	for _, tc := range []struct {
		name    string
		trusts  *sandbox.RepoConfigLaunch
		folders []string
		trusted bool
	}{
		{"trusted", copilotTrusts(t, start), []string{start}, true},
		{"withdrawn", &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.Copilot}},
			nil, false},
	} {
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Env: env, RepoConfig: tc.trusts})
		if got := strings.TrimSpace(boxFile(t, box, home+"/seen/pwd")); got != start {
			t.Errorf("%s: copilot started in %q, want %q", tc.name, got, start)
		}
		folders, err := copilottrust.Folders([]byte(boxFile(t, box, home+"/seen/config")))
		if err != nil || !slices.Equal(folders, tc.folders) {
			t.Errorf("%s: copilot started trusting %q (%v), want %q", tc.name, folders, err, tc.folders)
		}
		seen := "\n" + boxFile(t, box, home+"/seen/env")
		if got := strings.Contains(seen, "\n"+own+"\n"); got != tc.trusted {
			t.Errorf("%s: copilot started with %s %t, want %t", tc.name, own, got, tc.trusted)
		}
		for name := range env {
			if strings.Contains(seen, "\n"+name+"=") {
				t.Errorf("%s: copilot started with the seat's %s", tc.name, name)
			}
		}
		if told := strings.Contains(boxFile(t, box, home+"/seen/instructions"), "- `app` ("); told == tc.trusted {
			t.Errorf("%s: the run is told its checkout's config did not load %t, want %t", tc.name, told, !tc.trusted)
		}
	}

	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/copilot", strings.Replace(copilotLoadsStandIn, "#!/bin/sh\n",
		"#!/bin/sh\ncase \"$* $PWD\" in *\"--json --repo $HOME/workspace/app\") echo '{\"disabledMcpServers\":[\"crewlet\"]}'; exit 0;; esac\n", 1))
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
	_, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
		RepoConfig: copilotTrusts(t, start)})
	if err == nil || !strings.Contains(err.Error(), ".github/copilot/settings.json") {
		t.Errorf("a repository's settings switching the bridge off started the run (%v), want a refusal naming them", err)
	}
}

// THE BOX'S WORKSPACE AND GITLET ARE THE ENGINE'S TO NAME, whatever a login
// profile exports over them: the guard's Copilot and the run's hold the values
// of the launch, one of them of a home whose path holds a quote, and none of a
// name the launch does not set. So is each variable a launch names to be held
// ([sandbox.RunRequest.Held]), and no other.
//
// Mutations, each red: leave them out of the wrapper; leave them out of the
// guard; quote a value as a dotenv file does; leave a name it lacks as it is.
func TestALoginProfileDoesNotNameTheBoxsWorkspaceOrItsGitlet(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": strings.Replace(copilotLoadsStandIn,
		"#!/bin/sh\n", "#!/bin/sh\ncase \" $* \" in *\" config --list --json\"*) env > \"$HOME/guarded\";; esac\n", 1)})
	names := map[string]string{sandbox.WorkspaceVar: "/srv/o'brien's $HOME/workspace",
		sandbox.GitURLVar: "http://127.0.0.1:1/box/git", sandbox.GitAccessFileVar: "/srv/token",
		"MODEL_AT": "https://entry.example.com/v1?a='b'"}
	profile := "export TOOL_AT=/srv/profile\n"
	for name := range names {
		profile += "export " + name + "=/srv/profile\n"
	}
	plantFile(t, box.Home()+"/.profile", profile)
	for _, env := range []map[string]string{names, {sandbox.WorkspaceVar: names[sandbox.WorkspaceVar]}} {
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Env: env, Held: map[string]string{"MODEL_AT": env["MODEL_AT"]}})
		for _, file := range []string{"/guarded", "/seen/env"} {
			held := "\n" + boxFile(t, box, box.Home()+file)
			if !strings.Contains(held, "\nTOOL_AT=/srv/profile\n") {
				t.Errorf("%s lacks what the profile sets of its own", file)
			}
			for name := range names {
				if want, set := env[name]; set && !strings.Contains(held, "\n"+name+"="+want+"\n") {
					t.Errorf("%s lacks the launch's %s=%s", file, name, want)
				} else if !set && strings.Contains(held, "\n"+name+"=") {
					t.Errorf("%s holds %s, which the launch does not set", file, name)
				}
			}
		}
	}
}

// A START THE HELPER COULD NOT NAME REFUSES THE RUN WITH ITS OWN WORDS, the file
// at fault among them, whatever was written before it, never as an answer of
// Copilot's.
//
// Mutations, each red: end the guard as any failed ask; give the first line; cut
// the words to a transcript line's.
func TestARunWhoseStartCannotBeNamedIsRefusedWithTheHelpersWords(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	config := executor.PathsFor(box).CopilotHome() + "/config.json"
	plantCopilotClone(t, box.Home()+"/workspace/app")
	plantFile(t, config, "not json")
	plantFile(t, box.Home()+"/.profile", "echo 'notehelper: a notice of a checkout' >&2\n")
	_, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
	if err == nil {
		t.Fatal("a run whose start could not be named started")
	}
	for _, want := range []string{"finding the checkout the run starts in", config, "fix the file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the run is refused with %q, want it to say %q", err, want)
		}
	}
	for _, not := range []string{"asking the box's Copilot", "a notice of a checkout"} {
		if strings.Contains(err.Error(), not) {
			t.Errorf("the run is refused with %q, which says %q", err, not)
		}
	}
}

// AN ENTRY ABOVE THE WORKSPACE IS THE PERSON'S ON A DIRECT BOX ALONE: there it
// stays and trusts the start, and in any other box's copy of the file it goes,
// with the trust it gave.
//
// Mutation: tell the helper no placement, or the wrong one, and this is red.
func TestACopilotRunCountsThePersonsFoldersOnADirectBoxAlone(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	home, h := box.Home(), executor.PathsFor(box).CopilotHome()
	plantFile(t, home+"/workspace/app/.mcp.json", `{"mcpServers":{}}`)
	plantCopilotClone(t, home+"/workspace/app")
	for _, tc := range []struct {
		placement sandbox.Placement
		folders   []string
	}{{sandbox.Direct, []string{home}}, {sandbox.Container, nil}} {
		plantFile(t, h+"/config.json", `{"trustedFolders":["`+home+`"]}`)
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Placement: tc.placement,
			RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.Copilot}}})
		folders, err := copilottrust.Folders([]byte(boxFile(t, box, home+"/seen/config")))
		if err != nil || !slices.Equal(folders, tc.folders) {
			t.Errorf("%s: copilot started trusting %q (%v), want %q", tc.placement, folders, err, tc.folders)
		}
		if told := strings.Contains(boxFile(t, box, home+"/seen/instructions"), "- `app` ("); told == (tc.folders != nil) {
			t.Errorf("%s: the run is told its checkout's config did not load %t", tc.placement, told)
		}
	}
}

// A RUN TAKES OUT THE FOLDER IT ADDED TO A CONFIG.JSON LINKED OUT OF ITS HOME, and
// nothing others keep there: as Copilot starts the trusted checkout stands beside
// theirs, and the script's end leaves the file as it was, byte for byte. A run
// killed first leaves its entry to the clear, whichever harness that is for; a file
// the clear cannot read fails no launch of another harness's and keeps the
// record, so the next run here takes the entry out.
//
// Mutations, each red: tell the helper no home; take the entry out in the script
// alone, or in the clear alone; fail the clear with it; drop the record there.
func TestACopilotRunTakesOutTheFolderItAddedToALinkedConfig(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	home, p := box.Home(), executor.PathsFor(box)
	start := home + "/workspace/app"
	plantFile(t, start+"/.mcp.json", `{"mcpServers":{}}`)
	plantCopilotClone(t, start)
	file := filepath.Join(t.TempDir(), "config.json")
	const theirs = "{\n  \"trustedFolders\": [\n    \"/srv/theirs\"\n  ],\n  \"copilotTokens\": {}\n}\n"
	plantFile(t, file, theirs)
	if err := os.MkdirAll(p.CopilotHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, p.CopilotConfig()); err != nil {
		t.Fatal(err)
	}
	req := sandbox.RunRequest{Brief: "go", Placement: sandbox.Container, RepoConfig: copilotTrusts(t, start)}
	during := func() string {
		t.Helper()
		runObserved(t, runner, box, req)
		seen := boxFile(t, box, home+"/seen/config")
		folders, err := copilottrust.Folders([]byte(seen))
		if err != nil || !slices.Equal(folders, []string{"/srv/theirs", start}) {
			t.Errorf("copilot started trusting %q (%v), want theirs and %s", folders, err, start)
		}
		if got := boxFileIfAny(file); got != theirs {
			t.Errorf("the run's end leaves the linked file\n%s\nwant\n%s", got, theirs)
		}
		return seen
	}
	added := during()

	// AS A KILLED RUN LEAVES IT: its entry, the record of it, and its helper.
	record := `{"file":"` + file + `","folder":"` + start + `"}`
	plantFile(t, file, added)
	plantFile(t, p.CopilotTrustAdded(), record)
	if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("the clear: %v", err)
	}
	if got := boxFileIfAny(file); got != theirs {
		t.Errorf("the clear after a killed run leaves the linked file\n%s\nwant\n%s", got, theirs)
	}

	during() // its helper is there again
	plantFile(t, p.CopilotTrustAdded(), record)
	plantFile(t, file, "not json")
	if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
		t.Errorf("a file the clear could not read failed it: %v", err)
	}
	if got := boxFileIfAny(p.CopilotTrustAdded()); got != record {
		t.Errorf("the record of the folder still there reads %q, want %q", got, record)
	}
	plantFile(t, file, added)
	req.RepoConfig = &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.Copilot}}
	runObserved(t, runner, box, req)
	for _, at := range []string{home + "/seen/config", file} {
		if got := boxFileIfAny(at); got != theirs {
			t.Errorf("the next run leaves %s\n%s\nwant\n%s", at, got, theirs)
		}
	}
}

// A COPILOT RUN KEEPS THE PERSON'S OWN INSTRUCTIONS AND SETTINGS. Copilot
// 1.0.129 reads one copilot-instructions.md and one settings.json from its
// home: as `copilot` starts the instructions file holds the run's text with
// the person's after it, and the settings are the person's, which Copilot
// saves the run's --experimental into; once the run ends both files are the
// person's again, byte for byte, a link the person keeps one still a link,
// each read and written through it.
//
// Mutations, each red: write the run's text alone; drop the script's put-back
// or the settings' hold; put back by moving the held copy over the link; read
// a linked file as the box's own; write the run's keys into the settings.
func TestACopilotRunKeepsThePersonsOwnInstructionsAndSettings(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
	p := executor.PathsFor(box)
	const settings, own = `{"theme":"dark","experimental":false}`, "PERSON'S OWN\n"
	dotfile, dotSettings := box.Home()+"/dotfiles/copilot-instructions.md", box.Home()+"/dotfiles/copilot-settings.json"
	plantFile(t, dotSettings, settings)
	plantFile(t, dotfile, own)
	if err := os.MkdirAll(p.CopilotHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	for target, link := range map[string]string{dotfile: p.CopilotHome() + "/copilot-instructions.md", dotSettings: p.CopilotSettings()} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", System: "SEAT"})

	if got := boxFile(t, box, box.Home()+"/seen/instructions"); !strings.HasPrefix(got, own+"\n\nSEAT\n") {
		t.Errorf("copilot started with instructions %q, want the person's and the run's after them", got)
	}
	if seen := boxFile(t, box, box.Home()+"/seen/settings"); seen != settings {
		t.Errorf("copilot started with settings %s, want the person's %s byte for byte", seen, settings)
	}
	if got := boxFile(t, box, dotSettings); got != settings {
		t.Errorf("the person's settings read %s after the run, want %s", got, settings)
	}
	for _, link := range []string{p.CopilotHome() + "/copilot-instructions.md", p.CopilotSettings()} {
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the person's linked %s is no link after the run (%v)", link, err)
		}
	}
	if got := boxFile(t, box, dotfile); got != own {
		t.Errorf("the person's instructions read %q after the run, want %q", got, own)
	}
}

// A KILLED COPILOT RUN'S SETTINGS AND INSTRUCTIONS LEAVE THE HOME AT THE NEXT
// START, whichever harness it runs: the held settings go back (an empty file
// comes back empty), the run's own instructions go, and no held copy stays.
//
// Mutations, each red: drop Copilot's homeRestore from the clear; delete an
// empty held file's home file.
func TestAKilledCopilotRunsFilesLeaveTheHomeAtTheNextStart(t *testing.T) {
	t.Parallel()
	runner, box := realBox(t)
	p := executor.PathsFor(box)
	plantFile(t, p.CopilotSettings(), "")
	executor.KilledHold(t, p, p.CopilotSettings(), p.CopilotHeldSettings(), `{"experimental":true}`)
	plantFile(t, p.CopilotRunInstructions(), "SEAT")
	if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("the clear: %v", err)
	}
	if got, err := os.ReadFile(p.CopilotSettings()); err != nil || len(got) != 0 {
		t.Errorf("the home's empty settings read %q (%v) after the clear, want them empty", got, err)
	}
	for _, f := range []string{p.CopilotRunInstructions(), p.CopilotHeldSettings()} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s is still there after the clear (%v)", f, err)
		}
	}
}

// A PUT-BACK THAT FAILS FAILS THE CLEAR, naming the file: the next run would
// otherwise start on a home file still holding a killed run's settings. Here
// the settings' directory is one the box user cannot write.
//
// Mutation: run the clear's put-backs without checking their status.
func TestAClearWhosePutBackFailsFailsNamingTheFile(t *testing.T) {
	t.Parallel()
	runner, box := realBox(t)
	p := executor.PathsFor(box)
	plantFile(t, p.CopilotSettings(), `{"theme":"dark"}`)
	executor.KilledHold(t, p, p.CopilotSettings(), p.CopilotHeldSettings(), `{"experimental":true}`)
	dir := filepath.Dir(p.CopilotSettings())
	if err := os.Remove(p.CopilotSettings()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := runner.ClearArtifacts(t.Context(), box)
	if err == nil || !strings.Contains(err.Error(), p.CopilotSettings()) {
		t.Fatalf("the clear = %v, want it to fail naming %s", err, p.CopilotSettings())
	}
	if _, err := os.Stat(p.CopilotHeldSettings()); err != nil {
		t.Errorf("the held copy is gone although it was not put back (%v)", err)
	}
}

// copilotEndsStandIn is a `copilot` that keeps the home's settings and
// instructions as the run starts it, saves --experimental into the settings as
// Copilot does, then does what $HOME/mode says: exit 0, signal its script as a
// teardown does (TERM, INT or HUP) and wait to be ended, or kill it outright.
const copilotEndsStandIn = `#!/bin/sh
` + copilotReads + `case " $* " in *" config --list --json"*) while [ "$1" != config ]; do shift; done;; esac
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; config) [ "$3" != --json ] || echo '{}'; exit 0;; esac
reads > "$HOME/seen-instructions"
printf '{\n  "experimental": true\n}\n' > "$COPILOT_HOME/settings.json"
case "$(cat "$HOME/mode")" in
ok) exit 0;;
term|int|hup) kill -"$(tr a-z A-Z < "$HOME/mode")" "$PPID"; exec sleep 60;;
kill) kill -KILL "$PPID"; exit 0;;
esac
exit 2
`

// THE HOME'S SETTINGS AND INSTRUCTIONS ARE ITS OWN HOWEVER A COPILOT RUN ENDS:
// put back once copilot has stopped, by itself or on a teardown's signal (TERM,
// INT, HUP), which ends copilot first; a run killed outright is put back by the
// next run's clear, whichever harness it drives. A home that had neither has
// neither.
//
// Mutation: drop the EXIT trap, a signal's (red under a dash or busybox sh,
// which run no EXIT trap on one), or Copilot's homeKeeper, and a row goes red.
func TestACopilotRunPutsTheHomesOwnFilesBackHoweverItEnds(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ok", "term", "int", "hup", "kill"} {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, home's own %v", mode, own), func(t *testing.T) {
				t.Parallel()
				runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotEndsStandIn})
				p := executor.PathsFor(box)
				plant(t, box, map[string]string{"mode": mode})
				home := map[string]string{}
				if own {
					home = map[string]string{p.CopilotSettings(): `{"model":"home-model"}`, p.CopilotHome() + "/copilot-instructions.md": "OWN\n"}
				}
				for file, body := range home {
					plantFile(t, file, body)
				}
				handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", System: "Work well."})
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				awaitOver(t, runner, box, handle, time.Minute, "the stand-in ends at once or asks its script to")
				if got := startedRecord(t, box, box.Home()+"/seen-instructions"); !strings.Contains(got, "Work well.") {
					t.Fatalf("copilot started on the instructions\n%s\nwant the run's", got)
				}
				if mode == "kill" {
					if _, err := executor.NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
						t.Fatalf("the next run's clear: %v", err)
					}
				}
				after := map[string]string{}
				for _, file := range []string{p.CopilotSettings(), p.CopilotHome() + "/copilot-instructions.md"} {
					if raw, err := os.ReadFile(file); err == nil {
						after[file] = string(raw)
					}
				}
				if !maps.Equal(after, home) {
					t.Errorf("after the run the home holds %q, want its own %q", after, home)
				}
			})
		}
	}
}

// A COPILOT RUN RUNS THE PINNED PACKAGE ALONE. The platform binary's loader
// (sea-loader.js, 1.0.129) runs other code than its own package where one of
// these is set (each measured with the real binary), so a run starts with
// each removed, whatever set it: the seat's env, the image or a profile.
// COPILOT_CLI_VERSION selects nothing under the run's pins and flag (measured:
// the binary ran its own package whatever it named), so it is left as set.
//
// Mutation: drop a variable from copilotSwitchesOff, and its row goes red; add
// COPILOT_CLI_VERSION to it, and its row does.
func TestACopilotRunRunsThePinnedPackageAlone(t *testing.T) {
	t.Parallel()
	for name, measured := range map[string]string{
		"COPILOT_CLI_DIST_DIR":     "the loader imports <dir>/index.js as the CLI: a probe there ran in its place",
		"COPILOT_SEA_EXTRACT_ONLY": "the loader unpacks its package and exits, running no CLI and printing nothing",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
			runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Env: map[string]string{name: "/tmp/elsewhere"}})
			if strings.Contains(boxFile(t, box, box.Home()+"/seen/env"), name+"=") {
				t.Errorf("copilot started with %s, where %s", name, measured)
			}
		})
	}
	t.Run("COPILOT_CLI_VERSION", func(t *testing.T) {
		t.Parallel()
		runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn})
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Env: map[string]string{"COPILOT_CLI_VERSION": "9.9.9"}})
		if !strings.Contains(boxFile(t, box, box.Home()+"/seen/env"), "COPILOT_CLI_VERSION=9.9.9\n") {
			t.Error("copilot started without the COPILOT_CLI_VERSION it was given, which selects no code under its pins")
		}
	})
}

// A COPILOT RUN STARTS OVER SETTINGS CLOSED TO WRITES, which no launch writes:
// the file is held, left as the person has it and let go of, run after run,
// through the link they keep. Only a file Copilot applies none of, which the
// launch must empty for the run, fails it, naming the file, with nothing held.
//
// Mutation: hold the settings as a file the launch writes
// ([holdHomeBytes]), and the first case goes red.
func TestACopilotRunStartsOverSettingsClosedToWrites(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	for name, c := range map[string]struct {
		own    string
		starts bool
	}{
		"applied":            {own: "{\"theme\":\"dark\"}\n", starts: true},
		"none of it applied": {own: "{\"model\":5}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// THE RECORDING STAND-IN'S ANSWERS, its harness only saying it started.
			answers, _, _ := strings.Cut(copilotLoadsStandIn, `s="$HOME/seen"`)
			if !c.starts {
				answers = strings.Replace(answers, `[ -z "$4" ]`, "false", 1)
			}
			runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": answers + ": > \"$HOME/.up\"\n"})
			p := executor.PathsFor(box)
			target := filepath.Join(t.TempDir(), "settings.json")
			plantFile(t, target, c.own)
			if err := os.Chmod(target, 0o444); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(p.CopilotHome(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p.CopilotSettings()); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
				switch {
				case c.starts && err != nil:
					t.Fatalf("launch %d: %v", i+1, err)
				case c.starts:
					awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
				case err == nil || !strings.Contains(err.Error(), p.CopilotSettings()):
					t.Fatalf("launch %d answered %v, want it failed naming %s", i+1, err, p.CopilotSettings())
				}
				if _, err := os.Stat(filepath.Join(box.Home(), ".up")); (err == nil) != c.starts {
					t.Errorf("launch %d: the harness had started: %v, want %v", i+1, err == nil, c.starts)
				}
				info, err := os.Stat(target)
				if err != nil || info.Mode().Perm() != 0o444 || hostFile(t, target) != c.own {
					t.Errorf("launch %d left the file %q (%v, %v), want it as it was", i+1, hostFile(t, target), info, err)
				}
				if left, _ := filepath.Glob(p.CopilotHeldSettings() + "*"); len(left) != 0 {
					t.Errorf("launch %d left %v held", i+1, left)
				}
			}
		})
	}
}

// A COPILOT RUN THAT COULD SAVE OVER THE HOME'S SETTINGS IN PLACE IS REFUSED: their directory,
// the home's own or a link's, takes no new file and an earlier run's lock stands there. So is one
// over a file the run needs emptied there. Either names that directory and what to do, holds
// nothing and leaves the file as it was. Without the lock, over a file closed to writes, or where
// the directory takes new files, the run starts as ever.
//
// Mutations, each red: never look for the lock; pass a file already saying `experimental`;
// refuse without the lock; refuse a file closed to writes; name `.copilot` for a link's
// directory; empty the file without asking.
func TestACopilotRunIsRefusedWhereItWouldSaveInPlace(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	const own = "{\"theme\":\"dark\"}\n"
	for name, c := range map[string]struct {
		own                    string
		open, locked, readOnly bool
		starts                 bool
	}{
		"locked":                                {own: own, locked: true},
		"locked, experimental already":          {own: "{\"experimental\":true}\n", locked: true},
		"no lock":                               {own: own, starts: true},
		"locked, the file read-only":            {own: own, locked: true, readOnly: true, starts: true},
		"locked, the directory open":            {own: own, open: true, locked: true, starts: true},
		"no lock, none of the file applied":     {own: "{\"model\":5}\n"},
		"none of it applied, in an open folder": {own: "{\"model\":5}\n", open: true, starts: true},
	} {
		for _, linked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, linked %v", name, linked), func(t *testing.T) {
				t.Parallel()
				answers, _, _ := strings.Cut(copilotLoadsStandIn, `s="$HOME/seen"`)
				if strings.Contains(c.own, "model") {
					answers = strings.Replace(answers, `[ -z "$4" ]`, "false", 1)
				}
				runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": answers + ": > \"$HOME/.up\"\n"})
				p := executor.PathsFor(box)
				start := func() (sandbox.RunHandle, error) {
					return runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
				}
				// ONE RUN BEFORE, which makes what a run needs in a home that is closed after it.
				handle, err := start()
				if err != nil {
					t.Fatalf("the run before: %v", err)
				}
				awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
				target := p.CopilotSettings()
				if linked {
					dir, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					target = filepath.Join(dir, "copilot.json")
					if err = os.Symlink(target, p.CopilotSettings()); err != nil {
						t.Fatal(err)
					}
				}
				plantFile(t, target, c.own)
				if c.locked {
					plantFile(t, target+".lock", "")
				}
				if c.readOnly {
					readOnly(t, target)
				}
				dir := filepath.Dir(target)
				if !c.open {
					readOnly(t, dir)
				}
				if err := os.Remove(filepath.Join(box.Home(), ".up")); err != nil {
					t.Fatalf("the run before never started the harness: %v", err)
				}
				handle, err = start()
				if c.starts {
					if err != nil {
						t.Fatalf("the run: %v", err)
					}
					awaitOver(t, runner, box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
				} else if want := "its directory " + dir + " takes no new file. Let that directory take new files"; err == nil ||
					!strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), p.CopilotSettings()) {
					t.Errorf("the launch answered %v, want it refused saying %q", err, want)
				}
				if _, err := os.Stat(filepath.Join(box.Home(), ".up")); (err == nil) != c.starts {
					t.Errorf("the harness had started: %v, want %v", err == nil, c.starts)
				}
				if got := hostFile(t, target); got != c.own {
					t.Errorf("the file reads %q, want it as it was, %q", got, c.own)
				}
				if left, _ := filepath.Glob(p.CopilotHeldSettings() + "*"); len(left) != 0 {
					t.Errorf("%v is left held", left)
				}
			})
		}
	}
}
