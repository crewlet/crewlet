package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A CLAUDE CODE RUN STARTS IN ITS FIRST CHECKOUT ONLY WHERE THE SEAT TRUSTS THAT
// ONE'S CONFIG AS IT STANDS, and in the workspace otherwise: in print mode Claude
// Code asks nobody, and loads whatever the directory it starts in holds
// ([repoconfig.Roots]; measured on 2.1.358).

// claudeStartAbove is the variable by which a run's script keeps the start in the
// workspace whatever the seat trusts, holding why.
const claudeStartAbove = "CREWLET_START_ABOVE"

// claudeAutoVar is the variable by which a run's script says that Claude Code works in auto
// mode, each step reviewed first: unset for a run that takes every step unasked.
const claudeAutoVar = "CREWLET_AUTO_MODE"

// startFile is the file under a run's checkout state naming the checkout the
// harness starts in, by its path; none, or an empty one, for the workspace.
const startFile = "start"

// startPluginsFile is the one beside it that holds what that checkout has of plugins from
// folders of its own, as the start judged it ([judgedPlugins]).
const startPluginsFile = "start-plugins.json"

// claudeSettingsFiles are a checkout's settings files, the later winning.
var claudeSettingsFiles = []string{".claude/settings.json", ".claude/settings.local.json"}

// startInside decides, for a harness that loads all a checkout holds wherever it
// starts in one, whether it starts in the first under work, in hand order, whose
// clone has finished: only where [launchRepoConfig.loads] has it load. It is that
// one, nil for a start in work, and what the run is told of each checkout whose
// config does not load, "" for nothing. The folder's trust in Claude Code's own
// state goes with the start ([trustStart]); an earlier run's goes first.
func (rc *launchRepoConfig) startInside(state, work string, first []string, getenv func(string) string,
	stderr io.Writer) (start *checkoutStart, listed string, err error) {
	left, stale := distrustStart(rc.TrustAdded, stderr)
	if stale != nil {
		fmt.Fprintf(stderr, "notehelper: taking out what an earlier run put into Claude Code's own files: %v\n", stale)
	}
	names, err := finishedCheckouts(work, first)
	if err != nil {
		return nil, "", err
	}
	rc.readRun(getenv)
	loads, reasons := make([]bool, len(names)), make([]string, len(names))
	for i, name := range names {
		loads[i], reasons[i] = rc.loads(name, filepath.Join(work, name), getenv(gitURLVar), stderr)
	}
	at, where := "", "the workspace"
	var added claudeAdded
	var judged []byte
	if len(names) > 0 && loads[0] {
		real, why := startDir(work, names[0], getenv(claudeStartAbove))
		if why == "" {
			own := claudePlugins(real)
			if added, judged, err = rc.listMarkets(own, stale, getenv); err != nil {
				why = "its folder of plugins could not be put into Claude Code's list of marketplaces: " + err.Error()
			}
		}
		if why != "" {
			loads[0], reasons[0] = false, fmt.Sprintf("its %s config is trusted but not loaded: %s", rc.Harness, why)
		} else {
			start = &checkoutStart{name: names[0], trusted: true}
			at, where = filepath.Join(work, start.name), "`"+start.name+"`"
			// WHAT AN EARLIER RUN PUT IN STAYS ON RECORD while it is still there: written
			// over, nothing would take it out. The record has room for one folder.
			if err = stale; left != nil && left.Folder == "" {
				added.Markets = append(added.Markets, left.Markets...)
				err = trustStart(rc.TrustAdded, real, added, getenv)
			}
			if err != nil {
				fmt.Fprintf(stderr, "notehelper: the folder %s could not be trusted in Claude Code's own state, so the "+
					"plugins its settings enable do not load: %v\n", at, err)
			}
		}
	}
	if err = os.WriteFile(filepath.Join(state, startPluginsFile), judged, 0o600); err == nil {
		err = os.WriteFile(filepath.Join(state, startFile), []byte(at), 0o600)
	}
	if err != nil {
		return nil, "", err
	}
	var lines []string
	for i, name := range names {
		why := reasons[i]
		switch {
		case start != nil && name == start.name:
			continue
		case loads[i]:
			why = fmt.Sprintf("its %s config is trusted, and loads only in a run that starts in it: this one starts in %s",
				rc.Harness, where)
		case why == "":
			continue
		}
		lines = append(lines, "- `"+name+"` ("+filepath.Join(work, name)+"): "+why)
	}
	return start, rc.list(lines, ""), nil
}

