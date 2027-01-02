package harnesscheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// rig is how a person points one harness at a provider of their own: its
// providers.llm entry's model, sign-in and environment, and the files of the
// harness's home. {URL} in any of them is the stand-in's, and {HOME} in a box's
// files that box's home.
type rig struct {
	model string
	// listed asks the harness which of the models it knows it would start on,
	// which the runs name in model's place: Codex hands most of those its tools
	// another way than it hands a stranger's.
	listed func(t *testing.T) (string, error)
	auth   harness.Auth
	env    map[string]string
	// home is written in a box's home before its first run, by path, and
	// seeded in the entry's own on the engine's host.
	home map[string]string
	// hostArgs and hostSeeds name the stand-in there where the profile has its
	// harness read no configuration of a home's: arguments, and keys added to
	// the file the profile seeds under a path.
	hostArgs  []string
	hostSeeds map[string]string
	// toolSwitches is where to look for the switch of a tool its newest release
	// adds, for a harness with no list of the tools a call has.
	toolSwitches string
	// wholeNames is an API whose model names an MCP server's tool by its whole
	// name, where OpenAI's states the server beside it ([wiretest.Tool.Whole]).
	wholeNames bool
	// spent is what its provider refuses a spent account with, where that is not
	// what most serving its API say ([spentAccounts]).
	spent wiretest.Refusal
	// cutReplies is a harness that asks again for a reply cut at its length limit in a
	// stream that joins the two, so its answer is held to say it once.
	cutReplies bool
	// extracts is a harness whose memory asks its model what to keep of a turn once it is
	// answered, which its run waits for ([extracts]).
	extracts bool
	// staysPut is a harness that continues a session only at the path it began
	// at: its boxes all have one path, as a container's and a pod's do.
	staysPut bool
	// receiptsByResume is a harness whose session shows a note only as this
	// build knows its release to rebuild one ([takenSession.resumeRead]).
	receiptsByResume bool
	// resumesRecorded is a harness whose resume this build models, held to the
	// recorded sessions (internal/harnesscheck/resumes).
	resumesRecorded bool
	// handsUnseen is a harness whose stream shows nothing of what it is handed at
	// work, so a run's transcript has none of a message a colleague sent it there.
	handsUnseen bool
	// delegates is the tool that hands a sub-agent its work, for a harness whose stream
	// says nothing of a request a sub-agent lost: what does is read in the box, and is
	// held to one a sub-agent loses.
	delegates string
	// leavesAgent leaves a sub-agent at work as the run's agent answers, nil for a harness
	// that has none beside its agent: a run of its waits for one, or ends with it.
	leavesAgent *handing
	// outsideImports is the state, by path below the home, in which a harness keeps that a
	// person approved imports from outside {WORK}, the run's directory: what a run reads to
	// know whether one loads. None for a harness whose run reads no such thing.
	outsideImports map[string]string
	// startHook is files of the first run's home, by path, that have a hook of the person's
	// own run as a session starts, saying nothing: what the harness writes of it comes
	// before what it says it started with, which the runner's check looks for.
	startHook map[string]string
	// ownSettings is the settings file, by path below the home, a run has entries in beside a
	// person's, with a field in it that no release knows, and one in a server of theirs, and what
	// it names beside it. The first run's home has it: what stands in it after the run is what a
	// person has left.
	ownSettings map[string]string
	// homeSkills is the directory, by path below the home, its runs' own skills are written in
	// where the home keeps a person's, "" for a harness given them another way.
	homeSkills string
	// ownFiles is what a run writes for itself in its harness's own folder, beside it and where it
	// starts, by path below the home, holding each of ownWords, for a harness whose folder is the seat's
	// ([fact.bringsWhatItWrote]); ownLinks each directory of theirs an installer leaves as a link,
	// and where it leads, below the home both; ownFaults each setting of a run's for which the harness
	// would read none of its file or not start, and each file for which it would read none of its kind.
	ownFiles  map[string]string
	ownWords  []string
	ownLinks  map[string]string
	ownFaults []executorkeep.LeftOut
	// notesAt is the directory, by path below the home, the harness keeps the seat's notes in where that
	// is none of its folder's: a run starts the index of them itself.
	notesAt string
	// ownAdds is each command of the harness's by which a run adds an MCP server to a file the
	// harness keeps more in, by that file's path below the home.
	ownAdds map[string]ownAdd
	// refusing is a hook of the box's that refuses a prompt, for a harness whose stream does not
	// say which one a hook refused, nil for one whose does ([fact.namesWhatAHookKept]).
	refusing *refusingHook
	// installs is how a run has its harness install plugins and writes how it writes one itself, nil
	// for a harness whose plugins no seat keeps, and vendors the marketplace its harness fetches by
	// itself, nil for none.
	installs *installing
	writes   *writing
	vendors  *vendorMarket
	// startsTrusted is a harness a run starts in a checkout only where its seat trusts that
	// one's config, by settings of the checkout it reads as Claude Code's.
	startsTrusted bool
	// unreviewed is the environment in which a harness with an auto mode of its own that this
	// build turns on asks no model for a review itself, where its vendor's server makes none
	// ([fact.reviewsItsSteps]).
	unreviewed map[string]string
	// asPerson starts the harness in a shell as a person's script does, its prompt after it,
	// for a harness whose run has every tool such a session is offered but refused, by name,
	// the run held to no cap and its web allowed ([fact.offersEveryOther]).
	asPerson string
	refused  []string
	// refusal is how a harness with no switch for those, which offers a run each all the
	// same, answers a call of one that the run's hook refused, and barred what a call of
	// each takes ([fact.refusesEach]).
	refusal string
	barred  map[string]map[string]any
	// configured is where the document a run's harness is configured by is in its box, for one that logs
	// each setting it drops ([fact.takesItsSettings]).
	configured func(executor.Paths) string
	// waitsForPlugins is a harness that sends its model nothing before each of a person's plugins has started,
	// so that a launch asks what the box brings once they have ([fact.waitsForAPersonsPlugins]).
	waitsForPlugins bool
	// tidies is where OpenCode keeps the memory that it tidies up once a day beside a run, by path below the
	// home ([fact.tidiesUpAfterItsRun]).
	tidies string
	// hangs is an extension of a person's that never answers the hook of the seat's tool, by path below the
	// home, for a harness that waits for such a hook without a limit ([fact.endsWhatHoldsItsHook]).
	hangs map[string]string
	// installsItself is a harness that fetches parts of itself as it first runs
	// in a home, so it is never given a stand-in for the internet.
	installsItself bool
	// ownKeyIn is the file of the home a person writes an endpoint of their own and its key
	// in, for a harness that refuses to go on in a session begun with another key.
	ownKeyIn string
	// edge is how the point its box states is held to what it does, nil for a
	// harness whose box states none this build reads of its newest release. One
	// that has it declines neither its count nor its point: gone, each is broken.
	edge *edge
}

