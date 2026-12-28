package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/email"
	emailbook "github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE LOOP OF A MAIL SERVER takes each email of the company's book one step further: every
// server whose door is open runs it. internal/email/book says which steps there are, when one
// is due and who may take it, so several servers walk one book at once, and a server that ends
// in the middle of a step leaves an email that is due again.
//
// A LANE FOR EACH KIND OF STEP, so that none waits for another's: an agent is woken while a
// slow server takes its time over a delivery.

// emailLane is one kind of step.
type emailLane struct {
	name string
	// states are those of the emails that it is for.
	states []email.State
	// most is how many steps this server takes at once.
	most func() int
	// ripe is what can take nothing at this moment, inHand being the emails that a step of
	// this lane is under way on. It is left out of what is read, or an email at the head of
	// the lane that can't go would hide what is behind it. Nil where there is no such thing.
	// Its error is why nothing can be taken at all, for people to read, and no step is begun.
	// What it leaves out beside that error does not count as waiting for this server.
	//
	// ASKED BEFORE EACH STEP, so what may not go side by side is said here and nowhere else.
	ripe func(ctx context.Context, inHand []emailBegun) (email.Ripe, error)
	// knows is what [emailBegun.known] is to be for m, which was due when r was asked. Nil in a
	// lane that doesn't ask for it.
	knows func(ctx context.Context, r email.Ripe, m email.Message) (bool, error)
	// step takes m one step further. ctx ends as soon as this server is to take nothing more,
	// and work [emailStopTime] after it, for what must not be broken off.
	//
	// An error is "later": the email stays due, and this server comes back to it a minute
	// later. It says nothing out of the email, since it is logged. An email that is gone, or
	// another server's by now, is no error.
	step func(ctx, work context.Context, m email.Message) error
}

// allEmails is what this node asks of the book of all emails, to take one in and to take one of
// them a step further.
type allEmails interface {
	door.Book
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
	Claim(ctx context.Context, id uuid.UUID, by string) (email.Message, error)
	Ahead(ctx context.Context, id uuid.UUID, by string) error
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error)
}

// allEmails is the company's book ([Engine.EmailBook]).
func (e *Engine) allEmails() (allEmails, error) {
	if e.email.book != nil {
		return e.email.book, nil
	}
	book, err := e.EmailBook()
	if err != nil {
		return nil, err
	}
	return book, nil
}

// emailLanes are the lanes of a mail server, a line for each.
func (e *Engine) emailLanes(book allEmails) []emailLane {
	road := e.emailRoad()
	take := func(ctx, work context.Context, m email.Message) error { return e.takeEmail(ctx, work, book, road, m) }
	return []emailLane{
		// ONE AFTER ANOTHER, since a step of these only writes.
		{name: "agents", states: append([]email.State{email.StateAccepted, email.StateHanded}, emailwake.Told...),
			most: func() int { return 1 }, ripe: e.emailAgentsAway,
			step: func(_, work context.Context, m email.Message) error { return e.tellOfEmail(work, book, m) }},
		{name: "checks", states: []email.State{email.StateChecking}, most: e.emailChecksAtOnce, ripe: e.emailChecksShut, step: take},
		{name: "deliveries", states: []email.State{email.StateWaiting},
			most: func() int { return mailserver.Deliveries }, ripe: e.emailDeliverable,
			knows: func(ctx context.Context, r email.Ripe, m email.Message) (bool, error) {
				return emailTakenBefore(ctx, book, r, m)
			},
			step: take},
	}
}

// emailLoopWorker is the worker that walks lanes.
func (e *Engine) emailLoopWorker(lanes func(book allEmails) []emailLane) emailWorker {
	w := &emailWalk{engine: e, lanes: lanes}
	return emailWorker{name: "loop", need: emailNeedsOpen, run: w.run, stop: w.stop}
}

// emailWalk is the loop at work. Its lanes begin with the first run and end with the stop.
type emailWalk struct {
	engine *Engine
	lanes  func(book allEmails) []emailLane

	walked []*emailLaneAtWork
	all    sync.WaitGroup
}

