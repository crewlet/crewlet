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
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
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

// meetEnds is one call toward a meet's end, as a run makes it.
type meetEnds = func(context.Context, *meetDesk, *turnctx.Turn, string, uuid.UUID) (builtin.MeetEnding, error)

// The four calls toward a meet's end.
func putsOutcome(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.PutOutcome(ctx, turn, job, id, "ship on Friday")
}

func saysMissing(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.SayMissing(ctx, turn, job, id, "Friday is a freeze")
}

func saysDone(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.SayDone(ctx, turn, job, id)
}

func closesNow(ctx context.Context, d *meetDesk, turn *turnctx.Turn, job string, id uuid.UUID) (
	builtin.MeetEnding, error) {

	return d.CloseNow(ctx, turn, job, id)
}

// endsMeet makes call from turn's run in meet id, and answers what it came to. The run
// has read all its row holds, as at its next step: a meet's message it had not would
// hold the call up.
func (r *meetRig) endsMeet(t *testing.T, turn string, id uuid.UUID, call meetEnds) (builtin.MeetEnding, error) {
	t.Helper()
	readAll(t, r.rt.pending, turn)
	as, job := r.deskTurn(t, turn)
	return call(t.Context(), newMeetDesk(r.e), as, job, id)
}

// AN OUTCOME LEAVES THE MEET OPEN UNTIL EVERYONE IN IT IS DONE, AND THE LAST TO SAY SO
// CLOSES IT, AS THE ENGINE: what lead put reaches swe as the meet's outcome, waiting for
// swe's word, and both runs keep the meet; swe's done then closes it, told in the same
// call, lead by the engine's word.
//
// Mutations, each red: close the meet as the outcome is put, or as whoever spoke last;
// leave the word that it waits for swe off its delivery; keep the closed meet on the
// row of the run whose call closed it.
func TestAnOutcomeLeavesTheMeetOpenUntilEveryoneIsDone(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	put, err := r.endsMeet(t, "lead-turn", m.ID, putsOutcome)
	if err != nil || put.Seq != 2 || put.Held || put.Heard.Outcome != 2 || put.Heard.Awaits.Seq != 0 ||
		len(put.Heard.Messages) != 0 {
		t.Fatalf("the outcome came to %+v, %v; want message 2, the meet waiting for nothing of lead's", put, err)
	}
	if want := []builtin.MeetOther{{Seat: "swe", Owes: true, Doing: builtin.MeetDoingWork}}; !slices.Equal(
		put.Heard.Others, want) {
		t.Errorf("lead is told of the others %+v, want %+v", put.Heard.Others, want)
	}
	if got := r.meetOf(t, m.ID); !got.Open() || got.Outcome == nil || got.Outcome.By != "lead" ||
		!slices.Equal(got.NotDone(), []string{"swe"}) {
		t.Fatalf("with the outcome put the meet is %+v, want it open on lead's outcome, swe not done", got)
	}
	r.took(t, "swe-work", m, 2, "swe")
	if !slices.ContainsFunc(r.wakesOf(t, "swe-work"), func(w steer.Wake) bool {
		return w.Seq == 2 && w.MeetKind == types.MeetKindOutcome && w.MeetAwaits == types.MeetAwaits{Seq: 2}
	}) {
		t.Errorf("swe-work holds %+v, want lead's outcome waiting for swe's word", r.wakesOf(t, "swe-work"))
	}

	done, err := r.endsMeet(t, "swe-work", m.ID, saysDone)
	if err != nil || done.Held || len(done.Heard.Messages) != 1 ||
		done.Heard.Messages[0].Kind != types.MeetKindClosing || done.Heard.Outcome != 0 {
		t.Fatalf("swe's done came to %+v, %v; want the closing word", done, err)
	}
	got := r.meetOf(t, m.ID)
	if got.Open() || got.ClosedBy != "" || got.CloseReason != meet.CloseOutcome || len(got.NotDone()) != 0 {
		t.Fatalf("with everyone done the meet is %+v, want it closed on its outcome by the engine", got)
	}
	if slices.Contains(r.row(t, "swe-work").Meets, m.ID) {
		t.Error("the row of the run whose done closed the meet lists it still")
	}
	eventually(t, "lead's run told that the meet closed", func() bool {
		return !slices.Contains(r.row(t, "lead-turn").Meets, m.ID) &&
			slices.Contains(r.wakesOn(t, "lead-turn"), meetWakeID(got, got.Seq, "lead"))
	})
}