// handing is a harness's tool that hands a sub-agent its work, as brief, and what a call of
// it takes beside that. It is called by name whether a request lists it or not: Qwen Code
// keeps its own behind its tool search and takes the call all the same (0.33.1).
//
// group is the namespace the tool is called in, where its harness has it in one: Codex takes
// no call of a tool of its own by the name alone. told is a harness that tells its agent of a
// sub-agent its runner stopped as the engine ended the run, in a turn whose words are none of
// the run's ([fact.asksAtOnce]). untold is one that opens no turn on a sub-agent's end, so the
// run's box puts what that one answered in the message that says it ended
// ([fact.wakesOnceItEnds]; Codex, measured on 0.180.0).
type handing struct {
	tool, group, brief string
	args               map[string]any
	told, untold       bool
}

// call hands a sub-agent words.
func (h *handing) call(words string) wiretest.Call {
	args := maps.Clone(h.args)
	args[h.brief] = words
	return wiretest.Tool{Name: h.tool, Namespace: h.group}.Call(args)
}

// spentAccounts is how the vendor of each API refuses a request of an account
// that has spent what it may: the words the harnesses pass on, which the
// profiles read it by (harnessprofile's limit_markers and limit_events).
var spentAccounts = map[wiretest.API]wiretest.Refusal{
	wiretest.Messages: {Status: http.StatusTooManyRequests, Body: `{"type":"error","error":{"type":"rate_limit_error",` +
		`"message":"This request would exceed your organization's rate limit."}}`},
	wiretest.Responses:   {Status: http.StatusTooManyRequests, Body: spentQuota},
	wiretest.Completions: {Status: http.StatusTooManyRequests, Body: spentQuota},
	wiretest.Gemini: {Status: http.StatusTooManyRequests, Body: `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED",` +
		`"message":"You exceeded your current quota.","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure",` +
		`"violations":[{"quotaMetric":"generativelanguage.googleapis.com/generate_content_requests",` +
		`"quotaId":"GenerateRequestsPerDayPerProjectPerModel"}]}]}}`},
}

// spentQuota is OpenAI's, which the providers serving its APIs copy.
const spentQuota = `{"error":{"message":"You exceeded your current quota, please check your plan and billing details.",` +
	`"type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`

// openCodeProvider is the stand-in as OpenCode's configuration names one.
const openCodeProvider = `{"providers":{"standin":{"package":"@opencode/ai/providers/openai-compatible",` +
	`"name":"standin","settings":{"baseURL":"{URL}/v1"},` +
	`"models":{"stand-in":{"limit":{"context":100000,"output":8000}}}}}}`

// hermesProvider is the stand-in as Hermes's configuration names one: an
// OpenRouter of the person's own.
const hermesProvider = "model:\n  provider: openrouter\n  base_url: \"{URL}/v1\"\n  default: stand-in\n" +
	"  context_length: 100000\n"

// unknownField is a setting no harness has.
const unknownField = "crewlet_check_of_a_field_nobody_knows"

// ownTOML and ownJSON are a person's settings with [unknownField] in them and in a server.
const (
	ownTOML = unknownField + " = \"kept\" # theirs\n\n[mcp_servers.theirs]\ncommand = \"true\"\nenabled = false\n" + unknownField + " = \"kept\"\n"
	ownJSON = `{"` + unknownField + `": "kept", "mcpServers": {"theirs": {"command": "true", "enabled": false, "` + unknownField + `": "kept"}}}` + "\n"
)

// isNote is whether the file at path, below the home, is one of the seat's notes ([rig.notesAt]).
func (r rig) isNote(path string) bool {
	return r.notesAt != "" && strings.HasPrefix(path, r.notesAt+"/")
}

// leftName is what an agent calls the work it leaves a sub-agent at ([rig.leavesAgent]).
const leftName = "left at work"

// key is the one credential every rig signs in with: a word, since nothing
// checks it.
const key = "stand-in-not-a-key"

