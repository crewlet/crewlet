package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SETTINGS A SEAT'S OPENCODE RUNS WRITE, in their home and where they start, are in its later ones, as a
// person's are in their next session: a server `opencode mcp add` adds, a plugin by its package's name, an
// agent, a command, a permission rule, whatever OpenCode reads in an opencode.json. WHAT A LAUNCH GIVES ITS RUN
// WINS. OpenCode ranks the run's own document over them all, so most of what a launch states needs no word here
// (measured, 2.3.2 and 2.7.0). What takes something from a run all the same has the launch refuse the box, which
// nobody mends in one: so nothing is kept that a launch would refuse, by that same judgement ([openCodeTakes]).
// What only the box's OpenCode can say of a setting, it is asked ([openCodeSettingFaults]).

// openCodeSettingsNames are the two names OpenCode reads a settings file by.
var openCodeSettingsNames = []string{"opencode.json", "opencode.jsonc"}

// openCodeSettingsStored is where the set keeps those settings, as OpenCode ranks the files, the lowest first.
var openCodeSettingsStored = []string{
	openCodeFolder + "/opencode.json", openCodeFolder + "/opencode.jsonc",
	"opencode.json", "opencode.jsonc",
	sandbox.WorkspaceSubdir + "/opencode.json", sandbox.WorkspaceSubdir + "/opencode.jsonc",
	openCodeHomeFolder + "/opencode.json", openCodeHomeFolder + "/opencode.jsonc",
	openCodeWorkFolder + "/opencode.json", openCodeWorkFolder + "/opencode.jsonc",
}

// openCodeSettingsFile is each of them.
var openCodeSettingsFile = layeredFile{Refuses: openCodeSettingRefused, Faults: openCodeSettingFaults, AtLaunch: true,
	MovesPoint: openCodeMovesPoint}

// openCodeOfSettings is what a row says of each of them: its.
func openCodeOfSettings[V any](its V) map[string]V {
	of := make(map[string]V, len(openCodeSettingsStored))
	for _, at := range openCodeSettingsStored {
		of[at] = its
	}
	return of
}

// openCodeSettingRefused is why no run has e, a setting of the seat's ([layeredFile.Refuses]). Any other value OpenCode
// can't take costs itself alone (measured, both releases).
func openCodeSettingRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	at, value := openCodeSettingOf(e)
	if does = cmpOr(openCodeMisshapen(at, value), openCodeUnnamed(e)); does != "" {
		return executorkeep.LeftInvalid, does
	}
	if does = cmpOr(openCodeOverrules(at, value, in), openCodeTakes(e, in)); does != "" {
		return executorkeep.LeftOverrules, does
	}
	return "", ""
}

// openCodeSettingOf is the one setting e holds: the names it stands under in its file, the outermost first, and its
// value, for an item of a list that list of it alone.
func openCodeSettingOf(e executorkeep.Entry) (at []string, value any) {
	_ = json.Unmarshal([]byte(e.Text), &value) // the format's own text
	for {
		object, _ := value.(map[string]any)
		place := strings.Join(at, ".")
		if len(object) != 1 || place != "" && place != "skills" && !executorkeep.HoldsOpenCodeSettings(place) {
			return at, value
		}
		for name, held := range object {
			at, value = append(at, name), held
		}
	}
}

// openCodeMisshapen is why value is none for what stands at at, "" where it may be one. ONE KEPT IN THE PLACE OF AN
// OBJECT, OR OF A LIST, would take every other setting of it out of the file they are joined into.
func openCodeMisshapen(at []string, value any) string {
	_, object := value.(map[string]any)
	_, list := value.([]any)
	_, word := value.(string)
	_, on := value.(bool)
	switch place := strings.Join(at, "."); place {
	case "skills":
		if !list && !object {
			return "is no list"
		}
	case "permission":
		if !word && !object {
			return "is neither a word nor an object"
		}
	case "formatter", "lsp", "warming", "websearch":
		if !on && !object {
			return "is neither a switch nor an object"
		}
	default:
		switch {
		case executorkeep.HoldsOpenCodeSettings(place) && !object:
			return "is no object"
		case executorkeep.ListsOpenCodeSettings(place) && !list:
			return "is no list"
		}
	}
	return ""
}

