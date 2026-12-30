package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN STARTS IN ITS FIRST CHECKOUT WHERE THE SEAT TRUSTS THAT ONE'S
// CONFIG, as a person's session does, and in the workspace otherwise: in print mode
// Claude Code asks nobody and loads all a directory it starts in holds, so where it
// starts is the gate (ADR-0215; internal/notehelper's startInside). What a start there
// adds: the checkout's settings may not move the run's sign-in ([claudeSignInHeld]) nor
// overrule what it is launched with ([claudeLaunchEnv]), and a checkout that changes
// during the run is held to a trusted digest ([writeClaudeStart]). Measured on 2.1.358.

// claudeStartFloor is the oldest release that starts in a checkout: the one the above
// was measured on. An older one starts in the workspace, and the run is told why.
const claudeStartFloor = "2.1.358"

// claudeStartAbove is the variable by which the script keeps the start in the
// workspace, holding why (internal/notehelper's of the same name).
const claudeStartAbove = "CREWLET_START_ABOVE"

// claudeRepoListMax is the most bytes the run is told of checkouts whose config did
// not load: some thirty lines.
const claudeRepoListMax = 4 << 10

// claudeChangeTimeout is the guard's limit in Claude Code, past the helper's own of 20
// seconds.
const claudeChangeTimeout = time.Minute

// claudeEventConfigChange fires as a settings file or a skill of the session changed on
// disk, before Claude Code takes it up; claudeChangeSources are the ones a checkout holds,
// and the home's own: a change of that one has Claude Code take up the checkout's again too,
// a refused one included (measured on 2.1.358).
const (
	claudeEventConfigChange = "ConfigChange"
	claudeEventStart        = "SessionStart"
	claudeChangeSources     = "user_settings|project_settings|local_settings|skills"
)

// checkoutSignIn is the helper's launchSignIn.
type checkoutSignIn struct {
	Env     []string              `json:"env"`
	IfSet   []string              `json:"ifSet"`
	Routes  []checkoutSignInRoute `json:"routes"`
	Keys    []string              `json:"keys"`
	Managed []string              `json:"managed"`
}

// checkoutSignInRoute is the helper's launchSignInRoute.
type checkoutSignInRoute struct {
	Switch string   `json:"switch"`
	Env    []string `json:"env"`
}

// claudeTransportEnv is what decides, whatever the route, how Claude Code reaches it: a
// proxy, whom it takes a certificate from, the client certificate it shows, the socket
// it calls in an address's place, and the directories its sign-in is read from, the
// home's own among them, below which each cloud's SDK keeps a person's too. The
// NO_PROXY of a run with a bridge is the script's own ([claudeNoProxyMerge]).
var claudeTransportEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy",
	"all_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"CLAUDE_CODE_CERT_STORE", "CLAUDE_CODE_CLIENT_CERT", "CLAUDE_CODE_CLIENT_KEY", "CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
	"CLAUDE_CODE_PROXY_RESOLVES_HOSTS", "ANTHROPIC_UNIX_SOCKET", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR",
	"HOME", "XDG_CONFIG_HOME", "ANTHROPIC_CONFIG_DIR"}

// claudeRunEnv is what decides, whatever the route, whether a run has its memory, where
// that and its session are, and the folders of its plugins, which the run's own hooks
// look for by these too.
var claudeRunEnv = []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY", claudeRemoteMemory, "CLAUDE_CODE_PROJECT_DIR_NAME",
	"CLAUDE_CODE_PLUGIN_CACHE_DIR", "CLAUDE_CODE_PLUGIN_SEED_DIR"}

// claudeLaunchEnv are the variables by which any settings file, the home's or a checkout's,
// would overrule what a run is launched with, WHATEVER ITS LAUNCH SETS: each measured in a
// checkout's on 2.1.358 but the engine's own names. A checkout's sets others to no effect,
// CLAUDE_CODE_SIMPLE and CLAUDE_CODE_SAFE_MODE among them ([claudeHomeEnv]).
var claudeLaunchEnv = []string{
	// Where a run finds its programs, and what the engine tells those.
	"PATH", "CREWLET_*",
	// The model its alias stands for, and what goes into every request.
	"ANTHROPIC_DEFAULT_*_MODEL", "CLAUDE_CODE_EXTRA_BODY",
	// The instructions and the memory it is given, and the transcript its next turn goes on from.
	"CLAUDE_CODE_DISABLE_CLAUDE_MDS", "CLAUDE_CODE_SKIP_PROMPT_HISTORY",
}

// claudeEffortVar is the variable that decides a run's effort before the launch's --effort does.
const claudeEffortVar = "CLAUDE_CODE_EFFORT_LEVEL"