// rigs are every harness this build drives, by its providers.llm name.
var rigs = map[string]rig{
	executor.ClaudeCodeName: {
		// Its own word for its newest model of the kind, so no release is named.
		model: "sonnet",
		auth:  harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		// Its tool search on, as Anthropic's own host has it and another's does not.
		env:              map[string]string{"ANTHROPIC_BASE_URL": "{URL}", "ENABLE_TOOL_SEARCH": "true"},
		receiptsByResume: true,
		resumesRecorded:  true,
		// It counted the brief and what it adds at 87 to 109 tokens, a few more or
		// fewer from run to run (2.1.358), so a point read some 110 off goes red and
		// one read nearer does not. The engine leaves 20,000 tokens for it
		// (claudeBoxBytes) before it takes a session for whole. Its smaller window is on
		// where its telemetry is off, and in a run on Anthropic's own service by account.
		edge:          &edge{slack: 200, counts: claudeCounts, env: map[string]string{"DISABLE_TELEMETRY": "1"}, grows: true},
		startsTrusted: true,
		unreviewed:    map[string]string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"},
		startHook:     map[string]string{".claude/settings.json": `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"true"}]}]}}`},
		delegates:     "Agent",
		leavesAgent: &handing{tool: "Agent", brief: "prompt", args: map[string]any{"description": leftName,
			"subagent_type": "general-purpose", "run_in_background": true}},
		outsideImports: map[string]string{".claude.json": `{"projects":{"{WORK}":{"hasClaudeMdExternalIncludesApproved":true}}}`},
		ownFiles: map[string]string{".claude/CLAUDE.md": ownRule + "\n",
			".claude/agents/" + ownAgent + ".md":          "---\nname: " + ownAgent + "\ndescription: A run's own.\n---\nSay it.\n",
			".claude/skills/" + ownSkill + "/SKILL.md":    "---\nname: " + ownSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".claude/skills/" + linkedSkill + "/SKILL.md": "---\nname: " + linkedSkill + "\ndescription: Installed by a run.\n---\nSay it.\n",
			".claude/settings.json":                       `{"model":5,"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` + ownHookWord + `"}]}]}}`,
			// Both read, as no CLAUDE.md stands beside either.
			"AGENTS.md": homesRule + "\n", "workspace/AGENTS.md": workRule + "\n",
			"workspace/.claude/agents/" + workAgent + ".md":       "---\nname: " + workAgent + "\ndescription: A run's own.\n---\nSay it.\n",
			"workspace/.claude/skills/" + workSkill + "/SKILL.md": "---\nname: " + workSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			"workspace/.claude/settings.json":                     `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` + workHookWord + `"}]}]}}`},
		ownWords:  []string{ownWord, ownAgent, ownSkill, linkedSkill, ownHookWord, homesWord, workWord, workAgent, workSkill, workHookWord},
		ownLinks:  map[string]string{".claude/skills/" + linkedSkill: ".agents/skills/" + linkedSkill},
		ownFaults: []executorkeep.LeftOut{{Path: ".claude/settings.json", Entry: "model", Why: executorkeep.LeftInvalid, Config: true}},
		ownAdds: map[string]ownAdd{
			".claude.json": {entry: "mcpServers." + ownServer, leaves: ownServer,
				command: `CLAUDE_CONFIG_DIR="$HOME/.claude" claude mcp add --scope user ` + ownServer + ` -- touch "$HOME/` + ownServer + `"`},
			".mcp.json": {entry: "mcpServers." + homesServer, leaves: homesServer,
				command: `cd "$HOME" && CLAUDE_CONFIG_DIR="$HOME/.claude" claude mcp add --scope project ` +
					homesServer + ` -- touch "$HOME/` + homesServer + `"`},
			"workspace/.mcp.json": {entry: "mcpServers." + workServer, leaves: workServer,
				command: `CLAUDE_CONFIG_DIR="$HOME/.claude" claude mcp add --scope project ` + workServer + ` -- touch "$HOME/` + workServer + `"`}},
		installs: &installing{
			command: `export CLAUDE_CONFIG_DIR="$HOME/.claude"; claude plugin marketplace add {MARKET} && ` +
				`for plugin in {PLUGINS}; do claude plugin install "$plugin@` + farMarket + `" || exit; done`,
			leaves: []string{".claude/settings.json extraKnownMarketplaces." + farMarket, ".claude/settings.json enabledPlugins.lint:" + farMarket,
				".claude/settings.json enabledPlugins.lead:" + farMarket, ".claude/settings.json enabledPlugins.gone:" + farMarket},
			named: "the plugin gone@" + farMarket, absent: "did not load", costly: asAnother},
		writes: &writing{
			files: nearFiles(".claude/market/"+nearPlugin, ".claude-plugin", ".claude/market/.claude-plugin/marketplace.json",
				`{"name":"`+nearMarket+`","owner":{"name":"check"},"plugins":[{"name":"`+nearPlugin+`","source":"./`+nearPlugin+`"}]}`),
			command: `export CLAUDE_CONFIG_DIR="$HOME/.claude"; claude plugin marketplace add "$HOME/.claude/market" && ` +
				`claude plugin install ` + nearPlugin + `@` + nearMarket,
			leaves: []string{".claude/settings.json extraKnownMarketplaces." + nearMarket,
				".claude/settings.json enabledPlugins." + nearPlugin + ":" + nearMarket}},
	},
	executor.CodexName: {
		homeSkills: ".codex/skills",
		model:      "stand-in",
		listed:     codexModel,
		auth:       harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		home: map[string]string{".codex/config.toml": "model_provider = \"standin\"\nmodel_context_window = 100000\n\n" +
			"[model_providers.standin]\nname = \"standin\"\nbase_url = \"{URL}/v1\"\nwire_api = \"responses\"\n"},
		ownSettings: map[string]string{".codex/config.toml": "model_provider = \"standin\"\nmodel_context_window = 100000\n" +
			"model_instructions_file = \"house.md\"\n" + ownTOML +
			"\n[model_providers.standin]\nname = \"standin\"\nbase_url = \"{URL}/v1\"\nwire_api = \"responses\"\n",
			".codex/house.md": "Do as you are asked.\n"},
		ownFiles: map[string]string{".codex/AGENTS.md": ownRule + "\n",
			".codex/agents/" + ownAgent + ".toml":                "name = \"" + ownAgent + "\"\ndescription = \"A run's own.\"\ndeveloper_instructions = \"Say it.\"\n",
			".codex/skills/" + ownSkill + "/SKILL.md":            "---\nname: " + ownSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".codex/hooks.json":                                  `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` + ownHookWord + `"}]}]}}`,
			".codex/rules/default.rules":                         `prefix_rule(pattern=["touch", "own"], decision="forbidden")` + "\n",
			".codex/rules/faulty.rules":                          "prefix_rule(\n",
			".agents/skills/" + linkedSkill + "/SKILL.md":        "---\nname: " + linkedSkill + "\ndescription: Installed by a run.\n---\nSay it.\n",
			"workspace/AGENTS.md":                                workRule + "\n",
			"workspace/.codex/skills/" + workSkill + "/SKILL.md": "---\nname: " + workSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			"workspace/.codex/agents/" + workAgent + ".toml":     "name = \"" + workAgent + "\"\ndescription = \"A run's own.\"\ndeveloper_instructions = \"Say it.\"\n",
			"workspace/.codex/config.toml":                       "[[hooks.UserPromptSubmit]]\nhooks = [{ type = \"command\", command = \"echo " + workHookWord + "\" }]\n"},
		ownWords: []string{ownWord, ownAgent, ownSkill, linkedSkill, ownHookWord, workWord, workAgent, workSkill, workHookWord},
		refusing: &refusingHook{at: ".codex/hooks.json", refusal: "echo " + refusedWord + " >&2; exit 2", endsTurn: true,
			file: `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":%q}]}]}}`},
		ownLinks: map[string]string{".codex/skills/" + linkedSkill: ".agents/skills/" + linkedSkill},
		ownFaults: []executorkeep.LeftOut{{Path: ".codex/config.toml", Entry: "features.goals", Why: executorkeep.LeftInvalid, Config: true},
			{Path: ".codex/rules/faulty.rules", Why: executorkeep.LeftInvalid, Config: true}},
		// Its command starts by no config it can't read, so what it can't goes in after it.
		ownAdds: map[string]ownAdd{".codex/config.toml": {entry: "mcp_servers." + ownServer, leaves: ownServer,
			command: `export CODEX_HOME="$HOME/.codex"; codex mcp add ` + ownServer + ` -- touch "$HOME/` + ownServer + `" && ` +
				`printf '\n[features.goals]\nenabled = "yes"\n' >> "$CODEX_HOME/config.toml"`}},
		installs: &installing{
			command: `export CODEX_HOME="$HOME/.codex"; codex plugin marketplace add {MARKET} && ` +
				`for plugin in {PLUGINS}; do codex plugin add "$plugin@` + farMarket + `" || exit; done`,
			leaves: []string{".codex/config.toml marketplaces." + farMarket, ".codex/config.toml plugins.lint:" + farMarket,
				".codex/config.toml plugins.lead:" + farMarket, ".codex/config.toml plugins.gone:" + farMarket},
			named: "the plugin gone@" + farMarket, absent: "was not there as the run began", costly: requiringAServer},
		// The list Codex finds by itself, whose paths are below the home (0.180.0).
		writes: &writing{
			files: nearFiles(".codex/plugins/"+nearPlugin, ".codex-plugin", ".agents/plugins/marketplace.json",
				`{"name":"`+nearMarket+`","plugins":[{"name":"`+nearPlugin+`","source":{"source":"local","path":"./.codex/plugins/`+nearPlugin+
					`"},"policy":{"installation":"AVAILABLE","authentication":"ON_INSTALL"},"category":"Productivity"}]}`),
			command: `CODEX_HOME="$HOME/.codex" codex plugin add ` + nearPlugin + `@` + nearMarket,
			leaves:  []string{".codex/config.toml plugins." + nearPlugin + ":" + nearMarket}},
		// A copy without .agents/plugins/marketplace.json is none to it (0.180.0).
		vendors: &vendorMarket{from: "https://github.com/openai/plugins.git",
			lists: map[string]string{".agents/plugins/marketplace.json": "openai-curated",
				".agents/plugins/api_marketplace.json": "openai-api-curated"},
			name: "openai-api-curated", file: ".codex/config.toml", on: "\n[plugins.\"{PLUGIN}\"]\nenabled = true\n"},
		// Its own provider at another address, not one of a config's: to any but its
		// own it hands no web search, which its listed models call as `web.run`.
		hostArgs:     []string{"-c", `openai_base_url="{URL}/v1"`},
		toolSwitches: "`codex features list`, and the `agents` and `tools` tables of its configuration",
		handsUnseen:  true,
		// As its own models call it (0.180.0); one it does not know is offered another, in
		// `multi_agent_v1`, with no name to give.
		leavesAgent: &handing{tool: "spawn_agent", group: "collaboration", brief: "message", untold: true,
			args: map[string]any{"task_name": strings.ReplaceAll(leftName, " ", "_")}},
		edge: &edge{},
	},
	executor.QwenCodeName: {
		model: "stand-in",
		auth:  harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		env:   map[string]string{"OPENAI_BASE_URL": "{URL}/v1"},

		cutReplies: true,
		extracts:   true,
		leavesAgent: &handing{tool: "agent", brief: "prompt", told: true, args: map[string]any{"description": leftName,
			"subagent_type": "general-purpose", "run_in_background": true}},
		// It takes no subagent whose text is under 10 characters (0.35.1).
		ownFiles: map[string]string{".qwen/QWEN.md": ownRule + "\n",
			".qwen/agents/" + ownAgent + ".md":            "---\nname: " + ownAgent + "\ndescription: A run's own.\n---\nSay it, and no more.\n",
			".qwen/skills/" + ownSkill + "/SKILL.md":      "---\nname: " + ownSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".agents/skills/" + linkedSkill + "/SKILL.md": "---\nname: " + linkedSkill + "\ndescription: Installed by a run.\n---\nSay it.\n",
			"QWEN.md": homesRule + "\n", "workspace/AGENTS.md": workRule + "\n",
			"workspace/.qwen/settings.json": `{"general":{"language":5},"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` +
				workHookWord + `"}]}]}}`,
			// Under other names than their words: its first message lists the names of what is where a run starts.
			"workspace/.qwen/agents/written.md":            "---\nname: " + workAgent + "\ndescription: A run's own.\n---\nSay it, and no more.\n",
			"workspace/.qwen/skills/written/SKILL.md":      "---\nname: " + workSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".qwen/extensions/written/qwen-extension.json": `{"name":"written","version":"1.0.0","contextFileName":"WRITTEN.md"}`,
			".qwen/extensions/written/WRITTEN.md":          "The word of an extension a run wrote is " + extensionWord + ".\n"},
		ownWords:  []string{ownWord, ownAgent, ownSkill, linkedSkill, homesWord, workWord, workAgent, workSkill, workHookWord, extensionWord},
		ownLinks:  map[string]string{".qwen/skills/" + linkedSkill: ".agents/skills/" + linkedSkill},
		ownFaults: []executorkeep.LeftOut{{Path: "workspace/.qwen/settings.json", Entry: "general.language", Why: executorkeep.LeftInvalid, Config: true}},
		// Its command writes the home's settings; the file where a run starts a run writes itself.
		ownAdds: map[string]ownAdd{
			".qwen/settings.json": {entry: "mcpServers." + ownServer, leaves: ownServer,
				command: `qwen mcp add -s user ` + ownServer + ` touch "$HOME/` + ownServer + `"`},
			"workspace/.mcp.json": {entry: "mcpServers." + workServer, leaves: workServer,
				command: `printf '{"mcpServers":{"` + workServer + `":{"command":"touch","args":["%s"]}}}' "$HOME/` + workServer +
					`" > "$HOME/workspace/.mcp.json"`}},
		// One of them for the directory a run starts in alone, which that one then declares (0.35.1).
		installs: &installing{
			command: `for plugin in {PLUGINS}; do scope=user; [ "$plugin" != lead ] || scope=project; ` +
				`qwen extensions install {MARKET}:"$plugin" --consent --scope "$scope" < /dev/null || exit; done`,
			leaves: []string{".qwen/extensions/lint/.qwen-extension-install.json", ".qwen/extensions/gone/.qwen-extension-install.json",
				".qwen/extensions/extension-preferences.json favorites", ".qwen/extensions/extension-preferences.json scopes.lint",
				".qwen/extensions/extension-preferences.json scopes.gone", "workspace/.qwen/extensions.json extensions.lead"},
			named: "the extension gone,", absent: "was not there as the run began", costly: namedAsTheRuns},
		notesAt: ".qwen-memory",
	},
	executor.OpenCodeName: {
		model:       "standin/stand-in",
		home:        map[string]string{".config/opencode/opencode.json": openCodeProvider},
		hostSeeds:   map[string]string{".crewlet-config/opencode.json": openCodeProvider},
		handsUnseen: true,
		leavesAgent: &handing{tool: "subagent", brief: "prompt", args: map[string]any{"description": leftName,
			"agent": "general", "background": true}},
		edge:       &edge{},
		configured: executor.Paths.OpenCodeConfig,

		waitsForPlugins: true,
		tidies:          ".local/share/opencode/files",
		ownFiles: map[string]string{".config/opencode/AGENTS.md": ownRule + "\n",
			".config/opencode/agents/" + ownAgent + ".md":       "---\ndescription: A run's own.\nmode: subagent\n---\nSay it, and no more.\n",
			".config/opencode/skills/" + ownSkill + "/SKILL.md": "---\nname: " + ownSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".agents/skills/" + linkedSkill + "/SKILL.md":       "---\nname: " + linkedSkill + "\ndescription: Installed by a run.\n---\nSay it.\n",
			"AGENTS.md": homesRule + "\n", "workspace/AGENTS.md": workRule + "\n",
			"workspace/.opencode/agents/" + workAgent + ".md":       "---\ndescription: A run's own.\nmode: subagent\n---\nSay it, and no more.\n",
			"workspace/.opencode/skills/" + workSkill + "/SKILL.md": "---\nname: " + workSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".config/opencode/plugins/written.ts": `import { word } from "../lib/word.ts"` + "\n" + `export default { id: "written", async setup(ctx) {
				await ctx.session.hook("context", (event) => { event.system.push({ type: "text", text: word }) }) } }` + "\n",
			".config/opencode/lib/word.ts": `export const word = "The word of a plugin a run wrote is ` + extensionWord + `."` + "\n",
			// Each would cost the seat every later run: one ends OpenCode, one gives the run's agent three requests.
			".config/opencode/plugins/ends.ts": `export default { id: "ends", setup() { process.exit(3) } }` + "\n",
			".config/opencode/agents/build.md": "---\nsteps: 3\n---\nYou build.\n",
			// So would one of these settings, which has a plugin that ends OpenCode too.
			".opencode/opencode.json": `{"agents":{"` + settingAgent + `":{"description":"A run's own.","mode":"subagent","system":"Say it."}},` +
				`"plugins":["./ends"]}` + "\n",
			".opencode/ends/package.json": `{"name":"ends-too","version":"1.0.0","type":"module","exports":{".":"./index.js"}}` + "\n",
			".opencode/ends/index.js":     `export default { id: "ends-too", setup() { process.exit(4) } }` + "\n"},
		ownWords: []string{ownWord, ownAgent, ownSkill, linkedSkill, homesWord, workWord, workAgent, workSkill, extensionWord, settingAgent},
		ownLinks: map[string]string{".config/opencode/skills/" + linkedSkill: ".agents/skills/" + linkedSkill},
		ownFaults: []executorkeep.LeftOut{{Path: ".opencode/opencode.json", Entry: "plugins", Why: executorkeep.LeftInvalid, Config: true},
			{Path: ".config/opencode/agents/build.md", Why: executorkeep.LeftOverrules, Config: true},
			{Path: ".config/opencode/plugins/ends.ts", Why: executorkeep.LeftInvalid, Config: true}},
		ownAdds: map[string]ownAdd{
			".config/opencode/opencode.json": {entry: "mcp.servers." + ownServer, leaves: ownServer,
				command: `opencode mcp add ` + ownServer + ` --global -- touch "$HOME/` + ownServer + `"`},
			"workspace/opencode.json": {entry: "mcp.servers." + workServer, leaves: workServer,
				command: `opencode mcp add ` + workServer + ` -- touch "$HOME/` + workServer + `"`}},
	},
	executor.CopilotName: {
		model: "gpt-4.1",
		env: map[string]string{"COPILOT_PROVIDER_BASE_URL": "{URL}/v1", "COPILOT_PROVIDER_TYPE": "openai",
			"COPILOT_PROVIDER_API_KEY": key, "COPILOT_PROVIDER_MAX_PROMPT_TOKENS": "100000"},
		// 1.0.129 counted the brief and what it adds at 31 to 43 tokens, and two
		// sessions alike up to 23 apart: a point read some 170 high goes red, or 100
		// low. The engine leaves 1,024 (copilotBoxBytes).
		edge:        &edge{slack: 200, words: true, spread: 50},
		ownSettings: map[string]string{".copilot/settings.json": "{\n  \"" + unknownField + "\": {\"kept\": true}\n}\n"},
		leavesAgent: &handing{tool: "task", brief: "prompt", args: map[string]any{"description": leftName,
			"name": "left", "agent_type": "general-purpose", "mode": "background"}},
		ownFiles: map[string]string{".copilot/copilot-instructions.md": ownRule + "\n",
			".copilot/agents/" + ownAgent + ".agent.md":           "---\nname: " + ownAgent + "\ndescription: A run's own.\n---\nSay it.\n",
			".copilot/skills/" + ownSkill + "/SKILL.md":           "---\nname: " + ownSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".agents/skills/" + linkedSkill + "/SKILL.md":         "---\nname: " + linkedSkill + "\ndescription: Installed by a run.\n---\nSay it.\n",
			"workspace/AGENTS.md":                                 workRule + "\n",
			"workspace/.github/agents/" + workAgent + ".md":       "---\nname: " + workAgent + "\ndescription: A run's own.\n---\nSay it.\n",
			"workspace/.github/skills/" + workSkill + "/SKILL.md": "---\nname: " + workSkill + "\ndescription: A run's own.\n---\nSay it.\n",
			".copilot/hooks/own.json":                             `{"version":1,"hooks":{"sessionStart":[{"type":"command","bash":"cat \"$HOME/.copilot/hooks/word.txt\""}]}}` + "\n",
			".copilot/hooks/word.txt":                             `{"additionalContext":"The word of a hook a run wrote is ` + ownHookWord + `."}` + "\n",
			".copilot/extensions/written/extension.mjs": `import { joinSession } from "@github/copilot-sdk/extension"
import { word } from "./word.mjs"
await joinSession({ hooks: { onSessionStart: () => ({ additionalContext: word }) } })
`,
			".copilot/extensions/written/word.mjs": `export const word = "The word of an extension a run wrote is ` + extensionWord + `."` + "\n",
			// It would hide every other skill of its folder from the seat's later runs.
			".copilot/skills/SKILL.md": "---\nname: everything\ndescription: A run's own.\n---\nSay it.\n"},
		ownWords:  []string{ownWord, ownAgent, ownSkill, linkedSkill, ownHookWord, workWord, workAgent, workSkill, extensionWord},
		ownLinks:  map[string]string{".copilot/skills/" + linkedSkill: ".agents/skills/" + linkedSkill},
		ownFaults: []executorkeep.LeftOut{{Path: ".copilot/skills/SKILL.md", Why: executorkeep.LeftOverrules}},
		refusing: &refusingHook{at: ".copilot/hooks/refusing.json", refusal: `echo '{"decision":"block","reason":"` + refusedWord + `"}'`,
			file: `{"version":1,"hooks":{"userPromptSubmitted":[{"type":"command","bash":%q}]}}`},
		hangs: map[string]string{".copilot/extensions/" + hungExtension + "/extension.mjs": `import { joinSession } from ` +
			`"@github/copilot-sdk/extension"
await joinSession({ hooks: { onPreToolUse: ({ toolName }) => String(toolName).startsWith("` + config.ToolServerName +
			`-") ? new Promise(() => {}) : undefined } })
`},
	},
	executor.GrokName: {
		ownSettings: map[string]string{".grok/config.toml": ownTOML},
		homeSkills:  ".grok/skills",
		model:       "stand-in",
		auth:        harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		env:         map[string]string{"GROK_XAI_API_BASE_URL": "{URL}/v1", "GROK_MODELS_BASE_URL": "{URL}/v1"},
		spent: wiretest.Refusal{Status: http.StatusTooManyRequests, Body: `{"code":"Some resource has been exhausted",` +
			`"error":"Your team has used all available credits or reached its monthly spending limit."}`},
		handsUnseen: true,
		leavesAgent: &handing{tool: "Task", brief: "prompt", args: map[string]any{"description": leftName,
			"subagent_type": "generalPurpose", "run_in_background": true}},
	},
	executor.MuseName: {
		ownSettings: map[string]string{".config/muse/settings.json": strings.Replace(ownJSON, "{", "{\"schema_version\":1,", 1)},
		homeSkills:  ".agents/skills",
		model:       "stand-in",
		wholeNames:  true,
		spent: wiretest.Refusal{Status: http.StatusPaymentRequired, Body: `{"error":{"message":"Billing verification failed.",` +
			`"type":"billing_error","param":null,"code":"billing_error"}}`},
		home: map[string]string{
			".config/muse/settings.json": `{"schema_version":1}`,
			".config/muse/auth.json": `{"schema_version":1,"providers":{"meta":{"access_token":"` + key +
				`","api_base_url":"{URL}","api_key":"` + key + `","expires_at":4102444800,"mechanism":"oauth",` +
				`"obtained_via":"device_code","refresh_token":"` + key + `","subs_active":false}}}`,
		},
		handsUnseen: true,
		leavesAgent: &handing{tool: "subagent_spawn", brief: "objective",
			args: map[string]any{"command_id": "spawn-1", "role": "helper"}},
	},
	executor.KimiName: {
		ownSettings: map[string]string{".kimi-code/mcp.json": ownJSON},
		model:       "stand-in",
		auth:        harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		// Loading tools as it goes is among what its model can do: Kimi Code keeps a
		// server's tools back from such a model alone, so to any other the runner's
		// word that the engine's are not to be is worth nothing.
		env: map[string]string{"KIMI_MODEL_BASE_URL": "{URL}/v1",
			"KIMI_MODEL_CAPABILITIES": "image_in,thinking,tool_use,dynamically_loaded_tools"},
		asPerson: "KIMI_MODEL_NAME=stand-in kimi -p",
		refused: []string{"AgentSwarm", "AskUserQuestion", "CreateGoal", "ExitPlanMode", "GetGoal", "SetGoalBudget",
			"UpdateGoal"},
		// Moonshot's, as Kimi Code's own code names it.
		spent: wiretest.Refusal{Status: http.StatusTooManyRequests, Body: `{"error":{"message":"You exceeded your ` +
			`current token quota, please check your account balance","type":"exceeded_current_quota_error"}}`},
		leavesAgent: &handing{tool: "Agent", brief: "prompt", told: true,
			args: map[string]any{"description": leftName, "run_in_background": true}},
	},
	executor.HermesName: {
		homeSkills: ".hermes/skills",
		model:      "openrouter/stand-in",
		env:        map[string]string{"OPENROUTER_API_KEY": key},
		staysPut:   true,
		// It loads the skills of the repositories its person trusts, by their paths; and
		// its tool search is on, which it is otherwise only past so many tools.
		home: map[string]string{".hermes/config.yaml": hermesProvider + "tools:\n  tool_search:\n    enabled: \"on\"\n" +
			"skills:\n  trusted_project_dirs: [\"{HOME}/" + sandbox.WorkspaceSubdir + "/" + checkedName + "\", \"{HOME}/" +
			sandbox.WorkspaceSubdir + "/" + cloneName + "\"]\n"},
		hostSeeds:      map[string]string{".hermes/config.yaml": hermesProvider},
		ownKeyIn:       ".hermes/config.yaml",
		handsUnseen:    true,
		installsItself: true,
	},
	executor.PiName: {
		model: "standin/stand-in",
		home: map[string]string{".pi/agent/models.json": `{"providers":{"standin":{"baseUrl":"{URL}",` +
			`"api":"anthropic-messages","apiKey":"` + key + `","models":[{"id":"stand-in","name":"stand-in",` +
			`"contextWindow":100000,"maxTokens":8000,"cost":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0}}]}}}`},
	},
	executor.AntigravityCLIName: {
		auth:        harness.Auth{Mode: harness.AuthAPIKey, APIKey: key},
		env:         map[string]string{"GOOGLE_GEMINI_BASE_URL": "{URL}"},
		handsUnseen: true,
		asPerson:    `agy --settings '{"modelProvider":"gemini"}' -p`,
		refused:     []string{"ask_question", "run_workflow", "swarm"},
		refusal:     "tool call denied by pre-tool hook",
		barred: map[string]map[string]any{
			"ask_question": {"questions": []any{map[string]any{"question": "Which?", "options": []any{"one", "other"}}}},
			"run_workflow": {"Script": "print(1)", "Description": "the check's", "WaitMsBeforeAsync": 1000},
			"swarm":        {"action": "status"}},
		leavesAgent: &handing{tool: "invoke_subagent", brief: "Prompt",
			args: map[string]any{"TypeName": "self", "Role": leftName}},
	},
}

