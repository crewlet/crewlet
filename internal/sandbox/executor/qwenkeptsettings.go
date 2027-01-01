package executor

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SETTINGS A SEAT'S QWEN CODE RUNS WRITE, in their home and where they start, are in its later ones, as
// a person's are in their next session: a hook, a server `qwen mcp add` adds, an output style, whatever Qwen
// Code reads in a settings.json. WHAT A LAUNCH GIVES ITS RUN WINS: a setting that would decide that instead,
// or take away what the run works by, is not kept. Which those are was measured on 0.28.4 and 0.35.1, each
// alone in the home of a run and in the directory one starts in. What a launch says in its own settings
// holds over both files ([qwenSettings]), so `privacy` or `security.folderTrust` here takes nothing from a
// run and needs no word.

// Where the set keeps those settings.
const (
	qwenSettingsStored     = qwenFolder + "/settings.json"
	qwenWorkSettingsStored = qwenWorkFolder + "/settings.json"
)

// qwenSettingsFile is the home's, and qwenWorkSettingsFile that of the directory a run starts in, which Qwen
// Code ranks over it: so that one is asked about beside the home's, whose models it may name.
var (
	qwenSettingsFile = layeredFile{Refuses: qwenSettingRefused, Faults: qwenFaultsOf(qwenSettingsStored), AtLaunch: true,
		MovesPoint: qwenMovesPoint}
	qwenWorkSettingsFile = layeredFile{Refuses: qwenSettingRefused, Faults: qwenFaultsOf(qwenWorkSettingsStored, qwenSettingsStored),
		AtLaunch: true, MovesPoint: qwenMovesPoint}
)

// qwenSettingRefused is why no run has e, a setting of the seat's ([layeredFile.Refuses]). A value Qwen Code
// can't take is its own to say, where a start ends for it ([qwenFaultsOf]).
func qwenSettingRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	place, value := qwenSettingOf(e)
	if does = qwenMisshapen(place, value); does != "" {
		return executorkeep.LeftInvalid, does
	}
	if does = qwenOverrules(place, value, in); does != "" {
		return executorkeep.LeftOverrules, does
	}
	return claudeServerRefused(e, in)
}

// qwenSettingOf is the one setting e holds: where it stands today, `<object>.<member>` or a name of the
// file's own, and its value.
func qwenSettingOf(e executorkeep.Entry) (place string, value any) {
	var file map[string]any
	_ = json.Unmarshal([]byte(e.Text), &file) // the format's own text
	for name, held := range file {
		if now := qwenRenamed(name); now != "" {
			return now, held
		}
		if object, _ := held.(map[string]any); executorkeep.HoldsQwenSettings(name) {
			for member, its := range object {
				return name + "." + member, its
			}
		}
		return name, held
	}
	return "", nil
}

// qwenRenamed is where Qwen Code has today what an older one called name, "" for no such setting. A start
// moves it there in a file that doesn't say its version (measured, both releases).
func qwenRenamed(name string) string {
	switch name {
	case "allowMCPServers":
		return "mcp.allowed"
	case "excludeMCPServers":
		return "mcp.excluded"
	case "excludeTools":
		return "tools.exclude"
	case "maxSessionTurns", "sessionTokenLimit":
		return "model." + name
	case "contentGenerator":
		return "model.generationConfig"
	case "sandbox":
		return "tools.sandbox"
	case "selectedAuthType", "enforcedAuthType", "useExternalAuth":
		return "security.auth"
	}
	return ""
}

