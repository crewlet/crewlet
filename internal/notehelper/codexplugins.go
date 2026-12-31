package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// THE CODEX PLUGINS STEP (codex-plugins): run once by a Codex run's script before anything of the
// run's starts, where its settings switch plugins on. It has Codex fetch each that is not in the
// box and bring the marketplaces they come from up to date. LEFT TO ITSELF CODEX DOES BOTH BESIDE
// THE RUN: its first requests go without what is still being fetched, a plugin that changed has its
// folder replaced under the run and its changed hooks stop without a word, and a marketplace whose
// sign-in is in git's own variables never comes, since Codex keeps those from the git it starts by
// itself (0.180.0, measured, and read in its source).
//
// CODEX'S OWN COMMANDS DO THE WORK, each marketplace's in a home of its own ([pluginStep.linked]):
// `plugin add` writes the settings file of its home, which is the run's while a run is starting,
// and one marketplace's fault is then no other's. Codex's OWN marketplace no command fetches, only
// a server as it starts ([pluginStep.syncOwn]).

// pluginsConfig is what -config names for codex-plugins: the box's Codex home, a directory of the
// run's for the commands' homes, the variable an API key is in, how long fetching may take in all,
// in seconds, where a plugin is missing and where none is, how long past Codex's own limits for it a
// tool server that a plugin requires is waited for, and the marketplaces of the plugins that are on.
type pluginsConfig struct {
	Home    string         `json:"home"`
	Dir     string         `json:"dir"`
	KeyEnv  string         `json:"key_env"`
	Fetch   int            `json:"fetch_seconds"`
	Refresh int            `json:"refresh_seconds"`
	Spare   int            `json:"server_spare_seconds"`
	Markets []pluginMarket `json:"markets"`
}

// pluginMarket is one of them: whether git fetches it, the settings that add it and switch its
// plugins on, and nothing beside, and those plugins.
type pluginMarket struct {
	Name    string           `json:"name"`
	Git     bool             `json:"git"`
	Config  string           `json:"config"`
	Plugins []switchedPlugin `json:"plugins"`
}

// maxPluginsConfig bounds that file: a seat's settings, which it holds a part of, are less.
const maxPluginsConfig = 1 << 20

// codexPluginsEvent is the type of the line that says how it went.
const codexPluginsEvent = "crewlet.codex_plugins"

// codexPluginsLine is that line: the marketplaces that are up to date, of which Codex may say
// beside the run that it could not update them, the plugins that are not there, and the tool servers
// of plugins that the run goes without.
type codexPluginsLine struct {
	Type    string          `json:"type"`
	Fetched []string        `json:"fetched,omitempty"`
	Missing []missingPlugin `json:"missing,omitempty"`
	Without []withoutServer `json:"without,omitempty"`
}

// missingPlugin is one of those: the file that switches it on, why it is not there, in Codex's
// words, and its marketplace where it is that one that could not be fetched. Of one that is stale the
// box has a copy still, which the run goes without.
type missingPlugin struct {
	Plugin string `json:"plugin"`
	By     string `json:"by"`
	Market string `json:"market,omitempty"`
	Why    string `json:"why"`
	stale  bool
}

// withoutServer is one of those servers: its plugin, the file that switches that on, and why the
// server did not start ([codexServerWhy]), for which it was waited for wait.
type withoutServer struct {
	Plugin string `json:"plugin"`
	By     string `json:"by"`
	Server string `json:"server"`
	Why    string `json:"why"`
	wait   time.Duration
}

// codexOwnMarket is Codex's own marketplace, as a run that is signed in to no account knows it.
const codexOwnMarket = "openai-api-curated"

// codexAccountMarkets are the marketplaces of a ChatGPT account, whose plugins Codex fetches for a
// run signed in to one, beside it: no command and no step before a run has them (0.180.0's
// plugin-materialization/src/remote.rs and core-plugins/src/lib.rs).
var codexAccountMarkets = map[string]bool{"openai-curated": true, "openai-curated-remote": true,
	"created-by-me-remote": true, "workspace-directory": true, "workspace-shared-with-me": true,
	"workspace-shared-with-me-private": true, "workspace-shared-with-me-unlisted": true, "codex-curated": true}

