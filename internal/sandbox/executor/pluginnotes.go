package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// pluginNotesMax is the most notes a transcript has of plugins its run went without, one more saying
// how many it leaves out: a run's settings may name any number.
const pluginNotesMax = 5

// pluginCause is what of a plugin's has the run need it, a clause after its name ([switchedOnBy]), and why
// the run went without it.
type pluginCause struct{ which, why string }

// switchedOnBy is the clause of a plugin that the file by switches on.
func switchedOnBy(by string) string { return "which " + pluginWords(by) + " switches on" }

// missingPlugins is the plugins a run went without, or what its harness calls so ([missingPlugins.notes]),
// those of one cause together.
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

// notes are a transcript's words of them, a note for each cause: noun what one is called, which takes an
// s, and became saying what happened to its n, and why.
func (m *missingPlugins) notes(noun string, became func(n int, why string) string) []string {
	var notes []string
	for _, c := range m.causes {
		called := noun
		if len(m.ids[c]) > 1 {
			called += "s"
		}
		notes = append(notes, fmt.Sprintf("the %s %s, %s, %s", called, words.AndMore(m.ids[c], 3), c.which,
			became(len(m.ids[c]), c.why)))
	}
	return notes
}

// notThere is what happened to the n plugins that were to be brought before the run began.
func notThere(n int, why string) string {
	if n > 1 {
		return "were not there as the run began: " + why
	}
	return "was not there as the run began: " + why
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
