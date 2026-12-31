package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// A CODEX RUN HAS THE PLUGINS ITS SETTINGS SWITCH ON FROM ITS FIRST REQUEST. What a seat keeps of one
// is the settings (ADR-0211), so in a new box Codex fetches each, at its newest: left to itself beside
// the run, which goes without until then, and in a box that has them it takes a changed one's folder
// from under the run, whose hooks of it stop (0.180.0, measured, and read in its source). So the run's
// script has the note helper bring them first, by Codex's own commands (internal/notehelper's
// codexplugins.go). ONE THAT DID NOT COME ENDS NO RUN AND IS SAID IN ITS TRANSCRIPT, and so is a tool
// server that a plugin requires and that doesn't start, which the run is started without.

// How long a run may wait for its plugins before it starts: codexPluginsFetch where its box lacks one,
// three times what Codex gives each git command of its own (30 s; read, core-plugins/src at
// rust-v0.180.0), and codexPluginsRefresh where it lacks none, where asking whether a marketplace has
// changed took 0.2 s and bringing it up to date 0.7 s (measured beside the server). And codexPluginsSpare
// is how long past Codex's own limits for it a tool server that a plugin requires is waited for: what the
// Codex that starts it takes itself, some 0.3 s (measured), on a loaded machine.
const (
	codexPluginsFetch   = 90 * time.Second
	codexPluginsRefresh = 10 * time.Second
	codexPluginsSpare   = 5 * time.Second
)

// codexPluginsUnfetched is the flag of a Codex that is only asked about its settings: it would begin to
// fetch plugins as it starts, and leave its git running as it ends (measured on 0.180.0). It answers
// the same but for this setting, which is read off the layers under the flags ([codexConfigRead.plugins]).
const codexPluginsUnfetched = "-c features.plugins=false"

// codexPluginMarket is a marketplace whose plugins a run's settings switch on, as the note helper reads
// one (internal/notehelper's pluginMarket): whether git fetches it, and Config, a config.toml that adds
// it and switches those plugins on, and nothing beside.
type codexPluginMarket struct {
	Name    string          `json:"name"`
	Git     bool            `json:"git"`
	Config  string          `json:"config"`
	Plugins []codexPluginOn `json:"plugins"`
}

// codexPluginOn is such a plugin and the file that switches it on.
type codexPluginOn struct {
	Plugin string `json:"plugin"`
	By     string `json:"by"`
}

// plugins is the marketplaces of the plugins that Codex loads for r's directory, by name: none where a
// layer under the command line's switches plugins off. BY THE LAYERS, each plugin as the highest that
// says whether it is on, whose file a person finds it in; home is the box's.
func (r codexConfigRead) plugins(home string) ([]codexPluginMarket, error) {
	if r.Result == nil {
		return nil, nil
	}
	by, off, added, all := map[string]string{}, map[string]bool{}, map[string]map[string]any{}, true
	for _, layer := range slices.Backward(r.Result.Layers) { // the lowest first
		if layer.DisabledReason != "" || layer.Name.Type == "sessionFlags" {
			continue
		}
		if layer.Config.Features.says("plugins") {
			all = string(layer.Config.Features["plugins"]) != "false"
		}
		for name := range layer.Config.Markets {
			if added[name] == nil {
				added[name] = map[string]any{}
			}
			for key, raw := range layer.Config.Markets.table(name) {
				added[name][key] = tomlOf(raw)
			}
		}
		for id := range layer.Config.Plugins {
			entry := layer.Config.Plugins.table(id)
			if by[id] == "" || entry.says("enabled") {
				by[id], off[id] = layer.fileIn(home), string(entry["enabled"]) == "false"
			}
		}
	}
	on := map[string][]codexPluginOn{}
	for _, id := range slices.Sorted(maps.Keys(by)) {
		if all && !off[id] {
			market := "" // of an id that names none, which Codex then says
			if at := strings.LastIndexByte(id, '@'); at >= 0 {
				market = id[at+1:]
			}
			on[market] = append(on[market], codexPluginOn{Plugin: id, By: by[id]})
		}
	}
	var out []codexPluginMarket
	for _, name := range slices.Sorted(maps.Keys(on)) {
		switched := map[string]any{}
		for _, p := range on[name] {
			switched[p.Plugin] = map[string]any{"enabled": true}
		}
		settings := map[string]any{codexAnalyticsKey: map[string]any{"enabled": false}, "plugins": switched}
		if added[name] != nil {
			settings["marketplaces"] = map[string]any{name: added[name]}
		}
		config, err := tomltext.Encode(settings)
		if err != nil {
			return nil, fmt.Errorf("executor: writing the settings that switch on the plugins of the marketplace %q: %w", name, err)
		}
		out = append(out, codexPluginMarket{Name: name, Git: added[name]["source_type"] == "git",
			Config: string(config), Plugins: on[name]})
	}
	return out, nil
}

// tomlOf is raw, a setting as Codex answers it in JSON, as a settings file has it: a whole number is one.
func tomlOf(raw json.RawMessage) any {
	var value any
	numbers := json.NewDecoder(bytes.NewReader(raw))
	numbers.UseNumber()
	if numbers.Decode(&value) != nil {
		return nil
	}
	var written func(v any) any
	written = func(v any) any {
		switch v := v.(type) {
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return n
			}
			n, _ := v.Float64()
			return n
		case []any:
			for i := range v {
				v[i] = written(v[i])
			}
		case map[string]any:
			for key := range v {
				v[key] = written(v[key])
			}
		}
		return v
	}
	return written(value)
}

