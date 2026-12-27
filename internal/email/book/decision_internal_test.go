package book

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A STORE ASKS FOR A DECISION AGAIN when something came in between, so the same email has the
// same id each time, and another question, another agent or a rule's line another one. The ids
// stand in the order in which the emails came.
func TestARowGetsItsIdFromItsEmail(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC)
	first := arrivalID(now, digest("same", "word", ""), "maya")
	if first != arrivalID(now, digest("same", "word", ""), "maya") {
		t.Error("asked twice, an email has two ids")
	}
	if first.Version() != 7 || first.Variant() != uuid.RFC4122 {
		t.Errorf("the id is of version %d", first.Version())
	}
	for name, other := range map[string]uuid.UUID{
		"another email":    arrivalID(now, digest("other", "word", ""), "maya"),
		"another question": arrivalID(now, digest("same", "other", ""), "maya"),
		"a rule's line":    arrivalID(now, digest("same", "word", "macros"), "maya"),
		"another agent":    arrivalID(now, digest("same", "word", ""), "ben"),
	} {
		if other == first {
			t.Errorf("%s has the same id", name)
		}
	}
	if later := arrivalID(now.Add(time.Millisecond), digest("same", "word", ""), "maya"); later.String() <= first.String() {
		t.Error("an email that came later has an id before this one's")
	}
}

// Strangers write the ids of a thread, as many and as long as they like. What is kept has the
// one that began the thread and the last ones, and is no longer than its bound.
func TestAThreadIsKeptByItsEnds(t *testing.T) {
	t.Parallel()
	id := func(i int) string {
		return strings.Repeat("x", 90) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
	}
	var ids []string
	for i := range 100 {
		ids = append(ids, id(i))
	}
	kept, length := thread(ids), 0
	for _, k := range kept {
		length += len(k) + len(" <>")
	}
	if kept[0] != ids[0] || kept[len(kept)-1] != ids[99] || kept[1] == ids[1] || length > maxRefers+len(" <>") || length < maxRefers-2*100 {
		t.Errorf("of 100 ids %d are kept, %d bytes in all", len(kept), length)
	}
	if got := thread(ids[:3]); len(got) != 3 || got[1] != ids[1] {
		t.Errorf("of three ids %d are kept", len(got))
	}
	if got := thread([]string{strings.Repeat("z", maxRefers-3), "last"}); len(got) != 1 {
		t.Errorf("beside one that fills the line %d ids are kept", len(got))
	}
	if thread(nil) != nil {
		t.Error("an email that names none has a thread")
	}
}