// openCodeUnnamed is what e does where it is a plugin's entry that names none, "" where it is another: a bare `-` ended every
// run, and a blank name held each for as long as npm tried to fetch a package of it (measured, both releases).
func openCodeUnnamed(e executorkeep.Entry) string {
	for _, raw := range openCodeToday("", e.Text).Info.Plugins {
		if name, out, err := openCodePluginNamed(raw); err == nil && (name == "" || !out && strings.TrimSpace(name) == "") {
			return "names no plugin"
		}
	}
	return ""
}

// openCodeOverrules is what the setting at at, holding value, does by its name to what a launch gives its run, ""
// for nothing.
func openCodeOverrules(at []string, value any, in layeredIn) string {
	if len(at) < 2 {
		return ""
	}
	held, _ := value.(map[string]any)
	switch name := at[len(at)-1]; at[0] {
	case "mcp":
		// Of two that read alike in the names of their tools a run is ended for the other's ([openCodeShadowCheck]).
		for _, own := range in.own.Servers {
			if strings.HasPrefix(openCodeToolPrefix(name)+"_", openCodeToolPrefix(own)+"_") {
				return "has the name of the run's own server " + own + ", or its tools have"
			}
		}
	case "provider", "providers":
		if at[0] == "provider" {
			name = openCodeProviderNow(name)
		}
		if provider, model := sandbox.ModelProvider(in.own.Model); provider != "" && name == provider && openCodeAsks(held, model) {
			return "says how the run's own model is reached and asked"
		}
	case "agent", "agents", "mode":
		steps, said := held["steps"].(float64)
		if !said && at[0] != "agents" {
			steps, _ = held["maxSteps"].(float64) // an older release's
		}
		if name == openCodeAgent && steps > 0 {
			return "ends each run past a limit of its own"
		}
	}
	return ""
}

// openCodeAsks reports whether provider, what a setting says of the one a run's model is of, may change how that model is
// reached, signed in to or asked. ALL BUT A NAME AND ITS OTHER MODELS MAY: an address, a header, a package and another id for
// the model went with each request in place of the launch's, and a wait of a millisecond or a smaller window ended the run
// (measured, both releases).
func openCodeAsks(provider map[string]any, model string) bool {
	for key, value := range provider {
		if models, is := value.(map[string]any); key == "models" && is {
			if _, its := models[model]; !its {
				continue
			}
		}
		if key != "name" {
			return true
		}
	}
	return false
}

// openCodeTakes is what e would take from a run, as a launch says it of a box ([openCodeTaken]), "" for nothing. WHAT ANOTHER
// SETTING OF ITS FILE ALLOWS AGAIN IT TAKES FROM NOBODY: all tools denied and Crewlet's allowed are two settings. That one
// counts where it is itself a setting a run has.
func openCodeTakes(e executorkeep.Entry, in layeredIn) string {
	takes := func(settings ...executorkeep.Entry) string {
		text := in.paths.laid(executorkeep.OpenCodeSettings.Join(settings))
		if taken := openCodeTakenBy(openCodeToday(in.at, text), in); len(taken) > 0 {
			return taken[0]
		}
		return ""
	}
	alone := takes(e)
	if alone == "" {
		return ""
	}
	file, _ := executorkeep.OpenCodeSettings.Split(in.paths.kept(in.files[in.at]))
	if !slices.ContainsFunc(file, func(other executorkeep.Entry) bool { return other.Key == e.Key }) {
		return alone // that file is not read yet, or another form of it stands there
	}
	return takes(slices.DeleteFunc(file, func(other executorkeep.Entry) bool { // in the file's order, which decides
		at, value := openCodeSettingOf(other)
		return other.Key != e.Key && (openCodeOverrules(at, value, in) != "" || takes(other) != "")
	})...)
}

// rules is every rule of d's a launch judges by.
func (d openCodePolicyDoc) rules() []openCodePolicyRule {
	return slices.Concat(d.Info.Permissions, d.Info.Policies, d.Info.Agents[openCodeAgent].Permissions)
}

