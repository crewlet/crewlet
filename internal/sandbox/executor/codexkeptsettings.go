package executor

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// THE SETTINGS A SEAT'S CODEX RUNS LEAVE IN THEIR HOME are in its later ones, as a person's are in
// their next session: a server `codex mcp add` adds, a feature, a hook, whatever Codex reads in its
// config.toml. WHAT A LAUNCH GIVES ITS RUN WINS: a setting that would decide that instead, or take away
// what the run works by, is not kept. Which those are was measured on 0.180.0, each setting alone in the
// home of a run started as [codexScript] starts one. A launch says most of what it decides on Codex's
// command line, above every file ([codexPosture]), so `model`, `approval_policy` or `sandbox_mode` here
// takes nothing from a run and needs no word.

// codexConfigStored is where the set keeps those settings.
const codexConfigStored = codexFolder + "/config.toml"

// codexKeptConfig is that file. ONE SETTING CODEX CAN'T READ ENDS EVERY START, where one that Claude Code
// can't costs its file alone, so a launch asks about them too.
var codexKeptConfig = layeredFile{Refuses: codexSettingRefused, Faults: codexConfigFaultsOf(codexReadsCommand), AtLaunch: true,
	MovesPoint: codexMovesPoint}

// codexSettingRefused is why no run has e, a setting of the seat's, in the home or where the run starts
// ([layeredFile.Refuses]). A value of a shape Codex doesn't read is Codex's to say ([codexConfigFaultsOf]).
func codexSettingRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	var file map[string]any
	if err := tomltext.Decode(e.Text, &file); err != nil {
		return executorkeep.LeftInvalid, "is no TOML" + tomltext.Fault(err)
	}
	for name, value := range file { // one, as the format parts a file
		if name == "marketplaces" || name == "plugins" {
			return executorkeep.LeftNeverCarried, "is a plugin's, whose files no other box has"
		}
		does = codexOverrules(name, value, in)
		if table, _ := value.(map[string]any); does == "" && in.at == codexWorkConfigStored {
			does = codexWorkOverrules(name, table, in.own.Given)
		}
		if does != "" {
			return executorkeep.LeftOverrules, does
		}
	}
	return "", ""
}

// codexOverrules is what the setting name, holding value, does to what a launch gives its run, "" for
// nothing.
func codexOverrules(name string, value any, in layeredIn) string {
	table, _ := value.(map[string]any)
	switch name {
	case "model_provider", "openai_base_url", "chatgpt_base_url", "forced_login_method", "forced_chatgpt_workspace_id",
		"cli_auth_credentials_store":
		return "decides how the run signs in or reaches its model"
	case "model_providers":
		// OF THE ONES IT ADDS NONE IS THE RUN'S, which goes by Codex's own but where the box's setup names another.
		if _, openAI := table["openai"]; openAI || in.under("model_provider") {
			return "decides how the run reaches its model"
		}
	case "profile":
		return "decides by which of its settings the run is started"
	case "projects":
		return "says of which directories the run loads what is configured there"
	case "experimental_thread_store":
		if table["type"] != "local" {
			return "keeps the run's session where the seat's next one doesn't find it"
		}
	case "mcp_servers":
		return codexServerOverrules(table, in.own.Servers)
	case "features":
		return codexFeatureOverrules(table)
	case "hooks":
		state, _ := table["state"].(map[string]any)
		for hook := range state {
			if strings.HasPrefix(hook, codexFlagsHooks) {
				return "decides whether the run's own hook runs"
			}
		}
	case "skills":
		return codexSkillsOverrule(table)
	case codexShellPolicyKey:
		return codexPolicyOverrules(table, in.own.Env)
	}
	return ""
}

// codexFlagsHooks opens the key of every hook a launch declares ([codexNestedHookKey]).
const codexFlagsHooks = "/<session-flags>/config.toml:"