// WHAT IS MISSING GOES TO EVERYONE AND KEEPS THE MEET OPEN, waiting for the word of the
// one that put the outcome: the one that misses something takes back its own done with
// it. An answer from the writer is then all it takes for the meet to go on to its end.
//
// Mutations, each red: close the meet whoever misses something; ask nothing of the
// outcome's writer; leave the one that misses something done.
func TestWhatIsMissingKeepsTheMeetOpen(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	if _, err := r.endsMeet(t, "lead-turn", m.ID, putsOutcome); err != nil {
		t.Fatalf("the outcome: %v", err)
	}
	r.took(t, "swe-work", m, 2, "swe")
	missing, err := r.endsMeet(t, "swe-work", m.ID, saysMissing)
	if err != nil || missing.Seq != 3 || missing.Heard.Outcome != 2 || missing.Heard.Awaits.Seq != 2 {
		t.Fatalf("what is missing came to %+v, %v; want message 3, the meet waiting for swe's own word too",
			missing, err)
	}
	if got := r.meetOf(t, m.ID); !got.Open() || !slices.Equal(got.NotDone(), []string{"lead", "swe"}) {
		t.Fatalf("with something missing the meet is open %v and waits for %v, want lead and swe", got.Open(),
			got.NotDone())
	}
	r.took(t, "lead-turn", m, 3, "lead")
	if !slices.ContainsFunc(r.wakesOf(t, "lead-turn"), func(w steer.Wake) bool {
		return w.Seq == 3 && w.MeetKind == types.MeetKindMissing && w.MeetAwaits == types.MeetAwaits{Seq: 2, Own: true}
	}) {
		t.Errorf("lead-turn holds %+v, want what is missing, waiting for lead's word on its own outcome",
			r.wakesOf(t, "lead-turn"))
	}
	lead, job := r.deskTurn(t, "lead-turn")
	if _, err := newMeetDesk(r.e).Speak(t.Context(), lead, job, m.ID, builtin.MeetSaid{Text: "Monday, then"}); err != nil {
		t.Fatalf("lead's answer: %v", err)
	}
	r.took(t, "swe-work", m, 4, "swe")
	if _, err := r.endsMeet(t, "swe-work", m.ID, saysDone); err != nil {
		t.Fatalf("swe's done: %v", err)
	}
	if got := r.meetOf(t, m.ID); got.Open() || got.CloseReason != meet.CloseOutcome || got.ClosedBy != "" {
		t.Errorf("with the question answered and swe done the meet is %+v, want it closed on its outcome", got)
	}
}

// took waits until message seq of m, delivered to its participant key, is on turn's row
// and settled, so a call of turn's finds it handed over.
func (r *meetRig) took(t *testing.T, turn string, m meet.Meet, seq int, key string) {
	t.Helper()
	eventually(t, fmt.Sprintf("message %d to reach %s", seq, turn), func() bool {
		return slices.Contains(r.wakesOn(t, turn), meetWakeID(m, seq, key)) && r.e.meetSettled(t.Context(),
			types.MeetSeatOf(key), &events.Event{ID: meetDeliveryID(m, seq, key)})
	})
}

// joinsMeet puts meet id on turn's row, as its join does.
func (r *meetRig) joinsMeet(t *testing.T, turn string, id uuid.UUID) {
	t.Helper()
	if _, err := r.rt.pending.JoinMeet(t.Context(), turn, id); err != nil {
		t.Fatalf("%s in meet %s: %v", turn, id, err)
	}
}

// A MEMBER CLOSES A MEET THE REST ARE NOT DONE WITH, AND THE CLOSE NAMES THEM: it is that
// member's, on the outcome standing, and its row and its word both say who was not done.
//
// Mutation: close it as the engine, refuse it while somebody is not done, or drop who
// was not from the row or the word, and this goes red.
func TestAMemberClosesAMeetTheRestAreNotDoneWith(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	if _, err := r.endsMeet(t, "lead-turn", m.ID, putsOutcome); err != nil {
		t.Fatalf("the outcome: %v", err)
	}
	closed, err := r.endsMeet(t, "lead-turn", m.ID, closesNow)
	if err != nil || closed.Held || len(closed.Heard.Messages) != 1 ||
		!strings.HasPrefix(closed.Heard.Messages[0].Text, "You closed this meet on the outcome in message 2, "+
			"without waiting for swe.") {
		t.Fatalf("lead's close came to %+v, %v; want its own closing word, naming swe", closed, err)
	}
	got := r.meetOf(t, m.ID)
	if row := got.ClosedRow(); got.Open() || got.ClosedBy != "lead" || row.OutcomeSeq != 2 ||
		!slices.Equal(row.Without, []string{"swe"}) {
		t.Errorf("the meet closed as %+v, its row %+v; want lead's close without swe", got, got.ClosedRow())
	}
	if slices.Contains(r.row(t, "lead-turn").Meets, m.ID) {
		t.Error("the closer's row lists the meet still")
	}
}

