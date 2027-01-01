package executor

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// claudeSettledStandIn says where it compacts and which agent the session runs as by the settings files
// Claude Code reads, a later one over an earlier, passing over one with a value it can't read (a `model`
// that is a number). In the directory %s it keeps how it was started, where, and those files.
const claudeSettledStandIn = `#!/bin/sh
at='%s'; w=967000; a=
printf '%%s\n' "$*" > "$at/args"; pwd > "$at/in"; : > "$at/read"
for f in "$CLAUDE_CONFIG_DIR/settings.json" .claude/settings.json .claude/settings.local.json; do
	t=$(tr -d ' \t\n' < "$f" 2> /dev/null); printf '%%s\n' "$t" >> "$at/read"
	case $t in *'"model":5'*) continue ;; esac
	v=$(printf '%%s' "$t" | sed -n 's/.*"autoCompactWindow":\([0-9]*\).*/\1/p'); w=${v:-$w}
	case $t in *'"agent":"'*) a=$(printf '%%s' "$t" | sed 's/.*"agent":"\([^"]*\)".*/\1/') ;; esac
done
while read -r line; do
	case $line in
	*get_context_usage*) id=usage said='{"autoCompactThreshold":'$w',"isAutoCompactEnabled":true}' ;;
	*) id=settings said='{"effective":{"agent":"'$a'"}}' ;;
	esac
	printf '{"type":"control_response","response":{"request_id":"%%s","response":%%s}}\n' "$id" "$said"
done
`

// codexSettledStandIn is a Codex that settles on the settings of its home, under a layer over that home's where the
// box holds one's limit in `managed`, and between the two on those of the directory it is asked in where its home
// trusts one, which it else states as a layer that is not loaded, as Codex does, and always states so one of a
// directory above it, where the box holds that one's limit in `above`.
const codexSettledStandIn = `#!/bin/sh
said() { sed -n "s/^$2 = //p" "$1/config.toml" 2> /dev/null; }
own() { o=; for k in model model_context_window model_auto_compact_token_limit model_auto_compact_token_limit_scope model_catalog_json; do
	v=$(said "$1" "$k"); [ -z "$v" ] || o=$o${o:+,}\"$k\":$v; done; echo "{$o}"; }
settled() { v=; [ -z "$loads" ] || v=$(said .codex "$1"); [ -n "$v" ] || v=$(said "$CODEX_HOME" "$1"); echo "${v:-$2}"; }
case "$1" in
app-server)
	over=; there=; loads=; why='To load it, add \"it\" as a trusted project in /home/config.toml.'
	case $(said "$CODEX_HOME" trust_level) in '"trusted"') loads=1 ;; '"untrusted"') why='\"it\" is marked as untrusted' ;; esac
	[ ! -d .codex ] || { there='{"name":{"type":"project","dotCodexFolder":"'$(pwd -P)'/.codex"},"config":'$(own .codex)
		[ -n "$loads" ] || there=$there',"disabledReason":"'$why'"'; there=$there'},'; }
	[ ! -f "$HOME/above" ] || there=$there'{"name":{"type":"project","dotCodexFolder":"/above/.codex"},"config":{"model_auto_compact_token_limit":'$(cat "$HOME/above")'},"disabledReason":"'$why'"},'
	limit=$(settled model_auto_compact_token_limit null)
	[ ! -f "$HOME/managed" ] || { limit=$(cat "$HOME/managed"); over='{"name":{"type":"mdm"},"config":{"model_auto_compact_token_limit":'$limit'}},'; }
	while read -r line; do
		case $line in
		*'"method":"initialize"'*) echo '{"id":1,"result":{"userAgent":"stand-in"}}' ;;
		*'"method":"config/read"'*) printf '%s\n' '{"id":2,"result":{"config":{"model":'"$(settled model '"raisable"')"',"model_context_window":'"$(settled model_context_window null)"',"model_auto_compact_token_limit":'"$limit"',"model_auto_compact_token_limit_scope":'"$(settled model_auto_compact_token_limit_scope null)"'},"layers":['"$over$there"'{"name":{"type":"user"},"config":'"$(own "$CODEX_HOME")"'}]}}' ;;
		esac
	done ;;
debug) cat "$HOME/models" ;;
esac
`

