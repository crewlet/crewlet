package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// A FOLDER OF PLUGINS IN THE CHECKOUT IS PART OF WHAT ITS SEAT TRUSTS. Claude Code runs
// the plugins of a marketplace that is a folder from that folder, copying nothing, and
// takes up no change of them during a run (measured on 2.1.358): so the digest at the
// start covers them, by the folders the checkout's settings and the marketplace's list
// name ([repoconfig.AllRoots]). What such a digest can't cover starts no run inside.

// marketList is where a marketplace's folder lists its plugins, and pluginManifest
// where a plugin's folder describes it.
const (
	marketList     = ".claude-plugin/marketplace.json"
	pluginManifest = ".claude-plugin/plugin.json"
)

// ownPlugins is what a checkout's settings bring of plugins from folders of its own: the
// roots a digest covers for them, each marketplace that is one, by name, and the first
// one that no digest covers.
type ownPlugins struct {
	top     string // the checkout, links followed
	roots   []string
	markets map[string]ownMarket
	refused *refusedMarket
}

// ownMarket is one: the folder as the settings of file name it, made absolute, the roots
// that cover it, and its plugins by name.
type ownMarket struct {
	file, folder string
	roots        []string
	plugins      map[string]ownPlugin
}

// refusedMarket is a marketplace the settings of file add that keeps a run out of the
// checkout, and why.
type refusedMarket struct{ file, why string }

// claudePlugins is [ownPlugins] of the checkout at dir as it stands. A settings file that
// does not read adds none here, and keeps the run out by itself ([launchRepoConfig.claudeOwn]).
func claudePlugins(dir string) ownPlugins {
	own := ownPlugins{markets: map[string]ownMarket{}}
	top, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return own // no walk of it reads either
	}
	own.top = top
	for _, file := range claudeSettingsFiles {
		settings, err := claudeSettings(checkoutFiles(top), file)
		if err != nil {
			continue
		}
		added := members(settings["extraKnownMarketplaces"])
		for _, name := range slices.Sorted(maps.Keys(added)) {
			delete(own.markets, name) // the later file's counts
			if remoteMarket(added[name]) {
				continue
			}
			market, why := claudeFolder(top, name, added[name])
			if why == "" {
				market.file = file
				own.markets[name] = market
				own.roots = append(own.roots, market.roots...)
			} else if own.refused == nil {
				own.refused = &refusedMarket{file: file, why: "adds the marketplace " + name + ", which " + why}
			}
		}
	}
	return own
}

// claudeFolder is the marketplace name that entry adds to the checkout at top, its roots
// the folder whole; or, for the checkout itself, its `.claude-plugin` and each plugin's
// folder. Else why nothing covers its plugins.
func claudeFolder(top, name string, entry json.RawMessage) (market ownMarket, why string) {
	source := members(members(entry)["source"])
	at := settingText(source["path"])
	if settingText(source["source"]) != "directory" || at == "" {
		return market, "is not known to be a repository, an address or a folder of this checkout"
	}
	folder := at
	if !filepath.IsAbs(at) {
		folder = filepath.Join(top, at)
	}
	rel, ok := folderIn(top, folder)
	if !ok {
		return market, "is no folder of this checkout: " + at
	}
	raw, found, err := checkoutFile(checkoutFiles(top), path.Join(rel, marketList))
	if err != nil {
		return market, "has a " + marketList + " that " + err.Error()
	}
	list := members(bomless(raw))
	if !found || list == nil {
		return market, "has no " + marketList + " that reads as a JSON object"
	}
	var plugins []json.RawMessage
	_ = json.Unmarshal(list["plugins"], &plugins)
	base := settingText(members(list["metadata"])["pluginRoot"])
	market = ownMarket{folder: folder, roots: []string{rel}, plugins: map[string]ownPlugin{}}
	if rel == "." {
		market.roots = []string{path.Dir(marketList)}
	}
	for _, listed := range plugins {
		held := members(listed)
		is := "lists the plugin " + settingText(held["name"])
		places, why := pluginPlaces(top, folder, base, held["source"])
		plugin := market.plugins[settingText(held["name"])] // one listed twice may load from either
		plugin.name, plugin.places = settingText(held["name"]), append(plugin.places, places...)
		plugin.runsMain(path.Join(rel, marketList), held["settings"])
		if why != "" {
			return market, is + ", " + why
		}
		if dependsBeyond(held["dependencies"], name) {
			return market, is + ", which depends on a plugin of another marketplace"
		}
		for _, place := range places {
			if rel == "." && place == "." {
				return market, is + ", whose folder is the checkout itself, any file of which its manifest may name"
			}
			manifest, err := plugin.reads(checkoutFiles(top), place)
			if err != nil {
				return market, is + ", whose " + err.Error()
			}
			if dependsBeyond(manifest["dependencies"], name) {
				return market, is + ", which depends on a plugin of another marketplace"
			}
		}
		if market.plugins[plugin.name] = plugin; rel == "." {
			market.roots = append(market.roots, places...)
		}
	}
	return market, ""
}

