package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeRequest is a launch that names a model, and hands its run a skill, the engine's server with a tool it lists
// and one of the seat's.
var openCodeRequest = sandbox.RunRequest{Model: "openai/gpt-5#high",
	Skills: []sandbox.Skill{{Name: "deploy", Description: "How to deploy.", Body: "Deploy."}},
	MCPServers: map[string]sandbox.MCPServer{"tracker": {Command: "true"},
		"crewlet": {URL: "http://127.0.0.1:9/mcp", AlwaysLoaded: true, Tools: []string{"submit_work"}}}}

// openCodeDenies is a rule or a policy that denies action on resource, and openCodeLets one that allows it.
func openCodeDenies(action, resource string) string {
	return `{"action":"` + action + `","effect":"deny","resource":"` + resource + `"}` // as an entry's text has it
}

func openCodeLets(action, resource string) string {
	return strings.Replace(openCodeDenies(action, resource), "deny", "allow", 1)
}

// openCodeRefusals is settings by why a launch by [openCodeRequest] gives its run nothing of each, "" those it gives it:
// each measured on 2.3.2 and 2.7.0, or read there.
var openCodeRefusals = map[executorkeep.LeftOutReason][]string{
	executorkeep.LeftOverrules: {
		// A server of the name of the run's own, or whose tools have it.
		`{"mcp":{"servers":{"crewlet":{"type":"local","command":["x"]}}}}`, `{"mcp":{"servers":{"crewlet":{"disabled":true}}}}`,
		`{"mcp":{"servers":{"crewlet_docs":{"type":"local","command":["x"]}}}}`, `{"mcp":{"servers":{"crewlet docs":{"type":"remote"}}}}`,
		`{"mcp":{"crewlet":{"type":"local","command":["x"]}}}`,
		// How its model is reached and asked.
		`{"providers":{"openai":{"settings":{"baseURL":"http://127.0.0.1:9"}}}}`, `{"providers":{"openai":{"headers":{"Authorization":"x"}}}}`,
		`{"providers":{"openai":{"env":["MINE"]}}}`, `{"providers":{"openai":{"package":"x"}}}`, `{"providers":{"openai":{"body":{"model":"x"}}}}`,
		`{"providers":{"openai":{"models":{"gpt-5":{"limit":{"context":3000,"output":1000}}}}}}`, `{"providers":{"openai":{"models":{"gpt-5":{}}}}}`,
		`{"providers":{"openai":{"models":"x"}}}`, `{"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:9"}}}}`,
		`{"provider":{"openai":{"name":"Mine","whitelist":["gpt-5"]}}}`,
		// The agent it is, and how far that one goes.
		`{"agents":{"build":{"steps":5}}}`, `{"agent":{"build":{"steps":5,"prompt":"x"}}}`, `{"agent":{"build":{"maxSteps":5}}}`,
		`{"mode":{"build":{"steps":5}}}`, `{"agents":{"build":{"disabled":true}}}`, `{"agent":{"build":{"disable":true}}}`,
		`{"mode":{"build":{"disable":true}}}`,
		// Its tools and skills, by a permission of that agent's, of every agent's, and by a policy.
		`{"agents":{"build":{"permissions":[` + openCodeDenies("crewlet_*", "*") + `]}}}`, `{"agent":{"build":{"permission":{"crewlet_*":"deny"}}}}`,
		`{"agents":{"build":{"permissions":[` + openCodeDenies("crewlet_submit_work", "*") + `]}}}`, `{"agent":{"build":{"permission":"deny"}}}`,
		`{"agent":{"build":{"tools":{"crewlet_*":false}}}}`, `{"agents":{"build":{"permissions":[` + openCodeDenies("skill", "crewlet:deploy") + `]}}}`,
		`{"permissions":[` + openCodeDenies("crewlet_*", "*") + `]}`, `{"permissions":[` + openCodeDenies("*", "*") + `]}`,
		`{"permissions":[` + openCodeDenies("skill", "crewlet:*") + `]}`, `{"permissions":[` + openCodeDenies("skill", "*") + `]}`,
		`{"permission":"deny"}`, `{"permission":{"*":"deny"}}`, `{"permission":{"crewlet_submit_work":"deny"}}`, `{"permission":{"skill":"deny"}}`,
		`{"permission":{"skill":{"crewlet:*":"deny"}}}`, `{"permission":{"skill":{"*":"allow","crewlet:deploy":"deny"}}}`,
		`{"tools":{"crewlet_*":false}}`, `{"tools":{"skill":false}}`,
		`{"policies":[` + openCodeDenies("tool.use", "*") + `]}`, `{"policies":[` + openCodeDenies("tool.use", "crewlet_submit_work:*") + `]}`,
		`{"policies":[` + openCodeDenies("tool.use", "skill:crewlet:*") + `]}`, `{"policies":[` + openCodeDenies("experimental.tool.auto", "*") + `]}`,
		`{"policies":[` + openCodeDenies("mcp.use", "crewlet") + `]}`, `{"policies":[` + openCodeDenies("skill.use", "*") + `]}`,
		`{"policies":[` + openCodeDenies("integration.use", "skill:crewlet:*") + `]}`, `{"policies":[` + openCodeDenies("plugin.use", "*") + `]}`,
		`{"policies":[` + openCodeDenies("plugin.use", "*/opencode-tool-env") + `]}`, `{"policies":[` + openCodeDenies("provider.use", "openai") + `]}`,
		`{"policies":[` + openCodeDenies("integration.use", "open*") + `]}`,
		`{"experimental":{"policies":[` + openCodeDenies("provider.use", "*") + `]}}`,
		`{"enabled_providers":["anthropic"]}`, `{"enabled_providers":[]}`, `{"disabled_providers":["openai"]}`,
		// What OpenCode or the run goes by, taken out.
		`{"plugins":["-*"]}`, `{"plugins":["-crewlet.*"]}`, `{"plugins":["-crewlet.steer"]}`, `{"plugins":["-opencode.config.instruction"]}`,
		`{"plugins":["-opencode.config.provider"]}`, `{"plugins":["-opencode.config.*"]}`, `{"plugins":["-opencode.agent"]}`,
		`{"plugins":["-opencode.tool.skill"]}`, `{"plugins":["-opencode.tool.*"]}`, `{"plugins":["-opencode.models.dev"]}`,
		`{"plugins":["-opencode.models.*"]}`, `{"plugins":["-opencode.provider.openai"]}`, `{"plugins":["-opencode.provider.*"]}`,
		`{"plugins":["-opencode.*"]}`, `{"plugin":["-opencode.config.mcp"]}`,
	},
	executorkeep.LeftInvalid: {
		`{"mcp":true}`, `{"mcp":{"servers":["x"]}}`, `{"permission":5}`, `{"permission":["deny"]}`, `{"permissions":{"x":"deny"}}`,
		`{"policies":"deny"}`, `{"plugins":"a"}`, `{"plugins":{"package":"a"}}`, `{"plugin":"a"}`, `{"agents":["build"]}`, `{"agent":"x"}`,
		`{"compaction":5}`, `{"skills":"x"}`, `{"skills":{"paths":"x"}}`, `{"instructions":"x"}`, `{"formatter":"x"}`, `{"lsp":5}`,
		`{"experimental":true}`, `{"experimental":{"policies":{}}}`, `{"providers":"x"}`, `{"watcher":{"ignore":"x"}}`, `{"watcher":[]}`,
		`{"disabled_providers":"x"}`, `{"tools":["x"]}`, `{"references":5}`, `{"warming":"x"}`, `{"websearch":"x"}`, `{"commands":null}`,
		`{"plugins":["-"]}`, `{"plugin":["-"]}`, `{"plugins":[" "]}`, `{"plugins":[{"package":""}]}`, `{"plugin":[["",{}]]}`,
	},
	"": {
		// What the run's own document states over them, or what has no say where that one has.
		`{"$schema":"https://opencode.ai/config.json"}`, `{"model":"anthropic/x"}`, `{"small_model":"openai/x"}`, `{"default_agent":"plan"}`,
		`{"share":"auto"}`, `{"autoupdate":true}`, `{"snapshot":true}`, `{"compaction":{"auto":false}}`, `{"compaction":{"buffer":"20%"}}`,
		`{"identities":{"x":{}}}`, `{"enterprise":{"url":"https://example.com"}}`, `{"automations":true}`, `{"experimental":{"automations":true}}`,
		// What a person's own session has.
		`{"made":"up"}`, `{"username":"Ada"}`, `{"shell":"/bin/bash"}`, `{"tool_output":{"max_lines":50}}`, `{"formatter":false}`, `{"lsp":true}`,
		`{"formatter":{"gofmt":{"command":["gofmt","-w"]}}}`, `{"instructions":["docs/house.md"]}`, `{"warming":true}`, `{"websearch":false}`,
		`{"skills":["./mine"]}`, `{"skills":{"paths":["./mine"]}}`, `{"skills":{"urls":["https://example.com/skills/"]}}`,
		`{"commands":{"ship":{"template":"Ship it."}}}`, `{"watcher":{"ignore":["dist"]}}`, `{"experimental":{"subagent_depth":0}}`,
		`{"mcp":{"servers":{"docs":{"type":"remote","url":"https://example.com/mcp"}}}}`, `{"mcp":{"servers":{"crewlet-docs":{"type":"local"}}}}`,
		`{"mcp":{"servers":{"tracker":{"type":"local","command":["x"]}}}}`, `{"mcp":{"servers":{"Crewlet":{"type":"local"}}}}`,
		`{"mcp":{"docs":{"type":"local","command":["x"]}}}`, `{"mcp":{"timeout":{"execution":1000}}}`, `{"mcp":{"timeout":1000}}`,
		`{"providers":{"anthropic":{"settings":{"baseURL":"https://example.com"}}}}`, `{"providers":{"openai":{"name":"Mine"}}}`,
		`{"providers":{"openai":{"models":{"gpt-5-mini":{"disabled":true}}}}}`, `{"providers":{"openai2":{"package":"x"}}}`, `{"providers":{"openai":"x"}}`,
		`{"agents":{"build":{"system":"Be brief.","model":"openai/x","mode":"primary"}}}`, `{"agent":{"build":{"prompt":"Be brief."}}}`,
		`{"agents":{"build":{"steps":0}}}`, `{"agents":{"build":{"maxSteps":5}}}`, `{"agents":{"build":{"disabled":false}}}`, `{"agents":{"build":5}}`,
		`{"agents":{"general":{"disabled":true}}}`, `{"agents":{"reviewer":{"steps":5,"permissions":[` + openCodeDenies("*", "*") + `]}}}`,
		`{"agents":{"crewlet":{"system":"Review."}}}`, `{"agents":{"build":{"permissions":[` + openCodeDenies("shell", "rm *") + `]}}}`,
		`{"permissions":[` + openCodeDenies("shell", "rm *") + `]}`, `{"permissions":[` + openCodeDenies("skill", "deploy") + `]}`,
		`{"permissions":[` + openCodeDenies("webfetch", "*") + `]}`, `{"permissions":[` + openCodeDenies("tracker_*", "*") + `]}`,
		`{"permissions":[{"action":"*","resource":"*","effect":"ask"}]}`, `{"permissions":[{"action":"*","resource":"*","effect":"never"}]}`,
		`{"permission":"ask"}`, `{"permission":{"bash":{"git push*":"deny"}}}`, `{"permission":{"skill":{"deploy":"deny"}}}`, `{"tools":{"webfetch":false}}`,
		`{"tools":{"crewlet_*":"no"}}`, `{"policies":[` + openCodeDenies("tool.use", "shell:*") + `]}`, `{"policies":[` + openCodeDenies("mcp.use", "docs") + `]}`,
		`{"policies":[` + openCodeDenies("tool.use", "crewlet_submit_work") + `]}`, `{"policies":[` + openCodeDenies("integration.use", "openai") + `]}`,
		`{"policies":[` + openCodeDenies("websearch.use", "*") + `]}`, `{"policies":[{"action":"tool.use","resource":"*","effect":"ask"}]}`,
		`{"enabled_providers":["openai","anthropic"]}`, `{"enabled_providers":"anthropic"}`, `{"disabled_providers":["anthropic"]}`,
		`{"plugins":["greeter-plugin"]}`, `{"plugins":[{"package":"greeter@1","options":{"loud":true}}]}`, `{"plugin":["greeter-plugin"]}`,
		`{"plugins":["./mine"]}`, `{"plugins":["-opencode.plan"]}`, `{"plugins":["-opencode.tool.grep"]}`, `{"plugins":["-opencode.config.snapshot"]}`,
		`{"plugins":["-opencode.warming"]}`, `{"plugins":["opencode.*"]}`, `{"plugins":["-greeter.*"]}`, `{"plugins":[{"package":"-*"}]}`,
		`{"plugins":["- "]}`, `{"plugins":[5]}`, `{"plugins":[{"options":{}}]}`,
	},
}

