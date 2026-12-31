package builtin_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
)

// sweepMeet is the meet every sweep call names.
const sweepMeet = "0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c7a"

// meetSweepArgs is what each meet tool is called with: plain words, the
// sweep's meet, and the waits that hand what was said over.
func meetSweepArgs() map[string]map[string]any {
	return map[string]map[string]any{
		builtin.CallMeetTool: {"colleagues": []any{map[string]any{"handle": "agent-ceo"}},
			"summary": "a plain summary", "message": "a plain message"},
		builtin.SpeakInMeetTool:       {"meet_id": sweepMeet, "text": "plain", "wait": true},
		builtin.WaitInMeetTool:        {"meet_id": sweepMeet},
		builtin.LeaveMeetTool:         {"meet_id": sweepMeet},
		builtin.CloseMeetTool:         {"meet_id": sweepMeet, "meet_outcome": "plain"},
		builtin.AnswerMeetOutcomeTool: {"meet_id": sweepMeet, "done": false, "missing": "plain"},
		builtin.ReadMeetTool:          {"meet_id": sweepMeet},
	}
}

// sweepMeets is a meet whose every declared field holds words: agent-ceo
// speaks them, Crewlet's own message quotes them, a run of agent-cto the meet
// names by its key and the one that called it speak them, agent-ceo puts the outcome
// in them, a person with a seat and one with none say them from its page, and the
// summary is them. Whatever a call says in it, it hears them back.
type sweepMeets struct{ words string }

var sweepMeetAt = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// sweepMeetRun is the run of agent-cto that is in the sweep's meet by its key.
const sweepMeetRun = "0190f3a8-0000-7000-8000-0000000000b2"

func (d sweepMeets) heard() []builtin.MeetMessage {
	return []builtin.MeetMessage{
		{Seq: 2, From: "agent-ceo", Text: d.words, AsksAnswer: true, At: sweepMeetAt},
		{Seq: 3, Text: "Crewlet: " + d.words, At: sweepMeetAt},
		{Seq: 4, From: "agent-cto/" + sweepMeetRun, Text: d.words, At: sweepMeetAt},
		{Seq: 5, From: "agent-cto", Text: d.words, At: sweepMeetAt},
		{Seq: 6, From: "agent-ceo", Kind: types.MeetKindOutcome, Text: d.words, At: sweepMeetAt},
		{Seq: 7, From: "ada", FromKind: iam.ActorHuman, Text: d.words, At: sweepMeetAt},
		{Seq: 8, From: "grace.hopper", FromKind: iam.ActorOperator, Text: d.words, At: sweepMeetAt},
	}
}

// ending is what a call toward the meet's end hears back.
func (d sweepMeets) ending(seq int) (builtin.MeetEnding, error) {
	return builtin.MeetEnding{Seq: seq, Heard: builtin.MeetHeard{Messages: d.heard()}}, nil
}

func (sweepMeets) Call(context.Context, *turnctx.Turn, string, builtin.MeetCall) (builtin.MeetCalled, error) {
	return builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet), Seats: []builtin.MeetSeat{
		{Seat: "agent-ceo", Needed: true, State: meet.StateJoined, How: meet.HowRun}}}, nil
}

func (sweepMeets) Speak(context.Context, *turnctx.Turn, string, uuid.UUID, builtin.MeetSaid) (builtin.MeetSpoken, error) {
	return builtin.MeetSpoken{Seq: 1}, nil
}

func (d sweepMeets) Wait(context.Context, *turnctx.Turn, string, uuid.UUID, bool,
	time.Duration) (builtin.MeetHeard, error) {
	return builtin.MeetHeard{Messages: d.heard(), Ended: builtin.MeetHeardMessages}, nil
}

func (d sweepMeets) Leave(context.Context, *turnctx.Turn, string, uuid.UUID, string) (builtin.MeetGone, error) {
	return builtin.MeetGone{Closing: &builtin.MeetMessage{Seq: 9, Kind: types.MeetKindClosing,
		Text: "Crewlet: " + d.words, At: sweepMeetAt}}, nil
}

func (d sweepMeets) PutOutcome(context.Context, *turnctx.Turn, string, uuid.UUID, string) (builtin.MeetEnding, error) {
	return d.ending(9)
}

func (d sweepMeets) SayDone(context.Context, *turnctx.Turn, string, uuid.UUID) (builtin.MeetEnding, error) {
	return d.ending(0)
}

func (d sweepMeets) SayMissing(context.Context, *turnctx.Turn, string, uuid.UUID, string) (builtin.MeetEnding, error) {
	return d.ending(9)
}

func (d sweepMeets) CloseNow(context.Context, *turnctx.Turn, string, uuid.UUID) (builtin.MeetEnding, error) {
	return d.ending(0)
}

func (d sweepMeets) Read(context.Context, *turnctx.Turn, uuid.UUID, int) (builtin.MeetRead, error) {
	return builtin.MeetRead{Meet: sweepMeet, Summary: d.words, CalledBy: "agent-cto", OpenedAt: sweepMeetAt,
		ClosedAt: sweepMeetAt, ClosedBy: "agent-ceo", CloseReason: meet.CloseOutcome, Outcome: 6,
		Participants: []builtin.MeetSeat{{Seat: "agent-ceo", Needed: true, State: meet.StateJoined,
			How: meet.HowRun}, {Seat: "agent-cto/" + sweepMeetRun, State: meet.StateJoined, How: meet.HowRun}},
		Messages: d.heard()}, nil
}

// meetTool is the meet tool named, made over desk.
func meetTool(t *testing.T, desk builtin.MeetDesk, name string) tools.SeatCallable {
	t.Helper()
	for _, entry := range builtin.NewMeetTools(desk) {
		if entry.Name() == name {
			return entry.Tool.(tools.SeatCallable)
		}
	}
	t.Fatalf("NewMeetTools makes no %s", name)
	return nil
}

