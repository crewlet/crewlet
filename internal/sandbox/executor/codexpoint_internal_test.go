package executor

import (
	"cmp"
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexPointStandIn answers the point's question as Codex does: its release, the
// configuration it settles on, by the id of the request that asked it, and its
// catalogue, each the file of that name in the box's home. It ends where the
// home holds no configuration, as Codex does where it cannot read its own, and
// keeps how each start was made: the arguments, CODEX_HOME and the launch's key.
const codexPointStandIn = `#!/bin/sh
printf '%s\n' "$*|$CODEX_HOME|$OPENAI_API_KEY" >> "$HOME/starts"
case "$1" in
--version) [ ! -f "$HOME/version" ] || cat "$HOME/version" ;;
app-server)
	while read -r line; do
		case "$line" in
		*'"method":"initialize"'*) echo '{"id":1,"result":{"userAgent":"stand-in"}}' ;;
		*'"method":"config/read"'*)
			printf '%s\n' "$line" > "$HOME/asked"
			[ -f "$HOME/config" ] || exit 1
			cat "$HOME/config" ;;
		esac
	done ;;
debug) [ ! -f "$HOME/models" ] || cat "$HOME/models" ;;
esac
`

// codexPointBox is a box whose Codex answers with files, by the names its
// stand-in reads them by.
func codexPointBox(t *testing.T, files map[string]string) sandbox.Sandbox {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(t.Context()) })
	if err = NewCodex().Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	WriteHostProgram(t, PathsFor(box).BinDir()+"/codex", codexPointStandIn)
	for name, body := range files {
		if body == "" {
			continue
		}
		if err = box.WriteFile(t.Context(), box.Home()+"/"+name, []byte(body+"\n")); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	return box
}

// codexPointCatalogue is a box's model catalogue, in the shape and at the size
// 0.171.0 and 0.179.0 print one (920 and 1,007 KB, most of it each model's
// prompts): a model of each kind the point's rule tells apart.
var codexPointCatalogue = `{"models":[
{"slug":"wordy","context_window":272000,"comp_hash":"2911","base_instructions":"` +
	strings.Repeat("Prompt. ", 125_000) + `"},
{"slug":"gpt-of-next-year","context_window":1000000,"max_context_window":1000000,"auto_compact_token_limit":null,"comp_hash":"4100"},
{"slug":"raisable","context_window":272000,"max_context_window":872000,"comp_hash":"3000"},
{"slug":"limited","context_window":500000,"auto_compact_token_limit":400000,"comp_hash":"3000"},
{"slug":"budgeted","context_window":500000,"comp_hash":"3000","model_messages":{"token_budget":{"enabled":true}}},
{"slug":"reserved","context_window":500000,"effective_context_window_percent":80,"comp_hash":"3000"},
{"slug":"windowless","comp_hash":"3000"},
{"slug":"hashless","context_window":300000,"comp_hash":null}]}`

