package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A RUN IS OFFERED THE CALL OF A MEET ONLY WHERE IT MAY MAKE ONE: where the
// turns its call would start are within the delegation depth limit, as an
// ask's are, and its seat may call at least one agent colleague. A run one
// below the limit would start turns at it, so it is not offered the call; a
// seat with no other agent in the company has nobody to call.
//
// Mutation: compare the turn's own depth with the limit rather than the depth
// its call would start, or offer the call with nobody to call, and this goes
// red.
func TestARunMayCallAMeetOnlyWithinTheDepthLimitAndWithAColleagueToCall(t *testing.T) {
	t.Parallel()
	alone := &org.Organization{Name: "Solo", Roles: []*org.Role{
		{Name: "Founder", DeclaredHandle: "founder", Kind: org.KindHuman, Manages: []string{"cto"}},
		{Name: "CTO", DeclaredHandle: "cto"},
	}}
	alone.Normalize()
	limit := &config.Company{TurnEngine: config.TurnEngine{DelegationDepthLimit: 3}}
	for name, tc := range map[string]struct {
		chart *org.Organization
		depth int
		want  bool
	}{
		"at depth 0 with colleagues": {chart: audienceChart(t), want: true},
		"two below the limit":        {chart: audienceChart(t), depth: 1, want: true},
		"one below the limit":        {chart: audienceChart(t), depth: 2},
		"with nobody to call":        {chart: alone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{id: "n1"}
			e.epoch.current.Store(&Company{Org: tc.chart, Config: limit})
			turn := &turnctx.Turn{RunID: "t-1", Seat: tc.chart.SeatByHandle("cto"), Depth: tc.depth}
			if got := (&meetDesk{engine: e}).MayCall(t.Context(), turn); got != tc.want {
				t.Errorf("MayCall = %v, want %v", got, tc.want)
			}
		})
	}
}

// THE MEET CALLS COUNTER'S CATALOGUE ENTRY NAMES EVERY VALUE IT COUNTS, for
// [TestTheRunCallsCounterNamesEveryValueItCounts]'s reason: every outcome,
// every end of a wait and every refusal's reason.
//
// Mutation: add an outcome, a wait's end or a refusal without the catalogue's
// text, and this is red.
func TestTheMeetCallsCounterNamesEveryValueItCounts(t *testing.T) {
	t.Parallel()
	var shows string
	for _, in := range metrics.Catalogue() {
		if in.Name == metrics.SeatMeetCalls {
			shows = in.Shows
		}
	}
	if shows == "" {
		t.Fatalf("the catalogue has no entry for %s", metrics.SeatMeetCalls)
	}
	var counted []string
	for _, outcome := range meetCallOutcomes {
		counted = append(counted, string(outcome))
	}
	for _, end := range builtin.MeetWaitEnds {
		counted = append(counted, string(end))
	}
	for _, reason := range builtin.MeetRefusals {
		counted = append(counted, string(reason))
	}
	for _, value := range counted {
		if !strings.Contains(shows, "`"+value+"`") {
			t.Errorf("%s's catalogue text names no `%s`, a value it counts", metrics.SeatMeetCalls, value)
		}
	}
}

// deskTurn is turnID's run as a meet tool's call names it, and the job it is
// in as the rig's store holds it.
func (r *meetRig) deskTurn(t *testing.T, turnID string) (*turnctx.Turn, string) {
	t.Helper()
	return &turnctx.Turn{RunID: turnID}, r.row(t, turnID).LaunchID
}

// meetRefusedFor is err's refusal reason, "" for an error that is none.
func meetRefusedFor(err error) builtin.MeetRefusal {
	if refused, ok := errors.AsType[*builtin.MeetRefused](err); ok {
		return refused.Reason
	}
	return ""
}

// waitSeen is a close's wait's record, saying on watching when the wait
// begins.
type waitSeen struct {
	meetWatch
	watching chan struct{}
}

func (w waitSeen) Watch(ctx context.Context, id uuid.UUID) (<-chan meet.Meet, error) {
	close(w.watching)
	return w.meetWatch.Watch(ctx, id)
}