// claudeScriptEnv are those a run's wrapper and script set by what they find: git's settings
// for the engine's hooks ([attributionExports]) and the most blocks of the hook that asks
// ([claudeHoldGate]). In a run they set none in, a checkout's stand.
var claudeScriptEnv = []string{sandbox.GitConfigParametersVar, claudeBlockCapVar}

// claudeSignInKeys are the settings that run a command for a key or a sign-in, each
// measured on 2.1.358 but gcpAuthRefresh, here by the others' example.
var claudeSignInKeys = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "gcpAuthRefresh"}

// claudeCloudEnv is, by a variable that marks a cloud's route in the profile, what the
// cloud's own SDK reads besides the profile's names while the route is on.
var claudeCloudEnv = map[string][]string{claudeAWSKey: {"AWS_*"},
	"GOOGLE_APPLICATION_CREDENTIALS": {"GOOGLE_*", "GCLOUD_*", "CLOUDSDK_*", "GCE_METADATA_*", "METADATA_SERVER_DETECTION"},
	"CLAUDE_CODE_SKIP_FOUNDRY_AUTH":  {"AZURE_*", "IDENTITY_*", "MSI_*"}}

// claudeSignInHeld is what a checkout a run starts in may not decide: every variable the
// profile's routes name ([harnessprofile.Profile.SignInRoutes]), so a new route is held as
// it is declared, and those above. A cloud's are held while its route is on; its switch
// always, so a checkout can't turn it on.
var claudeSignInHeld = sync.OnceValue(func() checkoutSignIn {
	profile, ok := harnessprofile.Builtin(ClaudeCodeName)
	if !ok {
		panic("executor: no profile for " + ClaudeCodeName)
	}
	held := checkoutSignIn{Env: slices.Concat(claudeTransportEnv, claudeRunEnv), Keys: claudeSignInKeys, Managed: claudeManagedSettings}
	for _, r := range profile.SignInRoutes {
		names := slices.Concat(r.Address, r.Place, r.Endpoint, r.Signs, r.MaySign)
		if r.Regional != nil {
			names = append(append(names, r.Regional.Variable), r.Regional.Over...)
		}
		for _, mark := range slices.Sorted(maps.Keys(claudeCloudEnv)) {
			if slices.Contains(names, mark) {
				names = append(names, claudeCloudEnv[mark]...)
			}
		}
		slices.Sort(names)
		names = slices.Compact(names)
		if r.Switch == "" {
			held.Env = append(held.Env, names...)
		} else {
			held.Routes = append(held.Routes, checkoutSignInRoute{Switch: r.Switch, Env: names})
		}
	}
	return held
})

// claudeRepoConfig is the launch's repoConfig, nil for a run handed no read of its seat's
// trusts, which starts in the workspace and says nothing of any.
func claudeRepoConfig(req sandbox.RunRequest, paths Paths) *checkoutRepoConfig {
	if req.RepoConfig == nil {
		return nil
	}
	// WHAT THE LAUNCH GIVES COUNTS BEFORE WHAT THE CHECKOUT SETS, as in Claude Code's own cloud,
	// but an effort where the launch says none.
	held := claudeSignInHeld()
	held.IfSet = claudeScriptEnv
	held.Env = slices.Concat(held.Env, claudeLaunchEnv, slices.Sorted(maps.Keys(req.Env)), slices.Sorted(maps.Keys(req.Held)))
	if req.Effort != "" {
		held.Env = append(held.Env, claudeEffortVar)
	}
	own := append(crewletServers(req.MCPServers), config.ToolServerName)
	rc := &checkoutRepoConfig{Harness: repoconfig.ClaudeCode, RuleMax: claudeRepoListMax,
		Servers:    append([]string{config.ToolServerName}, slices.Sorted(maps.Keys(req.MCPServers))...),
		OwnServers: slices.Compact(slices.Sorted(slices.Values(own))),
		Plugin:     sandbox.SkillNamespace, SignIn: &held, TrustAdded: paths.ClaudeTrustAdded()}
	rc.Servers = slices.Compact(slices.Sorted(slices.Values(rc.Servers)))
	return rc.read(req.RepoConfig)
}

// claudeRepoConfigInstruction is what a run is told of its checkouts' own config
// (ADR-0215), and of where it starts.
func claudeRepoConfigInstruction(paths Paths) string {
	return repoConfigInstruction(repoconfig.ClaudeCode, paths.ClaudeNoteHelper(), "hooks, `.mcp.json` servers, settings, "+
		"skills, commands, agents, output styles and workflows",
		"it loads of the checkout you start in alone. A folder of the checkout's that its settings add as a marketplace "+
			"of plugins counts too, with every plugin in it. You start in the first one where its config is trusted, and in `"+
			sandbox.Workspace(paths.Home)+"` otherwise, so look where you are before you use a relative path. Until then its "+
			"instructions load, and its skills under its name. Your repositories' instructions end with a list of each "+
			"checkout whose config did not load at this start, and why")
}

