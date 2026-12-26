package meet_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
)

// WORDS CITE A MEET BY ITS ID, WHOLE OR BY ITS FIRST EIGHT CHARACTERS, however
// they stand in the words, and by nothing that only holds them: a longer id is
// something else's.
//
// Mutation: split the words at spaces alone, and "`d5e5c5fc`:" cites nothing;
// look for the eight characters anywhere, and a longer id cites the meet.
func TestWordsCiteAMeetByItsIDWholeOrShort(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("d5e5c5fc-2a13-4f6e-9c3b-7a1f0e6d2b44")
	for words, want := range map[string]bool{
		"**Meet d5e5c5fc (2026-12-23, lead and me):** two parts.": true,
		"Meet `D5E5C5FC`: settled.":                               true,
		"Settled in " + id.String() + ".":                         true,
		"Settled.\nd5e5c5fc":                                      true,
		"/live/meets/" + id.String():                              true,
		"Fixed in d5e5c5fc2a13.":                                  false,
		"Fixed in xd5e5c5fc.":                                     false,
		"Fixed in d5e5c5f.":                                       false,
		"Settled in 0f3a77c1.":                                    false,
		"We met, and it is settled.":                              false,
		"":                                                        false,
	} {
		if got := meet.CitationsIn(words).Of(id); got != want {
			t.Errorf("%q cites the meet = %v, want %v", words, got, want)
		}
	}
	// NOT ONE CITATION in words that hold no such id: whoever asks reads the
	// meets only for words that may name one.
	if got := meet.CitationsIn("Reviewed and approved together."); len(got) != 0 {
		t.Errorf("words of eight letters cite %v, want nothing", got)
	}
}

// AN OUTCOME'S PLACE IS THE FIRST ITS SEAT POSTED IT ON, UNTIL IT IS ON THE
// WORK the meet is about: a word about it in a room, or the task's later
// comments, move nothing, and neither does another seat's comment, which is not
// the outcome. Whoever put it may post it before the meet closes, and still may once
// it has left, when the first still in the meet posts it for them; a meet that closed
// with none is its caller's to post.
//
// Mutation: let any later place replace the first, and a room written to after
// the task is where the page sends a reader; take any seat's post, and eng's
// reply to the outcome is the outcome; go by who closed it, and the writer's post
// counts for nothing.
func TestAnOutcomesPlaceIsTheFirstUntilItIsOnTheWork(t *testing.T) {
	t.Parallel()
	at := opened.Add(time.Minute)
	open := joined(t)
	idle := func(m meet.Meet) meet.Meet {
		t.Helper()
		m, _, err := m.Close("", meet.CloseIdle, at)
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
		return m
	}
	put := outcome(t, open, "lead")
	closed, byEng, byARun := idle(put), idle(outcome(t, open, "eng")), idle(outcome(t, withRuns(t), "lead/turn-2"))
	gone, _, err := outcome(t, threeIn(t), "eng").Leave("eng", meet.ReasonEnded, at)
	if err != nil {
		t.Fatalf("Leave: %v", err)
	}
	gone = idle(gone)
	task, room := named.Item("t-1", "ENG-1"), named.RoomRef("room-1", "#launch")
	page := named.PageRef("page-1", "Release plan")

	inRoom, row, err := closed.PostOutcome("lead", room)
	if err != nil || inRoom.OutcomePosted == nil || *inRoom.OutcomePosted != (meet.Ref{Kind: named.Room, ID: "room-1"}) ||
		row.MeetID != open.ID || row.Seat != "lead" || row.On != room {
		t.Fatalf("lead's post in a room = %+v, row %+v, %v; want the room its place", inRoom.OutcomePosted, row, err)
	}
	onTask, row, err := inRoom.PostOutcome("lead", task)
	if err != nil || onTask.OutcomePosted == nil || *onTask.OutcomePosted != open.Work || row.On != task {
		t.Fatalf("lead's later post on the work = %+v, row %+v, %v; want the work its place", onTask.OutcomePosted, row, err)
	}
	if closed.OutcomePosted != nil || inRoom.OutcomePosted.ID != "room-1" {
		t.Error("a meet a post was recorded from says the post too")
	}
	for name, c := range map[string]struct {
		m    meet.Meet
		seat string
		on   named.Ref
		want error
	}{
		"a second place that is not the work": {inRoom, "lead", page, meet.ErrNoChange},
		"the first place again":               {inRoom, "lead", room, meet.ErrNoChange},
		"a room once it is on the work":       {onTask, "lead", room, meet.ErrNoChange},
		"the work again":                      {onTask, "lead", task, meet.ErrNoChange},
		"a seat that did not put it":          {closed, "eng", task, meet.ErrNoChange},
		"a meet still open with none put":     {open, "lead", task, meet.ErrNoOutcome},
		"its writer's before the close":       {put, "lead", task, nil},
		"the caller's where eng put it":       {byEng, "lead", task, meet.ErrNoChange},
		"the seat's where its run put it":     {byARun, "lead", task, nil},
		"the first left in, its writer gone":  {gone, "lead", task, nil},
		"its writer's own, though it left":    {gone, "eng", task, nil},
		"the second left in, its writer gone": {gone, "ops", task, meet.ErrNoChange},
		"the caller's where none was put":     {idle(open), "lead", task, nil},
		"another's where none was put":        {idle(open), "eng", task, meet.ErrNoChange},
	} {
		if _, _, err := c.m.PostOutcome(c.seat, c.on); !errors.Is(err, c.want) {
			t.Errorf("%s = %v, want %v", name, err, c.want)
		}
	}
	if _, _, err := closed.PostOutcome("lead", named.Ref{Kind: named.Page}); err == nil || errors.Is(err, meet.ErrNoChange) {
		t.Errorf("a post on nothing a line can name = %v, want it refused", err)
	}
}