// openCodeTakenBy is what doc, a file of the seat's by itself, would take from a run of the launch in tells of: all
// [openCodeTaken] finds, and a plugin of OpenCode's own its entries take out that no run goes without.
func openCodeTakenBy(doc openCodePolicyDoc, in layeredIn) []string {
	agent := doc.Info.Agents[openCodeAgent]
	if len(doc.Info.Plugins) == 0 && agent.Disabled == nil &&
		!slices.ContainsFunc(doc.rules(), func(r openCodePolicyRule) bool { return r.Effect == "deny" }) {
		return nil // as of most settings, before each tool and skill is judged
	}
	home := openCodeHome{docs: []openCodePolicyDoc{doc}, after: agent.Permissions}
	_, out := home.takenOut(openCodeAgents)
	home.agentless = out != ""
	given := openCodeGiven{model: in.own.Model, servers: map[string]sandbox.MCPServer{}, plugins: openCodeOwnPlugins(in.paths),
		skills: append(slices.Clone(in.own.Skills), openCodeAnySkill), top: openCodeRulesOver(home.docs)}
	for _, name := range in.own.Servers {
		given.servers[name] = sandbox.MCPServer{AlwaysLoaded: true, Tools: in.own.Tools[name]}
	}
	taken := append(openCodeTaken(home, given), home.readersOut()...)
	for _, raw := range doc.Info.Plugins {
		entry, _ := openCodeTextOf(raw)
		if pattern, is := strings.CutPrefix(entry, "-"); is && openCodeReachesBy(pattern) {
			taken = append(taken, fmt.Sprintf("%s's plugins entry %q takes out a plugin of OpenCode's own that a model is "+
				"reached by", doc.Path, entry))
		}
	}
	return taken
}

// openCodeReachesBy reports whether pattern takes out a plugin of OpenCode's own by which a run reaches its model: the one that
// reads the providers a document names, the one that lists everybody's, or one of a provider, which has how that is signed in to
// and where it is asked. Without the first two no run sent a request (measured, both releases); which of the last a model goes
// by, OpenCode doesn't say, so no run is without any (read, core/src/plugin/provider).
func openCodeReachesBy(pattern string) bool {
	return strings.HasPrefix(pattern, "opencode.provider.") || openCodeIDMatches(pattern, openCodeReaders+"provider") ||
		openCodeIDMatches(pattern, "opencode.models.dev")
}

// openCodeMovesPoint reports whether the setting of key may move where OpenCode compacts: its own of that, and a plugin.
func openCodeMovesPoint(key string) bool {
	list, _, item := strings.Cut(key, "/")
	return item && (list == "plugins" || list == "plugin") ||
		slices.Contains([]string{"compaction.auto", "compaction.buffer", "compaction.reserved"}, key)
}

// openCodeSettingsWait bounds all a launch asks about one settings file, which its run waits for. THREE MINUTES find a plugin
// that never finishes its setup among three: it holds each question it is in for [openCodeStartedWait], two of them at most.
const openCodeSettingsWait = 3 * time.Minute

// openCodeSettingFaults is every setting of a seat's file that would hold each start of OpenCode, or end it, or take from a run
// what its launch gives it, which only the box's OpenCode can say ([layeredFile.Faults]). NOTHING ELSE OF A FILE CAN (measured,
// 2.3.2 and 2.7.0), so it is asked of the plugins a file names and of where it has skills from, by nothing but them. An address
// that never answers may tomorrow, so a take asks of none. A launch fetches no package for it, since its run goes without one
// that holds or ends OpenCode ([openCodeQuestion.ask]); a take asks about those the box has.
func openCodeSettingFaults(ctx context.Context, box sandbox.Sandbox, ask layeredAsk) ([]string, error) {
	return openCodeSettingFaultsAt(ctx, box, ask, openCodeAskedTimes())
}

