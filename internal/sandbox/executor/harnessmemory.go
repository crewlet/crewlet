package executor

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A HARNESS'S OWN MEMORY is the seat's only memory, and travels with the seat
// (ADR-0211): each runner's row of [harnessMemory] says where its release keeps
// it, how the box turns it on, the format its files merge by, what in its
// directories is never carried, what its loader reads, and whether each fact
// was measured (a run or a fixture) or read (the vendor's binary, source or
// documentation) at the release the runner pins. A row is one of:
//   - memoryOn: on in the box, restored at launch and captured at the take's
//     final points (harnesscarry.go);
//   - memoryOff: a store the box keeps off, the row saying why;
//   - memoryNone: no store a box could carry, or none measured at the release.

// memoryState is how a runner's own memory stands in a box.
type memoryState string

const (
	memoryOn   memoryState = "on"
	memoryOff  memoryState = "off"
	memoryNone memoryState = "none"
)

// Valid reports whether s is one of the states.
func (s memoryState) Valid() bool {
	switch s {
	case memoryOn, memoryOff, memoryNone:
		return true
	}
	return false
}

// memoryLayer is where a launch pins one of a runner's memory switches.
type memoryLayer string

const (
	// layerEnv is the harness's environment.
	layerEnv memoryLayer = "env"
	// layerSettingsFile is a settings file the launch writes and names.
	layerSettingsFile memoryLayer = "settings_file"
	// layerCLIFlag is the harness's command line.
	layerCLIFlag memoryLayer = "cli_flag"
	// layerManaged is a managed settings source.
	layerManaged memoryLayer = "managed_settings"
	// layerDefaults is a defaults file the launch writes below every settings
	// file of the box's, whose explicit setting wins, as in a person's own
	// session (ADR-0211's amendment).
	layerDefaults memoryLayer = "defaults_file"
)

// Valid reports whether l is one of the layers.
func (l memoryLayer) Valid() bool {
	switch l {
	case layerEnv, layerSettingsFile, layerCLIFlag, layerManaged, layerDefaults:
		return true
	}
	return false
}

// memoryPin is one switch a launch sets for a runner's memory, at the layer
// it names. A SWITCH THAT KEEPS THE STORE WORKING IS PINNED AT THE LAYER THAT
// WINS, which no checkout's own settings outrank; a feature Crewlet turns on is
// a default below the box's own settings (layerDefaults), which a person or a
// repository may turn off as in their own session (ADR-0211's amendment).
type memoryPin struct {
	// Setting is the switch as the launch writes it: a dotted key of the
	// settings file or command line its layer names (`env.` for a settings
	// file's environment block), or a variable's name.
	Setting string
	Value   string
	Layer   memoryLayer
	// Above is what outranks Layer: why that is no checkout's, or, at
	// layerDefaults, whose explicit setting wins.
	Above string
}

// memoryBackground is whether a runner's harness makes model calls of its
// own for its memory, outside the run's turns.
type memoryBackground string

const (
	// backgroundNone is a harness that makes none.
	backgroundNone memoryBackground = "none"
	// backgroundOff is calls that exist and that the row's pins switch off.
	backgroundOff memoryBackground = "off"
	// backgroundCounted is calls that run and are charged, the row naming
	// the spend reader that counts them.
	backgroundCounted memoryBackground = "counted"
	// backgroundUncounted is calls that run and that no run's stream counts.
	// The row's MarkedBy names the spend reader that marks the run's figure cut
	// (types.SpendWhyMemoryUncounted) wherever the calls may have run, so the
	// run is charged a lower bound that says it is one; the feature stays on.
	// Where some of the harness's memory calls are counted, CountedBy names
	// their reader too.
	backgroundUncounted memoryBackground = "uncounted"
)

// Valid reports whether b is one of the answers.
func (b memoryBackground) Valid() bool {
	switch b {
	case backgroundNone, backgroundOff, backgroundCounted, backgroundUncounted:
		return true
	}
	return false
}