// A MEET'S WORDS REACH A MODEL FENCED AS THEIR WRITERS' WORDS, whatever call hands them
// over: a member's under its seat, never its run's key, at a colleague's trust, another
// run of the reader's own seat among them; a person's as theirs, by the seat they hold or
// as one who holds none; the reader's own as its own, and Crewlet's as the engine's. The
// summary, a name, is labelled by the envelope, and the turn is said to have read them all.
//
// Mutation: fence a message under the reader's own seat (own-writer), name a run's writer
// by its key or by the reader's seat alone, read a run's own words as a colleague's or a
// person's as an agent's, or answer what a call hears without fencing it, and this goes red.
func TestAMeetsWordsReachAModelFencedAsTheirWritersWords(t *testing.T) {
	t.Parallel()
	type wrote struct {
		fence string
		by    provenance.Author
	}
	// Each case is named by its tool in a literal, which the sweep's roster reads.
	check := func(t *testing.T, name, run string, want ...wrote) {
		t.Parallel()
		t.Helper()
		turn, b := readerTurn(t)
		turn.RunID = run
		got, err := meetTool(t, sweepMeets{words: sweepWords + " hello"}, name).CallForTurn(
			turnctx.WithJob(t.Context(), sweepJob), turn, meetSweepArgs()[name])
		if err != nil || got.Failed {
			t.Fatalf("%s = %+v, %v", name, got, err)
		}
		fences := provenance.Fences(got.Output, b)
		if len(fences) != len(want) {
			t.Fatalf("%s answered %d fences, want %d:\n%s", name, len(fences), len(want), got.Output)
		}
		for i, fence := range fences {
			if !strings.Contains(fence, sweepWords) || !strings.Contains(fence, "source=meet_message") ||
				!strings.Contains(fence, want[i].fence) {
				t.Errorf("%s: fence %d is not a meet's message by %s:\n%s", name, i, want[i].fence, fence)
			}
			if !slices.Contains(got.Read, want[i].by) {
				t.Errorf("%s: the turn is said to have read %+v, not %+v", name, got.Read, want[i].by)
			}
		}
		var answer struct {
			Provenance json.RawMessage `json:"provenance"`
		}
		if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || len(answer.Provenance) == 0 {
			t.Errorf("%s answered no envelope (%v):\n%s", name, err, got.Output)
		}
	}
	// A run of agent-cto the meet does not name, so it reads the meet back as the
	// seat's own place, and what it waits for is the others'.
	const caller = "0190f3a8-0000-7000-8000-0000000000a1"
	seat := func(trust, handle string) wrote {
		return wrote{"trust=" + trust + " authors=agent:" + handle + "]",
			provenance.Author{Kind: iam.ActorAgent, Seat: handle}}
	}
	ceo, engine := seat("colleague", "agent-ceo"), wrote{"authors=system]", provenance.Author{Kind: iam.ActorSystem}}
	otherRun, own := seat("colleague", "agent-cto"), seat("own", "agent-cto")
	ada := wrote{"trust=colleague authors=human:ada]", provenance.Author{Kind: iam.ActorHuman, Seat: "ada"}}
	seatless := wrote{"trust=colleague authors=operator]", provenance.Author{Kind: iam.ActorOperator}}
	heard := []wrote{ceo, engine, otherRun, otherRun, ceo, ada, seatless}
	t.Run("wait_in_meet", func(t *testing.T) { check(t, builtin.WaitInMeetTool, caller, heard...) })
	t.Run("speak_in_meet", func(t *testing.T) { check(t, builtin.SpeakInMeetTool, caller, heard...) })
	t.Run("close_meet", func(t *testing.T) { check(t, builtin.CloseMeetTool, caller, heard...) })
	t.Run("answer_meet_outcome", func(t *testing.T) {
		check(t, builtin.AnswerMeetOutcomeTool, caller, heard...)
	})
	t.Run("leave_meet", func(t *testing.T) { check(t, builtin.LeaveMeetTool, caller, engine) })
	t.Run("read_meet", func(t *testing.T) {
		check(t, builtin.ReadMeetTool, caller, ceo, engine, otherRun, own, ceo, ada, seatless)
	})
	t.Run("read_meet by the run it names", func(t *testing.T) {
		check(t, builtin.ReadMeetTool, sweepMeetRun, ceo, engine, own, otherRun, ceo, ada, seatless)
	})
}

// meetDesk is a desk recording what reached it and answering as told.
type meetDesk struct {
	sweepMeets
	refuse error
	called *builtin.MeetCall
	answer builtin.MeetCalled
	said   *builtin.MeetSaid
	spoken builtin.MeetSpoken
	heard  builtin.MeetHeard
	ending builtin.MeetEnding
	gone   builtin.MeetGone
	waits  []bool
	bounds []time.Duration
	// ends is each call toward the meet's end, with the words it said.
	ends []string
	// waitErr refuses a wait alone.
	waitErr error
}

func (d *meetDesk) Leave(context.Context, *turnctx.Turn, string, uuid.UUID, string) (builtin.MeetGone, error) {
	return d.gone, d.refuse
}

func (d *meetDesk) Call(_ context.Context, _ *turnctx.Turn, _ string, call builtin.MeetCall) (builtin.MeetCalled, error) {
	d.called = &call
	return d.answer, d.refuse
}

func (d *meetDesk) Speak(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, said builtin.MeetSaid) (builtin.MeetSpoken, error) {
	d.said = &said
	if d.spoken.Seq == 0 {
		return builtin.MeetSpoken{Seq: 4}, d.refuse
	}
	return d.spoken, d.refuse
}

func (d *meetDesk) Wait(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, park bool,
	bound time.Duration) (builtin.MeetHeard, error) {
	d.waits = append(d.waits, park)
	d.bounds = append(d.bounds, bound)
	return d.heard, cmp.Or(d.waitErr, d.refuse)
}

// ended is the end each of the four calls toward one comes to.
func (d *meetDesk) ended(call, words string) (builtin.MeetEnding, error) {
	d.ends = append(d.ends, strings.TrimSpace(call+" "+words))
	return d.ending, d.refuse
}

func (d *meetDesk) PutOutcome(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, outcome string) (builtin.MeetEnding, error) {
	return d.ended("put", outcome)
}

func (d *meetDesk) SayDone(context.Context, *turnctx.Turn, string, uuid.UUID) (builtin.MeetEnding, error) {
	return d.ended("done", "")
}

func (d *meetDesk) SayMissing(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, missing string) (builtin.MeetEnding, error) {
	return d.ended("missing", missing)
}

func (d *meetDesk) CloseNow(context.Context, *turnctx.Turn, string, uuid.UUID) (builtin.MeetEnding, error) {
	return d.ended("now", "")
}

// closingWord is Crewlet's last word in a meet, as a call hands it over.
func closingWord(said string) builtin.MeetMessage {
	return builtin.MeetMessage{Seq: 9, Kind: types.MeetKindClosing, Text: said, At: sweepMeetAt}
}

// A CALL THAT REACHED NOBODY IS NEVER ANSWERED AS A MEET TO TALK IN: the run is told the
// meet is closed, why each seat is not in it, and to write its question instead, with no
// meet's id to speak in.
//
// Mutation: answer a closed meet as a started one, and this goes red.
func TestACallThatReachedNobodyIsToldTheMeetIsClosed(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	desk := &meetDesk{answer: builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet), Closed: true, Seats: []builtin.MeetSeat{
		{Seat: "agent-ceo", State: meet.StateDeclined, Reason: meet.ReasonUnavailable}}}}
	got, _ := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(turnctx.WithJob(t.Context(), sweepJob), turn,
		map[string]any{"summary": "settle the release date", "message": "Can we ship on Friday?",
			"colleagues": []any{map[string]any{"handle": "agent-ceo"}}})
	if tools.RefusalOf(got) != tools.RefusalNotReady || strings.Contains(got.Output, sweepMeet) ||
		!strings.Contains(got.Output, "Nobody could be reached, so the meet is closed: agent-ceo cannot join") ||
		!strings.Contains(got.Output, "write your question") {
		t.Errorf("a call that reached nobody answered %v %q", tools.RefusalOf(got), got.Output)
	}
}

