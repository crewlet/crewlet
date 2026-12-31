package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"strings"

	"github.com/crewlet/crewlet/internal/claudesettings"
)

// THE MAIN THREAD MAY RUN AS AN AGENT, by the `agent` of the checkout's settings or, where
// they name none, of the home's, and an agent's list of tools leaves the run's out: Claude
// Code 2.1.358 then offers the model that list alone (measured), and the run could do none of
// its work. A plugin's own `agent` counts in no run (claudelaunch.go).

// ownPlugin is a plugin of the checkout's by its name, and the folders it may load from.
type ownPlugin struct {
	name   string
	places []string
}

// readManifest is the manifest of the plugin in the folder place by its keys, none where it
// has none that reads as an object.
func readManifest(fsys fs.FS, place string) (map[string]json.RawMessage, error) {
	raw, _, err := checkoutFile(fsys, path.Join(place, pluginManifest))
	if err != nil {
		return nil, errors.New(pluginManifest + " " + err.Error())
	}
	return claudesettings.Members(bomless(raw)), nil
}

// active is the plugins that load from the checkout: those its settings switch on from a
// folder of its own, and each skill of its that is a plugin as well.
func (own ownPlugins) active() []ownPlugin {
	if own.top == "" {
		return nil
	}
	var active []ownPlugin
	for _, on := range own.switchedOn() {
		name, market, _ := strings.Cut(on, "@")
		if plugin, ours := own.markets[market].plugins[name]; ours {
			active = append(active, plugin)
		}
	}
	fsys := checkoutFiles(own.top)
	manifests, _ := fs.Glob(fsys, ".claude/skills/*/"+pluginManifest)
	for _, manifest := range manifests {
		place := path.Dir(path.Dir(manifest))
		if held, err := readManifest(fsys, place); err == nil {
			active = append(active, ownPlugin{name: claudesettings.Text(held["name"]), places: []string{place}})
		}
	}
	return active
}

// claudeMain is why a run does not start where its main thread would run as agent, "" for
// none named, or for one whose definition leaves the run its tools.
func (rc *launchRepoConfig) claudeMain(fsys fs.FS, agent string, own ownPlugins) string {
	if agent == "" {
		return ""
	}
	found, limits := rc.claudeAgent(fsys, ".claude/agents", agent)
	inPlugin, pluginLimits := rc.claudePluginAgent(fsys, agent, own)
	switch {
	case limits != "" || pluginLimits != "":
		return "runs the main thread as the agent " + agent + ", whose definition leaves out some of the run's own tools: Skill, or one of its MCP servers"
	case !found && !inPlugin:
		return "runs the main thread as the agent " + agent + ", which neither its .claude/agents nor a plugin of its own defines, so " +
			"whether it keeps the run's own tools is not known"
	}
	return ""
}

// claudeHomeMain is why a run does not start where the checkout defines the agent its home
// runs the main thread as without some of the run's tools, by the file that does, "" for
// none. A DEFINITION IN ITS .claude/agents COUNTS BEFORE THE HOME'S (measured on 2.1.358),
// one of a plugin's only where the home has none.
func (rc *launchRepoConfig) claudeHomeMain(fsys fs.FS, own ownPlugins) (file, what string) {
	if rc.agent == "" {
		return "", ""
	}
	found, file := rc.claudeAgent(fsys, ".claude/agents", rc.agent)
	if !found && !rc.agentAtHome {
		_, file = rc.claudePluginAgent(fsys, rc.agent, own)
	}
	if file != "" {
		what = "defines the agent " + rc.agent + ", which the home's settings run the main thread as, without some of the run's own " +
			"tools: Skill, or one of its MCP servers"
	}
	return file, what
}

// claudePluginAgent is [launchRepoConfig.claudeAgent] of the plugins of own.
func (rc *launchRepoConfig) claudePluginAgent(fsys fs.FS, name string, own ownPlugins) (found bool, limited string) {
	for _, plugin := range own.active() {
		for _, place := range plugin.places {
			f, l := rc.claudeAgent(fsys, path.Join(place, "agents"), strings.TrimPrefix(name, plugin.name+":"))
			found, limited = found || f, cmp.Or(limited, l)
		}
	}
	return found, limited
}

// claudeAgent reports whether a file under dir of fsys defines the agent name, and one that
// does and leaves some of the run's own tools out ([claudesettings.Own.Agent]), "" for none.
func (rc *launchRepoConfig) claudeAgent(fsys fs.FS, dir, name string) (found bool, limited string) {
	_ = fs.WalkDir(fsys, dir, func(at string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || path.Ext(at) != ".md" {
			return nil //nolint:nilerr // what does not read defines no agent
		}
		raw, _, err := checkoutFile(fsys, at)
		if err != nil {
			return nil //nolint:nilerr // likewise
		}
		defines, limits := rc.own().Agent(raw, name)
		if found = found || defines; limits {
			limited = cmp.Or(limited, at)
		}
		return nil
	})
	return found, limited
}
