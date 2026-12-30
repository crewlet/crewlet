package booktest

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
)

// A STRANGER MUST NOT FILL THE BOOK. What no model has read costs nobody anything to send,
// and each is a line in the book and a record on its log. So after a thousand in a day
// nothing is kept of the next, and whoever brings it hears the same as before. It is no
// case of the suite, since a store on a disk would write a thousand lines for it.
func TestAThousandLinesADayAreEnough(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(_ *testing.T, l func() book.Limits) Book { return New(l) })
	ours := w.answered(w.taken(eve, "maya"))
	two := w.written(w.draft(w.taken(eve, "maya"))) // copies left, of which one was not answered
	w.check(two, email.WordSend)
	w.leaves(two, email.Outcome{Unsure: true})
	w.pass(5 * time.Minute)
	w.leaves(two, email.Outcome{State: email.StateDelivered})
	known := w.mail(tom, "maya")
	w.take(silent(known))
	b := w.book.(*twin)
	lines := counter{coord.OrgScope, book.CounterLines}
	for i, p := range period.Periods {
		b.counts[lines] = append(b.counts[lines], book.Count{Scope: lines.scope, Counter: lines.name, Period: p,
			Label: w.current().Windows[i].Label, Used: 999})
	}
	last := w.take(ruled(w.mail(eve, "maya", "ben"), "macros")) // for two agents, of whom the second has no room
	if rows := w.list(email.Filter{States: []email.State{email.StateRefused}}); len(rows) != 1 || rows[0].ID != last.ID {
		t.Fatalf("the thousandth line: %d are kept", len(rows))
	}
	// But a notice that took back a copy is kept, or the same one, brought again, would take back the other copy as
	// well. No stranger has that for free: there are two at most for an email of ours.
	for _, c := range []struct {
		id    uuid.UUID
		state email.State
		kept  bool
	}{{ours.ID, email.StateUndelivered, true}, {ours.ID, email.StateUndelivered, false}, {two, email.StateUnsure, true}} {
		notice := w.notice(c.id, email.Notice{Why: mailtext.InboxFull})
		for range 2 {
			s := w.take(notice)
			if _, kept := w.find(s.ID); s.State != email.StateClosed || kept != c.kept {
				t.Errorf("behind a thousand lines a notice is %s, and kept: %v", words(s), kept)
			}
			if m := w.message(c.id); m.State != c.state || m.Reason != book.ReasonFull {
				t.Errorf("behind a thousand lines an email that came back is %s for %q, want %s", m.State, m.Reason, c.state)
			}
			notice = again(notice)
		}
	}
	away := w.mail(eve, "maya")
	away.Kind = email.KindAutomatic
	for want, a := range map[email.State]email.Arrival{email.StateRefused: ruled(w.mail(eve, "maya"), "macros"), email.StateClosed: away} {
		s := w.take(a)
		if s.State != want {
			t.Errorf("behind a thousand lines it is %s, want %q", words(s), want)
		}
		if _, kept := w.find(s.ID); kept {
			t.Errorf("behind a thousand lines another %q one is kept", want)
		}
	}
	// Strangers can't use up what a listed system has. Of its emails a hundred are taken in a day,
	// and none is lost: the next one is brought again.
	for i := range 100 {
		if s := w.take(ruled(w.private(system("bills"), "maya"), "macros")); s.State != email.StateHeld {
			t.Fatalf("behind a thousand lines email %d of a system is %s", i+1, words(s))
		}
	}
	if s := w.take(ruled(w.private(system("bills"), "maya"), "macros")); s.State != "" || s.Room.May != email.MayLater ||
		s.Room.Limit != book.LimitWriter || !s.Room.Until.After(w.time()) { //fixedwait:stated the clock of the book, which the test sets
		t.Errorf("behind a hundred of its own it is %s", words(s))
	}
	// Nor beside one that a model was asked about.
	if s := w.take(ruled(again(known), "macros")); s.State != email.StateRefused {
		t.Errorf("a rule can't refuse what was asked about: %s", words(s))
	} else if rows := w.list(email.Filter{Address: tom.Address}); len(rows) != 1 || rows[0].State != email.StateChecked {
		t.Errorf("%d rows of an email that was asked about once", len(rows))
	}
	w.pass(24 * time.Hour)
	if s := w.take(ruled(w.mail(eve, "maya"), "macros")); w.message(s.ID).State != email.StateRefused {
		t.Error("the next day nothing is kept")
	}
}
