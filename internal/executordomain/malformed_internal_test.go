package executordomain

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A MALFORMED RECORD IS SAID, of every operation and with what is wrong, and
// writes nothing: its writer broke a rule of its own, and nothing else shows that
// what it said is missing.
//
// Mutation: answer nothing where a case's fault is found, and it goes red.
func TestAMalformedRecordOfEveryOperationIsSaid(t *testing.T) {
	t.Parallel()
	turn, elsewhere := newTurn(), ConversationSubject("ana", "chat:other", "")
	on, seat := ConversationSubject("ana", "chat:a", turn), SeatSubject("ana")
	capture := func(spoil func(*Capture)) Capture {
		c := capturing("ana", "chat:a", turn, 1, 1, 100, budget)
		spoil(&c)
		return c
	}
	begin := func(spoil func(*Begin)) Begin {
		b := Begin{Handle: "ana", Turn: turn, ConversationKey: "chat:a", ReadThrough: 7}
		spoil(&b)
		return b
	}
	due := monday.Add(time.Hour)
	followUp := func(spoil func(*FollowUpSet)) FollowUpSet {
		f := FollowUpSet{Handle: "ana", ID: uuid.NewString(), Turn: turn, Task: "Check the deploy.", At: due,
			Until: due, Next: due, WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}}
		spoil(&f)
		return f
	}
	completed := executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}
	covered := map[OpKind]bool{}
	for name, c := range map[string]struct {
		subject Subject
		op      OpKind
		payload any
		says    string
	}{
		"a begin on another subject": {elsewhere, OpBegin, begin(func(*Begin) {}), "another subject"},
		"a begin of no conversation": {ConversationSubject("ana", "", turn), OpBegin,
			begin(func(b *Begin) { b.ConversationKey = "" }), "no conversation"},
		"a begin of no read": {on, OpBegin,
			begin(func(b *Begin) { b.ReadThrough = 0 }), "read_through"},
		"a begin absorbing itself": {on, OpBegin,
			begin(func(b *Begin) { b.Absorbs = []string{turn} }), "absorbs"},
		"a begin on a base not read": {on, OpBegin,
			begin(func(b *Begin) { b.BaseTurn = newTurn() }), "base_turn"},
		"a capture on another subject": {elsewhere, OpCapture, capture(func(*Capture) {}), "another subject"},
		"a capture of no object": {on, OpCapture,
			capture(func(c *Capture) { c.Object = "session-7" }), "object"},
		"a capture of no budget": {on, OpCapture,
			capture(func(c *Capture) { c.SeatBudget = 0 }), "seat_budget"},
		"a capture of a context below 0": {on, OpCapture,
			capture(func(c *Capture) { c.ContextTokens = -1 }), "context_tokens"},
		"a capture of plain bytes below 0": {on, OpCapture,
			capture(func(c *Capture) { c.PlainBytes = -1 }), "plain_bytes"},
		"a capture absorbing itself": {on, OpCapture,
			capture(func(c *Capture) { c.ReadThrough, c.Absorbs = 7, []string{turn} }), "absorbs"},
		"a capture of odd media": {on, OpCapture,
			capture(func(c *Capture) { c.ArchiveBytes = 9 }), "archive_bytes"},
		"a capture of odd shed plans": {on, OpCapture,
			capture(func(c *Capture) { c.ShedPlans = &executorkeep.ShedPlans{} }), "shed_plans"},
		"an end on another subject": {elsewhere, OpEnd,
			ending("ana", "chat:a", turn, "", completed), "another subject"},
		"an end of no turn": {ConversationSubject("ana", "chat:a", ""), OpEnd,
			ending("ana", "chat:a", "", "", completed), "no turn"},
		"a delete on another subject": {elsewhere, OpDelete,
			Delete{Handle: "ana", Turn: turn, ConversationKey: "chat:a"}, "another subject"},
		"a delete of no turn": {ConversationSubject("ana", "chat:a", ""), OpDelete,
			Delete{Handle: "ana", ConversationKey: "chat:a"}, "no turn"},
		"a delete of a turn on a seat": {seat, OpDelete, Delete{Handle: "ana", Turn: turn}, "names a turn"},
		"a seat's delete of another":   {seat, OpSeatDelete, SeatDelete{Handle: "ben"}, "another subject"},
		"a seat's delete of none":      {seat, OpSeatDelete, SeatDelete{}, "no seat"},
		"a box archive of no object": {on, OpBoxArchive,
			BoxArchive{Handle: "ana", Turn: turn, ConversationKey: "chat:a", Act: BoxArchiveTake}, "no object"},
		"a box archive of no act": {on, OpBoxArchive,
			BoxArchive{Handle: "ana", Turn: turn, ConversationKey: "chat:a", Act: "bury", Object: "o"}, "act"},
		"a box archive of no base": {on, OpBoxArchive,
			BoxArchive{Handle: "ana", Turn: turn, ConversationKey: "chat:a", Act: BoxArchiveName, Object: "o"}, "base"},
		"a plans reset of no seat": {ConversationSubject("", "chat:a", turn), OpPlansReset,
			PlansReset{ConversationKey: "chat:a", Turn: turn}, "no seat"},
		"a follow-up of no turn": {seat, OpFollowUpSet,
			followUp(func(f *FollowUpSet) { f.Turn = "" }), "no turn"},
		"a follow-up of an odd id": {seat, OpFollowUpSet,
			followUp(func(f *FollowUpSet) { f.ID = strings.ToUpper(f.ID) + "x" }), "id"},
		"a follow-up of no task": {seat, OpFollowUpSet,
			followUp(func(f *FollowUpSet) { f.Task = "" }), "no task"},
		"a follow-up for nobody named": {seat, OpFollowUpSet,
			followUp(func(f *FollowUpSet) { f.WorkingFor = nil }), "working_for"},
		"a cancel of no follow-up": {seat, OpFollowUpCancel, FollowUpCancel{Handle: "ana"}, "no follow-up"},
		"a fire at no instant":     {seat, OpFollowUpFired, FollowUpFired{Handle: "ana", ID: "f"}, "no fire"},
		"harness files of another set": {HarnessSubject("ana", "codex"), OpHarnessApply,
			HarnessFiles{Handle: "ana", Harness: "claude-code"}, "not the set"},
	} {
		covered[c.op] = true
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			_, rows := e.apply(c.subject, c.op, seatScope("ana"), c.payload)
			if rows != 0 || len(e.said) != 1 || !strings.HasPrefix(e.said[0], string(c.op)+": seat ") ||
				!strings.Contains(e.said[0], c.says) {
				t.Errorf("wrote %d rows and said %q; want none, and one line of its operation, its seat and %q",
					rows, e.said, c.says)
			}
		})
	}
	for _, op := range []OpKind{OpBegin, OpCapture, OpEnd, OpDelete, OpSeatDelete, OpBoxArchive, OpPlansReset,
		OpFollowUpSet, OpFollowUpCancel, OpFollowUpFired, OpHarnessApply} {
		if !covered[op] {
			t.Errorf("no case spoils a %s", op)
		}
	}
}

