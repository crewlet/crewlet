package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// BEFORE THE TURN OF AN EMAIL STARTS it is asked once more whether it still may, for its wake
// can have waited in the inbox for hours, behind other work or a pause. By then
//   - THE EMAIL CAN BE OVER: whoever wrote has got the fixed sentence or gets it next, the day of a stray
//     has gone by, or somebody erased it. No turn starts, since nobody waits for its answer any more.
//   - WHOM THE TURN WORKS FOR CAN HAVE LEFT THE COMPANY: a colleague who wrote, or whoever asked for the
//     email it tells of. No turn starts, and who wrote gets the fixed sentence once their day is over.
//   - A SYSTEM OR A SITE CAN BE LISTED NO MORE, and with the entry its job is gone. No turn starts.
//   - EMAIL CAN BE OFF, and the turn would have nothing to answer with. The wake waits aside on
//     the inbox, whose other mail goes on. To work it now would use it up: a copy starts none.
//
// WHERE THE BOOK CAN'T BE ASKED THE WAKE GOES ON, since its turn asks it again, as it begins (emailwords.go) or for
// what it writes. Where nobody can tell whether whom it works for is still there it waits: nothing asks that later.

// emailAskedFor is how long a delivery waits for each of the two answers about its emails. A
// node without the rows asks one that has them, and a second one where the first is silent, so
// it is as long as two such attempts.
const emailAskedFor = 2 * estate.ReadAttempt

// emailIsOver is said in the log of a wake whose turn is not to start any more.
const emailIsOver = "the email got the fixed sentence or gets it next, ended without it, was erased, needs nothing more, is work for a " +
	"colleague who has left since, or came from a system or a site that the company lists no more, so no turn runs for it"

// emailWaitsLine is why the wake of an email waits aside.
const emailWaitsLine = "can't work on email at the moment; this runs as soon as it can"

// standingEmails is [Dispatcher.StandingEmails]: evs without the wake of each email whose turn
// is not to start any more, and what the rest waits aside under where it can't start yet.
func (e *Engine) standingEmails(ctx context.Context, handle string, evs []*events.Event) ([]*events.Event, besideAnswer) {
	left, unread := askOfEmails(ctx, handle, evs, e.emailStands)
	if unread != nil {
		log.WarnContext(ctx, "email_wake_unasked", "agent", handle, "error", unread.Error(),
			"detail", "whether an email still waits for a turn can't be read, so it is not kept from one")
	}
	if len(emailWakesIn(left)) == 0 {
		return left, besideAnswer{}
	}
	later := e.emailOn()
	if later == nil {
		left, later = askOfEmails(ctx, handle, left, func(ctx context.Context, about emailwake.About) (bool, error) {
			return e.stillTheCompanys(ctx, handle, about)
		})
	}
	wakes, unheard := emailWakesIn(left), false
	switch room, known := queue.AsideRoom(ctx); {
	case later == nil:
		e.waitsTold.forget(handle, wakes)
		return left, besideAnswer{}
	case known && room < len(left):
		// AN INBOX WITH MORE ASIDE THAN IT KEEPS TAKES NO NEW MAIL, and email being off is not to
		// keep an agent from all its other work. So these are let go, and the book sends each of them again.
		kept, untold := e.letGo(ctx, left)
		if gone := len(wakes) - len(emailWakesIn(kept)); gone > 0 {
			log.WarnContext(ctx, "email_wake_let_go", "agent", handle, "wakes", gone, "error", later.Error(),
				"detail", "the inbox holds as many messages aside as it keeps, so these emails don't wait there: the "+
					"agent is told of each once more later")
		}
		if untold == nil {
			return kept, besideAnswer{}
		}
		// WHAT THE BOOK CAN'T HEAR OF NOW would be lost. It is deferred, and so asked about again as
		// the seat's lease is renewed: aside, it would stop the inbox until email is on.
		left, later, wakes, unheard = kept, errors.Join(later, untold), emailWakesIn(kept), room < len(kept)
	}
	again := true
	for _, wake := range wakes {
		again = !e.waitsTold.tell(handle, wake, emailWaitsLine) && again
	}
	if !again {
		log.InfoContext(ctx, "email_wake_waits", "agent", handle, "error", later.Error(),
			"detail", "the turn of an email can't start now; it starts once this is over")
	}
	return left, besideAnswer{Key: sandbox.EmailKey, Rule: ruleEmail, Again: again, Unheard: unheard}
}

// emailOf is what ev is about, where it is the wake of an email.
func emailOf(ev *events.Event) (emailwake.About, bool) {
	n, _ := events.DataAs[*types.ExternalNotification](ev)
	return emailwake.AboutOf(n)
}

// emailWakesIn are the ids of the wakes of emails among evs.
func emailWakesIn(evs []*events.Event) []string {
	return wakeIDsOf(slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
		_, ok := emailOf(ev)
		return !ok
	}))
}

// askOfEmails drops the wake of each email of evs to which stands says no. One that it can't
// tell of stays, and the error is why. All of them together are asked for [emailAskedFor].
func askOfEmails(ctx context.Context, handle string, evs []*events.Event,
	stands func(ctx context.Context, about emailwake.About) (bool, error)) (left []*events.Event, unread error) {

	asking, done := context.WithTimeout(ctx, emailAskedFor)
	defer done()
	left = slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
		about, ok := emailOf(ev)
		if !ok {
			return false
		}
		yes, err := stands(asking, about)
		if err != nil {
			unread = err
			return false
		}
		if !yes {
			log.InfoContext(ctx, "email_wake_over", "agent", handle, "email", about.Email.String(), "detail", emailIsOver)
		}
		return !yes
	})
	return left, unread
}

