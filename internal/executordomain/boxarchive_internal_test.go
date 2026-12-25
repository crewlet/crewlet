package executordomain

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// sealed is the name of the box seat's turn of conversation left, of size
// bytes, under a seat budget of budget.
func sealed(seat, conversation, turn string, size, budget int64) BoxArchive {
	return BoxArchive{Handle: seat, Turn: turn, ConversationKey: conversation, Act: BoxArchiveName,
		Object: keyAt(monday).String(), ObjectHash: string(objstore.HashOf([]byte("box/" + turn))),
		ObjectSize: size, Base: executorkeep.BoxBaseWhole, Harness: "claude-code", Cell: "container",
		Setup: "setup-1", BoxSince: monday, Budget: budget}
}

// taking is p's take by the turn by.
func taking(p BoxArchive, by string) BoxArchive {
	return BoxArchive{Handle: p.Handle, Turn: p.Turn, ConversationKey: p.ConversationKey,
		Act: BoxArchiveTake, Object: p.Object, By: by}
}

// box applies one record of a sealed box, and answers the rows it wrote.
func (e *estate) box(p BoxArchive) int {
	e.t.Helper()
	_, n := e.apply(ConversationSubject(p.Handle, p.ConversationKey, p.Turn), OpBoxArchive,
		seatScope(p.Handle), p)
	return n
}

// archived is the box archive handle's turn left, and false where none.
func (e *estate) archived(handle, turn string) (executorkeep.BoxArchiveRow, bool) {
	e.t.Helper()
	var (
		row   executorkeep.BoxArchiveRow
		found bool
	)
	if err := e.db.Read(e.t.Context(), func(tx *sql.Tx) (err error) {
		row, found, err = readArchive(e.t.Context(), tx, handle, turn)
		return err
	}); err != nil {
		e.t.Fatalf("read %s's box archive of turn %s: %v", handle, turn, err)
	}
	return row, found
}

// NO SEALED BOX OUTLIVES ITS SESSION: every record that takes a turn's object
// off its row, or deletes the row, takes the box archive the turn left with it,
// in the same apply ([releaseSessionObjects]), since no next turn continues a
// box whose session is gone. One case per such record; another seat's archive
// stays.
//
// Mutation: drop turnArchiveStatement from releaseSessionObjects, or
// seatArchivesStatement from its seat's case, and the cases go red.
func TestNoBoxArchiveOutlivesItsSession(t *testing.T) {
	t.Parallel()
	pdf, image := payload("pdf", 30), payload("image", 20)
	for _, tc := range []struct {
		name string
		// run applies the records, and answers the turn whose archive must go.
		run func(e *estate) string
	}{
		{"the seat's budget releases an ended session", func(e *estate) string {
			old := newTurn()
			e.capture(naming(capturing("ana", "chat:a", old, 1, 1, 10, 100), pdf, image))
			e.end(ending("ana", "chat:a", old, "", completed))
			e.box(sealed("ana", "chat:a", old, 40, budget))
			e.capture(capturing("ana", "chat:b", newTurn(), 1, 1, 60, 100))
			return old
		}},
		{"an end retires a spent session", func(e *estate) string {
			spent, spender := newTurn(), newTurn()
			e.capture(capturingSession("ana", "chat:room", spent, "s-1", 1))
			e.end(ending("ana", "chat:room", spent, "", completed))
			e.box(sealed("ana", "chat:room", spent, 40, budget))
			e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", spender, ""))
			e.end(ending("ana", "chat:room", spender, "", exhausted("s-1")))
			return spent
		}},
		{"an end dedupes an older attempt", func(e *estate) string {
			older, retry := newTurn(), newTurn()
			e.capture(capturing("ana", "task:ENG-7", older, 1, 1, 10, budget))
			e.end(ending("ana", "task:ENG-7", older, "work-1", completed))
			e.box(sealed("ana", "task:ENG-7", older, 40, budget))
			e.capture(capturing("ana", "task:ENG-7", retry, 1, 1, 10, budget))
			e.end(ending("ana", "task:ENG-7", retry, "work-1", completed))
			return older
		}},
		{"an end absorbs what its read handed out", func(e *estate) string {
			shown, reader := newTurn(), newTurn()
			e.capture(capturing("ana", "chat:room", shown, 1, 1, 10, budget))
			e.end(ending("ana", "chat:room", shown, "", completed))
			e.box(sealed("ana", "chat:room", shown, 40, budget))
			e.capture(launching(e.head("ana", "chat:room"), capturing("ana", "chat:room", reader, 1, 1, 10, budget)))
			e.end(ending("ana", "chat:room", reader, "", completed))
			return shown
		}},
		{"the retention deletes a turn", func(e *estate) string {
			turn := newTurn()
			e.capture(capturing("ana", "chat:room", turn, 1, 1, 10, budget))
			ended, _ := e.end(ending("ana", "chat:room", turn, "", completed))
			e.box(sealed("ana", "chat:room", turn, 40, budget))
			e.apply(ConversationSubject("ana", "chat:room", turn), OpDelete, ScopeSet{Subject: true},
				Delete{Handle: "ana", Turn: turn, ConversationKey: "chat:room", Cutoff: stamped(ended.Seq)})
			return turn
		}},
		{"the seat is removed", func(e *estate) string {
			turn := newTurn()
			e.capture(capturing("ana", "chat:room", turn, 1, 1, 10, budget))
			e.box(sealed("ana", "chat:room", turn, 40, budget))
			e.removeSeat("ana")
			return turn
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			bystander := newTurn()
			e.capture(capturing("ben", "chat:room", bystander, 1, 1, 10, budget))
			if n := e.box(sealed("ben", "chat:room", bystander, 40, budget)); n != 1 {
				t.Fatalf("the premise: the bystander's box was named with %d rows", n)
			}
			turn := tc.run(e)
			if row, found := e.archived("ana", turn); found {
				t.Errorf("the turn's box archive outlived its session: %+v", row)
			}
			if _, found := e.archived("ben", bystander); !found {
				t.Error("another seat's box archive went too")
			}
		})
	}
}