// run starts the lanes, and at each later call has them look again. What failed in one since
// the last call is its error.
func (w *emailWalk) run(ctx, work context.Context) error {
	if w.walked == nil {
		book, err := w.engine.allEmails()
		if err != nil {
			return err
		}
		for _, lane := range w.lanes(book) {
			l := &emailLaneAtWork{emailLane: lane, engine: w.engine, book: book,
				look: make(chan struct{}, 1), begun: map[uuid.UUID]emailBegun{}}
			w.walked = append(w.walked, l)
			w.all.Go(func() { l.walk(ctx, work) })
		}
		return nil
	}
	var failed []error
	var waits []emailWaits
	for _, l := range w.walked {
		err := l.failed()
		waits = append(waits, l.measure(ctx, err))
		l.lookAgain()
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", l.name, err))
		}
	}
	w.engine.noteEmailWaits(waits)
	return errors.Join(failed...)
}

// stop comes back once every step that was begun is over.
func (w *emailWalk) stop(context.Context) {
	w.all.Wait()
	w.walked = nil
	w.engine.noteEmailWaits(nil)
}

// emailLaneAtWork is a lane while it is walked.
type emailLaneAtWork struct {
	emailLane
	engine *Engine
	book   allEmails
	// look asks for a look now: one place, so a burst of them is one look.
	look chan struct{}

	mu sync.Mutex
	// begun is each email that a step was begun on here within a minute.
	begun  map[uuid.UUID]emailBegun
	broken error // what failed last, nil once it was told

	// waits is each email that was due at the last measuring, and since when it has been at
	// every one ([emailLaneAtWork.measure]). It belongs to [emailWalk.run].
	waits map[uuid.UUID]time.Time
}

// emailBegun is a step that was begun, with the email as it stood.
type emailBegun struct {
	email.Message
	known  bool      // whether its domain had taken an email of ours before ([emailLane.knows])
	over   time.Time // when it ended, zero while it is under way
	failed bool
}

// walk looks at what is due until ctx ends, and comes back once the steps it began are over.
func (l *emailLaneAtWork) walk(ctx, work context.Context) {
	var steps sync.WaitGroup
	defer steps.Wait()
	for {
		moved := l.engine.emailMoves.Next() // BEFORE the rows are read, or a commit in between is missed.
		for more := true; more; {
			more = false
			l.note(ctx, l.engine.emailStep(ctx, l.name, func(ctx context.Context) (err error) {
				more, err = l.begin(ctx, work, &steps)
				return err
			}))
		}
		select {
		case <-ctx.Done():
			return
		case <-moved:
		case <-l.look:
		}
	}
}

// begin begins a step on the first email that is due, where there is room for one, and says
// whether it did.
//
// NOTHING IS BEGUN TWICE AS IT STANDS within a minute: a step that failed would fail again at
// once, and an email that another server was faster with can stand here as it did for a moment.
// The book passes those over, so they hide nothing behind them.
func (l *emailLaneAtWork) begin(ctx, work context.Context, steps *sync.WaitGroup) (bool, error) {
	inHand, begun := l.atWork()
	if err := ctx.Err(); err != nil || len(inHand) >= l.most() {
		return false, err
	}
	r, err := l.ripeNow(ctx, inHand)
	if err != nil {
		return false, err
	}
	r.States, r.Begun, r.Most = l.states, begun, 1
	due, err := l.book.Due(ctx, r)
	switch {
	case err != nil:
		return false, fmt.Errorf("which emails are due can't be read: %w", err)
	case len(due) == 0:
		return false, nil
	}
	m := due[0]
	b := emailBegun{Message: m}
	if l.knows != nil {
		if b.known, err = l.knows(ctx, r, m); err != nil {
			return false, err
		}
	}
	l.keep(b)
	steps.Go(func() {
		defer l.lookAgain()
		began := time.Now()
		err := l.engine.emailStep(work, l.name, func(work context.Context) error { return l.step(ctx, work, m) })
		l.engine.metrics.Observe(metrics.EmailStepDuration, time.Since(began), metrics.Attrs{"step": l.name})
		if errors.Is(err, email.ErrLost) {
			err = nil // Another server was faster, or somebody erased it.
		}
		l.keep(emailBegun{Message: m, over: l.engine.now(), failed: err != nil})
		l.note(work, err)
	})
	return true, nil
}

