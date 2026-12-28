package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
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
	// ripe is what can take nothing at this moment, which is then not read: whatever stood
	// at the head of the lane and could not go would hide what is behind it. Nil for a lane
	// that knows of nothing.
	ripe func(ctx context.Context) (email.Ripe, error)
	// step takes m one step further. An error is "later": the email stays due, and this
	// server comes back to it a minute later. It says nothing out of the email, since it is
	// logged. An email that is gone, or another server's by now, is no error.
	step func(ctx context.Context, m email.Message) error
}

// allEmails is what this node asks of the book of all emails to wake an agent.
type allEmails interface {
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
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
	return []emailLane{
		// ONE AFTER ANOTHER, since a step of these only writes.
		{name: "agents", states: append([]email.State{email.StateAccepted, email.StateHanded}, emailwake.Told...),
			most: func() int { return 1 }, ripe: e.emailAgentsAway,
			step: func(ctx context.Context, m email.Message) error { return e.tellOfEmail(ctx, book, m) }},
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
				look: make(chan struct{}, 1), stood: map[uuid.UUID]emailStood{}}
			w.walked = append(w.walked, l)
			w.all.Go(func() { l.walk(ctx, work) })
		}
		return nil
	}
	var failed []error
	for _, l := range w.walked {
		l.lookAgain()
		failed = append(failed, l.failed())
	}
	return errors.Join(failed...)
}

// stop comes back once every step that was begun is over.
func (w *emailWalk) stop(context.Context) {
	w.all.Wait()
	w.walked = nil
}

// emailLaneAtWork is a lane while it is walked.
type emailLaneAtWork struct {
	emailLane
	engine *Engine
	book   allEmails
	// look asks for a look now: one place, so a burst of them is one look.
	look chan struct{}

	mu     sync.Mutex
	inHand int
	// stood is how each email stood when a step on it was begun here.
	stood  map[uuid.UUID]emailStood
	broken error // what failed last, nil once it was told
}

// emailStood is how an email stood when a step on it was begun, and when that was.
type emailStood struct {
	state           email.State
	due             time.Time
	tries, rewrites int
	late            bool
	at              time.Time
	over            bool // the step is
}

// isStill is whether m stands as it did.
func (s emailStood) isStill(m email.Message) bool {
	return s.state == m.State && s.due.Equal(m.Due) && s.tries == m.Tries && s.rewrites == m.Rewrites && s.late == m.Late
}

// walk looks at what is due until ctx ends, and comes back once the steps it began are over.
func (l *emailLaneAtWork) walk(ctx, work context.Context) {
	var steps sync.WaitGroup
	defer steps.Wait()
	for {
		moved := l.engine.emailMoves.Next() // BEFORE the rows are read, or a commit in between is missed.
		l.note(ctx, l.engine.emailStep(ctx, l.name, func(ctx context.Context) error { return l.begin(ctx, work, &steps) }))
		select {
		case <-ctx.Done():
			return
		case <-moved:
		case <-l.look:
		}
	}
}

// begin begins a step on each email that is due, as many as there is room for.
//
// NOTHING IS BEGUN TWICE AS IT STANDS within a minute: a step that failed would fail again at
// once, and what a step wrote reaches this node's rows a moment after it.
func (l *emailLaneAtWork) begin(ctx, work context.Context, steps *sync.WaitGroup) error {
	free, begun := l.room()
	if free <= 0 {
		return nil
	}
	var r email.Ripe
	if l.ripe != nil {
		var err error
		if r, err = l.ripe(ctx); err != nil {
			return err
		}
	}
	// SO MANY MORE as there are that may come back with nothing to do, or they would hide
	// what is due behind them.
	r.States, r.Most = l.states, free+begun
	due, err := l.book.Due(ctx, r)
	if err != nil {
		return fmt.Errorf("which emails are due can't be read: %w", err)
	}
	l.forget(due)
	for _, m := range due {
		if free == 0 || ctx.Err() != nil {
			break
		}
		if !l.take(m) {
			continue
		}
		free--
		steps.Go(func() {
			defer l.lookAgain()
			defer l.end(m.ID)
			err := l.engine.emailStep(work, l.name, func(ctx context.Context) error { return l.step(ctx, m) })
			if errors.Is(err, email.ErrLost) {
				err = nil // Another server was faster, or somebody erased it.
			}
			l.note(work, err)
		})
	}
	return nil
}