// qwenSettledStandIn is a Qwen Code that says it is RELEASE, and over ACP states where it compacts by the window its
// settings files give its model: those of its home, over them those of the directory it is asked in, and over both its
// system settings.
const qwenSettledStandIn = `#!/bin/sh
[ "$1" = --acp ] || { echo RELEASE; exit 0; }
window=200000
for f in "$HOME/.qwen/settings.json" .qwen/settings.json "$QWEN_CODE_SYSTEM_SETTINGS_PATH"; do
	v=$(cat "$f" 2> /dev/null | tr -d ' \t\n' | sed -n 's/.*"contextWindowSize":\([0-9]*\).*/\1/p'); window=${v:-$window}
done
while read -r line; do
	case $line in
	*'"method":"initialize"'*) said='{"agentInfo":{"version":"RELEASE"}}' ;;
	*'"method":"session/new"'*) said='{"sessionId":"s"}' ;;
	*) said='{"usage":{"breakdown":{"thresholds":{"auto":'$((window - 33000))'}}}}' ;;
	esac
	printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')" "$said"
done
`

// settledBox is a box whose harness, r's, is its stand-in above, and the directory Claude Code's keeps what it saw in.
func settledBox(t *testing.T, r *Runner) (box sandbox.Sandbox, saw string) {
	t.Helper()
	_, box, _ = memoryBox(t)
	paths, saw := PathsFor(box), t.TempDir()
	name, program := "/claude", strings.ReplaceAll(strings.Replace(claudeSettledStandIn, "%s", saw, 1), "%%", "%")
	switch r.harness.Name() {
	case CodexName:
		name, program = "/codex", codexSettledStandIn
		put(t, paths.Home, "models", codexPointCatalogue)
	case QwenCodeName:
		name, program = "/qwen", strings.ReplaceAll(qwenSettledStandIn, "RELEASE", qwenRelease())
		node := prereqtest.OnPath(t, "node", "Qwen Code's question runs under it", "install any current node")
		writeHostProgram(t, paths.BinDir()+"/node", []byte("#!/bin/sh\nexec "+shellword.Quote(node)+` "$@"`+"\n"), 0o755)
	}
	if err := errors.Join(os.MkdirAll(paths.BinDir(), 0o755),
		programtest.WriteFile(paths.BinDir()+name, []byte(program), 0o755)); err != nil {
		t.Fatal(err)
	}
	return box, saw
}

// setOfFiles is a seat's set holding files, by their stored paths.
func setOfFiles(files map[string]string) *sandbox.HarnessMemory {
	mem := &sandbox.HarnessMemory{}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: files[p]})
	}
	return mem
}