// WHOEVER MAY NOT HAVE GOT A MEMBER'S OWN WORDS IS NAMED TO THEIR WRITER, since nobody
// sends them again: a call's first message, to say again in the meet, and a leaving
// seat's reason, to write elsewhere, since it is out of the meet. Where everybody has
// them, neither answer says a word of it.
//
// Mutation: drop either name from its answer, and this goes red.
func TestAWriterIsToldWhoMayNotHaveItsWords(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), []string{builtin.SpeakInMeetTool})
	for _, unheard := range [][]string{nil, {"agent-ceo", "agent-cto/t2"}} {
		desk := &meetDesk{gone: builtin.MeetGone{Unheard: unheard}, answer: builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet),
			Unheard: unheard, Seats: []builtin.MeetSeat{{Seat: "agent-ceo", State: meet.StateJoined, How: meet.HowRun}}}}
		called, _ := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn,
			map[string]any{"summary": "settle the release date", "message": "Can we ship on Friday?",
				"colleagues": []any{map[string]any{"handle": "agent-ceo"}}})
		left, _ := meetTool(t, desk, builtin.LeaveMeetTool).CallForTurn(ctx, turn,
			map[string]any{"meet_id": sweepMeet, "why": "the release moved"})
		for answer, says := range map[string]string{
			called.Output: "agent-ceo, agent-cto/t2 may not have got your message: say it again to them alone",
			left.Output:   "agent-ceo and agent-cto/t2 may not have got your reason: where they need it, write it",
		} {
			if strings.Contains(answer, says) != (unheard != nil) || strings.Contains(answer, "may not") != (unheard != nil) {
				t.Errorf("%v did not get it: the writer is answered %q", unheard, answer)
			}
		}
		if called.Failed || left.Failed {
			t.Errorf("%v did not get it: the call failed %v, the leave failed %v", unheard, called.Failed, left.Failed)
		}
	}
}

// A CALLER IS TOLD WHERE A COLLEAGUE ON OTHER WORK JOINS THEM FROM, by its item, as they
// join in its run and as one starts in its session; one on the caller's own work is not.
//
// Mutation: say every colleague joins on the caller's work, and this goes red.
func TestACallerIsToldWhichWorkAColleagueIsMetOn(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	for says, seat := range map[string]builtin.MeetSeat{
		"agent-ceo joined in its run on ENG-2.":        {State: meet.StateJoined, How: meet.HowRun, On: "ENG-2"},
		"agent-ceo joined in its run on this work.":    {State: meet.StateJoined, How: meet.HowRun},
		"agent-ceo has a run starting for the meet.":   {State: meet.StateCalled, How: meet.HowStarted},
		"for the meet, in its session on acme/api#12.": {State: meet.StateCalled, How: meet.HowStarted, On: "acme/api#12"},
	} {
		seat.Seat = "agent-ceo"
		desk := &meetDesk{answer: builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet), Seats: []builtin.MeetSeat{seat}}}
		got, _ := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(turnctx.WithJob(t.Context(), sweepJob), turn,
			map[string]any{"summary": "settle the release date", "message": "Can we ship on Friday?",
				"colleagues": []any{map[string]any{"handle": "agent-ceo"}}})
		if got.Failed || !strings.Contains(got.Output, says) {
			t.Errorf("a caller whose colleague is met as %+v is told %q, want %q in it", seat, got.Output, says)
		}
	}
}

// A CALL SOME NEEDED SEAT CANNOT JOIN STARTS NOTHING AND NAMES EVERY SEAT. The
// engine's answer of no meet is a refusal the run is told as not ready: each
// seat named with what it could do or why it cannot, and the caller's two
// ways on (meet those who can and post for the rest, or write the question
// where it would be written), never a mark for its reader to obey: whoever
// reads the question weighs meeting itself. A meet that started answers its id
// and every seat's answer.
//
// Mutation: answer a call with no meet as started (refused-as-started), drop a
// seat from the refusal, lose the first message's asks_answer, or ask the
// caller to mark its question open to a meet, and this goes red.
func TestACallSomeNeededSeatCannotJoinStartsNothingAndNamesEverySeat(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := turnctx.WithJob(t.Context(), sweepJob)
	args := map[string]any{"summary": "settle the release date", "message": "Can we ship on Friday?",
		"colleagues": []any{map[string]any{"handle": "agent-ceo"}}}
	desk := &meetDesk{answer: builtin.MeetCalled{Seats: []builtin.MeetSeat{
		{Seat: "agent-ceo", Needed: true, State: meet.StateDeclined, Reason: meet.ReasonAtCapacity}}}}
	got, _ := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn, args)
	if tools.RefusalOf(got) != tools.RefusalNotReady || !strings.Contains(got.Output, "agent-ceo, whom you need, "+
		"cannot join: "+builtin.ReasonSaid(meet.ReasonAtCapacity)) || !strings.Contains(got.Output, builtin.MeetFallback) {
		t.Errorf("a call nobody needed could join answered %v %q", tools.RefusalOf(got), got.Output)
	}
	if strings.Contains(got.Output, "open to a meet") {
		t.Errorf("the refusal asks the caller to mark its question for its reader: %q", got.Output)
	}
	if desk.called == nil || len(desk.called.Colleagues) != 1 || !desk.called.Colleagues[0].Needed ||
		desk.called.Summary != "settle the release date" || !desk.called.AsksAnswer {
		t.Errorf("the desk was asked %+v, want agent-ceo needed with the summary, the first message "+
			"asking an answer by default", desk.called)
	}

	desk.answer = builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet), Seats: []builtin.MeetSeat{
		{Seat: "agent-ceo", Needed: true, State: meet.StateCalled, How: meet.HowStarted}}}
	got, _ = meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn, args)
	var started struct {
		Meet  string             `json:"meet_id"`
		Seats []builtin.MeetSeat `json:"seats"`
	}
	if err := json.Unmarshal([]byte(got.Output), &started); err != nil || got.Failed || started.Meet != sweepMeet ||
		len(started.Seats) != 1 || started.Seats[0].How != meet.HowStarted {
		t.Errorf("a started meet answered %q (%v)", got.Output, err)
	}
	args["asks_answer"] = false
	got, _ = meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn, args)
	if got.Failed || desk.called.AsksAnswer {
		t.Error("a first message that asks no answer reached the engine as asking one")
	}
}