// claudeSystem is a run's system text with what it is told of its checkouts' config.
func claudeSystem(req sandbox.RunRequest, paths Paths, helped bool) string {
	if req.RepoConfig == nil {
		return req.System
	}
	if !helped {
		return strings.TrimSpace(req.System + "\n\nNo repository's own Claude Code config loads in this run: its box runs no note helper, " +
			"which would hold it to what your seat trusts.")
	}
	return strings.TrimSpace(req.System + "\n\n" + claudeRepoConfigInstruction(paths))
}

// claudeSystemWritten reports whether a run's system text is written for the script to
// hand, as a box with no note helper may leave it empty.
func claudeSystemWritten(req sandbox.RunRequest) bool {
	return req.System != "" || req.RepoConfig != nil
}

// writeClaudeStart writes the plugin that holds a run started in a checkout to a trusted
// digest: a ConfigChange hook that asks the note helper about the checkout as it stands
// (internal/notehelper's changedConfig). A PLUGIN OF ITS OWN, started with such a start
// alone, so that ANYTHING BUT A CLEAN YES BLOCKS: a helper that is gone, crashes or
// answers anything else exits 2, and OnFailure blocks where the hook ends in any other way,
// out of its time included, on which Claude Code lets a change in (measured).
func writeClaudeStart(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	q := shellword.Quote
	command := "r=$(" + q(paths.ClaudeNoteHelper()) + " -adapter claude-change -config " + q(paths.ClaudeCheckoutLaunch()) +
		`) && [ "$r" = let-in ] || { echo 'crewlet: the config of the checkout this run started in changed to one it does not take up' >&2; exit 2; }`
	manifest, err := json.MarshalIndent(claudeSkillsManifest{Name: claudeStartPluginName,
		Description: "Holds the checkout this run started in to the config its seat trusts."}, "", "  ")
	if err != nil {
		return err
	}
	on := func(matcher string, hook claudeCommandHook) []any {
		return []any{map[string]any{"matcher": matcher, "hooks": []claudeCommandHook{hook}}}
	}
	changed := claudeExecHook(claudeChangeTimeout, claudeShell, "-c", command)
	changed.OnFailure = "block"
	hooks, err := json.MarshalIndent(map[string]any{"hooks": map[string]any{
		claudeEventConfigChange: on(claudeChangeSources, changed),
		// WHAT ITS READS BROUGHT IS GONE WITH A COMPACTION, and comes again with the next
		// read, as Claude Code's own does: the helper's record of it goes (claimReads).
		claudeEventStart: on("compact", claudeExecHook(ClaudeHookTimeout, claudeShell, "-c",
			"rm -f "+q(ClaudeCode{}.checkoutHome(paths).state+"/reads/main"))),
	}}, "", "  ")
	if err != nil {
		return err
	}
	for file, body := range map[string][]byte{"/.claude-plugin/plugin.json": manifest, "/hooks/hooks.json": hooks} {
		if err = box.WriteFile(ctx, paths.ClaudeStartPlugin()+file, body); err != nil {
			return fmt.Errorf("executor: writing what holds the run's checkout to its trusted config: %w", err)
		}
	}
	return nil
}

// claudeStartPluginName is that plugin's name, one of the run's own.
const claudeStartPluginName = sandbox.SkillNamespace + "-start"

// claudeStartGate is the shell, before the checkouts' launch, that keeps the start in the
// workspace where the run could not hold a checkout: on a release before
// [claudeStartFloor], where hooks are switched off (by names the settings), or where the
// box keeps the memory by the directory a run starts in.
func claudeStartGate(by string) string {
	return claudeStartAbove + `=
if ! at ` + floorArgs(claudeStartFloor) + `; then ` + claudeStartAbove + `="this box runs Claude Code $n, and a run starts in a checkout from ` + claudeStartFloor + ` on"
elif [ -s ` + by + ` ]; then ` + claudeStartAbove + `="$(cat ` + by + `), so no hook of the run's could hold a checkout to its trusted config"
elif [ -n "${` + claudeRemoteMemory + `:-}" ]; then ` + claudeStartAbove + `="` + claudeRemoteMemory + ` keeps the seat's memory by the directory a run starts in"; fi
export ` + claudeStartAbove + "\n"
}

