package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/email"
	emailbook "github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE LOOP OF A MAIL SERVER takes each email of the company's book one step further: every
// server runs it where the work on emails is safe, and behind a shut door too ([emailNeedsSafe]).
// internal/email/book says which steps there are, when one is due and who may take it, so several
// servers walk one book at once, and a server that ends in the middle of a step leaves an email
// that is due again.
//
// A LANE FOR EACH KIND OF STEP, so that none waits for another's: an agent is woken while a
// slow server takes its time over a delivery.

// emailDeliveries is the lane of the emails that are to be sent. It alone waits for the tests that hold back
// sending ([Engine.emailToSay]).
const emailDeliveries = "deliveries"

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
	// The agents and domains that it leaves out, with an error or without, do not count as
	// waiting for this server.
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
	// later, but for [emailShut]. It says nothing out of the email, since it is logged. An
	// email that is gone, or another server's by now, is no error, and a step that ctx broke
	// off is one.
	step func(ctx, work context.Context, m email.Message) error
	// rests is whether m, which isn't due, has its next step in this lane put off by a claim or by a step that came
	// to nothing. NIL WHERE NO STEP IS CLAIMED: one that comes to nothing leaves its email due there, so whatever
	// put it off has taken it.
	rests func(m email.Message) bool
}

// emailShut is the error of a step that did nothing, since [emailLane.ripe] would let none begin by then. THE
// EMAIL IS AS DUE AS IT WAS, and goes on with the others as soon as that is over.
type emailShut struct{ error }

// allEmails is what this node asks of the book of all emails: to take one in, to take one of them a
// step further, and to say how email stands.
type allEmails interface {
	door.Book
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
	Claim(ctx context.Context, seen email.Message, by string) (email.Message, error)
	Ahead(ctx context.Context, id uuid.UUID, by string) error
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error)
	Used(ctx context.Context) ([]email.Used, error)
	WayIn(ctx context.Context) (last time.Time, err error)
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
	road, since := e.emailRoad(), e.now()
	return []emailLane{
		// ONE AFTER ANOTHER, since a step of these only writes.
		{name: "agents", states: append([]email.State{email.StateAccepted, email.StateHanded}, emailwake.Told...),
			most: func() int { return 1 }, ripe: e.emailAgentsAway,
			step: func(_, work context.Context, m email.Message) error { return e.tellOfEmail(work, book, m) }},
		{name: "checks", states: []email.State{email.StateChecking}, most: e.emailChecksAtOnce, ripe: e.emailChecksShut,
			step:  func(ctx, work context.Context, m email.Message) error { return e.checkEmail(ctx, work, book, since, m) },
			rests: func(email.Message) bool { return true }}, // no word of any check yet
		{name: emailDeliveries, states: []email.State{email.StateWaiting},
			most: func() int { return mailserver.Deliveries }, ripe: e.emailDeliverable,
			knows: func(ctx context.Context, r email.Ripe, m email.Message) (bool, error) {
				return emailTakenBefore(ctx, book, r, m)
			},
			step: func(ctx, work context.Context, m email.Message) error {
				return e.deliverEmail(ctx, work, book, road, since, m)
			},
			// WHOEVER PUT IT OFF BEHIND A TRY SAID WHY, a receiver or a budget without room. One that broke off says nothing.
			rests: func(m email.Message) bool { return m.Reason == "" }},
	}
}

// emailLoopWorker is the worker that walks lanes.
func (e *Engine) emailLoopWorker(lanes func(book allEmails) []emailLane) emailWorker {
	w := &emailWalk{engine: e, lanes: lanes}
	return emailWorker{name: "loop", need: emailNeedsSafe, run: w.run, stop: w.stop}
}

// emailWalk is the loop at work. Its lanes begin with the first run and end with the stop.
type emailWalk struct {
	engine *Engine
	lanes  func(book allEmails) []emailLane

	walked []*emailLaneAtWork
	all    sync.WaitGroup
}

