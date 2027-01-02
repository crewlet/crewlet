package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// holdingWake is run with the wake id on its record, handed back or not.
func holdingWake(run sandbox.PendingRun, id string, handedBack bool) sandbox.PendingRun {
	wake := sandbox.SealedWake{ID: id}
	if handedBack {
		wake.HandedBack = &sandbox.WakeHandBack{Launch: "job-1"}
	}
	run.Steer.Notes = append(run.Steer.Notes[:len(run.Steer.Notes):len(run.Steer.Notes)],
		sandbox.RunNote{For: "job-1", Wake: &sandbox.WakeItem{Wakes: []sandbox.SealedWake{wake}}})
	return run
}

// A MESSAGE CARRIES A RUN ON ONCE, and again only once the run's record took one of those it
// waited with, each of which counts once: a job that took a message and read none of it can be
// followed by one more, never by one at every park.
//
// Mutations, each red: count what the record took at every park; never count it; keep what
// carried a run on after the run is over.
func TestAMessageCarriesARunOnOnceForWhatItsJobsTook(t *testing.T) {
	t.Parallel()
	run := sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe"}
	took := holdingWake(run, "a", false)
	var c carriedMail
	for i, step := range []struct {
		run  sandbox.PendingRun
		ids  []string
		want bool
		why  string
	}{
		{run, nil, false, "no mail"},
		{run, []string{"a", "b"}, true, "two that came"},
		{run, []string{"a", "b"}, false, "the same, no job having taken any"},
		{run, []string{"b", "c"}, true, "one more beside"},
		{took, []string{"b"}, true, "one that waited with the one a job took"},
		{took, []string{"a"}, true, "the one that job took, unread"},
		{took, []string{"a", "b"}, false, "the same, no job having taken another"},
	} {
		got, before := c.carries(step.run, step.ids)
		if got != step.want || before != (!step.want && len(step.ids) > 0) {
			t.Fatalf("step %d, %s: carried on %v, before %v, want %v", i, step.why, got, before, step.want)
		}
	}
	c.forget(took, []string{"b"})
	if again, _ := c.carries(took, []string{"b"}); !again {
		t.Error("a message whose write did not answer carries the run on no more")
	}
	c.prune("swe", nil)
	if again, _ := c.carries(run, []string{"a"}); !again {
		t.Error("what carried a run on is kept though the run is over")
	}
}

// A MESSAGE THE RUN HANDED BACK CARRIES IT ON NO MORE: the run is given it no more, so its next
// job would open for nothing.
//
// Mutation: carry it on with any message in its conversation.
func TestAMessageTheRunHandedBackDoesNotCarryItOn(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRig(t)
	r.parksIn(t, "run-1", r.meetOf(t, "run-1"))
	ev := messageIn("lead", "chat:C1", "not for this run", 7, true)
	row := mustRow(t, r.store, "run-1")
	carry := func(run sandbox.PendingRun) bool {
		_, carried, err := r.e.mailCarriesOn(t.Context(), "swe", []sandbox.PendingRun{run}, "chat:C1",
			[]*events.Event{ev}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return carried
	}
	if carry(holdingWake(row, ev.ID.String(), true)) || r.carried(t, "run-1") {
		t.Error("the message it handed back carried the run on")
	}
	if !carry(holdingWake(row, ev.ID.String(), false)) || !r.carried(t, "run-1") {
		t.Error("a message its last job was given and did not read did not carry the run on")
	}
}
