package queries

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/store"
)

// THE ADVISOR COUNTS ASK CREWLET'S UNLINKED ANSWERS OFF THE TURN RECORDS' TAG,
// once per integration each named, never reading a person's answer. Mutation:
// read the payload, which the fake lacks, or count a turn with no tag.
func TestTheAdvisorCountsUnlinkedAnswersOffTheirTag(t *testing.T) {
	t.Parallel()
	s, _ := acmeSources(t)
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	turn := func(id, tag string) store.EventRecord {
		tags := map[string]string{}
		if tag != "" {
			tags[store.OutsideUnlinkedTagKey] = tag
		}
		return store.EventRecord{ID: id, Time: now.Add(-time.Hour), Tags: tags}
	}
	var asked store.ListQuery
	var reads int
	s.Events = runsEvents{asked: &asked, reads: &reads, complete: true,
		pages: [][]store.EventRecord{{turn("a", ",github,google_play,"), turn("b", ""), turn("c", ",github,")}}}
	got, err := s.outsideUnlinked(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := []advisor.OutsideUnlinked{{Integration: "github"}, {Integration: "google_play"}, {Integration: "github"}}
	if !reflect.DeepEqual(got, want) || asked.Type != "assistant_turn_completed" {
		t.Errorf("unlinked = %+v from %+v, want each kind each answer named", got, asked)
	}
}