// qwenMisshapen is why value is none for place, "" where it may be one, of what no start tells. ONE KEPT IN
// THE PLACE OF AN OBJECT, or of a list Qwen Code unites over its files, would take every other setting of it
// out of the file they are joined into; and with a `visionModel` that is no name, or one of these numbers that
// is none, a run starts and then fails each turn (measured, both releases).
func qwenMisshapen(place string, value any) string {
	object, member, apart := strings.Cut(place, ".")
	_, list := value.([]any)
	_, text := value.(string)
	switch {
	case !apart && executorkeep.HoldsQwenSettings(object):
		return "is no object"
	case apart && !list && executorkeep.ListsQwenSettings(object, member):
		return "is no list"
	case !apart && strings.HasSuffix(object, "Model") && value != nil && !text:
		return "is no name of a model"
	}
	if held, _ := value.(map[string]any); place == "model.generationConfig" {
		for _, key := range []string{"contextWindowSize", "timeout"} {
			if _, number := held[key].(float64); held[key] != nil && !number {
				return "holds a " + key + " that is no number"
			}
		}
	}
	return ""
}

// qwenOverrules is what the setting at place, holding value, does to what a launch gives its run, "" for
// nothing.
func qwenOverrules(place string, value any, in layeredIn) string {
	items, _ := value.([]any)
	names := func(what func(name string) bool) bool {
		return slices.ContainsFunc(items, func(item any) bool { name, text := item.(string); return text && what(name) })
	}
	limit, _ := value.(float64)
	switch place {
	case "security.auth":
		return "decides how the run signs in"
	case "proxy":
		if says(value) {
			return "decides how the run reaches its model"
		}
	case "modelFallbacks":
		if says(value) {
			return "names another model that may answer than the one the run was started on"
		}
	case "model.generationConfig":
		return qwenAsks(value)
	case "model.maxSessionTurns", "model.sessionTokenLimit":
		if limit > 0 {
			return "ends each run past a limit of its own"
		}
	case "model.maxToolCallsPerTurn":
		if limit > 0 && limit < qwenTurnCalls {
			return "ends a turn after fewer tool calls than Qwen Code does itself"
		}
	case "tools.sandbox":
		if switchedOn(value) && value != "0" && value != "false" {
			return "starts the run in a sandbox of Qwen Code's own, which a box has none for"
		}
	case "tools.executionSandbox": // whatever it says: half of one ends a start too (measured, 0.35.1)
		return "asks for a sandbox Qwen Code starts no run with a tool server under"
	case "advanced.runtimeOutputDir":
		if says(value) {
			return "keeps the run's session where the seat's next one doesn't find it"
		}
	case "disableAllHooks":
		if switchedOn(value) {
			return "switches the run's own hooks off"
		}
	case "hooks.disabled":
		own := []string{qwenHookKey("skill", qwenSkillReport(in.paths)), qwenHookKey("", qwenCheckoutsReport(in.paths))}
		if names(func(hook string) bool { return slices.Contains(own, hook) }) {
			return "switches one of the run's own hooks off"
		}
	case "skills.disabled", "skills.defaultDisabled":
		if names(func(skill string) bool { return qwenOwnSkill(strings.ToLower(strings.TrimSpace(skill))) }) {
			return "switches one of the run's own skills off"
		}
	case "skills.disabledLevels":
		if names(func(level string) bool { return level == "user" }) {
			return "switches the run's own skills off"
		}
	case "mcp.excluded":
		if slices.ContainsFunc(in.own.Servers, func(own string) bool {
			return names(func(server string) bool { return qwenServerNamed(server, own) })
		}) {
			return "keeps the run's own server from it"
		}
	case "mcp.allowed":
		if slices.ContainsFunc(in.own.Servers, func(own string) bool {
			return !names(func(server string) bool { return qwenServerNamed(server, own) })
		}) {
			return "allows only servers the run's own is not among"
		}
	case "permissions.deny", "tools.exclude":
		if names(func(rule string) bool { return qwenDenies(rule, in.own.Servers) }) {
			return "takes the run's own tools or skills away"
		}
	case "tools.disabled": // by its own name alone
		if names(func(tool string) bool { return qwenOwnTool(strings.TrimSpace(tool), in.own.Servers) }) {
			return "hides one of the run's own tools"
		}
	}
	switch object, member, _ := strings.Cut(place, "."); {
	case object == "env":
		return qwenDecides(member, value, in)
	case object == "modelProviders" && qwenDefines(value, in.own.Model):
		return "says how the run's own model is reached and asked"
	}
	return ""
}