// A CODEX POINT IS THE BOX'S OWN WORD: nine tenths of the window its catalogue
// gives the launch's model, whatever the model, or what of it that model may use
// where that is less, moved and limited as its configuration says and Codex takes
// it, anchored on that model's hash. And no
// point where the box states none this build can use: no answer, no model, one
// its catalogue lacks or gives no window, a limit that counts a part of the
// session, a token budget, another release. A mark quotes nothing of the
// configuration but the model, since it can hold a credential.
//
// Mutation: read the window or the limit of a table, take a limit past nine
// tenths or past the usable part, or a window past the catalogue's most, pass
// over either answer missing, or quote the configuration, and its row goes red.
func TestACodexPointIsTheBoxsOwnWord(t *testing.T) {
	t.Parallel()
	const secret = "a-credential-of-the-box"
	// config is what Codex answers it settles on, keys its own.
	config := func(model, keys string) string {
		return `{"id":2,"result":{"config":{"model":"` + model + `"` + keys + `,"mcp_servers":{"docs":{"http_headers":` +
			`{"Authorization":"Bearer ` + secret + `"}}}},"layers":[]}}`
	}
	for _, tc := range []struct {
		name, config, models string
		release, version     string
		writer               string
		tokens               int64
		anchor               string
		mark                 sandbox.PointMark
		why                  string
	}{
		{name: "a model it lists", config: config("gpt-of-next-year", ""), tokens: 900_000, anchor: "4100"},
		{name: "a model of no hash", config: config("hashless", ""), tokens: 270_000},
		{name: "a window the configuration sets", config: config("raisable", `,"model_context_window":400000`),
			tokens: 360_000, anchor: "3000"},
		{name: "one past the catalogue's most", config: config("raisable", `,"model_context_window":2000000`),
			tokens: 784_800, anchor: "3000"},
		{name: "a limit the configuration sets", config: config("raisable", `,"model_auto_compact_token_limit":100000`),
			tokens: 100_000, anchor: "3000"},
		{name: "one past nine tenths", config: config("raisable", `,"model_auto_compact_token_limit":900000`),
			tokens: 244_800, anchor: "3000"},
		{name: "the catalogue's limit", config: config("limited", ""), tokens: 400_000, anchor: "3000"},
		{name: "the configuration's over the catalogue's",
			config: config("limited", `,"model_auto_compact_token_limit":420000`), tokens: 420_000, anchor: "3000"},
		{name: "a usable part under nine tenths", config: config("reserved", ""), tokens: 400_000, anchor: "3000"},
		{name: "of a window the configuration sets", config: config("reserved", `,"model_context_window":300000`),
			tokens: 240_000, anchor: "3000"},
		{name: "a limit past it", config: config("reserved", `,"model_auto_compact_token_limit":430000`),
			tokens: 400_000, anchor: "3000"},
		{name: "a budget the configuration turns off", config: config("budgeted", `,"features":{"token_budget":false}`),
			tokens: 450_000, anchor: "3000"},
		{name: "one its table turns off", config: config("budgeted", `,"features":{"token_budget":{"enabled":false}}`),
			tokens: 450_000, anchor: "3000"},
		{name: "the release the box says", config: config("limited", ""), version: "codex-cli " + codexCarryRelease,
			tokens: 400_000, anchor: "3000"},

		{name: "a budget the catalogue turns on", config: config("budgeted", ""),
			mark: sandbox.PointSettings, why: "token budget"},
		{name: "a budget the configuration turns on", config: config("limited", `,"features":{"token_budget":true}`),
			mark: sandbox.PointSettings, why: "token budget"},
		{name: "a budget's own table", config: config("limited", `,"features":{"token_budget":{"reminder":5}}`),
			mark: sandbox.PointSettings, why: "token budget"},
		{name: "a limit of a part of the session",
			config: config("limited", `,"model_auto_compact_token_limit_scope":"body_after_prefix"`),
			mark:   sandbox.PointSettings, why: "model_auto_compact_token_limit_scope is set"},
		{name: "a model the catalogue lacks", config: config("gpt-zeta-9", ""),
			mark: sandbox.PointAbsent, why: "lists no gpt-zeta-9"},
		{name: "a model of no window", config: config("windowless", ""),
			mark: sandbox.PointDefaulted, why: "nothing states the window of windowless"},
		{name: "no model named", config: `{"id":2,"result":{"config":{"model":null}}}`,
			mark: sandbox.PointNoModel, why: "names a model"},
		{name: "a blank one", config: config("", ""), mark: sandbox.PointNoModel, why: "names a model"},
		{name: "no configuration", mark: sandbox.PointUnread, why: "did not answer which configuration"},
		{name: "a configuration refused", config: `{"id":2,"error":{"code":-32600,"message":"` + secret + `"}}`,
			mark: sandbox.PointUnread, why: "did not answer which configuration"},
		{name: "a catalogue cut short", config: config("limited", ""), models: codexPointCatalogue[:200],
			mark: sandbox.PointUnread, why: "catalogue did not read"},
		{name: "one past what is read", config: config("limited", ""),
			models: codexPointCatalogue + strings.Repeat(" ", pointAnswerBytes), mark: sandbox.PointUnread, why: "it is past"},
		{name: "a newer release", config: config("limited", ""), release: "0.999.0", tokens: 400_000, anchor: "3000"},
		{name: "a newer one the box says", config: config("limited", ""), version: "codex-cli 0.999.0",
			tokens: 400_000, anchor: "3000"},
		{name: "a release below the floor", config: config("limited", ""), release: "0.170.0",
			mark: sandbox.PointRelease, why: "0.170.0, older than"},
		{name: "one the box says is", config: config("limited", ""), version: "codex-cli 0.170.0",
			mark: sandbox.PointRelease, why: "0.170.0, older than"},
		{name: "one that is no release", config: config("limited", ""), release: "nightly",
			mark: sandbox.PointRelease, why: "named no release"},
		{name: "a session a newer release wrote", config: config("limited", ""), writer: "0.999.0",
			mark: sandbox.PointPair, why: "0.999.0"},
		{name: "one no release is named for", config: config("limited", ""), writer: "none",
			mark: sandbox.PointPair, why: "named no release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			models := tc.models
			if models == "" {
				models = codexPointCatalogue
			}
			box := codexPointBox(t, map[string]string{"config": tc.config, "models": models, "version": tc.version})
			ask := sandbox.PointAsk{Release: codexCarryRelease, Writer: codexCarryRelease}
			if tc.release != "" {
				ask.Release = tc.release
			}
			if tc.version != "" {
				ask.Release = ""
			}
			if tc.writer != "" {
				ask.Writer = tc.writer
			}
			point, err := NewCodex().ReadBoxPoint(t.Context(), box, ask)
			if err != nil {
				t.Fatalf("ReadBoxPoint: %v", err)
			}
			if point.Mark != tc.mark || point.Tokens != tc.tokens || point.Anchor != tc.anchor || point.Never ||
				point.Charge != codexChargeBytes {
				t.Fatalf("the point reads %+v, want %d tokens on anchor %q, mark %q", point, tc.tokens, tc.anchor, tc.mark)
			}
			ran := cmp.Or(tc.release, strings.TrimPrefix(tc.version, "codex-cli "), codexCarryRelease)
			if tc.mark == "" && point.Release != ran {
				t.Errorf("the point is of release %q, want the box's %s", point.Release, ran)
			}
			if !strings.Contains(point.Why, tc.why) || strings.Contains(point.Why, secret) {
				t.Errorf("the mark says %q, want it to say %q and quote nothing of the configuration", point.Why, tc.why)
			}
		})
	}
}