// A MEET TOOL THAT FINDS THE MEET CLOSED SAYS HOW IT CLOSED, AND TAKES IT OFF THE
// RUN'S ROW, so its router leaves the meet's faster read. The closing word on its
// way then finds the run out of the meet, so the refusal is where the run hears
// how the meet closed and who posts its outcome.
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
	if err != nil || got.Seq != 2 || !slices.Equal(got.To, []string{"swe"}) || got.Closing != nil {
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

// ONLY AN OUTCOME IS ANSWERED OR CLOSED ON, AND ONLY ITS WRITER CHANGES IT: before one is
// put there is nothing to be done with, nothing to miss and nothing to close on; once one
// stands, another member says what is missing in it rather than put its own over it, and
// its writer puts a new one. Saying it is done twice changes nothing.
//
// Mutations, each red: answer or close a meet with no outcome; let a member put its own
// over another's; refuse a done said again.
func TestOnlyAnOutcomeIsAnsweredAndOnlyItsWriterChangesIt(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.openMeet(t, "lead-turn", map[string]string{"swe": "swe-work", "qa": "qa-work"})
	waitHeld(t, r.e, "swe")
	waitHeld(t, r.e, "lead")
	r.launchSwe(t, "swe-work", "chatlet:c1", m.ID)
	r.works(t, "qa", "qa-work", "ceo")
	r.joinsMeet(t, "qa-work", m.ID)
	r.joinsMeet(t, "lead-turn", m.ID)
	refusal := func(turn string, call meetEnds) builtin.MeetRefusal {
		t.Helper()
		_, err := r.endsMeet(t, turn, m.ID, call)
		return meetRefusedFor(err)
	}
	for what, call := range map[string]meetEnds{"done": saysDone, "missing": saysMissing, "a close": closesNow} {
		if got := refusal("swe-work", call); got != builtin.MeetRefusedNoOutcome {
			t.Errorf("%s with no outcome put was refused %q, want no_outcome", what, got)
		}
	}
	if put, err := r.endsMeet(t, "swe-work", m.ID, putsOutcome); err != nil || put.Seq != 1 {
		t.Fatalf("the outcome came to %+v, %v; want message 1", put, err)
	}
	r.took(t, "lead-turn", m, 1, "lead")
	if got := refusal("lead-turn", putsOutcome); got != builtin.MeetRefusedOutcomeStands {
		t.Errorf("lead's outcome over swe's was refused %q, want outcome_stands", got)
	}
	if put, err := r.endsMeet(t, "swe-work", m.ID, putsOutcome); err != nil || put.Seq != 2 || put.Heard.Outcome != 2 {
		t.Errorf("swe's new outcome came to %+v, %v; want message 2 standing", put, err)
	}
	r.took(t, "lead-turn", m, 2, "lead")
	for range 2 {
		if done, err := r.endsMeet(t, "lead-turn", m.ID, saysDone); err != nil || done.Heard.Awaits.Seq != 0 ||
			done.Heard.Outcome != 2 {
			t.Fatalf("lead's done came to %+v, %v; want it taken, qa still to be done", done, err)
		}
	}
	if got := r.meetOf(t, m.ID); !got.Open() || !slices.Equal(got.NotDone(), []string{"qa"}) {
		t.Errorf("the meet is open %v and waits for %v, want qa alone", got.Open(), got.NotDone())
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
		errMeetLeft:             builtin.MeetRefusedLeft,
		meet.ErrClosed:          builtin.MeetRefusedClosed,
		meet.ErrNoOutcome:       builtin.MeetRefusedNoOutcome,
		meet.ErrBudgetSpent:     builtin.MeetRefusedBudget,
		meet.ErrAwaited:         builtin.MeetRefusedAwaited,
		errHoldCut:              builtin.MeetRefusedCallerDone,
		errors.New("the store"): "",
	} {
		if got, said := meetRefusalOf(err); got != want || (want != "" && said == "") {
			t.Errorf("%v is refused %q (%q), want %q", err, got, said, want)
		}
	}
}

// A READ OF A MEET IS ITS ROWS, THE MESSAGES PAST `after`, WITH THE RECORD'S
// SEATS WHILE IT IS KEPT: the record alone says which seat was needed, the
// rows alone hold the words, and a row this build cannot read cuts the read. Its
// outcome is the last one put, and once the record is gone the closed row says who was
// not done with it.
//
// Mutation: ignore `after`, take the seats from the rows over the record, call the first
// outcome the meet's, call everyone done whoever the close went without, drop an
// unreadable row silently, or read a person's message as a seat's, and this goes red.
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
		row(&types.MeetMessageSent{MeetID: id, Seq: 1, Sender: "lead", Content: "Friday", Kind: types.MeetKindOutcome}),
		row(&types.MeetMessageSent{MeetID: id, Seq: 2, Sender: "swe", Content: "a freeze", Kind: types.MeetKindMissing}),
		row(&types.MeetMessageSent{MeetID: id, Seq: 3, Sender: "lead", Content: "Monday", Kind: types.MeetKindOutcome}),
		row(&types.MeetMessageSent{MeetID: id, Seq: 4, Sender: "ada", SenderKind: iam.ActorHuman, Content: "Good."}),
		row(&types.MeetClosed{MeetID: id, ClosedBy: "lead", CloseReason: string(meet.CloseOutcome), OutcomeSeq: 3,
			Without: []string{"swe"}}),
		{Type: "meet_joined", Time: at, Payload: []byte("{")},
	}
	got, found := meetReadOf(id, rows, nil, 1)
	if !found || got.Summary != "Friday" || got.CalledBy != "lead" || got.Outcome != 3 || got.ClosedBy != "lead" ||
		len(got.Messages) != 3 || got.Messages[0].Seq != 2 || got.Messages[0].Kind != types.MeetKindMissing ||
		got.Messages[1].Text != "Monday" || got.Messages[1].FromKind != "" ||
		got.Messages[2].FromKind != iam.ActorHuman || got.Incomplete != meetReadCut {
		t.Fatalf("the read is %+v (found %v)", got, found)
	}
	if want := []builtin.MeetSeat{{Seat: "lead", State: meet.StateJoined, How: meet.HowRun, Done: true},
		{Seat: "swe", State: meet.StateJoined, How: meet.HowRun},
		{Seat: "qa", State: meet.StateDeclined, Reason: meet.ReasonPaused}}; !slices.Equal(got.Participants, want) {
		t.Errorf("the rows' seats are %+v, want %+v", got.Participants, want)
	}
	record := meet.Meet{ID: id, Outcome: &meet.Outcome{Seq: 3, By: "lead"}, Participants: []meet.Participant{
		{Seat: "lead", State: meet.StateJoined, Done: 3},
		{Seat: "swe", Needed: true, State: meet.StateJoined, How: meet.HowRun, Done: 3}}}
	got, _ = meetReadOf(id, rows, &record, 0)
	if len(got.Messages) != 4 || len(got.Participants) != 2 || !got.Participants[1].Needed || !got.Participants[1].Done {
		t.Errorf("with the record kept the read is %+v, want all four messages and its seats, swe done since", got)
	}
	if _, found := meetReadOf(id, nil, nil, 0); found {
		t.Errorf("a meet with no rows and no record was found")
	}
}

// A SEAT'S CLOSE IS TOLD TO EVERYONE ELSE, AND ITS ROW IS THE CLOSER'S:
// Crewlet's closing word reaches every other seat joined in the meet and not
// the closer, whose own call told it, and the close's row names the closer's turn. What
// the meet keeps of the word, read by everybody, is told to nobody in particular.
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
	if m, _, err = m.SendSaid("swe", nil, false, types.MeetKindOutcome, now); err != nil {
		t.Fatalf("the outcome: %v", err)
	}
	final, err := m.CloseNow("swe", now)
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
	if word == nil || word.Kind != types.MeetKindClosing || word.Seq != final.Seq ||
		word.Content != meetCloseSaid(final, "") {
		t.Errorf("the meet keeps the closing word as %+v, want %q, message %d", word, meetCloseSaid(final, ""), final.Seq)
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