// folderIn is the directory at, links followed, by its path from top with forward
// slashes, false where it is none or lies outside.
func folderIn(top, at string) (string, bool) {
	real, err := filepath.EvalSymlinks(at)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(top, real)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	info, err := os.Stat(real)
	return filepath.ToSlash(rel), err == nil && info.IsDir()
}

// pluginPlaces is where in the checkout at top a plugin of the marketplace in folder lies
// by its source, from top: nowhere for one on another machine, or a folder that is not
// there. A path is one that begins with `./`, or any other below the list's own base,
// `metadata.pluginRoot`, which may count for both. EVERY OTHER FORM IS A REFUSAL, though
// Claude Code 2.1.358 loads none of them (measured): a later one could, from anywhere.
func pluginPlaces(top, folder, base string, source json.RawMessage) (places []string, why string) {
	var at string
	if json.Unmarshal(source, &at) != nil {
		if remotePlugin(members(source)) {
			return nil, ""
		}
		return nil, "from what is not known to be a repository, an address or a folder of the marketplace"
	}
	inside := func(p string) bool { return !path.IsAbs(p) && !slices.Contains(strings.Split(p, "/"), "..") }
	here := at == "." || strings.HasPrefix(at, "./")
	if at == "" || !inside(at) || !inside(base) || !here && base == "" {
		return nil, "from " + at + ", which is no path below the marketplace's folder that begins with ./"
	}
	var from []string
	if here {
		from = append(from, folder)
	}
	if base != "" {
		from = append(from, filepath.Join(folder, base))
	}
	for _, dir := range from {
		if _, err := os.Stat(filepath.Join(dir, at)); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		place, ok := folderIn(top, filepath.Join(dir, at))
		if !ok {
			return nil, "from " + at + ", which is no folder of this checkout"
		}
		if !slices.Contains(places, place) {
			places = append(places, place)
		}
	}
	return places, ""
}

// ownerRepo is a repository of github.com's by its short name, and npmPackage a package
// by its name in a registry.
var (
	ownerRepo  = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	npmPackage = regexp.MustCompile(`^(?:@[\w.-]+/)?[\w-][\w.-]*$`)
)

// remotePlugin reports whether a plugin's source is on another machine, whose release a
// checkout's branch does not change.
func remotePlugin(source map[string]json.RawMessage) bool {
	url := settingText(source["url"])
	switch settingText(source["source"]) {
	case "github":
		return true
	case "git", "url":
		return remoteURL.MatchString(url)
	case "git-subdir":
		return remoteURL.MatchString(url) || ownerRepo.MatchString(url)
	case "npm":
		return npmPackage.MatchString(settingText(source["package"]))
	}
	return false
}

// dependsBeyond reports whether a plugin's dependencies name one of another marketplace
// than market, by `<plugin>@<marketplace>` or an object's `marketplace`: Claude Code
// would load that one with it, from a folder nothing here has looked at.
func dependsBeyond(dependencies json.RawMessage, market string) bool {
	var each []json.RawMessage
	_ = json.Unmarshal(dependencies, &each)
	return slices.ContainsFunc(each, func(raw json.RawMessage) bool {
		var name string
		if json.Unmarshal(raw, &name) == nil {
			_, from, named := strings.Cut(name, "@")
			return named && from != market
		}
		from, named := members(raw)["marketplace"]
		return named && settingText(from) != market
	})
}

// claudeMarkets is why a run does not start in a checkout for the marketplaces its
// settings add by a folder, "" for none: one no digest covers, or one that what else the
// box knows by that name may stand in for.
func (rc *launchRepoConfig) claudeMarkets(own ownPlugins) (file, what string) {
	if own.refused != nil {
		return own.refused.file, own.refused.why
	}
	known := rc.markets
	for _, name := range slices.Sorted(maps.Keys(own.markets)) {
		switch {
		case known == nil || known.unread:
			what = "and which ones the box knows already could not be read"
		case known.seeded:
			what = "which one of CLAUDE_CODE_PLUGIN_SEED_DIR may stand in for"
		case slices.Contains(known.managed, name):
			what = "which the one of that name that the machine's settings add may stand in for"
		default:
			continue
		}
		return own.markets[name].file, "adds the marketplace " + name + " by a folder of its own, " + what
	}
	return "", ""
}