// THE NEWEST WORK IS WHAT THE NEXT TURN GOES ON FROM, NEVER AN OLDER SEALED BOX: one turn took
// the box and went on in another, and a second, which began beside it, ended with a session of
// its own. The conversation's next turn continues that one, so it asks for its box. The older
// one stays named while the turn that took it is at work, whose base it is, and goes with its
// session as the next turn ends.
//
// Mutation: read an ended turn with no session as the head, or drop turnArchiveStatement from
// releaseSessionObjects, and this goes red.
func TestTheNewestTurnsWorkWinsOverAnOlderSealedBox(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	base, aside, beside, next := newTurn(), newTurn(), newTurn(), newTurn()
	ends := func(turn string) {
		e.capture(launching(e.head("ana", "chat:room"), capturing("ana", "chat:room", turn, 1, 1, 10, budget)))
		e.end(ending("ana", "chat:room", turn, "", completed))
	}
	ends(base)
	box := sealed("ana", "chat:room", base, 40, budget)
	e.box(box)
	e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", aside, ""))
	if n := e.box(taking(box, aside)); n != 1 {
		t.Fatalf("the premise: the take wrote %d rows, want one", n)
	}

	ends(beside)
	if head := e.head("ana", "chat:room"); head.Session == nil || head.Session.Turn != beside {
		t.Fatalf("the next turn continues %+v, want the newest, %s", head.Session, beside)
	}
	if _, found := e.archived("ana", base); !found {
		t.Error("the box of a turn still at work went, whose base it is")
	}

	e.end(ending("ana", "chat:room", aside, "", completed))
	if head := e.head("ana", "chat:room"); head.Session == nil || head.Session.Turn != beside {
		t.Fatalf("once the box's holder is over the next turn continues %+v, want %s still", head.Session, beside)
	}
	ends(next)
	if row, found := e.archived("ana", base); found {
		t.Errorf("the older box outlived the turns since: %+v", row)
	}
}

// A BOX IS NAMED ONCE, AND ONLY FOR A SESSION ITS CONVERSATION KEEPS: a turn
// whose row names no object, or another conversation, gets no archive, and a
// second name of the same turn neither replaces nor adds one.
//
// Mutation: drop the session guard from nameArchive, or replace on conflict,
// and a case goes red.
func TestABoxIsNamedOnceForTheSessionItsConversationKeeps(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	unknown := newTurn()
	if n := e.box(sealed("ana", "chat:room", unknown, 40, budget)); n != 0 {
		t.Errorf("a box of a turn with no row wrote %d rows", n)
	}
	turn := newTurn()
	e.capture(capturing("ana", "chat:room", turn, 1, 1, 10, budget))
	if n := e.box(sealed("ana", "chat:other", turn, 40, budget)); n != 0 {
		t.Errorf("a box naming another conversation than its turn's wrote %d rows", n)
	}
	first := sealed("ana", "chat:room", turn, 40, budget)
	if n := e.box(first); n != 1 {
		t.Fatalf("the turn's box wrote %d rows, want 1", n)
	}
	again := sealed("ana", "chat:room", turn, 50, budget)
	again.Object = keyAt(monday.Add(1)).String()
	if n := e.box(again); n != 0 {
		t.Errorf("a second box of the turn wrote %d rows", n)
	}
	if row, _ := e.archived("ana", turn); row.Object.Key.String() != first.Object || row.Object.Size != 40 {
		t.Errorf("the turn's archive is %+v, want the first named", row)
	}
}