// refusesOpenCodeSetting is why a launch by req in a box at home gives its run nothing of the one setting in settings,
// "" where it gives it, and what that does.
func refusesOpenCodeSetting(t *testing.T, req sandbox.RunRequest, settings string) (executorkeep.LeftOutReason, string) {
	t.Helper()
	entries, err := executorkeep.OpenCodeSettings.Split(settings)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%s holds %d settings (%v), want one", settings, len(entries), err)
	}
	paths := Paths{Home: "/home/crewlet"}
	in := layeredIn{at: openCodeSettingsStored[0], paths: paths, own: New(OpenCode{}).launchOwn(t.Context(), req, paths, memoryPlacing{})}
	why, does := openCodeSettingRefused(entries[0], in)
	if (why == "") != (does == "") {
		t.Errorf("%s is refused as %q, saying %q", settings, why, does)
	}
	return why, does
}

// LaysOpenCodeDocument reports whether a launch by req in box would give its run all of the document that answer, config.get's,
// tells of, were that a settings file of the seat's. one is false where it tells of none, of several or of an empty one.
func LaysOpenCodeDocument(t *testing.T, box sandbox.Sandbox, req sandbox.RunRequest, answer string) (all, one bool) {
	t.Helper()
	var docs []struct{ Info json.RawMessage }
	if err := json.Unmarshal([]byte(answer), &docs); err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		return false, false
	}
	paths := PathsFor(box)
	entries, err := executorkeep.OpenCodeSettings.Split(paths.kept(string(docs[0].Info)))
	if err != nil {
		t.Fatal(err)
	}
	in := layeredIn{at: openCodeSettingsStored[0], paths: paths, files: map[string]string{openCodeSettingsStored[0]: string(docs[0].Info)},
		own: New(OpenCode{}).launchOwn(t.Context(), req, paths, memoryPlacing{})}
	return !slices.ContainsFunc(entries, func(e executorkeep.Entry) bool {
		why, _ := openCodeSettingRefused(e, in)
		return why != ""
	}), len(entries) > 0
}

