package engine

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// launchLead opens lead's run turnID on conversation, on the rig's store.
func (r *meetRig) launchLead(t *testing.T, turnID, conversation string) {
	t.Helper()
	run := sandbox.PendingRun{TurnID: turnID, AgentHandle: "lead", Role: "Lead", Harness: "claude-code",
		ConversationKey: conversation, CreatedAt: time.Now().UTC()}
	if _, err := r.rt.pending.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch %s: %v", turnID, err)
	}
}

// wakesOf is the wakes filed on turnID's row.
func (r *meetRig) wakesOf(t *testing.T, turnID string) []steer.Wake {
	t.Helper()
	var out []steer.Wake
	for _, n := range r.row(t, turnID).Steer.Notes {
		if n.IsWake() {
			out = append(out, r.e.runSteers.openWakes(turnID, n)...)
		}
	}
	return out
}

// meetWithLeadsRun is lead's meet, from lead-turn, with its own run lead-two.
func (r *meetRig) meetWithLeadsRun(t *testing.T) meet.Meet {
	t.Helper()
	r.launchLead(t, "lead-two", "chatlet:c7")
	got := r.call(t, meetInvite{Seat: "lead", Run: "lead-two", Needed: true})
	if got.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", got.Seats)
	}
	return *got.Meet
}

// meetFor is msg as its delivery to key carries it ([types.MeetMessage.For]).
func meetFor(key string, msg types.MeetMessage) types.MeetMessage {
	msg.For = key
	return msg
}

// meetWakeID is the wake a meet's message seq delivers to key ([Engine.deliverMeet]).
func meetWakeID(m meet.Meet, seq int, key string) string {
	return uuid.NewSHA1(meetWakeNamespace, []byte(m.ID.String()+"/"+strconv.Itoa(seq)+"/"+key)).String()
}

// A RUN OF THE CALLER'S SEAT JOINS IN THAT RUN, ASKING NO HOLDER AND STARTING
// NOTHING: the call answers it joined, as a run, in the run its turn id names,
// with nothing claimed of the seat, and the meet goes on its row, where the
// first message reaches it and the caller's own run is not handed it.
//
// Mutation: ask the seat's holder for a run invite (meetGuards keeps it), or
// join it in no run, and this goes red.
func TestARunOfTheCallersSeatJoinsInThatRunAndStartsNothing(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	p := r.participant(t, m.ID, "lead/lead-two")
	if p.State != meet.StateJoined || p.How != meet.HowRun || p.TurnID != "lead-two" ||
		p.LaunchID != r.row(t, "lead-two").LaunchID {
		t.Fatalf("lead/lead-two is %+v, want joined in its own run", p)
	}
	if n := r.reserved("lead"); n != 0 {
		t.Errorf("lead holds %d claimed slots for its own run, want none", n)
	}
	if got := r.row(t, "lead-two").Meets; !slices.Equal(got, []uuid.UUID{m.ID}) {
		t.Errorf("lead-two's row is in %v, want the meet", got)
	}
	first := meetWakeID(m, 1, "lead/lead-two")
	eventually(t, "the first message to reach lead-two", func() bool {
		return slices.Contains(r.wakesOn(t, "lead-two"), first)
	})
	if got := r.wakesOn(t, "lead-turn"); len(got) != 0 {
		t.Errorf("the caller's own run was handed %v", got)
	}
}