// memoryStore is one runner's row of [harnessMemory].
type memoryStore struct {
	State memoryState

	// Name is a memoryOn harness as its model knows itself: the seat's prompt
	// names it among the harnesses that keep the seat's memory
	// ([MemoryKeepers]).
	Name string

	// Root is the directory a memoryOn runner's files are kept relative to,
	// which every path of its set names ([executorkeep.ValidHarnessPath]).
	Root func(Paths) string

	// Scopes are the directories under Root that are carried, "" for Root
	// itself, each file of them of Kind.
	Scopes []memoryScope

	// Formats names the format of each file that has one, by its path under
	// Root; every other file is kept whole ([executorkeep.WholeFile]).
	Formats map[string]string

	// Never are globs over a path under the box's home that are never carried,
	// though a scope holds them ([memoryStore.neverCarried]): a lock, a
	// harness's own state, a place the harness loads code or configuration
	// from. A glob names a path and everything under it, each `*` within one
	// name and each `**` any run of names, none included: a leading `**/`
	// matches at any depth, and `.hermes/**/.*` a hidden name anywhere under
	// .hermes, never .hermes itself.
	Never []string

	// Others, where set, names the files a take lists that are not the
	// seat's though a scope holds them ([memoryOthers]).
	Others memoryOthers

	// SkillName is the name the harness gives a skill whose SKILL.md is
	// content in directory dir, set exactly where a scope is a shared skill
	// one: a seat's skill under a launched skill's name is not the seat's
	// ([memoryStore.shadowing]).
	SkillName func(content, dir string) string

	// Reserved, where set, reports whether a skill name of a shared skill
	// scope is one the harness lists the launch's own skills under from a
	// directory outside every scope: a seat's skill of such a name would hide
	// the launch's, and is never the seat's ([memoryStore.shadowing]).
	Reserved func(name string) bool

	// StartsIn, where set, is the directory the harness starts in, whose
	// realpath a keyed scope's key is named from; the box's workspace where
	// nil ([memoryKeys]).
	StartsIn func(Paths) string

	// Installs, where set, is what the run's script writes into a scope
	// after the restore, from its request: each file by stored path, with
	// its content, in a directory the script replaces whole. A restore
	// writes nothing in such a directory and a take takes nothing from it.
	Installs func(req sandbox.RunRequest) (map[string]string, error)

	// Pins are the switches the launch sets to turn the store on, or keep it
	// or its background calls off.
	Pins []memoryPin

	// Unswitched is why an on store has no switch to pin, and how that was
	// measured: an on row names its Pins or this, never both; no other row
	// says it, an off row being off by its pins.
	Unswitched string

	// Background is whether the harness's memory makes calls of its own;
	// CountedBy the spend reader that counts them where they run; MarkedBy, for
	// backgroundUncounted, the spend reader that marks the run's figure cut
	// where the uncounted calls may have run.
	Background memoryBackground
	CountedBy  string
	MarkedBy   string

	// Loader is what the harness reads of the store into a run, as bounded.
	Loader string

	// Told is where and how the harness keeps what the seat saves, in words
	// naming the harness, for a memoryOn harness that would not otherwise find
	// it: the seat's prompt carries it ([MemoryNotes]). Constant: nothing a
	// company configures or a person writes goes into it.
	Told string

	// WebMarks are what the run's stream holds where its harness called its
	// own web tool (the tools [sandbox.RunRequest.WebDenied] takes away),
	// which a take flags as words read from outside the company that no
	// fence names ([executorkeep.TurnProvenance.Web]).
	WebMarks []string

	// NoWebMarks is why an on row's stream holds no web mark, and how that
	// was measured or read: a harness offering no web tool of its own, or one
	// whose stream does not name its tool. An on row names its WebMarks or
	// this, never both, so a take that cannot see its run's web says so.
	NoWebMarks string

	// Why is what was measured or read, and where: the source of each fact.
	Why string
}

// memoryOthers names, of the files a take or a clear lists under the row's
// root (read), those a scope holds that are not the seat's though no launch
// left them: what the harness put there itself, which a take passes over and
// a clear keeps.
type memoryOthers func(ctx context.Context, box sandbox.Sandbox, paths Paths, read memoryRead) (
	seeded map[string]bool, err error)

// memoryScope is one carried directory of a runner's memory.
type memoryScope struct {
	Dir  string
	Kind executorkeep.FileKind

	// Key, on a keyed scope, is the directory under Dir its harness keeps
	// the box's memory in, named from the realpath of the box's workspace,
	// and false where the harness's rule is not measured for that path
	// ([executorkeep.LeftUnkeyed]). The set holds the directory as
	// [memoryKeyToken], so the seat's memory follows it into any box.
	Key func(realpath string) (string, bool)

	// Shared is a scope the harness, the box's setup and the run's script
	// put files in beside the seat. A launch's clear keeps in it only what
	// one of them is shown to own ([Runner.clearShared]) and removes the
	// rest, where it empties an unshared scope whole. Never keyed.
	Shared bool
}

// memoryKeyToken is what a stored set names a keyed scope's directory.
const memoryKeyToken = "crewlet-workspace"

// stored is where the set keeps s's files, under Root.
func (s memoryScope) stored() string {
	if s.Key != nil {
		return path.Join(s.Dir, memoryKeyToken)
	}
	return s.Dir
}

// inBox is where s's files lie in a box whose keyed scopes keys names, by
// Dir, and false for a keyed scope keys names no directory for.
func (s memoryScope) inBox(keys map[string]string) (string, bool) {
	if s.Key == nil {
		return s.Dir, true
	}
	k, ok := keys[s.Dir]
	return path.Join(s.Dir, k), ok && k != ""
}

// toStored is the stored path of rel, a path in the box: a keyed scope's
// key directory named by its token.
func (row memoryStore) toStored(rel string, keys map[string]string) string {
	for _, s := range row.Scopes {
		if box, ok := s.inBox(keys); ok && s.Key != nil && within(rel, box) {
			return s.stored() + strings.TrimPrefix(rel, box)
		}
	}
	return rel
}