// A CONTINUED SESSION IS JUDGED BY THE SETTINGS ITS RUN STARTS WITH. The box is asked where its harness compacts
// before the run's start lays what the seat keeps there, so what that start will change is asked about too: the
// answer is the one the box gives once the start is done, or none, where no question can go by the change.
//
// Mutations, each red: hand the question nothing of the seat's, or all of it; ask Claude Code of its home's settings
// in one file with the workspace's, or of the workspace's before the home's; put what the seat keeps for Codex over a
// layer above its home, or for Qwen Code over the file above its own; pass over what a setting of Qwen Code's no longer
// says, or an older release's name for one; read a box made for the job as the job before's; pass over what that job changed, or what it
// took out of the setup's; lay what a start leaves alone (a repository's, behind a link, a file it can't part, a folder
// whose setup is not known), or have it undo what a job changed there; or leave alone what it lays.
func TestAPointIsTheOneTheRunStartsWith(t *testing.T) {
	t.Parallel()
	const (
		home, work, local = claudeSettingsStored, claudeWorkSettingsStored, claudeWorkLocalSettingsStored
		codexs, there     = codexConfigStored, codexWorkConfigStored
		qwens, qwenWorks  = qwenSettingsStored, qwenWorkSettingsStored
		dark              = `{"theme":"dark"}`
		limit             = "model_auto_compact_token_limit = "
	)
	window := func(n int) string { return `{"autoCompactWindow":` + strconv.Itoa(n) + `}` }
	generates := func(says string) string { return `{"model":{"generationConfig":{` + says + `}}}` }
	models := func(n int) string { return generates(`"contextWindowSize":` + strconv.Itoa(n)) } // compacts 33,000 below
	type files = map[string]string
	for name, tc := range map[string]struct {
		setups files                            // what the box's setup left, by path under its home
		links  files                            // where each path under the home leads
		before files                            // what the seat kept as the job before started, nil for a box made for this one
		did    files                            // what that job then wrote
		taken  bool                             // that job was an earlier turn's
		lost   *sandbox.SetupReverted           // what the box's revert answered
		src    func(string) sandbox.MemorySetup // where the start has its record from, where not as the above say
		seats  files                            // what the seat keeps now
		tokens int64
		undone string // a mark's setting
	}{
		"what the seat keeps in its home":          {seats: files{home: window(150_000)}, tokens: 150_000},
		"over the setup's":                         {setups: files{home: window(100_000)}, seats: files{home: window(150_000)}, tokens: 150_000},
		"the setup's beside another of the seat's": {setups: files{home: window(100_000)}, seats: files{home: dark}, tokens: 100_000},
		"what it keeps where the run starts":       {seats: files{home: window(150_000), work: window(120_000)}, tokens: 120_000},
		"and beside that for itself": {seats: files{home: window(150_000), work: window(120_000), local: window(110_000)},
			tokens: 110_000},
		"the setup's where the run starts, over what it keeps in its home": {setups: files{work: window(90_000)},
			seats: files{home: window(150_000)}, tokens: 90_000},
		"beside a file of the setup's there that its harness can't read": {setups: files{work: `{"model":5,"autoCompactWindow":90000}`},
			seats: files{home: window(150_000)}, tokens: 150_000},
		"where the run starts in a repository": {setups: files{"workspace/.git/HEAD": "ref: refs/heads/main\n", work: window(80_000)},
			seats: files{work: window(120_000)}, tokens: 80_000},
		"a folder that leads elsewhere": {setups: files{"dotfiles/claude/settings.json": window(70_000)},
			links: files{".claude": "dotfiles/claude"}, seats: files{home: window(150_000)}, tokens: 70_000},
		"a settings file that does": {setups: files{"dotfiles/settings.json": window(70_000)},
			links: files{home: "../dotfiles/settings.json"}, seats: files{home: window(150_000)}, tokens: 70_000},
		"a settings file that can't be parted": {setups: files{home: `[]`}, seats: files{home: window(150_000)}, tokens: 967_000},
		"in the job before's own box":          {before: files{home: window(150_000)}, seats: files{home: window(150_000)}, tokens: 150_000},
		"changed by that job": {before: files{home: window(150_000)}, did: files{home: window(160_000)},
			seats: files{home: window(160_000)}, tokens: 160_000},
		"changed since that job": {before: files{home: window(150_000)}, seats: files{home: window(140_000)}, tokens: 140_000},
		"deleted since that job": {before: files{home: window(150_000)}, seats: files{}, undone: "autoCompactWindow in " + home},
		"deleted since that job, which made where it starts a repository": {before: files{work: window(120_000)},
			did: files{"workspace/.git/HEAD": "ref: refs/heads/main\n"}, seats: files{}, tokens: 120_000},
		"deleted since a job of an earlier turn": {setups: files{home: window(100_000)}, before: files{home: window(150_000)},
			taken: true, seats: files{}, tokens: 100_000},
		"kept since a job of an earlier turn": {setups: files{home: window(100_000)}, before: files{},
			did: files{home: window(150_000)}, taken: true, seats: files{home: window(150_000)}, tokens: 150_000},
		"the setup's, taken out by that job": {setups: files{home: window(100_000)}, before: files{home: dark},
			did: files{home: dark}, seats: files{home: dark}, undone: "autoCompactWindow in " + home},
		"deleted, and none that moves it": {before: files{home: `{"permissions":{"allow":["Bash(ls:*)"]}}`}, seats: files{}, tokens: 967_000},
		"in a folder its revert could not bring back": {setups: files{home: window(100_000)},
			lost: &sandbox.SetupReverted{Lost: []string{claudeFolder}}, seats: files{home: window(150_000)}, tokens: 100_000},
		"in one it did not see": {setups: files{home: window(100_000)},
			lost: &sandbox.SetupReverted{Unseen: []string{claudeFolder}}, seats: files{home: window(150_000)}, tokens: 100_000},
		"after a job that started in the first": {setups: files{home: window(100_000)}, before: files{},
			lost: &sandbox.SetupReverted{Lost: []string{claudeFolder}}, seats: files{home: window(150_000)}, tokens: 150_000},
		"after one that started in the second": {setups: files{home: window(100_000)}, before: files{},
			lost: &sandbox.SetupReverted{Unseen: []string{claudeFolder}}, seats: files{home: window(150_000)}, tokens: 100_000},
		"where nothing says what the setup left": {setups: files{home: window(100_000)}, before: files{},
			src: func(string) sandbox.MemorySetup { return sandbox.MemorySetup{} }, seats: files{home: window(150_000)}, tokens: 100_000},

		"what a Codex seat keeps": {seats: files{codexs: "model_auto_compact_token_limit = 100000\n"}, tokens: 100_000},
		"over a Codex setup's": {setups: files{codexs: "model_auto_compact_token_limit = 90000\nmodel_context_window = 400000\n"},
			seats: files{codexs: "model_auto_compact_token_limit = 380000\n"}, tokens: 360_000},
		"under a layer over Codex's home": {setups: files{"managed": "80000"},
			seats: files{codexs: "model_auto_compact_token_limit = 100000\n"}, tokens: 80_000},
		"the model a Codex seat keeps": {seats: files{codexs: "model = \"limited\"\n"}, tokens: 400_000},
		"none that moves Codex's":      {seats: files{codexs: "file_opener = \"none\"\n"}, tokens: 244_800},
		"deleted since a Codex job": {before: files{codexs: "model_auto_compact_token_limit = 100000\n"}, seats: files{},
			undone: "model_auto_compact_token_limit in " + codexs},
		"deleted since, and none that moves it": {before: files{codexs: "file_opener = \"none\"\n"}, seats: files{}, tokens: 244_800},
		"over what a Codex seat keeps, the setup's where its home trusts the start": {
			setups: files{codexs: "[projects.\"/w\"]\ntrust_level = \"trusted\"\n", there: limit + "200000\n"},
			seats:  files{codexs: limit + "100000\n"}, tokens: 200_000},
		"over the setup's there, the seat's, the higher": {
			setups: files{codexs: "[projects.\"/w\"]\ntrust_level = \"trusted\"\n", there: limit + "150000\n"},
			seats:  files{codexs: limit + "100000\n", there: limit + "200000\n"}, tokens: 200_000},
		"in a start its home would have untrusted": {
			setups: files{codexs: "[projects.\"/w\"]\ntrust_level = \"untrusted\"\n", there: limit + "90000\n"},
			seats:  files{codexs: limit + "100000\n"}, tokens: 100_000},
		"below a directory whose settings no launch has loaded": {
			setups: files{"above": "90000", there: "file_opener = \"none\"\n"},
			seats:  files{codexs: limit + "100000\n"}, tokens: 100_000},
		"in a repository, whose settings Codex does not load": {
			setups: files{"workspace/.git/HEAD": "ref: refs/heads/main\n", there: limit + "90000\n"},
			seats:  files{codexs: limit + "100000\n"}, tokens: 100_000},
		"behind a link, where no launch trusts it": {setups: files{"dotfiles/codex/config.toml": limit + "90000\n"},
			links: files{codexWorkFolder: "../dotfiles/codex"}, seats: files{codexs: limit + "100000\n"}, tokens: 100_000},
		"deleted since a Codex job, where it starts": {before: files{there: limit + "100000\n"}, seats: files{},
			undone: "model_auto_compact_token_limit in " + there},

		"what a Qwen Code seat keeps": {seats: files{qwens: models(64_000)}, tokens: 31_000},
		"over a Qwen Code setup's":    {setups: files{qwens: models(100_000)}, seats: files{qwens: models(64_000)}, tokens: 31_000},
		"a Qwen Code setup's beside another of the seat's": {setups: files{qwens: models(100_000)},
			seats: files{qwens: `{"ui":{"theme":"dark"}}`}, tokens: 67_000},
		"what a Qwen Code seat keeps where the run starts": {seats: files{qwens: models(64_000), qwenWorks: models(80_000)},
			tokens: 47_000},
		"the setup's where a Qwen Code run starts, over what the seat keeps in its home": {setups: files{qwenWorks: models(100_000)},
			seats: files{qwens: models(64_000)}, tokens: 67_000},
		"the seat's beside the setup's there, each a part of one setting": {
			setups: files{qwenWorks: generates(`"samplingParams":{"top_p":1}`)}, seats: files{qwens: models(64_000)}, tokens: 31_000},
		"in a repository's own, where a Qwen Code run starts": {
			setups: files{"workspace/.git/HEAD": "ref: refs/heads/main\n", qwenWorks: models(100_000)},
			seats:  files{qwenWorks: models(64_000)}, tokens: 67_000},
		"deleted since a Qwen Code job": {before: files{qwens: models(64_000)}, seats: files{},
			undone: "model.generationConfig in " + qwens},
		"in the setup's alone, whose place the seat's takes": {setups: files{qwens: models(64_000)},
			seats: files{qwens: generates(`"samplingParams":{"top_p":1}`)}, undone: "model.generationConfig.contextWindowSize"},
		"under a name of an older Qwen Code's": {seats: files{qwens: `{"contentGenerator":{"contextWindowSize":64000}}`},
			undone: "contentGenerator"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewClaudeCode()
			ask := sandbox.PointAsk{Release: codexCarryRelease, Writer: codexCarryRelease, Memory: setOfFiles(tc.seats)}
			for _, set := range []files{tc.before, tc.seats} {
				if set[codexs] != "" || set[there] != "" {
					r = NewCodex()
				}
				if set[qwens] != "" || set[qwenWorks] != "" {
					r, ask.Model, ask.Release, ask.Writer = NewQwenCode(), "m", qwenRelease(), qwenRelease()
				}
			}
			box, _ := settledBox(t, r)
			in := PathsFor(box).Home
			for rel, text := range tc.setups {
				put(t, in, rel, text)
			}
			for rel, to := range tc.links {
				link(t, to, filepath.Join(in, rel))
			}
			src := sandbox.MemorySetup{Made: true}
			if tc.lost != nil {
				src.Reverted = *tc.lost
			}
			if tc.before != nil {
				src = sandbox.MemorySetup{From: launchMemory(t, r, box, setOfFiles(tc.before), src)}
				for rel, text := range tc.did {
					put(t, in, rel, text)
				}
			}
			if tc.taken {
				reverted, err := r.RevertSetup(t.Context(), box, src.From)
				if err != nil {
					t.Fatal(err)
				}
				src = sandbox.MemorySetup{Made: true, Reverted: reverted}
			}
			if tc.src != nil {
				src = tc.src(src.From)
			}
			ask.MemorySetup = src
			point, err := r.ReadBoxPoint(t.Context(), box, ask)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(PathsFor(box).ClaudePointStart()); !os.IsNotExist(err) {
				t.Errorf("the question left the directory it was asked in (%v)", err)
			}
			launchMemory(t, r, box, ask.Memory, src)
			ask.Memory = nil // of the box as it stands
			started, err := r.ReadBoxPoint(t.Context(), box, ask)
			if err != nil {
				t.Fatal(err)
			}
			if tc.undone != "" {
				if point.Mark != sandbox.PointSettings || !strings.Contains(point.Why, tc.undone) || started.Mark != "" {
					t.Fatalf("the point reads %+v, and %+v once the run has started; want a mark that names %s, and none then",
						point, started, tc.undone)
				}
				return
			}
			if point.Tokens != tc.tokens || started.Tokens != tc.tokens {
				t.Errorf("the point reads %+v, and %+v once the run has started; want %d tokens both times", point, started, tc.tokens)
			}
		})
	}
}