// startDir is the directory of the checkout name under work, links followed, as Claude
// Code knows the one it starts in, or why a run does not start there, its config trusted
// all the same: above, the script's own reason ([claudeStartAbove]); a link that leads to
// work or above it, every checkout's parent; one below a repository or an `.mcp.json`,
// which Claude Code reads from the folders above its start; or a worktree, where it reads
// the main checkout's settings.local.json beside this one's (measured on 2.1.358).
func startDir(work, name, above string) (real, why string) {
	if above != "" {
		return "", above
	}
	real, err := filepath.EvalSymlinks(filepath.Join(work, name))
	if err != nil {
		return "", "it could not be followed to its directory"
	}
	if within(real, work) {
		return "", "it is a link to the workspace or a folder above it"
	}
	if info, serr := os.Stat(filepath.Join(real, ".git")); serr != nil || !info.IsDir() {
		return "", "its .git is no directory, as in a git worktree, where Claude Code loads the main checkout's settings.local.json too"
	}
	root, err := filepath.EvalSymlinks(work)
	if err != nil {
		return "", "the workspace could not be followed to its directory"
	}
	for dir := filepath.Dir(real); dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		for _, name := range []string{".git", ".mcp.json"} {
			if _, err = os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
				return "", "it is a link to below " + dir + ", a repository or a folder with an .mcp.json, which Claude Code would load too"
			}
		}
	}
	return real, ""
}

// claudeOwn is why a checkout's trusted config does not load, by its file: it
// takes a name of the run's own, or what the run works by away. The run would
// otherwise end as it started, or go on with no guard over a changed checkout
// ([changedConfig]), its notes unread; the seat's trust covers the config, not that.
func (rc *launchRepoConfig) claudeOwn(root string, plugins ownPlugins) (file, what string) {
	fsys := checkoutFiles(root)
	if raw, found, err := checkoutFile(fsys, ".mcp.json"); err != nil {
		return ".mcp.json", err.Error()
	} else if found {
		servers, err := serverKeys(raw)
		if err != nil {
			return ".mcp.json", "does not read as JSON"
		}
		for _, name := range servers {
			if slices.Contains(rc.Servers, name) {
				return ".mcp.json", "declares an MCP server named " + name + ", the name of one of the run's own"
			}
		}
	}
	// BEFORE THE PLUGINS ARE ASKED FOR, one of a marketplace refused here being none it adds.
	if file, what = rc.claudeMarkets(plugins); what != "" {
		return file, what
	}
	read, reviewed := make([]map[string]json.RawMessage, len(claudeSettingsFiles)), rc.autoMode
	for i, file := range claudeSettingsFiles {
		settings, err := claudeSettings(fsys, file)
		if err != nil {
			return file, err.Error()
		}
		// ONE FILE IS ENOUGH, under either spelling, whatever the others say (measured).
		reviewed = reviewed && !claudesettings.Locks(settings["disableAutoMode"]) &&
			!claudesettings.Locks(claudesettings.Members(settings["permissions"])["disableAutoMode"])
		read[i] = settings
	}
	for i, file := range claudeSettingsFiles {
		if what := rc.claudeTakes(fsys, read[i], plugins, reviewed); what != "" {
			return file, what
		}
	}
	for _, plugin := range plugins.active() {
		for _, main := range plugin.mains {
			if what := rc.claudeMain(fsys, main.agent, plugins); what != "" {
				return main.file, what
			}
		}
	}
	if slices.ContainsFunc(read, func(s map[string]json.RawMessage) bool { return claudesettings.Text(s["agent"]) != "" }) {
		return "", ""
	}
	return rc.claudeHomeMain(fsys, plugins)
}