// A CLOSE TAKES THE MEET OFF THE CLOSER'S ROW ONLY ONCE ITS WAIT RETURNS. The
// close is recorded at once as the closer's, with its outcome's reason; the
// closer's row keeps the meet while it waits for the others' answers, and
// drops it once the last of them answers, the objection's reason read back.
//
// Mutation: drop the meet before the wait, keep it after, or close as the
// engine, and this goes red.
func TestACloseTakesTheMeetOffTheClosersRowOnlyOnceItsWaitReturns(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	desk := newMeetDesk(r.e)
	watching := make(chan struct{})
	desk.outcomes = waitSeen{meetWatch: desk.outcomes, watching: watching}
	if !slices.Contains(r.row(t, "lead-turn").Meets, m.ID) {
		t.Fatalf("the caller's row does not list the meet it called: %v", r.row(t, "lead-turn").Meets)
	}
	lead, leadJob := r.deskTurn(t, "lead-turn")
	type closed struct {
		got builtin.MeetAnswered
		err error
	}
	done := make(chan closed, 1)
	go func() {
		got, err := desk.Close(t.Context(), lead, leadJob, m.ID, "ship on Friday", time.Minute)
		done <- closed{got, err}
	}()
	eventually(t, "the close's wait for the answers to begin", func() bool {
		select {
		case <-watching:
			return true
		default:
			return false
		}
	})
	if got := r.meetOf(t, m.ID); got.ClosedBy != "lead" || got.CloseReason != meet.CloseOutcome {
		t.Fatalf("the meet closed by %q for %q, want lead's outcome", got.ClosedBy, got.CloseReason)
	}
	if !slices.Contains(r.row(t, "lead-turn").Meets, m.ID) {
		t.Errorf("the closer's row dropped the meet while its close waits for the answers")
	}
	swe, sweJob := r.deskTurn(t, "swe-work")
	if err := desk.Answer(t.Context(), swe, sweJob, m.ID, meet.VerdictObject, "Friday is a freeze"); err != nil {
		t.Fatalf("swe's objection: %v", err)
	}
	end := <-done
	if end.err != nil || len(end.got.Owed) != 0 || len(end.got.Answers) != 1 ||
		end.got.Answers[0].Seat != "swe" || end.got.Answers[0].Verdict != meet.VerdictObject {
		t.Fatalf("the close answered %+v, %v; want swe's objection and nobody owing", end.got, end.err)
	}
	if slices.Contains(r.row(t, "lead-turn").Meets, m.ID) {
		t.Errorf("the closer's row still lists the meet after its close returned")
	}
}

// A MEET TOOL THAT FINDS THE MEET CLOSED SAYS HOW IT CLOSED, AND TAKES IT OFF THE
// RUN'S ROW, so its router leaves the meet's faster read. The closing word on its
// way then finds the run out of the meet, so the refusal is where the run hears
// who closed the meet and that it is asked to answer the outcome.
//
// Mutation: refuse the closed meet without its closing word, or without dropping
// it, and this goes red.
func TestAMeetToolThatFindsTheMeetClosedSaysHowItClosed(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	want := closingWord(r.closeRecord(t, m.ID, "lead"), "swe").Text
	swe, job := r.deskTurn(t, "swe-work")
	_, err := newMeetDesk(r.e).Speak(t.Context(), swe, job, m.ID, builtin.MeetSaid{Text: "and the canary?"})
	refused, ok := errors.AsType[*builtin.MeetRefused](err)
	if !ok || refused.Reason != builtin.MeetRefusedClosed || !strings.HasSuffix(refused.Said, want) {
		t.Fatalf("a speak in a closed meet answered %v, want it refused closed with %q", err, want)
	}
	if slices.Contains(r.row(t, "swe-work").Meets, m.ID) {
		t.Errorf("the run's row still lists the closed meet its call found")
	}
}

// A MESSAGE GOES ONLY TO THE OTHERS IN THE MEET, and says whom it reached: a
// `to` naming the speaker or a seat the meet never called is refused as
// invalid before anything is numbered, and a message to everyone reaches the
// joined seats.
//
// Mutation: drop the check of `to`, and the record's own refusal of it is said
// as a node's failure or as the speaker out of the meet: red.
func TestAMessageGoesOnlyToTheOthersInTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	desk := newMeetDesk(r.e)
	lead, job := r.deskTurn(t, "lead-turn")
	for _, to := range []string{"lead", "qa"} {
		_, err := desk.Speak(t.Context(), lead, job, m.ID, builtin.MeetSaid{Text: "Friday?", To: []string{to}})
		if meetRefusedFor(err) != builtin.MeetRefusedInvalid {
			t.Errorf("a message to %s answered %v, want it refused invalid", to, err)
		}
	}
	if seq := r.meetOf(t, m.ID).Seq; seq != 1 {
		t.Fatalf("the refused messages were numbered: the meet is at message %d", seq)
	}
	got, err := desk.Speak(t.Context(), lead, job, m.ID, builtin.MeetSaid{Text: "Friday?", AsksAnswer: true})
	if err != nil || got.Seq != 2 || !slices.Equal(got.To, []string{"swe"}) || got.Closed {
		t.Fatalf("a message to everyone answered %+v, %v; want message 2 to swe", got, err)
	}
}

