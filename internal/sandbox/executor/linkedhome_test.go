package executor_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// cutOnce is a stand-in's line that, where `$HOME/.cut` stands, removes it
// and kills the run's script as the harness starts: a run killed before its
// script put anything back. A release or settings query, the engine's, passes.
const cutOnce = `case " $* " in *" --version "* | *" config "*) ;; *) if [ -e "$HOME/.cut" ]; then ` +
	`rm -f "$HOME/.cut"; kill -KILL "$PPID"; exit 1; fi ;; esac
`

// linkedDir is the directory under the home a case and its stand-in harness
// keep their own files in: the entries linked, the record the harness files as
// its session, and what it found at each entry as it started.
const linkedDir = ".stand-in"

// linkedStart opens a stand-in harness's work: cut where the case asked
// ([cutOnce]), else what stands at the n-th linked entry, read through its
// links as the harness reads it, copied to `seen/<n>`.
const linkedStart = cutOnce + `c=$HOME/` + linkedDir + `; rm -rf "$c/seen"; mkdir "$c/seen"; n=0
while IFS= read -r e; do cp -RL "$HOME/$e" "$c/seen/$n"; n=$((n+1)); done < "$c/entries"
`

// linkedEntry is one home entry kept as a link: entry, under the home, links to a
// copy holding file (relative to it, "" where the entry is the file) with own in it.
// lands is a part of what the run lays there, "" for none; engine says the launch
// holds or writes it before its script runs, so a link closed to writes refuses the
// launch, unless unwritten: held, and nothing written in it. stays says a run leaves
// what it laid for the box's later runs. in is the one of `container` and `kubernetes`
// whose case links it inside the home, the other's out of it ([linkedEntry.inside]);
// `direct` links it both ways. apart is own as a run leaves it in the home of a box
// that is no person's, "" where every box leaves it as it is.
type linkedEntry struct {
	entry, file, own, lands string
	apart                   string
	in                      string
	engine, stays           bool
	unwritten               bool
}

// inside reports whether backend's case of e links it inside the home.
func (e linkedEntry) inside(backend string) bool { return e.in == backend }

// linkedRunner is one runner's rows: its harness stood in, filing record (a
// fixture under testdata) as the session a run of theirs works in, and what
// the collection reads off that record: its newest summary, holding summary,
// or the take of a note it holds, for a runner that reads no summary. starts
// says its harness starts in the run's first checkout and reads that one's own
// instructions and skills itself, so its case has one ahead of acme
// ([linkedStartRepo]), which no home entry may bring it too.
type linkedRunner struct {
	runner  func() *executor.Runner
	stand   func(t *testing.T, box sandbox.Sandbox)
	record  string
	summary string
	take    sandbox.AskedTake
	starts  bool
	entries []linkedEntry
}

// standIns is a [linkedRunner.stand] of scripts alone, by name.
func standIns(scripts map[string]string) func(t *testing.T, box sandbox.Sandbox) {
	return func(t *testing.T, box sandbox.Sandbox) {
		t.Helper()
		for name, script := range scripts {
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/"+name, script)
		}
	}
}

// linkedRule is the instructions of the repository in every case's start
// directory, which a runner hands its harness through a home file.
const linkedRule = "The acme repository's rule."

// linkedSkill is a part of the skill every case hands its run ([loadsSkills]),
// and linkedRepoSkill of that repository's own, which a runner copies beside
// the home's.
const (
	linkedSkill     = "Run make deploy."
	linkedRepoSkill = "Ship it the acme way."
)

// linkedRepo is that repository, its clone finished, its instructions and
// skill under each name a harness reads them by.
var linkedRepo = map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
	".git/refs/heads/main": strings.Repeat("0", 40) + "\n",
	".git/config":          "[remote \"origin\"]\n\turl = https://example.com/acme.git\n",
	"AGENTS.md":            linkedRule + "\n", "CLAUDE.md": linkedRule + "\n", "QWEN.md": linkedRule + "\n",
	".agents/skills/ship/SKILL.md": linkedRepoSkillFile, ".claude/skills/ship/SKILL.md": linkedRepoSkillFile}

const linkedRepoSkillFile = "---\nname: ship\ndescription: How acme ships.\n---\n" + linkedRepoSkill + "\n"

// linkedStartRepo is the repository a harness starts in ([linkedRunner]), by
// its name before acme: the same files, its rule and skill its own.
func linkedStartRepo() map[string]string {
	files := map[string]string{}
	for file, body := range linkedRepo {
		files[file] = strings.ReplaceAll(body, "acme", linkedStartName)
	}
	return files
}

const linkedStartName = "abacus"