// THE CODEX QUESTION IS ASKED AS THE RUN WILL START AND LEAVES NOTHING BEHIND:
// both starts on the box's own Codex home, under the launch's environment and
// the posture its server gets, its model named where the launch names one, a
// login in the home left aside where the launch holds a key, the configuration
// of the directory the run starts in, the server kept from fetching plugins, and
// its answers' directory removed as it ends, whatever a run left there before it.
//
// Mutation: ask under another home, drop the posture from either start, name no
// model or an empty one, read the home's login beside a key, ask of another
// directory, leave the server its plugins, start with a plain `rm -rf`, or leave
// the answers, and this goes red.
func TestTheCodexPointIsAskedAsTheRunStarts(t *testing.T) {
	t.Parallel()
	for model, key := range map[string]string{"gpt-of-next-year": "", "": "the entry's"} {
		env := map[string]string{"OPENAI_API_KEY": "the launch's"}
		if key != "" {
			env[codexKeyEnv] = key
		}
		box := codexPointBox(t, map[string]string{"models": codexPointCatalogue,
			"config": `{"id":2,"result":{"config":{"model":"gpt-of-next-year"}}}`})
		run := func(cmd string) string {
			t.Helper()
			res, err := box.Exec(t.Context(), cmd, sandbox.ExecOptions{Env: env})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("%s: %v (exit %d) %s", cmd, err, res.ExitCode, res.Stderr)
			}
			return strings.TrimSpace(res.Stdout)
		}
		answers := PathsFor(box).CodexPoint()
		leftDir(t, answers)
		if point, err := NewCodex().ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: model, Release: codexCarryRelease,
			Writer: codexCarryRelease, Env: env}); err != nil || point.Tokens != 900_000 {
			t.Fatalf("model %q: the point reads %+v, %v", model, point, err)
		}
		// THE POSTURE AS THE SHELL HANDS IT ON, unquoted, joined as the
		// stand-in joins its arguments.
		posture := run(`set -- ` + strings.Join(codexPosture(sandbox.RunRequest{Model: model}), " ") + `; printf '%s\n' "$*"`)
		if strings.Contains(posture, `model="`) != (model != "") || strings.Contains(posture, codexMemoryStore) != (key != "") {
			t.Fatalf("model %q, key %q: the launch's posture is %s", model, key, posture)
		}
		under := "|" + PathsFor(box).CodexHome() + "|the launch's"
		want := []string{"app-server " + posture + " -c features.plugins=false" + under, "debug models " + posture + under}
		if starts := strings.Split(run(`cat "$HOME/starts"`), "\n"); strings.Join(starts, "\n") != strings.Join(want, "\n") {
			t.Errorf("model %q: Codex was started as\n%s\nwant\n%s", model, strings.Join(starts, "\n"), strings.Join(want, "\n"))
		}
		var asked struct {
			Params struct {
				Cwd string `json:"cwd"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(run(`cat "$HOME/asked"`)), &asked); err != nil || asked.Params.Cwd != run("pwd -P") {
			t.Errorf("model %q: the configuration was asked of %q (%v), want the start directory", model, asked.Params.Cwd, err)
		}
		if left := run(`[ ! -e ` + answers + ` ] || ls -A ` + answers); left != "" {
			t.Errorf("model %q: the question left its answers: %s", model, left)
		}
	}
}