// LEAVING SAYS THE SEAT'S REASON AS ITS OWN MESSAGE, counted as the seat's,
// then takes it out and off its run's row: with one seat left the meet
// closes, Crewlet's word last.
//
// Mutation: drop the reason's message, or keep the meet on the run's row, and
// this goes red.
func TestLeavingSaysTheReasonAsTheSeatsOwnMessage(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	lead, job := r.deskTurn(t, "lead-turn")
	if _, err := newMeetDesk(r.e).Leave(t.Context(), lead, job, m.ID, "the release moved"); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	got := r.meetOf(t, m.ID)
	if p, _ := got.Participant("lead"); p.State != meet.StateLeft || got.Open() ||
		got.CloseReason != meet.CloseEveryoneLeft || got.Seq != 3 || got.Used != 2 {
		t.Errorf("after the leave the meet is %+v; want lead left, the reason as message 2 and the close as 3",
			got)
	}
	if slices.Contains(r.row(t, "lead-turn").Meets, m.ID) {
		t.Errorf("the leaving run's row still lists the meet")
	}
}

// AN OUTCOME IS THE OTHERS' TO ANSWER, ONCE, AND ONLY A SEAT'S: an open meet's
// answer waits for its close, the closer's own is refused, a second is
// refused, and a meet Crewlet closed has no outcome to answer.
//
// Mutation: let the closer answer its own outcome, or answer a close with no
// outcome, and this goes red.
func TestAnOutcomeIsTheOthersToAnswerOnce(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	desk := newMeetDesk(r.e)
	lead, leadJob := r.deskTurn(t, "lead-turn")
	swe, sweJob := r.deskTurn(t, "swe-work")
	answer := func(turn *turnctx.Turn, job string, id uuid.UUID) builtin.MeetRefusal {
		return meetRefusedFor(desk.Answer(t.Context(), turn, job, id, meet.VerdictConfirm, ""))
	}
	if got := answer(swe, sweJob, m.ID); got != builtin.MeetRefusedNotClosed {
		t.Errorf("an answer to an open meet was %q, want not_closed", got)
	}
	if _, err := desk.Close(t.Context(), lead, leadJob, m.ID, "ship on Friday", 0); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := answer(lead, leadJob, m.ID); got != builtin.MeetRefusedInvalid {
		t.Errorf("the closer's answer to its own outcome was %q, want invalid", got)
	}
	if got := answer(swe, sweJob, m.ID); got != "" {
		t.Errorf("swe's answer was refused %q", got)
	}
	if got := answer(swe, sweJob, m.ID); got != builtin.MeetRefusedAnswered {
		t.Errorf("swe's second answer was %q, want answered", got)
	}
	idle := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-work"})
	if _, err := r.e.meets.Update(t.Context(), idle.ID, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Close("", meet.CloseIdle, time.Now())
		return next, err
	}); err != nil {
		t.Fatalf("closing the record: %v", err)
	}
	if got := answer(swe, sweJob, idle.ID); got != builtin.MeetRefusedInvalid {
		t.Errorf("an answer to a meet Crewlet closed was %q, want invalid", got)
	}
}

// A JOB NO LONGER RUNNING ACTS IN NO MEET: a call made in a job its run has
// moved past is refused caller_done before the meet is read.
//
// Mutation: act on the run whatever job the call names, and this goes red.
func TestAJobNoLongerRunningActsInNoMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	lead, _ := r.deskTurn(t, "lead-turn")
	_, err := newMeetDesk(r.e).Speak(t.Context(), lead, "an-earlier-job", m.ID, builtin.MeetSaid{Text: "hello"})
	if meetRefusedFor(err) != builtin.MeetRefusedCallerDone {
		t.Errorf("a speak from a past job answered %v, want caller_done", err)
	}
}