// checkoutFile is the file name of fsys, whole within [repoconfig.MaxBytes], and
// whether it is there.
func checkoutFile(fsys fs.FS, name string) (raw []byte, found bool, err error) {
	file, err := fsys.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, errors.New("could not be read")
	}
	defer func() { _ = file.Close() }()
	if raw, err = io.ReadAll(io.LimitReader(file, repoconfig.MaxBytes+1)); err != nil {
		return nil, true, errors.New("could not be read")
	}
	if len(raw) > repoconfig.MaxBytes {
		return nil, true, errors.New("is longer than a launch reads")
	}
	return raw, true, nil
}

// claudeSettings is the settings file of fsys by its top-level keys, spelled as
// Claude Code reads them, nil where there is none or it is blank.
func claudeSettings(fsys fs.FS, file string) (map[string]json.RawMessage, error) {
	raw, _, err := checkoutFile(fsys, file)
	if raw = bytes.TrimSpace(bomless(raw)); err != nil || len(raw) == 0 {
		return nil, err
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, errors.New("does not read as a JSON object")
	}
	return settings, nil
}

// own is what the run has of its own that a checkout's settings can take away.
func (rc *launchRepoConfig) own() claudesettings.Own {
	return claudesettings.Own{Plugin: rc.Plugin, Servers: rc.OwnServers}
}

// claudeTakes is what a checkout's settings take away of what the run works by, "" for
// nothing: what any settings can ([claudesettings.Own.Takes]), a marketplace its digest does
// not cover, and an agent of the checkout's for the main thread whose definition limits its
// tools. reviewed is whether the run would work in auto mode there, which needs no bypass of
// its permissions.
func (rc *launchRepoConfig) claudeTakes(fsys fs.FS, settings map[string]json.RawMessage, plugins ownPlugins,
	reviewed bool) string {
	if what := rc.own().Takes(settings); what != "" {
		return what
	}
	if name := rc.claudeLocalMarket(claudesettings.Members(settings["enabledPlugins"]), plugins); name != "" {
		return "switches on a plugin of the marketplace " + name + ", which it does not add itself and the box does not know to be a " +
			"repository or an address, so its digest covers no folder of that one's"
	}
	if !reviewed && claudesettings.Locks(claudesettings.Members(settings["permissions"])["disableBypassPermissionsMode"]) {
		return "sets permissions.disableBypassPermissionsMode, by which the tools of a run that isn't in auto mode would wait " +
			"for a person's yes"
	}
	return rc.claudeMain(fsys, claudesettings.Text(settings["agent"]), plugins)
}

// homeMarkets are the marketplaces a run's home knows, each list by name; whether one
// could not be read whole; those the machine's settings add, by name; the plugin folder
// whose list Claude Code keeps; and those that seed it, where any does.
type homeMarkets struct {
	lists   []map[string]json.RawMessage
	unread  bool
	managed []string
	folders []string
	seeds   []string
	seeded  bool
}

// readRun reads what the run under getenv has whatever a checkout of its holds: the
// marketplaces its home knows, the agent the home's settings run its main thread as, and
// whether it works in auto mode.
func (rc *launchRepoConfig) readRun(getenv func(string) string) {
	rc.markets, rc.autoMode = rc.readHomeMarkets(getenv), getenv(claudeAutoVar) != ""
	dir, settings, _ := claudeHome(getenv)
	if rc.agent = claudesettings.Text(settings["agent"]); rc.agent != "" {
		rc.agentAtHome, _ = rc.claudeAgent(os.DirFS(dir), "agents", rc.agent)
	}
}

