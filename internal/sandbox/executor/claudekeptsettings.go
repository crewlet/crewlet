package executor

import (
	"context"
	"encoding/json"
	"fmt"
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

// THE SETTINGS A SEAT'S RUNS LEAVE IN THEIR HOME are in its later ones, as a person's are in their
// next session: hooks, permission rules, variables, an output style, whatever Claude Code reads
// there. WHAT A LAUNCH GIVES ITS RUN WINS, as in a session of Claude Code's own cloud, where the
// launch's environment takes precedence over a settings file's: a setting that would decide that
// instead, or take away what the run works by, is not kept. Which keys those are
// internal/claudesettings says, of a checkout's settings too. The variables here are a home's: Claude
// Code sets those before anything of a run starts, and a checkout's after some of it (each measured
// on 2.1.358, a run started as [claudeScript] starts one).

// claudeSettingsStored is where the set keeps those settings.
const claudeSettingsStored = claudeFolder + "/settings.json"

// claudeHomeEnv are the variables no setting of a seat's decides, whatever its launch sets.
var claudeHomeEnv = []string{
	// Where a run finds its programs, and what the engine tells those and git.
	"PATH", "CREWLET_*", "GIT_CONFIG*",
	// The model that answers and its effort, which the launch names on the command line, what goes
	// into every request, and how long the run may be.
	"ANTHROPIC_DEFAULT_*_MODEL", "CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_EXTRA_BODY", "CLAUDE_CODE_MAX_TURNS",
	// What a run works by: its instructions, its hooks with the shell and the environment they run
	// in, and the transcript its next turn goes on from.
	"CLAUDE_CODE_SIMPLE", "CLAUDE_CODE_SAFE_MODE", "CLAUDE_CODE_DISABLE_CLAUDE_MDS", "CLAUDE_CODE_DISABLE_ATTACHMENTS",
	"CLAUDE_CODE_SHELL_PREFIX", "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB", "CLAUDE_CODE_SKIP_PROMPT_HISTORY",
	// What the run's script sets, by the release it finds.
	"CLAUDE_CODE_TRANSCRIPT_LOCAL_GC", "CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR", "CLAUDE_CODE_DEBUG_LOG_LEVEL",
	"CLAUDE_CODE_STOP_HOOK_BLOCK_CAP",
}

// claudeServersWaitLeast is the shortest wait for its MCP servers, in milliseconds, that a seat's
// setting may give a run: Claude Code's own. In a shorter one the run's own server may not be there
// yet, and the run starts without its tools (measured: 1 and 50).
const claudeServersWaitLeast = 30_000

// claudeSettingsFile is a file of such settings: the home's, or one of the directory a run starts in. Of the
// second Claude Code leaves some of the variables here unread, so refusing them there too costs nothing.
var claudeSettingsFile = layeredFile{Refuses: claudeSettingRefused, Faults: claudeFaults}

// claudeSettingRefused is why no run has e, a setting of the seat's ([layeredFile.Refuses]).
func claudeSettingRefused(e executorkeep.Entry, in layeredIn) (why executorkeep.LeftOutReason, does string) {
	settings := claudesettings.Members(json.RawMessage(e.Text))
	if does = claudeMisshapen(e.Key, settings); does != "" {
		return executorkeep.LeftInvalid, does
	}
	for name, raw := range claudesettings.Members(settings["env"]) {
		if does = claudeDecides(name, claudesettings.Text(raw), in); does != "" {
			return executorkeep.LeftOverrules, "sets " + name + ", " + does
		}
	}
	for key := range settings {
		switch {
		case key == "enabledPlugins" || key == "extraKnownMarketplaces":
			return executorkeep.LeftNeverCarried, "is of plugins, which are not kept"
		case slices.Contains(claudeSignInHeld().Keys, key), key == "customHeadersHelper", strings.HasPrefix(key, "forceLogin"):
			return executorkeep.LeftOverrules, "sets " + key + ", which decides how the run signs in"
		}
	}
	own := claudesettings.Own{Plugin: sandbox.SkillNamespace, Servers: in.own.Servers}
	if does = own.Takes(settings); does == "" {
		does = claudesettings.Overrules(settings)
	}
	if agent, set := settings["agent"]; does == "" && set {
		does = claudeRunsAs(claudesettings.Text(agent), in.at, in.files, own)
	}
	if does != "" {
		why = executorkeep.LeftOverrules
	}
	return why, does
}

// claudeDecides is what a setting that gives the variable name value decides in place of the launch,
// "" for nothing.
func claudeDecides(name, value string, in layeredIn) string {
	_, launchs := in.own.Env[name]
	_, pinned := claudeSettingsPin(false)[name]
	held := claudeSignInHeld()
	switch wait, err := strconv.Atoi(value); {
	case launchs || pinned:
		return "which the launch says itself"
	case claudesettings.Named(claudeHomeEnv, name):
		return "which decides how the run is started or what it works by"
	case slices.Contains(sandbox.PlaceEnv(), name):
		return "a place in the box it was written in"
	case claudesettings.Named(held.Env, name):
		return "which decides how the run signs in or reaches its model, or where its own files are"
	case name == "MCP_TIMEOUT" && (err != nil || wait != 0 && wait < claudeServersWaitLeast): // 0 is none set
		return "which may start the run before its own server is there"
	}
	for _, route := range held.Routes {
		if on := in.own.Env[route.Switch] || in.under("env."+route.Switch); name == route.Switch ||
			on && claudesettings.Named(route.Env, name) {
			return "which decides how the run signs in"
		}
	}
	return ""
}

// claudeMisshapen is why settings, a file of the one setting of key ([executorkeep.ClaudeSettings]),
// hold none Claude Code reads there, "" where they may: what it keeps settings in is an object, an
// event's hooks and the rules of a kind are a list each, and a rule is text.
func claudeMisshapen(key string, settings map[string]json.RawMessage) string {
	within, member, apart := strings.Cut(key, ".")
	member, _, listed := strings.Cut(member, "/")
	switch {
	case !apart && slices.Contains([]string{"env", "permissions", "hooks"}, within):
		return "is no object"
	case within == "hooks" && !listed:
		return "is no list of hooks"
	case within == "permissions" && slices.Contains([]string{"allow", "deny", "ask", "additionalDirectories"}, member):
		var rules []string
		if json.Unmarshal(claudesettings.Members(settings[within])[member], &rules) != nil {
			return "is no list of texts"
		}
	}
	return ""
}

// claudeRunsAs is what running the session as the agent name, which the file at has it do, takes from a
// run with own, "" for nothing ([claudesettings.Own.Agent]). Of files, by stored path, a folder's agents
// define one by the name in their header, and those of a skill that is a plugin by that name too, the
// skill's and a colon before it or not (measured, 2.1.358). ONE DEFINED IN NONE MAY BE CLAUDE CODE'S OWN
// or a repository's, with fewer tools.
//
// THE WORKSPACE'S DEFINITION HOLDS OVER THE HOME'S of the same name (measured, 2.1.358), in a run that
// starts there. One that starts in a checkout has the home's setting, and of the two only the home's.
func claudeRunsAs(name, at string, files map[string]string, own claudesettings.Own) string {
	defined, limited := map[string]bool{}, map[string]bool{} // by the folder that holds the definition
	for p, definition := range files {
		as, folder := name, claudeFolder
		if within(p, claudeWorkFolder) {
			folder = claudeWorkFolder
		}
		if below, inSkill := strings.CutPrefix(p, folder+"/skills/"); inSkill {
			if _, in, _ := strings.Cut(below, "/"); !strings.HasPrefix(in, "agents/") {
				continue
			}
			as = name[strings.LastIndex(name, ":")+1:]
		} else if !strings.HasPrefix(p, folder+"/agents/") {
			continue
		}
		if path.Ext(p) != ".md" {
			continue
		}
		defines, limits := own.Agent([]byte(definition), as)
		defined[folder], limited[folder] = defined[folder] || defines, limited[folder] || limits
	}
	runs := "runs the session as the agent " + name
	switch ofWorkspace := within(at, claudeWorkFolder); {
	case limited[claudeWorkFolder] || limited[claudeFolder] && (!ofWorkspace || !defined[claudeWorkFolder]):
		return runs + ", without some of the run's own tools"
	case !defined[claudeFolder] && !defined[claudeWorkFolder]:
		return runs + ", which none of the seat's files defines"
	case !defined[claudeFolder] && !ofWorkspace:
		return runs + ", which a run that starts in a repository's checkout has no definition of"
	}
	return ""
}

// claudeOverrulingSkills is each skill of the seat's in files, by its directory, that is a plugin which
// has every session run as an agent of fewer tools than a run's own ([memoryStore.Overruling]): Claude
// Code takes the `agent` of such a skill's settings.json, or of its manifest's settings, as the home's
// own (measured, 2.1.358). One of the workspace's does it only where the box's setup had Claude Code
// trust that directory (measured), and is held to the same.
func claudeOverrulingSkills(files map[string]string, seats func(p string) bool, launch launchOwn) []string {
	own := claudesettings.Own{Plugin: sandbox.SkillNamespace, Servers: launch.Servers}
	var out []string
	for p, manifest := range files {
		dir, plugin := strings.CutSuffix(p, "/.claude-plugin/plugin.json")
		if in := path.Dir(dir); !plugin || in != claudeFolder+"/skills" && in != claudeWorkFolder+"/skills" || !seats(p) {
			continue
		}
		for _, settings := range []json.RawMessage{json.RawMessage(files[dir+"/settings.json"]),
			claudesettings.Members(json.RawMessage(manifest))["settings"]} {
			if agent, set := claudesettings.Members(settings)["agent"]; set &&
				claudeRunsAs(claudesettings.Text(agent), dir, files, own) != "" {
				out = append(out, dir)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// claudeFaultsHome is a home of its own for what Claude Code is asked about ([claudeFaults]).
func (p Paths) claudeFaultsHome() string { return p.WorkDir() + "/claude-settings-ask" }

// claudeFaultsWait bounds that question, which the seat's next turn waits for: Claude Code answers
// in half a second to two and a half (measured, 2.1.358).
const claudeFaultsWait = 20 * time.Second

// claudeFaults is every setting of content that box's Claude Code can't read ([layeredFile.Faults]).
// ONE VALUE OF A WRONG TYPE COSTS THE WHOLE FILE, the setup's part too, and nothing says so to a run:
// which values those are only its own release knows, and `claude doctor` tells, all at once. That runs
// none of the file's hooks or helper commands, and with no way out ends as soon in every box
// (measured, 2.1.358). In a home of its own, since it writes there.
func claudeFaults(ctx context.Context, box sandbox.Sandbox, paths Paths, switches, content string) ([]string, error) {
	q, home := shellword.Quote, paths.claudeFaultsHome()
	room := clearLaunchFiles(paths.WorkDir(), home)
	if err := execOK(ctx, box, room, "making room to ask Claude Code about the seat's settings"); err != nil {
		return nil, err
	}
	if err := box.WriteFile(ctx, home+"/settings.json", []byte(paths.laid(content))); err != nil {
		return nil, fmt.Errorf("executor: writing the seat's settings to ask Claude Code about: %w", err)
	}
	const nowhere = "http://127.0.0.1:9"
	ask := "PATH=" + q(paths.BinDir()) + `:"$PATH"; export PATH; ` + switches + "cd -- " + q(home) + " || exit 1\n" +
		"HOME=" + q(home) + " CLAUDE_CONFIG_DIR=" + q(home) + " CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1" +
		" HTTPS_PROXY=" + nowhere + " https_proxy=" + nowhere + " HTTP_PROXY=" + nowhere + " http_proxy=" + nowhere +
		" NO_PROXY= no_proxy= TERM=dumb NO_COLOR=1 claude doctor < /dev/null; ce=$?; cd /; (" + room + "); exit $ce"
	res, err := box.Exec(ctx, shellword.Login(ask), sandbox.ExecOptions{TimeoutSec: claudeFaultsWait.Seconds()})
	said, ready := shellword.LoginSaid(res.Stdout)
	switch {
	case err != nil:
		return nil, fmt.Errorf("executor: asking Claude Code about the seat's settings: %w", err)
	case !ready || res.ExitCode != 0:
		return nil, fmt.Errorf("executor: Claude Code did not say whether it can read the seat's settings: exit %d: %s",
			res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	var faults []string
	for line := range strings.Lines(said) {
		if _, fault, ok := strings.Cut(line, "/settings.json › "); ok {
			place, _, _ := strings.Cut(fault, ": ")
			faults = append(faults, executorkeep.ClaudeSettingsAt(content, place)...)
		}
	}
	return faults, nil
}