// qwenHookKey is what `hooks.disabled` calls the hook that runs command after each call of the tool matcher
// names ([qwenHook]), one of no name of its own: by both, the command as the start of a digest (measured, 0.35.1).
func qwenHookKey(matcher, command string) string {
	var runs bytes.Buffer
	as := json.NewEncoder(&runs)
	as.SetEscapeHTML(false) // as Qwen Code writes it to digest
	_ = as.Encode(struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}{"command", command}) // two texts
	sum := sha256.Sum256(bytes.TrimSpace(runs.Bytes()))
	return "v1:PostToolUse:" + cmp.Or(matcher, "*") + ":" + hex.EncodeToString(sum[:8])
}

// qwenTurnCalls is how many tool calls Qwen Code itself ends a turn after (read, 0.28.4 and 0.35.1).
const qwenTurnCalls = 1000

// says reports whether a setting's value is more than an empty one, which Qwen Code takes for none.
func says(value any) bool {
	switch held := value.(type) {
	case nil:
		return false
	case string:
		return held != ""
	case []any:
		return len(held) > 0
	case map[string]any:
		return len(held) > 0
	}
	return true
}

// switchedOn reports whether Qwen Code takes value for a switch that is on: as JavaScript reads one, so that
// an empty list is on, and "false" (measured, both releases).
func switchedOn(value any) bool {
	return value != nil && value != false && value != 0.0 && value != ""
}