// toBox is where the stored path rel lies in the box, and false for one in
// a keyed scope keys names no directory for.
func (row memoryStore) toBox(rel string, keys map[string]string) (string, bool) {
	for _, s := range row.Scopes {
		if s.Key != nil && within(rel, s.stored()) {
			box, ok := s.inBox(keys)
			return box + strings.TrimPrefix(rel, s.stored()), ok
		}
	}
	return rel, true
}

// within reports whether rel is dir or lies under it, "" holding everything.
func within(rel, dir string) bool { return dir == "" || rel == dir || strings.HasPrefix(rel, dir+"/") }

// claudeMemoryDir is where Claude Code keeps a box's memory:
// `<config>/projects/<project>/memory`, the project directory pinned as
// [claudeProjectDir] (CLAUDE_CODE_PROJECT_DIR_NAME) so every run of the box
// reads one directory, whatever its working directory.
func (p Paths) claudeMemoryDir() string {
	return p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/memory"
}

// claudeFlagAbove is why nothing but managed settings flips a switch the run's
// `--settings` pins, Claude Code's flagSettings (2.1.330, read): its settings
// merge user, project, local, flag and policy, the later winning, and its
// environment applies flagSettings' `env` after the process's and every file's
// but policy's (envAboveProjectSettings), so a checkout's .claude/settings.json
// and settings.local.json lose to it. Policy, above it, is server-managed (the
// login's organization), MDM or a managed-settings.json: never a checkout's.
const claudeFlagAbove = "the run's --settings (flagSettings), after the user's, a checkout's project and local " +
	"settings and their env; only policy settings (server-managed, MDM, managed-settings.json) are above"

// qwenSystemAbove is why nothing flips a switch the run's settings pin: they
// are Qwen Code's system tier (QWEN_CODE_SYSTEM_SETTINGS_PATH, [Paths.QwenSettings]).
const qwenSystemAbove = "the run's settings are the system tier, read after the home's and the workspace's and " +
	"overriding them key by key; no tier is above it (0.28.4, read)"

// qwenDefaultsAbove is what outranks a default of Qwen Code's defaults tier
// ([Paths.QwenSystemDefaults]): every other tier, the home's and the
// workspace's among them, which a person or a repository sets.
const qwenDefaultsAbove = "the home's and the workspace's settings and the run's system tier, read after the " +
	"defaults tier and overriding it key by key (measured on 0.28.4, testdata/qwen/0.28.4/dream/measured.json): a " +
	"person's or a repository's explicit setting wins, as in their own session"

// hermesManagedAbove is why nothing flips a switch a Hermes run's overlay pins.
const hermesManagedAbove = "the run's managed scope (HERMES_MANAGED_DIR, hermesOverlay), the top layer: Hermes " +
	"merges it over the home's config.yaml per leaf (measured on 0.23.3; read, hermes_cli/config.py:2072-2081 at " +
	"v0.23.3, which agent/agent_init.py and agent/curator.py read each pinned key from), the box's own managed scope goes under the " +
	"run's keys (hermesInstallOverlay), and a checkout names no configuration"

// claudeMemoryIndex is Claude Code's memory index, under its memory directory.
const claudeMemoryIndex = "MEMORY.md"