// WHAT A LAUNCH GIVES ITS OPENCODE RUN NO SETTING OF THE SEAT'S DECIDES, OR TAKES AWAY: how its model is reached and
// asked, the agent it is and how far that goes, its own server, tools, skills and plugins, and what of OpenCode's own it
// works by, each under the names of today and of an older release. NOR DOES ONE COST THE SEAT ITS OTHERS, in the place of
// a whole object or list. EVERYTHING ELSE IS THE SEAT'S, as it is a person's.
//
// Mutations, each red: drop any one case of openCodeOverrules, openCodeMisshapen or openCodeTakenBy; read an older name as
// nobody's; refuse what only looks like the run's (another case, a name that goes on, another provider's).
func TestWhatALaunchGivesItsOpenCodeRunNoSettingDecides(t *testing.T) {
	t.Parallel()
	for why, settings := range openCodeRefusals {
		for _, one := range settings {
			if got, does := refusesOpenCodeSetting(t, openCodeRequest, one); got != why {
				t.Errorf("%s\nis refused as %q (%s), want %q", one, got, does, why)
			}
		}
	}
}

// WHAT IS THE RUN'S OWN IS ITS LAUNCH'S TO SAY: a provider's settings are kept from the run on a model of it alone, by the
// name that provider has today, and none where a launch names no model; and a run handed no server or skill is held to a name
// no rule spells, which a pattern over all of them alone takes.
//
// Mutations, each red: refuse a provider whatever the model; go by an older release's name for it; judge only by the
// names a launch hands over.
func TestTheSameOpenCodeSettingIsKeptFromTheRunItConcerns(t *testing.T) {
	t.Parallel()
	const vertex, renamed = `{"provider":{"google-vertex-anthropic":{"options":{"baseURL":"https://example.com"}}}}`,
		`{"providers":{"google-vertex-anthropic":{"headers":{"x":"y"}}}}`
	const reached = `{"providers":{"openai":{"settings":{"baseURL":"https://example.com"}}}}`
	for _, c := range []struct {
		model, settings string
		refused         bool
	}{{"openai/gpt-5", reached, true}, {"anthropic/x", reached, false}, {"", reached, false}, {"gpt-5", reached, false},
		{"google-vertex/x", vertex, true}, {"google-vertex-anthropic/x", vertex, false}, {"google-vertex/x", renamed, false},
		{"google-vertex-anthropic/x", renamed, true},
		{"", `{"policies":[` + openCodeDenies("skill.use", "*") + `]}`, true},
		{"", `{"policies":[` + openCodeDenies("skill.use", "crewlet:deploy") + `]}`, false},
		{"", `{"policies":[` + openCodeDenies("provider.use", "*") + `]}`, false}} {
		if why, does := refusesOpenCodeSetting(t, sandbox.RunRequest{Model: c.model}, c.settings); why != "" != c.refused {
			t.Errorf("for a run on %q %s is refused as %q (%s), want it refused: %v", c.model, c.settings, why, does, c.refused)
		}
	}
}

// WHAT ANOTHER SETTING OF THE SAME FILE ALLOWS AGAIN A DENY TAKES FROM NOBODY: a person who denies every tool and allows
// some writes two rules, which a seat keeps as two settings. It counts where OpenCode goes by it: after the deny, in that
// file, and where it is itself a setting a run has.
//
// Mutations, each red: judge a deny alone; count an allow before it, of another file, or one no run has; put a list's
// items in another order than the file's; go by the whole file, another deny among it, or by one that does not have the
// deny, since two runs wrote it in two forms; look for it in the box's words.
func TestWhatASettingBesideItAllowsAgainADenyTakesFromNobody(t *testing.T) {
	t.Parallel()
	all, tools, skill := openCodeDenies("*", "*"), openCodeLets("crewlet_*", "*"), openCodeLets("skill", "crewlet:*")
	for name, c := range map[string]struct {
		file, other string // what stands in the file judged, and in another
		seats       string // the seat's, where that file has not all of it
		refused     []string
	}{
		"allowed again":               {file: `{"permissions":[` + all + `,` + tools + `,` + skill + `]}`},
		"by an older release's names": {file: `{"permission":{"*":"deny","crewlet_*":"allow","skill":"allow"}}`},
		"under both, today's later":   {file: `{"permission":"deny","permissions":[` + tools + `,` + skill + `]}`},
		"an ask, which a run may":     {file: `{"permission":{"*":"deny","crewlet_*":"ask","skill":"ask"}}`},
		"a policy's":                  {file: `{"policies":[` + openCodeDenies("provider.use", "*") + `,` + openCodeLets("provider.use", "openai") + `]}`},
		"of a path in the box's home": {file: `{"policies":[` + openCodeDenies("plugin.use", "/home/crewlet/*") + `,` + openCodeLets("plugin.use", "*") + `]}`},
		"the tools alone":             {file: `{"permissions":[` + all + `,` + tools + `]}`, refused: []string{all}},
		"before it":                   {file: `{"permissions":[` + tools + `,` + skill + `,` + all + `]}`, refused: []string{all}},
		"today's over an older's":     {file: `{"permission":{"crewlet_*":"allow","skill":"allow"},"permissions":[` + all + `]}`, refused: []string{all}},
		"in another file":             {file: `{"permissions":[` + all + `]}`, other: `{"permissions":[` + tools + `,` + skill + `]}`, refused: []string{all}},
		"beside another deny": {file: `{"permissions":[` + all + `,` + tools + `,` + skill + `,` + openCodeDenies("crewlet_submit_work", "*") + `]}`,
			refused: []string{openCodeDenies("crewlet_submit_work", "*")}},
		"by a setting no run has": {file: `{"permissions":[` + all + `],"agents":{"build":{"steps":5,"permissions":[` + tools + `,` + skill + `]}}}`,
			refused: []string{all, `"steps":5`}},
		"its other form in its place": {file: `{"permission":{"webfetch":"deny"}}`, seats: `{"permission":"deny"}`, refused: []string{`"deny"`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := Paths{Home: "/home/crewlet"}
			in := layeredIn{at: openCodeSettingsStored[2], paths: paths,
				files: map[string]string{openCodeSettingsStored[2]: c.file, openCodeSettingsStored[0]: c.other},
				own:   New(OpenCode{}).launchOwn(t.Context(), openCodeRequest, paths, memoryPlacing{})}
			entries, err := executorkeep.OpenCodeSettings.Split(paths.kept(cmpOr(c.seats, c.file)))
			if err != nil {
				t.Fatal(err)
			}
			refused := 0
			for _, e := range entries {
				why, does := openCodeSettingRefused(e, in)
				var text bytes.Buffer // as the cases have it
				if err := json.Compact(&text, []byte(e.Text)); err != nil {
					t.Fatal(err)
				}
				want := slices.ContainsFunc(c.refused, func(said string) bool { return strings.Contains(text.String(), said) })
				if (why != "") != want {
					t.Errorf("%s is refused as %q (%s), want it refused: %v", &text, why, does, want)
				} else if want {
					refused++
				}
			}
			if refused != len(c.refused) {
				t.Errorf("%d settings are refused, want %d", refused, len(c.refused))
			}
		})
	}
}