// emailStands asks the book whether a turn is still to start for a wake.
func (e *Engine) emailStands(ctx context.Context, about emailwake.About) (bool, error) {
	book, err := e.allEmails()
	if err != nil {
		return false, err
	}
	switch found, _, err := book.List(ctx, email.Filter{ID: about.Email}); {
	case err != nil:
		return false, err
	case len(found) > 0:
		return about.Stands(found[0]), nil
	}
	// THE ROWS THAT WERE ASKED CAN BE A MOMENT BEHIND whoever took the email, and a wake that
	// is thrown away comes again an hour later at best. What an email says the book never
	// calls gone before it has read its whole log.
	if _, err := book.Body(ctx, about.Email); !errors.Is(err, email.ErrLost) {
		return true, err
	}
	return false, nil
}

// stillAColleague is asked as the wake for m is made: whether the colleague whom its turn works for may
// still act for the company, and whose account that is. Of an email that answers nobody that is whoever
// asked for it, by the seat and the account they had then, and that its receiver has left stops no news of
// it. Of any other one it is whoever is on its other side, by the address and the seat they had as it came.
// Nobody but a colleague is trusted with anything that could end.
func (e *Engine) stillAColleague(ctx context.Context, m email.Message) (account string, still bool, err error) {
	switch {
	case m.Kind == email.KindFirst || m.Kind == email.KindColleague:
		return e.stillActs(ctx, m.Agent, m.For, m.ForAccount)
	case m.Party.Who != email.WhoPerson:
		return "", true, nil
	}
	account, seat, err := e.emailPeople().At(ctx, m.Party.Address)
	if err != nil {
		return "", false, leftUnread(err)
	}
	return account, seat == m.Party.Seat, nil
}

// stillTheCompanys is asked before the turn of a wake starts, and an outsider's always may: whether
// the colleague whom it works for may still act and is the one who had their seat as the wake was made,
// and whether the company still lists the system or the site.
func (e *Engine) stillTheCompanys(ctx context.Context, handle string, about emailwake.About) (bool, error) {
	by := about.For // of an email that answers nobody
	switch {
	case by != nil:
	case about.Who.Program():
		listed, err := e.listedNow(ctx, targetOf(about.Who, handle, about.Seat))
		return listed != nil, err
	case about.Who != email.WhoPerson:
		return true, nil
	default:
		by = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: about.Seat}
	}
	_, still, err := e.stillActs(ctx, handle, by, about.Account)
	return still, err
}

// stillActs is whether by, whom agent's work is for and who had the account then, may still act for the
// company, and which account they have now. WHO IS IN THEIR SEAT CAN BE SOMEBODY ELSE BY NOW, which the
// account tells. One who had none is known by the seat alone, and may have got one since. ONLY SOMEBODY IN
// A SEAT CAN HAVE LEFT IT: the agent is there itself, where it wrote of its own accord, and a stranger, for
// whom an email counts that says nobody, may do nothing anyway.
func (e *Engine) stillActs(ctx context.Context, agent string, by *types.WorkingFor, then string) (
	account string, still bool, err error) {

	as := types.ActingAs(agent, "", "", nil, by)
	if as.Kind != types.ActsAsSeat {
		return "", true, nil
	}
	account, acts, err := e.emailPeople().In(ctx, as.Seat)
	if err != nil {
		return "", false, leftUnread(err)
	}
	return account, acts && (then == "" || account == then), nil
}

// leftUnread is that nobody can tell now whether a colleague has left.
func leftUnread(err error) error {
	return fmt.Errorf("whether a colleague is still one can't be read: %w", err)
}

// letGo drops the wake of each email of evs, once the book is to send it again. It does so by itself
// where somebody waits for an answer, and has to hear of every other one, which it sends once. One
// that it can't be told of stays, and the error is why. All of them have [emailAskedFor].
func (e *Engine) letGo(ctx context.Context, evs []*events.Event) (left []*events.Event, untold error) {
	telling, done := context.WithTimeout(ctx, emailAskedFor)
	defer done()
	left = slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
		about, ok := emailOf(ev)
		if !ok || about.State == email.StateAccepted && !about.Who.Program() {
			return ok
		}
		err := e.sendAgain(telling, about)
		untold = cmp.Or(err, untold)
		return err == nil
	})
	return left, untold
}

// sendAgain has the book send the wake that about is of once more. One whose email is over by now
// nobody needs.
func (e *Engine) sendAgain(ctx context.Context, about emailwake.About) error {
	book, err := e.allEmails()
	if err != nil {
		return err
	}
	err = book.End(ctx, about.Email, "", email.Outcome{State: about.State, Again: true})
	if errors.Is(err, email.ErrLost) {
		return nil
	}
	return err
}

// emailWaiter is the worker that hands back what waits aside for email: as soon as email is on
// again, and each minute after, for whoever could not be told.
func (e *Engine) emailWaiter() emailWorker {
	return emailWorker{name: "waiting", need: emailNeedsOn, run: func(ctx, _ context.Context) error {
		rt := e.sandbox.Load()
		if rt == nil {
			return nil // This node runs no turn, so none waits here.
		}
		var failed []error
		for _, handle := range e.waitsTold.seats(emailWaitsLine) {
			if _, err := rt.coordinator.HandBack(ctx, handle, sandbox.EmailKey); err != nil {
				failed = append(failed, fmt.Errorf("the emails that wait on the inbox of %s can't be handed back: %w", handle, err))
			}
		}
		return errors.Join(failed...)
	}}
}