// claudeStartEnter is the shell, once the launch chose, entering the checkout the run
// starts in, cst, with the plugin that holds it, and leaving csd as the directory of the
// settings that count for the sign-in: the workspace's, none for a checkout's.
func claudeStartEnter(paths Paths) string {
	at := shellword.Quote(ClaudeCode{}.checkoutHome(paths).state + "/start")
	return `unset ` + claudeStartAbove + `; csd=$PWD/.claude cst=; [ -z "$hk" ] || [ ! -s ` + at + ` ] || cst=$(cat ` + at + `)
if [ -n "$cst" ]; then
cd "$cst" || { echo 'crewlet: the run could not enter the repository it starts in' >&2; exit 1; }
csd=/dev/null; set -- "$@" --plugin-dir ` + shellword.Quote(paths.ClaudeStartPlugin()) + "\nfi\n"
}

// claudeStartSettingsFiles are the start directory's settings as shell words, where they
// count for the sign-in: csd's ([claudeStartEnter]), the working directory's in a script
// that starts in none.
const claudeStartSettingsFiles = `"${csd:-$PWD/.claude}/settings.json" "${csd:-$PWD/.claude}/settings.local.json"`

// claudeStartSettings is the shell, once the run's settings hold its own address, writing
// into them what the checkout it starts in may not decide (internal/notehelper's
// holdSignIn). A run whose settings could not be written does not start.
func claudeStartSettings(paths Paths) string {
	q := shellword.Quote
	return `if [ -n "${cst-}" ]; then printf '%s' "$cs" | ` + q(paths.ClaudeNoteHelper()) + ` -adapter claude-sign-in -config ` +
		q(paths.ClaudeCheckoutLaunch()) + ` || { echo 'crewlet: the run'"'"'s sign-in could not be held against the repository it starts in, so the run does not start' >&2; exit 1; }; fi
`
}

// claudeStartAgain is the shell, once nothing but the harness's own start is left, that
// ends a run whose checkout changed since the launch judged it, as a process an earlier run
// left in the box may do: what the guard asks during the run ([writeClaudeStart]).
func claudeStartAgain(paths Paths) string {
	q := shellword.Quote
	return `if [ -n "${cst-}" ]; then csl=$(` + q(paths.ClaudeNoteHelper()) + ` -adapter claude-change -config ` + q(paths.ClaudeCheckoutLaunch()) +
		` < /dev/null) && [ "$csl" = let-in ] || { echo 'crewlet: the config of the repository this run starts in changed as the run started, so the run does not start' >&2; exit 1; }; fi
`
}

// claudePluginsGuard is the part of a run's script that defines `claudeplugins`, which
// [launchWatched] runs once the harness has started: in a run that started in a checkout it
// has the note helper judge the plugins of the init event (internal/notehelper's
// strayPlugins), and ends the harness where one came from a folder the trusted digest does
// not cover, or where the helper could not look. A STREAM WITHOUT THE EVENT IS NO VERDICT
// and is said, as [claudeGuard] says it: ended for that, no run would outlive a release that
// writes none.
func claudePluginsGuard(paths Paths) string {
	q := shellword.Quote
	return `claudeplugins() {
[ -n "${cst-}" ] && [ -z "${gw-}" ] || return 0
if claudeinit; then gw=$(` + q(paths.ClaudeNoteHelper()) + ` -adapter claude-plugins -config ` + q(paths.ClaudeCheckoutLaunch()) + ` -stream ` + q(paths.Stream()) + ` < /dev/null)
case "$gw" in kept) gw=; return 0 ;; '') gb=1 gr='the look at them failed (above)' ;; esac
elif [ -z "$gb" ]; then [ -n "$endhalted" ] || echo "crewlet: the run could not tell which plugins Claude Code started with: $gr" >&2; return 0; fi
[ -z "$gb" ] || gw="the plugins Claude Code started with could not be held to the trusted config of the checkout it starts in: $gr"
printf 'crewlet: the run was ended as it started: %s\n' "$gw" >&2; end "$harness"
}
`
}

// claudeDistrust is the shell taking what a run's start put into Claude Code's own files out
// again, the folder it trusted and the marketplaces it listed, by its record
// ([Paths.ClaudeTrustAdded]), at the run's end and by the clear after one that was killed.
// One that cannot goes on, the record kept: the next start in this box takes it out first.
func claudeDistrust(p Paths) string {
	record, helper := shellword.Quote(p.ClaudeTrustAdded()), shellword.Quote(p.ClaudeNoteHelper())
	return fmt.Sprintf(`if %[1]s; then %[2]s; elif [ -f %[3]s ] && [ -f %[4]s ]; then { chmod 700 %[4]s && %[4]s -adapter claude-distrust -config %[3]s < /dev/null; } || `+
		`{ [ -n "${chl-}" ] && echo "crewlet: a folder that a run had Claude Code trust, or list as a marketplace, is still in its files: the next Claude Code run in this box takes it out" >&2; }; fi`,
		lostFile(record), homeLost(record, sandbox.HomeLeftSettings, shellword.Quote(p.ClaudeState())), record, helper)
}