// A RECORD ABOUT A TURN OF ANOTHER CONVERSATION OR WORK THAN ITS ROW IS SAID, and
// one the rows no longer admit is not: a late capture, a second begin or end, a
// delete before its time and a record of a removed seat come of ordinary retries
// and races, on every fleet.
//
// Mutation: say what the rows no longer admit, or pass over the other conversation
// without a word, and a step goes red.
func TestARecordTheRowsNoLongerAdmitIsNotMalformed(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	completed := executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}
	turn := newTurn()
	first := capturing("ana", "chat:a", turn, 1, 2, 100, budget)
	first.WorkKey = "jira:A-1"
	quiet := func(what string, rows int) {
		t.Helper()
		if rows != 0 || len(e.said) != 0 {
			t.Errorf("%s wrote %d rows and said %q, want neither", what, rows, e.said)
		}
	}
	loud := func(what string, rows int) {
		t.Helper()
		if rows != 0 || len(e.said) != 1 || !strings.Contains(e.said[0], otherThanItsRow) {
			t.Errorf("%s wrote %d rows and said %q, want none and the turn's row named", what, rows, e.said)
		}
	}
	if _, rows := e.capture(first); rows == 0 || len(e.said) != 0 {
		t.Fatalf("a whole capture wrote %d rows and said %q", rows, e.said)
	}
	late := first
	late.CaptureSeq = 1
	_, rows := e.capture(late)
	quiet("an older capture", rows)

	other := first
	other.ConversationKey, other.CaptureSeq = "chat:b", 3
	_, rows = e.capture(other)
	loud("a capture of another conversation", rows)
	other = first
	other.WorkKey, other.CaptureSeq = "jira:A-2", 3
	_, rows = e.capture(other)
	loud("a capture of another work", rows)
	_, rows = e.begin(Begin{Handle: "ana", Turn: turn, ConversationKey: "chat:b", ReadThrough: 7})
	loud("a begin of another conversation", rows)
	_, rows = e.end(ending("ana", "chat:b", turn, "jira:A-1", completed))
	loud("an end of another conversation", rows)
	box := BoxArchive{Handle: "ana", Turn: turn, ConversationKey: "chat:b", Act: BoxArchiveName,
		Object: keyAt(monday).String(), Base: executorkeep.BoxBaseWhole, Budget: budget}
	loud("a box archive of another conversation", e.box(box))

	_, rows = e.apply(ConversationSubject("ana", "chat:a", turn), OpDelete, seatScope("ana"),
		Delete{Handle: "ana", Turn: turn, ConversationKey: "chat:a", Cutoff: monday.Add(-time.Hour)})
	quiet("a delete before its time", rows)

	_, rows = e.apply(ConversationSubject("ana", "chat:b", turn), OpDelete, seatScope("ana"),
		Delete{Handle: "ana", Turn: turn, ConversationKey: "chat:b", Cutoff: stamped(99)})
	loud("a delete of another conversation", rows)
	gone := newTurn()
	_, rows = e.apply(ConversationSubject("ana", "chat:a", gone), OpDelete, seatScope("ana"),
		Delete{Handle: "ana", Turn: gone, ConversationKey: "chat:a", Cutoff: stamped(99)})
	quiet("a delete of a turn already gone", rows)

	if _, rows = e.end(ending("ana", "chat:a", turn, "jira:A-1", completed)); rows == 0 || len(e.said) != 0 {
		t.Fatalf("a whole end wrote %d rows and said %q", rows, e.said)
	}
	_, rows = e.end(ending("ana", "chat:a", turn, "jira:A-1", executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
		Decision: strings.Repeat("w", executorkeep.WordMaxBytes+1)}))
	quiet("a second end", rows)
	late.CaptureSeq = 9
	_, rows = e.capture(late)
	quiet("a capture of a turn that ended", rows)
	late.ConversationKey = "chat:b"
	_, rows = e.capture(late)
	quiet("one naming another conversation, which loses nothing by then", rows)
	_, rows = e.apply(SeatSubject("ana"), OpFollowUpCancel, seatScope("ana"), FollowUpCancel{Handle: "ana", ID: "gone"})
	quiet("a cancel of a follow-up already gone", rows)

	live := newTurn()
	e.capture(capturing("ana", "chat:c", live, 1, 1, 100, budget))
	e.removeSeat("ana")
	_, rows = e.apply(ConversationSubject("ana", "chat:b", live), OpDelete, seatScope("ana"),
		Delete{Handle: "ana", Turn: live, ConversationKey: "chat:b", Cutoff: stamped(99)})
	loud("a delete of another conversation than its tombstone's", rows)
	_, rows = e.capture(capturing("ana", "chat:a", newTurn(), 1, 1, 100, budget))
	quiet("a capture of a removed seat", rows)
}