// settingsOpenCode is the part of a stand-in `opencode` before [AskedOpenCode] that loads what the settings file names
// that stands where it reads one, as OpenCode does: each plugin by its path, and below ~/packages a package the box has,
// whose index.ts is shell here and sets the stand-in's variables; and each address, of which one that begins with
// `https://never` does not answer. `{env:MINE}` and `{file:/it}` it completes to one path. Of each server it starts it
// writes what that loaded to ~/servers, and its settings file and its environment to ~/about.json and ~/about.env.
const settingsOpenCode = `echo >> "$HOME/calls"
conf=${OPENCODE_CONFIG_DIR:-$HOME/.config/opencode}/opencode.json
its= docs=; [ ! -e "$conf" ] || its=$(sed "s|{env:MINE}|$HOME/own/sound|g; s|{file:/it}|$HOME/own/sound|g" "$conf")
[ -z "$its" ] || docs='[{"type":"document","path":"'"$conf"'","info":'"$its"'}]'
plugins= loaded=
set -f
for name in $(printf '%s\n' "$its" | grep -o '"[^" ]*"' | tr -d '"'); do
  case ${OPENCODE_CONFIG_CONTENT-} in *'"resource":"'"$name"'"'*) continue ;; esac
  type=package code=$HOME/packages/$name
  case $name in
  https://*)
    loaded="$loaded $name"; case $name in https://never*) looks=1000 ;; esac
    continue ;;
  /*) type=local code=$name ;;
  file:///*) type=local code=${name#file://} ;;
  esac
  [ -e "$code/index.ts" ] || continue
  id=$name; loaded="$loaded $name"
  . "$code/index.ts"
  plugins="$plugins"'{"id":"'"$id"'","source":{"type":"'"$type"'","path":"'"$name"'","target":"'"$name"'"},"state":{"status":"active"}},'
  case $id in opencode.*) plugins="$plugins"'{"id":"'"$id"'","source":{"type":"builtin"},"state":{"status":"failed"}},' ;; esac
done
set +f
[ "$1" != serve ] || { echo "$loaded" >> "$HOME/servers"; env > "$HOME/about.env"; cp "$conf" "$HOME/about.json" 2> /dev/null; }
`

// openCodeSettingsBox is a box whose `opencode` is that one, with a plugin for each of plugins: its path below the home,
// a package's below `packages`, and its code.
func openCodeSettingsBox(t *testing.T, plugins map[string]string) sandbox.Sandbox {
	t.Helper()
	box := bringingBox(t, settingsOpenCode)
	put(t, box.Home(), "calls", "")
	for at, code := range plugins {
		put(t, box.Home(), at+"/index.ts", code)
	}
	return box
}

// openCodeStartedOn is what each server a [openCodeSettingsBox] started had loaded, in their order.
func openCodeStartedOn(box sandbox.Sandbox) []string {
	servers := []string{}
	for line := range strings.Lines(readBoxFile(box.Home(), "servers")) {
		servers = append(servers, strings.ReplaceAll(strings.TrimSpace(line), box.Home(), "HOME"))
	}
	return servers
}