// harnessMemory is every registered runner's memory store, keyed by its name
// (TestEveryRegisteredRunnerDeclaresItsMemoryStore).
var harnessMemory = map[string]memoryStore{
	AntigravityCLIName: {State: memoryOn, Name: "Antigravity CLI", Root: Paths.AgyCustomizations,
		// Shared: a box's setup may leave rules and skills here, which agy
		// loads beside the seat's and a launch keeps by the setup's listing.
		Scopes: []memoryScope{{Dir: "rules", Kind: executorkeep.FileInstructions, Shared: true},
			{Dir: "skills", Kind: executorkeep.FileSkill, Shared: true}},
		SkillName: agySkillName,
		// What carrying these would do: put code or configuration into what
		// the next turn loads (its agents, plugins, hooks, servers and the
		// files that index them), a session's own record or its sign-in.
		Never: slices.Concat([]string{".gemini/config/agents", ".gemini/config/plugins",
			".gemini/antigravity-cli/plugins"}, atAnyDepth(agyRootDirs), []string{".gemini/antigravity-cli",
			".gemini/config/config.json", ".gemini/config/.migrated", ".gemini/config/projects", ".config/gcloud",
			"**/hooks.json", "**/mcp_config.json", "**/rules.json", "**/skills.json", "**/plugins.json", "**/agents.json"}),
		Unswitched: "1.5.30 loads ~/.gemini/config's always-on rules and its skills at every start, under " +
			"--agent too, and no setting or flag turns that off (measured, testdata/agy/1.5.30/memory)",
		NoWebMarks: "a run's agent is declared no web tool (agyBoxTools: its five builtins and the four agy " +
			"adds to every agent, measured on 1.5.30), and search_web is one every run is refused (agyDenied)",
		Background: backgroundNone,
		Loader: "always-on rules inlined up to agy's rules budget, 20,000 tokens (14 of 40 rules of 4 KB, " +
			"the rest named by path; one rule past it loads none of its body); skills listed by name and " +
			"description up to a context budget (55 of 150 with 1 KB descriptions), bodies read on demand",
		Told: "Antigravity CLI keeps across turns only a rule, `~/.gemini/config/rules/<name>.md` opening " +
			"with the frontmatter `trigger: always_on`, loaded into every turn (about 20,000 tokens of rules " +
			"in all; past that a rule is only named), and a skill, `~/.gemini/config/skills/<name>/SKILL.md` " +
			"with `name` and `description` frontmatter, listed by its description. Anything you write " +
			"elsewhere lasts only for this turn.",
		Why: "measured on 1.5.30 under the run's --agent (testdata/agy/1.5.30/memory): it offers no memory " +
			"tool and makes no model call of its own for rules or skills; a rule is one file and a skill one " +
			"directory, neither indexed, and a home holding only the two directories loads both. Of two skills " +
			"of one name it lists one, the directory first in name order, and names the other nowhere; a skill " +
			"is a directory directly under skills/, named by its frontmatter, else its directory. Not carried: " +
			"~/.gemini/skills, which it loads but never writes its own skills to; ~/.gemini/AGENTS.md, " +
			"GEMINI.md and the home's own, which the runner neither holds nor restores around a run; and the " +
			"home's agent-definition places"},
	ClaudeCodeName: {State: memoryOn, Name: "Claude Code", Root: Paths.claudeMemoryDir,
		Scopes:  []memoryScope{{Dir: "", Kind: executorkeep.FileMemory}},
		Formats: map[string]string{claudeMemoryIndex: executorkeep.ClaudeMemoryIndex.Name()},
		// CLAUDE_CODE_DISABLE_AUTO_MEMORY=0 is forced on, outranking every
		// setting, so autoMemoryEnabled is not set: the env outranks it (read
		// from 2.1.330). Below 2.1.310, handed no pinned copy, memory stays off.
		Pins: []memoryPin{
			{Setting: "env.CLAUDE_CODE_DISABLE_AUTO_MEMORY", Value: "0", Layer: layerSettingsFile, Above: claudeFlagAbove},
			{Setting: "env.CLAUDE_CODE_POST_TURN_MEMORY", Value: "", Layer: layerSettingsFile, Above: claudeFlagAbove},
			{Setting: "env.CLAUDE_CODE_POST_TURN_MEMORY_CONFIG", Value: "", Layer: layerSettingsFile,
				Above: claudeFlagAbove},
			{Setting: "env.CLAUDE_CODE_POST_TURN_MEMORY_SYNC", Value: "", Layer: layerSettingsFile,
				Above: claudeFlagAbove},
			{Setting: "autoDreamEnabled", Value: "false", Layer: layerSettingsFile, Above: claudeFlagAbove},
		},
		// The consolidation pass (autoDream) and the post-turn pass are model
		// calls on the server's default, whose spend no run's stream counts.
		// The memory selector is too, and is left as a person's session has it
		// (its Why).
		Background: backgroundOff,
		Loader:     "MEMORY.md, its first 200 lines or 25,000 characters; topic files on demand",
		WebMarks:   []string{`"name":"WebFetch"`, `"name":"WebSearch"`},
		Why: "read from the 2.1.330 linux-x64 binary (its passes need a login to run): the directory " +
			"(<config>/projects/<project>/memory under CLAUDE_CONFIG_DIR and CLAUDE_CODE_PROJECT_DIR_NAME), the " +
			"index's `- [Title](file.md)` lines, the loader's 200 lines and 25,000 characters, the env switch's " +
			"forced_on and the dream setting (both also read in 2.1.310 and 2.1.322), the post-turn pass " +
			"running only when CLAUDE_CODE_POST_TURN_MEMORY is set, no variable switching the dream pass, and " +
			"the settings' precedence (claudeFlagAbove); and measured against a stand-in, the selector " +
			"(selectRelevantMemories), which runs where Anthropic's flag tengu_moth_copse (off by default) " +
			"or CLAUDE_MEMORY_STORES is set, neither pinned, and whose request the result's usage, per-model " +
			"usage and cost leave out"},
	CodexName: {State: memoryOff,
		Pins: []memoryPin{{Setting: "features.memories", Value: "false", Layer: layerCLIFlag,
			Above: "a `-c` on the app-server's command line (codexPosture), the session-flags layer " +
				"(precedence 30), over the home's config.toml (user, 20) and a trusted repository's " +
				".codex/config.toml (project, 25), which may turn the feature on; only the legacy " +
				"managed_config.toml and its MDM form (40, 50) are above, the box image's and the device's, " +
				"never a checkout's (read, config/src/config_layer_source.rs:80-97 at rust-v0.171.0; the key, " +
				"features/src/lib.rs:1485)"}},
		// The pipeline's two phases are model calls of their own.
		Background: backgroundOff,
		Why: "not carried: derived from an uncarried database. memories/ is regenerated by a background pipeline " +
			"from a SQLite database of rollouts and a .git baseline, so the files alone would be overwritten " +
			"or orphaned (read, codex-rs memories/README.md at rust-v0.171.0); features.memories and the " +
			"pipeline's phases read from the 0.171.0 binary"},
	CopilotName: {State: memoryNone,
		Background: backgroundNone,
		Why: "none in the box; no memory tool offered in prompt mode (measured, " +
			"testdata/copilot/1.0.114/plans/measured.txt); Copilot Memory is server-side, written only " +
			"through the root agent's store_memory tool, and a programmatic session keeps it off unless " +
			"--enable-memory is passed, which the box never passes (read, " +
			"docs.github.com/en/copilot/concepts/agents/copilot-memory)"},
	GrokName: {State: memoryOn, Name: "Grok Build", Root: Paths.grokMemoryDir,
		Scopes: []memoryScope{{Dir: "global", Kind: executorkeep.FileMemory},
			{Dir: "workspaces", Kind: executorkeep.FileMemory, Key: grokWorkspaceKey}},
		// The box home: Grok runs there (grokScript), outside any repository.
		StartsIn: func(p Paths) string { return p.Home },
		// What Grok keeps beside each scope's topics/ and observations/_inbox/:
		// the index it rebuilds from topics/ at every start, its database of
		// capture jobs and sessions, its search index and the notes Dream archived.
		Never: []string{".grok/memory-v2/*/MEMORY.md", ".grok/memory-v2/workspaces/*/MEMORY.md",
			".grok/memory-v2/**/*.sqlite*", ".grok/memory-v2/*/archive", ".grok/memory-v2/workspaces/*/archive"},
		Pins: []memoryPin{
			{Setting: "GROK_MEMORY", Value: "1", Layer: layerEnv, Above: "only a requirements.toml's [memory_v2] or " +
				"[memory] enabled (an organization's signed one, /etc/grok's, the box image's, or an unsigned " +
				"~/.grok/requirements.toml for the one launch Grok deletes it at) and --no-memory, which no run " +
				"passes, are above the variable; every config layer and the remote managed setting are below it " +
				"(read, the 2.0.15 user guide's priority order; measured on 2.0.15, s0-grok5)"},
			// Capture waits for the turn's end, so without the flag a capture
			// slower than the exit is cancelled and saves nothing (measured).
			{Setting: "--memory-flush", Value: "", Layer: layerCLIFlag, Above: "the run's own command line " +
				"(grokScript); no setting turns the wait off (read, the 2.0.15 user guide)"},
		},
		// Capture, after every turn, is counted: each attempt's request is a
		// usage line of the daemon logs (measured). Dream, which archives the
		// notes it folds, was never seen to run, so its requests are not shown
		// counted, and a run whose Dream archived notes is marked cut.
		Background: backgroundUncounted,
		CountedBy:  "grokDaemonUsage: the run's daemon log lines, every capture attempt's among them",
		MarkedBy: "grokEvents.spendGap: a run whose Dream archived notes under memory-v2 (grokMemoryWritten), " +
			"Dream's requests never measured",
		Loader: "each scope's MEMORY.md, the index of its topics' titles and paths Grok rebuilds at the " +
			"session's start, up to 8 KiB a scope, once per session; a topic when the model reads it; no " +
			"observation",
		WebMarks: []string{`"toolName":"web_search"`},
		Why: "measured on 2.0.15 in a home outside any repository against a stand-in " +
			"(testdata/grok/2.0.15/memory/measured.txt): with GROK_MEMORY=1 memory-v2 under ~/.grok, scopes " +
			"global/ and workspaces/<key>/ (testdata/grok/2.0.15/key/measured.txt), each topics/*.md written " +
			"by the model's own file tools and observations/_inbox/*.md by capture, a record_observations " +
			"request after every turn, one whose model wrote nothing too, whose every attempt the daemon logs " +
			"as a usage line (4 requests, 4 lines), cancelled where the " +
			"run exits before it answers unless --memory-flush waits; MEMORY.md rebuilt from topics/ at the " +
			"start; no Dream in a session over 120 notes 40 days old, nor from /dream as a headless prompt or " +
			"[memory_v2] dream keys in config.toml, so whether the daemon logs count Dream is unmeasured and " +
			"a run whose Dream ran is marked cut; memory off in a home under /tmp or " +
			"TMPDIR; its web tool's name; read, Auto-Dream's switch a remote key alone (the binary) and the " +
			"index's 8 KiB (the user guide)"},
	HermesName: {State: memoryOn, Name: "Hermes Agent", Root: Paths.HermesHome,
		Scopes: []memoryScope{{Dir: "memories", Kind: executorkeep.FileMemory},
			{Dir: hermesSkillsDir, Kind: executorkeep.FileSkill, Shared: true}},
		Formats: map[string]string{"memories/MEMORY.md": executorkeep.HermesMemoryEntries.Name(),
			"memories/USER.md": executorkeep.HermesMemoryEntries.Name()},
		// Its own state beside the memory and skills is hidden (.bundled_manifest,
		// .hub/, .archive/, .curator_*, .usage.json, the .mem_ writes' temporary
		// files); the rest is what its skill scanner skips (agent/skill_utils.py:28
		// at v0.23.3), its locks and its drift backups (memory_tool_store.py:735).
		Never: []string{".hermes/**/.*", ".hermes/**/*.lock", ".hermes/**/*.bak.*", ".hermes/**/node_modules",
			".hermes/**/venv", ".hermes/**/site-packages", ".hermes/**/__pycache__"},
		Others: hermesOthers, SkillName: hermesSkillName, Installs: hermesInstalls,
		Pins: []memoryPin{
			{Setting: "memory.nudge_interval", Value: "0", Layer: layerManaged, Above: hermesManagedAbove},
			{Setting: "skills.creation_nudge_interval", Value: "0", Layer: layerManaged, Above: hermesManagedAbove},
			{Setting: "auxiliary.background_review.enabled", Value: "false", Layer: layerManaged,
				Above: hermesManagedAbove},
			{Setting: "curator.enabled", Value: "false", Layer: layerManaged, Above: hermesManagedAbove},
		},
		// The memory and skill reviews, each a fork of its own every tenth turn,
		// and the curator's idle pass over the skills.
		// The memory and skill reviews, each a fork of its own every tenth turn,
		// and the curator's idle pass over the skills.
		Background: backgroundOff,
		Loader: "MEMORY.md and USER.md whole, frozen into its own prompt at the session's start and shown " +
			"against 2,200 and 1,375 characters, the caps its writes are held to (an over-cap file loads " +
			"whole); its own skills as every skill in its home",
		WebMarks: []string{`"name": "web_search"`, `"name": "web_extract"`, `"name": "x_search"`,
			`"name": "browser_`},
		Why: "measured on 0.23.3: ~/.hermes/memories/MEMORY.md and USER.md, entries joined by \\n§\\n, the " +
			"memory tool's writes landing under the box's launch, the frozen snapshot's two caps, its " +
			"skill_manage writing skills/<name>/SKILL.md beside the bundled ones its start syncs " +
			"(.bundled_manifest), and its web tools' names (testdata/hermes/0.23.3/plans/measured.txt); read " +
			"at v0.23.3: the reader (tools/memory_tool_store.py:26,248,702-704), memory_enabled and " +
			"user_profile_enabled defaulting on (memory_tool.py:306-309), its memory and skill " +
			"reviews (agent/turn_context.py, agent_init.py:1177 and 1221, background_review.py), each off at " +
			"its interval 0 or at auxiliary.background_review.enabled false (measured), and its curator " +
			"(agent/curator.py:105-115)"},
	KimiName: {State: memoryNone,
		Background: backgroundNone,
		Why: "2.7.2 offers no memory tool (measured, testdata/kimi/2.7.2/plans) and its bundle holds no " +
			"MEMORY.md (read)"},
	MuseName: {State: memoryOn, Name: "Muse Code", Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: museMemoryDir + "/personal", Kind: executorkeep.FileMemory},
			{Dir: museMemoryDir + "/projects", Kind: executorkeep.FileMemory, Key: museProjectKey},
			{Dir: sandbox.WorkspaceSubdir + "/.agents/memory", Kind: executorkeep.FileMemory}},
		Formats: map[string]string{museMemoryDir + "/personal/MEMORY.md": executorkeep.MuseMemoryIndex.Name(),
			museMemoryDir + "/projects/" + memoryKeyToken + "/MEMORY.md": executorkeep.MuseMemoryIndex.Name(),
			sandbox.WorkspaceSubdir + "/.agents/memory/MEMORY.md":        executorkeep.MuseMemoryIndex.Name()},
		// Its write lock, .muse-memory.lock, beside each scope's notes.
		Never: []string{"**/*.lock"},
		Unswitched: "1.4.25 has none: settings.json's memory key holds only destinations{project} (read, the " +
			"binary), `\"memory\": false` there is refused, -c memory.enabled and --no-memory are unknown " +
			"flags, and its memory tools are offered under each (measured)",
		Background: backgroundNone,
		Loader: "each scope's MEMORY.md, cut at 512 lines or about 64 KB, and the names of at most 256 of its " +
			"other notes, in its prompt at the session's start; a note's body when the model reads it",
		WebMarks: []string{`"tool_name":"web_fetch"`, `"tool_name":"web_search"`},
		Why: "measured on 1.4.25: read_memory, add_memory and edit_memory over three scopes, personal " +
			"(~/.local/share/muse/memory/personal), personal_project (projects/<key>, keyed by the realpath " +
			"of its working directory: testdata/muse/1.4.25/key/measured.txt) and project (.agents/memory " +
			"under the working directory, <home>/workspace, which is no checkout: a run started in a " +
			"checkout writes that repository's, which stays with it, uncarried), each a hand-kept " +
			"MEMORY.md (a hand delete keeps its line) beside .md notes and a .muse-memory.lock; the " +
			"snapshot's bounds; no background call; and its web tools' names (testdata/muse/1.4.25/" +
			"tools.stream.jsonl's shape, req tools web_fetch and web_search)"},
	OpenCodeName: {State: memoryNone,
		Background: backgroundNone,
		Why:        "2.3.2 offers no memory tool (measured, testdata/opencode/2.3.2/plans/measured.txt)"},
	PiName: {State: memoryNone,
		Background: backgroundNone,
		Why:        "1.6.0 offers read, bash, edit and write only (measured, testdata/pi/1.6.0/plans)"},
	QwenCodeName: {State: memoryOn, Name: "Qwen Code", Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: qwenMemoryDir + "/memories", Kind: executorkeep.FileMemory},
			{Dir: qwenMemoryDir + "/projects", Kind: executorkeep.FileMemory, Key: qwenProjectKey},
			// Shared: a box's setup may leave project skills here too.
			{Dir: qwenSkillsDir, Kind: executorkeep.FileSkill, Shared: true}},
		Formats: map[string]string{qwenMemoryDir + "/memories/MEMORY.md": executorkeep.QwenMemoryIndex.Name(),
			qwenMemoryDir + "/projects/" + memoryKeyToken + "/memory/MEMORY.md": executorkeep.QwenMemoryIndex.Name()},
		SkillName: qwenListedName, Reserved: qwenReserved,
		// Its extractor's own state beside each project's notes, and the dream's
		// lock. THE CURSOR GOES AT EVERY LAUNCH AND NO TURN IS EXTRACTED TWICE FOR
		// IT (read off 0.28.4's packages/core/src/memory): it only tells a run with
		// no new user message to skip its extraction (extract.ts,
		// hasNewUserMessages), and every launch brings one; the extractor is handed
		// the session's newest entries either way (client.ts,
		// captureCacheSafeParams). Its mark of an index left to rebuild goes too: the
		// next note written rebuilds the index whole. meta.json also holds when the
		// dream last ran, which gates it on its 24 hours only beside the five
		// sessions since, which a box holds only where it was kept.
		Never: []string{qwenMemoryDir + "/projects/*/meta.json", qwenMemoryDir + "/projects/*/extract-cursor.json",
			qwenMemoryDir + "/**/consolidation.lock"},
		// Memory off where the box's key would end the session ([qwenMemoryFits]);
		// the dream and the skill review are Crewlet's defaults, below the home's
		// and the workspace's settings ([qwenDefaults]).
		Pins: []memoryPin{
			{Setting: "memory.enableManagedAutoMemory", Value: "true", Layer: layerSettingsFile, Above: qwenSystemAbove},
			{Setting: "memory.enableManagedAutoDream", Value: "true", Layer: layerDefaults, Above: qwenDefaultsAbove},
			{Setting: "memory.enableAutoSkill", Value: "true", Layer: layerDefaults, Above: qwenDefaultsAbove},
			{Setting: "memory.autoSkillConfirm", Value: "false", Layer: layerDefaults, Above: qwenDefaultsAbove},
		},
		// Extraction, recall, the dream and the skill review are model calls of
		// their own, each counted by its usage file with the turn's once the
		// helper waits its memory agents out (qwen_helper.mjs, memorySettle).
		Background: backgroundCounted,
		CountedBy: "the run's line of ~/.qwen/usage_record.jsonl (qwenUsageBefore, markTotal); a memory request the " +
			"run's end cuts off is marked interrupted (qwenEvents.unanswered)",
		Loader: "each root's MEMORY.md, its first 200 lines of 150 characters or 25,000 in all, in its prompt at the " +
			"session's start; a note's body as recall picks it; its skills listed by name and description",
		WebMarks: []string{`"toolName":"web_fetch"`, `"toolName":"web_search"`},
		Why: "measured on 0.28.4: managed memory under QWEN_CODE_MEMORY_BASE_DIR (s0-qwen18, the run's " +
			"~/.qwen-memory), a user root memories/ and each project's projects/<key>/memory/, keyed by " +
			"the realpath of its working directory under QWEN_CODE_MEMORY_PROJECT_SCOPE=workspace " +
			"(s0-qwen16: honored; testdata/qwen/0.28.4/key/measured.txt), a key past 255 bytes failing the " +
			"session whole with memory on (s0-qwen16); notes under user, feedback, project and reference " +
			"beside a MEMORY.md rebuilt from them only after an extractor write (testdata/qwen/0.28.4/memory); " +
			"extraction counted by the usage file and no other side call under the run's tier (s0-qwen19); " +
			"the dream and the skill review each starting as the turn ends, cut off by its close unless " +
			"waited for, then counted by the usage file, the review writing .qwen/skills/" +
			"auto-skill-<name>/SKILL.md under the working directory, unconfirmed, after 20 tool calls, the dream " +
			"after five sessions since its last (testdata/qwen/0.28.4/dream/measured.json); the defaults tier " +
			"under the home's and the workspace's (the same); read from its bundle: enableManagedAutoDream " +
			"defaulting on, enableAutoSkill off and autoSkillConfirm on (DEFAULT_QWEN_MEMORY_SETTINGS), the " +
			"skill name its frontmatter's (parseSkillContent), the loader's bounds; its web tools' names read " +
			"there (s0-qwen20) as its stream names a tool (_meta.toolName, testdata/qwen/0.28.4/stream-cap.jsonl)"},
}

