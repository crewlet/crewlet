package executor

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// A CLAUDE CODE RUN HAS THE PLUGINS ITS SETTINGS SWITCH ON FROM ITS FIRST REQUEST, as a session
// of Claude Code's own cloud has those a person turned on: what a seat keeps is the settings
// (ADR-0211), so in a new box Claude Code fetches each, at its newest, as the run starts. ONE THAT
// DID NOT LOAD ENDS NO RUN AND IS SAID IN ITS TRANSCRIPT, since Claude Code goes on without it and
// says so of few (measured on 2.1.358).

// claudeSyncPlugins has Claude Code fetch what its settings switch on before its first request:
// otherwise it does so beside the run, which then goes without all of it (measured on 2.1.358).
const claudeSyncPlugins = "CLAUDE_CODE_SYNC_PLUGIN_INSTALL"

// claudePluginsEvent is the type of the line the note helper writes before the harness starts,
// naming each plugin switched on (internal/notehelper's of the same name).
const claudePluginsEvent = "crewlet.claude_plugins"

// claudePluginNotesMax is the most notes a transcript has of plugins that did not load, one more
// saying how many it leaves out: a run's settings may name any number.
const claudePluginNotesMax = 5

// claudePluginStart is the part of a run's script, once its settings are whole as cs and it is
// where it starts, that has its plugins fetched first, where nothing says otherwise, and that has
// the note helper hold a plugin's own agent off and name the plugins (internal/notehelper's
// claudelaunch.go). NO LIMIT OF THE ENGINE'S ON THE FETCHING: Claude Code gives each its own, two
// minutes for a clone, and past the one it takes for all it drops every one left without a word
// (measured). A run whose helper fails goes on, and [claudeGuard] ends one that lost its tools.
func claudePluginStart(req sandbox.RunRequest, paths Paths) string {
	start := `[ -n "${` + claudeSyncPlugins + `+set}" ] || export ` + claudeSyncPlugins + "=1\n"
	if req.RepoConfig == nil {
		return start
	}
	helper := shellword.Quote(paths.ClaudeNoteHelper())
	return start + `if [ -f ` + helper + ` ]; then { chmod 700 ` + helper + ` && ` + helper + ` -adapter claude-launch -config ` +
		shellword.Quote(paths.ClaudeCheckoutLaunch()) + ` -file "$cs" -dir "$PWD" < /dev/null; } || ` +
		`echo 'crewlet: the run could not look at which plugins its settings switch on (above)' >&2; fi
`
}

// claudePlugin is a plugin that settings switch on: its id, the file that does, and whether
// nothing Claude Code goes by there adds its marketplace.
type claudePlugin struct {
	id, by  string
	unknown bool
}

// claudePlugins is what a run's stream said of its plugins before its harness began: those
// switched on, and why each marketplace of theirs could not be fetched.
type claudePlugins struct {
	on     []claudePlugin
	failed map[string]string
}

// switched reads the line of the plugins switched on ([claudePluginsEvent]).
func (p *claudePlugins) switched(line []byte) {
	var event struct {
		On json.RawMessage `json:"on"`
	}
	if wireAlias(line, &event) != nil {
		return
	}
	*p = claudePlugins{failed: map[string]string{}}
	_ = eachElement(event.On, func(element json.RawMessage, _ int) error {
		var w struct {
			Plugin  json.RawMessage `json:"plugin"`
			By      json.RawMessage `json:"by"`
			Unknown json.RawMessage `json:"unknown"`
		}
		if wireEntry(element, &w) && looseString(w.Plugin) != "" {
			p.on = append(p.on, claudePlugin{looseString(w.Plugin), looseString(w.By), looseTrue(w.Unknown)})
			p.failed[claudeMarketOf(looseString(w.Plugin))] = ""
		}
		return nil
	})
}

// wireEntry reads element, an entry of a list of objects, into v as [wireAlias] does, and is whether
// it is one that reads.
func wireEntry(element json.RawMessage, v any) bool {
	return wireObject(element) && wireAlias(element, v) == nil
}