// WHAT ONLY THE BOX'S OPENCODE CAN SAY OF A SETTING IT IS ASKED, AND OF NOTHING ELSE: of the plugins a file names and of
// where it has skills from, by them alone, a launch's in the environment of the run. What would hold each start, end it or
// take from a run what its launch gives it is found among the rest, by halves. A LAUNCH ASKS OF NO PACKAGE, without one
// that holds OpenCode its run goes anyway, nor fetches any; a take asks of those the box has, AND OF NO ADDRESS, which may
// answer again tomorrow, NOR OF WHAT THE RUN'S ENVIRONMENT COMPLETES, which it does not have. WHERE NO SETTING NAMES ONE
// OpenCode is not started.
//
// Mutations, each red: ask of every setting, or of a removal; of a package at a launch, or an address or a variable at a
// take; leave a relative path as it is, in an object or for a file's text; drop a plugin's options; ask beside the box's
// own folders; drop the environment; take a package that holds OpenCode for a sound one; judge by less than a launch does.
func TestOpenCodeIsAskedOfWhatTheSeatsSettingsStart(t *testing.T) {
	t.Parallel()
	const global, work = ".config/opencode/opencode.json", "workspace/.opencode/opencode.jsonc"
	there := map[string]string{"own/sound": "", "own/waits": "looks=1000", "own/count": "id=crewlet.count", ".config/opencode/beside": "",
		"workspace/.opencode/up": "", "workspace/up": "", "packages/there@1": "", "packages/waits@1": "looks=1000",
		"packages/id@1": "id=opencode.config.instruction"}
	for name, c := range map[string]struct {
		at, settings string
		take         bool
		faults       []string // what the settings at fault name
		asked        []string // what each server loaded
		about        string   // the last one's file
	}{
		"nothing a start loads": {at: global, asked: []string{},
			settings: `{"model":"x/y","mcp":{"servers":{"docs":{"type":"local","command":["HOME/own/waits"]}}},"instructions":["https://never.example/x"],` +
				`"plugins":["-opencode.plan","opencode.lsp","-/x",{"package":"waits@1","options":{"key":"{env:MINE}"}}]}`},
		"nothing at a take": {at: global, take: true, asked: []string{},
			settings: `{"skills":["https://never.example/skills/","HTTP://never.example","{env:MINE}/skills"],` +
				`"plugins":["-greeter.*","{env:MINE}","-{env:MINE}",{"package":"HOME/own/waits","options":{"key":"{env:MINE}"}}]}`},
		"for a launch, paths and addresses": {at: global, asked: []string{"https://there.example/"},
			settings: `{"skills":["https://there.example/"]}`},
		"each as it is, from its file's directory": {at: work, asked: []string{"HOME/own/sound HOME/workspace/.opencode/up HOME/workspace/up"},
			settings: `{"plugin":["HOME/own/sound",["./up",{"loud":true}]],"plugins":[{"package":"../up"},"waits@1"]}`,
			about:    `{"plugins":["HOME/own/sound",{"options":{"loud":true},"package":"HOME/workspace/.opencode/up"},{"package":"HOME/workspace/up"}]}`},
		"one that never starts": {at: global, settings: `{"plugins":["HOME/own/sound","HOME/own/waits","./beside"]}`, faults: []string{"own/waits"},
			asked: []string{"HOME/own/sound HOME/own/waits HOME/.config/opencode/beside", "", "HOME/own/sound", "HOME/own/sound HOME/own/waits",
				"HOME/own/sound HOME/.config/opencode/beside"}},
		"an address that never answers": {at: global, settings: `{"skills":["https://never.example/skills/","./mine"]}`,
			faults: []string{"never.example"}, asked: []string{"https://never.example/skills/", "", "https://never.example/skills/", ""}},
		"a directory that holds it, at a take": {at: global, take: true, faults: []string{"own/waits"},
			settings: `{"skills":["~/mine","HOME/own/waits","https://never.example/"]}`, about: `{"skills":["~/mine"]}`,
			asked: []string{"HOME/own/waits", "", ""}},
		"one in the place of the run's": {at: global, settings: `{"plugins":["file://HOME/own/count"]}`, faults: []string{"own/count"},
			asked: []string{"file://HOME/own/count", ""}},
		"what a variable or a file completes": {at: global, asked: []string{"HOME/own/sound HOME/own/sound"},
			settings: `{"plugins":["{env:MINE}","-{env:MINE}",{"package":"{file:/it}","options":{"key":"{file:./key}","of":"{file:~/of}"}}],` +
				`"skills":["{file:../where}"]}`,
			about: `{"plugins":["{env:MINE}","-{env:MINE}",{"options":{"key":"{file:HOME/.config/opencode/./key}","of":"{file:~/of}"},` +
				`"package":"{file:/it}"}],"skills":["{file:HOME/.config/opencode/../where}"]}`},
		"and a file at a take": {at: global, take: true, asked: []string{"HOME/own/sound"}, settings: `{"plugins":["{file:/it}"]}`},
		"for a take, the packages it has": {at: global, take: true, asked: []string{"there@1"},
			settings: `{"plugins":["there@1","-there"]}`},
		"one it lacks, which no take fetches": {at: global, take: true, settings: `{"plugins":["there@1","lacks@1"]}`,
			asked: []string{"there@1", "there@1"}},
		"a package that never starts": {at: global, take: true, settings: `{"plugins":["there@1","waits@1"]}`, faults: []string{"waits@1"},
			asked: []string{"there@1 waits@1", "", "", "there@1"}},
		"one in the place of a reader of OpenCode's": {at: global, take: true, settings: `{"plugins":["id@1"]}`, faults: []string{"id@1"},
			asked: []string{"id@1", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := openCodeSettingsBox(t, there)
			paths := PathsFor(box)
			seats, err := executorkeep.OpenCodeSettings.Split(strings.ReplaceAll(c.settings, "HOME", "${BOX_HOME}"))
			if err != nil {
				t.Fatal(err)
			}
			ask := layeredAsk{layeredIn: layeredIn{at: c.at, paths: paths}, seats: seats, env: map[string]string{"ASKED_IN": "the run's"}}
			if c.take {
				ask.wrote, ask.env = func(executorkeep.Entry) bool { return true }, nil
			}
			times := openCodeAskedTimes()
			times.clock = askedClock(false)
			keys, err := openCodeSettingFaultsAt(t.Context(), box, ask, times)
			var faults []string
			for _, e := range seats {
				if slices.Contains(keys, e.Key) {
					faults = append(faults, e.Text)
				}
			}
			if err != nil || len(faults) != len(c.faults) || slices.ContainsFunc(c.faults, func(named string) bool {
				return !slices.ContainsFunc(faults, func(text string) bool { return strings.Contains(text, named) })
			}) {
				t.Errorf("at fault are %q (%v), want those of %q", faults, err, c.faults)
			}
			if asked := openCodeStartedOn(box); !slices.Equal(asked, c.asked) {
				t.Errorf("OpenCode was started on %q, want %q", asked, c.asked)
			}
			about := strings.TrimSpace(strings.ReplaceAll(readBoxFile(box.Home(), "about.json"), box.Home(), "HOME"))
			if c.about != "" && about != c.about {
				t.Errorf("OpenCode was asked about\n%s\nwant\n%s", about, c.about)
			}
			if env := readBoxFile(box.Home(), "about.env"); len(c.asked) > 0 && (strings.Contains(env, "\nASKED_IN=the run's\n") == c.take ||
				!strings.Contains(env, "\nOPENCODE_CONFIG_PROJECT_DISABLE=1\n")) {
				t.Errorf("OpenCode was asked in the environment\n%s", env)
			}
			if _, stands := os.Lstat(paths.OpenCodePoint()); !os.IsNotExist(stands) {
				t.Errorf("the question's directory stands (%v)", stands)
			}
		})
	}
}