// A SEAT'S BOXES ARE HELD TO ITS BUDGET OLDEST FIRST, never the one just named:
// what a seat keeps is the boxes its newest turns left, the ones a conversation
// is likeliest to continue. Every node releases the same ones, from the budget
// the record carries.
//
// Mutation: release the newest first, or count the one just named as
// releasable, and the wrong box goes.
func TestASeatsBoxesAreHeldToItsBudgetOldestFirst(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	const seatBudget = 100
	var turns []string
	for i, conversation := range []string{"chat:a", "chat:b", "chat:c"} {
		turn := newTurn()
		turns = append(turns, turn)
		e.capture(capturing("ana", conversation, turn, 1, 1, 10, budget))
		e.box(sealed("ana", conversation, turn, 40, seatBudget))
		if i < 2 {
			if _, found := e.archived("ana", turn); !found {
				t.Fatalf("box %d was released within the budget", i)
			}
		}
	}
	kept := func() []string {
		var out []string
		for _, turn := range turns {
			if _, found := e.archived("ana", turn); found {
				out = append(out, turn)
			}
		}
		return out
	}
	if got, want := kept(), turns[1:]; !slices.Equal(got, want) {
		t.Errorf("the seat keeps %v past its budget, want the two newest %v", got, want)
	}
	big := newTurn()
	turns = append(turns, big)
	e.capture(capturing("ana", "chat:d", big, 1, 1, 10, budget))
	e.box(sealed("ana", "chat:d", big, 90, seatBudget))
	if got, want := kept(), []string{big}; !slices.Equal(got, want) {
		t.Errorf("the seat keeps %v once a 90-byte box is named, want only it %v", got, want)
	}
}

// A SEALED BOX IS TAKEN BY THE LIVE TURN CONTINUING IT: a taker whose row holds
// another base, or a take naming an object the row no longer names, writes
// nothing. FROM THE HOLDER ITS LAUNCH READ AND NO OTHER: a turn whose take names the
// one holding the box takes it over, though the log never heard that one end, and
// one that read an earlier state of the row, late or beside another, writes nothing.
//
// Mutation: drop the base check, the object match or the holder from takeArchive,
// and a case goes red.
func TestASealedBoxIsTakenByTheLiveTurnContinuingIt(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	base := newTurn()
	e.capture(capturing("ana", "chat:room", base, 1, 1, 10, budget))
	e.end(ending("ana", "chat:room", base, "", completed))
	box := sealed("ana", "chat:room", base, 40, budget)
	e.box(box)

	stranger := newTurn()
	e.capture(capturing("ana", "chat:other", stranger, 1, 1, 10, budget))
	if n := e.box(taking(box, stranger)); n != 0 {
		t.Errorf("a turn continuing another base took the box (%d rows)", n)
	}
	first, second := newTurn(), newTurn()
	e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", first, ""))
	moved := taking(box, first)
	moved.Object = keyAt(monday.Add(1)).String()
	if n := e.box(moved); n != 0 {
		t.Errorf("a take naming another object took the box (%d rows)", n)
	}
	if n := e.box(taking(box, first)); n != 1 {
		t.Fatalf("the continuation's take wrote %d rows, want 1", n)
	}
	e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", second, ""))
	if n := e.box(taking(box, second)); n != 0 {
		t.Errorf("a take that read the box as nobody's took it from the turn holding it (%d rows)", n)
	}
	over := taking(box, second)
	over.Held = &BoxHeld{By: first}
	if n := e.box(over); n != 1 {
		t.Errorf("the next continuation could not take over from the holder it names (%d rows)", n)
	}
	if n := e.box(taking(box, first)); n != 0 {
		t.Errorf("the earlier continuation took the box back from the later one (%d rows)", n)
	}
	if row, _ := e.archived("ana", base); row.TakenBy != second {
		t.Errorf("the box is taken by %q, want the second continuation", row.TakenBy)
	}
}

