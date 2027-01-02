package sandbox

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A REPLY ANSWERS ONLY A RUN WORKING FOR WHOM IT WAS WRITTEN FOR (ADR-0077,
// ADR-0109). Every writer here was put the question, so the rows judge that
// clause alone. A reply for nobody else always matches; otherwise the run's
// principal, read in the ceiling's order (WorkingFor, a stranger by the ceiling's
// kind, Requester where not its own seat, RequesterLogin, its own work) before the
// directory, matches by kind and handle or login, never apps, under one pin in any
// grant order. And no reply brings a run an outsider's words that are not in it.
//
// Mutation: drop the clause, let any words in, compare kinds alone, read Requester before
// WorkingFor, let own work match only nobody, read a stranger's run as own work, read the carrier off
// any writer, compare apps, read a no-apps credential as itself, an outsider or an unknown kind as
// nobody, or leave the pin out, read none as no pin or compare one in its order.
func TestAReplyAnswersOnlyARunWorkingForWhomItWasWrittenFor(t *testing.T) {
	t.Parallel()
	asked := time.Unix(1_700_000_000, 0).UTC()
	seat := func(handle string) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle}
	}
	credential := func(login string, apps ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForCredential, Login: login, Apps: apps}
	}
	stranger := &types.WorkingFor{Kind: types.WorkingForStranger}
	outsider, another := types.OutsiderOf(uuid.New()), types.OutsiderOf(uuid.New())
	nameless := &types.WorkingFor{Kind: types.WorkingForOutsider}
	unknown := &types.WorkingFor{Kind: "robot", Seat: "b"}
	a, b := iam.GrantWorklet, iam.GrantDoclet
	requester := func(handle string) func(*PendingRun) {
		return func(r *PendingRun) { r.Requester = handle }
	}
	workingFor := func(w *types.WorkingFor, requester string) func(*PendingRun) {
		return func(r *PendingRun) { r.WorkingFor, r.Requester = w, requester }
	}
	login := func(l string, apps ...iam.Grant) func(*PendingRun) {
		return func(r *PendingRun) { r.RequesterLogin, r.RequesterApps = l, apps }
	}
	ownWork := func(*PendingRun) {}
	strangers := func(r *PendingRun) { r.CeilingKind = authz.CeilingStranger }
	// R UNDER A PIN, the grants the handing turn held for them.
	pinned := func(handle string, grants ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle, Grants: &grants}
	}
	// R's WORK THAT AN OUTSIDER'S WORDS CAME WITH.
	words := func(handle, of string) *types.WorkingFor { return types.WithWords(seat(handle), handle, of) }

	cases := []struct {
		name    string
		run     func(*PendingRun)
		carries *types.WorkingFor
		answers bool
	}{
		{"R's run, a reply for nobody else", requester("r"), nil, true},
		{"R's run, a reply for R", requester("r"), seat("r"), true},
		{"R's run, a reply for R2", requester("r"), seat("r2"), false},
		{"a run a colleague's write for R woke, a reply for R", workingFor(seat("r"), "b"), seat("r"), true},
		{"a run a colleague's write for R woke, a reply for that colleague", workingFor(seat("r"), "b"),
			seat("b"), false},
		{"L's run, a reply for L with its apps", login("l", a, b), credential("l", a, b), true},
		{"L's run, a reply for L its writer's node narrowed", login("l", a, b), credential("l", a), true},
		{"L's run, a reply for L2 with the same apps", login("l", a, b), credential("l2", a, b), false},
		{"L's run, a reply for the seat L", login("l", a, b), seat("l"), false},
		{"L's run, a reply for a stranger (a node could not place L)", login("l", a, b), stranger, false},
		{"L's run with no apps, a reply for a stranger", login("l"), stranger, true},
		{"a run for L with no apps, a reply for a stranger", workingFor(credential("l"), ""), stranger, true},
		{"a stranger's run, a reply for L with no apps", workingFor(stranger, ""), credential("l"), true},
		{"R's run, a reply for L with no apps", requester("r"), credential("l"), false},
		{"a stranger's run, a reply for a stranger", workingFor(stranger, ""), stranger, true},
		{"a stranger's run, a reply for R", workingFor(stranger, ""), seat("r"), false},
		{"an outsider's run, a reply for them", workingFor(outsider, "b"), outsider, true},
		{"an outsider's run, a reply for another", workingFor(outsider, ""), another, false},
		{"an outsider's run, a reply for a stranger", workingFor(outsider, ""), stranger, false},
		{"an outsider's run, a reply for R", workingFor(outsider, "r"), seat("r"), false},
		{"the seat's own run, a reply for an outsider", ownWork, outsider, false},
		{"R's run, a reply for an outsider", requester("r"), outsider, false},
		{"a stranger's run, a reply for an outsider of no thread", workingFor(stranger, ""), nameless, false},
		{"a run for an outsider of no thread, a reply for a stranger", workingFor(nameless, ""), stranger, true},
		{"a run for its own seat, a reply for nobody else", workingFor(seat("swe"), ""), nil, true},
		{"a run for its own seat, a reply for its seat", workingFor(seat("swe"), ""), seat("swe"), true},
		{"the seat's own run, a reply for nobody else", ownWork, nil, true},
		{"the seat's own run, a reply for its seat", ownWork, seat("swe"), true},
		{"the seat's own run, a reply for R", ownWork, seat("r"), false},
		{"the seat's own run, a reply for a stranger", ownWork, stranger, false},
		{"a stranger's run, a reply of a kind this build does not know", workingFor(stranger, ""), unknown, true},
		{"R's run, a reply of a kind this build does not know", requester("r"), unknown, false},
		{"the seat's own run, a reply of a kind this build does not know", ownWork, unknown, false},
		{"a run a stranger woke, a reply for nobody else", strangers, nil, true},
		{"a run a stranger woke, a reply for a stranger", strangers, stranger, true},
		{"a run a stranger woke, a reply for its seat", strangers, seat("swe"), false},
		{"a run a stranger woke, a reply for R", strangers, seat("r"), false},
		{"a run for its own seat, a reply for R", workingFor(seat("swe"), ""), seat("r"), false},
		{"a run for its own seat, a reply for a stranger", workingFor(seat("swe"), ""), stranger, false},
		{"R's run, a reply for its seat", requester("r"), seat("swe"), false},
		{"a stranger's run, a reply for a seat with no handle", workingFor(stranger, ""), seat(""), true},
		{"R's run, a reply for a seat with no handle", requester("r"), seat(""), false},
		{"a run for a kind this build does not know, B its requester, a reply for B",
			workingFor(unknown, "b"), seat("b"), false},
		{"a run for a kind this build does not know, a reply for a stranger", workingFor(unknown, ""),
			stranger, true},
		{"a run for L with [a], B its requester, a reply for L with [a]",
			workingFor(credential("l", a), "b"), credential("l", a), true},
		{"a run for L with [a], B its requester, a reply for B", workingFor(credential("l", a), "b"),
			seat("b"), false},
		{"a run for R under [a], a reply for R under [a]", workingFor(pinned("r", a), "b"), pinned("r", a), true},
		{"a run for R under [a], a reply for R under [b]", workingFor(pinned("r", a), "b"), pinned("r", b), false},
		{"a run for R under [a], a reply for R under none", workingFor(pinned("r", a), "b"), pinned("r"), false},
		{"a run for R under [a], an unpinned reply for R", workingFor(pinned("r", a), "b"), seat("r"), false},
		{"an unpinned run for R, a reply for R under [a]", workingFor(seat("r"), "b"), pinned("r", a), false},
		{"an unpinned run for R, a reply for R under none", workingFor(seat("r"), "b"), pinned("r"), false},
		{"R's own run, a reply for R under [a]", requester("r"), pinned("r", a), false},
		{"a run for R under [a, b], a reply for R under [b, a]", workingFor(pinned("r", a, b), "b"),
			pinned("r", b, a), true},
		{"a run for R under [a], a reply for nobody else", workingFor(pinned("r", a), "b"), nil, true},
		{"a run for R, a reply for R that an outsider's words came with", workingFor(seat("r"), "b"),
			words("r", "email:one"), false},
		{"a run for R that their words came with, the same for R", workingFor(words("r", "email:one"), "b"),
			words("r", "email:one"), true},
		{"that run, a reply that another outsider's came with", workingFor(words("r", "email:one"), "b"),
			words("r", "email:two"), false},
		{"that run, a reply for R with nobody's", workingFor(words("r", "email:one"), "b"), seat("r"), true},
		{"a run for its own seat, a reply for it that an outsider's words came with", requester("swe"),
			words("swe", "email:one"), false},
	}
	for _, tc := range cases {
		run := PendingRun{TurnID: "t1", AgentHandle: "swe", Status: StatusAwaiting,
			ConversationKey: answerOnTheDM.Identity, PartitionKey: answerOnTheDM.Partition,
			AskedAt: asked, Audience: "cto"}
		tc.run(&run)
		reply := Reply{Conv: answerOnTheDM, Events: []*events.Event{replyAt("use main", asked.Add(time.Second))},
			Writer: "cto", Says: true, WorkingFor: tc.carries}
		if _, got, err := reply.Best(t.Context(), []PendingRun{run}, &labelled{}); err != nil || got != tc.answers {
			t.Errorf("%s: answers = %v, want %v", tc.name, got, tc.answers)
		}
	}
}

// A REPLY WRITTEN FOR SOMEBODY ELSE LEAVES THE RUN PARKED, through the
// coordinator. The run works for ada; the cto, whom it asked, replies in a turn
// working for omar, so the reply is omar's work, owed its own turn held to
// omar's apps, and not the run's. The cto's reply written for ada answers it.
//
// Mutation: drop the clause from putTo, and omar's reply answers ada's run.
func TestAReplyWrittenForSomebodyElseLeavesTheRunParked(t *testing.T) {
	t.Parallel()
	rig := parkedOnAQuestionFor(t, &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}, "cto")
	reply := chatReply(answerOnTheDM, "use main", nil)
	reply.Writer = "cto"
	reply.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "omar"}
	disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("a reply written for omar = %q, %v, want %q: the run works for ada", disposition, err,
			AnswerNotMine)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("run = %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
	reply.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	if disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply); err != nil ||
		disposition != AnswerConsumed {
		t.Fatalf("the cto's reply written for ada = %q, %v, want %q", disposition, err, AnswerConsumed)
	}
}