// THE MEET TOOLS ACT ONLY FOR A SEAT'S EXECUTOR RUN AND HOLD THEIR ARGUMENTS: a call
// naming no job, or made for no seat, is refused before the engine is asked; a message past
// its bound is refused, never cut; a call names at least one colleague or run and at most
// meet.MaxColleagues, each colleague an agent other than the caller, a session of theirs by
// its turn id, and each run by its own, once, never the calling run; an outcome is answered
// done or with what is missing, never both or neither, and its words are never dropped by a
// close that puts none; and the engine's refusal is said as it words it, under its class.
//
// Mutation: cut a long message to fit (cut-message), let a person be called,
// let the calling run be named, drop a run's default need or a colleague's session, take a
// missing with a done, or act for a run of no seat, and this goes red.
func TestTheMeetToolsActOnlyForASeatsRunAndHoldTheirArguments(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := turnctx.WithJob(t.Context(), sweepJob)
	colleagues := func(handles ...string) []any {
		var out []any
		for _, h := range handles {
			out = append(out, map[string]any{"handle": h})
		}
		return out
	}
	runs := func(turns ...string) []any {
		var out []any
		for _, id := range turns {
			out = append(out, map[string]any{"turn_id": id})
		}
		return out
	}
	otherRun := "0190f3a8-0000-7000-8000-0000000000b2"
	var manyRuns []string
	for range meet.MaxColleagues {
		manyRuns = append(manyRuns, uuid.NewString())
	}
	long := strings.Repeat("a", steer.MaxWakeRunes+1)
	for name, tc := range map[string]struct {
		tool string
		ctx  context.Context
		args map[string]any
		want tools.Refusal
	}{
		"no job": {builtin.SpeakInMeetTool, t.Context(), map[string]any{"meet_id": sweepMeet, "text": "hi"},
			tools.RefusalUnavailable},
		"a message past its bound": {builtin.SpeakInMeetTool, ctx, map[string]any{"meet_id": sweepMeet,
			"text": long}, tools.RefusalInvalid},
		"no meet id": {builtin.WaitInMeetTool, ctx, map[string]any{}, tools.RefusalInvalid},
		"a summary of two lines": {builtin.CallMeetTool, ctx, map[string]any{"colleagues": colleagues("agent-ceo"),
			"summary": "one\ntwo", "message": "hi"}, tools.RefusalInvalid},
		"a first message past its bound": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": colleagues("agent-ceo"), "summary": "s", "message": long}, tools.RefusalInvalid},
		"a person called": {builtin.CallMeetTool, ctx, map[string]any{"colleagues": colleagues("founder"),
			"summary": "s", "message": "hi"}, tools.RefusalInvalid},
		"the caller's own seat": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": colleagues("agent-cto"), "summary": "s", "message": "hi"}, tools.RefusalInvalid},
		"a colleague twice": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": colleagues("agent-ceo", "agent-ceo"), "summary": "s", "message": "hi"},
			tools.RefusalInvalid},
		"a colleague's session by no turn id": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": []any{map[string]any{"handle": "agent-ceo", "turn_id": "ENG-2"}}, "summary": "s",
			"message": "hi"}, tools.RefusalInvalid},
		"too many colleagues": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": colleagues(slices.Repeat([]string{"agent-ceo"}, meet.MaxColleagues+1)...),
			"summary":    "s", "message": "hi"}, tools.RefusalInvalid},
		"nobody to meet": {builtin.CallMeetTool, ctx, map[string]any{"summary": "s", "message": "hi"},
			tools.RefusalInvalid},
		"a run with no turn id": {builtin.CallMeetTool, ctx, map[string]any{
			"runs": []any{map[string]any{"needed": true}}, "summary": "s", "message": "hi"}, tools.RefusalInvalid},
		"the calling run": {builtin.CallMeetTool, ctx, map[string]any{
			"runs": runs(turn.RunID), "summary": "s", "message": "hi"}, tools.RefusalInvalid},
		"a run twice": {builtin.CallMeetTool, ctx, map[string]any{
			"runs": runs(otherRun, otherRun), "summary": "s", "message": "hi"}, tools.RefusalInvalid},
		"too many colleagues and runs": {builtin.CallMeetTool, ctx, map[string]any{
			"colleagues": colleagues("agent-ceo"), "runs": runs(manyRuns...), "summary": "s", "message": "hi"},
			tools.RefusalInvalid},
		"an answer that is neither": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"missing": "the date"}, tools.RefusalInvalid},
		"not done, and nothing missing": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"done": false}, tools.RefusalInvalid},
		"done, and something missing": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"done": true, "missing": "the date"}, tools.RefusalInvalid},
		"what is missing past its bound": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"done": false, "missing": long}, tools.RefusalInvalid},
		"no outcome": {builtin.CloseMeetTool, ctx, map[string]any{"meet_id": sweepMeet}, tools.RefusalInvalid},
		"an outcome past its bound": {builtin.CloseMeetTool, ctx, map[string]any{"meet_id": sweepMeet,
			"meet_outcome": long}, tools.RefusalInvalid},
		"a close now with an outcome nobody was asked about": {builtin.CloseMeetTool, ctx, map[string]any{
			"meet_id": sweepMeet, "meet_outcome": "ship Friday", "now": true}, tools.RefusalInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			desk := &meetDesk{}
			got, err := meetTool(t, desk, tc.tool).CallForTurn(tc.ctx, turn, tc.args)
			if err != nil || tools.RefusalOf(got) != tc.want {
				t.Fatalf("%s answered %v %q (%v), want %s", tc.tool, tools.RefusalOf(got), got.Output, err, tc.want)
			}
			if desk.called != nil || desk.said != nil || desk.waits != nil || desk.ends != nil {
				t.Errorf("a refused call reached the engine")
			}
		})
	}
	desk := &meetDesk{}
	if _, err := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn, map[string]any{
		"runs": []any{map[string]any{"turn_id": strings.ToUpper(otherRun)},
			map[string]any{"turn_id": manyRuns[0], "needed": false}},
		"summary": "s", "message": "hi"}); err != nil || desk.called == nil ||
		!slices.Equal(desk.called.Runs, []builtin.MeetRun{{Turn: otherRun, Needed: true}, {Turn: manyRuns[0]}}) {
		t.Errorf("a call of two runs alone reached the engine as %+v (%v), want both as the engine mints "+
			"turn ids, the first needed", desk.called, err)
	}
	desk = &meetDesk{}
	if _, err := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn, map[string]any{
		"colleagues": []any{map[string]any{"handle": "agent-ceo", "turn_id": strings.ToUpper(otherRun)}},
		"summary":    "s", "message": "hi"}); err != nil || desk.called == nil ||
		!slices.Equal(desk.called.Colleagues, []builtin.MeetColleague{{Seat: "agent-ceo", Session: otherRun,
			Needed: true}}) {
		t.Errorf("a call about a session of agent-ceo's reached the engine as %+v (%v), want it named as the "+
			"engine mints turn ids", desk.called, err)
	}
	seatless, _ := readerTurn(t)
	seatless.RunID, seatless.Seat = turn.RunID, nil
	desk = &meetDesk{}
	got, _ := meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, seatless, map[string]any{
		"meet_id": sweepMeet, "text": "hi"})
	if tools.RefusalOf(got) != tools.RefusalUnavailable || desk.said != nil {
		t.Errorf("a run of no seat's executor answered %v %q, reaching the engine: %v", tools.RefusalOf(got),
			got.Output, desk.said != nil)
	}
	desk = &meetDesk{refuse: &builtin.MeetRefused{Reason: builtin.MeetRefusedEveryoneWaits,
		Said: "everyone else in the meet waits"}}
	got, _ = meetTool(t, desk, builtin.WaitInMeetTool).CallForTurn(ctx, turn, map[string]any{"meet_id": sweepMeet})
	if tools.RefusalOf(got) != tools.RefusalConflict || got.Output != "everyone else in the meet waits" {
		t.Errorf("the engine's refusal is said as %+v", got)
	}
}

// failedRead is a desk whose every read fails with err.
type failedRead struct {
	sweepMeets
	err error
}

func (d failedRead) Read(context.Context, *turnctx.Turn, uuid.UUID, int) (builtin.MeetRead, error) {
	return builtin.MeetRead{}, d.err
}