// codexServerOverrules is what servers, some of `mcp_servers`, do to a run that has own.
func codexServerOverrules(servers map[string]any, own []string) string {
	for name, held := range servers {
		for _, runs := range own {
			if codexServerAs(name, runs) {
				return "has a name by which Codex may take it for the run's own server " + runs
			}
		}
		if server, _ := held.(map[string]any); server["required"] == true {
			return "ends each run in a box that can't start the server " + name
		}
	}
	return ""
}

// codexServerAs reports whether a tool of a server called name can go by the name of one of runs, a server
// of the run's. CODEX JOINS THE TWO WITH NOTHING BETWEEN THEM, `mcp__crewlet` and `submit_work`, so
// `crewle` with a tool `tsubmit_work` spells the same, and `crewletsub` with `mit_work`: a launch refuses
// a run beside a server it can't rule that out for ([codexBridgeCheck]). A tool's name begins with a letter.
func codexServerAs(name, runs string) bool {
	its, own := codexNamespace(name), codexNamespace(runs)
	rest, longer := strings.CutPrefix(its, own)
	return strings.HasPrefix(own, its) || longer && rest[0] >= 'a' && rest[0] <= 'z'
}

// codexNamespace is what Codex names a server's tools by, less the `mcp__` before it, which it writes once.
func codexNamespace(server string) string { return strings.TrimPrefix(underscored(server), "mcp__") }

// codexFeatureOverrules is what features do to what a launch gives its run.
func codexFeatureOverrules(features map[string]any) string {
	for _, name := range codexHookFeatures {
		if features[name] == false {
			return "switches the run's own hook off"
		}
	}
	// A MODEL THAT CALLS ITS TOOLS FROM A PROGRAM IT WRITES is then told of no server's, the run's own neither
	// whatever [codexConfigTOML] asks for it.
	if features["code_mode_only_strict_3p_tools"] == true {
		return "keeps the run's own tools from what its model is told of"
	}
	return ""
}

// codexSkillsOverrule is what skills, some of that table, does to the skills a launch gives its run.
func codexSkillsOverrule(skills map[string]any) string {
	if skills["include_instructions"] == false {
		return "keeps the run's own skills from its model"
	}
	if _, set := skills["max_context_tokens"]; set {
		return "decides how many of the run's own skills its model is told of"
	}
	for _, item := range tomlTables(skills["config"]) {
		name, _ := item["name"].(string)
		at, _ := item["path"].(string)
		if codexReserved(strings.TrimSpace(name)) || slices.ContainsFunc(strings.Split(path.Clean(at), "/"), codexReserved) {
			return "decides whether the run has one of its own skills"
		}
	}
	return ""
}

// codexPolicyOverrules is what policy, one setting of the environment the model's commands start with, takes
// from those of a run whose launch gives it own. EACH IS JUDGED ALONE, as another may go before it does.
// Codex's own sign-in is none of theirs, and git's variables a launch hands them again but for one a policy
// names ([codexGitHanded]).
func codexPolicyOverrules(policy map[string]any, own map[string]bool) string {
	p := codexCommandPolicyOf(policy)
	gits := func(name string) bool {
		return strings.HasPrefix(name, "GIT_CONFIG") || slices.Contains(codexGitNames, name)
	}
	signs := func(name string) bool {
		return name == "CODEX_HOME" || slices.ContainsFunc(Codex{}.routing(), func(r routeVar) bool { return r.Name == name })
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		switch {
		case p.sets(name):
			return "gives the run's commands another " + name + " than the launch does"
		case signs(name), gits(name) && !p.hides(name), p.inherits(name):
		default:
			return "takes " + name + " from the run's commands"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.set)) {
		if gits(name) || slices.Contains(sandbox.PlaceEnv(), name) {
			return "gives the run's commands " + name + ", which is the box's to say"
		}
	}
	if policy["inherit"] == "none" || p.sets("PATH") || p.hides("PATH") {
		return "decides which programs the run's commands find"
	}
	return ""
}