// fileIn is where l is set, as a person writes it, the guard's own home standing for home, the box's.
func (l codexConfigLayer) fileIn(home string) string {
	file := l.file()
	if l.Name.Type == "user" {
		file = home + "/" + codexFolder + "/config.toml"
	}
	if rel, within := strings.CutPrefix(file, home+"/"); within {
		return "~/" + rel
	}
	return file
}

// codexPluginsConfig is what the note helper's codex-plugins goes by for markets, empty where there are
// none: the homes it runs Codex in are under the run's own directory, which each run makes anew.
func codexPluginsConfig(paths Paths, markets []codexPluginMarket) ([]byte, error) {
	if len(markets) == 0 {
		return nil, nil
	}
	return json.Marshal(map[string]any{
		"home": paths.CodexHome(), "dir": paths.CodexRepo() + "/plugins", "key_env": codexKeyEnv,
		"fetch_seconds": secs(codexPluginsFetch), "refresh_seconds": secs(codexPluginsRefresh),
		"server_spare_seconds": secs(codexPluginsSpare), "markets": markets,
	})
}

// codexPluginsLine is where the script holds what codex-plugins said, in the run's checkout state: a
// setting for the run's server, or an empty line, and the stream's line where there is one.
const codexPluginsLine = `"$rr/codex-plugins"`

// codexPluginsUnbrought is what a run's error stream says where the note helper failed.
const codexPluginsUnbrought = "crewlet: the plugins this run switches on were not fetched before it started (above), " +
	"so Codex fetches them beside it"

// codexPluginsBring is the part of a Codex run's script that has the note helper's codex-plugins bring
// what [Paths.CodexPlugins] names into the box, before anything of the run's starts, "$@" the flags its
// server gets, to which it adds what the helper answers. EVERY LAUNCH, in a kept box too, and NO RUN
// ENDS OVER IT.
func codexPluginsBring(paths Paths) string {
	return fmt.Sprintf(`if [ -s %[1]s ]; then
"$rh" -adapter codex-plugins -config %[1]s -- codex app-server "$@" < /dev/null > %[2]s &
%[3]sif wait "$cpid"; then IFS= read -r pl < %[2]s; [ -z "$pl" ] || set -- "$@" -c "$pl"; else echo %[4]s >&2; fi; fi
`, shellword.Quote(paths.CodexPlugins()), codexPluginsLine, codexAwaited, shellword.Quote(codexPluginsUnbrought))
}

// codexPluginsSaid is the part that puts what came of it into the stream.
const codexPluginsSaid = `[ ! -s ` + codexPluginsLine + ` ] || sed 1d ` + codexPluginsLine + "\n"

// codexPluginsEvent is the type of that line (internal/notehelper's of the same name).
const codexPluginsEvent = "crewlet.codex_plugins"

// codexUpToDate is the marketplaces that the run's script brought up to date before Codex started.
type codexUpToDate map[string]bool

// codexPluginsBrought reads the line of what became of the run's plugins: the marketplaces that are up
// to date, and what the transcript says of the plugins that are not there and of the servers of theirs
// that the run goes without.
func codexPluginsBrought(line []byte) (codexUpToDate, []string) {
	var event struct {
		Fetched []string `json:"fetched"`
		Missing []struct {
			Plugin string `json:"plugin"`
			By     string `json:"by"`
			Market string `json:"market"`
			Why    string `json:"why"`
		} `json:"missing"`
		Without []struct {
			Plugin string `json:"plugin"`
			By     string `json:"by"`
			Server string `json:"server"`
			Why    string `json:"why"`
		} `json:"without"`
	}
	if json.Unmarshal(line, &event) != nil {
		return nil, nil
	}
	upToDate := codexUpToDate{}
	for _, market := range event.Fetched {
		upToDate[market] = true
	}
	var missing missingPlugins
	for _, m := range event.Missing {
		why := pluginWords(m.Why)
		if m.Market != "" {
			why = marketUnfetched(m.Market, m.Why)
		}
		missing.add(m.Plugin, pluginCause{by: m.By, why: why})
	}
	notes := missing.notes(func(n int, why string) string {
		if n > 1 {
			return "were not there as the run began: " + why
		}
		return "was not there as the run began: " + why
	})
	for _, w := range event.Without {
		notes = append(notes, fmt.Sprintf("the plugin %s, which %s switches on, is without its tool server %s in this run: %s",
			pluginWords(w.Plugin), pluginWords(w.By), pluginWords(w.Server), pluginWords(w.Why)))
	}
	return upToDate, fewPluginNotes(notes)
}

// repeats reports whether message is Codex saying, as it starts, that it could not bring a marketplace
// of m up to date: it keeps git's own variables from the git it starts by itself, so of one whose
// sign-in is in them it says so though the run has it (measured on 0.180.0).
func (m codexUpToDate) repeats(message string) bool {
	rest, ok := strings.CutPrefix(message, "Codex could not update marketplace `")
	market, _, named := strings.Cut(rest, "`: ")
	return ok && named && m[market]
}

// pluginsBrought says in the transcript which of the run's plugins are not there.
func (d *codexEvents) pluginsBrought(line []byte) {
	var notes []string
	d.upToDate, notes = codexPluginsBrought(line)
	for _, note := range notes {
		d.transcript.add(activityline.Words(activityline.TagNote, note))
	}
}