// A MESSAGE BY KEY REACHES THE RUN THE KEY NAMES AND NO OTHER OF THE SEAT'S:
// lead-two's word to everyone reaches lead's own place, which is lead-turn,
// never lead-two itself though it is one of lead's runs in the meet, and it
// names its writer by its key, so lead-turn can tell it from its own seat.
//
// Mutation: drop the run participants' runs from a seat key's runs
// (runInMeet), or name a run writer by its seat, and this goes red.
func TestAMessageToAKeyReachesOnlyTheRunItNames(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	eventually(t, "the first message to reach lead-two", func() bool {
		return slices.Contains(r.wakesOn(t, "lead-two"), meetWakeID(m, 1, "lead/lead-two"))
	})
	cur, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	two := r.row(t, "lead-two")
	key := meetSpeaker(cur, two)
	if key != "lead/lead-two" {
		t.Fatalf("lead-two speaks as %q, want lead/lead-two", key)
	}
	sent, err := r.e.sendMeet(t.Context(), meetWriterOf(two), cur,
		cur.Message(0, key, two.TurnID, nil, "the canary is green", false, false))
	if err != nil {
		t.Fatalf("sendMeet: %v", err)
	}
	want := meetWakeID(cur, sent.Seq, "lead")
	eventually(t, "lead-two's word to reach lead-turn", func() bool {
		return slices.Contains(r.wakesOn(t, "lead-turn"), want)
	})
	for _, w := range r.wakesOf(t, "lead-turn") {
		if w.ID == want && w.Name != "lead/lead-two" {
			t.Errorf("lead-turn reads the word as %q's, want lead/lead-two's", w.Name)
		}
	}
	if slices.Contains(r.wakesOn(t, "lead-two"), want) {
		t.Error("the seat's word reached lead-two, which is in the meet as its own run")
	}
}

// A RUN READS ANOTHER RUN OF ITS OWN SEAT AS ONE, NAMED BY ITS KEY, never as
// somebody outside the company nor as the seat itself: the run it was called by,
// which speaks by the seat's handle, and a run called with it, which speaks by a
// key of its own. To a run of another seat the same words are a colleague's,
// named by the same key.
//
// Mutation: decide the relation with no case for the seat's own runs
// (wakeRelation), name the calling run by the chart's name (meetStamp), or read a
// colleague's run as one of the reader's, and this goes red.
func TestARunReadsAnotherRunOfItsSeatAsOne(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	r.launchSwe(t, "swe-work", "chatlet:c1")
	r.launchLead(t, "lead-two", "chatlet:c7")
	r.launchLead(t, "lead-three", "chatlet:c8")
	called := r.call(t, meetInvite{Seat: "swe", Needed: true}, meetInvite{Seat: "lead", Run: "lead-two", Needed: true},
		meetInvite{Seat: "lead", Run: "lead-three", Needed: true})
	if called.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", called.Seats)
	}
	m, err := r.e.meets.Get(t.Context(), called.Meet.ID)
	if err != nil {
		t.Fatal(err)
	}
	two := r.row(t, "lead-two")
	said, err := r.e.sendMeet(t.Context(), meetWriterOf(two), m,
		m.Message(0, meetSpeaker(m, two), two.TurnID, nil, "I have started nothing, the push is yours", false, false))
	if err != nil {
		t.Fatalf("sendMeet: %v", err)
	}
	for _, tc := range []struct {
		name     string
		run, key string
		seq      int
		writer   string
		relation steer.Relation
	}{
		{"the calling run's question to a run it called", "lead-two", "lead/lead-two", 1, "lead",
			steer.RelationOwnRun},
		{"a called run's word to the calling run", "lead-turn", "lead", said.Seq, "lead/lead-two",
			steer.RelationOwnRun},
		{"a called run's word to another", "lead-three", "lead/lead-three", said.Seq, "lead/lead-two",
			steer.RelationOwnRun},
		{"a called run's word to another seat's", "swe-work", "swe", said.Seq, "lead/lead-two",
			steer.RelationColleague},
	} {
		id := meetWakeID(m, tc.seq, tc.key)
		eventually(t, tc.name+" to arrive", func() bool { return slices.Contains(r.wakesOn(t, tc.run), id) })
		for _, w := range r.wakesOf(t, tc.run) {
			if w.ID != id {
				continue
			}
			writer := tc.writer
			if tc.relation == steer.RelationOwnRun {
				writer = "another run of this seat (" + tc.writer + ")"
			}
			if w.Relation != tc.relation || w.Name != tc.writer || w.By != "lead" || w.ByKind != iam.ActorAgent {
				t.Errorf("%s is from %q, %s, of %s %s, want %q, %s, of the agent lead", tc.name, w.Name, w.Relation,
					w.ByKind, w.By, tc.writer, tc.relation)
			}
			if msg := prompts.WakeMessage(w, provenance.NewBoundary(), ""); !strings.HasPrefix(msg,
				prompts.WakeHeadOpen+writer+prompts.WakeHeadClose) || strings.Contains(msg, "outside the company") {
				t.Errorf("%s is not told as from %s:\n%s", tc.name, writer, msg)
			}
		}
	}
}