// EVERY REFUSAL THE RECORD OR THE WAIT GIVES IS SAID AS ITS OWN REASON, with a
// sentence for the run; an error that is no refusal is a node's failure.
//
// Mutation: map any of them to another reason, or a failure to a refusal, and
// this goes red.
func TestEveryRefusalOfTheRecordOrTheWaitIsSaidAsItsOwnReason(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]builtin.MeetRefusal{
		meet.ErrNoMeet: builtin.MeetRefusedUnknown,
		fmt.Errorf("%w: %q", meet.ErrNotParticipant, "qa"): builtin.MeetRefusedNotIn,
		errMeetLeft:              builtin.MeetRefusedLeft,
		meet.ErrClosed:           builtin.MeetRefusedClosed,
		meet.ErrNotClosed:        builtin.MeetRefusedNotClosed,
		meet.ErrAlreadyConfirmed: builtin.MeetRefusedAnswered,
		meet.ErrBudgetSpent:      builtin.MeetRefusedBudget,
		meet.ErrEveryoneWaits:    builtin.MeetRefusedEveryoneWaits,
		errHoldCut:               builtin.MeetRefusedCallerDone,
		errors.New("the store"):  "",
	} {
		if got, said := meetRefusalOf(err); got != want || (want != "" && said == "") {
			t.Errorf("%v is refused %q (%q), want %q", err, got, said, want)
		}
	}
}

// A READ OF A MEET IS ITS ROWS, THE MESSAGES PAST `after`, WITH THE RECORD'S
// SEATS WHILE IT IS KEPT: the record alone says which seat was needed, the
// rows alone hold the words, and a row this build cannot read cuts the read.
//
// Mutation: ignore `after`, take the seats from the rows over the record, or
// drop an unreadable row silently, and this goes red.
func TestAReadOfAMeetIsItsRowsWithTheRecordsSeats(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	row := func(p events.Payload) store.EventRecord {
		t.Helper()
		ev := events.NewFrom(p, events.TraceContext{})
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		return store.EventRecord{Type: p.EventType(), Time: at, Payload: raw}
	}
	rows := []store.EventRecord{
		row(&types.MeetCalled{MeetID: id, Caller: "lead", Seats: []string{"swe", "qa"}, Summary: "Friday"}),
		row(&types.MeetJoined{MeetID: id, Seat: "swe", How: string(meet.HowRun)}),
		row(&types.MeetDeclined{MeetID: id, Seat: "qa", Reason: string(meet.ReasonPaused)}),
		row(&types.MeetMessageSent{MeetID: id, Seq: 1, Sender: "lead", Content: "Friday?"}),
		row(&types.MeetMessageSent{MeetID: id, Seq: 2, Sender: "swe", Content: "a freeze"}),
		row(&types.MeetClosed{MeetID: id, ClosedBy: "lead", CloseReason: string(meet.CloseOutcome),
			Outcome: "Monday"}),
		row(&types.MeetConfirmed{MeetID: id, Seat: "swe", Verdict: string(meet.VerdictObject), Reason: "late"}),
		{Type: "meet_joined", Time: at, Payload: []byte("{")},
	}
	got, found := meetReadOf(id, rows, nil, 1)
	if !found || got.Summary != "Friday" || got.CalledBy != "lead" || got.MeetOutcome != "Monday" ||
		len(got.Messages) != 1 || got.Messages[0].Seq != 2 || len(got.Answers) != 1 ||
		got.Answers[0].Reason != "late" || got.Incomplete != meetReadCut {
		t.Fatalf("the read is %+v (found %v)", got, found)
	}
	if want := []builtin.MeetSeat{{Seat: "lead", State: meet.StateJoined, How: meet.HowRun},
		{Seat: "swe", State: meet.StateJoined, How: meet.HowRun},
		{Seat: "qa", State: meet.StateDeclined, Reason: meet.ReasonPaused}}; !slices.Equal(got.Participants, want) {
		t.Errorf("the rows' seats are %+v, want %+v", got.Participants, want)
	}
	record := meet.Meet{ID: id, Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
		{Seat: "swe", Needed: true, State: meet.StateJoined, How: meet.HowRun}}}
	got, _ = meetReadOf(id, rows, &record, 0)
	if len(got.Messages) != 2 || len(got.Participants) != 2 || !got.Participants[1].Needed {
		t.Errorf("with the record kept the read is %+v, want both messages and its seats", got)
	}
	if _, found := meetReadOf(id, nil, nil, 0); found {
		t.Errorf("a meet with no rows and no record was found")
	}
}