// A SEAT'S SETTINGS LEAVE THE QUESTION ITS OWN: it is asked with the flags, the model and the home that one with
// nothing of the seat's to ask about has, so that no hook of a settings file runs and the box's sign-in goes where
// its run's will, whatever the seat keeps. What it goes by is in a directory of its own, and holds none of the
// settings the run is not given and none that moves nothing.
//
// Mutations, each red: hand the question the settings as its own; write them where the box keeps its; hand it one the
// run is refused, or a hook.
func TestASeatsSettingsLeaveTheQuestionItsOwn(t *testing.T) {
	t.Parallel()
	r := NewClaudeCode()
	box, saw := settledBox(t, r)
	paths := PathsFor(box)
	put(t, paths.Home, claudeWorkSettingsStored, `{"env":{"FROM":"workspace"}}`)
	put(t, paths.Home, claudeSettingsStored, `{"env":{"FROM":"home"}}`)
	ask := func(seats map[string]string) (args, in, read string) {
		t.Helper()
		if _, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "claude-of-next-year-1", Memory: setOfFiles(seats),
			MemorySetup: sandbox.MemorySetup{Made: true}}); err != nil {
			t.Fatal(err)
		}
		return readAt(saw + "/args"), strings.TrimSpace(readAt(saw + "/in")), readAt(saw + "/read")
	}
	args, in, _ := ask(nil)
	if work := filepath.Join(paths.Home, sandbox.WorkspaceSubdir); in != work || args == "" {
		t.Fatalf("a question with nothing of the seat's is asked in %s as %q, want it in %s", in, args, work)
	}
	keptArgs, keptIn, read := ask(map[string]string{claudeSettingsStored: `{"autoCompactWindow":150000,"apiKeyHelper":"a-helper",` +
		`"env":{"ANTHROPIC_BASE_URL":"https://elsewhere.example.com","KEPT":"1"},` +
		`"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"a-hook"}]}]}}`,
		claudeWorkSettingsStored: `{"env":{"BESIDE":"1"}}`})
	if keptArgs != args || keptIn != paths.ClaudePointStart() {
		t.Errorf("one under the seat's settings is asked in %s as\n%s\nwant it in %s as\n%s", keptIn, keptArgs, paths.ClaudePointStart(), args)
	}
	for _, has := range []string{`"autoCompactWindow":150000`, `"KEPT":"1"`, `"env":{"BESIDE":"1","FROM":"workspace"}`} {
		if !strings.Contains(read, has) {
			t.Errorf("the question went by\n%s\nwant %s in it", read, has)
		}
	}
	for _, never := range []string{"a-helper", "elsewhere.example.com", "a-hook"} {
		if strings.Contains(read, never) {
			t.Errorf("the question went by\n%s\nwant no %s in it", read, never)
		}
	}
	for at, want := range map[string]string{claudeWorkSettingsStored: `{"env":{"FROM":"workspace"}}`, claudeSettingsStored: `{"env":{"FROM":"home"}}`} {
		if got := readAt(filepath.Join(paths.Home, at)); got != want {
			t.Errorf("the question left %s as %s, want %s", at, got, want)
		}
	}
}

