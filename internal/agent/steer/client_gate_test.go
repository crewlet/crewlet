package steer_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD HOLDS WHAT A PERSON SENDS AN AGENT AT THE ENGINE'S CAP, read out of its
// own source: a note to a turn, and a message to everyone in a meet.
//
// Each box stops its words at its bound before they are sent, so a person is told while
// typing. A figure there below the engine's holds back what the engine would take; one
// above it sends what the tool refuses, one press too late.
func TestTheDashboardBoundsWhatAPersonSendsAtTheEnginesCap(t *testing.T) {
	t.Parallel()
	for name, most := range map[string]int{
		"STEER_NOTE_MAX_RUNES":   steer.MaxNoteRunes,
		"MEET_MESSAGE_MAX_RUNES": steer.MaxWakeRunes,
	} {
		raw, err := clientsource.Scalar(clientsource.Tree(t), name)
		if err != nil {
			t.Fatal(err)
		}
		client, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("%s is %q, which is not an integer: %v", name, raw, err)
		}
		if client != most {
			t.Errorf("%s bounds what a person sends at %d characters and the engine at %d: "+
				"change it to the engine's figure", name, client, most)
		}
	}
}

// THE DASHBOARD KNOWS WHEN EVERY NOTE IS READ, read out of its own source.
//
// steer_turn answers when the turn will read a note it took (`reads`), and the
// Steer dialog says so in words chosen per value. A value the engine answers
// that the dashboard does not list is told as the generic sentence — a note to
// a run parked on its question announced as read at its next step — and one it
// lists that the engine never answers is copy nobody can reach.
func TestTheDashboardKnowsWhenANoteIsRead(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "STEER_READS")
	if err != nil {
		t.Fatal(err)
	}
	client := clientsource.Strings(body)
	engine := make([]string, 0, len(steer.ReadsAll))
	for _, r := range steer.ReadsAll {
		engine = append(engine, string(r))
	}
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard lists %v as when a note is read and the engine answers %v — "+
			"change STEER_READS in contract/steer.ts, and the dialog's words for each", client, engine)
	}
}