// A RUN ASKED AN ANSWER BY ITS KEY OWES IT IN THE MEET: the question is filed
// into the run as a note owing a meet's answer, which its resumed turn is held
// to ([runSteers.turnReply]), as a turn the meet started would be; a word that
// asks nothing owes nothing.
//
// Mutation: file a run key's note owing nothing, or owe an answer for a word
// that asks none, and this goes red.
func TestARunAskedByItsKeyOwesTheAnswerInTheMeet(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	eventually(t, "the first message to reach lead-two", func() bool {
		return slices.Contains(r.wakesOn(t, "lead-two"), meetWakeID(m, 1, "lead/lead-two"))
	})
	for _, tc := range []struct {
		asks bool
		want string
	}{{false, ""}, {true, turn.MeetReply().String()}} {
		cur, err := r.e.meets.Get(t.Context(), m.ID)
		if err != nil {
			t.Fatal(err)
		}
		lead := r.row(t, "lead-turn")
		sent, err := r.e.sendMeet(t.Context(), meetWriterOf(lead), cur,
			cur.Message(0, "lead", lead.TurnID, []string{"lead/lead-two"}, "is the canary green?", tc.asks, false))
		if err != nil {
			t.Fatalf("sendMeet: %v", err)
		}
		want := meetWakeID(cur, sent.Seq, "lead/lead-two")
		eventually(t, "the word to reach lead-two", func() bool {
			return slices.Contains(r.wakesOn(t, "lead-two"), want)
		})
		for _, w := range r.wakesOf(t, "lead-two") {
			if w.ID == want && w.Owes != tc.want {
				t.Errorf("a word asking an answer %v reached lead-two owing %q, want %q", tc.asks, w.Owes, tc.want)
			}
		}
	}
}