// A SEALED BOX COUNTS THE RESTORES THAT CAME TO NO JOB. Each take writes the count
// it names, one of the turn that holds the box already too, whose launch died in the
// last; a record of that take applied late writes nothing. A return gives the box to
// the conversation's next turn while its taker still lives, and moves the count alone
// once nobody holds the box; one of a turn that does not hold it, or naming another
// object, writes nothing.
//
// Mutations, each red: drop the count from takeArchiveStatement; refuse every second
// take of one turn, or take the late one; return a box another turn holds; leave the
// taker on a returned row; drop the object match from returnArchive.
func TestASealedBoxCountsTheRestoresThatCameToNoJob(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	base, first, second := newTurn(), newTurn(), newTurn()
	e.capture(capturing("ana", "chat:room", base, 1, 1, 10, budget))
	e.end(ending("ana", "chat:room", base, "", completed))
	box := sealed("ana", "chat:room", base, 40, budget)
	e.box(box)
	e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", first, ""))
	e.begin(beginning(e.head("ana", "chat:room"), "ana", "chat:room", second, ""))

	act := func(what BoxArchiveAct, by string, tries int) BoxArchive {
		p := taking(box, by)
		p.Act, p.Held = what, &BoxHeld{Tries: tries}
		return p
	}
	elsewhere := act(BoxArchiveReturn, first, 0)
	elsewhere.Object = keyAt(monday.Add(1)).String()
	for _, step := range []struct {
		name  string
		p     BoxArchive
		wrote int
		by    string
		tries int
	}{
		{"the first take", act(BoxArchiveTake, first, 1), 1, first, 1},
		{"that take applied late", act(BoxArchiveTake, first, 1), 0, first, 1},
		{"its relaunch's take", act(BoxArchiveTake, first, 2), 1, first, 2},
		{"a return of a turn that holds nothing", act(BoxArchiveReturn, second, 0), 0, first, 2},
		{"a return naming another object", elsewhere, 0, first, 2},
		{"the holder's return", act(BoxArchiveReturn, first, 1), 1, "", 1},
		{"the next turn's take, the last taker alive", act(BoxArchiveTake, second, 2), 1, second, 2},
		{"its return", act(BoxArchiveReturn, second, 3), 1, "", 3},
		{"a return of a box nobody holds", act(BoxArchiveReturn, second, 2), 1, "", 2},
	} {
		if n := e.box(step.p); n != step.wrote {
			t.Errorf("%s wrote %d rows, want %d", step.name, n, step.wrote)
		}
		if row, found := e.archived("ana", base); !found || row.TakenBy != step.by || row.Tries != step.tries {
			t.Errorf("after %s the box is %q's at %d tries (found %v), want %q's at %d", step.name,
				row.TakenBy, row.Tries, found, step.by, step.tries)
		}
	}
}

// A RELEASE TAKES OFF ONLY THE BOX IT READ, HELD AS IT READ IT: one naming another
// object than the row's, or another holder, writes nothing, so a release that lands
// late removes neither an archive named since nor one a later turn restores.
//
// Mutation: drop the object or the holder from releaseArchiveStatement's guard,
// and the row goes.
func TestABoxReleaseTakesOffOnlyTheBoxItRead(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn := newTurn()
	e.capture(capturing("ana", "chat:room", turn, 1, 1, 10, budget))
	box := sealed("ana", "chat:room", turn, 40, budget)
	e.box(box)
	release := BoxArchive{Handle: "ana", Turn: turn, ConversationKey: "chat:room",
		Act: BoxArchiveRelease, Object: keyAt(monday.Add(1)).String(), Reason: executorkeep.BoxReleaseCorrupt}
	if n := e.box(release); n != 0 {
		t.Errorf("a release of another object wrote %d rows", n)
	}
	release.Object, release.Held = box.Object, &BoxHeld{By: newTurn()}
	if n := e.box(release); n != 0 {
		t.Errorf("a release of a box the turn it names does not hold wrote %d rows", n)
	}
	release.Held = nil
	if n := e.box(release); n != 1 {
		t.Errorf("the release of the box wrote %d rows, want 1", n)
	}
	if _, found := e.archived("ana", turn); found {
		t.Error("the released box is still named")
	}
}