// A MEET READ THAT HEARD NOT EVERY NODE NEVER CALLS THE MEET UNKNOWN: the run
// is told a node keeping the history did not answer, under a cause a wait
// clears, and any other failed read is the meet's, never a read of Worklet.
//
// Mutation: tell an unheard read as any other failure, drop its wait mark, or
// word a failed read as Worklet's, and this goes red.
func TestAnUnheardMeetReadIsNeverCalledUnknown(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	args := map[string]any{"meet_id": sweepMeet}
	unheard := fmt.Errorf("engine: read meet without [data-2]: %w", builtin.ErrMeetUnheard)
	got, _ := meetTool(t, failedRead{err: unheard}, builtin.ReadMeetTool).CallForTurn(t.Context(), turn, args)
	if tools.RefusalOf(got) != tools.RefusalUnavailable || builtin.RetryAfter(got.Cause, time.Second) == 0 ||
		!strings.Contains(got.Output, "NOT an unknown meet") {
		t.Errorf("an unheard read answered %v %q", tools.RefusalOf(got), got.Output)
	}
	got, _ = meetTool(t, failedRead{err: errors.New("disk on fire")}, builtin.ReadMeetTool).CallForTurn(
		t.Context(), turn, args)
	if !got.Failed || strings.Contains(got.Output, "Worklet") || !strings.Contains(got.Output, "meet") {
		t.Errorf("a failed read answered %q", got.Output)
	}
}

// meetRunCtx is a call of a run offered every meet tool, by turn.
func meetRunCtx(t *testing.T) (context.Context, *turnctx.Turn, provenance.Boundary) {
	t.Helper()
	turn, b := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	return tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), builtin.MeetToolNames()), turn, b
}

// answeredNext is the `next` of a meet tool's answer.
func answeredNext(t *testing.T, got tools.Result) string {
	t.Helper()
	var answer struct {
		Next string `json:"next"`
	}
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || got.Failed || answer.Next == "" {
		t.Fatalf("a meet tool answered %q (%v)", got.Output, err)
	}
	return answer.Next
}

// A WAIT SAYS HOW IT ENDED AND WHAT TO DO NEXT. A parked run is told to end its
// turn; one ended by other mail is told the mail reaches it next; one that heard
// Crewlet's closing word is sent to that word for what is left, and asked for nothing
// else; and speaking with `wait` holds for the next message in the same call, never
// parking, unless its own message was the meet's last.
//
// Mutation: speak with wait without waiting (no-wait), wait in a meet the message
// closed, or ask a run that heard the close to weigh and answer, and this goes red.
func TestAWaitSaysHowItEndedAndWhatToDoNext(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	const over = "The meet is closed: its last message says how, and what is left to do."
	for name, tc := range map[string]struct {
		heard builtin.MeetHeard
		want  string
		whole bool
	}{
		"nothing yet": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardNothing}, want: "No message yet. Wait again " +
			"with `" + builtin.WaitInMeetTool + "`, park with `park`, or go on with your work: a message reaches you as " +
			"a note at your next step.", whole: true},
		"parked":     {heard: builtin.MeetHeard{Ended: builtin.MeetHeardParked}, want: "END YOUR TURN NOW"},
		"other mail": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardOtherMail}, want: "Other mail reached your run"},
		"a close heard": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
			{Seq: 4, From: "agent-ceo", Text: "Friday works"}, closingWord("Everyone in this meet is done.")}},
			want: over, whole: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			desk := &meetDesk{heard: tc.heard}
			got, _ := meetTool(t, desk, builtin.WaitInMeetTool).CallForTurn(ctx, turn,
				map[string]any{"meet_id": sweepMeet, "park": name == "parked"})
			next := answeredNext(t, got)
			if !strings.Contains(next, tc.want) || tc.whole && next != tc.want {
				t.Errorf("the wait answered %q, want it to say %q", next, tc.want)
			}
			if len(desk.waits) != 1 || desk.waits[0] != (name == "parked") || desk.bounds[0] <= 0 {
				t.Errorf("the desk was asked to wait %v for %v", desk.waits, desk.bounds)
			}
		})
	}
	desk := &meetDesk{heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages,
		Messages: []builtin.MeetMessage{{Seq: 5, From: "agent-ceo", Text: "Friday works"}}}}
	args := map[string]any{"meet_id": sweepMeet, "text": "Friday?", "asks_answer": true, "wait": true}
	got, _ := meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	if got.Failed || !strings.Contains(got.Output, "Friday works") || len(desk.waits) != 1 || desk.waits[0] ||
		desk.bounds[0] <= 0 || desk.said == nil || !desk.said.AsksAnswer {
		t.Errorf("speaking with wait answered %q after waits %v for %v, said %+v", got.Output, desk.waits,
			desk.bounds, desk.said)
	}
	word := closingWord("This meet's messages are spent, so the engine closed it.")
	desk = &meetDesk{spoken: builtin.MeetSpoken{Seq: 16, Closing: &word}}
	got, _ = meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	if next := answeredNext(t, got); next != over || desk.waits != nil || !strings.Contains(got.Output, "messages are spent") {
		t.Errorf("a message that was the meet's last answered %q after waits %v", got.Output, desk.waits)
	}
}