// linkedRunners is every registered runner's rows, by its name.
var linkedRunners = map[string]linkedRunner{
	executor.ClaudeCodeName: {
		runner: executor.NewClaudeCode,
		// It reads each entry of `.claude` through its configuration directory, as
		// Claude Code does, which need not be the home's.
		stand: standIns(map[string]string{"claude": `#!/bin/sh
case "$1" in --version) echo '2.1.322 (Claude Code)'; exit 0;; esac
` + strings.Replace(linkedStart, `cp -RL "$HOME/$e"`, `case $e in .claude) e=$CLAUDE_CONFIG_DIR;; .claude/*) e=$CLAUDE_CONFIG_DIR/${e#.claude/};; *) e=$HOME/$e;; esac; cp -RL "$e"`, 1) + `s= prev=; for a; do case "$prev" in --session-id) s=$a;; esac; prev=$a; done
p=$CLAUDE_CONFIG_DIR/projects/$CLAUDE_CODE_PROJECT_DIR_NAME; mkdir -p "$p" && cp "$c/record" "$p/$s.jsonl"
printf '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"%s"}\n' "$s"
`}),
		record: "claude/2.1.322/holdings/s1/projects/crewlet/5e55100a-0000-4000-8000-000000000113.jsonl", summary: "PROBE SU",
		entries: []linkedEntry{
			{entry: ".claude", file: "CLAUDE.md", own: "Mine.\n", lands: "acme/CLAUDE.md", in: "container"},
			{entry: ".claude/CLAUDE.md", own: "Mine.\n", lands: "acme/CLAUDE.md", in: "container"},
			{entry: ".claude/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedRepoSkill, in: "kubernetes"},
			{entry: ".claude/projects", file: "mine.txt", own: "Mine.\n", in: "container"},
			{entry: ".claude/settings.json", own: `{"theme":"dark"}`, in: "kubernetes"},
			{entry: ".claude.json", own: `{"theme":"dark"}`, in: "kubernetes"},
		},
	},
	executor.CodexName: {
		runner: executor.NewCodex,
		// Its rollout ends with the record's compaction, which the stand-in
		// app-server's `exec` appends.
		stand: func(t *testing.T, box sandbox.Sandbox) {
			t.Helper()
			record := t.TempDir()
			codexStandIn(t, box, "0.171.0", record)
			path := executor.PathsFor(box).BinDir() + "/codex"
			script := hostFile(t, path)
			if !strings.Contains(script, "\nexec)\n") {
				t.Fatal("the codex stand-in has no exec branch")
			}
			writeBoxStandIn(t, box, path, strings.Replace(script, "\nexec)\n", "\nexec)\n"+linkedStart+
				"rm -rf "+shellword.Quote(record+"/skills")+`; grep '"type":"compacted"' "$c/record" > `+
				shellword.Quote(record+"/notify-after")+"\n", 1))
		},
		record: "codex/0.171.0/compaction-note-after.jsonl", summary: "Another language model",
		entries: []linkedEntry{
			{entry: ".codex", file: "config.toml", own: "model = \"mine\"\n", lands: codexBridgeURL, in: "container"},
			{entry: ".codex/config.toml", own: "model = \"mine\"\n", lands: codexBridgeURL, engine: true, in: "container"},
			{entry: ".codex/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedSkill, engine: true, in: "kubernetes"},
			{entry: ".codex/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "kubernetes"},
			{entry: ".codex/sessions", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.QwenCodeName: {
		runner: executor.NewQwenCode,
		// `node` runs the helper, which plays the harness; its `checkouts`
		// mode is the real one.
		stand: func(t *testing.T, box sandbox.Sandbox) {
			t.Helper()
			standIns(map[string]string{
				"qwen": "#!/bin/sh\ncase \"$1\" in --version) echo 0.28.4; exit 0;; esac\nexit 2\n",
				"node": `#!/bin/sh
case "$2" in guard) exit 0;; checkouts) exec ` + shellword.Quote(nodeForQwen(t)) + ` "$@";; esac
` + linkedStart + `p=$HOME/.qwen/projects/$(pwd -P | sed 's/[^A-Za-z0-9]/-/g')/chats; mkdir -p "$p" && cp "$c/record" "$p/$4.jsonl"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`})(t, box)
		},
		record: "qwen/0.28.4/holdings/compacted.chat.jsonl.gz", summary: "SUMMARY-BY-STUB",
		entries: []linkedEntry{
			{entry: ".qwen", file: "QWEN.md", own: "Mine.\n", lands: linkedRule, in: "container"},
			{entry: ".qwen/QWEN.md", own: "Mine.\n", lands: linkedRule, in: "container"},
			{entry: ".qwen/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedRepoSkill, in: "kubernetes"},
			{entry: ".qwen/projects", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.OpenCodeName: {
		runner: executor.NewOpenCode,
		// It keeps its state where OpenCode keeps its store, its server answers
		// with the run's bridge connected, and a killed run's is killed with
		// it, or the job would outlast its script.
		stand: func(t *testing.T, box sandbox.Sandbox) {
			t.Helper()
			script := strings.Replace(fakeOpenCode, `d="$FAKE_DIR"`, `d="$HOME/.local/share/opencode"; mkdir -p "$d"
FAKE_MCP_LIST='{"data":[{"name":"crewlet","status":{"status":"connected"}}]}'`, 1)
			script = strings.Replace(script, "run)\n  authed\n", "run)\n  authed\n"+
				`[ ! -e "$HOME/.cut" ] || kill -KILL "$(cat "$d/serve.pid")"`+"\n"+linkedStart+`cp "$c/record" "$d/export-doc"`+"\n", 1)
			standIns(map[string]string{"opencode": script})(t, box)
		},
		record: "opencode/2.3.2/holdings/compaction.json.gz", summary: "Fix the flaky cache test",
		entries: []linkedEntry{
			{entry: ".config", file: "opencode/opencode.json", own: `{"theme":"mine"}`, in: "container"},
			{entry: ".config/opencode", file: "opencode.json", own: `{"theme":"mine"}`, in: "kubernetes"},
			{entry: ".opencode", file: "skills/mine/SKILL.md", own: "Mine.\n", in: "container"},
			{entry: ".local", file: "share/opencode/mine.txt", own: "Mine.\n", in: "kubernetes"},
			{entry: ".local/share/opencode", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.CopilotName: {
		runner: executor.NewCopilot,
		// It saves `--experimental` into its settings, through a link, as
		// Copilot does.
		stand: standIns(map[string]string{"copilot": `#!/bin/sh
case " $* " in *" config --list --json"*) while [ "$1" != config ]; do shift; done;; esac
case "$1" in --version) echo 'GitHub Copilot CLI 1.0.129.'; exit 0;; config) [ "$3" != --json ] || if [ -z "$4" ] && [ -s "$COPILOT_HOME/settings.json" ]; then cat "$COPILOT_HOME/settings.json"; echo; else echo '{}'; fi; exit 0;; esac
printf '{"experimental":true}' > "$COPILOT_HOME/settings.json"
` + linkedStart + `s= prev=; for a; do case "$prev" in --session-id) s=$a;; esac; prev=$a; done
p=$COPILOT_HOME/session-state/$s; mkdir -p "$p" && cp "$c/record" "$p/events.jsonl"
`}),
		record: "copilot/1.0.129/compacted-after-tools.events.jsonl", summary: "SUMMARY of the scripted steps",
		starts: true,
		entries: []linkedEntry{
			{entry: ".copilot", file: "settings.json", own: `{"theme":"mine"}`, lands: "experimental", in: "container"},
			{entry: ".copilot/settings.json", own: `{"theme":"mine"}`, lands: "experimental", engine: true, unwritten: true, in: "container"},
			// THE FOLDERS TRUSTED are the person's answer in their own box and in a
			// file out of the home ([copilottrust.Decide]), and the file's every
			// other byte, a login in it, stays in each.
			{entry: ".copilot/config.json", own: `{"trustedFolders":["/srv/theirs"],"theme":"mine"}`,
				apart: `{"trustedFolders":[],"theme":"mine"}`, in: "kubernetes"},
			{entry: ".copilot/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedRepoSkill, in: "kubernetes"},
			{entry: ".copilot/copilot-instructions.md", own: "Mine.\n", lands: linkedRule, in: "container"},
			{entry: ".copilot/session-state", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.GrokName: {
		runner: executor.NewGrok,
		// A session's store is its record, which its runtime's node exports.
		stand: standIns(map[string]string{"grok": `#!/bin/sh
case "$1" in --version) echo 'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;; inspect) exit 1;; esac
` + linkedStart + `for s; do :; done
d=$HOME/.grok/agent-host/sessions/$s n=$HOME/.grok/runtime/b/node/bin; mkdir -p "$d" "$n" && cp "$c/record" "$d/session.sqlite"
ln -sf "$HOME/.crewlet/bin/grok-node" "$n/node"
`, "grok-node": `#!/bin/sh
case "$3" in export | snapshot) cp "$4" "$5";; *) exit 3;; esac
`}),
		record: "grok/2.0.15/compacted.record.jsonl", summary: "partial transcript of a prior conversation",
		entries: []linkedEntry{
			{entry: ".grok", file: "config.toml", own: "model = \"mine\"\n", lands: codexBridgeURL, in: "container"},
			{entry: ".grok/config.toml", own: "model = \"mine\"\n", lands: codexBridgeURL, engine: true, in: "container"},
			{entry: ".grok/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedSkill, engine: true, in: "kubernetes"},
			{entry: ".grok/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "kubernetes"},
			{entry: ".grok/agent-host", file: "mine.txt", own: "Mine.\n", in: "container"},
			{entry: ".grok/agent-host/sessions", file: "mine.txt", own: "Mine.\n", in: "kubernetes"},
			{entry: ".grok/agent-host/daemon-logs", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.AntigravityCLIName: {
		runner: executor.NewAntigravityCLI,
		stand: standIns(map[string]string{"agy": `#!/bin/sh
case "$1" in --version) echo 1.5.30; exit 0;; esac
` + linkedStart + `s=11111111-2222-4333-8444-00000000a001 h=$HOME/.gemini/antigravity-cli
mkdir -p "$h/conversations" "$h/brain/$s/.system_generated/logs" && echo store > "$h/conversations/$s.db"
sed 's|MARK-NOTE-ONE\\n</SYSTEM_MESSAGE>|MARK-NOTE-ONE\\n\\n` + executor.AgyTakeToken + `\\n</SYSTEM_MESSAGE>|' "$c/record" > "$h/brain/$s/.system_generated/logs/transcript.jsonl"
printf '{"event":"init","conversation_id":"%s"}\n{"event":"result","result":{"conversation_id":"%s","status":"SUCCESS","response":"done"}}\n' "$s" "$s"
`}),
		record: "agy/1.5.30/notes.transcript.jsonl", take: sandbox.AskedTake{Take: executor.AgyTake},
		entries: []linkedEntry{
			{entry: ".gemini", file: "GEMINI.md", own: "Mine.\n", in: "container"},
			{entry: ".gemini/config", file: "mcp_config.json", own: `{"mcpServers":{"mine":{"command":"true"}}}`, in: "kubernetes"},
			{entry: ".gemini/antigravity-cli", file: "mine.txt", own: "Mine.\n", in: "container"},
			{entry: ".gemini/antigravity-cli/brain", file: "mine.txt", own: "Mine.\n", in: "kubernetes"},
			{entry: ".gemini/antigravity-cli/conversations", file: "mine.txt", own: "Mine.\n", in: "container"},
			{entry: ".gemini/antigravity-cli/log", file: "mine.txt", own: "Mine.\n", in: "kubernetes"},
		},
	},
	executor.MuseName: {
		runner: executor.NewMuse,
		stand: standIns(map[string]string{"muse": `#!/bin/sh
case "$1" in --version) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)'; exit 0;; exec) ;; *) exit 0;; esac
` + linkedStart + `s= prev=; for a; do case "$prev" in --session-id) s=$a;; esac; prev=$a; done
p=$HOME/.local/share/muse/sessions/2026/11/22/$s; mkdir -p "$p" && cp "$c/record" "$p/session.jsonl"
`}),
		record: "muse/1.4.25/compacted.session.jsonl", summary: "done default",
		entries: []linkedEntry{
			{entry: ".config", file: "muse/settings.json", own: `{"theme":"mine"}`, lands: linkedSystem, in: "container"},
			{entry: ".config/muse", file: "settings.json", own: `{"theme":"mine"}`, lands: linkedSystem, in: "kubernetes"},
			{entry: ".config/muse/settings.json", own: `{"theme":"mine"}`, lands: linkedSystem, engine: true, in: "container"},
			{entry: ".config/muse/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "kubernetes"},
			{entry: ".agents", file: "skills/mine/SKILL.md", own: "Mine.\n", lands: linkedSkill, in: "container"},
			{entry: ".agents/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedSkill, engine: true, in: "kubernetes"},
			{entry: ".local", file: "share/muse/mine.txt", own: "Mine.\n", in: "container"},
			{entry: ".local/share/muse", file: "mine.txt", own: "Mine.\n", in: "kubernetes"},
			{entry: ".local/share/muse/sessions", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.KimiName: {
		runner: executor.NewKimi,
		// `node` runs the driver, which reports the session it made.
		stand: standIns(map[string]string{"kimi": kimiStandIns["kimi"], "node": "#!/bin/sh\n" + linkedStart +
			`s=session_6752b286-da65-4fa6-b177-7c428c2282fe d=$KIMI_CODE_HOME/sessions/wd_workspace_0123456789ab/$s
mkdir -p "$d/agents/main" && cp "$c/record" "$d/agents/main/wire.jsonl" && echo '{}' > "$d/state.json"
echo "$s" > "$HOME/.crewlet/session-report"
`}),
		record: "kimi/2.7.2/compacted.wire.jsonl", summary: "SUMMARY-OF-WORK",
		entries: []linkedEntry{
			{entry: ".kimi-code", file: "mcp.json", own: `{"mcpServers":{"mine":{"command":"m"}}}`, lands: codexBridgeURL, in: "container"},
			{entry: ".kimi-code/mcp.json", own: `{"mcpServers":{"mine":{"command":"m"}}}`, lands: codexBridgeURL, engine: true, in: "container"},
			{entry: ".kimi-code/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedRepoSkill, in: "kubernetes"},
			{entry: ".kimi-code/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "kubernetes"},
			{entry: ".kimi-code/sessions", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
	executor.HermesName: {
		runner: executor.NewHermes,
		// Its store is its record, which the carry script's stand-in dumps; the
		// script's other verbs answer as creditBoxes' do.
		stand: standIns(map[string]string{"hermes": `#!/bin/sh
case "$1" in --version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;; chat) ;;
--run-module) shift 4; case "$2" in
	gate) echo '{}' > "$4"; echo 'crewlet-carry ok';;
	overlay) mkdir -p "$4" && cp "$3" "$4/config.yaml" && echo 'crewlet-carry ok';;
	plugon) echo 'crewlet-carry ok';;
	connects) echo 'crewlet-carry none';;
	dump) cp "$3" "$6" && echo 'crewlet-carry ok';;
	esac; exit 0;;
*) exit 0;; esac
` + linkedStart + `cp "$c/record" "$HERMES_HOME/state.db"
`}),
		record: "hermes/0.23.3/session-compacted.jsonl", summary: "CONTEXT COMPACTION",
		entries: []linkedEntry{
			{entry: ".hermes", file: "config.yaml", own: "model: mine\n", lands: linkedSkill, in: "container"},
			{entry: ".hermes/skills", file: "mine/SKILL.md", own: "Mine.\n", lands: linkedSkill, in: "kubernetes"},
			{entry: ".hermes/plugins", file: "mine/plugin.yaml", own: "name: mine\n", lands: "crewlet", stays: true, in: "container"},
		},
	},
	executor.PiName: {
		runner: executor.NewPi,
		stand: standIns(map[string]string{"pi": `#!/bin/sh
case "$1" in --version) echo 1.6.0; exit 0;; esac
` + linkedStart + `f= prev=; for a; do case "$prev" in --session) f=$a;; esac; prev=$a; done
tail -n +2 "$c/record" >> "$f"
`}),
		record: "pi/1.6.0/compacted.session.jsonl", summary: "STUB SUMMARY",
		entries: []linkedEntry{
			{entry: ".pi", file: "agent/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "container"},
			{entry: ".pi/agent", file: "AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "kubernetes"},
			{entry: ".pi/agent/AGENTS.md", own: "Mine.\n", lands: linkedRule, in: "container"},
			{entry: ".pi/sessions", file: "mine.txt", own: "Mine.\n", in: "container"},
		},
	},
}

// linkedSystem is every case's standing instructions.
const linkedSystem = "You are the seat."

// linkedRequest is the run every case launches in cell: standing instructions,
// the engine's server and, for a runner that takes skills, a skill, each laid
// where the runner lays it.
func linkedRequest(name string, cell sandbox.Placement) sandbox.RunRequest {
	req := sandbox.RunRequest{Brief: "work", System: linkedSystem, MCPServers: loadsBridge, Placement: cell}
	for _, h := range executor.Registered() {
		if s, ok := h.(interface{ HandsSkills() bool }); ok && h.Name() == name && s.HandsSkills() {
			req.Skills, req.SkillLoads = loadsSkills, loadsSkillLoads
		}
	}
	return req
}

// linkedTogether is entries in groups whose every entry can be a link at once,
// none below another: a case links one group, so a runner's entries take the
// fewest launches.
func linkedTogether(entries []linkedEntry) [][]linkedEntry {
	below := func(a, b linkedEntry) bool { return strings.HasPrefix(a.entry+"/", b.entry+"/") }
	var groups [][]linkedEntry
next:
	for _, e := range entries {
		for i, g := range groups {
			if !slices.ContainsFunc(g, func(o linkedEntry) bool { return below(e, o) || below(o, e) }) {
				groups[i] = append(g, e)
				continue next
			}
		}
		groups = append(groups, []linkedEntry{e})
	}
	return groups
}

// linkedCase is one runner in one box, its harness and the next one stood in.
type linkedCase struct {
	linkedRunner
	run, next *executor.Runner
	box       sandbox.Sandbox
	req       sandbox.RunRequest
	kept      []string // the home's entries before any case
}

// newLinkedCase installs name's runner in box, one of b's, and the next one,
// another harness: Grok Build, or Kimi Code after Grok's own.
func newLinkedCase(t *testing.T, name string, b homeBackend, box sandbox.Sandbox) linkedCase {
	t.Helper()
	home := box.Home()
	c := linkedCase{linkedRunner: linkedRunners[name], box: box, req: linkedRequest(name, sandbox.Placement(b.name))}
	plantFile(t, filepath.Join(home, linkedDir, "record"), fixtureText(t, c.record))
	// BELOW EITHER START DIRECTORY a runner has, the workspace or the home.
	for _, start := range []string{"", sandbox.WorkspaceSubdir} {
		for file, body := range linkedRepo {
			plantFile(t, filepath.Join(home, start, "acme", file), body)
		}
		if c.starts {
			for file, body := range linkedStartRepo() {
				plantFile(t, filepath.Join(home, start, linkedStartName, file), body)
			}
		}
	}
	c.run, c.next = c.runner(), executor.NewGrok()
	next := standIns(map[string]string{"grok": grokStandIn})
	if name == executor.GrokName {
		c.next, next = executor.NewKimi(), standIns(kimiStandIns)
	}
	for _, r := range []*executor.Runner{c.run, c.next} {
		if err := r.Install(t.Context(), box); err != nil {
			t.Fatalf("Install: %v", err)
		}
	}
	next(t, box)
	c.stand(t, box)
	c.kept = namesIn(t, home)
	return c
}

// fixtureText is the fixture name under testdata, read out of its gzip where
// it is one.
func fixtureText(t *testing.T, name string) string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// namesIn is the names dir holds.
func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// linkedAt is one entry of a case, linked as text to target.
type linkedAt struct {
	linkedEntry
	target, text string
}

// dotfiles is where a case keeps what its entries link to: a directory of the
// home, or one out of it.
func (c linkedCase) dotfiles(t *testing.T, inside bool) string {
	t.Helper()
	if inside {
		return filepath.Join(c.box.Home(), "dotfiles")
	}
	return filepath.Join(shortDir(t), "dotfiles")
}

// linkPlace is where a case's entry leads: the directory its target is below,
// by a relative link or an absolute one.
type linkPlace struct {
	dotfiles string
	relative bool
}

// all leads every entry of a case to p.
func (p linkPlace) all(linkedEntry) linkPlace { return p }

// link makes entries links to copies of their own, the person's in them, each
// where place leads it; the home otherwise as it was before any case.
func (c linkedCase) link(t *testing.T, entries []linkedEntry, place func(linkedEntry) linkPlace) []linkedAt {
	t.Helper()
	home := c.box.Home()
	for _, name := range namesIn(t, home) {
		if !slices.Contains(c.kept, name) {
			if err := os.RemoveAll(filepath.Join(home, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	var linked []linkedAt
	var listed strings.Builder
	for _, e := range entries {
		at, to := filepath.Join(home, e.entry), place(e)
		l := linkedAt{linkedEntry: e, target: filepath.Join(to.dotfiles, e.entry)}
		l.text = l.target
		if to.relative {
			text, err := filepath.Rel(filepath.Dir(at), l.target)
			if err != nil {
				t.Fatal(err)
			}
			l.text = text
		}
		plantFile(t, filepath.Join(l.target, e.file), e.own)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(l.text, at); err != nil {
			t.Fatal(err)
		}
		listed.WriteString(e.entry + "\n")
		linked = append(linked, l)
	}
	plantFile(t, filepath.Join(home, linkedDir, "entries"), listed.String())
	return linked
}

// ended starts req with runner and waits its run out.
func (c linkedCase) ended(t *testing.T, step string, runner *executor.Runner, req sandbox.RunRequest) sandbox.RunHandle {
	t.Helper()
	handle, err := runner.Start(t.Context(), c.box, req)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	awaitOver(t, runner, c.box, handle, time.Minute, "the stand-in exits at once, so the run is stuck")
	return handle
}

// textUnder is every regular file at or below path, joined, read through no
// link below it: "" where nothing is there.
func textUnder(t *testing.T, path string) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(p) //nolint:gosec // the case's own files
		all.Write(raw)
		return err
	}); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return all.String()
}

// collects holds the collection of handle's run to what its harness wrote:
// the session packed, its record read ([linkedRunner]), and none its script
// could not read, which would leave the run's spend short.
func (c linkedCase) collects(t *testing.T, handle sandbox.RunHandle) {
	t.Helper()
	res, err := c.run.Collect(t.Context(), c.box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	said, _ := os.ReadFile(executor.PathsFor(c.box).Err())
	if stream := hostFile(t, executor.PathsFor(c.box).Result()); strings.Contains(stream, "crewlet.record_unread") {
		t.Errorf("the run's script could not read its harness's record:\n%.2000s", stream)
	}
	if res.Captured == nil {
		t.Errorf("the collection packed no session (%q):\n%s", res.Error, said)
	}
	ask := sandbox.MainThreadAsk{Session: res.SessionID, Release: res.HarnessVersion, Ended: true, Summary: c.summary != ""}
	if !ask.Summary {
		ask.Takes = []sandbox.AskedTake{c.take}
	}
	got := c.run.ReadMainThread(t.Context(), c.box, ask)
	if ask.Summary && (c.summary == "" || !strings.Contains(got.Summary.Text, c.summary)) ||
		!ask.Summary && !slices.Equal(got.Receipts.Held, []string{c.take.Take}) {
		t.Errorf("the collection read %+v off the session %q (release %q), want its record's %q:\n%s", got, res.SessionID,
			res.HarnessVersion, c.summary+c.take.Take, said)
	}
}

// EVERY HOME ENTRY KEPT AS A LINK LAUNCHES, COLLECTS AND CLEARS, ITS LINK AND
// TARGET KEPT: for each registered runner on each backend, each entry of
// #2891's table and each other home entry the runner reads, writes or streams,
// linked inside the home and out of it (both on `direct`, one each on the other
// two): a launch, collected with what its harness wrote through the link, one
// killed as its harness starts, and the next of another harness all succeed,
// the link stays, and its target holds the person's own after each. A test a
// runner, so shards deal them apart.
//
// Mutations, each red: reach one runner's home file, at its launch, its clear
// or its collection, around its HomeFiles; rename a write over the link; drop
// a runner's rows or its test.
func TestEveryRunnerHasItsLinkedHomeEntriesTested(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		if len(linkedRunners[h.Name()].entries) == 0 || linkedTests[h.Name()] == nil {
			t.Errorf("%s drives a box and has no linked home entry here: add its rows to linkedRunners and its test to "+
				"linkedTests", h.Name())
		}
	}
}

// EVERY LINKED ENTRY LEADS BOTH WAYS IN A BOX THAT IS NOT THIS HOST: `container`
// and `kubernetes` link each entry once, one inside the home and the other out
// of it, and wherever a runner has two files, or two directories, each backend
// links one of them each way, since the two are held and streamed differently.
//
// Mutation: swap one row's side, or leave it out, and its runner goes red.
func TestEveryLinkedEntryLeadsBothWaysInABoxApart(t *testing.T) {
	t.Parallel()
	for name, r := range linkedRunners {
		kinds := map[bool][]linkedEntry{}
		for _, e := range r.entries {
			kinds[e.file == ""] = append(kinds[e.file == ""], e)
			if e.inside("container") == e.inside("kubernetes") {
				t.Errorf("%s: %s is linked inside the home on container %v and on kubernetes %v, want one of them", name,
					e.entry, e.inside("container"), e.inside("kubernetes"))
			}
		}
		for file, rows := range kinds {
			for _, backend := range []string{"container", "kubernetes"} {
				in := 0
				for _, e := range rows {
					if e.inside(backend) {
						in++
					}
				}
				if len(rows) > 1 && (in == 0 || in == len(rows)) {
					t.Errorf("%s on %s links %d of its %d entries (files: %v) inside the home, want some each way", name, backend,
						in, len(rows), file)
				}
			}
		}
	}
}

// linkedTests is each runner's test of its linked home entries.
var linkedTests = map[string]func(*testing.T){
	executor.AntigravityCLIName: TestAntigravityLaunchesAndClearsItsLinkedHomeEntries,
	executor.ClaudeCodeName:     TestClaudeCodeLaunchesAndClearsItsLinkedHomeEntries,
	executor.CodexName:          TestCodexLaunchesAndClearsItsLinkedHomeEntries,
	executor.CopilotName:        TestCopilotLaunchesAndClearsItsLinkedHomeEntries,
	executor.GrokName:           TestGrokLaunchesAndClearsItsLinkedHomeEntries,
	executor.HermesName:         TestHermesLaunchesAndClearsItsLinkedHomeEntries,
	executor.KimiName:           TestKimiLaunchesAndClearsItsLinkedHomeEntries,
	executor.MuseName:           TestMuseLaunchesAndClearsItsLinkedHomeEntries,
	executor.OpenCodeName:       TestOpenCodeLaunchesAndClearsItsLinkedHomeEntries,
	executor.PiName:             TestPiLaunchesAndClearsItsLinkedHomeEntries,
	executor.QwenCodeName:       TestQwenCodeLaunchesAndClearsItsLinkedHomeEntries,
}

func TestAntigravityLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.AntigravityCLIName)
}

func TestClaudeCodeLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.ClaudeCodeName)
}

func TestCodexLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.CodexName)
}

func TestCopilotLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.CopilotName)
}

func TestGrokLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.GrokName)
}

func TestHermesLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.HermesName)
}

func TestKimiLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.KimiName)
}

func TestMuseLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.MuseName)
}

func TestOpenCodeLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.OpenCodeName)
}

func TestPiLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.PiName)
}

func TestQwenCodeLaunchesAndClearsItsLinkedHomeEntries(t *testing.T) {
	linkedEntries(t, executor.QwenCodeName)
}

// linkedEntries is runner's rows on every backend, a box a backend.
func linkedEntries(t *testing.T, runner string) {
	t.Helper()
	backends := homeBackends(t)
	t.Parallel()
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			c := newLinkedCase(t, runner, b, b.box(t))
			groups := linkedTogether(c.entries)
			for g, group := range groups {
				names := make([]string, len(group))
				for i, e := range group {
					names[i] = strings.ReplaceAll(e.entry, "/", "_")
				}
				in, out := func(linkedEntry) bool { return true }, func(linkedEntry) bool { return false }
				cases := map[string]func(linkedEntry) bool{" in the home": in, " out of the home": out}
				if b.name != "direct" { // ONE CASE, half its entries each way: the other backend's has them swapped
					cases = map[string]func(linkedEntry) bool{" split": func(e linkedEntry) bool { return e.inside(b.name) }}
				}
				for where, inside := range cases {
					t.Run(strings.Join(names, " ")+where, func(t *testing.T) {
						home, beyond := linkPlace{c.dotfiles(t, true), true}, linkPlace{c.dotfiles(t, false), false}
						place := func(e linkedEntry) linkPlace {
							if inside(e) {
								return home
							}
							return beyond
						}
						// THE NEXT HARNESS LAUNCHES WHOLE ONCE A BOX, and is its
						// launch's clear alone else ([executor.Runner.ClearArtifacts]), the
						// first a launch writes in a home and all this one does to
						// another harness's entries.
						whole := g == len(groups)-1 && where != " in the home"
						c.launchesAndClears(t, c.link(t, group, place), whole)
					})
				}
			}
		})
	}
}

// hostsOwn is what a case writes for a record's summary where this host, and
// not the box, holds the file.
const hostsOwn = "THE-HOSTS-OWN"

// offTheRecord asks session's summary beside a take, so every harness reads it
// off the record itself: with none asked, Codex reads its session's archive.
func offTheRecord(session, release string) sandbox.MainThreadAsk {
	return sandbox.MainThreadAsk{Session: session, Release: release, Ended: true, Summary: true,
		Takes: []sandbox.AskedTake{{Take: "none-served"}}}
}

// AN ENGINE'S READ OF A RECORD BEHIND A LINK IS THE BOX'S, NEVER THIS HOST'S: a
// container's or a pod's records directory linked to an absolute path that
// holds one record here and another in the box is read as the box holds it, by
// each runner whose summary and receipts the engine reads off the record. This
// proves the engine's reads alone: which file a script's own `find` enters is
// the kernel's, one here for both, and a real container's to prove
// ([TestARecordsDirectoryIsReadAsARealContainerHoldsIt]).
//
// Mutation: open the record one runner found on this host, and its rows go red.
func TestALinkedRecordIsReadAsItsBoxHoldsIt(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	for name, entry := range map[string]string{executor.CodexName: ".codex/sessions",
		executor.CopilotName: ".copilot/session-state", executor.KimiName: ".kimi-code/sessions"} {
		for _, b := range backends {
			if b.name == "direct" { // its box is this host
				continue
			}
			t.Run(name+"/"+b.name, func(t *testing.T) {
				t.Parallel()
				c := newLinkedCase(t, name, b, b.box(t))
				dir := shortDir(t)
				here, inBox := dir+strings.TrimSuffix(hostSide, "/"), dir+strings.TrimSuffix(boxSide, "/")
				if err := os.Symlink(here, inBox); err != nil { // one content until the run is over
					t.Fatal(err)
				}
				i := slices.IndexFunc(c.entries, func(e linkedEntry) bool { return e.entry == entry })
				if i < 0 {
					t.Fatalf("%s has no row for %s", name, entry)
				}
				c.link(t, c.entries[i:i+1], linkPlace{here, false}.all)
				res, err := c.run.Collect(t.Context(), c.box, c.ended(t, "the launch", c.run, c.req), queue.NewAnswerBudget(nil))
				if err != nil {
					t.Fatalf("Collect: %v", err)
				}
				ask := offTheRecord(res.SessionID, res.HarnessVersion)
				want := c.run.ReadMainThread(t.Context(), c.box, ask).Summary
				if !strings.Contains(want.Text, c.summary) {
					t.Fatalf("the record's summary reads %+v before the two differ, want its %q", want, c.summary)
				}
				if err := errors.Join(os.Remove(inBox), os.CopyFS(inBox, os.DirFS(here))); err != nil {
					t.Fatal(err)
				}
				if err := filepath.WalkDir(here, func(path string, d fs.DirEntry, err error) error {
					if err != nil || !d.Type().IsRegular() {
						return err
					}
					return os.WriteFile(path, []byte(strings.ReplaceAll(hostFile(t, path), c.summary, hostsOwn)), 0o600) //nolint:gosec // the case's own files
				}); err != nil {
					t.Fatal(err)
				}
				// A READ MADE HERE FINDS A FILE, and the wrong one: at the very
				// path the link names, this process reads other bytes.
				if own := textUnder(t, filepath.Join(c.box.Home(), entry)+"/"); !strings.Contains(own, hostsOwn) ||
					strings.Contains(own, c.summary) {
					t.Fatalf("this host's own record holds %d bytes and not its own summary alone, so the case shows nothing", len(own))
				}
				if got := c.run.ReadMainThread(t.Context(), c.box, ask).Summary; got != want {
					t.Errorf("the record's summary reads %+v, want the box's own %+v", got, want)
				}
			})
		}
	}
}

// A TAKE'S SECOND READ OF ITS ARCHIVE IS THE BOX'S, NEVER THIS HOST'S: a scrub
// that meets a line of no JSON opens the archive again, by the path the box
// spells, and on a container's or a pod's that path may hold a file here too.
// The archive read again has the size the take was sized at on both sides, so
// nothing but its bytes tells them apart.
//
// Mutation: open the archive again on this host, and a row goes red.
func TestATakesSecondReadIsTheBoxsArchive(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	for _, b := range backends {
		if b.name == "direct" { // its box is this host
			continue
		}
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			box := b.box(t).(hostHomed)
			c := newLinkedCase(t, executor.CodexName, b, box)
			c.link(t, nil, linkPlace{}.all)
			res, err := c.run.Collect(t.Context(), box, c.ended(t, "the launch", c.run, c.req), queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}

			// THE SCRIPT'S OWN ARCHIVE, a line of no JSON and a note added, once
			// as the box holds it and once, as long, as this host does.
			capture := executor.PathsFor(box).SessionCapture()
			const boxs, hosts = `{"note":"the box's own"}`, `{"note":"this host's "}`
			packed := hostFile(t, capture)
			boxOnly, hostOnly := noted(t, packed, boxs), noted(t, packed, hosts)
			plantFile(t, capture, boxOnly)
			taken := func(from sandbox.Sandbox) string {
				t.Helper()
				got, err := c.run.TakeSession(t.Context(), from, sandbox.SessionTake{Session: res.SessionID,
					Spool: testSpool(t), MaxBytes: takeBound})
				if err != nil || got.Body == nil {
					t.Fatalf("TakeSession = %+v, %v", got, err)
				}
				kept, err := io.ReadAll(got.Body)
				if err := errors.Join(err, got.Body.Close()); err != nil {
					t.Fatalf("reading the take: %v", err)
				}
				var all strings.Builder
				eachPacked(t, bytes.NewReader(kept), func(_ *tar.Header, text string) { all.WriteString(text) })
				return all.String()
			}
			want := taken(box)
			if !strings.Contains(want, boxs) {
				t.Fatalf("the take of the box's archive holds no %s, so this case shows nothing", boxs)
			}

			apart := box.apart(shortDir(t))
			here := executor.PathsFor(apart).SessionCapture()
			plantFile(t, here, hostOnly)
			if own := hostFile(t, here); own == boxOnly || len(own) != len(boxOnly) {
				t.Fatalf("this host's archive is %d bytes, the box's %d; want as many and others", len(own), len(boxOnly))
			}
			if got := taken(apart); got != want {
				t.Errorf("the take holds this host's note %v and the box's %v; want what the box's archive gives, byte for byte",
					strings.Contains(got, hosts), strings.Contains(got, boxs))
			}
		})
	}
}

// noted is packed, a gzipped tar, with a line of no JSON and then note added to
// its first file, stored and not compressed: two notes as long make two
// archives as long.
func noted(t *testing.T, packed, note string) string {
	t.Helper()
	var out strings.Builder
	zw, err := gzip.NewWriterLevel(&out, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	to, added := tar.NewWriter(zw), false
	eachPacked(t, strings.NewReader(packed), func(h *tar.Header, text string) {
		if h.Typeflag == tar.TypeReg && !added {
			added = true
			text += "no JSON at all\n" + note + "\n"
			h.Size = int64(len(text))
		}
		if err := to.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(to, text); err != nil {
			t.Fatal(err)
		}
	})
	if err := errors.Join(to.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// linkKept holds l's entry to the link it was after step.
func (c linkedCase) linkKept(t *testing.T, step string, l linkedAt) {
	t.Helper()
	if got, err := os.Readlink(filepath.Join(c.box.Home(), l.entry)); err != nil || got != l.text {
		t.Errorf("after %s %s leads to %q (%v), want its link to %s kept", step, l.entry, got, err, l.text)
	}
}

// ownKept holds l's link and the person's own bytes in its target to what they
// were after step, or, in the home of a box that is no person's, to what l says
// it leaves.
func (c linkedCase) ownKept(t *testing.T, step string, l linkedAt) {
	t.Helper()
	c.linkKept(t, step, l)
	want := l.own
	if l.apart != "" && c.req.Placement != sandbox.Direct && !filepath.IsAbs(l.text) {
		want = l.apart
	}
	if got := hostFile(t, filepath.Join(l.target, l.file)); got != want {
		t.Errorf("after %s the target of %s holds %q, want %q of the person's own %q", step, l.entry, got, want, l.own)
	}
}

// launchesAndClears is one case: linked's entries links, two launches, and the
// next harness's, or its clear alone.
func (c linkedCase) launchesAndClears(t *testing.T, linked []linkedAt, whole bool) {
	t.Helper()
	handle := c.ended(t, "the first launch", c.run, c.req)
	for i, l := range linked {
		seen := textUnder(t, filepath.Join(c.box.Home(), linkedDir, "seen", string(rune('0'+i))))
		if !strings.Contains(seen, l.lands) {
			t.Errorf("the harness started on %.2000q at %s, want the run's own %q there", seen, l.entry, l.lands)
		}
		for _, own := range []string{linkedRule, linkedRepoSkill} {
			if of := strings.ReplaceAll(own, "acme", linkedStartName); c.starts && strings.Contains(seen, of) {
				t.Errorf("%s brought the harness %q of the repository it starts in, which it reads itself:\n%.2000q",
					l.entry, of, seen)
			}
		}
		c.ownKept(t, "the first run", l)
	}
	c.collects(t, handle)

	cut := filepath.Join(c.box.Home(), ".cut")
	plantFile(t, cut, "")
	// HANDED NO SKILL, so what the first run's launch laid goes at this one's.
	bare := c.req
	bare.Skills, bare.SkillLoads = nil, sandbox.SkillWiring{}
	c.ended(t, "the killed launch", c.run, bare)
	if _, err := os.Stat(cut); !os.IsNotExist(err) {
		t.Fatal("the stand-in never cut the run, so this case shows nothing")
	}
	for _, l := range linked {
		c.linkKept(t, "the killed run", l)
	}
	if whole {
		c.ended(t, "the next launch, of another harness", c.next, sandbox.RunRequest{Brief: "work", Placement: c.req.Placement})
	} else if _, err := c.next.ClearArtifacts(t.Context(), c.box); err != nil {
		t.Fatalf("the next launch's clear, of another harness: %v", err)
	}
	for _, l := range linked {
		c.ownKept(t, "the next run", l)
		if left := textUnder(t, l.target); l.lands != "" && !l.stays && strings.Contains(left, l.lands) {
			t.Errorf("the runs left their %q in the target of %s: %.2000q", l.lands, l.entry, left)
		}
	}
}

// A HOME ENTRY A LAUNCH COULD NOT WRITE THROUGH ITS LINK FAILS IT BY NAME WITH
// NOTHING HELD: for each entry a runner's launch holds or writes, on each
// backend, linked into the engine's own directory or to what the person made
// read-only, the launch is refused naming the entry, the link and its target
// stay as they were, and the next launch, of another harness, starts. One the
// launch holds and writes nothing in runs over what is read-only.
//
// Mutation: hold the file before asking whether it can be written back, and
// the held copy fails the next launch's clear.
func TestAHomeEntryALaunchCannotWriteRefusesItByNameWithNothingHeld(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	for name, r := range linkedRunners {
		written := slices.DeleteFunc(slices.Clone(r.entries), func(e linkedEntry) bool { return !e.engine })
		if len(written) == 0 {
			continue
		}
		for _, b := range backends {
			t.Run(name+"/"+b.name, func(t *testing.T) {
				t.Parallel()
				c := newLinkedCase(t, name, b, b.box(t))
				for _, e := range written {
					entry := strings.ReplaceAll(e.entry, "/", "_")
					t.Run(entry+" in the engine's directory", func(t *testing.T) {
						// A FILE THE LAUNCH HOLDS is refused however its link
						// is spelled; a directory it writes a file of its own
						// in by an absolute link alone, since a relative one
						// may reach the work directory (package sandbox's doc).
						l := c.link(t, []linkedEntry{e}, linkPlace{executor.PathsFor(c.box).WorkDir() + "/mine", e.file == ""}.all)[0]
						c.refused(t, l, sandbox.PathEngineDir)
					})
					// ROOT WRITES PAST A FILE'S MODE, so nothing here is
					// read-only to it.
					if os.Geteuid() == 0 {
						continue
					}
					t.Run(entry+" read-only", func(t *testing.T) {
						l := c.link(t, []linkedEntry{e}, linkPlace{c.dotfiles(t, false), false}.all)[0]
						readOnly(t, l.target)
						if e.unwritten {
							c.ended(t, "the launch over a file closed to writes", c.run, c.req)
							c.ownKept(t, "the run over a file closed to writes", l)
							return
						}
						c.refused(t, l, sandbox.PathDenied)
					})
				}
			})
		}
	}
}

// readOnly takes every write from path, a file or a directory, until the test
// ends.
func readOnly(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, info.Mode().Perm()&0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode().Perm()) })
}

// refused is one refusal: l an entry the launch cannot write, why refusal.
func (c linkedCase) refused(t *testing.T, l linkedAt, refusal sandbox.PathRefusal) {
	t.Helper()
	at := filepath.Join(c.box.Home(), l.entry)
	_, err := c.run.Start(t.Context(), c.box, c.req)
	var refused *sandbox.PathRefusedError
	if !errors.As(err, &refused) || refused.Refusal != refusal || !strings.Contains(err.Error(), at) {
		t.Fatalf("the launch answered %v, want refused as %s naming %s", err, refusal, at)
	}
	c.ownKept(t, "the refused launch", l)
	// A HOLD LEFT would put its copy over what the person writes next.
	if l.file == "" && refusal != sandbox.PathDenied {
		l.own += " "
		plantFile(t, l.target, l.own)
	}
	c.ended(t, "the next launch, of another harness", c.next, sandbox.RunRequest{Brief: "work"})
	c.ownKept(t, "the next run", l)
}