// WHAT A LAUNCH ASKS OF A SEAT'S SETTINGS HOLDS ITS RUN THREE MINUTES AT MOST, and what a take asks half of what is left of
// its time, here of an OpenCode that starts without a plugin and never gets through one. Then a launch withholds each it has
// not seen start, and a take whose first question is not answered names none; each says so.
//
// Mutations, each red: give a launch no bound, or a take all of its time; call what was not answered for a fault.
func TestWhatIsAskedOfASeatsOpenCodeSettingsIsBounded(t *testing.T) {
	t.Parallel()
	seats, err := executorkeep.OpenCodeSettings.Split(`{"plugins":["/its/a","/its/b","/its/c","/its/d"]}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		left, most time.Duration
		faults     int
		wrote      func(executorkeep.Entry) bool
	}{
		"a launch": {left: time.Hour, most: openCodeSettingsWait, faults: 4},
		"a take":   {left: time.Minute, most: 30 * time.Second, wrote: func(executorkeep.Entry) bool { return true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				box := sandbox.NewFakeSandbox("slow")
				box.ExecFunc = func(ctx context.Context, command string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
					switch {
					case !strings.Contains(command, "opencode serve"):
						return sandbox.ExecResult{}, nil // what the question left is removed
					case !strings.Contains(command, "/its/"):
						return sandbox.ExecResult{Stdout: shellword.LoginAnswer("end\n")}, nil
					}
					select {
					case <-time.After(openCodeStartedWait + 5*time.Second): // and its server's end
						return sandbox.ExecResult{Stdout: shellword.LoginAnswer("status listens 0\nstatus plugins 1\nplugin /its/a\nend\n")}, nil
					case <-ctx.Done():
						return sandbox.ExecResult{}, ctx.Err()
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), c.left)
				defer cancel()
				in := layeredIn{at: openCodeSettingsStored[0], paths: PathsFor(box)}
				began := time.Now()
				faults, err := openCodeSettingFaults(ctx, box, layeredAsk{layeredIn: in, seats: seats, wrote: c.wrote})
				if took := time.Since(began); err == nil || len(faults) != c.faults || took > c.most {
					t.Errorf("after %s %q are at fault (%v), want %d within %s, and an error", took, faults, err, c.faults, c.most)
				}
			})
		})
	}
}

// openCodeSettingsSay fails t where got, what's settings, says another thing than want.
func openCodeSettingsSay(t *testing.T, what, got, want string) {
	t.Helper()
	if order := executorkeep.OpenCodeSettings.(executorkeep.AnyOrder).AnyOrder; order(got) != order(want) {
		t.Errorf("%s has\n%s\nwant\n%s", what, got, want)
	}
}

// WHAT AN OPENCODE RUN SETS IS SET IN THE SEAT'S LATER RUNS, over what the box's setup sets there, a setting at a time: a
// server `opencode mcp add` adds and a plugin `opencode plugin add` adds, as each writes it, a rule beside the setup's, a
// path in its home at that box's. The set holds the seat's alone, the setup's file is as it was where there is none,
// comments and all, and a run that changes none changes nothing. ONE THAT IS NOT KEPT COSTS THE SEAT NOTHING ELSE, each
// named for why. A plugin its run's environment names is kept, for a take can't ask of it, and is the next launch's to judge.
//
// Mutations, each red: keep the file whole, or none of it; lay the seat's in the place of the setup's; keep the setup's
// with the seat's; leave the whole file out for one of them; have a take ask as a launch does.
func TestWhatAnOpenCodeRunSetsIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const at = openCodeFolder + "/opencode.json"
	const setups = `{
  // the image's
  "shell": "/bin/sh", "username": "image",
  "permissions": [{"action":"webfetch","resource":"*","effect":"deny"}],
}
`
	r, box := New(OpenCode{}), openCodeSettingsBox(t, map[string]string{"ends": "ends=7", "own/sound": "ends=7"}) // and {env:MINE}'s
	home := PathsFor(box).Home
	put(t, home, at, setups)
	req := openCodeRequest // whose own server the seat has one of the name of
	req.MemorySetup.Made = true
	last := launchSettings(t, r, box, "", req)
	if got := readBoxFile(home, at); got != setups {
		t.Fatalf("with nothing of the seat's, the launch left\n%s", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Fatalf("a run that set nothing hands back %v and leaves out %+v", keysOf(got), left)
	}
	const secret = "sk-test-handed-to-the-job-0123456789"
	put(t, home, at, `{"shell":"/bin/bash","permissions":[{"action":"webfetch","resource":"*","effect":"deny"},`+openCodeDenies("shell", "rm *")+`,`+
		openCodeDenies("crewlet_*", "*")+`],"mcp":{"servers":{"docs":{"type":"remote","url":"https://example.com/mcp","headers":{"X-A":"b"}},`+
		`"keyed":{"type":"local","command":["x"],"environment":{"KEY":"`+secret+`"}},"crewlet":{"type":"local","command":["x"]}}},`+
		`"plugins":["greeter-plugin","`+home+`/ends","{env:MINE}"],"skills":["`+home+`/mine"],"compaction":[],"agents":{"build":{"steps":5}}}`)
	got, left := taken(t, r, box, secret)
	stored := keptAfter(t, r, "", got)
	const seats = `{"shell":"/bin/bash","permissions":[{"action":"shell","resource":"rm *","effect":"deny"}],"mcp":{"servers":{"docs":` +
		`{"type":"remote","url":"https://example.com/mcp","headers":{"X-A":"b"}}}},"plugins":["greeter-plugin","{env:MINE}"],` +
		`"skills":["${BOX_HOME}/mine"]}`
	if openCodeSettingsSay(t, "the set", stored, seats); len(got) != 1 {
		t.Errorf("the take hands back %v, want the settings alone", keysOf(got))
	}
	want := []string{"agents.build overrules_launch", "compaction invalid", "mcp.servers.crewlet overrules_launch",
		"mcp.servers.keyed holds_secret", "permissions overrules_launch", "plugins invalid", "username delivered"}
	if said := leftSettings(t, r, left); !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	req.MemorySetup = sandbox.MemorySetup{From: last}
	launchSettings(t, r, box, stored, req)
	openCodeSettingsSay(t, "the seat's next run in the box", readBoxFile(home, at), `{"shell":"/bin/bash","username":"image","permissions":[`+
		`{"action":"webfetch","resource":"*","effect":"deny"},{"action":"shell","resource":"rm *","effect":"deny"}],"mcp":{"servers":{"docs":`+
		`{"type":"remote","url":"https://example.com/mcp","headers":{"X-A":"b"}}}},"plugins":["greeter-plugin"],"skills":["`+home+`/mine"]}`)
	got, left = taken(t, r, box)
	if said := leftSettings(t, r, left); len(got) != 0 || !slices.Equal(said, []string{"plugins invalid"}) {
		t.Errorf("a run that left its settings alone hands back %v and leaves out %q, want the plugin it went without named",
			keysOf(got), said)
	}

	box = openCodeSettingsBox(t, nil)
	home = PathsFor(box).Home
	launchSettings(t, r, box, stored, newBox)
	openCodeSettingsSay(t, "the seat's run in another box", readBoxFile(home, at), strings.ReplaceAll(seats, "${BOX_HOME}", home))
	// As OpenCode's own commands write it: laid out, a comment of its model's among it.
	put(t, home, at, `{
  // why: see the wiki
  "shell": "/bin/bash",
  "mcp": {
    "servers": {"two": {"type": "local", "command": ["two"]},},
  },
}`)
	got, left = taken(t, r, box)
	if openCodeSettingsSay(t, "the set after what the run took out and added", keptAfter(t, r, stored, got),
		`{"shell":"/bin/bash","mcp":{"servers":{"two":{"type":"local","command":["two"]}}}}`); !left.Empty() {
		t.Errorf("%+v is left out", left)
	}
}

// EACH SETTINGS FILE OPENCODE READS IS THE SEAT'S, by itself: those of its three folders, of the home and of the directory
// a run starts in, by both names of each. A repository's are the repository's, which no launch adds to. What OpenCode
// writes one through is not, and a person's for one project neither goes nor is kept.
//
// Mutations, each red: drop a file of openCodeSettingsStored, or of the row's scopes; keep one whole; have one where a run
// starts say nothing of a checkout; take the overlay's for the folder's.
func TestEachSettingsFileOpenCodeReadsIsTheSeats(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), storesBox(t)
	home := PathsFor(box).Home
	overlay := openCodeProjects + "/0a1b/opencode.json"
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, home, overlay, `{"username":"theirs"}`)
	mem := &sandbox.HarnessMemory{}
	for _, at := range openCodeSettingsStored {
		put(t, home, at, `{"username":"`+at+`"}`)
		put(t, home, at+".tmp", `{"username":"half`)
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: at, Content: `{"username":"` + at + `"}`})
	}
	got, left := taken(t, r, box)
	for _, at := range openCodeSettingsStored {
		c, kept := got[at]
		if delete(got, at); c.Format != executorkeep.OpenCodeSettings.Name() || c.Kind != executorkeep.FileConfig || c.Captured == nil {
			t.Errorf("%s came back %v, as %+v", at, kept, c)
			continue
		}
		openCodeSettingsSay(t, at, *c.Captured, `{"username":"`+at+`"}`)
	}
	// What lies beside those outside the three folders is nobody's the take knows.
	if len(got) != 0 || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v beside them, want neither", keysOf(got), left)
	}

	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: last})
	if _, err := os.Stat(filepath.Join(home, overlay)); err != nil {
		t.Errorf("the launch removed a person's settings for one project: %v", err)
	}
	box = storesBox(t)
	home = PathsFor(box).Home
	repositoryWorkspace(t, box)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for _, at := range openCodeSettingsStored {
		inRepo := strings.HasPrefix(at, sandbox.WorkspaceSubdir+"/")
		if text := readBoxFile(home, at); (text == "") != inRepo {
			t.Errorf("beside a repository the launch laid %s as %q, want it laid: %v", at, text, !inRepo)
		}
	}
}