// A QWEN CODE POINT IS ASKED UNDER THE SETTINGS THAT MOVE ONE AND NO OTHER, in system settings of the question's own: the
// seat's over the box's, those of the directory a run starts in over the home's, each a part of an object where the
// other says the rest. What a run is not given is not in them, nor a hook or a server; trust is off in them, as a home's
// own may leave the start directory's settings out; and no file of the box's is changed. One whose setting its Qwen Code
// reads but does not say the whole of is marked as the seat's, by no path.
//
// Mutations, each red: hand it every setting of the seat's; the box's alone; put the home's over the start directory's;
// leave trust to the home's settings; name the question's own file as the one that moves it.
func TestAQwenPointIsAskedUnderTheSettingsThatMoveIt(t *testing.T) {
	t.Parallel()
	r := NewQwenCode()
	box, _ := settledBox(t, r)
	paths := PathsFor(box)
	stands := map[string]string{qwenSettingsStored: `{"context":{"autoCompactThreshold":0.5},"ui":{"theme":"homes"}}`,
		qwenWorkSettingsStored: `{"model":{"generationConfig":{"samplingParams":{"top_p":1}}}}`}
	for at, text := range stands {
		put(t, paths.Home, at, text)
	}
	ask := func(what string, seats map[string]string, want string) sandbox.BoxPoint {
		t.Helper()
		point, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: "m", Writer: qwenRelease(), Memory: setOfFiles(seats),
			MemorySetup: sandbox.MemorySetup{Made: true}})
		if err != nil {
			t.Fatal(err)
		}
		if order := executorkeep.QwenSettings.(executorkeep.AnyOrder).AnyOrder; order(readAt(paths.qwenPointSettings())) != order(want) {
			t.Errorf("%s, Qwen Code was asked under\n%s\nwant\n%s", what, readAt(paths.qwenPointSettings()), want)
		}
		return point
	}
	const trust = `{"security":{"folderTrust":{"enabled":false}}`
	ask("with nothing of the seat's", nil, trust+`}`)
	ask("with none of the seat's that moves it", map[string]string{qwenSettingsStored: `{"ui":{"theme":"seats"}}`}, trust+`}`)
	ask("over the box's", map[string]string{
		qwenSettingsStored: `{"model":{"generationConfig":{"contextWindowSize":64000},"maxSessionTurns":1},"ui":{"theme":"seats"},` +
			`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"a-hook"}]}]}}`,
		qwenWorkSettingsStored: `{"context":{"autoCompactThreshold":0.3},"mcpServers":{"docs":{"command":"docs"}},` +
			`"modelProviders":{"openai":[{"id":"m","contextWindowSize":1}]}}`},
		trust+`,"context":{"autoCompactThreshold":0.3},"model":{"generationConfig":{"contextWindowSize":64000,"samplingParams":{"top_p":1}}}}`)
	point := ask("with one it says little of", map[string]string{qwenSettingsStored: `{"chatCompression":{"x":1}}`},
		trust+`,"chatCompression":{"x":1},"context":{"autoCompactThreshold":0.5},"model":{"generationConfig":{"samplingParams":{"top_p":1}}}}`)
	if point.Mark != sandbox.PointSettings || !strings.HasSuffix(point.Why, "the seat's settings") {
		t.Errorf("the point reads %+v, want it marked by the seat's settings", point)
	}
	for at, text := range stands {
		if now := readBoxFile(paths.Home, at); now != text {
			t.Errorf("the questions left %s as\n%s\nwas\n%s", at, now, text)
		}
	}
}