// A WAIT THAT HEARD NOTHING SAYS WHAT EACH OF THE OTHERS IS DOING, AND WHOM THE MEET
// WAITS FOR, so that waiting again, going on or closing without them is a choice: who
// was asked and has not answered, a person among them, and once their answer is late to
// go on without it; once an outcome is put, who is done with it and who
// is not. How to close it without them is said to a caller that is done itself, which
// could close it, and the caller the meet waits for is told that instead.
//
// Mutation: leave out what one is doing or a person asked, tell a late answer as one
// still awaited, name one that is done as not done, or offer the
// close to a caller that is not done, and this goes red.
func TestAWaitThatHeardNothingSaysWhatTheOthersAreDoing(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	const without = "If the meet should wait for them no longer, close it with `" + builtin.CloseMeetTool + "` and `now`."
	run := "agent-cto/" + sweepMeetRun
	for name, tc := range map[string]struct {
		heard   builtin.MeetHeard
		says    string
		without bool
		awaits  string
	}{
		"nobody was asked": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Doing: builtin.MeetDoingStart}}}, says: "Also in it: agent-ceo (its run is starting)."},
		"one was asked": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Owes: true, Doing: builtin.MeetDoingWork}, {Seat: run, Doing: builtin.MeetDoingWaitHere}}},
			says: "Asked and not answered yet: agent-ceo (at work). Also in it: " + run + " (waiting in this meet)."},
		"everyone was asked": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Owes: true, Doing: builtin.MeetDoingWaitElsewhere}, {Seat: run, Owes: true,
				Doing: builtin.MeetDoingEnded}}}, says: "Asked and not answered yet: agent-ceo (waiting for something " +
			"outside this meet) and " + run + " (its run has ended)."},
		"one waits for a person": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Owes: true, Doing: builtin.MeetDoingWaitPerson}}}, says: "Asked and not answered yet: " +
			"agent-ceo (waiting for a person's answer, and still reached by a message here)."},
		"some are done": {heard: builtin.MeetHeard{Outcome: 6, Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Done: true, Doing: builtin.MeetDoingWaitHere}, {Seat: run, Doing: builtin.MeetDoingWork}}},
			says:    "Done with the outcome in message 6: agent-ceo. Not done yet: " + run + " (at work).",
			without: true},
		"none is done": {heard: builtin.MeetHeard{Outcome: 6, Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Doing: builtin.MeetDoingUnknown}}}, says: "Nobody else in it is done with the outcome in " +
			"message 6 yet: agent-ceo (what it is doing could not be read).", without: true},
		"all but the caller are done": {heard: builtin.MeetHeard{Outcome: 6, Awaits: types.MeetAwaits{Seq: 6},
			Others: []builtin.MeetOther{{Seat: "agent-ceo", Done: true, Owes: true, Doing: builtin.MeetDoingWork}}},
			says: "Everyone else in it is done with the outcome in message 6: agent-ceo.", awaits: "The meet closes once " +
				"everyone in it is done with the outcome in message 6, and waits for you"},
		"the caller's own outcome": {heard: builtin.MeetHeard{Outcome: 6, Awaits: types.MeetAwaits{Seq: 6, Own: true},
			Others: []builtin.MeetOther{{Seat: "agent-ceo", Doing: builtin.MeetDoingWork}}},
			says:   "Nobody else in it is done with the outcome in message 6 yet: agent-ceo (at work).",
			awaits: "Your outcome in message 6 stands, and the meet waits for you"},
		"a person was asked": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Doing: builtin.MeetDoingWaitHere}}, Asked: []builtin.MeetAsked{{Name: "ada", Seq: 7}}},
			says: "Also in it: agent-ceo (waiting in this meet). No answer yet from ada, a person, to message 7."},
		"a person asked is late": {heard: builtin.MeetHeard{Others: []builtin.MeetOther{
			{Seat: "agent-ceo", Doing: builtin.MeetDoingWaitHere}}, Asked: []builtin.MeetAsked{
			{Name: "ada", Seq: 7, Late: true}, {Name: "grace.hopper", Seq: 8}}},
			says: "Also in it: agent-ceo (waiting in this meet). No answer yet from ada, a person, to message 7: the meet " +
				"waits for them no longer. Go on without it: say in the outcome what is still open, and ask it where the " +
				"work lives. No answer yet from grace.hopper, a person, to message 8."},
	} {
		tc.heard.Ended = builtin.MeetHeardNothing
		got, _ := meetTool(t, &meetDesk{heard: tc.heard}, builtin.WaitInMeetTool).CallForTurn(ctx, turn,
			map[string]any{"meet_id": sweepMeet})
		next := answeredNext(t, got)
		if !strings.Contains(next, "No message yet. "+tc.says+" Wait again") || strings.Contains(next, without) != tc.without {
			t.Errorf("%s: the wait answered %q, want it to say %q, the close without them %v", name, next, tc.says, tc.without)
		}
		if awaited := strings.Contains(next, "the meet waits for you") || strings.Contains(next, "waits for you:"); awaited !=
			(tc.awaits != "") || !strings.Contains(next, tc.awaits) {
			t.Errorf("%s: the wait answered %q, want it to say that the meet waits for the caller: %q", name, next, tc.awaits)
		}
	}
}

// WHAT A CALLER HEARD IT WEIGHS AND ANSWERS, and is told of the meet's outcome only
// what is left to do about it: to put one where none stands, or to say its word on the
// one that waits for it.
//
// Mutation: tell a caller to put an outcome while one stands, or drop what the meet
// waits for from what a caller that heard a message does next, and this goes red.
func TestAHeardMessageIsWeighedAndTheOutcomeTakenUpFromThere(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	put, word := "put the meet's outcome with `"+builtin.CloseMeetTool+"`", "waits for you"
	for name, tc := range map[string]struct {
		stands    int
		awaits    types.MeetAwaits
		put, word bool
	}{
		"no outcome stands":           {put: true},
		"one it is done with":         {stands: 3},
		"one that waits for its word": {stands: 3, awaits: types.MeetAwaits{Seq: 3}, word: true},
	} {
		got, _ := meetTool(t, &meetDesk{heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Outcome: tc.stands,
			Awaits: tc.awaits, Messages: []builtin.MeetMessage{{Seq: 5, From: "agent-ceo", Text: "Friday works"}}}},
			builtin.WaitInMeetTool).CallForTurn(ctx, turn, map[string]any{"meet_id": sweepMeet})
		if next := answeredNext(t, got); !strings.HasPrefix(next, "Weigh what they said") ||
			strings.Contains(next, put) != tc.put || strings.Contains(next, word) != tc.word {
			t.Errorf("%s: a run that heard a message is told %q", name, next)
		}
	}
}

// A PERSON'S MESSAGE IS HEARD WITH WHO THEY ARE, ahead of what to make of it and once
// for each of them: what they are to the run, that they are no member, whom the meet
// does not wait for and who may be gone, and how to ask them. A call it holds back says
// the same. A member's says nothing of it.
//
// Mutations, each red: hear it as a member's; say it after the weighing, for each message,
// or not to a call held back; leave out what they are to the run.
func TestAPersonsMessageIsHeardWithWhoTheyAre(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	heard := builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
		{Seq: 5, From: "ada", FromKind: iam.ActorHuman, Relation: steer.RelationLead, Text: "Ship on Monday instead."},
		{Seq: 6, From: "grace.hopper", FromKind: iam.ActorOperator, Relation: steer.RelationColleague, Text: "Or later."},
		{Seq: 7, From: "ada", FromKind: iam.ActorHuman, Relation: steer.RelationLead, Text: "No, Monday."},
		{Seq: 8, From: "agent-ceo", Relation: steer.RelationColleague, Text: "Monday works."}}}
	says := "ada leads this seat, and is not whom this turn works for. " + types.MeetPersonSaid("ada") + " " +
		"grace.hopper is a colleague, and not whom this turn works for. " + types.MeetPersonSaid("grace.hopper") + " "
	for name, tc := range map[string]struct {
		tool string
		desk *meetDesk
		args map[string]any
		want string
	}{
		"a wait": {builtin.WaitInMeetTool, &meetDesk{heard: heard}, nil, says + "Weigh what they said"},
		"a call held back": {builtin.AnswerMeetOutcomeTool, &meetDesk{ending: builtin.MeetEnding{Held: true, After: 4,
			Heard: heard}}, map[string]any{"done": true}, says + "Weigh it, then answer it"},
	} {
		args := map[string]any{"meet_id": sweepMeet}
		maps.Copy(args, tc.args)
		got, _ := meetTool(t, tc.desk, tc.tool).CallForTurn(ctx, turn, args)
		if next := answeredNext(t, got); !strings.Contains(next, tc.want) || strings.Count(next, "is a person") != 2 ||
			strings.Contains(next, "agent-ceo") {
			t.Errorf("%s heard two people and a member, and is told %q; want it to say %q", name, next, tc.want)
		}
	}
	heard.Messages = heard.Messages[3:]
	got, _ := meetTool(t, &meetDesk{heard: heard}, builtin.WaitInMeetTool).CallForTurn(ctx, turn,
		map[string]any{"meet_id": sweepMeet})
	if next := answeredNext(t, got); !strings.HasPrefix(next, "Weigh what they said") {
		t.Errorf("a member's message is told as %q", next)
	}
}