// neverCarried reports whether rel, a path under the box's home, is one of
// row's Never or lies under one, or under the executor's own directory.
func (row memoryStore) neverCarried(rel string) bool {
	names := strings.Split(rel, "/")
	if names[0] == workDirName {
		return true
	}
	for _, never := range row.Never {
		if globPrefix(strings.Split(never, "/"), names) {
			return true
		}
	}
	return false
}

// MemoryNotes is the note the seat's prompt carries for its executor chain's
// runners, in chain order: each carrying runner's Told, once, however often
// the chain names it ([prompts.SeatMemory.Note]).
func MemoryNotes(runners []string) string {
	return memoryNotes(harnessMemory, runners)
}

// memoryNotes is [MemoryNotes] over rows.
func memoryNotes(rows map[string]memoryStore, runners []string) string {
	var notes []string
	seen := map[string]bool{}
	for _, r := range runners {
		row, ok := rows[r]
		if !ok || seen[r] || row.State != memoryOn || row.Told == "" {
			continue
		}
		seen[r] = true
		notes = append(notes, row.Told)
	}
	return strings.Join(notes, "\n")
}

// MemoryKeepers is how the seat's executor chain keeps its memory: the Name
// of each runner whose memory travels with the seat, in chain order and once
// each, and whether another runner of the chain keeps none
// ([prompts.SeatMemory]).
func MemoryKeepers(runners []string) (keepers []string, unkept bool) {
	return memoryKeepers(harnessMemory, runners)
}

