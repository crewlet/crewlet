package main

import (
	"cmp"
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
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/claudesettings"
	"github.com/crewlet/crewlet/internal/jsonobject"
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
	remote       []string // those of its plugins that are on another machine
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
		added := claudesettings.Members(settings["extraKnownMarketplaces"])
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
	source := claudesettings.Members(claudesettings.Members(entry)["source"])
	at := claudesettings.Text(source["path"])
	if claudesettings.Text(source["source"]) != "directory" || at == "" {
		return market, "is not known to be a repository, an address or a folder of this checkout"
	}
	// CLEANED AS TEXT, `x/..` GONE THOUGH x IS A LINK, as Claude Code reads a path (measured
	// on 2.1.358): the kernel would go by the link, to another folder.
	folder := filepath.Clean(at)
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
	list := claudesettings.Members(bomless(raw))
	if !found || list == nil {
		return market, "has no " + marketList + " that reads as a JSON object"
	}
	if is := claudesettings.Text(list["name"]); is != name {
		return market, fmt.Sprintf("calls itself %q in its %s, the name Claude Code would know it by: give both one name", is, marketList)
	}
	var plugins []json.RawMessage
	_ = json.Unmarshal(list["plugins"], &plugins)
	var below []string
	base := claudesettings.Text(claudesettings.Members(list["metadata"])["pluginRoot"])
	market = ownMarket{folder: folder, roots: []string{rel}, plugins: map[string]ownPlugin{}}
	if rel == "." {
		market.roots = []string{path.Dir(marketList)}
	}
	for _, listed := range plugins {
		held := claudesettings.Members(listed)
		is := "lists the plugin " + claudesettings.Text(held["name"])
		places, why := pluginPlaces(top, folder, base, held["source"])
		plugin := market.plugins[claudesettings.Text(held["name"])] // one listed twice may load from either
		plugin.name, plugin.places = claudesettings.Text(held["name"]), append(plugin.places, places...)
		plugin.runsMain(path.Join(rel, marketList), held["settings"])
		if why != "" {
			return market, is + ", " + why
		}
		if claudesettings.Members(held["source"]) != nil {
			market.remote = append(market.remote, plugin.name)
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
			below = append(below, places...)
		}
	}
	market.roots = append(market.roots, fewRoots(market.roots, below)...)
	return market, ""
}

