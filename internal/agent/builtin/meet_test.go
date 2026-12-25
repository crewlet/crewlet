package builtin_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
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
		builtin.CloseMeetTool:         {"meet_id": sweepMeet, "meet_outcome": "plain", "wait": true},
		builtin.AnswerMeetOutcomeTool: {"meet_id": sweepMeet, "verdict": string(meet.VerdictConfirm)},
		builtin.ReadMeetTool:          {"meet_id": sweepMeet},
	}
}

// sweepMeets is a meet whose every declared field holds words: agent-ceo
// speaks them, Crewlet's own message quotes them, a run of agent-cto the meet
// names by its key and the one that called it speak them, agent-ceo objects with
// them, and the summary and the outcome are them.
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
	}
}

func (d sweepMeets) answers() []builtin.MeetAnswer {
	return []builtin.MeetAnswer{{Seat: "agent-ceo", Verdict: meet.VerdictObject, Reason: d.words, At: sweepMeetAt}}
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

func (sweepMeets) Leave(context.Context, *turnctx.Turn, string, uuid.UUID, string) ([]string, error) {
	return nil, nil
}

func (d sweepMeets) Close(context.Context, *turnctx.Turn, string, uuid.UUID, string,
	time.Duration) (builtin.MeetAnswered, error) {
	return builtin.MeetAnswered{Answers: d.answers()}, nil
}

func (sweepMeets) Answer(context.Context, *turnctx.Turn, string, uuid.UUID, meet.Verdict, string) error {
	return nil
}

func (d sweepMeets) Read(context.Context, *turnctx.Turn, uuid.UUID, int) (builtin.MeetRead, error) {
	return builtin.MeetRead{Meet: sweepMeet, Summary: d.words, CalledBy: "agent-cto", OpenedAt: sweepMeetAt,
		ClosedAt: sweepMeetAt, ClosedBy: "agent-ceo", CloseReason: meet.CloseOutcome, MeetOutcome: d.words,
		Participants: []builtin.MeetSeat{{Seat: "agent-ceo", Needed: true, State: meet.StateJoined,
			How: meet.HowRun}, {Seat: "agent-cto/" + sweepMeetRun, State: meet.StateJoined, How: meet.HowRun}},
		Messages: d.heard(), Answers: d.answers()}, nil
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

// A MEET'S WORDS REACH A MODEL FENCED AS THEIR WRITERS' WORDS. What a
// member said in a meet, an objection's reason and an outcome reach the run
// each in one fence of a meet's message naming the seat that wrote it, never the
// key of the run that did, at a colleague's trust, another run of the reader's
// own seat among them; the reader's own words are those of its member alone, the
// seat's own place or the run the meet names by its key. Crewlet's own message is
// fenced as the engine's, and the summary, a name, is labelled by the envelope.
// The turn is said to have read every one of these writers.
//
// Mutation: fence a message under the reader's own seat (own-writer), name a
// run's writer by its key or by the reader's seat alone, read a run's own words as
// a colleague's, or answer a read without fencing the outcome, and this goes red.
func TestAMeetsWordsReachAModelFencedAsTheirWritersWords(t *testing.T) {
	t.Parallel()
	type wrote struct {
		fence string
		by    provenance.Author
	}
	check := func(t *testing.T, name, run string, args map[string]any, want []wrote) {
		t.Helper()
		turn, b := readerTurn(t)
		turn.RunID = run
		got, err := meetTool(t, sweepMeets{words: sweepWords + " hello"}, name).CallForTurn(
			turnctx.WithJob(t.Context(), sweepJob), turn, args)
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
	t.Run("wait_in_meet", func(t *testing.T) {
		t.Parallel()
		check(t, builtin.WaitInMeetTool, caller, meetSweepArgs()[builtin.WaitInMeetTool],
			[]wrote{ceo, engine, otherRun, otherRun})
	})
	t.Run("speak_in_meet", func(t *testing.T) {
		t.Parallel()
		check(t, builtin.SpeakInMeetTool, caller, meetSweepArgs()[builtin.SpeakInMeetTool],
			[]wrote{ceo, engine, otherRun, otherRun})
	})
	t.Run("close_meet", func(t *testing.T) {
		t.Parallel()
		check(t, builtin.CloseMeetTool, caller, meetSweepArgs()[builtin.CloseMeetTool], []wrote{ceo})
	})
	t.Run("read_meet", func(t *testing.T) {
		t.Parallel()
		check(t, builtin.ReadMeetTool, caller, meetSweepArgs()[builtin.ReadMeetTool],
			[]wrote{ceo, ceo, engine, otherRun, own, ceo})
	})
	t.Run("read_meet by the run it names", func(t *testing.T) {
		t.Parallel()
		check(t, builtin.ReadMeetTool, sweepMeetRun, meetSweepArgs()[builtin.ReadMeetTool],
			[]wrote{ceo, ceo, engine, own, otherRun, ceo})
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
	closed builtin.MeetAnswered
	waits  []bool
	bounds []time.Duration
	asked  []string
	// unheard is who did not get a leaving seat's reason.
	unheard []string
	// waitErr refuses a wait alone.
	waitErr error
}

func (d *meetDesk) Leave(context.Context, *turnctx.Turn, string, uuid.UUID, string) ([]string, error) {
	return d.unheard, d.refuse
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

func (d *meetDesk) Close(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, _ string,
	bound time.Duration) (builtin.MeetAnswered, error) {
	d.bounds = append(d.bounds, bound)
	return d.closed, d.refuse
}

func (d *meetDesk) Answer(_ context.Context, _ *turnctx.Turn, _ string, _ uuid.UUID, verdict meet.Verdict, reason string) error {
	d.asked = []string{string(verdict), reason}
	return d.refuse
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
		desk := &meetDesk{unheard: unheard, answer: builtin.MeetCalled{Meet: uuid.MustParse(sweepMeet),
			Unheard: unheard, Seats: []builtin.MeetSeat{{Seat: "agent-ceo", State: meet.StateJoined, How: meet.HowRun}}}}
		called, _ := meetTool(t, desk, builtin.CallMeetTool).CallForTurn(ctx, turn,
			map[string]any{"summary": "settle the release date", "message": "Can we ship on Friday?",
				"colleagues": []any{map[string]any{"handle": "agent-ceo"}}})
		left, _ := meetTool(t, desk, builtin.LeaveMeetTool).CallForTurn(ctx, turn,
			map[string]any{"meet_id": sweepMeet, "why": "the release moved"})
		for answer, says := range map[string]string{
			called.Output: "agent-ceo, agent-cto/t2 may not have got your message: say it again to them alone",
			left.Output:   "agent-ceo, agent-cto/t2 may not have got your reason: where they need it, write it",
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

// THE MEET TOOLS ACT ONLY FOR A SEAT'S EXECUTOR RUN AND HOLD THEIR ARGUMENTS:
// a call naming no job, or made for no seat, is refused as unavailable before
// the engine is asked; a message past its bound is refused, never cut; a
// summary is one line; a call names at least one colleague or run and at most
// meet.MaxColleagues of both, each colleague an agent other than the caller
// and each run by its turn id, once, never the calling run; an objection
// carries its reason; and the engine's refusal is said as it words it, under
// its class.
//
// Mutation: cut a long message to fit (cut-message), let a person be called,
// let the calling run be named, drop a run's default need, or act for a run
// of no seat, and this goes red.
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
		"an objection with no reason": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"verdict": string(meet.VerdictObject)}, tools.RefusalInvalid},
		"a verdict it does not take": {builtin.AnswerMeetOutcomeTool, ctx, map[string]any{"meet_id": sweepMeet,
			"verdict": "maybe"}, tools.RefusalInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			desk := &meetDesk{}
			got, err := meetTool(t, desk, tc.tool).CallForTurn(tc.ctx, turn, tc.args)
			if err != nil || tools.RefusalOf(got) != tc.want {
				t.Fatalf("%s answered %v %q (%v), want %s", tc.tool, tools.RefusalOf(got), got.Output, err, tc.want)
			}
			if desk.called != nil || desk.said != nil || desk.waits != nil || desk.bounds != nil ||
				desk.asked != nil {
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

// A WAIT SAYS HOW IT ENDED AND WHAT TO DO NEXT. A wait at its bound names the
// seats that owe an answer and leaves the run its choice; a parked run is told
// to end its turn; one ended by other mail is told the mail reaches it next; one
// that heard Crewlet's closing word is sent to that word for whether it is asked to
// answer an outcome, with the tools to read and to answer one; and speaking
// with `wait` holds for the next message in the same call, never parking.
//
// Mutation: speak with wait without waiting (no-wait), close with a bound
// whatever `wait` says, drop the owed seats from a wait at its bound, or tell
// every run that heard a close to answer its outcome, and this goes red.
func TestAWaitSaysHowItEndedAndWhatToDoNext(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	ctx := tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), builtin.MeetToolNames())
	for name, tc := range map[string]struct {
		heard builtin.MeetHeard
		want  string
	}{
		"at its bound": {builtin.MeetHeard{Ended: builtin.MeetHeardNothing, Owed: []string{"agent-ceo"}}, "Not answered yet: agent-ceo."},
		"parked":       {builtin.MeetHeard{Ended: builtin.MeetHeardParked}, "END YOUR TURN NOW"},
		"other mail":   {builtin.MeetHeard{Ended: builtin.MeetHeardOtherMail}, "Other mail reached your run"},
		"a close heard": {builtin.MeetHeard{Ended: builtin.MeetHeardMessages,
			Messages: []builtin.MeetMessage{{Seq: 5, Text: "agent-ceo closed this meet.", Closing: true}}},
			"The meet is closed: its last message says how, and what is asked of you. Read the outcome, where it " +
				"has one, with `" + builtin.ReadMeetTool + "`. Where you are asked to confirm or object, do it with `" +
				builtin.AnswerMeetOutcomeTool + "`."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			desk := &meetDesk{heard: tc.heard}
			got, _ := meetTool(t, desk, builtin.WaitInMeetTool).CallForTurn(ctx, turn,
				map[string]any{"meet_id": sweepMeet, "park": name == "parked"})
			if got.Failed || !strings.Contains(got.Output, tc.want) {
				t.Errorf("the wait answered %q, want it to say %q", got.Output, tc.want)
			}
			if len(desk.waits) != 1 || desk.waits[0] != (name == "parked") || desk.bounds[0] <= 0 {
				t.Errorf("the desk was asked to wait %v for %v", desk.waits, desk.bounds)
			}
		})
	}
	desk := &meetDesk{heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages,
		Messages: []builtin.MeetMessage{{Seq: 5, From: "agent-ceo", Text: "Friday works"}}}}
	got, _ := meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, map[string]any{
		"meet_id": sweepMeet, "text": "Friday?", "asks_answer": true, "wait": true})
	if got.Failed || !strings.Contains(got.Output, "Friday works") || len(desk.waits) != 1 || desk.waits[0] ||
		desk.bounds[0] <= 0 || desk.said == nil || !desk.said.AsksAnswer {
		t.Errorf("speaking with wait answered %q after waits %v for %v, said %+v", got.Output, desk.waits,
			desk.bounds, desk.said)
	}
	// A CLOSE WAITS FOR THE ANSWERS only when asked to, for a wait's bound.
	for _, wait := range []bool{false, true} {
		desk := &meetDesk{}
		got, _ := meetTool(t, desk, builtin.CloseMeetTool).CallForTurn(ctx, turn, map[string]any{
			"meet_id": sweepMeet, "meet_outcome": "ship Friday", "wait": wait})
		if got.Failed || len(desk.bounds) != 1 || (desk.bounds[0] > 0) != wait {
			t.Errorf("a close with wait %v answered %q after waiting %v", wait, got.Output, desk.bounds)
		}
	}
	// AN OBJECTION WHOSE REASON WAS NOT READ is named, with where to read it:
	// the closer's post owes why.
	desk = &meetDesk{closed: builtin.MeetAnswered{Answers: []builtin.MeetAnswer{
		{Seat: "agent-ceo", Verdict: meet.VerdictObject}, {Seat: "agent-cto", Verdict: meet.VerdictConfirm}}}}
	got, _ = meetTool(t, desk, builtin.CloseMeetTool).CallForTurn(ctx, turn, map[string]any{
		"meet_id": sweepMeet, "meet_outcome": "ship Friday", "wait": true})
	want := "Why agent-ceo objected could not be read yet: read it with `" + builtin.ReadMeetTool + "`."
	if got.Failed || !strings.Contains(got.Output, want) {
		t.Errorf("a close with an unread objection answered %q, want it to say %q", got.Output, want)
	}
}

// A CLOSE THAT LEFT THE MEET OPEN SAYS SO, WITH WHAT WAS SAID: the message that had
// not reached the closer, fenced as its writer's, or where it is read, and that the
// meet is to be closed again. One that heard somebody else's close asks for none.
//
// Mutation: answer it as a closed meet, drop where a message not handed over is read,
// or ask for another close of a meet that is over, and this goes red.
func TestACloseThatLeftTheMeetOpenSaysWhatWasSaid(t *testing.T) {
	t.Parallel()
	const open = "THE MEET IS STILL OPEN"
	for name, tc := range map[string]struct {
		heard  builtin.MeetHeard
		says   []string
		closed bool
	}{
		"handed over": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
			{Seq: 4, From: "agent-ceo", Text: "not on a Friday"}}}, says: []string{open, "It is in `messages`.",
			"close the meet again"}},
		"still to be handed over": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardOtherMail}, says: []string{open,
			"a note at your next step, or read it now with `" + builtin.ReadMeetTool + "` and `after` 3."}},
		"closed meanwhile": {heard: builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
			{Seq: 5, Text: "agent-ceo closed this meet.", Closing: true}}}, says: []string{"The meet is closed: its " +
			"last message says how"}, closed: true},
	} {
		turn, b := readerTurn(t)
		turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
		ctx := tools.WithOffered(turnctx.WithJob(t.Context(), sweepJob), builtin.MeetToolNames())
		desk := &meetDesk{closed: builtin.MeetAnswered{Unread: &builtin.MeetUnread{Heard: tc.heard, After: 3}}}
		got, err := meetTool(t, desk, builtin.CloseMeetTool).CallForTurn(ctx, turn, map[string]any{
			"meet_id": sweepMeet, "meet_outcome": "ship Friday"})
		if err != nil || got.Failed || strings.Contains(got.Output, open) == tc.closed {
			t.Errorf("%s: the close answered %q, %v; want it said open %v", name, got.Output, err, !tc.closed)
		}
		for _, want := range tc.says {
			if !strings.Contains(got.Output, want) {
				t.Errorf("%s: the close answered %q, want it to say %q", name, got.Output, want)
			}
		}
		if fences := provenance.Fences(got.Output, b); len(fences) != len(tc.heard.Messages) {
			t.Errorf("%s: the close answered %d fences for %d messages: %q", name, len(fences),
				len(tc.heard.Messages), got.Output)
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
// out of the meet with why, and a send that spent the budget as the meet's
// close.
//
// Mutation: drop the recipients or the absent members from the answer, or
// answer a closing send as sent alone, and this goes red.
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
	desk.spoken.Closed = true
	got, _ = meetTool(t, desk, builtin.SpeakInMeetTool).CallForTurn(ctx, turn, args)
	if got.Failed || !strings.Contains(got.Output, "Crewlet closed the meet") {
		t.Errorf("a send that spent the budget answered %q", got.Output)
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