// memoryKeepers is [MemoryKeepers] over rows.
func memoryKeepers(rows map[string]memoryStore, runners []string) (keepers []string, unkept bool) {
	seen := map[string]bool{}
	for _, r := range runners {
		row, ok := rows[r]
		switch {
		case !ok || row.State != memoryOn:
			unkept = true
		case !seen[r]:
			seen[r] = true
			keepers = append(keepers, row.Name)
		}
	}
	return keepers, unkept
}

// globPrefix reports whether glob, name by name, matches names or a run of
// them from the first: `**` any run of names, none included, every other
// name as [path.Match] has it.
func globPrefix(glob, names []string) bool {
	switch {
	case len(glob) == 0:
		return true
	case glob[0] == "**":
		for i := range len(names) + 1 {
			if globPrefix(glob[1:], names[i:]) {
				return true
			}
		}
		return false
	case len(names) == 0:
		return false
	}
	ok, _ := path.Match(glob[0], names[0])
	return ok && globPrefix(glob[1:], names[1:])
}

// memoryOf is runner's row, and whether its memory is on and carried.
func memoryOf(runner string) (memoryStore, bool) {
	row, ok := harnessMemory[runner]
	return row, ok && row.State == memoryOn
}

// CarriesMemory reports whether runner's own memory is on in its box and
// travels with the seat, so its launch is handed the seat's stored set.
func CarriesMemory(runner string) bool {
	_, on := memoryOf(runner)
	return on
}

// formatOf is the format a file of row is merged by, the whole file where
// the row names none.
func (row memoryStore) formatOf(rel string) string {
	if f, ok := row.Formats[rel]; ok {
		return f
	}
	return executorkeep.WholeFile.Name()
}

// inScope reports whether a stored file under Root lies in one of row's
// scopes, carried or not.
func (row memoryStore) inScope(rel string) bool {
	return slices.ContainsFunc(row.Scopes, func(s memoryScope) bool { return within(rel, s.stored()) })
}

// scopeOf is the scope a stored file under Root lies in, and false for one
// in none or one a capture never takes.
func (row memoryStore) scopeOf(paths Paths, rel string) (memoryScope, bool) {
	if row.neverCarried(strings.TrimPrefix(path.Join(row.Root(paths), rel), paths.Home+"/")) {
		return memoryScope{}, false
	}
	for _, s := range row.Scopes {
		if within(rel, s.stored()) {
			return s, true
		}
	}
	return memoryScope{}, false
}