// openCodeSettingFaultsAt is [openCodeSettingFaults], each question at times.
func openCodeSettingFaultsAt(ctx context.Context, box sandbox.Sandbox, ask layeredAsk, times openCodeTimes) ([]string, error) {
	launch := ask.wrote == nil
	asked := slices.DeleteFunc(slices.Clone(ask.seats), func(e executorkeep.Entry) bool {
		return !openCodeStartsBy(ask.paths.laid(e.Text), launch)
	})
	if len(asked) == 0 {
		return nil, nil
	}
	var cancel context.CancelFunc
	if launch {
		ctx, cancel = context.WithTimeout(ctx, openCodeSettingsWait)
	} else {
		ctx, cancel = openCodeTakeShare(ctx)
	}
	defer cancel()
	return unreadable(asked, func(some []executorkeep.Entry) (bool, error) {
		alone, err := openCodeStartOf(ask.layeredIn, some)
		if err != nil {
			return false, fmt.Errorf("executor: writing the seat's settings to ask OpenCode about: %w", err)
		}
		home, left, err := openCodeWouldStop(ctx, box, ask.paths, openCodeQuestion{env: ask.env, times: times, before: alone})
		if left == "" && err != nil {
			return false, err
		}
		if at := slices.IndexFunc(home.denied, func(p openCodeMissing) bool { return p.stops }); left == "" && at >= 0 {
			left, err = executorkeep.LeftInvalid, errors.New(home.denied[at].plugin+": "+home.denied[at].why)
		}
		if left != "" {
			log.WarnContext(ctx, "opencode_settings_refused", "sandbox_id", box.ID(), "file", ask.at, "settings", len(some),
				"why", left, "error", err)
		}
		return left == "", nil
	})
}

// openCodeStartsBy reports whether setting, as its file in the box has it, is asked about, for a launch or for a take: OpenCode
// loads a plugin by it as it starts, or looks for skills. So it may by a name that a variable or a file completes, a removal's
// too. WHAT A VARIABLE COMPLETES only a launch can ask, in its run's environment, which a take does not have.
func openCodeStartsBy(setting string, launch bool) bool {
	if !launch && strings.Contains(setting, "{env:") {
		return false
	}
	doc := openCodeToday("", setting)
	return slices.ContainsFunc(doc.Info.Skills, func(from string) bool {
		scheme, _, _ := strings.Cut(strings.ToLower(from), ":") // OpenCode asks an address of either, and looks in all else
		return launch || scheme != "http" && scheme != "https"
	}) || slices.ContainsFunc(doc.Info.Plugins, func(raw json.RawMessage) bool {
		name, out, err := openCodePluginNamed(raw)
		return err == nil && (strings.Contains(name, "{env:") || strings.Contains(name, "{file:") || !out && openCodeByPath(name) ||
			!launch && len(openCodePackages([]openCodePolicyDoc{doc})) > 0)
	})
}

// openCodeFileOf matches what OpenCode puts a file's text for, where its path is from the directory of the settings file.
var openCodeFileOf = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{file:[^/~{]`) })

// openCodeStartOf is the shell that leaves OpenCode the plugins of settings, of in's file, and where they have skills from, and
// nothing of the box's folders ([openCodeQuestion.before]). A path from that file's directory is there by its whole one.
func openCodeStartOf(in layeredIn, settings []executorkeep.Entry) (string, error) {
	from := path.Join(in.paths.Home, path.Dir(in.at))
	text := in.paths.laid(executorkeep.OpenCodeSettings.Join(settings))
	doc := openCodeToday(in.at, openCodeFileOf().ReplaceAllStringFunc(text, func(file string) string {
		return strings.Replace(file, ":", ":"+from+"/", 1)
	}))
	whole := func(raw json.RawMessage) any {
		if name, is := openCodeTextOf(raw); is && (strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")) {
			return path.Join(from, name)
		}
		return raw
	}
	names := map[string]any{}
	var plugins []any
	for _, raw := range doc.Info.Plugins {
		with := claudesettings.Members(raw)
		if with == nil {
			plugins = append(plugins, whole(raw))
			continue
		}
		with["package"], _ = json.Marshal(whole(with["package"])) // a text, or read as JSON
		plugins = append(plugins, with)
	}
	if len(plugins) > 0 {
		names["plugins"] = plugins
	}
	if len(doc.Info.Skills) > 0 {
		names["skills"] = doc.Info.Skills
	}
	its, err := json.Marshal(names)
	if err != nil {
		return "", err
	}
	return "its=" + shellword.Quote(string(its)) + `
mkdir -p "$d/alone" && printf '%s\n' "$its" > "$d/alone/opencode.json" || exit 70
` + openCodeAloneThere, nil
}