// ripeNow is what can take nothing now, inHand being under way.
func (l *emailLaneAtWork) ripeNow(ctx context.Context, inHand []emailBegun) (email.Ripe, error) {
	if l.ripe == nil {
		return email.Ripe{}, nil
	}
	return l.ripe(ctx, inHand)
}

// atWork is the emails that a step is under way on, and each one that the book is to pass
// over. A minute after a step that is forgotten.
func (l *emailLaneAtWork) atWork() (inHand []emailBegun, begun []email.Begun) {
	now := l.engine.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, b := range l.begun {
		underWay := b.over.IsZero()
		switch {
		case underWay:
			inHand = append(inHand, b)
		case now.Sub(b.over) >= emailEvery:
			delete(l.begun, id)
			continue
		}
		begun = append(begun, email.Begun{ID: id, State: b.State, Due: b.Due, UnderWay: underWay, Failed: b.failed})
	}
	return inHand, begun
}

// keep notes how the step on b stands.
func (l *emailLaneAtWork) keep(b emailBegun) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.begun[b.ID] = b
}

// lookAgain asks for a look, and never waits.
func (l *emailLaneAtWork) lookAgain() {
	select {
	case l.look <- struct{}{}:
	default:
	}
}

// note keeps what failed. What ended because it was told to has not failed.
func (l *emailLaneAtWork) note(ctx context.Context, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.broken = err
}

// failed is what failed since it was asked last, nil for nothing.
func (l *emailLaneAtWork) failed() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.broken
	l.broken = nil
	return err
}

// emailAgentsAway are the agents that nobody is to wake now: those that are paused. Their
// emails wait where they are, and one that has waited too long gets its sentence all the same.
// Where nobody has read yet who is paused, that is all of them.
func (e *Engine) emailAgentsAway(context.Context, []emailBegun) (email.Ripe, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return email.Ripe{}, errors.New("engine: this server runs no company yet")
	}
	var away []string
	agents := advisor.AgentHandles(c.Config)
	for _, agent := range agents {
		switch paused, known := e.pauseOfHandle(agent); {
		case !known:
			return email.Ripe{Agents: agents}, errPausesUnread
		case paused:
			away = append(away, agent)
		}
	}
	return email.Ripe{Agents: away}, nil
}

// emailTextAwaited is how long an agent is not told what became of its own email while what the
// email says can't be read. A store that is away is back within the hour as a rule, and what is
// lost or damaged stays so. Nobody has measured it.
const emailTextAwaited = time.Hour

