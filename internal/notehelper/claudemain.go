package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// THE MAIN THREAD MAY RUN AS AN AGENT, by the `agent` of the checkout's settings or of a
// plugin's own, and an agent's list of tools leaves the run's out: Claude Code 2.1.358
// then offers the model that list alone (measured), and the run could do none of its work.

// ownPlugin is a plugin of the checkout's by its name, the folders it may load from, and
// what each file of it runs the main thread as.
type ownPlugin struct {
	name   string
	places []string
	mains  []mainAgent
}

// mainAgent is the agent that file, by its path in the checkout, runs the main thread as.
type mainAgent struct{ file, agent string }

// runsMain adds the agent of settings, held by file.
func (p *ownPlugin) runsMain(file string, settings json.RawMessage) {
	if agent := settingText(members(settings)["agent"]); agent != "" {
		p.mains = append(p.mains, mainAgent{file, agent})
	}
}

// reads adds what the plugin in the folder place runs the main thread as, by its
// `settings.json` and its manifest's `settings` (measured, both), and is the manifest.
func (p *ownPlugin) reads(fsys fs.FS, place string) (map[string]json.RawMessage, error) {
	raw, _, err := checkoutFile(fsys, path.Join(place, pluginManifest))
	if err != nil {
		return nil, errors.New(pluginManifest + " " + err.Error())
	}
	manifest := members(bomless(raw))
	p.runsMain(path.Join(place, pluginManifest), manifest["settings"])
	file := path.Join(place, "settings.json")
	if raw, _, err = checkoutFile(fsys, file); err != nil {
		return nil, errors.New("settings.json " + err.Error())
	}
	p.runsMain(file, bomless(raw))
	return manifest, nil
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
		plugin := ownPlugin{places: []string{place}}
		held, err := plugin.reads(fsys, place)
		if plugin.name = settingText(held["name"]); err == nil {
			active = append(active, plugin)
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
	found, limited := rc.claudeAgent(fsys, ".claude/agents", agent)
	for _, plugin := range own.active() {
		for _, place := range plugin.places {
			f, l := rc.claudeAgent(fsys, path.Join(place, "agents"), strings.TrimPrefix(agent, plugin.name+":"))
			found, limited = found || f, limited || l
		}
	}
	switch {
	case limited:
		return "runs the main thread as the agent " + agent + ", whose definition leaves out some of the run's own tools: Skill, or one of its MCP servers"
	case !found:
		return "runs the main thread as the agent " + agent + ", which neither its .claude/agents nor a plugin of its own defines, so " +
			"whether it keeps the run's own tools is not known"
	}
	return ""
}

// claudeAgent reports whether a file under dir of fsys defines the agent name, and whether
// one that does leaves some of the run's own tools out ([launchRepoConfig.agentLimits]).
func (rc *launchRepoConfig) claudeAgent(fsys fs.FS, dir, name string) (found, limited bool) {
	_ = fs.WalkDir(fsys, dir, func(at string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || path.Ext(at) != ".md" {
			return nil //nolint:nilerr // what does not read defines no agent
		}
		raw, _, err := checkoutFile(fsys, at)
		if err != nil {
			return nil //nolint:nilerr // likewise
		}
		front, _ := frontmatter(raw)
		if names, _ := frontList(front, "name"); slices.Contains(names, name) {
			found, limited = true, limited || rc.agentLimits(front)
		}
		return nil
	})
	return found, limited
}

// agentLimits reports whether an agent's frontmatter takes from the run's own tools: a
// `tools` that is not `*` alone and lacks the skill tool or one of the run's servers whole,
// as `mcp__<server>` or `mcp__<server>__*`, the forms that bring all of one's tools (a wider
// wildcard brings none, measured on 2.1.358); or a `disallowedTools` that names one.
func (rc *launchRepoConfig) agentLimits(front []string) bool {
	if out, _ := frontList(front, "disallowedTools"); slices.ContainsFunc(out, rc.claudeNames) {
		return true
	}
	tools, listed := frontList(front, "tools")
	if !listed || slices.Equal(tools, []string{"*"}) {
		return false
	}
	return !slices.Contains(tools, "Skill") || slices.ContainsFunc(rc.OwnServers, func(name string) bool {
		return !slices.Contains(tools, "mcp__"+name) && !slices.Contains(tools, "mcp__"+name+"__*")
	})
}

// frontList is the entries a frontmatter gives key, and whether it has the key: by commas,
// in brackets or a line each, up to the next line that is not indented or an entry's.
func frontList(front []string, key string) (entries []string, listed bool) {
	within := false
	for _, line := range front {
		if line = strings.TrimSuffix(line, "\r"); line != "" && !strings.ContainsAny(line[:1], " \t-]#") {
			name, value, _ := strings.Cut(line, ":")
			within, line = strings.TrimSpace(name) == key, value
			listed = listed || within
		}
		if !within {
			continue
		}
		line, _, _ = strings.Cut(" "+line, " #")
		for entry := range strings.SplitSeq(line, ",") {
			if entry = strings.Trim(strings.TrimPrefix(strings.TrimSpace(entry), "- "), "[]\"' \t"); entry != "" {
				entries = append(entries, entry)
			}
		}
	}
	return entries, listed
}