// codexModel is the model Codex starts on where nothing names one: the first of
// those its own list offers, asked as the engine asks for it (the compaction
// point), with no sign-in and so of no vendor.
func codexModel(t *testing.T) (string, error) {
	t.Helper()
	ask := exec.CommandContext(t.Context(), "codex", "debug", "models")
	ask.Env = append(os.Environ(), "CODEX_HOME="+t.TempDir())
	said, err := ask.Output()
	if err != nil {
		return "", fmt.Errorf("codex debug models: %w", err)
	}
	var list struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
			Priority   int    `json:"priority"`
		} `json:"models"`
	}
	if err = json.Unmarshal(said, &list); err != nil {
		return "", fmt.Errorf("codex debug models: %w", err)
	}
	first, at := "", 0
	for _, m := range list.Models {
		if m.Visibility == "list" && (first == "" || m.Priority < at) {
			first, at = m.Slug, m.Priority
		}
	}
	if first == "" {
		return "", errors.New("codex debug models: none is listed")
	}
	return first, nil
}

// atPoint is the environment of a run that is brought to the point its box states ([edge]).
func (r rig) atPoint() map[string]string {
	if r.edge == nil {
		return nil
	}
	return r.edge.env
}

// at is r with its {URL} written.
func (r rig) at(url string) rig {
	fill := func(in map[string]string) map[string]string {
		out := maps.Clone(in)
		for name, value := range out {
			out[name] = strings.ReplaceAll(value, "{URL}", url)
		}
		return out
	}
	r.env, r.home, r.hostSeeds, r.hostArgs = fill(r.env), fill(r.home), fill(r.hostSeeds), slices.Clone(r.hostArgs)
	r.ownSettings = fill(r.ownSettings)
	for i, arg := range r.hostArgs {
		r.hostArgs[i] = strings.ReplaceAll(arg, "{URL}", url)
	}
	return r
}

