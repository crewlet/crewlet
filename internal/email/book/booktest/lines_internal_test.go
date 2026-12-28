package booktest

import (
	"testing"
	"time"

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
	if s := w.take(w.notice(ours.ID, email.Notice{Why: mailtext.InboxFull})); s.State != email.StateClosed {
		t.Errorf("behind a thousand lines a notice is %s", words(s))
	}
	if m := w.message(ours.ID); m.State != email.StateUndelivered || m.Reason != book.ReasonFull {
		t.Errorf("behind a thousand lines an email that came back is %s for %q", m.State, m.Reason)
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
	// Of a system's nothing is lost: nobody is told of one that no line is kept of, so it is not
	// taken, and its sender brings it again.
	if s := w.take(ruled(w.private(system("bills"), "maya"), "macros")); s.State != "" || s.Room.May != email.MayLater ||
		s.Room.Limit != book.LimitLines || !s.Room.Until.After(w.time()) { //fixedwait:stated the clock of the book, which the test sets
		t.Errorf("behind a thousand lines one that a system sent is %s", words(s))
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
