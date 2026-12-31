package seataccess

import (
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/provenance"
)

// A NAME THE APP'S SIDE CHOSE, IN A SENTENCE OF THE ENGINE'S. Whoever may name a role,
// a project or a permission at the app chooses words that an agent's brief, a refusal
// and a plan repeat, so they are said in quotes, which show where they end. What this
// build or an installed module's file words is said bare ([FixedLevel]).
//
// NO TURN'S FENCE IS KNOWN HERE, and none has to be: a boundary is drawn at random for
// one turn, so no name kept from before it can hold it.

// SaidName is such a name, or its sentence, in quotes; "" where nothing is left to show.
func SaidName(name string) string { return provenance.Quoted("", name, MaxSeatAccessTextBytes) }

// SaidID is the id of a level, a permission or a scope entry. One that is a single word
// is said bare, as a call spells it; one with a space or a quote in it is said as a name.
func SaidID(id string) string {
	if strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || r == '"' || !unicode.IsGraphic(r) }) {
		return SaidName(id)
	}
	return provenance.Neutralise("", id)
}

// SaidLevel is the level with id as a sentence calls it: by its name, or by its id where
// Crewlet never knew one.
func SaidLevel(id, name string) string {
	if name = strings.TrimSpace(name); name == "" || name == id {
		return SaidID(id)
	}
	return SaidName(name)
}