// run starts the lanes, and at each later call has them look again. What fails in one is its
// error, until that goes well.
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
		is, err := l.measure(ctx)
		waits = append(waits, is)
		l.lookAgain()
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", l.name, err))
		}
	}
	w.engine.noteEmailWaits(w.engine.emailToSay(ctx, waits))
	return errors.Join(failed...)
}

// stop comes back once every step that was begun is over. WHERE EMAIL IS STILL ON a test stopped it, and what
// waits is the idle worker's to say from here on, since when included ([emailBacklog]). A server that goes down
// has none any more, and holds nothing up.
func (w *emailWalk) stop(context.Context) {
	w.all.Wait()
	w.walked = nil
	if w.engine.emailOn() != nil || w.engine.ShuttingDown() {
		w.engine.noteEmailWaits(nil)
	}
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
	begun map[uuid.UUID]emailBegun
	// blind is why the last look began no step that was due, nil where it could.
	blind error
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
			l.looked(ctx, l.engine.emailStep(ctx, l.name, func(ctx context.Context) (err error) {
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
	l.mu.Lock()
	l.begun[m.ID] = b
	l.mu.Unlock()
	// WHERE THE STEP COMES TO NOTHING the email has waited since before it, however long it took.
	since := l.engine.now()
	l.waiting(func(all map[uuid.UUID]*emailWait) {
		if was := all[m.ID]; was != nil {
			since = was.since
		}
	})
	steps.Go(func() {
		defer l.lookAgain()
		began := time.Now()
		err := l.engine.emailStep(work, l.name, func(work context.Context) error { return l.step(ctx, work, m) })
		l.engine.metrics.Observe(metrics.EmailStepDuration, time.Since(began), metrics.Attrs{"step": l.name})
		l.keep(ctx, m, since, err)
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

// keep notes how the step on m ended, which has waited for it since then. Where ctx is over it was told to end.
func (l *emailLaneAtWork) keep(ctx context.Context, m email.Message, since time.Time, err error) {
	lost := errors.Is(err, email.ErrLost)    // Another server was faster, or somebody erased it.
	_, shut := errors.AsType[emailShut](err) // It has begun nothing, and its email waits as it did.
	l.mu.Lock()
	if shut {
		delete(l.begun, m.ID)
	} else {
		l.begun[m.ID] = emailBegun{Message: m, over: l.engine.now(), failed: err != nil && !lost}
	}
	l.mu.Unlock()
	if lost || shut {
		return
	}
	l.waiting(func(all map[uuid.UUID]*emailWait) {
		if err == nil {
			delete(all, m.ID)
			return
		}
		is := &emailWait{since: since, undone: true}
		if was := all[m.ID]; was != nil {
			is.failed = was.failed
		}
		if ctx.Err() == nil { // What ended because it was told to has not failed, and what did before still has.
			is.failed = err
		}
		all[m.ID] = is
	})
}

// lookAgain asks for a look, and never waits.
func (l *emailLaneAtWork) lookAgain() {
	select {
	case l.look <- struct{}{}:
	default:
	}
}

// looked notes what kept a look from beginning a step, nil for nothing.
func (l *emailLaneAtWork) looked(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.blind = err
}

// emailAgentsAway are the agents that nobody is to wake now: those that are paused. Their
// emails wait where they are, and one that has waited too long gets its sentence all the same.
// Where nobody has read yet who is paused, that is all of them. A listed system's email goes by
// the agent that the settings name for it now.
func (e *Engine) emailAgentsAway(context.Context, []emailBegun) (email.Ripe, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return email.Ripe{}, errors.New("engine: this server runs no company yet")
	}
	r := email.Ripe{Systems: map[string]string{}}
	for _, s := range c.Config.Email.Systems {
		r.Systems[s.Name] = s.Agent
	}
	agents := advisor.AgentHandles(c.Config)
	for _, agent := range agents {
		switch paused, known := e.pauseOfHandle(agent); {
		case !known:
			r.Agents = agents
			return r, errPausesUnread
		case paused:
			r.Agents = append(r.Agents, agent)
		}
	}
	return r, nil
}

// emailTextAwaited is how long this server waits for an email that it can't read, before its agent is
// told of it without the text, before whoever has waited for a day gets the fixed sentence instead, and
// before a later one of its conversation is checked without it. A store that is away is back within the
// hour as a rule, and what is lost or damaged stays so. Nobody has measured it.
const emailTextAwaited = time.Hour

// emailUnread is what this server failed to read. It outlives the loop, or each stop of that would begin
// the time anew.
type emailUnread struct {
	mu sync.Mutex
	// failed is when it first failed to read an email for a step on it, and when it did last. NOT SINCE THE
	// EMAIL IS DUE: that of an agent that was paused is due for days at the first try.
	failed map[uuid.UUID]emailFailing
	// lost is since when the file of an email that came in is gone or damaged, for the check of a later one.
	lost map[uuid.UUID]time.Time
}

type emailFailing struct{ first, last time.Time }

// awaited is whether an email that can't be read now may still be read soon. Where the last failure is
// longer ago than that time it was another trouble, or the email is another server's by now.
func (u *emailUnread) awaited(id uuid.UUID, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	maps.DeleteFunc(u.failed, func(_ uuid.UUID, f emailFailing) bool { return now.Sub(f.last) >= emailTextAwaited })
	f, known := u.failed[id]
	if !known {
		if u.failed == nil {
			u.failed = map[uuid.UUID]emailFailing{}
		}
		f.first = now
	}
	f.last = now
	u.failed[id] = f
	return now.Sub(f.first) < emailTextAwaited
}

// tried notes what came of reading an email that came in, and is whether the check of a later one goes on without
// it. ITS HOUR RUNS FROM THE FIRST FAILURE until it can be read again or is erased, however far apart the tries
// are: another mail server may come back only every few hours. A store that is away says nothing of it. One that
// nobody asks for again stays noted until this server ends, which is a few bytes.
func (u *emailUnread) tried(id uuid.UUID, err error, now time.Time) (givenUp bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case err == nil, errors.Is(err, email.ErrLost):
		delete(u.lost, id)
		return false
	case !errors.Is(err, emaildomain.ErrUnreadable):
		return false
	}
	since, known := u.lost[id]
	if !known {
		if u.lost == nil {
			u.lost = map[uuid.UUID]time.Time{}
		}
		since = now
		u.lost[id] = since
	}
	return now.Sub(since) >= emailTextAwaited
}

// tellOfEmail wakes an agent with an email: one that came for it, or one of its own that it
// is told of. It is the same wake each time ([emailwake.WakeID]), so two servers that send it
// at once start one turn, and one that was lost is sent again when the book says so, and
// dropped where a turn has worked it.
func (e *Engine) tellOfEmail(ctx context.Context, book allEmails, m email.Message) error {
	if m.Late {
		// WHOEVER WROTE HAS WAITED A DAY, so nobody is woken any more. They get the fixed sentence,
		// which the book writes as it closes this one, unless an answer only waits to leave or it is a stray.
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
	ofProgram, task := !m.Out && m.Party.Who.Program(), ""
	if ofProgram {
		listed, unread := e.listedNewest(ctx, targetOf(m.Party.Who, m.Agent, m.Party.Seat))
		switch {
		case unread != nil:
			return unread
		case listed == nil:
			// TAKEN OUT OF THE SETTINGS SINCE IT CAME, as a system or as an agent, so there is no
			// work for it any more.
			return book.End(ctx, m.ID, "", email.Outcome{State: email.StateHeld, Reason: emailbook.ReasonUnlisted})
		case listed.agent != m.Agent:
			// ANOTHER AGENT HAS THE JOB BY NOW. It is made that one's first and handed over in a step
			// of its own, since a run is shown only what is its agent's.
			return book.End(ctx, m.ID, "", email.Outcome{State: email.StateAccepted, Agent: listed.agent})
		}
		task = listed.task
	}
	body, err := book.Body(ctx, m.ID)
	if !m.Out { // The check of a later one waits an hour from now, and not from when that comes.
		e.email.unread.tried(m.ID, err, e.now())
	}
	if err != nil {
		if !m.Out && !ofProgram || errors.Is(err, email.ErrLost) || e.email.unread.awaited(m.ID, e.now()) {
			return fmt.Errorf("what an email of %s says can't be read: %w", m.Agent, err)
		}
		// WHAT NOBODY ELSE WILL TELL IT, AND NEEDS NO TEXT: what became of an email of its own, or
		// that one of a system or a site came. Whoever waits for an answer gets the fixed sentence.
		log.WarnContext(ctx, "email_told_without_text", "agent", m.Agent, "email", m.ID.String(), "error", err.Error(),
			"detail", "what an email says can't be read, so its agent is told of it without the text")
	}
	r := emailwake.Of(m, body.Text, e.emailOriginal(m))
	r.Account, r.Task, r.Unread = account, task, err != nil
	if r.Begun, err = e.emailBegun(ctx, book, m, body); err != nil {
		return fmt.Errorf("what the conversation of an email of %s began with can't be looked up: %w", m.Agent, err)
	}
	w, err := emailwake.Encode(r)
	if err != nil {
		return err
	}
	ev := events.New(w, events.NewTrace())
	ev.Source, ev.Emails = emailwake.Source, executorkeep.EmailOf(types.EmailConversation(m.Thread))
	if r.Who == email.WhoSite {
		ev.Emails = executorkeep.EmailOfSite
	}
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
// and has answered nothing in it yet. Nothing the agent wrote or went by then is in a session that
// this wake goes to.
func (e *Engine) emailBegun(ctx context.Context, book allEmails, m email.Message, body email.Body) (emailwake.Begun, error) {
	switch {
	case m.Kind == email.KindFirst || m.Kind == email.KindColleague:
		return emailwake.BegunWith(m, body, true), nil
	case m.Out || m.ID == m.Thread:
		return emailwake.Begun{}, nil
	}
	began, _, err := book.List(ctx, email.Filter{ID: m.Thread, Agent: m.Agent})
	if err != nil || len(began) == 0 || !began[0].Out {
		return emailwake.Begun{}, err
	}
	// ONLY WHAT THE AGENT ANSWERED COUNTS. An automatic reply, a copy and an email that came while
	// the agent was paused are closed too, and the agent was never told of any of them.
	answered, _, err := book.List(ctx, email.Filter{Thread: m.Thread, Agent: m.Agent,
		States: []email.State{email.StateAnswered}})
	if err != nil || len(answered) > 0 {
		return emailwake.Begun{}, err
	}
	switch body, err = book.Body(ctx, began[0].ID); {
	case errors.Is(err, email.ErrLost): // deleted a moment ago
		return emailwake.Begun{}, nil
	case err != nil:
		// THE STORE IS THERE, since what m says was read a moment ago. So this one is damaged, and
		// whoever wrote m waits for an answer.
		log.WarnContext(ctx, "email_told_without_its_beginning", "agent", m.Agent, "email", m.ID.String(), "error", err.Error(),
			"detail", "what the agent wrote first can't be read, so it hears of the answer without it")
		return emailwake.Begun{}, nil
	}
	return emailwake.BegunWith(began[0], body, false), nil
}

// targetOf is the private address that a listed system or site wrote to, name being what the
// company calls it.
func targetOf(who email.Who, agent, name string) email.Target {
	if who == email.WhoSystem {
		return email.Target{Agent: agent, System: name}
	}
	return email.Target{Agent: agent, Site: name}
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