// AN OUTCOME PUT WAITS FOR WHAT COMES OF IT, for a wait's bound and never parking,
// unless its caller goes on with its work: then it is told who else is in the meet. One
// that closed the meet, or was held, waits for nothing. Either way the caller learns
// which message its outcome is and that by it it is done.
//
// Mutation: wait whatever `wait` says, wait after an outcome that closed the meet, or
// leave the outcome's number out, and this goes red.
func TestAnOutcomePutWaitsForWhatComesOfIt(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	const said = "Your outcome is message 4, and by it you are done."
	others := []builtin.MeetOther{{Seat: "agent-ceo", Doing: builtin.MeetDoingWork}}
	for name, tc := range map[string]struct {
		args   map[string]any
		ending builtin.MeetEnding
		waits  bool
		says   []string
	}{
		"by default": {ending: builtin.MeetEnding{Seq: 4}, waits: true, says: []string{"No message yet."}},
		"asked to":   {args: map[string]any{"wait": true}, ending: builtin.MeetEnding{Seq: 4}, waits: true},
		"asked not to": {args: map[string]any{"wait": false}, ending: builtin.MeetEnding{Seq: 4, Heard: builtin.MeetHeard{
			Outcome: 4, Others: others}}, says: []string{said, "The meet goes on. Nobody else in it is done with the outcome " +
			"in message 4 yet: agent-ceo (at work).", "reach you as notes at your next step"}},
		"the meet closed by it": {ending: builtin.MeetEnding{Seq: 4, Heard: builtin.MeetHeard{Messages: []builtin.MeetMessage{
			closingWord("Everyone in this meet is done.")}}}, says: []string{"The meet is closed"}},
		"held": {ending: builtin.MeetEnding{Held: true, After: 3}, says: []string{"THIS CALL CHANGED NOTHING"}},
	} {
		desk := &meetDesk{ending: tc.ending, heard: builtin.MeetHeard{Ended: builtin.MeetHeardNothing}}
		args := map[string]any{"meet_id": sweepMeet, "meet_outcome": "ship Friday"}
		maps.Copy(args, tc.args)
		got, _ := meetTool(t, desk, builtin.CloseMeetTool).CallForTurn(ctx, turn, args)
		next := answeredNext(t, got)
		if !slices.Equal(desk.ends, []string{"put ship Friday"}) || (len(desk.waits) == 1) != tc.waits ||
			tc.waits && (desk.waits[0] || desk.bounds[0] <= 0) {
			t.Errorf("%s: the desk was asked %v, then to wait %v for %v; want a wait %v", name, desk.ends, desk.waits,
				desk.bounds, tc.waits)
		}
		var answer struct {
			Sent int `json:"sent"`
		}
		if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || answer.Sent != tc.ending.Seq {
			t.Errorf("%s: the outcome is answered as message %d (%v), want %d", name, answer.Sent, err, tc.ending.Seq)
		}
		for _, want := range tc.says {
			if !strings.Contains(next, want) {
				t.Errorf("%s: an outcome put answered %q, want it to say %q", name, next, want)
			}
		}
	}
	desk := &meetDesk{ending: builtin.MeetEnding{Seq: 4}, waitErr: errors.New("the record did not answer")}
	got, _ := meetTool(t, desk, builtin.CloseMeetTool).CallForTurn(ctx, turn, map[string]any{"meet_id": sweepMeet,
		"meet_outcome": "ship Friday"})
	if next := answeredNext(t, got); !strings.HasPrefix(next, said+" The wait after it did not start:") {
		t.Errorf("an outcome put whose wait was refused answered %q", next)
	}
}

// A CALL TOWARD THE MEET'S END THAT WAS HELD SAYS THAT IT CHANGED NOTHING, WITH WHAT
// WAS SAID: the message its caller had not been handed, fenced as its writer's, or where
// it is read, and that the same call may be made again. One that meanwhile heard the
// meet's close asks for none.
//
// Mutation: answer it as a call that took, drop where a message not handed over is read,
// or ask for another call in a meet that is over, and this goes red.
func TestAHeldCallSaysItChangedNothingAndWhatWasSaid(t *testing.T) {
	t.Parallel()
	const nothing = "THIS CALL CHANGED NOTHING"
	calls := map[string]struct {
		tool string
		args map[string]any
	}{
		"an outcome put": {builtin.CloseMeetTool, map[string]any{"meet_outcome": "ship Friday"}},
		"a close now":    {builtin.CloseMeetTool, map[string]any{"now": true}},
		"a done":         {builtin.AnswerMeetOutcomeTool, map[string]any{"done": true}},
	}
	for name, tc := range map[string]struct {
		heard  builtin.MeetHeard
		says   []string
		closed bool
	}{
		"handed over": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
			{Seq: 4, From: "agent-ceo", Text: "not on a Friday"}}}, says: []string{nothing, "It is in `messages`."}},
		"still to be handed over": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardOtherMail}, says: []string{nothing,
			"a note at your next step, or read it now with `" + builtin.ReadMeetTool + "` and `after` 3."}},
		"closed meanwhile": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
			closingWord("agent-ceo closed this meet.")}}, says: []string{"The meet is closed: its last message says how"},
			closed: true},
	} {
		for made, call := range calls {
			ctx, turn, b := meetRunCtx(t)
			desk := &meetDesk{ending: builtin.MeetEnding{Held: true, After: 3, Heard: tc.heard}}
			args := map[string]any{"meet_id": sweepMeet}
			maps.Copy(args, call.args)
			got, err := meetTool(t, desk, call.tool).CallForTurn(ctx, turn, args)
			next := answeredNext(t, got)
			if err != nil || strings.Contains(next, nothing) == tc.closed ||
				strings.Contains(next, "call `"+call.tool+"` again") == tc.closed || desk.waits != nil {
				t.Errorf("%s, %s: answered %q, %v after waits %v; want it held %v", made, name, next, err, desk.waits,
					!tc.closed)
			}
			for _, want := range tc.says {
				if !strings.Contains(next, want) {
					t.Errorf("%s, %s: answered %q, want it to say %q", made, name, next, want)
				}
			}
			if fences := provenance.Fences(got.Output, b); len(fences) != len(tc.heard.Messages) {
				t.Errorf("%s, %s: answered %d fences for %d messages: %q", made, name, len(fences),
					len(tc.heard.Messages), got.Output)
			}
		}
	}
}