const (
	// pluginMarketsAtOnce is how many marketplaces are fetched side by side: a command of Codex's
	// and its git hold some 70 MB (measured), beside a harness that has yet to start.
	pluginMarketsAtOnce = 4
	// maxPluginSaid is how much of what a command says is kept, its end, and maxPluginWhy how much
	// of a reason goes on into the run's stream.
	maxPluginSaid, maxPluginWhy = 64 << 10, 1 << 10
	// pluginEndGrace is what git has, asked to end, to take its unfinished files away, and
	// pluginEndWait what is then left has to be gone in.
	pluginEndGrace, pluginEndWait = 2 * time.Second, 5 * time.Second
	// maxPluginFile is how much of a plugin's file is read for the servers it declares.
	maxPluginFile = 1 << 20
	// pluginsMark names the variable by which what the step started is found.
	pluginsMark = "CREWLET_CODEX_PLUGINS"
)

// pluginStep is one run of it, by serve, the command line of the run's server.
type pluginStep struct {
	pluginsConfig
	serve []string
	mark  string
	// ownBegins is how long a server that has answered may take to begin fetching its own
	// marketplace, and ownEnds what it has to end in.
	ownBegins, ownEnds time.Duration
}

// runCodexPlugins is codex-plugins: exit 0 with, on stdout, the setting that the run's server is to
// be started with, a line that is empty where there is none, and a line of [codexPluginsEvent] where
// there is anything to say; 1 where its config does not read.
func runCodexPlugins(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	s := pluginStep{serve: f.args, mark: pluginsMark + "=" + newNonce(), ownBegins: 2 * time.Second, ownEnds: 2 * time.Second}
	raw, err := readWhole(f.config, maxPluginsConfig)
	if err == nil {
		err = json.Unmarshal(raw, &s.pluginsConfig)
	}
	if err == nil && (s.Home == "" || s.Dir == "" || s.Fetch <= 0 || s.Refresh <= 0 || s.Spare <= 0) {
		err = errors.New("it names no home, no directory or no bound")
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: reading which plugins the run's settings switch on: %v\n", err)
		return exitError
	}
	line := s.bring(ctx, strings.TrimSpace(getenv(s.KeyEnv)) != "")
	line.Without = s.unstarted(ctx, line.Missing)
	if err = s.end(ctx); err != nil {
		fmt.Fprintf(stderr, "notehelper: ending what Codex left of fetching plugins: %v\n", err)
	}
	_ = os.RemoveAll(s.Dir) // links to what the box keeps, never that itself
	said := []byte(switchedOff(line.Missing, line.Without) + "\n")
	if len(line.Fetched)+len(line.Missing)+len(line.Without) > 0 {
		var event []byte
		event, err = json.Marshal(line)
		said = append(append(said, event...), '\n')
	}
	if err == nil {
		_, err = stdout.Write(said)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: saying which plugins the run has: %v\n", err)
		return exitError
	}
	return exitDone
}

// end ends whatever the step's commands left, found by the mark in its environment: one that is
// ended leaves its git, and a server every git it started, in groups of their own (measured).
// NOTHING OF IT GOES ON BESIDE THE RUN.
func (s *pluginStep) end(ctx context.Context) error {
	left := func() ([]procgroup.Running, error) { return procgroup.WithEnv(s.mark) }
	return procgroup.End(ctx, left, pluginEndGrace, pluginEndWait)
}

// bring is all of it but the end, for a run that signs in with a key where keyed.
func (s *pluginStep) bring(ctx context.Context, keyed bool) codexPluginsLine {
	missing := func(m pluginMarket) bool {
		return slices.ContainsFunc(m.Plugins, func(p switchedPlugin) bool { return !s.there(p.Plugin, "") })
	}
	markets := s.Markets
	own := slices.ContainsFunc(markets, func(m pluginMarket) bool { return m.Name == codexOwnMarket })
	accounts := func(m pluginMarket) bool { return codexAccountMarkets[m.Name] }
	if own || slices.ContainsFunc(markets, func(m pluginMarket) bool { return accounts(m) && missing(m) }) {
		if !keyed && s.account(ctx) {
			own, markets = false, slices.DeleteFunc(slices.Clone(markets), accounts)
		}
	}
	limit := time.Duration(s.Refresh) * time.Second
	if slices.ContainsFunc(markets, missing) {
		limit = time.Duration(s.Fetch) * time.Second
	}
	ctx, over := forAtMost(ctx, limit)
	defer over()
	first := ctx
	if own {
		// THE OTHERS FIRST, IN HALF THE TIME: the server that fetches Codex's own brings every other up
		// to date by itself, and two at one marketplace can leave it without a copy.
		var done context.CancelFunc
		first, done = forAtMost(ctx, limit/2)
		defer done()
	}
	brought := make([]broughtMarket, len(markets))
	slots := make(chan struct{}, pluginMarketsAtOnce)
	var all sync.WaitGroup
	for i, m := range markets {
		if own && m.Name == codexOwnMarket {
			continue
		}
		all.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			brought[i] = s.market(first, i, m)
		})
	}
	all.Wait()
	if own && first.Err() != nil {
		_ = s.end(ctx) // it would go on beside that server; what is left is ended again at the end
	}
	line := codexPluginsLine{Type: codexPluginsEvent}
	for i, m := range markets {
		if own && m.Name == codexOwnMarket {
			brought[i] = s.ownMarket(ctx, i, m)
		}
		if brought[i].fetched {
			line.Fetched = append(line.Fetched, m.Name)
		}
		line.Missing = append(line.Missing, brought[i].missing...)
	}
	return line
}

