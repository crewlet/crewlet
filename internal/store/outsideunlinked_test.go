package store_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// AN ANSWER'S UNLINKED VENDORS ARE A TAG, so the advisor counts them off a
// listing that never reads a payload. Mutation: drop the tag.
func TestAnAnswersUnlinkedVendorsAreTagged(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"state":"completed","outside_unlinked":["google_play","github"]}`)
	if got := store.ExtractTags(raw)[store.OutsideUnlinkedTagKey]; got != ",github,google_play," {
		t.Errorf("tag = %q, want each kind once, sorted", got)
	}
	if _, ok := store.ExtractTags([]byte(`{"state":"completed"}`))[store.OutsideUnlinkedTagKey]; ok {
		t.Error("an answer with no miss was tagged")
	}
}
