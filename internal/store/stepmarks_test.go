package store_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/store"
)

// reviewed is a review's phase record as it is stored, with what it marked.
func reviewed(t *testing.T, marks ...runstep.Mark) []byte {
	t.Helper()
	raw, err := json.Marshal(types.AgentPhaseCompleted{Phase: "review", StepMarks: marks})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// marked is a mark of a step that failed as said.
func marked(cause runstep.Cause, said string) runstep.Mark {
	return runstep.NewMark(runstep.Step{Tool: "Bash", Call: "make", Made: 1, Failed: 1, At: 1, Of: 1, First: said},
		cause, "the review's own words")
}

// THE PROBLEMS A REVIEW MARKED ARE A TAG, each once with the cause of the first
// mark that names it, so the Advisor counts a week of them off a listing that
// never reads a payload. The tag holds no word of the step or of the review, and
// a cause a newer build names is kept; a problem with no name is none.
//
// Mutations, each red: drop the tag; tag a problem once a mark, or once a cause;
// leave out a cause this build has no name for; tag a mark whose problem has no
// name; put the review's words in the tag.
func TestTheProblemsAReviewMarkedAreTagged(t *testing.T) {
	t.Parallel()
	missing, denied := marked(runstep.CauseSetup, "sh: 1: gh: command not found"), marked("network", "could not reach the host")
	again := marked(runstep.CauseAgent, "sh: 4: gh: command not found")
	tags := store.ExtractTags(reviewed(t, missing, denied, missing, again, marked(runstep.CauseSetup, "no")))
	want := []store.MarkedProblem{{Cause: "network", Problem: denied.Problem}, {Cause: runstep.CauseSetup, Problem: missing.Problem}}
	if got := store.MarkedProblems(tags); !slices.Equal(got, want) {
		t.Errorf("the problems read off the tag are %+v\nwant %+v", got, want)
	}
	for name, value := range tags {
		if strings.Contains(value, "command not found") || strings.Contains(value, "own words") {
			t.Errorf("the tag %q holds a step's or a review's words: %q", name, value)
		}
	}
	for what, raw := range map[string][]byte{
		"a review that marked nothing":          reviewed(t),
		"a mark whose problem has no name":      reviewed(t, marked(runstep.CauseSetup, "no")),
		"marks that are no list of them at all": []byte(`{"step_marks":"none"}`),
	} {
		tags := store.ExtractTags(raw)
		if got := store.MarkedProblems(tags); len(got) != 0 {
			t.Errorf("%s reads as %+v", what, got)
		}
		if _, ok := tags["step_marks"]; ok {
			t.Errorf("%s is tagged %q, so a marked listing would hold it", what, tags["step_marks"])
		}
	}
}

// A MARKED LISTING HOLDS THE REVIEWS THAT MARKED A PROBLEM ALONE, and its axis
// counts them: a week holds thousands of phase records and few of them marked
// one.
//
// Mutations, each red: drop the clause from the predicate, and both hold every
// record; write the flag on every row, or on none.
func TestTheMarkedFilterFindsTheReviewsThatMarkedAProblem(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-10 * time.Minute)
	for i, payload := range [][]byte{
		reviewed(t, marked(runstep.CauseSetup, "sh: 1: gh: command not found")),
		reviewed(t),
		reviewed(t, marked(runstep.CauseSetup, "no")),
		reviewed(t, marked(runstep.CauseAgent, "no rule to make target")),
	} {
		if err := log.Append(t.Context(), store.EventRecord{
			ID: fmt.Sprintf("p-%d", i), Type: types.AgentPhaseCompleted{}.EventType(), Category: "system",
			Time: at.Add(time.Duration(i) * time.Second), Payload: payload, Tags: store.ExtractTags(payload),
		}); err != nil {
			t.Fatal(err)
		}
	}
	q := store.ListQuery{FloorAt: time.Now(), At: time.Now(), Marked: true, Limit: 10}
	rows, err := log.List(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(rows); !slices.Equal(got, []string{"p-3", "p-0"}) {
		t.Errorf("the marked reviews = %v, want p-3 and p-0", got)
	}
	axis, err := log.Histogram(t.Context(), store.HistogramQuery{ListQuery: q, Bucket: store.BucketHour})
	if err != nil {
		t.Fatal(err)
	}
	if axis.Total != 2 {
		t.Errorf("the axis counts %d, want the two the listing holds", axis.Total)
	}
	q.Marked = false
	if rows, err = log.List(t.Context(), q); err != nil || len(rows) != 4 {
		t.Errorf("unfiltered: %d rows (err %v), want every record", len(rows), err)
	}
}