// forAtMost is ctx for limit from now on, its cause saying so where that has run out.
func forAtMost(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, limit, fmt.Errorf("it took longer than %s", limit))
}

// broughtMarket is how one marketplace came out: whether git found it up to date or brought it so,
// and its plugins that are not there.
type broughtMarket struct {
	fetched bool
	missing []missingPlugin
}

// market brings m, the nth, up to date where git fetches it, which installs its plugins, and has
// what is still not there installed from its copy.
func (s *pluginStep) market(ctx context.Context, n int, m pluginMarket) (out broughtMarket) {
	home, err := s.linked(n, m.Config)
	fault := ""
	switch {
	case err != nil:
		fault = err.Error()
	case m.Git:
		fault = s.plugin(ctx, home, m.Name, "marketplace", "upgrade", "--json", "--", m.Name)
		out.fetched = fault == ""
		if _, err = os.Stat(filepath.Join(s.Home, ".tmp", "marketplaces", m.Name)); err == nil {
			fault = "" // there is a copy, if an older one: what is not there then says why itself
		}
	}
	out.missing = s.add(ctx, home, m, "", fault)
	return out
}

// ownMarket is [pluginStep.market] for Codex's own. Its plugins are installed under the first
// characters of the revision its copy is of, so an older one is seen.
func (s *pluginStep) ownMarket(ctx context.Context, n int, m pluginMarket) (out broughtMarket) {
	home, err := s.linked(n, m.Config)
	if err != nil {
		out.missing = s.add(ctx, home, m, "", err.Error())
		return out
	}
	fault, version := s.syncOwn(ctx), ""
	if sha, err := readBounded(filepath.Join(s.Home, ".tmp", "plugins.sha"), 8); err == nil && len(sha) == 8 {
		fault, version = "", string(sha)
	}
	out.missing = s.add(ctx, home, m, version, fault)
	return out
}

// add has Codex install, from the copy of m, each of its plugins that is not there at version ("" for
// any), in home; where fault says why there is no copy, none. It is those of which there is then no
// version at all.
//
// A FOLDER'S IS THE RUN'S AS IT STANDS THERE NOW, so it is installed each time, and one that Codex can't
// install from there any more is stale: Codex goes by the copy it made of one, whatever has become of the
// folder since (measured, 0.180.0), what a person deleted from the seat's files included.
func (s *pluginStep) add(ctx context.Context, home string, m pluginMarket, version, fault string) (missing []missingPlugin) {
	folder := !m.Git && m.Name != codexOwnMarket && !codexAccountMarkets[m.Name]
	for _, p := range m.Plugins {
		if !folder && s.there(p.Plugin, version) {
			continue
		}
		lost := missingPlugin{Plugin: p.Plugin, By: p.By, Market: m.Name, Why: fault}
		if fault == "" {
			lost.Market, lost.Why = "", s.plugin(ctx, home, "", "add", "--json", "--", p.Plugin)
		}
		lost.stale = s.there(p.Plugin, "")
		if lost.Why != "" && (!lost.stale || folder && fault == "" && ctx.Err() == nil) {
			missing = append(missing, lost)
		}
	}
	return missing
}

// there reports whether the box's Codex has the plugin id, at version where it is not "": it keeps
// each in a folder of its version, and hides what it is still putting there.
func (s *pluginStep) there(id, version string) bool {
	folder, ok := s.folder(id)
	if !ok {
		return false
	}
	versions, _ := os.ReadDir(folder)
	return slices.ContainsFunc(versions, func(v os.DirEntry) bool {
		return !strings.HasPrefix(v.Name(), ".") && (version == "" || v.Name() == version)
	})
}