// claudeMarketEntry is a marketplace's entry in Claude Code's own list, `path` and then
// the time put in, WHOLE as 2.1.358 writes it for a folder: without its `lastUpdated`
// that release read no marketplace at all, in this run or the next (measured). The daily
// check holds it to what a home it has not touched gets (internal/harnesscheck).
const claudeMarketEntry = `{"source":{"source":"directory","path":%[1]s},"installLocation":%[1]s,"lastUpdated":%[2]s}`

// claudeMarketTime is the layout of that time, in UTC.
const claudeMarketTime = "2006-01-02T15:04:05.000Z"

// listMarkets puts each marketplace of own into the list Claude Code keeps of those the
// home under getenv knows, in the place of one that names another folder: LEFT TO CLAUDE
// CODE, a run would load the old folder's plugins and only the next one the checkout's,
// and none at all in a home that is new, for a path relative to the checkout (measured on
// 2.1.358). One that names the folder already stays as it is, and so do all others. A list
// outside the home is another's, and is not written.
func (rc *launchRepoConfig) listMarkets(own ownPlugins, getenv func(string) string) error {
	if len(own.markets) == 0 {
		return nil
	}
	home, err := filepath.EvalSymlinks(getenv("HOME"))
	if err != nil {
		return err
	}
	for _, folder := range rc.markets.folders {
		dir, derr := madeUnder(home, folder)
		if derr != nil {
			return derr
		}
		file, ferr := linkEnd(filepath.Join(dir, "known_marketplaces.json"))
		if ferr != nil {
			return ferr
		}
		if !within(home, file) {
			return fmt.Errorf("%s is outside the home", file)
		}
		if err = editState(file, func(raw []byte) ([]byte, error) { return marketsListed(raw, own.markets, time.Now()) }); err != nil {
			return err
		}
	}
	return nil
}

// madeUnder is the directory dir, links followed, made with those above it where there is
// none; an error for one outside home, of which nothing is made.
func madeUnder(home, dir string) (string, error) {
	if above := filepath.Dir(dir); above != dir {
		if _, err := os.Stat(above); errors.Is(err, fs.ErrNotExist) {
			made, err := madeUnder(home, above)
			if err != nil {
				return "", err
			}
			dir = filepath.Join(made, filepath.Base(dir))
		}
	}
	real, err := linkEnd(dir)
	if err != nil {
		return "", err
	}
	if !within(home, real) {
		return "", fmt.Errorf("%s is outside the home", real)
	}
	if err = os.Mkdir(real, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return real, nil
}

// marketsListed is the list raw with an entry for each of markets, nil where it has them
// all. Every other entry keeps its bytes.
func marketsListed(raw []byte, markets map[string]ownMarket, now time.Time) ([]byte, error) {
	if raw = bomless(raw); len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte("{}")
	}
	list, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	changed := false
	for _, name := range slices.Sorted(maps.Keys(markets)) {
		folder, at := markets[name].folder, lastMember(list, name)
		if at >= 0 && namesFolder(list[at].value, folder) {
			continue
		}
		where, _ := json.Marshal(folder) // text always marshals
		when, _ := json.Marshal(now.UTC().Format(claudeMarketTime))
		entry := jsonMember{key: name, value: fmt.Appendf(nil, claudeMarketEntry, where, when)}
		if changed = true; at < 0 {
			list = append(list, entry)
		} else {
			list[at] = entry
		}
	}
	if !changed {
		return nil, nil
	}
	return joinMembers(list), nil
}

// namesFolder reports whether a marketplace's entry names folder, BY THE FOLDER ITSELF
// (its device and inode), never by the text: a link to it is no other one, nor is
// another case of its name where the disk takes either.
func namesFolder(entry json.RawMessage, folder string) bool {
	is, err := os.Stat(folder)
	if err != nil {
		return false
	}
	held := members(entry)
	for _, at := range []json.RawMessage{held["installLocation"], members(held["source"])["path"]} {
		named := settingText(at)
		info, err := os.Stat(named)
		if err != nil || !filepath.IsAbs(named) || !os.SameFile(is, info) {
			return false
		}
	}
	return true
}

// startedPlugin is one of the plugins a Claude Code run's init event lists.
type startedPlugin struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Source string `json:"source"`
}