// room is how many steps more may be begun, and how many emails may come back as they stood
// when one was begun on them. A minute later that is forgotten.
func (l *emailLaneAtWork) room() (free, begun int) {
	most, now := l.most(), l.engine.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.stood, func(_ uuid.UUID, s emailStood) bool { return s.over && now.Sub(s.at) >= emailEvery })
	return most - l.inHand, len(l.stood)
}

// forget drops every email whose step is over and that is due no longer: it went on, and the
// next look need not read past it.
func (l *emailLaneAtWork) forget(due []email.Message) {
	still := make(map[uuid.UUID]bool, len(due))
	for _, m := range due {
		still[m.ID] = true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.stood, func(id uuid.UUID, s emailStood) bool { return s.over && !still[id] })
}

// take notes that a step on m begins, and is false where one is under way or was begun on it
// just as it stands.
func (l *emailLaneAtWork) take(m email.Message) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s, begun := l.stood[m.ID]; begun && (!s.over || s.isStill(m)) {
		return false
	}
	l.stood[m.ID] = emailStood{state: m.State, due: m.Due, tries: m.Tries, rewrites: m.Rewrites, late: m.Late, at: l.engine.now()}
	l.inHand++
	return true
}

// end notes that the step on an email is over.
func (l *emailLaneAtWork) end(id uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.stood[id]
	s.over, s.at = true, l.engine.now()
	l.stood[id] = s
	l.inHand--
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
	l.broken = fmt.Errorf("%s: %w", l.name, err)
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
func (e *Engine) emailAgentsAway(context.Context) (email.Ripe, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return email.Ripe{}, errors.New("engine: this server runs no company yet")
	}
	var away []string
	for _, agent := range advisor.AgentHandles(c.Config) {
		switch paused, known := e.pauseOfHandle(agent); {
		case !known:
			return email.Ripe{}, errPausesUnread
		case paused:
			away = append(away, agent)
		}
	}
	return email.Ripe{Agents: away}, nil
}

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
	body, err := book.Body(ctx, m.ID)
	if err != nil {
		return fmt.Errorf("what an email of %s says can't be read: %w", m.Agent, err)
	}
	w, err := emailwake.Encode(emailwake.Of(m, body.Text, e.emailOriginal(m)))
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
	state := m.State
	if !m.Out {
		state = email.StateHanded
	}
	return book.End(ctx, m.ID, "", email.Outcome{State: state})
}

// emailOriginal is where people open m as it came, and nothing on a node that knows no
// address of the dashboard's.
func (e *Engine) emailOriginal(m email.Message) string {
	base := e.publicBase(e.Company())
	if base == "" || m.Out {
		return ""
	}
	return base + emailwake.OriginalPath(m.ID)
}

// emailAskedFor is how long a delivery waits for the book's word on its emails. A node without
// the rows asks one that has them, and a second one where the first is silent, so it is as
// long as two such attempts.
const emailAskedFor = 2 * estate.ReadAttempt

// standingEmails drops each wake of an email whose turn is not to start any more
// ([emailwake.About.Stands]): whoever wrote it has got the fixed sentence, so an answer would
// go nowhere, or somebody erased it. WHERE THE BOOK CAN'T BE ASKED THE TURN RUNS, since what
// it writes is held to the book once more.
func (e *Engine) standingEmails(ctx context.Context, handle string, evs []*events.Event) []*events.Event {
	asking, done := context.WithTimeout(ctx, emailAskedFor)
	defer done()
	return slices.DeleteFunc(slices.Clone(evs), func(ev *events.Event) bool {
		n, _ := events.DataAs[*types.ExternalNotification](ev)
		about, ok := emailwake.AboutOf(n)
		if !ok {
			return false
		}
		stands, err := e.emailStands(asking, about)
		switch {
		case err != nil:
			log.WarnContext(ctx, "email_wake_unasked", "agent", handle, "email", about.Email.String(), "error", err.Error(),
				"detail", "whether this email still waits for a turn can't be read, so its turn runs")
			return false
		case stands:
			return false
		}
		log.InfoContext(ctx, "email_wake_over", "agent", handle, "email", about.Email.String(),
			"detail", "the email got the fixed sentence, was erased or needs nothing more, so no turn runs for it")
		return true
	})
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