// folder is where the box's Codex keeps the plugin id, which it parts at its last `@`.
func (s *pluginStep) folder(id string) (string, bool) {
	at := strings.LastIndexByte(id, '@')
	if at < 0 || !filepath.IsLocal(id[at+1:]) || !filepath.IsLocal(id[:at]) {
		return "", false
	}
	return filepath.Join(s.Home, "plugins", "cache", id[at+1:], id[:at]), true
}

// unstarted is each tool server that a plugin of the run's REQUIRES and that does not start. Codex
// starts no session then, whoever's the server, and no setting lifts that from a plugin's, only one
// that switches it off (0.180.0, measured): a plugin that one run installed would end every later
// run of its seat, and none could take it out. ONLY THOSE ARE TRIED, by a server in the box's home:
// Codex goes on without any other. Once is enough: one that is off keeps its name from another
// plugin's (measured). The run has none of what is missing, a stale copy of it included.
func (s *pluginStep) unstarted(ctx context.Context, missing []missingPlugin) []withoutServer {
	var required []withoutServer
	var longest time.Duration
	for _, m := range s.Markets {
		for _, p := range m.Plugins {
			if slices.ContainsFunc(missing, func(lost missingPlugin) bool { return lost.Plugin == p.Plugin }) {
				continue
			}
			limits := s.required(p.Plugin)
			for _, name := range slices.Sorted(maps.Keys(limits)) {
				wait := 2*limits[name] + time.Duration(s.Spare)*time.Second
				longest = max(longest, wait)
				required = append(required, withoutServer{Plugin: p.Plugin, By: p.By, Server: name, wait: wait})
			}
		}
	}
	if len(required) == 0 {
		return nil
	}
	ctx, over := forAtMost(ctx, longest)
	defer over()
	serve := s.serve
	if off := switchedOff(missing, nil); off != "" {
		serve = append(slices.Clone(serve), "-c", off)
	}
	server, err := startSpoken(ctx, serve, func(cmd *exec.Cmd) { cmd.Env = append(os.Environ(), s.mark) })
	if err != nil {
		return nil // nor does the run's own, which says why
	}
	app, err := initialized(ctx, &appServer{conn: server, bound: longest}, nil)
	if err != nil {
		return nil
	}
	defer app.close()
	var all sync.WaitGroup
	for i := range required {
		all.Go(func() { required[i].Why = unstartedWhy(ctx, app, required[i]) })
	}
	all.Wait()
	return slices.DeleteFunc(required, func(r withoutServer) bool { return r.Why == "" })
}

// unstartedWhy is why the server r did not start, by what app says of it, "" where it did, where the
// name is another's, and where Codex doesn't say. TWICE ITS LIMIT IS WHAT ONE THAT STARTS CAN TAKE: for
// the greeting, and again for its tools. Codex itself may be longer over one that doesn't, which it
// starts once more as it lists it (read, 0.180.0).
func unstartedWhy(ctx context.Context, app *appServer, r withoutServer) string {
	ctx, over := forAtMost(ctx, r.wait)
	defer over()
	listed, err := listCodexServer(ctx, app, r.Server)
	if ctx.Err() != nil {
		return silentFor(r.wait)
	}
	if err != nil {
		return ""
	}
	for _, l := range listed {
		if l.PluginID != nil && *l.PluginID == r.Plugin && l.ToolsError != nil {
			return codexServerWhy(*l.ToolsError)
		}
	}
	return ""
}

// codexServerStarts is the limit Codex has for the start of a tool server that names none (0.180.0's
// codex-mcp/src/rmcp_client.rs), and maxServerStarts what a longer one is taken for: past any that
// somebody waits out, and within what a [time.Duration] counts.
const (
	codexServerStarts = 30 * time.Second
	maxServerStarts   = 24 * time.Hour
)

// required is each tool server the plugin id has Codex require, and the limit Codex has for its start,
// by the plugin's files: its manifest declares its servers, or names the file that does, or it is
// `.mcp.json`.
func (s *pluginStep) required(id string) map[string]time.Duration {
	folder, ok := s.folder(id)
	if !ok {
		return nil
	}
	found := map[string]time.Duration{}
	_ = filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(path) != ".json" {
			if err == nil && e.IsDir() && e.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil //nolint:nilerr // what can't be read declares nothing to Codex either
		}
		var declared any
		raw, err := readBounded(path, maxPluginFile)
		if err == nil && bytes.Contains(raw, []byte(`"required"`)) && json.Unmarshal(raw, &declared) == nil {
			requiredIn(declared, found)
		}
		return nil
	})
	return found
}