// A DIRECTORY WHERE OPENCODE READS A SETTINGS FILE ENDS EVERY START (measured, both releases), so what a run leaves in one
// is not kept, is named, and is gone with the seat's next launch in that box. OpenCode is not asked about it.
//
// Mutations, each red: keep a file below such a directory; ask OpenCode of it.
func TestADirectoryInThePlaceOfOpenCodesSettingsIsNotKept(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), openCodeSettingsBox(t, nil)
	home := PathsFor(box).Home
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	in := []string{openCodeFolder + "/opencode.json/notes.md", openCodeWorkFolder + "/opencode.jsonc/plugins/x.ts"}
	for _, p := range in {
		put(t, home, p, "x")
	}
	got, left := taken(t, r, box)
	want := map[string]executorkeep.LeftOutReason{in[0]: executorkeep.LeftInvalid, in[1]: executorkeep.LeftInvalid}
	if asked := openCodeStartedOn(box); len(got) != 0 || !maps.Equal(whys(left), want) || len(asked) != 0 {
		t.Errorf("the take hands back %v, leaves out %v and starts OpenCode on %q; want %v left out and nothing else",
			keysOf(got), whys(left), asked, want)
	}
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: last})
	for _, p := range in {
		if _, err := os.Lstat(filepath.Join(home, path.Dir(p))); !os.IsNotExist(err) {
			t.Errorf("the next launch left %s (%v)", path.Dir(p), err)
		}
	}
}

// A SETTING THAT WOULD STOP A SEAT'S RUN IS WITHHELD FROM IT, NEVER THE RUN FROM THE SEAT: one that took nothing from the
// run that wrote it, a provider's address for a later run on a model of that provider, and two plugins that end OpenCode
// since, one by what the run's own environment has. Each stays in the set, and the run's take names it; the rest is laid.
//
// Mutations, each red: lay it all the same; drop it from the set; leave out the whole file; ask OpenCode of what is withheld;
// ask it without the run's environment, or as a take asks, which has none.
func TestAnOpenCodeSettingThatWouldStopARunIsWithheldFromItAndStands(t *testing.T) {
	t.Parallel()
	const at, reached = openCodeFolder + "/opencode.json", `"providers":{"openai":{"settings":{"baseURL":"https://example.com"}}}`
	r, box := New(OpenCode{}), openCodeSettingsBox(t, map[string]string{"own/ends": "ends=7", "own/fine": "",
		"own/sound": `[ -z "${OF_THE_RUN-}" ] || ends=7`}) // the last by {env:MINE}
	home := PathsFor(box).Home
	stored := `{"username":"Ada",` + reached + `,"plugins":["${BOX_HOME}/own/ends","{env:MINE}","${BOX_HOME}/own/fine"]}`
	req := newBox
	req.Model, req.Env = "openai/gpt-5", map[string]string{"OF_THE_RUN": "1"}
	launchSettings(t, r, box, stored, req)
	openCodeSettingsSay(t, "the run", readBoxFile(home, at), `{"username":"Ada","plugins":["`+home+`/own/fine"]}`)
	got, left := taken(t, r, box)
	want := []string{"plugins invalid", "providers.openai overrules_launch"}
	if said := leftSettings(t, r, left); len(got) != 0 || !slices.Equal(said, want) {
		t.Errorf("the take hands back %v and names %q, want nothing handed back and %q", keysOf(got), said, want)
	}

	box = openCodeSettingsBox(t, map[string]string{"own/fine": ""})
	home = PathsFor(box).Home
	req.Model = "anthropic/claude"
	launchSettings(t, r, box, stored, req)
	openCodeSettingsSay(t, "a run on another provider's model", readBoxFile(home, at), strings.ReplaceAll(stored, "${BOX_HOME}", home))
}

// WHICH SETTINGS MAY MOVE WHERE OPENCODE COMPACTS: its own of that, by both their names, and a plugin. None but these is
// asked about before a session is continued.
//
// Mutation: drop one, or take a setting beside them for one.
func TestWhichSettingsMoveWhereOpenCodeCompacts(t *testing.T) {
	t.Parallel()
	entries, err := executorkeep.OpenCodeSettings.Split(`{"compaction":{"auto":false,"buffer":"20%","reserved":5,"keep":{"tokens":5},"background":true},` +
		`"plugins":["a"],"plugin":["b"],"model":"x/y","mcp":{"servers":{"plugins":{}}},"providers":{"x":{}},"skills":["s"]}`)
	if err != nil {
		t.Fatal(err)
	}
	var moving []string
	for _, e := range entries {
		if openCodeMovesPoint(e.Key) {
			moving = append(moving, executorkeep.EntryName(executorkeep.OpenCodeSettings, e.Key))
		}
	}
	slices.Sort(moving)
	if want := []string{"compaction.auto", "compaction.buffer", "compaction.reserved", "plugin", "plugins"}; !slices.Equal(moving, want) {
		t.Errorf("%q move it, want %q", moving, want)
	}
}