// A CALL NAMES ONLY THE CALLER'S SEAT'S LIVE RUNS: a turn id no row names,
// another seat's run and an ended run each refuse the whole call, saying what
// to name instead, and write no meet.
//
// Mutation: answer any of them declined rather than refused, and this goes red.
func TestACallRefusesARunThatIsNotOneOfItsSeatsLiveRuns(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	r.launchSwe(t, "swe-work", "chatlet:c1")
	r.launchLead(t, "lead-done", "chatlet:c8")
	ending, decided, err := r.rt.pending.DecideEnding(t.Context(), "lead-done", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !decided || ending.Ending == nil {
		t.Fatalf("decide lead-done's ending: %v, %v", decided, err)
	}
	for name, run := range map[string]string{
		"no such run":     uuid.NewString(),
		"another seat's":  "swe-work",
		"an ended run":    "lead-done",
		"the calling run": "lead-turn",
	} {
		_, err := r.e.callMeet(t.Context(), meetCalling{Turn: "lead-turn", Summary: "the plan",
			Message: "which way?", Seats: []meetInvite{{Seat: "lead", Run: run}}})
		var refused *meetRunRefused
		switch {
		case err == nil:
			t.Errorf("%s: the call was taken", name)
		case run != "lead-turn" && (!errors.As(err, &refused) || refused.said == ""):
			t.Errorf("%s: refused %v, want a run refusal saying what to name", name, err)
		}
	}
	if open, err := r.e.meets.OpenFor(t.Context(), "lead"); err != nil || len(open) != 0 {
		t.Errorf("lead takes part in %d meets (%v), want none written", len(open), err)
	}
}

// A RUN SPEAKS AS THE PARTICIPANT ITS TURN IS, WHATEVER ITS JOB: lead-two,
// relaunched under a new job, is still lead/lead-two in the meet, and
// lead-turn, the seat's own place, is lead.
//
// Mutation: key a run participant by its launch, or speak as the seat
// whenever a run of it is in the meet, and this goes red.
func TestARunSpeaksAsTheParticipantItsTurnIsAcrossLaunches(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	before := r.row(t, "lead-two").LaunchID
	r.launchLead(t, "lead-two", "chatlet:c7")
	moved := r.row(t, "lead-two")
	if moved.LaunchID == before {
		t.Fatalf("the relaunch kept job %s", before)
	}
	cur, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := meetSpeaker(cur, moved); got != "lead/lead-two" || !runInMeet(moved, cur, got) {
		t.Errorf("relaunched lead-two speaks as %q (in the meet %v), want lead/lead-two",
			got, runInMeet(moved, cur, got))
	}
	if got := meetSpeaker(cur, r.row(t, "lead-turn")); got != "lead" {
		t.Errorf("lead-turn speaks as %q, want lead", got)
	}
}

// A RELAUNCH IN A FRESH SESSION TELLS EACH OF ITS MEETS: the engine's word,
// from nobody, names the run's key and where the earlier words are, and
// reaches the others; a first launch, and a launch of another job than the
// row's, say nothing.
//
// Mutation: say nothing on a relaunch, say it on a first launch, or name the
// seat rather than the key, and this goes red.
func TestARunGoingOnInAFreshSessionTellsItsMeets(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	seq := func() int {
		cur, err := r.e.meets.Get(t.Context(), m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return cur.Seq
	}
	at := seq()
	r.e.sayFreshSession(t.Context(), "lead-two", r.row(t, "lead-two").LaunchID, false)
	if got := seq(); got != at {
		t.Fatalf("a first launch said %d words in the meet", got-at)
	}
	r.launchLead(t, "lead-two", "chatlet:c7")
	r.e.sayFreshSession(t.Context(), "lead-two", "another-job", false)
	if got := seq(); got != at {
		t.Fatalf("another job's launch said %d words in the meet", got-at)
	}
	r.e.sayFreshSession(t.Context(), "lead-two", r.row(t, "lead-two").LaunchID, false)
	if got := seq(); got != at+1 {
		t.Fatalf("the relaunch said %d words in the meet, want one", got-at)
	}
	word := meetFreshSessionWord("lead/lead-two")
	eventually(t, "the engine's word to reach lead-turn", func() bool {
		return slices.ContainsFunc(r.wakesOf(t, "lead-turn"), func(w steer.Wake) bool {
			return w.ID == meetWakeID(m, at+1, "lead") && w.Text == word
		})
	})
}

// A RUN PARTICIPANT OWES NO ANSWER TO AN OUTCOME: its seat answers, so the
// outcome waits on the other seats alone, and the closer's seat is never
// asked, whichever of its places closed.
//
// Mutation: ask a joined run of a seat other than the closer's, or every
// joined participant but the closer's key, and this goes red.
func TestTheOutcomeIsNotAskedOfARun(t *testing.T) {
	t.Parallel()
	m := meet.Meet{ClosedBy: "lead/lead-two", Participants: []meet.Participant{
		{Seat: "lead", State: meet.StateJoined},
		{Seat: "lead", Run: "lead-two", State: meet.StateJoined},
		{Seat: "lead", Run: "lead-three", State: meet.StateJoined},
		{Seat: "swe", State: meet.StateJoined}}}
	if got := outcomeOwed(m, "lead/lead-two"); !slices.Equal(got, []string{"swe"}) {
		t.Errorf("the outcome is owed by %v, want swe alone", got)
	}
	if got := outcomeOwed(m, "swe"); !slices.Equal(got, []string{"lead"}) {
		t.Errorf("closed by swe, the outcome is owed by %v, want lead's seat alone, never its runs", got)
	}
}

// A CLOSE ASKS FOR AN ANSWER ONLY OF WHOM ONE IS TAKEN FROM: the other seat is
// asked to confirm or object, and its answer is taken; the closer's seat in its
// other place, its own or a run's, is told the meet closed and that it has nothing
// to answer, and an answer of its is refused. Whichever of the seat's places closed.
//
// Mutation: word the close alike for everyone in the meet, and this goes red.
func TestACloseAsksForAnAnswerOnlyOfWhomOneIsTakenFrom(t *testing.T) {
	t.Parallel()
	inMeet := map[string]string{"lead-turn": "lead", "lead-two": "lead/lead-two", "swe-work": "swe"}
	for _, closer := range []string{"lead-turn", "lead-two"} {
		t.Run(closer+" closes", func(t *testing.T) {
			t.Parallel()
			r := newMeetRig(t)
			waitHeld(t, r.e, "swe")
			r.launchLead(t, "lead-two", "chatlet:c7")
			r.launchSwe(t, "swe-work", "chatlet:c1")
			called := r.call(t, meetInvite{Seat: "lead", Run: "lead-two", Needed: true},
				meetInvite{Seat: "swe", Needed: true})
			if called.Meet == nil {
				t.Fatalf("the call opened nothing: %+v", called.Seats)
			}
			m, desk := *called.Meet, newMeetDesk(r.e)
			turn, job := r.deskTurn(t, closer)
			heldUp := func() bool {
				got, err := desk.Close(t.Context(), turn, job, m.ID, "ship on Friday", 0)
				if err != nil {
					t.Fatalf("Close: %v", err)
				}
				return got.Unread != nil
			}
			// lead-two has not read what it was called with, which holds up one close.
			if held := heldUp(); held != (closer == "lead-two") || held && heldUp() {
				t.Fatalf("%s's close was held up %v, or twice; want lead-two's, once", closer, held)
			}
			final := r.meetOf(t, m.ID)
			for run, key := range inMeet {
				if run == closer {
					continue
				}
				var word string
				eventually(t, "the closing word to reach "+run, func() bool {
					for _, w := range r.wakesOf(t, run) {
						if w.ID == meetWakeID(m, final.Seq, key) {
							word = w.Text
						}
					}
					return word != ""
				})
				asked := strings.Contains(word, "confirm or object")
				turn, job := r.deskTurn(t, run)
				err := desk.Answer(t.Context(), turn, job, m.ID, meet.VerdictConfirm, "")
				if want := run == "swe-work"; asked != want || (err == nil) != want {
					t.Errorf("%s was told %q and its answer came to %v; want it asked and taken %v", run, word, err, want)
				}
			}
		})
	}
}

// A DELIVERY THAT NAMES NOBODY OF THE SEAT IS SETTLED UNRUN: a message on
// swe's inbox whose For is empty, no key, another seat's, or a participant the
// meet does not hold reaches no run of swe's and never runs a turn of its own.
//
// Mutation: route a delivery with no For by the seat's handle, or leave it
// unsettled, and this goes red.
func TestADeliveryNamingNobodyOfTheSeatIsSettledUnrun(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithSwe(t)
	for name, key := range map[string]string{
		"no key":            "",
		"an empty run":      "swe/",
		"another seat's":    "lead",
		"no participant's":  "swe/" + uuid.NewString(),
		"not a seat's name": "Swe Team",
	} {
		ev := events.New(meetFor(key, m.Message(2, "lead", "lead-turn", nil, "and the canary?", true, false)),
			tracing.TraceOf(t.Context()))
		res, decided := r.dispatch(t, ev, r.e.conditionsFor(nil)("swe"))
		if !decided || res.Outcome != queue.Ack().Outcome {
			t.Errorf("%s: the delivery was answered %+v (decided %v), want acked", name, res, decided)
		}
		if slices.Contains(r.wakesOn(t, "swe-work"), ev.ID.String()) {
			t.Errorf("%s: the delivery reached swe-work", name)
		}
		if !r.e.meetSettled(t.Context(), "swe", ev) {
			t.Errorf("%s: the delivery is not settled, so it would run a turn when the inbox flows", name)
		}
	}
}

// A HOLD TAKES EVERY PLACE OF THE SEAT OUT OF ITS MEETS: lead's own and its
// run's, each with the hold's reason, so no run of a held seat goes on
// talking in a meet.
//
// Mutation: leave by the seat's handle alone, and this goes red.
func TestAHoldTakesEveryPlaceOfTheSeatOutOfItsMeets(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	r.launchSwe(t, "swe-work", "chatlet:c1")
	r.launchLead(t, "lead-two", "chatlet:c7")
	got := r.call(t, meetInvite{Seat: "swe", Needed: true}, meetInvite{Seat: "lead", Run: "lead-two"})
	if got.Meet == nil {
		t.Fatalf("the call opened nothing: %+v", got.Seats)
	}
	seat, err := r.e.seatID("lead")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.takeInboxHold(t.Context(), seat, r.e.inboxOf(seat), pauseReasonBudget); err != nil {
		t.Fatalf("hold lead's inbox on its budget: %v", err)
	}
	for _, key := range []string{"lead", "lead/lead-two"} {
		eventually(t, key+" to leave the meet out of budget", func() bool {
			p := r.participant(t, got.Meet.ID, key)
			return p.State == meet.StateLeft && p.Reason == meet.ReasonOutOfBudget
		})
	}
}

// EVERY TURN ID THE ENGINE MINTS FITS A MEET RECORD'S RUN: a run participant
// is stored by its turn id under coord.MaxMeetRunBytes, so a longer id would
// leave every call naming that run unwritten.
//
// Mutation: lower the bound below a UUID's 36 bytes, or mint a named turn id,
// and this goes red.
func TestEveryMintedTurnIDFitsAMeetRecordsRun(t *testing.T) {
	t.Parallel()
	for range 64 {
		if id := newRunID(); len(id) > coord.MaxMeetRunBytes {
			t.Fatalf("turn id %q is %d bytes, past a meet record's %d for a run", id, len(id), coord.MaxMeetRunBytes)
		}
	}
}

// A RELAUNCH NEVER HOLDS A RUN KEY'S NOTE PAST ONE READ: as a seat's (see
// TestARelaunchedRunTakesAMeetsNoteInItsNewJob), a note decided for a run in
// the meet by its own key, refused in its old job, is filed into its new one.
//
// Mutation: leave a note refused for a moved job undecided, and this goes
// red.
func TestARelaunchedRunInAMeetByItsKeyTakesItsNoteInItsNewJob(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	m := r.meetWithLeadsRun(t)
	eventually(t, "the first message to reach lead-two", func() bool {
		return slices.Contains(r.wakesOn(t, "lead-two"), meetWakeID(m, 1, "lead/lead-two"))
	})
	stale := r.row(t, "lead-two")
	r.launchLead(t, "lead-two", "chatlet:c7")
	if r.row(t, "lead-two").LaunchID == stale.LaunchID {
		t.Fatal("the relaunch kept lead-two's job")
	}
	cur, err := r.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	msg := cur.Message(cur.Seq+1, "lead", "lead-turn", []string{"lead/lead-two"}, "is the canary green?", false, false)
	ev := events.New(msg, events.TraceContext{})
	got := r.e.noteMeet(t.Context(), meetSeat{handle: "lead", key: "lead/lead-two"}, ev, &msg, cur,
		meetVerdict{act: meetNote, run: stale})
	if got != meetNote || !slices.Contains(r.wakesOn(t, "lead-two"), ev.ID.String()) {
		t.Errorf("a note decided for lead-two's old job came to %v, filed: %v; want it in the new job",
			got, slices.Contains(r.wakesOn(t, "lead-two"), ev.ID.String()))
	}
}