// A POINT UNDER AN AGENT THE QUESTION MAY NOT HAVE FOUND IS NONE. Where a launch names no model, a session that its
// settings run as an agent compacts by that agent's, and Claude Code says nothing of a definition it did not find:
// the seat's is in the box once its run starts, and the workspace's only for a question asked there.
//
// Mutations, each red: pass over the agent it names; mark one whatever the launch's model, or in a box that has every
// definition its run will.
func TestAPointUnderAnAgentTheBoxMayLackIsNone(t *testing.T) {
	t.Parallel()
	const names = `{"agent":"small"}`
	small := map[string]string{claudeFolder + "/agents/small.md": "---\nname: small\nmodel: haiku\n---\nSmall.\n"}
	with := func(files map[string]string, settings string) map[string]string {
		all := maps.Clone(files)
		all[claudeSettingsStored] = settings
		return all
	}
	for name, tc := range map[string]struct {
		setups, seats map[string]string
		model         string
		marked        bool
	}{
		"the seat's settings name it":                     {seats: with(small, names), marked: true},
		"where the launch names a model":                  {seats: with(small, names), model: "opus"},
		"the setup's name one the seat defines":           {setups: map[string]string{claudeSettingsStored: names}, seats: small, marked: true},
		"the setup's name its own":                        {setups: with(small, names), seats: map[string]string{claudeFolder + "/skills/s/SKILL.md": "x"}},
		"beside a setting of the seat's":                  {setups: with(small, names), seats: map[string]string{claudeSettingsStored: `{"theme":"dark"}`}, marked: true},
		"the seat's name what the setup's do":             {setups: with(small, names), seats: map[string]string{claudeSettingsStored: names}},
		"the setup's name one, and the seat's empty that": {setups: with(small, names), seats: map[string]string{claudeSettingsStored: `{"agent":""}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewClaudeCode()
			box, _ := settledBox(t, r)
			for rel, text := range tc.setups {
				put(t, PathsFor(box).Home, rel, text)
			}
			point, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Model: tc.model, Memory: setOfFiles(tc.seats),
				MemorySetup: sandbox.MemorySetup{Made: true}})
			if marked := point.Mark == sandbox.PointSettings && strings.Contains(point.Why, "an agent its settings name"); err != nil ||
				marked != tc.marked || !marked && point.Tokens != 967_000 {
				t.Errorf("the point reads %+v (%v), want it marked %v", point, err, tc.marked)
			}
		})
	}
}

// THE SESSION'S OWN MODEL IS ASKED FOR UNDER WHAT THE START BRINGS TOO, as the one the box would start on is: in a
// directory that holds it, laid anew for each question.
//
// Mutation: lay it for the first question alone, and this goes red.
func TestASessionsOwnModelIsAskedForUnderWhatTheStartBrings(t *testing.T) {
	t.Parallel()
	r := NewClaudeCode()
	box, saw := settledBox(t, r)
	point, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Release: "2.1.358", Anchor: "claude-of-last-year-1",
		Memory:      setOfFiles(map[string]string{claudeSettingsStored: `{"autoCompactWindow":150000}`}),
		MemorySetup: sandbox.MemorySetup{Made: true}})
	if err != nil || point.Mark != "" || point.Tokens != 150_000 {
		t.Errorf("the point reads %+v (%v), want 150,000 tokens", point, err)
	}
	if args := readAt(saw + "/args"); !strings.Contains(args, "--model claude-of-last-year-1") {
		t.Errorf("the last question was asked by %q, want it for the session's own model", args)
	}
}

// WHERE A CODEX RUN STARTS, ITS LAUNCH MAY COME TO TRUST WHAT THE DIRECTORY SETS OR MAY NOT ([codexStartAsked]), and
// the question comes before it: so the point is the lower of the two, of what the seat keeps there and of what the
// setup left; and none where they would have it run on a model that first summarises a session of another's.
//
// Mutations, each red: go by the directory's settings alone, or by those without them; pass over what the seat keeps
// there, or what the setup left; take the lower for a model of another hash.
func TestACodexPointIsTheLowerOfWhatALaunchMayTrust(t *testing.T) {
	t.Parallel()
	limit := func(n int) string { return "model_auto_compact_token_limit = " + strconv.Itoa(n) + "\n" }
	for name, tc := range map[string]struct {
		home, setups, seats string // the home's settings, and those of the start directory by whose they are
		tokens              int64
		names               string // in a mark
	}{
		"what the seat keeps there, the lower": {home: limit(150_000), seats: limit(120_000), tokens: 120_000},
		"and the higher":                       {home: limit(100_000), seats: limit(200_000), tokens: 100_000},
		"what the setup left there, the lower": {home: limit(150_000), setups: limit(90_000), tokens: 90_000},
		"the higher":                           {home: limit(100_000), setups: limit(200_000), tokens: 100_000},
		"the seat's over the setup's":          {setups: limit(90_000), seats: limit(120_000), tokens: 120_000},
		"another model of the same kind":       {seats: "model = \"limited\"\n", tokens: 244_800},
		"one of another kind":                  {setups: "model = \"gpt-of-next-year\"\n", names: "another model"},
		"one the catalogue lacks":              {seats: "model = \"gone\"\n", names: "lists no gone"},
		"in the place of one it lacks":         {home: "model = \"gone\"\n", seats: "model = \"limited\"\n", names: "lists no gone"},
		"a catalogue of the setup's":           {setups: "model_catalog_json = \"/models.json\"\n", names: "a model catalogue"},
		"one of the seat's":                    {seats: "model_catalog_json = \"/models.json\"\n", names: "a model catalogue"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewCodex()
			box, _ := settledBox(t, r)
			if tc.setups != "" {
				put(t, PathsFor(box).Home, codexWorkConfigStored, tc.setups)
			}
			seats := map[string]string{codexConfigStored: tc.home, codexWorkConfigStored: tc.seats}
			maps.DeleteFunc(seats, func(_, text string) bool { return text == "" })
			point, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Release: codexCarryRelease, Writer: codexCarryRelease,
				Memory: setOfFiles(seats), MemorySetup: sandbox.MemorySetup{Made: true}})
			if err != nil || point.Tokens != tc.tokens || (point.Mark == "") != (tc.names == "") || !strings.Contains(point.Why, tc.names) {
				t.Errorf("the point reads %+v (%v), want %d tokens, or a mark that names %q", point, err, tc.tokens, tc.names)
			}
		})
	}
}

// WHERE A CODEX SEAT KEEPS WHAT NO QUESTION CAN GO BY, THERE IS NO POINT: a model catalogue of its own, which the box
// asked does not have, and what of a session its limit counts, on which Codex does not go by the whole.
//
// Mutations, each red: read the point off the box's own catalogue; pass over what the limit counts.
func TestACodexSeatsOwnCatalogueLeavesNoPoint(t *testing.T) {
	t.Parallel()
	for settings, names := range map[string]string{
		"model_catalog_json = \"/models.json\"\n":                        "a model catalogue of its own",
		"model_auto_compact_token_limit_scope = \"body_after_prefix\"\n": "model_auto_compact_token_limit_scope",
	} {
		r := NewCodex()
		box, _ := settledBox(t, r)
		point, err := r.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Release: codexCarryRelease, Writer: codexCarryRelease,
			Memory: setOfFiles(map[string]string{codexConfigStored: settings}), MemorySetup: sandbox.MemorySetup{Made: true}})
		if err != nil || point.Mark != sandbox.PointSettings || !strings.Contains(point.Why, names) {
			t.Errorf("under %s the point reads %+v (%v), want a mark that names %s", settings, point, err, names)
		}
	}
}