// tomlTables is value, a list of tables, however its file wrote it; nil for what is none.
func tomlTables(value any) []map[string]any {
	tables, _ := value.([]map[string]any)
	items, _ := value.([]any)
	for _, item := range items {
		if table, ok := item.(map[string]any); ok {
			tables = append(tables, table)
		}
	}
	return tables
}

// codexAskedConfig is a file of settings Codex is asked about ([codexConfigFaultsOf]).
func (p Paths) codexAskedConfig() string { return p.WorkDir() + "/codex-asked-config.toml" }

// codexConfigWait bounds all of that asking, which a launch or the seat's next turn waits for. One question
// takes a tenth to four tenths of a second (measured, 0.180.0), and one setting at fault some ten of them.
const codexConfigWait = 30 * time.Second

// codexConfigFaultsOf is every setting of a seat's file that box's Codex can't read over the setup's
// ([layeredFile.Faults]), asked by command of [Paths.codexAskedConfig]. ONE ENDS EVERY START, and `codex
// features list` ends for it with status 1, as it does for each of 49 that ended a run, writing nothing and
// reaching nothing (measured, 0.180.0). It names none, or not by its place, so they are looked for
// ([unreadable]).
func codexConfigFaultsOf(command func(paths Paths, switches string) string) func(ctx context.Context, box sandbox.Sandbox,
	paths Paths, switches string, setups, seats []executorkeep.Entry) ([]string, error) {

	return func(ctx context.Context, box sandbox.Sandbox, paths Paths, switches string,
		setups, seats []executorkeep.Entry) ([]string, error) {

		ctx, cancel := context.WithTimeout(ctx, codexConfigWait)
		defer cancel()
		ask := command(paths, switches)
		return unreadable(seats, func(some []executorkeep.Entry) (bool, error) {
			file := paths.laid(executorkeep.CodexConfig.Join(laidOver(setups, some)))
			if err := box.WriteFile(ctx, paths.codexAskedConfig(), []byte(file)); err != nil {
				return false, fmt.Errorf("executor: writing the seat's settings to ask Codex about: %w", err)
			}
			res, err := box.Exec(ctx, ask, sandbox.ExecOptions{})
			if err != nil {
				return false, fmt.Errorf("executor: asking Codex about the seat's settings: %w", err)
			}
			switch said, _ := shellword.LoginSaid(res.Stdout); firstLine(said, transcriptDetailLimit) {
			case "0":
				return true, nil
			case "1":
				return false, nil
			}
			return false, fmt.Errorf("executor: Codex did not say whether it can read the seat's settings: exit %d: %s",
				res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
		})
	}
}

// codexReadsCommand is the shell that asks whether Codex reads [Paths.codexAskedConfig] as its home's
// ([codexReadsLaid]).
func codexReadsCommand(paths Paths, switches string) string {
	return codexReadsLaid(paths, switches, codexAside(paths, "")+`cd "$gt" || exit 1`+"\n", "")
}

// codexReadsLaid is the shell that prints the status Codex ends with once it has read [Paths.codexAskedConfig],
// "$gf", from where laid has put it with what it names beside it, in the directory "$gt" made for that;
// nothing where there is no Codex or no room to ask it. It has no way out, and flags for more arguments.
func codexReadsLaid(paths Paths, switches, laid, flags string) string {
	const nowhere = "http://127.0.0.1:9"
	return shellword.Login("PATH=" + shellword.Quote(paths.BinDir()) + `:"$PATH"; export PATH; ` + switches + `
gf=` + shellword.Quote(paths.codexAskedConfig()) + `; gt=; trap 'rm -rf "$gt" "$gf"' EXIT
command -v codex > /dev/null && gt=$(mktemp -d) || exit 1
` + laid + `CODEX_HOME="$gh" HTTPS_PROXY=` + nowhere + " https_proxy=" + nowhere + " HTTP_PROXY=" + nowhere + " http_proxy=" + nowhere +
		` NO_PROXY= no_proxy= codex features list` + flags + ` < /dev/null > /dev/null; echo "$?"`)
}