// readHomeMarkets reads what the home of a run under getenv knows of marketplaces: those
// its settings and the machine's add, taken up or not yet, and the list of each plugin
// folder, which the machine's settings, the home's or the box's environment may place
// elsewhere (the last two measured on 2.1.358; a checkout's may not, and the run holds
// both variables, [launchSignIn]). A folder by a relative path is no list read.
func (rc *launchRepoConfig) readHomeMarkets(getenv func(string) string) *homeMarkets {
	dir, settings, value := claudeHome(getenv)
	known := &homeMarkets{lists: []map[string]json.RawMessage{claudesettings.Members(settings["extraKnownMarketplaces"])}}
	home, seeds := value("CLAUDE_CODE_PLUGIN_CACHE_DIR"), value("CLAUDE_CODE_PLUGIN_SEED_DIR")
	if home == "" {
		home = filepath.Join(dir, "plugins")
	}
	known.seeds, known.seeded = filepath.SplitList(seeds), seeds != ""
	for _, file := range rc.SignIn.managedFiles() {
		machine, env := looseSettings(file)
		added := claudesettings.Members(machine["extraKnownMarketplaces"])
		known.lists, known.managed = append(known.lists, added), slices.AppendSeq(known.managed, maps.Keys(added))
		if folder := claudesettings.Text(env["CLAUDE_CODE_PLUGIN_CACHE_DIR"]); folder != "" {
			known.folders = append(known.folders, folder)
		}
		if seeds = claudesettings.Text(env["CLAUDE_CODE_PLUGIN_SEED_DIR"]); seeds != "" {
			known.seeds, known.seeded = append(known.seeds, filepath.SplitList(seeds)...), true
		}
	}
	// THE HOME'S OWN COUNTS ONLY WHERE THE MACHINE PLACES NONE, but what it lists is read
	// all the same: which of several machine files wins is not known here.
	lists := append([]string{home}, known.folders...)
	if len(known.folders) == 0 {
		known.folders = []string{home}
	}
	for _, folder := range append(lists, known.seeds...) {
		if !filepath.IsAbs(folder) {
			known.unread = true
			continue
		}
		raw, err := readWhole(filepath.Join(folder, "known_marketplaces.json"), maxClaudeSettings)
		if errors.Is(err, fs.ErrNotExist) || err == nil && len(bytes.TrimSpace(bomless(raw))) == 0 {
			continue
		}
		list := claudesettings.Members(bomless(raw))
		known.lists, known.unread = append(known.lists, list), known.unread || err != nil || list == nil
	}
	return known
}

// places is where a plugin of a marketplace on another machine is kept: the plugin
// folders and their seeds, links followed.
func (k *homeMarkets) places() (dirs []string) {
	for _, dir := range slices.Concat(k.folders, k.seeds) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dirs = append(dirs, real)
		}
	}
	return dirs
}

// claudeLocalMarket is a marketplace that settings enable one of plugins from, not one of
// own's, that the home knows by a source not known to be remote, "" for none: the plugins
// of a folder change with no change of the digest, their hooks and servers too.
func (rc *launchRepoConfig) claudeLocalMarket(plugins map[string]json.RawMessage, own ownPlugins) string {
	for _, plugin := range slices.Sorted(maps.Keys(plugins)) {
		if string(plugins[plugin]) == "false" {
			continue
		}
		_, name, _ := strings.Cut(plugin, "@")
		if _, ours := own.markets[name]; ours {
			continue
		}
		if rc.markets == nil || rc.markets.unread || slices.ContainsFunc(rc.markets.lists, func(list map[string]json.RawMessage) bool {
			market, ok := list[name]
			return ok && !remoteMarket(market)
		}) {
			return name
		}
	}
	return ""
}

// remoteURL is a git or a web address of another machine's.
var remoteURL = regexp.MustCompile(`^(?:(?:https?|ssh|git)://|[\w.-]+@[\w.-]+:)`)

// remoteMarket reports whether a marketplace's entry names a source on another machine.
func remoteMarket(entry json.RawMessage) bool {
	source := claudesettings.Members(claudesettings.Members(entry)["source"])
	switch claudesettings.Text(source["source"]) {
	case "github":
		return true
	case "git", "url":
		return remoteURL.MatchString(claudesettings.Text(source["url"]))
	}
	return false
}
