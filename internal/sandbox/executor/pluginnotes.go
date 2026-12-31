package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// pluginNotesMax is the most notes a transcript has of plugins its run went without, one more saying
// how many it leaves out: a run's settings may name any number.
const pluginNotesMax = 5

// pluginCause is the file that switches a plugin on and why the run went without it.
type pluginCause struct{ by, why string }

// missingPlugins is the plugins a run went without, those of one cause together.
type missingPlugins struct {
	causes []pluginCause
	ids    map[pluginCause][]words.Said
}

// add adds the plugin id.
func (m *missingPlugins) add(id string, c pluginCause) {
	if m.ids == nil {
		m.ids = map[pluginCause][]words.Said{}
	}
	if m.ids[c] == nil {
		m.causes = append(m.causes, c)
	}
	m.ids[c] = append(m.ids[c], words.Said(pluginWords(id)))
}

// notes are a transcript's words of them, a note for each cause, became saying what happened to its n
// plugins, and why.
func (m *missingPlugins) notes(became func(n int, why string) string) []string {
	var notes []string
	for _, c := range m.causes {
		noun := "plugin"
		if len(m.ids[c]) > 1 {
			noun = "plugins"
		}
		notes = append(notes, fmt.Sprintf("the %s %s, which %s switches on, %s", noun, words.AndMore(m.ids[c], 3), pluginWords(c.by),
			became(len(m.ids[c]), c.why)))
	}
	return notes
}

// marketUnfetched is the cause of what a marketplace that could not be fetched was to bring.
func marketUnfetched(market, why string) string {
	return "the marketplace " + pluginWords(market) + " could not be fetched: " + pluginWords(why)
}

// fewPluginNotes is notes within [pluginNotesMax].
func fewPluginNotes(notes []string) []string {
	if left := len(notes) - pluginNotesMax; left > 0 {
		return append(notes[:pluginNotesMax:pluginNotesMax], words.Count(left, "more note", "more notes")+" like these left out here")
	}
	return notes
}

// pluginWords is s, a box's own words, as a note says it: one line, redacted and cut.
func pluginWords(s string) string { return firstLine(s, transcriptDetailLimit) }