// requiredIn adds to found each tool server in v that is required, wherever in it their table is: a
// table that starts a program or dials an address.
func requiredIn(v any, found map[string]time.Duration) {
	switch v := v.(type) {
	case map[string]any:
		for name, held := range v {
			if t, ok := held.(map[string]any); ok && t["required"] == true && (t["command"] != nil || t["url"] != nil) {
				limit := codexServerStarts.Seconds()
				if sec, ok := t["startup_timeout_sec"].(float64); ok {
					limit = sec
				} else if ms, ok := t["startup_timeout_ms"].(float64); ok {
					limit = ms / 1000
				}
				limit = min(limit, maxServerStarts.Seconds())
				found[name] = max(found[name], time.Duration(limit*float64(time.Second)))
			}
			requiredIn(held, found)
		}
	case []any:
		for _, held := range v {
			requiredIn(held, found)
		}
	}
}

// switchedOff is the setting that has the run go without what its box has: the stale ones of missing,
// and servers, no plugin of which is among those. "" where there is nothing of either.
func switchedOff(missing []missingPlugin, servers []withoutServer) string {
	off := map[string]string{}
	for _, w := range servers {
		off[w.Plugin] += "," + codexText(w.Server) + "={enabled=false}"
	}
	for id, of := range off {
		off[id] = "mcp_servers={" + of[1:] + "}"
	}
	for _, p := range missing {
		if p.stale {
			off[p.Plugin] = "enabled=false"
		}
	}
	if len(off) == 0 {
		return ""
	}
	var plugins []string
	for _, id := range slices.Sorted(maps.Keys(off)) {
		plugins = append(plugins, codexText(id)+"={"+off[id]+"}")
	}
	return "plugins={" + strings.Join(plugins, ",") + "}"
}

// linked is a home for the commands of the nth marketplace: settings is all it is set to, and what
// Codex fetches there is the box's, whose variables (`.env`) it goes by.
func (s *pluginStep) linked(n int, settings string) (string, error) {
	home := filepath.Join(s.Dir, strconv.Itoa(n))
	err := os.MkdirAll(home, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(settings), 0o600)
	}
	for _, name := range []string{"plugins", ".tmp"} {
		if err == nil {
			err = os.MkdirAll(filepath.Join(s.Home, name), 0o700)
		}
	}
	for _, name := range []string{"plugins", ".tmp", ".env"} {
		held := filepath.Join(s.Home, name)
		if _, none := os.Stat(held); err == nil && none == nil {
			err = os.Symlink(held, filepath.Join(home, name))
		}
	}
	return home, err
}

// plugin runs one of Codex's plugin commands in home, and is why it failed, "" where it did not:
// market is the marketplace it is to bring up to date, for its words to be found by.
func (s *pluginStep) plugin(ctx context.Context, home, market string, args ...string) string {
	said, err := s.command(ctx, []string{"CODEX_HOME=" + home}, append([]string{"plugin"}, args...)...)
	switch {
	case err == nil:
		return ""
	case ctx.Err() != nil:
		return context.Cause(ctx).Error()
	}
	return codexFault(said, market, err)
}

// command runs Codex with args, env over the run's own environment, and is what it said on stderr.
func (s *pluginStep) command(ctx context.Context, env []string, args ...string) (string, error) {
	var said lastSaid
	cmd := exec.CommandContext(ctx, s.serve[0], args...) //nolint:gosec // the box's own Codex, by the runner's arguments
	cmd.Env = append(append(os.Environ(), env...), s.mark)
	cmd.Stderr, cmd.WaitDelay = &said, time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // done, its stderr held open by what it left
	}
	return said.String(), err
}

// account reports whether the run is signed in to an account of ChatGPT's, by what Codex says of it.
func (s *pluginStep) account(ctx context.Context) bool {
	ctx, over := forAtMost(ctx, time.Duration(s.Refresh)*time.Second)
	defer over()
	said, err := s.command(ctx, nil, "login", "status")
	return err == nil && (strings.Contains(said, "ChatGPT") || strings.Contains(said, "access token"))
}