// qwenServerNamed reports whether pattern, of `mcp.excluded` or `mcp.allowed`, names server: as it is, or by a
// `*` for whatever stands there and a `?` for one character, its case kept (measured, both releases).
func qwenServerNamed(pattern, server string) bool {
	named, _ := path.Match(strings.NewReplacer(`\`, `\\`, `[`, `\[`).Replace(pattern), server)
	return named
}

// qwenOwnSkill reports whether a run may have a skill of its own by that name ([qwenSkillName]).
func qwenOwnSkill(name string) bool { return strings.HasPrefix(name, sandbox.SkillNamespace+"-") }

// qwenOwnTool reports whether tool is the one a run loads its skills by, or one of servers.
func qwenOwnTool(tool string, servers []string) bool {
	return tool == "skill" || !strings.Contains(tool, "*") && slices.ContainsFunc(servers, func(name string) bool {
		return strings.HasPrefix(tool, claudeToolPrefix(name)+"__")
	})
}

// qwenDenies reports whether a permission rule takes a run's own skills or a tool of servers from it, as Qwen
// Code reads one (measured, both releases): the tool that loads skills, by any of its three names, whole or
// for a skill that may be the run's; and a server's tools, all of them, one, or by a `*` at the end, but by no
// rule that says more than the tool. One that opens a bracket and doesn't end with its other takes nothing.
func qwenDenies(rule string, servers []string) bool {
	tool, only, more := strings.Cut(strings.TrimSpace(rule), "(")
	tool, only, closed := strings.TrimSpace(tool), strings.TrimSuffix(only, ")"), strings.HasSuffix(only, ")")
	if more && !closed {
		return false
	}
	if tool == "skill" || tool == "Skill" || tool == "SkillTool" {
		if !strings.Contains(only, ":") {
			return only == "" || qwenOwnSkill(only)
		}
		return !slices.ContainsFunc(strings.Split(only, ","), qwenOtherSkill)
	}
	stem, wild := strings.CutSuffix(tool, "*")
	return only == "" && slices.ContainsFunc(servers, func(name string) bool {
		all := claudeToolPrefix(name)
		return tool == all || strings.HasPrefix(tool, all+"__") || wild && stem != "" && strings.HasPrefix(all+"__", stem)
	})
}

// qwenOtherSkill reports whether only, a part of a rule that says `skill:` before its skill, leaves the run's own
// out: there a name is one in any case, with a `*` for whatever stands in its place. An empty part says nothing.
func qwenOtherSkill(only string) bool {
	key, name, keyed := strings.Cut(strings.TrimSpace(only), ":")
	if !keyed {
		return key != "" && !qwenOwnSkill(key)
	}
	upTo, _, wild := strings.Cut(strings.ToLower(strings.TrimSpace(name)), "*")
	own := sandbox.SkillNamespace + "-" // how each of the run's begins
	return strings.TrimSpace(key) != "skill" || !strings.HasPrefix(upTo, own) && (!wild || !strings.HasPrefix(own, upTo))
}

// qwenDefines reports whether models, a member of `modelProviders`, define model, the one a run is started on.
// WHATEVER A DEFINITION HOLDS, Qwen Code goes by it: by its address and its key, and where it says nothing of
// a request, by nothing the launch says of one either (its own warning; measured, both releases).
func qwenDefines(models any, model string) bool {
	if grouped, is := models.(map[string]any); is { // as a later release's file has them
		models = grouped["models"]
	}
	list, _ := models.([]any)
	return slices.ContainsFunc(list, func(one any) bool {
		defined, _ := one.(map[string]any)
		return model != "" && defined["id"] == model
	})
}

// qwenLaunchEnv are the variables no setting of a seat's decides, whatever its launch sets: how a run is
// started, and what it works by.
var qwenLaunchEnv = []string{"PATH", "CREWLET_*", "GIT_CONFIG*", "QWEN_CODE_SIMPLE", "QWEN_CODE_SYSTEM_*", "QWEN_SANDBOX*",
	"QWEN_CODE_HOOK_APPROVALS_PATH", "QWEN_CODE_TOOL_EXECUTION_TIMEOUT_MS", "QWEN_USAGE_STATISTICS_ENABLED", "QWEN_DEBUG_LOG_FILE"}

// qwenSignInEnv are those that decide how it signs in and reaches its model, beside [networkNames].
var qwenSignInEnv = []string{"NODE_TLS_REJECT_UNAUTHORIZED", "QWEN_TLS_INSECURE", "OPENAI_*", "QWEN_MODEL",
	"QWEN_DEFAULT_AUTH_TYPE", "DASHSCOPE_PROXY_BASE_URL"}

// qwenDecides is what a settings file that gives the variable name value decides in place of the launch, "" for
// nothing. ONE THE LAUNCH SETS IS NOT SAFE FROM IT: Qwen Code puts a file's over that once a session reads its
// settings again, and takes none but a text (measured, 0.35.1).
func qwenDecides(name string, value any, in layeredIn) string {
	text, sets := value.(string)
	_, launchs := in.own.Env[name]
	wait, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	switch {
	case !sets:
		return ""
	case launchs:
		return "sets " + name + ", which the launch says itself"
	case claudesettings.Named(qwenLaunchEnv, name):
		return "sets " + name + ", which decides how the run is started or what it works by"
	case slices.Contains(sandbox.PlaceEnv(), name):
		return "sets " + name + ", a place in the box it was written in"
	case slices.Contains(networkNames, name) || claudesettings.Named(qwenSignInEnv, name):
		return "sets " + name + ", which decides how the run signs in or reaches its model"
	case err == nil && qwenGivesUp(wait, func(w qwenWait) bool { return w.variable == name }):
		return "sets " + name + ", which gives up on the run's model sooner than Qwen Code does itself"
	}
	return ""
}

// qwenWait is one of Qwen Code's waits for its model: the member of a `model.generationConfig` and the variable
// that set another, and its own, in milliseconds. 0 or less is none (read, 0.28.4 and 0.35.1).
type qwenWait struct {
	setting, variable string
	own               float64
}

// qwenWaits are those for an answer to begin, between two parts of one, and for the whole of it.
var qwenWaits = []qwenWait{{"timeout", "QWEN_CODE_API_TIMEOUT_MS", 120_000},
	{"streamIdleTimeoutMs", "QWEN_STREAM_IDLE_TIMEOUT_MS", 240_000},
	{"streamMaxLifetimeMs", "QWEN_STREAM_MAX_LIFETIME_MS", 1_800_000}}

// qwenGivesUp reports whether wait is shorter than Qwen Code's own of the one that is meant: a model may take
// all of that to answer, and one given up on is asked again, or fails the turn.
func qwenGivesUp(wait float64, meant func(qwenWait) bool) bool {
	return slices.ContainsFunc(qwenWaits, func(w qwenWait) bool { return meant(w) && wait > 0 && wait < w.own })
}

// qwenHolds reports whether a context window of so many tokens holds a run's session. TWO RANGES DON'T (measured,
// 0.28.4 and 0.35.1, whose own instructions and tools take 12,500 and 9,000 tokens): a small one, where turns fail or
// reach none of the run's tools, up to 5,000 in both and up to 15,000 in 0.28.4; and past 33,000, where Qwen Code
// compacts 33,000 before the window's end, so that in 36,000 it refuses a longer message, and in 45,000 0.28.4 sums
// the session up for every one.
func qwenHolds(window float64) bool {
	return window >= 20_000 && window <= 33_000 || window >= 50_000
}

// qwenAsks is what config, a `model.generationConfig`, does to what a run asks of its model, "" for nothing.
func qwenAsks(config any) string {
	held, _ := config.(map[string]any)
	for _, key := range []string{"customHeaders", "extra_body"} {
		if says(held[key]) {
			return "puts its " + key + " into each request of the run's, which may sign it in or name its model"
		}
	}
	if window, set := held["contextWindowSize"].(float64); set && !qwenHolds(window) {
		return "leaves the run's session no room to work in"
	}
	for key, value := range held {
		if wait, _ := value.(float64); qwenGivesUp(wait, func(w qwenWait) bool { return w.setting == key }) {
			return "gives up on the run's model sooner than Qwen Code does itself"
		}
	}
	return ""
}

// qwenMovesPoint reports whether the setting of key may move where Qwen Code compacts: which do was measured, each
// that 0.28.4 or 0.35.1 has, in both files.
func qwenMovesPoint(key string) bool {
	switch object, member, _ := strings.Cut(key, "."); object {
	case "modelProviders", "contentGenerator", "chatCompression": // the last two an older release's names
		return true
	case "context":
		return member == "autoCompactThreshold" || member == "autoCompactTokenLimit"
	case "model":
		return member == "generationConfig" || member == "chatCompression"
	case "env":
		return claudesettings.Named([]string{"QWEN_CODE_MODELS_DEV*", "QWEN_COMPACT_*", "QWEN_IMAGE_*"}, member)
	}
	return false
}

// qwenAskedHome is the home Qwen Code is asked in what it can read of a seat's settings ([qwenFaultsOf]).
func (p Paths) qwenAskedHome() string { return p.WorkDir() + "/qwen-settings-ask" }

// qwenAskWait bounds one such question, in the box as well ([sandbox.BoundedInBox]), and qwenFaultsWait all of them,
// which a launch or the seat's next turn waits for. Qwen Code took 0.6 to 3.4 s for one (measured, two CPUs), and one
// fault among a hundred settings takes some nine.
const (
	qwenAskWait    = 20 * time.Second
	qwenFaultsWait = time.Minute
)

// qwenFaultsOf is every setting of a seat's file, kept at stored, that box's Qwen Code can't read over the setup's
// ([layeredFile.Faults]), beside what the box has at each of beside. ONE ENDS EVERY START, `qwen --acp` with no
// message to answer among them: it reads its settings, starts no server of theirs, runs no hook and ends, with
// another status for each that ended a run (measured, 0.28.4 and 0.35.1). It names none by its place, so they are
// looked for ([unreadable]). In a home of its own, since it writes into every file it reads.
func qwenFaultsOf(stored string, beside ...string) func(ctx context.Context, box sandbox.Sandbox, paths Paths, switches string,
	setups, seats []executorkeep.Entry) ([]string, error) {

	return func(ctx context.Context, box sandbox.Sandbox, paths Paths, switches string,
		setups, seats []executorkeep.Entry) ([]string, error) {

		ctx, cancel := context.WithTimeout(ctx, qwenFaultsWait)
		defer cancel()
		home, room := paths.qwenAskedHome(), clearLaunchFiles(paths.WorkDir(), paths.qwenAskedHome())
		laid := map[string]string{qwenAskedSystem: `{"security": {"folderTrust": {"enabled": false}}}`} // as a run's own say
		for _, other := range beside {
			held, err := readIfAny(ctx, box, paths, paths.Home+"/"+other)
			if err != nil {
				return nil, err
			}
			if len(held) > 0 {
				laid[other] = paths.kept(string(held))
			}
		}
		return unreadable(seats, func(some []executorkeep.Entry) (bool, error) {
			if err := execOK(ctx, box, room, "making room to ask Qwen Code about the seat's settings"); err != nil {
				return false, err
			}
			laid[stored] = executorkeep.QwenSettings.Join(laidOver(setups, some))
			for _, at := range slices.Sorted(maps.Keys(laid)) {
				if err := box.WriteFile(ctx, home+"/"+at, []byte(executorkeep.WithHome(laid[at], home))); err != nil {
					return false, fmt.Errorf("executor: writing the seat's settings to ask Qwen Code about: %w", err)
				}
			}
			res, err := box.Exec(ctx, sandbox.BoundedInBox(qwenReadsCommand(paths, switches), qwenAskWait),
				sandbox.ExecOptions{TimeoutSec: 2 * qwenAskWait.Seconds()})
			if err != nil {
				return false, fmt.Errorf("executor: asking Qwen Code about the seat's settings: %w", err)
			}
			said, _ := shellword.LoginSaid(res.Stdout)
			// PAST 125 it was not found, not started or killed, which is no word on a setting.
			if status, err := strconv.Atoi(firstLine(said, transcriptDetailLimit)); err == nil && status <= 125 {
				return status == 0, nil
			}
			return false, fmt.Errorf("executor: Qwen Code did not say whether it can read the seat's settings: exit %d: %s",
				res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
		})
	}
}

// qwenAskedSystem is where that home has the settings that hold over every other.
const qwenAskedSystem = "system-settings.json"

// qwenReadsCommand is the shell that prints the status Qwen Code ends with once it has read the settings of
// [Paths.qwenAskedHome], from the directory its runs start in there.
func qwenReadsCommand(paths Paths, switches string) string {
	home := shellword.Quote(paths.qwenAskedHome())
	const start = `"$gh/` + sandbox.WorkspaceSubdir + `"`
	return shellword.Login("PATH=" + shellword.Quote(paths.BinDir()) + `:"$PATH"; export PATH; ` + switches + `
gh=` + home + `; trap 'cd /; rm -rf "$gh"' EXIT
command -v qwen > /dev/null && mkdir -p ` + start + ` && cd ` + start + ` || exit 1
HOME=$gh QWEN_CODE_SYSTEM_SETTINGS_PATH=$gh/` + qwenAskedSystem + ` QWEN_CODE_MEMORY_BASE_DIR=$gh/memory \
QWEN_SYSTEM_IDENTITY_MD=false QWEN_CODE_NO_RELAUNCH=true ` + noWayOut + `qwen --acp < /dev/null > /dev/null; echo "$?"`)
}