// fewRoots is the folders of plugins places, or, where a trust names no such number of them
// beside roots, the folders they lie in, one directly in the checkout by itself: that
// covers more, and so never less than what loads.
func fewRoots(roots, places []string) []string {
	if _, err := repoconfig.AllRoots(repoconfig.ClaudeCode, slices.Concat(roots, places)...); !errors.Is(err, repoconfig.ErrTooLarge) {
		return places
	}
	var in []string
	for _, place := range places {
		if dir := path.Dir(place); dir != "." {
			place = dir
		}
		in = append(in, place)
	}
	return in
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
		if remotePlugin(claudesettings.Members(source)) {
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
	url := claudesettings.Text(source["url"])
	switch claudesettings.Text(source["source"]) {
	case "github":
		return true
	case "git", "url":
		return remoteURL.MatchString(url)
	case "git-subdir":
		return remoteURL.MatchString(url) || ownerRepo.MatchString(url)
	case "npm":
		return npmPackage.MatchString(claudesettings.Text(source["package"]))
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
		from, named := claudesettings.Members(raw)["marketplace"]
		return named && claudesettings.Text(from) != market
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
// outside the home is another's, and is not written: one a link leads to, and one on a disk
// mounted into it, which other boxes may share, each with a record of its own.
//
// FOR THE RUN ALONE, as the folder's trust is: added is what it put in, on record at
// rc.TrustAdded before it was, and gone again on an error. Left there, a run that nothing
// judged would load the folder too, for a home that switches on a plugin of that name.
// judged is what the look at the plugins the run starts with goes by ([judgedPlugins]).
func (rc *launchRepoConfig) listMarkets(own ownPlugins, stale error, getenv func(string) string) (added claudeAdded, judged []byte, err error) {
	if judged, err = json.Marshal(own.judged()); err != nil || len(own.markets) == 0 {
		return added, judged, err
	}
	if stale != nil {
		return added, nil, fmt.Errorf("what an earlier run put there is still in: %w", stale)
	}
	home, err := filepath.EvalSymlinks(getenv("HOME"))
	for _, folder := range rc.markets.folders {
		if err == nil {
			err = rc.listIn(home, folder, own.markets, &added)
		}
	}
	if err != nil {
		_, undone := distrustStart(rc.TrustAdded, io.Discard)
		return claudeAdded{}, nil, errors.Join(err, undone)
	}
	return added, judged, nil
}

// listIn is [launchRepoConfig.listMarkets] for the list of one plugin folder of home's.
func (rc *launchRepoConfig) listIn(home, folder string, markets map[string]ownMarket, added *claudeAdded) error {
	dir, err := madeUnder(home, folder)
	if err != nil {
		return err
	}
	file, err := linkEnd(filepath.Join(dir, "known_marketplaces.json"))
	if err != nil {
		return err
	}
	if !within(home, file) {
		return fmt.Errorf("%s is outside the home", file)
	}
	if one, err := sameDisk(home, filepath.Dir(file)); err != nil || !one {
		return cmp.Or(err, fmt.Errorf("%s is on another disk than the home, which other boxes may share", file))
	}
	return editState(file, func(raw []byte) ([]byte, error) {
		next, put, err := marketsListed(raw, markets, time.Now())
		if err != nil || len(put) == 0 {
			return nil, err
		}
		for _, m := range put {
			m.List = file
			added.Markets = append(added.Markets, m)
		}
		return next, added.write(rc.TrustAdded)
	})
}

// sameDisk reports whether the directories a and b are on one file system.
func sameDisk(a, b string) (bool, error) {
	var on [2]syscall.Stat_t
	for i, dir := range []string{a, b} {
		if err := syscall.Stat(dir, &on[i]); err != nil {
			return false, &fs.PathError{Op: "stat", Path: dir, Err: err}
		}
	}
	return on[0].Dev == on[1].Dev, nil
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

// marketsListed is the list raw with an entry for each of markets, and those it put in,
// none where it has them all. Every other entry keeps its value's bytes.
func marketsListed(raw []byte, markets map[string]ownMarket, now time.Time) ([]byte, []addedMarket, error) {
	list, err := marketMembers(raw)
	if err != nil {
		return nil, nil, err
	}
	var put []addedMarket
	for _, name := range slices.Sorted(maps.Keys(markets)) {
		folder, at := markets[name].folder, jsonobject.Last(list, name)
		if at >= 0 && namesFolder(list[at].Value, folder) {
			continue
		}
		where, _ := json.Marshal(folder) // text always marshals
		when, _ := json.Marshal(now.UTC().Format(claudeMarketTime))
		entry := jsonobject.Member{Key: name, Value: fmt.Appendf(nil, claudeMarketEntry, where, when)}
		added := addedMarket{Name: name, Folder: folder}
		if at < 0 {
			list = append(list, entry)
		} else {
			added.Was, list[at] = list[at].Value, entry
		}
		put = append(put, added)
	}
	return jsonobject.Join(list), put, nil
}

// marketUnlisted is the list raw with the entry before m's back in its place, or without
// m's where there was none; nil where that name's is no longer the one m put in, which is
// then somebody else's word.
func marketUnlisted(raw []byte, m addedMarket) ([]byte, error) {
	list, err := marketMembers(raw)
	if err != nil {
		return nil, err
	}
	at := jsonobject.Last(list, m.Name)
	if at < 0 || slices.ContainsFunc(entryFolders(list[at].Value), func(in string) bool { return in != m.Folder }) {
		return nil, nil
	}
	if m.Was == nil {
		list = slices.Delete(list, at, at+1)
	} else {
		list[at].Value = m.Was
	}
	return jsonobject.Join(list), nil
}

// marketMembers is the entries of a list of marketplaces, none of one that is blank.
func marketMembers(raw []byte) ([]jsonobject.Member, error) {
	if raw = bomless(raw); len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	return jsonobject.Members(raw)
}

// entryFolders is where a marketplace's entry says it lies: where it was put, and what it
// was added by, "" for one of no folder.
func entryFolders(entry json.RawMessage) []string {
	held := claudesettings.Members(entry)
	return []string{claudesettings.Text(held["installLocation"]), claudesettings.Text(claudesettings.Members(held["source"])["path"])}
}

// namesFolder reports whether a marketplace's entry names folder, BY THE FOLDER ITSELF
// (its device and inode), never by the text: a link to it is no other one, nor is
// another case of its name where the disk takes either.
func namesFolder(entry json.RawMessage, folder string) bool {
	is, err := os.Stat(folder)
	if err != nil {
		return false
	}
	for _, at := range entryFolders(entry) {
		info, err := os.Stat(filepath.Clean(at)) // as Claude Code reads one ([claudeFolder])
		if err != nil || !filepath.IsAbs(at) || !os.SameFile(is, info) {
			return false
		}
	}
	return true
}

// judgedPlugins is what a start judged of its checkout's plugins, which the look at those
// the run started with goes by: THE CHECKOUT AS IT IS BY THEN is no measure, since a hook
// of the start, or a switch of branches, may have changed its settings already.
type judgedPlugins struct {
	Top     string                  `json:"top"`
	Roots   []string                `json:"roots,omitempty"`
	On      []string                `json:"on,omitempty"`
	Markets map[string]judgedMarket `json:"markets,omitempty"`
}

// judgedMarket is an [ownMarket] of them.
type judgedMarket struct {
	File   string   `json:"file"`
	Folder string   `json:"folder"`
	Remote []string `json:"remote,omitempty"`
}

// judged is own as a start keeps it.
func (own ownPlugins) judged() judgedPlugins {
	j := judgedPlugins{Top: own.top, Roots: own.roots, On: own.switchedOn(), Markets: map[string]judgedMarket{}}
	for name, m := range own.markets {
		j.Markets[name] = judgedMarket{File: m.file, Folder: m.folder, Remote: m.remote}
	}
	return j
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
func (rc *launchRepoConfig) strayPlugins(own judgedPlugins, started []startedPlugin) (stray string, missing []string) {
	roots, err := repoconfig.AllRoots(rc.Harness, own.Roots...)
	if err != nil || own.Top == "" {
		return "the folders of plugins of the checkout it started in cannot be told any more", nil
	}
	installed := func(at string) bool {
		return slices.ContainsFunc(rc.markets.places(), func(dir string) bool { return within(dir, at) })
	}
	covered := func(p startedPlugin) bool {
		at := p.Path
		if end, eerr := filepath.EvalSymlinks(at); eerr == nil {
			at = end
		}
		if within(own.Top, at) {
			rel, rerr := filepath.Rel(own.Top, at)
			return rerr == nil && repoconfig.UnderRoots(roots, filepath.ToSlash(rel))
		}
		_, market, _ := strings.Cut(p.Source, "@")
		if m, ours := own.Markets[market]; ours {
			return slices.Contains(m.Remote, p.Name) && installed(at)
		}
		return !slices.Contains(own.On, p.Source) || slices.Contains(claudeOwnSources, market) || installed(at)
	}
	var seen []string
	for _, p := range started {
		seen = append(seen, p.Source)
		if stray == "" && filepath.IsAbs(p.Path) && !covered(p) {
			stray = fmt.Sprintf("it loaded the plugin %q from %q, which is no folder the trusted config of the checkout it starts in covers",
				p.Source, p.Path)
		}
	}
	for _, plugin := range own.On {
		name, market, _ := strings.Cut(plugin, "@")
		if m, ours := own.Markets[market]; ours && !slices.Contains(seen, plugin) {
			expected := fmt.Sprintf("it was expected from %q", m.Folder)
			if slices.Contains(m.Remote, name) {
				expected = "it is on another machine, and was not installed"
			}
			missing = append(missing, fmt.Sprintf("the plugin %q, which the repository's %s switches on, is not among those Claude Code "+
				"started with: %s", plugin, m.File, expected))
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
		for plugin, value := range claudesettings.Members(settings["enabledPlugins"]) {
			on[plugin] = string(value) != "false"
		}
	}
	maps.DeleteFunc(on, func(_ string, is bool) bool { return !is })
	return slices.Sorted(maps.Keys(on))
}

// claudePluginsWait is how long the look at the plugins of a run's start takes at most:
// longer than any measured by far, and the script waits for it.
const claudePluginsWait = 20 * time.Second

// claudePluginsKept is what the look prints of plugins it found no fault with. ANYTHING
// ELSE ENDS THE RUN, nothing at all among it: a look that failed has not seen them.
const claudePluginsKept = "kept"

// runClaudePlugins judges, for a run that started in a checkout, the init event of the
// stream at -stream ([launchRepoConfig.strayPlugins]): it prints [claudePluginsKept], or
// why the run is to end, and says each plugin that is missing, or that the event names none
// at all, as one of a later release might.
func runClaudePlugins(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	limit := time.AfterFunc(claudePluginsWait, func() { os.Exit(exitError) })
	defer limit.Stop()
	stray, err := startedPlugins(f, stderr, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the plugins the run started with: %v\n", err)
		return exitError
	}
	fmt.Fprintln(stdout, cmp.Or(stray, claudePluginsKept))
	return exitDone
}

// startedPlugins is [runClaudePlugins], stray for why the run is to end.
func startedPlugins(f flags, stderr io.Writer, getenv func(string) string) (stray string, err error) {
	c, dir, err := startedIn(f.config)
	if err != nil || dir == "" {
		return "", err
	}
	raw, err := readBounded(filepath.Join(c.State, startPluginsFile), maxClaudeSettings)
	if err != nil {
		return "", err
	}
	var own judgedPlugins
	if err = json.Unmarshal(raw, &own); err != nil {
		return "", err
	}
	line, _, err := claudeInitEvent(f.stream)
	if err != nil {
		return "", err
	}
	var event struct {
		Plugins []startedPlugin `json:"plugins"`
	}
	if line != nil {
		if err = json.Unmarshal(line, &event); err != nil {
			return "", err
		}
	}
	if event.Plugins == nil {
		fmt.Fprintln(stderr, "crewlet: the run could not tell which plugins Claude Code started with: its stream's init event names none")
		return "", nil
	}
	c.RepoConfig.readRun(getenv)
	stray, missing := c.RepoConfig.strayPlugins(own, event.Plugins)
	for _, line := range missing {
		fmt.Fprintln(stderr, "crewlet: "+line)
	}
	return stray, nil
}