// AN ANSWER TO THE OUTCOME IS THE DESK'S TO RECORD, AND SAYS WHAT IT DID AND WHO IS NOT
// DONE YET. Done records it; what is missing is told to everyone; a close now closes on
// the outcome that stands. Who gave its word is not asked for it again in the same
// breath.
//
// Mutation: swap done and missing on their way to the desk, or ask a caller for the word
// it just gave, and this goes red.
func TestAnAnswerToTheOutcomeSaysWhatItDid(t *testing.T) {
	t.Parallel()
	ctx, turn, _ := meetRunCtx(t)
	word := closingWord("You closed this meet on the outcome in message 4, without waiting for agent-ceo.")
	open := builtin.MeetHeard{Outcome: 4, Others: []builtin.MeetOther{{Seat: "agent-ceo", Doing: builtin.MeetDoingWork}}}
	asked := open
	asked.Awaits = types.MeetAwaits{Seq: 4}
	for name, tc := range map[string]struct {
		tool   string
		args   map[string]any
		ending builtin.MeetEnding
		asks   string
		says   string
	}{
		"done": {builtin.AnswerMeetOutcomeTool, map[string]any{"done": true}, builtin.MeetEnding{Heard: open}, "done",
			"You are done with the outcome. The meet goes on. Nobody else in it is done with the outcome in message 4 yet: " +
				"agent-ceo (at work)."},
		"missing": {builtin.AnswerMeetOutcomeTool, map[string]any{"done": false, "missing": "the date"},
			builtin.MeetEnding{Seq: 5, Heard: asked}, "missing the date", "Everyone in the meet is told what is missing. The " +
				"meet goes on. Nobody else in it is done with the outcome in message 4 yet: agent-ceo (at work)."},
		"now": {builtin.CloseMeetTool, map[string]any{"now": true}, builtin.MeetEnding{Heard: builtin.MeetHeard{
			Messages: []builtin.MeetMessage{word}}}, "now", "The meet is closed: its last message says how"},
	} {
		desk := &meetDesk{ending: tc.ending}
		args := map[string]any{"meet_id": sweepMeet}
		maps.Copy(args, tc.args)
		got, _ := meetTool(t, desk, tc.tool).CallForTurn(ctx, turn, args)
		next := answeredNext(t, got)
		if !slices.Equal(desk.ends, []string{tc.asks}) || desk.waits != nil || !strings.HasPrefix(next, tc.says) ||
			strings.Contains(next, "waits for you") {
			t.Errorf("%s: the desk was asked %q, waits %v, and the call answered %q, want %q", name, desk.ends, desk.waits,
				next, tc.says)
		}
	}
}

// EVERY MEET TOOL SAYS WHETHER IT READS AND WHETHER IT ACTS. The delivery
// check counts a call as acting by its annotations (docs/concepts/
// tool-capabilities.md): a wait and a read are reads, every other meet tool
// changes what colleagues are told and declares it, and none is left
// unannotated, which reads as neither.
//
// Mutation: hand any entry over unannotated, and this goes red.
func TestEveryMeetToolSaysWhetherItReadsAndWhetherItActs(t *testing.T) {
	t.Parallel()
	entries := builtin.NewMeetTools(sweepMeets{})
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
		reads := entry.Name() == builtin.WaitInMeetTool || entry.Name() == builtin.ReadMeetTool
		a := entry.Annotations
		switch {
		case reads && a.ReadOnly != mcp.Yes:
			t.Errorf("%s reads and is annotated %+v", entry.Name(), a)
		case !reads && (a.ReadOnly != mcp.No || a.OpenWorld != mcp.Yes):
			t.Errorf("%s acts and is annotated %+v", entry.Name(), a)
		}
	}
	if !slices.Equal(names, builtin.MeetToolNames()) {
		t.Errorf("NewMeetTools makes %v, want %v", names, builtin.MeetToolNames())
	}
	if builtin.NewMeetTools(nil) != nil {
		t.Error("a node with no desk is handed meet tools")
	}
}

// A SPOKEN MESSAGE SAYS WHOM IT WENT TO AND WHO IS OUT OF THE MEET. Whether
// each member's run takes it is decided later on its node, so the answer says
// only what the send knew: the message's number, its recipients, the members
// out of the meet with why, where a person it names reads it, and whether the meet waits
// for the speaker's own word on its outcome.
//
// Mutation: drop the recipients, the absent members, a person's page or that word from
// the answer, and this goes red.
func TestASpokenMessageSaysWhomItWentToAndWhoIsOutOfTheMeet(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), builtin.MeetToolNames())
	desk := &meetDesk{spoken: builtin.MeetSpoken{Seq: 6, To: []string{"agent-ceo"},
		Absent: []builtin.MeetAbsent{{Seat: "agent-cto", Reason: meet.ReasonLeft}}}}
	args := map[string]any{"meet_id": sweepMeet, "text": "Friday?"}
	got, _ := meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	var answer struct {
		Sent   int                  `json:"sent"`
		To     []string             `json:"to"`
		Absent []builtin.MeetAbsent `json:"absent"`
	}
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || got.Failed || answer.Sent != 6 ||
		!slices.Equal(answer.To, []string{"agent-ceo"}) || len(answer.Absent) != 1 ||
		answer.Absent[0] != (builtin.MeetAbsent{Seat: "agent-cto", Reason: meet.ReasonLeft}) {
		t.Errorf("a sent message answered %q (%v)", got.Output, err)
	}
	if next := answeredNext(t, got); strings.Contains(next, "waits for you") {
		t.Errorf("a speaker the meet waits for nothing from is told %q", next)
	}
	desk.spoken.Awaits = types.MeetAwaits{Seq: 5, Own: true}
	got, _ = meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	if next := answeredNext(t, got); !strings.Contains(next, "Your outcome in message 5 stands, and the meet waits for you") {
		t.Errorf("a speaker the meet waits for is told %q", next)
	}
	desk.spoken = builtin.MeetSpoken{Seq: 7, People: []string{"ada"}}
	args["to"] = []any{"ada"}
	got, _ = meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	if next := answeredNext(t, got); !slices.Equal(desk.said.To, []string{"ada"}) ||
		!strings.HasPrefix(next, "Your message is sent. ada can read it on the meet's page, if they are still there.") {
		t.Errorf("a message to %v is told as %q, want it to say where a person reads it", desk.said.To, next)
	}
}

// A MEMBER STILL TO JOIN IS NEVER ANSWERED AS ABSENT: its run is starting, and is told of the
// message as it joins, so the answer lists it apart and, where the call does not wait to
// hear it, says so in words. A speaker told that its colleague is out of the meet would
// close it, or say everything again.
//
// Mutation: leave the called members out of the answer, or out of its words, and this
// goes red.
func TestASpokenMessageSaysWhoIsStillToJoin(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), builtin.MeetToolNames())
	starting := "Still to join, with a run starting for each: agent-ceo and agent-cto. Each is told of your message " +
		"as it joins."
	for name, tc := range map[string]struct {
		desk *meetDesk
		wait bool
		says bool
	}{
		"without a wait":      {desk: &meetDesk{}, says: true},
		"its wait refused":    {desk: &meetDesk{waitErr: errors.New("the record did not answer")}, wait: true, says: true},
		"its wait heard them": {desk: &meetDesk{}, wait: true},
	} {
		tc.desk.spoken = builtin.MeetSpoken{Seq: 2, Called: []string{"agent-ceo", "agent-cto"}}
		got, _ := meetTool(t, tc.desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn,
			map[string]any{"meet_id": sweepMeet, "text": "Friday?", "wait": tc.wait})
		var answer struct {
			Called []string        `json:"called"`
			Absent json.RawMessage `json:"absent"`
			Next   string          `json:"next"`
		}
		if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || got.Failed || answer.Absent != nil ||
			!slices.Equal(answer.Called, []string{"agent-ceo", "agent-cto"}) ||
			strings.Contains(answer.Next, starting) != tc.says {
			t.Errorf("%s: a message two members are still to join for answered %q (%v)", name, got.Output, err)
		}
	}
}