// A SEAT'S CLOSE IS TOLD TO EVERYONE ELSE, AND ITS ROW IS THE CLOSER'S:
// Crewlet's closing word reaches every other seat joined in the meet and not
// the closer, which knows, and the close's row names the closer's turn. What the
// meet keeps of the word, read by everybody, asks nobody for an answer.
//
// Mutation: deliver the word to the closer too, publish the close as the
// engine's, or keep the word as one seat was told it, and this goes red.
func TestASeatsCloseIsToldToEveryoneElseAsTheClosersRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	meets := meet.NewStore(coordmem.NewFleet())
	e := &Engine{id: "n1", backends: &Backends{Queue: q}, meets: meets, runSteers: &runSteers{now: time.Now}}
	e.epoch.current.Store(&Company{Org: audienceChart(t)})
	now := time.Now().UTC()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "cto", TurnID: "cto-turn"},
		Summary: "the release"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled},
		{Seat: "qa", State: meet.StateCalled}}, now)
	for _, seat := range []string{"swe", "qa"} {
		if err == nil {
			m, _, err = m.Join(seat, meet.HowRun, "job-"+seat, seat+"-turn", now)
		}
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}
	final, err := m.CloseSaid("swe", meet.CloseOutcome, now)
	if err == nil {
		err = meets.Create(ctx, final)
	}
	if err != nil {
		t.Fatalf("the close: %v", err)
	}
	if err := e.sendOwed(ctx, final, wordSaid{at: now, by: meetWriter{Seat: "swe", TurnID: "swe-turn"}}); err != nil {
		t.Fatalf("sendOwed: %v", err)
	}
	wake := func(seat string) uuid.UUID {
		return uuid.NewSHA1(meetWakeNamespace, []byte(m.ID.String()+"/"+strconv.Itoa(final.Seq)+"/"+seat))
	}
	told := map[uuid.UUID]bool{}
	var row *types.MeetClosed
	var word *types.MeetMessageSent
	for _, ev := range q.History() {
		told[ev.ID] = told[ev.ID] || ev.Type == types.MeetMessageType
		if r, ok := events.DataAs[*types.MeetClosed](ev); ok {
			row = r
		}
		if r, ok := events.DataAs[*types.MeetMessageSent](ev); ok {
			word = r
		}
	}
	if !told[wake("cto")] || !told[wake("qa")] || told[wake("swe")] {
		t.Errorf("the closing word reached cto %v, qa %v and the closer swe %v; want the others alone",
			told[wake("cto")], told[wake("qa")], told[wake("swe")])
	}
	if row == nil || row.ClosedBy != "swe" || row.TurnID != "swe-turn" {
		t.Errorf("the close's row is %+v, want swe's, from its turn", row)
	}
	if word == nil || !word.Closing || word.Seq != final.Seq || word.Content != meetCloseSaid(final) {
		t.Errorf("the meet keeps the closing word as %+v, want %q, message %d", word, meetCloseSaid(final), final.Seq)
	}
}

// A MEET READ WHILE A NODE IS SILENT NEVER CALLS THE MEET UNKNOWN: on a node
// without `data` no data node answering, a meet the record still keeps is
// answered said to be incomplete, and one nothing holds fails as unheard, the
// meet maybe in a silent node's part. Only a read every node answered refuses
// an id as no meet's.
//
// Mutation: refuse an unheard meet as unknown, answer a meet read from nobody
// with nothing said missing, or fail a whole read's unknown id as unheard, and
// this goes red.
func TestAMeetReadWhileANodeIsSilentNeverCallsTheMeetUnknown(t *testing.T) {
	t.Parallel()
	meets, kept := closedMeet(t, "lead")
	chart := &org.Organization{Name: "Co", Roles: []*org.Role{{Name: "Eng", DeclaredHandle: "eng"}}}
	turn := &turnctx.Turn{RunID: "t-1", Seat: chart.SeatByHandle("eng")}
	silent := newMeetDesk(&Engine{id: "agent-1", meets: meets, history: &eventfan.Fleet{Self: "agent-1",
		Roster: func(context.Context) ([]string, error) { return nil, nil }, FleetTime: fleettime.New(nil, nil)}})

	got, err := silent.Read(t.Context(), turn, kept.ID, 0)
	if err != nil || got.Incomplete != meetReadUnheard || got.Summary != "settle the release" {
		t.Errorf("a kept meet read from nobody = %+v, %v; want it, said to be incomplete", got, err)
	}
	if _, err := silent.Read(t.Context(), turn, uuid.New(), 0); !errors.Is(err, builtin.ErrMeetUnheard) {
		t.Errorf("a meet nothing holds, read from nobody, failed %v; want unheard", err)
	}

	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	whole := newMeetDesk(&Engine{id: "data-1", meets: meets,
		history: eventfan.Solo("data-1", db.Events(), fleettime.New(nil, nil))})
	_, err = whole.Read(t.Context(), turn, uuid.New(), 0)
	if refused, ok := errors.AsType[*builtin.MeetRefused](err); !ok || refused.Reason != builtin.MeetRefusedUnknown {
		t.Errorf("an unknown id read whole failed %v; want refused as no meet's", err)
	}
}
