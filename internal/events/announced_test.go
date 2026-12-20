package events_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	_ "github.com/crewlet/crewlet/internal/events/types"
)

// AN ANNOUNCED TYPE IS A PERSISTED ONE: what is announced is a row's write, so
// a type no event log stores would be a screen waiting on a word that never
// comes. And every other type is not announced, so no write a screen has no
// use for costs the fleet a second message.
//
// Mutations, each red: announce an uncategorised type; drop a reason; answer
// Announced true for a type not declared.
func TestAnAnnouncedTypeIsPersistedAndNoOtherIsAnnounced(t *testing.T) {
	t.Parallel()
	declared := events.AnnouncedReasons()
	if len(declared) == 0 {
		t.Fatal("no announced type is declared — this guard is asserting nothing")
	}
	for name, why := range declared {
		if _, placed := events.Category(name); !placed {
			t.Errorf("%q is announced and has no category, so no event log writes a row to announce", name)
		}
		if !events.Announced(name) {
			t.Errorf("Announced(%q) is false for a type declared announced", name)
		}
		if strings.TrimSpace(why) == "" {
			t.Errorf("%q is announced with no reason: say which screen asks for it again", name)
		}
	}
	for _, group := range events.TypesByCategory() {
		for _, name := range group {
			if _, ok := declared[name]; !ok && events.Announced(name) {
				t.Errorf("Announced(%q) is true for a type nobody declared announced", name)
			}
		}
	}
	if events.Announced("a_type_from_a_newer_peer") {
		t.Error("a type this build does not know is announced")
	}
}