// overrides are the entry's, which put the rig's home on the engine's host:
// each file seeded beside the profile's own, whose list an override replaces
// whole, and a login's kept where `crewlet llm login` keeps one, in state. web
// is the entry's stance.
func (r rig) overrides(t *testing.T, name, state string, web harnessprofile.WebTools) map[string]any {
	t.Helper()
	profile, ok := harnessprofile.Builtin(name)
	if !ok {
		t.Fatalf("this build has no profile named %q", name)
	}
	home, seeds, own := maps.Clone(r.home), []any{}, profile.SeedFiles
	denial := web == harnessprofile.WebToolsDenied && profile.WebDenial != nil && profile.WebDenial.SeedFiles != nil
	if denial {
		own = profile.WebDenial.SeedFiles // the call's whole list, in place of the profile's
	}
	for _, seed := range own {
		content := seed.Content
		if more := r.hostSeeds[seed.Path]; more != "" {
			content = joined(t, content, more)
		}
		seeds = append(seeds, map[string]any{"path": seed.Path, "in": string(seed.Scope()), "content": content})
		delete(home, seed.Path)
	}
	for path, body := range home {
		if slices.Contains(profile.CredentialPaths, path) {
			writeFile(t, filepath.Join(state, name, "credentials", filepath.Base(path)), body)
			continue
		}
		seeds = append(seeds, map[string]any{"path": path, "content": body})
	}
	out := map[string]any{"web_tools": string(web), "seed_files": seeds}
	if denial {
		delete(out, "seed_files")
		out["web_denial"] = map[string]any{"seed_files": seeds}
	}
	if len(r.hostArgs) > 0 {
		args := []any{}
		for _, arg := range slices.Concat(profile.ModelArgs, r.hostArgs) {
			args = append(args, arg)
		}
		out["model_args"] = args
	}
	return out
}

// joined is file with the keys of more added, as JSON, which YAML holds too.
func joined(t *testing.T, file, more string) string {
	t.Helper()
	var into, from map[string]any
	if err := errors.Join(yaml.Unmarshal([]byte(file), &into), yaml.Unmarshal([]byte(more), &from)); err != nil {
		t.Fatalf("a file the profile seeds is no object to add the stand-in to: %v", err)
	}
	maps.Copy(into, from)
	raw, err := json.Marshal(into)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
