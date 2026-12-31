package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/claudesettings"
)

// WHAT THE SETTINGS OF A CLAUDE CODE RUN SAY OF PLUGINS, read as it starts, wherever that is.
//
// NO PLUGIN DECIDES WHICH AGENT THE RUN IS. Claude Code 2.1.358 still goes by a plugin's own
// `agent`, which it deprecated in 2.1.323: that agent's list of tools takes the run's own away,
// for the whole session, which keeps the agent it was started with (measured). Anthropic's
// Cowork sessions ignore the setting for the same loss since 2.1.311. An agent that a settings
// file names still counts, as in a person's session.
//
// EACH PLUGIN SWITCHED ON IS PUT INTO THE RUN'S STREAM, since Claude Code goes on without one
// it could not load and names only some: the stream's reader holds these to those it started
// with (internal/sandbox/executor's claudePlugins).

// claudePluginsEvent is the type of the line that names them.
const claudePluginsEvent = "crewlet.claude_plugins"

// claudePluginsLine is that line, ITS TYPE FIRST: by how one begins the runner tells the run's own
// lines from its harness's (internal/sandbox/executor's claudeOwnLines).
type claudePluginsLine struct {
	Type string           `json:"type"`
	On   []switchedPlugin `json:"on"`
}

// claudeOfficialMarket is the marketplace every Claude Code knows with nothing adding it.
const claudeOfficialMarket = "claude-plugins-official"

// switchedPlugin is one of them: its id, the settings file that switches it on, and whether
// nothing Claude Code goes by there adds its marketplace.
type switchedPlugin struct {
	Plugin  string `json:"plugin"`
	By      string `json:"by"`
	Unknown bool   `json:"unknown,omitempty"`
}

// claudeSettingsRead is a settings file by its path, and its settings by key, none where it
// does not read, as Claude Code then goes without it.
type claudeSettingsRead struct {
	file     string
	settings map[string]json.RawMessage
}

// runClaudeLaunch writes the agent nobody defines into the run's settings at -file, for a run
// that starts in -dir where no settings file names one, and prints [claudePluginsEvent]'s
// line where one switches a plugin on.
func runClaudeLaunch(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if err := claudeLaunch(f, stdout, getenv); err != nil {
		fmt.Fprintf(stderr, "notehelper: what the run's settings say of plugins: %v\n", err)
		return exitError
	}
	return exitDone
}

func claudeLaunch(f flags, stdout io.Writer, getenv func(string) string) error {
	c, _, err := readStart(f.config)
	if err != nil {
		return err
	}
	files := claudeRunSettings(f.dir, getenv)
	if !namesAgent(files) {
		// BY A NAME NOBODY CAN DEFINE, the run's own plugin being the only one of its name:
		// Claude Code goes by its own agent then, and neither its requests nor what its hooks are
		// told change, as they would for `claude`, that one's name (measured on 2.1.358).
		if err = nameAgent(f.file, c.RepoConfig.Plugin+":none"); err != nil {
			return err
		}
	}
	on := c.RepoConfig.switchedPlugins(files, f.dir, getenv)
	if len(on) == 0 {
		return nil
	}
	line, err := json.Marshal(claudePluginsLine{Type: claudePluginsEvent, On: on})
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(line, '\n'))
	return err
}

// claudeRunSettings are the settings files of the home and of the directory dir a run starts
// in, the later's word counting.
func claudeRunSettings(dir string, getenv func(string) string) []claudeSettingsRead {
	home, settings, _ := claudeHome(getenv)
	files := []claudeSettingsRead{{filepath.Join(home, "settings.json"), settings}}
	for _, name := range claudeSettingsFiles {
		settings, _ := claudeSettings(checkoutFiles(dir), name)
		files = append(files, claudeSettingsRead{filepath.Join(dir, name), settings})
	}
	return files
}

// namesAgent reports whether files run the main thread as an agent, by the last of them that
// says ([claudesettings.MainAgent]).
func namesAgent(files []claudeSettingsRead) (named bool) {
	for _, f := range files {
		if agent, says := claudesettings.MainAgent(f.settings); says {
			named = agent != ""
		}
	}
	return named
}

// nameAgent has the run's settings at file name agent.
func nameAgent(file, agent string) error {
	settings, err := readRunSettings(file)
	if err != nil {
		return err
	}
	if settings["agent"], err = json.Marshal(agent); err != nil {
		return err
	}
	return writeRunSettings(file, settings)
}

// readRunSettings is the run's own settings at file by their keys.
func readRunSettings(file string) (settings map[string]json.RawMessage, err error) {
	raw, err := readWhole(file, maxClaudeSettings)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &settings); err != nil {
		return nil, fmt.Errorf("the run's settings %s: %w", file, err)
	}
	return settings, nil
}

// writeRunSettings puts settings in the place of the run's own at file, OF ITS USER ALONE: a
// value of the environment's may be a key.
func writeRunSettings(file string, settings map[string]json.RawMessage) error {
	var next bytes.Buffer
	enc := json.NewEncoder(&next)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(settings); err != nil {
		return err
	}
	return writeBeside(file, ".si", next.Bytes())
}

// switchedPlugins is each plugin that files, or the machine's settings above them, switch on
// for a run that starts in dir, by its id, the last file's word counting. None of those no
// marketplace brings ([claudeOwnSources]).
func (rc *launchRepoConfig) switchedPlugins(files []claudeSettingsRead, dir string, getenv func(string) string) []switchedPlugin {
	all := slices.Clone(files)
	for _, file := range rc.SignIn.managedFiles() {
		settings, _ := looseSettings(file)
		all = append(all, claudeSettingsRead{file, settings})
	}
	by := map[string]string{}
	for _, f := range all {
		for plugin, value := range claudesettings.Members(f.settings["enabledPlugins"]) {
			_, market, _ := strings.Cut(plugin, "@")
			if delete(by, plugin); string(value) == "true" && !slices.Contains(claudeOwnSources, market) {
				by[plugin] = homely(f.file, getenv("HOME"))
			}
		}
	}
	if len(by) == 0 {
		return nil
	}
	known := rc.readHomeMarkets(getenv)
	if claudeTrusts(dir, getenv) {
		for _, f := range files[1:] {
			known.lists = append(known.lists, claudesettings.Marketplaces(f.settings))
		}
	}
	on := make([]switchedPlugin, 0, len(by))
	for _, plugin := range slices.Sorted(maps.Keys(by)) {
		_, market, _ := strings.Cut(plugin, "@")
		on = append(on, switchedPlugin{Plugin: plugin, By: by[plugin],
			Unknown: market != claudeOfficialMarket && !known.unread && !known.names(market)})
	}
	return on
}

// names reports whether one of the lists k read holds the marketplace name.
func (k *homeMarkets) names(name string) bool {
	return slices.ContainsFunc(k.lists, func(list map[string]json.RawMessage) bool { _, ok := list[name]; return ok })
}

// claudeTrusts reports whether Claude Code trusts the directory dir, where alone it goes by
// the marketplaces that one's settings add: a trusted folder above is not enough (measured on
// 2.1.358).
func claudeTrusts(dir string, getenv func(string) string) bool {
	at, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	raw, err := readWhole(claudeStatePath(getenv), claudeStateMax)
	if err != nil {
		return false
	}
	_, untrusted, err := claudeTrusted(raw, at, true)
	return err == nil && !untrusted
}

// homely is file as a person writes it, the home as `~`.
func homely(file, home string) string {
	if rel, err := filepath.Rel(home, file); err == nil && filepath.IsLocal(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return file
}