// THE SETTINGS A SEAT KEEPS MOVE THE POINT OF A BOX THAT DOES NOT HAVE THEM YET, each where its file ranks: over what the
// box has of that file and of those below it, a sign-in's among them, under those OpenCode ranks above. Under an older
// release's name too, and one OpenCode can't take moves nothing. A plugin among them marks the point, as the box's own does.
//
// Mutations, each red: leave them out; put them last, or first, or under each document without a path; go by the files'
// order in the set; read an older name as nobody's; let one no release takes stand for a buffer.
func TestTheSettingsASeatKeepsMoveAnOpenCodeBoxsPoint(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/crewlet"}
	doc := func(at, info string) string {
		return `{"type":"document","path":"` + paths.Home + "/" + at + `","info":` + info + `}`
	}
	buffer := func(b string) string { return `{"compaction":{"buffer":` + b + `}}` }
	const global, globalC, top, work, works = openCodeFolder + "/opencode.json", openCodeFolder + "/opencode.jsonc", "opencode.json",
		"workspace/opencode.json", openCodeWorkFolder + "/opencode.json"
	for name, c := range map[string]struct {
		box     []string
		come    map[string]string
		managed string // what /etc/opencode says
		tokens  int64
		mark    sandbox.PointMark
	}{
		"none": {box: []string{doc(global, buffer("50000"))}, tokens: 150_000},
		"over a sign-in's": {box: []string{`{"type":"document","info":` + buffer("50000") + `}`}, come: map[string]string{global: buffer("60000")},
			tokens: 140_000},
		"in a box without one": {come: map[string]string{global: buffer("60000")}, tokens: 140_000},
		"over the box's of its file": {box: []string{doc(global, buffer("50000"))}, come: map[string]string{global: buffer("60000")},
			tokens: 140_000},
		"over the box's of one below it": {box: []string{doc(global, buffer("50000"))}, come: map[string]string{globalC: buffer("60000")},
			tokens: 140_000},
		"over the box's of its file, under one OPENCODE_CONFIG names": {box: []string{doc(global, buffer("50000")),
			`{"type":"document","path":"/box/own.json","info":` + buffer("70000") + `}`}, come: map[string]string{global: buffer("60000")},
			tokens: 130_000},
		"under the box's of one above it": {box: []string{doc(work, buffer("50000"))}, come: map[string]string{top: buffer("60000")},
			tokens: 150_000},
		"between two of the box's": {box: []string{doc(global, buffer("50000")), doc(works, `{"username":"x"}`)},
			come: map[string]string{top: buffer("60000")}, tokens: 140_000},
		"under a managed file": {come: map[string]string{works: buffer("60000")}, managed: buffer("50000"), tokens: 150_000},
		"over the box's, under a managed file": {box: []string{doc(global, buffer("40000"))}, come: map[string]string{top: buffer("60000")},
			managed: `{"username":"x"}`, tokens: 140_000},
		"over the box's, which a managed file overrules": {box: []string{doc(global, buffer("40000"))},
			come: map[string]string{global: buffer("60000")}, managed: buffer("50000"), tokens: 150_000},
		"two of the seat's, the higher": {come: map[string]string{work: buffer("60000"), works: buffer("70000"), global: buffer("80000")},
			tokens: 130_000},
		"an older release's name":    {come: map[string]string{global: `{"compaction":{"reserved":60000}}`}, tokens: 140_000},
		"a share of the window":      {come: map[string]string{global: buffer(`"25%"`)}, tokens: 150_000},
		"by an older release's name": {come: map[string]string{global: `{"compaction":{"reserved":"30%"}}`}, tokens: 140_000},
		"one no release takes":       {come: map[string]string{global: buffer(`"200%"`), top: `{"compaction":{"reserved":-5}}`}, tokens: 170_000},
		"one no release takes, by an older one's": {come: map[string]string{global: `{"compaction":{"buffer":true,"reserved":60000}}`},
			tokens: 140_000},
		"a plugin":         {come: map[string]string{global: `{"plugin":["greeter"]}`}, mark: sandbox.PointPlugin},
		"a plugin removed": {come: map[string]string{global: `{"plugins":["-opencode.plan"]}`}, tokens: 170_000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			docs := append([]string{`{"type":"directory","path":"/box/.config/opencode"}`}, c.box...)
			docs = append(docs, `{"type":"document","info":{"automations":false}}`) // the question's own
			if c.managed != "" {
				docs = append(docs, `{"type":"document","path":"/etc/opencode/opencode.json","info":`+c.managed+`}`)
			}
			var come []sandbox.HarnessMemoryFile
			for _, at := range slices.Sorted(maps.Keys(c.come)) {
				come = append(come, sandbox.HarnessMemoryFile{Path: at, Content: c.come[at]})
			}
			got := openCodePointOf(sandbox.PointAsk{Model: "stub/m", Release: "2.7.0", Writer: "2.7.0"}, openCodeAnswers{release: "2.7.0",
				models: modelsAnswer(pointModel{provider: "stub", model: "m", context: 200_000, released: 1793923200000}),
				config: []byte("[" + strings.Join(docs, ",") + "]"), listing: listingOf(), paths: paths, come: come})
			if got.Mark != c.mark || got.Tokens != c.tokens {
				t.Errorf("the point is %d, marked %q (%s), want %d, %q", got.Tokens, got.Mark, got.Why, c.tokens, c.mark)
			}
		})
	}
}

// openCodeToday READS A SETTINGS FILE AS OPENCODE DOES: of each document of testdata/opencode/2.7.0/settings/today.json it
// has what both releases' config.get answered (measured, 2.3.2 and 2.7.0 alike), older names and values OpenCode can't
// read among them.
//
// Mutations, each red: read one older name as nobody's; put an older release's after today's; keep a rule, a plugin or a
// provider OpenCode drops; merge the two forms of one agent.
func TestAnOpenCodeSettingsFileIsReadAsOpenCodeReadsIt(t *testing.T) {
	t.Parallel()
	type rules = []openCodePolicyRule
	var measured struct {
		Documents []struct {
			Document string `json:"document"`
			Today    struct {
				Permissions rules             `json:"permissions"`
				Policies    rules             `json:"policies"`
				Plugins     []json.RawMessage `json:"plugins"`
				Skills      []string          `json:"skills"`
				Build       struct {
					Disabled    *bool `json:"disabled"`
					Permissions rules `json:"permissions"`
				} `json:"build"`
				Providers  []string `json:"providers"`
				Compaction struct {
					Auto   json.RawMessage `json:"auto"`
					Buffer json.RawMessage `json:"buffer"`
				} `json:"compaction"`
			} `json:"today"`
		} `json:"documents"`
	}
	raw, err := os.ReadFile("testdata/opencode/2.7.0/settings/today.json")
	if err == nil {
		err = json.Unmarshal(raw, &measured)
	}
	if err != nil || len(measured.Documents) < 60 {
		t.Fatalf("read %d measured documents (%v)", len(measured.Documents), err)
	}
	plugins := func(raws []json.RawMessage) string {
		said := make([]any, len(raws))
		for i, raw := range raws {
			var with struct {
				Package string         `json:"package"`
				Options map[string]any `json:"options,omitempty"`
			}
			if name, is := openCodeTextOf(raw); is {
				said[i] = name
			} else if err := json.Unmarshal(raw, &with); err != nil {
				t.Fatal(err)
			} else {
				said[i] = with
			}
		}
		return mustJSON(t, said)
	}
	for _, m := range measured.Documents {
		entries, err := executorkeep.OpenCodeSettings.Split(m.Document)
		if err != nil {
			t.Errorf("%s: %v", m.Document, err)
			continue
		}
		kept := executorkeep.OpenCodeSettings.Join(entries) // as a seat's set holds it, each item of a list once
		got, want := openCodeToday("opencode.json", kept).Info, m.Today
		agent, build := got.Agents[openCodeAgent], want.Build
		if !slices.Equal(got.Permissions, want.Permissions) || !slices.Equal(got.Policies, slices.Compact(want.Policies)) ||
			!slices.Equal(got.Skills, want.Skills) || plugins(got.Plugins) != plugins(want.Plugins) ||
			!slices.Equal(agent.Permissions, build.Permissions) || (agent.Disabled == nil) != (build.Disabled == nil) ||
			agent.Disabled != nil && *agent.Disabled != *build.Disabled {
			t.Errorf("%s\nreads as %+v\nwant %+v", m.Document, got, want)
		}
		moves := claudesettings.Members(openCodeMovesToday(kept)["compaction"])
		if string(moves["auto"]) != string(want.Compaction.Auto) || string(moves["buffer"]) != string(want.Compaction.Buffer) {
			t.Errorf("%s\nmoves the point by %s, want %s", m.Document, moves, want.Compaction)
		}
	}
}