// claudeMarketOf is the marketplace in a plugin's id, `<plugin>@<marketplace>`.
func claudeMarketOf(id string) string {
	_, market, _ := strings.Cut(id, "@")
	return market
}

// fetched notes the stream's last word on a marketplace that a plugin switched on comes from: why it
// could not be fetched, "" where it was.
func (p *claudePlugins) fetched(ev claudeEventWire) {
	market := looseString(ev.Name)
	if _, ours := p.failed[market]; ours {
		p.failed[market] = looseString(ev.Error)
	}
}

// notes are what the run's transcript says of the plugins that its init event ev does not name
// among those it started with, those of one file and reason together, and of each fault the event
// states, which may be of a part of one it did load.
func (p *claudePlugins) notes(ev claudeEventWire) (notes []string) {
	loaded, stated := claudeLoaded(ev.Plugins)
	faults := map[string]bool{}
	_ = eachElement(ev.PluginErrors, func(element json.RawMessage, _ int) error {
		var w struct {
			Plugin  json.RawMessage `json:"plugin"`
			Message json.RawMessage `json:"message"`
		}
		if !wireEntry(element, &w) || looseString(w.Plugin) == "" {
			return nil
		}
		id, how := looseString(w.Plugin), "did not load"
		if faults[id] = true; loaded[id] {
			how = "loaded without a part of it"
		}
		notes = append(notes, fmt.Sprintf("the plugin %s %s: %s", claudeOneLine(id), how, claudeOneLine(looseString(w.Message))))
		return nil
	})
	type cause struct{ by, why string }
	var causes []cause
	missing := map[cause][]words.Said{}
	for _, plugin := range p.on {
		if faults[plugin.id] || loaded[plugin.id] {
			continue
		}
		market := claudeMarketOf(plugin.id)
		c := cause{by: plugin.by}
		switch failed := p.failed[market]; {
		case !stated:
		case failed != "":
			c.why = "the marketplace " + claudeOneLine(market) + " could not be fetched: " + claudeOneLine(failed)
		case plugin.unknown:
			c.why = "no settings that count here add the marketplace " + claudeOneLine(market) +
				" (a folder's own do only where Claude Code trusts it)"
		default:
			c.why = "Claude Code does not say why"
		}
		if missing[c] == nil {
			causes = append(causes, c)
		}
		missing[c] = append(missing[c], words.Said(claudeOneLine(plugin.id)))
	}
	for _, c := range causes {
		noun := "plugin"
		if len(missing[c]) > 1 {
			noun = "plugins"
		}
		named := fmt.Sprintf("the %s %s, which %s switches on, ", noun, words.AndMore(missing[c], 3), claudeOneLine(c.by))
		if !stated {
			notes = append(notes, named+"may not have loaded: Claude Code does not say which it started with")
			continue
		}
		notes = append(notes, named+"did not load: "+c.why)
	}
	if left := len(notes) - claudePluginNotesMax; left > 0 {
		notes = append(notes[:claudePluginNotesMax], words.Count(left, "more note", "more notes")+" like these left out here")
	}
	return notes
}

// claudeOneLine is s, a box's own words, as a note says it: one line, redacted and cut.
func claudeOneLine(s string) string { return firstLine(s, transcriptDetailLimit) }

// claudeLoaded is each plugin an init event names among those it started with, by its id, and
// whether the event states them: not where it has no list, or an entry of it no id, by which a
// plugin that loaded would read as one that did not.
func claudeLoaded(list json.RawMessage) (loaded map[string]bool, stated bool) {
	loaded, stated = map[string]bool{}, true
	err := eachElement(list, func(element json.RawMessage, _ int) error {
		var w struct {
			Source json.RawMessage `json:"source"`
		}
		if !wireEntry(element, &w) || looseString(w.Source) == "" {
			stated = false
			return nil
		}
		loaded[looseString(w.Source)] = true
		return nil
	})
	return loaded, stated && err == nil
}

// pluginsBegan says in the transcript, on the run's first init event ev, what did not load.
func (d *claudeEvents) pluginsBegan(ev claudeEventWire) {
	for _, note := range d.plugins.notes(ev) {
		d.transcript.add(activityline.Words(activityline.TagNote, note))
	}
}