// tellOfEmail wakes an agent with an email: one that came for it, or one of its own that it
// is told of. It is the same wake each time ([emailwake.WakeID]), so two servers that send it
// at once start one turn, and one that was lost is sent again when the book says so, and
// dropped where a turn has worked it.
func (e *Engine) tellOfEmail(ctx context.Context, book allEmails, m email.Message) error {
	if m.Late {
		// WHOEVER WROTE HAS WAITED A DAY, so nobody is woken any more. They get the fixed
		// sentence, which the book writes as it closes this one.
		return book.End(ctx, m.ID, "", email.Outcome{State: email.StateClosed})
	}
	told := email.Outcome{State: m.State}
	if !m.Out {
		told.State = email.StateHanded
	}
	account, still, err := e.stillAColleague(ctx, m)
	switch {
	case err != nil:
		return err
	case !still:
		log.InfoContext(ctx, "email_wake_over", "agent", m.Agent, "email", m.ID.String(), "detail", emailIsOver)
		return book.End(ctx, m.ID, "", told)
	}
	task := ""
	if !m.Out && m.Party.Who.Program() {
		listed, unread := e.listedNow(ctx, targetOf(m))
		if unread != nil {
			return unread
		}
		if listed == nil {
			// TAKEN OUT OF THE SETTINGS SINCE IT CAME, so there is no work for it any more.
			return book.End(ctx, m.ID, "", email.Outcome{State: email.StateClosed, Reason: emailbook.ReasonUnlisted})
		}
		task = listed.task
	}
	body, err := book.Body(ctx, m.ID)
	if err != nil {
		if !m.Out || errors.Is(err, email.ErrLost) || e.now().Sub(m.Due) < emailTextAwaited {
			return fmt.Errorf("what an email of %s says can't be read: %w", m.Agent, err)
		}
		// WHAT BECAME OF AN EMAIL OF ITS OWN NEEDS NO TEXT, and nobody else will tell it.
		log.WarnContext(ctx, "email_told_without_text", "agent", m.Agent, "email", m.ID.String(), "error", err.Error(),
			"detail", "what the agent wrote can't be read, so it is told what became of its email without it")
	}
	r := emailwake.Of(m, body.Text, e.emailOriginal(m))
	r.Account, r.Task = account, task
	if r.Begun, err = e.emailBegun(ctx, book, m, body); err != nil {
		return fmt.Errorf("what the conversation of an email of %s began with can't be looked up: %w", m.Agent, err)
	}
	w, err := emailwake.Encode(r)
	if err != nil {
		return err
	}
	ev := events.New(w, events.NewTrace())
	ev.Source = emailwake.Source
	// RIGHT BEFORE IT LEAVES, since email can have gone off while the text was read.
	if err := e.emailOn(); err != nil {
		return err
	}
	if err := e.backends.Queue.Publish(ctx, topics.NotificationsInbound, ev); err != nil {
		return fmt.Errorf("an email could not be handed to %s: %w", m.Agent, err)
	}
	return book.End(ctx, m.ID, "", told)
}

// emailBegun is what the conversation of m, which says body, began with, where its agent began it
// and has not answered in it yet. Nothing the agent wrote or went by then is in a session that this
// wake goes to.
func (e *Engine) emailBegun(ctx context.Context, book allEmails, m email.Message, body email.Body) (emailwake.Begun, error) {
	switch {
	case m.Kind == email.KindFirst || m.Kind == email.KindColleague:
		return emailwake.BegunWith(m, body, true), nil
	case m.Out || m.ID == m.Thread:
		return emailwake.Begun{}, nil
	}
	thread, _, err := book.List(ctx, email.Filter{Thread: m.Thread, Agent: m.Agent})
	if err != nil {
		return emailwake.Begun{}, err
	}
	first := slices.IndexFunc(thread, func(o email.Message) bool { return o.Out && o.ID == m.Thread })
	if first < 0 || slices.ContainsFunc(thread, func(o email.Message) bool {
		return !o.Out && (o.State == email.StateAnswered || o.State == email.StateClosed)
	}) {
		return emailwake.Begun{}, nil
	}
	if body, err = book.Body(ctx, thread[first].ID); err != nil {
		// THE STORE IS THERE, since what m says was read a moment ago. So this one is lost or
		// damaged, and whoever wrote m waits for an answer.
		log.WarnContext(ctx, "email_told_without_its_beginning", "agent", m.Agent, "email", m.ID.String(), "error", err.Error(),
			"detail", "what the agent wrote first can't be read, so it hears of the answer without it")
		return emailwake.Begun{}, nil
	}
	if body.Text == "" { // somebody has deleted it a moment ago
		return emailwake.Begun{}, nil
	}
	return emailwake.BegunWith(thread[first], body, false), nil
}

// targetOf is the listed system or site that sent m.
func targetOf(m email.Message) email.Target {
	if m.Party.Who == email.WhoSystem {
		return email.Target{Agent: m.Agent, System: m.Party.Seat}
	}
	return email.Target{Agent: m.Agent, Site: m.Party.Seat}
}

// emailOriginal is where people open m as it came, and nothing on a node that knows no
// address of the dashboard's.
func (e *Engine) emailOriginal(m email.Message) string {
	base := e.publicBase(e.Company())
	if base == "" {
		return ""
	}
	return base + emailwake.OriginalPath(m.ID)
}