// strayPlugins holds the plugins a run started in own's checkout with, started, to what
// its digest covers: stray is the first loaded from another place than it should be, ""
// for none, and missing each one the checkout switches on from a folder of its own that
// is not among them. BY WHERE IT WAS LOADED FROM, so whatever put another folder in the
// place of the one that was digested ends the run: a second run in the same home, or a
// release that takes plugins from elsewhere. A plugin whose place is not stated as a path
// is no verdict (`builtin`; or all, on a release that states none).
func (rc *launchRepoConfig) strayPlugins(own ownPlugins, started []startedPlugin) (stray string, missing []string) {
	roots, err := repoconfig.AllRoots(rc.Harness, own.roots...)
	if err != nil || own.top == "" {
		return "the folders of plugins of the checkout it started in cannot be told any more", nil
	}
	on := own.switchedOn()
	covered := func(p startedPlugin) bool {
		at := p.Path
		if end, eerr := filepath.EvalSymlinks(at); eerr == nil {
			at = end
		}
		if within(own.top, at) {
			rel, rerr := filepath.Rel(own.top, at)
			return rerr == nil && repoconfig.UnderRoots(roots, filepath.ToSlash(rel))
		}
		_, market, _ := strings.Cut(p.Source, "@")
		if _, ours := own.markets[market]; ours {
			return false
		}
		return !slices.Contains(on, p.Source) || slices.Contains(claudeOwnSources, market) ||
			slices.ContainsFunc(rc.markets.places(), func(dir string) bool { return within(dir, at) })
	}
	var seen []string
	for _, p := range started {
		seen = append(seen, p.Source)
		if stray == "" && filepath.IsAbs(p.Path) && !covered(p) {
			stray = "it loaded the plugin " + p.Source + " from " + p.Path + ", which is no folder the trusted config of the " +
				"checkout it starts in covers"
		}
	}
	for _, plugin := range on {
		_, market, _ := strings.Cut(plugin, "@")
		if from, ours := own.markets[market]; ours && !slices.Contains(seen, plugin) {
			missing = append(missing, "the plugin "+plugin+", which the repository's "+from.file+" switches on, is not among those "+
				"Claude Code started with: it was expected from "+from.folder)
		}
	}
	return stray, missing
}

// claudeOwnSources are what stands for a marketplace in the source of a plugin of none:
// one of a `--plugin-dir`, of Claude Code itself or of a skill's folder.
var claudeOwnSources = []string{"inline", "builtin", "skills-dir"}

// switchedOn is the plugins the checkout's settings switch on, sorted, the later file's
// word counting.
func (own ownPlugins) switchedOn() []string {
	on := map[string]bool{}
	for _, file := range claudeSettingsFiles {
		settings, _ := claudeSettings(checkoutFiles(own.top), file)
		for plugin, value := range members(settings["enabledPlugins"]) {
			on[plugin] = string(value) != "false"
		}
	}
	maps.DeleteFunc(on, func(_ string, is bool) bool { return !is })
	return slices.Sorted(maps.Keys(on))
}

// maxClaudeInit is the most bytes of an init event's line read here: it names every tool,
// command, agent and plugin of the run, some tens of kilobytes at the most measured.
const maxClaudeInit = 8 << 20

// runClaudePlugins judges, for a run that started in a checkout, the init event its input
// holds ([launchRepoConfig.strayPlugins]): it prints why the run is to end, nothing for
// one that goes on, and says each plugin that is missing. An event that is none or does not
// read is no verdict, as for the script's other look at it (executor's claudeGuard).
func runClaudePlugins(_ context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxClaudeInit))
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the run's init event: %v\n", err)
		return exitError
	}
	var event struct {
		Subtype string          `json:"subtype"`
		Plugins []startedPlugin `json:"plugins"`
	}
	if json.Unmarshal(raw, &event) != nil || event.Subtype != "init" || event.Plugins == nil {
		return exitDone
	}
	c, dir, err := startedIn(f.config)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the plugins the run started with: %v\n", err)
		return exitError
	}
	if dir == "" {
		return exitDone
	}
	c.RepoConfig.markets = c.RepoConfig.readHomeMarkets(getenv)
	stray, missing := c.RepoConfig.strayPlugins(claudePlugins(dir), event.Plugins)
	for _, line := range missing {
		fmt.Fprintln(stderr, "crewlet: "+line)
	}
	if stray != "" {
		fmt.Fprintln(stdout, stray)
	}
	return exitDone
}