// syncOwn has Codex bring its own marketplace up to date: a server in the box's home does as it
// starts, holding a lock until it is through (measured on 0.180.0), and is then ended. It is why
// that failed, in Codex's words, "" where it did not.
//
// SIGNED IN TO NO ACCOUNT, so ending it early costs no sign-in it could be renewing
// ([codexSpokenEnds]).
func (s *pluginStep) syncOwn(ctx context.Context) string {
	var said lastSaid
	server, err := startSpoken(ctx, s.serve, func(cmd *exec.Cmd) {
		cmd.Env = append(os.Environ(), "RUST_LOG=codex_core_plugins=warn", "LOG_FORMAT=json", s.mark)
		cmd.Stderr, cmd.WaitDelay = &said, s.ownEnds
	})
	if err != nil {
		return err.Error()
	}
	watching, done := context.WithCancel(ctx)
	defer done()
	held, freed := watchLock(watching, filepath.Join(s.Home, ".tmp", "plugins.sync.lock"))
	app, err := initialized(ctx, &appServer{conn: server, bound: time.Duration(s.Fetch) * time.Second}, nil)
	if err == nil {
		select {
		case <-held:
			select {
			case <-freed:
			case <-ctx.Done():
			}
		case <-time.After(s.ownBegins):
		case <-ctx.Done():
		}
		app.close()
	}
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx).Error()
	case err != nil:
		return codexFault(said.String(), "", server.ended(err))
	}
	return codexOwnFault(said.String())
}

// watchLock is closed as the lock at path is first seen held, and then as it is seen free again, for
// as long as ctx lasts. A LOOK COSTS ITS HOLDER NOTHING: Codex waits for the lock, where a taker that
// does not could be turned away by one.
func watchLock(ctx context.Context, path string) (held, freed <-chan struct{}) {
	begun, over := make(chan struct{}), make(chan struct{})
	go func() {
		look := time.NewTicker(20 * time.Millisecond)
		defer look.Stop()
		for seen := false; ; {
			switch now, _ := flock.Held(path); { // one that can't be looked at reads as free
			case now && !seen:
				seen = true
				close(begun)
			case seen && !now:
				close(over)
				return
			}
			select {
			case <-look.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	return begun, over
}

// codexOwnFault is why Codex could not bring its own marketplace up to date, by its server's log,
// a JSON record a line; "" where it says nothing of it.
func codexOwnFault(log string) string {
	for l := range strings.Lines(log) {
		var record struct {
			Fields struct {
				Message string `json:"message"`
			} `json:"fields"`
		}
		if json.Unmarshal([]byte(l), &record) != nil {
			continue
		}
		if _, why, ok := strings.Cut(record.Fields.Message, "failed to sync curated plugins repo: "); ok {
			return codexReason(why)
		}
	}
	return ""
}

// codexFault is why a command of Codex's failed with err, by what it said: what it says of the
// marketplace it was to bring up to date, else its error and what caused it, once where both are the
// same words, else all of it.
func codexFault(said, market string, err error) string {
	why := said
	if _, rest, ok := strings.Cut(said, "Failed to upgrade marketplace `"+market+"`: "); ok {
		why, _, _ = strings.Cut(rest, "\nError: ")
	} else if _, rest, ok := strings.Cut("\n"+said, "\nError: "); ok {
		why = rest
		if what, cause, _ := strings.Cut(rest, "\nCaused by:\n"); strings.TrimSpace(cause) == strings.TrimSpace(what) {
			why = what
		}
	}
	return cmp.Or(codexReason(why), err.Error())
}

// codexReason is why, Codex's words, on one line and within [maxPluginWhy]. OF A GIT THAT FAILED WHAT
// GIT SAYS COMES FIRST: a note shows the beginning, which is Codex's account of the command.
func codexReason(why string) string {
	if _, status, ok := strings.Cut(why, " failed with status exit status: "); ok {
		if _, git, ok := strings.Cut(status, ": "); ok && strings.TrimSpace(git) != "" {
			why = git
		}
	}
	return openingWords(strings.Join(strings.Fields(why), " "), maxPluginWhy)
}

// lastSaid is the last [maxPluginSaid] bytes written to it, from a line's beginning.
type lastSaid struct {
	held []byte
	cut  bool
}

func (s *lastSaid) Write(p []byte) (int, error) {
	s.held = append(s.held, p...)
	if over := len(s.held) - maxPluginSaid; over > 0 {
		s.held, s.cut = bytes.Clone(s.held[over:]), true
	}
	return len(p), nil
}

// String is what was said. The line the bound cut is left out: half a secret is not known for one.
func (s *lastSaid) String() string {
	if !s.cut {
		return string(s.held)
	}
	_, whole, _ := strings.Cut(string(s.held), "\n")
	return whole
}
