package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE TWO STEPS OF AN EMAIL THAT AN AGENT WROTE: a model checks it, and then it is delivered.
// Each has a lane of the loop (emailwake.go) and begins with a claim in the book: whose step it
// is, and from when on it is anybody's again. So a server that ends in the middle leaves
// nothing to repair. HOW A STEP ENDED IS WRITTEN UNTIL IT STANDS, and by no defer: a claim
// without an end counts against the email, which is how a draft that breaks every step comes to
// rest.
//
// WHAT CAN BE KNOWN WITHOUT A CLAIM IS KNOWN BEFORE IT: whether this server may take the step,
// whether anybody is left to get the email, and what it says. The first claim of an answer's
// delivery ends the promise to whoever wrote, and nobody claims an email without end. So a
// server that would get no further leaves the email to the others.

const (
	// emailToAnybody is how many of a server's deliveries may be to domains that never took an
	// email of ours, and emailToSlow how many to receivers whose mail servers were slow the last
	// time. Anybody can write from any number of domains with servers that hang, and this leaves
	// places for everybody else. Nobody has measured the two.
	emailToAnybody = mailserver.Deliveries / 2
	emailToSlow    = mailserver.Deliveries / 4

	// emailTryTime is how long one try may take, with every mail server of the domain that it
	// comes to. RFC 5321, section 4.5.3.2.6, has a sender wait ten minutes for the answer to
	// the last bytes. It is less than the twenty minutes that the claim of a try holds at
	// least, or two servers would try at once.
	emailTryTime = 15 * time.Minute

	// emailSlowTime is how long a try may take until its last bytes leave, and what makes a
	// receiver slow. The section has a sender wait five minutes for most answers, so a slow
	// one has the whole try the next time, on a place of its own kind. It is four times the
	// half minute for which some servers keep everybody waiting. Nobody has measured it.
	emailSlowTime = 2 * time.Minute

	// emailSlowFor is how long this server knows that a receiver is slow: twice the longest
	// wait between two tries of an email, so that each finds it.
	emailSlowFor = 2 * book.TriedAgainWithin

	// emailReadTime is how long this server reads for one step, before its claim. A long thread
	// is some hundred files, and one takes a tenth of a second. Nobody has measured it.
	emailReadTime = 2 * time.Minute

	// emailUnreadFor is how long an email may wait that can't be read, until it goes no further:
	// what a file that somebody restores from a backup may take. A server that can read it, as a
	// newer one may, has taken it by then. Nobody has measured it. WHOEVER HAS WAITED FOR A DAY WAITS
	// NO SECOND ONE for that ([emailTextAwaited]).
	emailUnreadFor = 24 * time.Hour

	// emailEndAsk is what one attempt at writing down how a step ended may take: several times
	// what a write takes that lands. It is all that is left of a delivery when its server goes
	// down.
	emailEndAsk = 10 * time.Second
	// emailEndRest is the pause behind the first attempt, twice as long behind each further one,
	// and emailEndRestMost the longest: a log whose leader changes is back within seconds, and
	// one that is away longer needs no more than this. Nobody has measured the two.
	emailEndRest     = time.Second
	emailEndRestMost = 30 * time.Second
)

// A SLOW RECEIVER IS STILL KNOWN AS ONE AT ITS NEXT TRY, though that has to wait for a place until another try is over.
var _ [(emailSlowFor - book.TriedAgainWithin - emailTryTime) / time.Second]struct{}

// emailAtOnce brings the next step of an email forward to now, as the book's own clock has it:
// a moment that has passed counts as that ([email.Outcome.Due]).
var emailAtOnce = time.Unix(0, 0)

// checkEmail has a model check m. since is when this server began to look for emails.
func (e *Engine) checkEmail(ctx, work context.Context, emails allEmails, since time.Time, m email.Message) error {
	var letter email.Letter
	return e.takeEmail(ctx, work, emails, since, m, func(ctx context.Context) (err error) {
		letter, err = e.letterOf(ctx, emails, m)
		return err
	}, func(string) (email.Outcome, error) {
		look, err := emailChecker{e}.Out(ctx, letter)
		o := email.Outcome{Word: look.Word, Silent: errors.Is(err, mailcheck.ErrNoWord)}
		if err != nil && ctx.Err() != nil { // Email went off, and that is why.
			o, err = email.Outcome{Due: emailAtOnce}, ctx.Err()
		}
		return o, err
	})
}

// deliverEmail tries once to deliver m. since is as in [Engine.checkEmail].
func (e *Engine) deliverEmail(ctx, work context.Context, emails allEmails, road emailWayOut, since time.Time, m email.Message) error {
	var message []byte
	return e.takeEmail(ctx, work, emails, since, m, func(ctx context.Context) (err error) {
		if message, err = e.signedEmail(ctx, emails, m); err != nil {
			return err
		}
		if err = e.emailNamesAsked(ctx); err != nil {
			return err
		}
		if err = e.emailSendingShut(); err != nil { // LAST, since it took a while to read.
			return emailShut{err}
		}
		return nil
	}, func(by string) (email.Outcome, error) {
		return e.tryEmail(ctx, work, emails, road, m, message, by)
	})
}

// takeEmail takes the step that m waits for, as this server saw it: ready gets all that it needs,
// and do is the step itself, claimed as by. Where another server was faster the error is
// [email.ErrLost].
func (e *Engine) takeEmail(ctx, work context.Context, emails allEmails, since time.Time, m email.Message,
	ready func(ctx context.Context) error, do func(by string) (email.Outcome, error)) error {
	reading, read := context.WithTimeout(ctx, emailReadTime)
	defer read()
	// WHAT IS GIVEN UP IS SO WITHOUT A CLAIM: whoever waits for it gets the fixed sentence.
	givesUp := func(reason string) error {
		return emails.End(work, m.ID, "", email.Outcome{State: email.StateStopped, Reason: reason})
	}
	left, err := e.hasLeft(reading, m)
	switch {
	case left:
		return givesUp(book.ReasonLeft)
	case err == nil:
		err = ready(reading)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		lost, unasked := e.unreadForGood(ctx, emails, since, m, err)
		if lost {
			return givesUp(book.ReasonUnread)
		}
		return errors.Join(err, unasked)
	}
	by := uuid.NewString()
	// UNDER WORK, or a claim that was broken off could stand with nobody at it.
	if _, err = emails.Claim(work, m, by); err != nil {
		return err
	}
	o, err := do(by)
	if errors.Is(err, email.ErrLost) {
		return err
	}
	return errors.Join(err, e.endEmail(work, emails, m.ID, by, o))
}

// unreadForGood is whether m goes no further because it can't be read, which err says why. WHOEVER HAS WAITED
// FOR A DAY WAITS AN HOUR MORE AND NO LONGER, whatever fails, since the fixed sentence needs no file and
// nobody's account. Where that couldn't leave either no such hour begins: one outage can shut the way out
// and keep an email from being read. What nobody waits for so long has a day from since, or from when it
// was due, and only a file that is lost ends it. THE WAIT FOR AN EARLIER EMAIL IS NO FAILURE TO READ m, so no hour
// of m's own begins with it: the check goes on without that one ([Engine.theirWords]).
func (e *Engine) unreadForGood(ctx context.Context, emails allEmails, since time.Time, m email.Message, err error) (bool, error) {
	if m.Due.After(since) {
		since = m.Due
	}
	switch {
	case errors.Is(err, errEarlierAwaited):
		return false, nil
	case errors.Is(err, emaildomain.ErrUnreadable) && e.now().Sub(since) >= emailUnreadFor:
		return true, nil
	case m.Kind == email.KindSentence, errors.Is(err, email.ErrLost), !e.emailMayLeave(),
		e.email.unread.awaited(m.ID, e.now()):
		return false, nil
	}
	waiting, _, err := emails.List(ctx, email.Filter{Thread: m.Thread, States: []email.State{email.StateAccepted, email.StateHanded}})
	return slices.ContainsFunc(waiting, func(in email.Message) bool { return in.Late }), err
}

// hasLeft is whether m was written for a colleague at an address that nobody active in the company
// has any more. The check let through what only a colleague may read, so it is for nobody now. The
// fixed sentence tells nothing and goes to them all the same.
func (e *Engine) hasLeft(ctx context.Context, m email.Message) (bool, error) {
	if m.Party.Who != email.WhoPerson || m.Kind == email.KindSentence {
		return false, nil
	}
	account, _, err := e.emailPeople().At(ctx, m.Party.Address)
	if err != nil {
		return false, leftUnread(err)
	}
	return account == "", nil
}

// endEmail writes down how the step ended that was claimed as by, until it stands or is
// somebody else's to say. Once work is over it is tried once more. NO TIME ENDS IT, since nobody
// but this server knows that an email arrived, and the next one would send it again.
func (e *Engine) endEmail(work context.Context, emails allEmails, id uuid.UUID, by string, o email.Outcome) error {
	for attempt := 1; ; attempt++ {
		last := work.Err() != nil
		ctx, done := context.WithTimeout(context.WithoutCancel(work), emailEndAsk)
		err := emails.End(ctx, id, by, o)
		done()
		switch {
		case err == nil, errors.Is(err, email.ErrLost): // Also where the attempt before it landed after all.
			return nil
		case last:
			return fmt.Errorf("how a step of an email ended can't be written down: %w", err)
		case attempt == 1:
			log.WarnContext(work, "email_step_unwritten", "email", id.String(), "error", err.Error(),
				"detail", "how a step of this email ended can't be written down, and this server tries until it can")
		}
		select {
		case <-time.After(backoff.Doubling(attempt, emailEndRest, emailEndRestMost)):
		case <-work.Done():
		}
	}
}

// emailChecksAtOnce is how many emails this server has checked at once: as many as the first
// model has slots. More of them would only wait in its line, each on a claim that runs out.
func (e *Engine) emailChecksAtOnce() int {
	c := e.Company()
	if c == nil || c.Config == nil {
		return 0
	}
	slots := 0
	for _, key := range c.Config.FleetMembers(c.Config.Email.Checks.Model) {
		entry := c.Config.Providers.LLM[key]
		slots += entry.Concurrency()
	}
	return max(slots, 1) // Without a model the lane says so ([Engine.emailChecksShut]).
}

// emailChecksShut is why no email of ours can be checked now, in the words that the first model's test
// has for it, and nil where one can. WHAT ITS LAST TRIAL FOUND COUNTS, beside what is known without
// one: a server works on emails before any model has answered it.
func (e *Engine) emailChecksShut(ctx context.Context, _ []emailBegun) (email.Ripe, error) {
	c := emailChecker{e}
	if err := e.emailOn(); err != nil {
		return email.Ripe{}, err
	}
	company := e.Company()
	m, err := c.model(ctx, company, false)
	if err == nil {
		err = c.meter(company, checkFirstOfAll).room(ctx)
	}
	if err != nil {
		return email.Ripe{}, errors.New(m.told(err).Said)
	}
	if held := e.emailModelHeld(); held != nil {
		return email.Ripe{}, errors.New(held.Said)
	}
	return email.Ripe{}, nil
}

// letterOf is m as the check gets it.
func (e *Engine) letterOf(ctx context.Context, emails allEmails, m email.Message) (email.Letter, error) {
	l := email.Letter{Kind: m.Kind, To: m.Party}
	if m.Kind != email.KindAnswer { // The subject of an answer is the other side's.
		l.Subject = m.Subject
	}
	var err error
	if l.Body, err = emails.Body(ctx, m.ID); err != nil {
		return email.Letter{}, fmt.Errorf("what an email of %s says can't be read: %w", m.Agent, err)
	}
	if l.Theirs, err = e.theirThread(ctx, emails, m); err != nil {
		return email.Letter{}, fmt.Errorf("what an email of %s answers can't be read: %w", m.Agent, err)
	}
	return l, nil
}

// theirThread is what the other side wrote in the thread of m and an agent has, the newest first, as much of it
// as the check compares, and that there was more where that is not all. Without one that only another server has
// yet, their words could pass for a source, so the list is brought up to date first. The check never goes on
// without the email that m answers. Of several that is the newest, and an older one is awaited for an hour like any
// other.
func (e *Engine) theirThread(ctx context.Context, emails allEmails, m email.Message) (string, error) {
	var words earlierWords
	var awaited error
	f := email.Filter{Thread: m.Thread, Kinds: []email.Kind{email.KindMail}, States: email.LetIn, UpToDate: true}
	further := true
	for further && words.Len() < mailcheck.MaxTheirs {
		page, more, err := emails.List(ctx, f)
		if err != nil {
			return "", err
		}
		var those []email.Earlier
		for _, in := range page {
			those = append(those, email.Earlier{ID: in.ID, Name: in.Party.Name})
			f.Before, f.BeforeID, f.UpToDate = in.At, in.ID, false
		}
		err = e.theirWords(ctx, emails, &words, those, mailcheck.MaxTheirs, m.Answers)
		switch {
		case errors.Is(err, errEarlierAwaited): // Whatever stands further back may be lost too.
			awaited = err
		case err != nil:
			return "", err
		}
		further = more && len(page) > 0
	}
	if awaited != nil {
		return "", awaited
	}
	words.more = words.more || further
	return words.all(ctx), nil
}

// errEarlierAwaited is an email that stands before the one to check, and whose file may come back. The log has it
// as long as the check waits, so it says what follows.
var errEarlierAwaited = errors.New("an earlier email of the conversation is lost, and the check goes on without it after an hour")

// earlierWords is what a check is shown of the emails that stand before the one to check, the numbers of those
// that it goes on without, and whether there are more, which are left out for their number or their length.
type earlierWords struct {
	strings.Builder
	without []string
	more    bool
}

// all is that for a check which goes on now, with [mailcheck.More] at its end where there are more. THE LOG NAMES
// WHAT IT GOES ON WITHOUT, once for each check: a try that still waits for another one doesn't come here, and there
// is one every minute. It says nothing of a conversation that got long, as many do.
func (w *earlierWords) all(ctx context.Context) string {
	if len(w.without) > 0 {
		log.WarnContext(ctx, "email_checked_without_earlier", "earlier", w.without, "detail", "the files of these emails have "+
			"been gone or damaged for an hour, so a later one of the conversation is checked without them, and the check is told so")
	}
	if w.more {
		w.WriteString(mailcheck.More)
	}
	return w.String()
}

// theirWords adds to words what those emails say, each below the name that its writer gave in it. Of those behind
// the one that makes them so many bytes it reads none, and notes that there are more. ONE WHOSE FILE IS GONE OR
// DAMAGED HAS AN HOUR TO COME BACK, then the check goes on without it and is told so, unless it is needed. The rest
// is read meanwhile, so that the hours of all that are lost run at once. ONE THAT IS NOT IN THE BOOK IS NEVER PASSED
// OVER, since a server that is behind says so of one that it hasn't got yet. Whoever asks again finds one that was
// erased no more.
func (e *Engine) theirWords(ctx context.Context, emails allEmails, words *earlierWords, those []email.Earlier, bytes int,
	needed ...uuid.UUID) error {

	var awaited error
	for _, m := range those {
		if words.Len() >= bytes {
			words.more = true
			break
		}
		body, err := emails.Body(ctx, m.ID)
		givenUp := e.email.unread.tried(m.ID, err, e.now())
		switch {
		case err == nil:
			words.WriteString(mailcheck.Before(m.Name, body.Text))
		case slices.Contains(needed, m.ID), !errors.Is(err, emaildomain.ErrUnreadable):
			return err
		case givenUp:
			words.WriteString(mailcheck.Lost(m.Name))
			words.without = append(words.without, m.ID.String())
		default:
			awaited = fmt.Errorf("%w: email %s: %w", errEarlierAwaited, m.ID, err)
		}
	}
	return awaited
}

// emailRoad takes an email to the receiver's own mail server once ([mailout.Road]).
type emailRoad interface {
	Try(ctx context.Context, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error)
}

// emailRoad is the way that this node's emails leave by.
func (e *Engine) emailRoad() emailWayOut {
	straight := e.email.road
	if straight == nil {
		outside := e.emailOutside()
		straight = &mailout.Road{Names: outside.names, Dial: outside.dial, Carrier: e.emailProcesses()}
	}
	return emailWayOut{engine: e, straight: straight}
}

// emailSendingShut is why this server may send no email now, for people to read, and nil where
// it may.
func (e *Engine) emailSendingShut() error {
	if err := e.emailForbidden(); err != nil {
		return err
	}
	if held := e.emailSendingHeld(); held != nil {
		return errors.New(held.Said)
	}
	// BEFORE ITS TEST SAYS SO, which is asked once a minute: the next email would hear the same.
	return e.emailRelayShut()
}

// emailMayLeave is whether this server may send an email now ([Engine.emailSendingShut]).
func (e *Engine) emailMayLeave() bool { return e.emailSendingShut() == nil }

// emailForbidden is why no email may leave this server now, whatever its way out. ONE THAT ANOTHER
// SERVER HAS AGREED TO TAKE ASKS NO MORE THAN THAT: it is through already where the next one may find
// no way, or be turned away, as at a relay that takes so many logins at once and no more.
func (e *Engine) emailForbidden() error {
	if err := e.emailOn(); err != nil {
		return err
	}
	if held := e.emailSendingHeld(emailNamesTest, emailOutTest); held != nil {
		return errors.New(held.Said)
	}
	return nil
}

// emailDeliverable leaves out what can't be delivered beside inHand. ONE EMAIL TO A DOMAIN AT A
// TIME, since a server that knows the sender little takes several at once for an attack.
func (e *Engine) emailDeliverable(_ context.Context, inHand []emailBegun) (r email.Ripe, err error) {
	if err := e.emailSendingShut(); err != nil {
		return email.Ripe{}, err
	}
	slow, toSlow, toAnybody := e.email.slow.receivers(), 0, 0
	for _, m := range inHand {
		domain := m.Party.Address.Domain()
		r.Domains = append(r.Domains, domain)
		switch {
		case slices.Contains(slow, mailtext.Owner(domain)):
			toSlow++
		case !m.known:
			toAnybody++
		}
	}
	if toSlow >= emailToSlow {
		r.Domains = append(r.Domains, slow...)
	}
	r.Known = toAnybody >= emailToAnybody
	return r, nil
}

// emailTakenBefore is whether m goes to a domain that has taken an email of ours before. m is
// among the first r.Most that were due for r, so it is among as many of known domains, if its own
// is one.
func emailTakenBefore(ctx context.Context, emails allEmails, r email.Ripe, m email.Message) (bool, error) {
	if r.Known {
		return true, nil
	}
	r.Known = true
	known, err := emails.Due(ctx, r)
	if err != nil {
		return false, fmt.Errorf("which domains have taken an email can't be read: %w", err)
	}
	return slices.ContainsFunc(known, func(o email.Message) bool { return o.ID == m.ID }), nil
}

// emailSlow is which receivers' mail servers were slow at the last try from this server, each by
// the domain of its owner ([mailtext.Owner]), or the company's relay by its host, and since when.
type emailSlow struct {
	mu    sync.Mutex
	since map[string]time.Time
}

// receivers are those that are slow now.
func (s *emailSlow) receivers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.since, func(_ string, since time.Time) bool { return time.Since(since) >= emailSlowFor })
	return slices.Collect(maps.Keys(s.since))
}

// note keeps for how long the last try to receiver took.
func (s *emailSlow) note(receiver string, took time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if took < emailSlowTime {
		delete(s.since, receiver)
		return
	}
	if s.since == nil {
		s.since = map[string]time.Time{}
	}
	s.since[receiver] = time.Now()
}

// errEmailCut is a try that ended before its last bytes, because email went off or its time ran
// out.
var errEmailCut = errors.New("the try was over before the last bytes left")

// tryEmail tries once to deliver message, which is m as it leaves and claimed as by, and is what
// came of it.
//
// UNTIL ITS LAST BYTES MAY LEAVE A TRY ENDS WITH CTX, that is with email itself. From then on
// the other server may have the email, and only its answer says so. So the try goes on until
// work is over.
func (e *Engine) tryEmail(ctx, work context.Context, emails allEmails, road emailWayOut, m email.Message, message []byte, by string) (email.Outcome, error) {
	try, cut := context.WithTimeout(work, emailTryTime)
	defer cut()
	stays := context.AfterFunc(ctx, cut)
	defer stays()
	c := e.Company()
	receiver, began, soon := mailtext.Owner(m.Party.Address.Domain()), time.Now(), emailSlowTime
	if relay := c.Config.Email.Relay; relay.On() {
		// IT IS THE RELAY THAT IS SLOW, and none of the receivers behind it. So it has the whole try
		// the next time, and every place, since no email gets past it.
		receiver = string(relay.Host)
	}
	if slices.Contains(e.email.slow.receivers(), receiver) {
		soon = emailTryTime
	}
	early := time.AfterFunc(soon, cut)
	defer early.Stop()
	leaves := false // Whether the other server may have the whole email.
	said, relayed, err := road.Try(try, mailout.Envelope(c.Config.Email.SendsAs(), m), message, func(ctx context.Context) error {
		if lost := emails.Ahead(ctx, m.ID, by); lost != nil {
			return lost
		}
		// BEHIND THE BOOK'S YES, which took a moment, and so right before they leave.
		if !stays() || !early.Stop() {
			return errEmailCut
		}
		no := e.emailForbidden()
		leaves = no == nil
		return no
	})
	o, came := triedEmail(said, relayed, err)
	noLogin, _ := errors.AsType[*smtptalk.NoLogin](err)
	switch {
	case leaves, o.State != "", errors.Is(err, email.ErrLost): // What was said is what counts.
	case ctx.Err() != nil:
		// WHATEVER THE ROAD MAKES OF IT, which can be that nobody answered.
		o, came, err = email.Outcome{Due: emailAtOnce}, "broke_off", ctx.Err()
	case noLogin != nil:
		o, came, err = email.Outcome{Reason: e.relayFault(c, noLogin)}, string(smtptalk.Later), nil
	case try.Err() != nil:
		o, came, err = email.Outcome{Reason: "it took longer than a try may"}, string(smtptalk.Later), nil
	}
	if err == nil && ctx.Err() == nil { // Otherwise it was not the receiver who ended it.
		e.email.slow.note(receiver, time.Since(began))
	}
	e.metrics.Add(metrics.EmailTries, 1, metrics.Attrs{"outcome": came})
	return o, err
}

// signedEmail is m as it leaves.
func (e *Engine) signedEmail(ctx context.Context, emails allEmails, m email.Message) ([]byte, error) {
	key := e.emailKey()
	if key == nil {
		return nil, errors.New(emailKeyless.Said)
	}
	house, domain := emailHouse(e.Company()), m.Return.Domain()
	var message []byte
	if m.Kind == email.KindSentence {
		// WRITTEN AT EACH TRY, on the settings of that moment: nobody wrote it, so the book has
		// no words of it, and it is of the domain that the company has now.
		var err error
		if message, err = mailout.Compose(house, m, mailout.Sentence(house, m.Party)); err != nil {
			return nil, err
		}
		domain = house.Domain
	} else {
		body, err := emails.Body(ctx, m.ID)
		if err != nil {
			return nil, fmt.Errorf("the finished email of %s can't be read: %w", m.Agent, err)
		}
		message = body.Bytes
	}
	return mailout.Sign(message, domain, key, e.now())
}

// emailHouse is the company as its agents' emails show it.
func emailHouse(c *Company) mailout.House {
	return mailout.House{Company: c.Config.Name, Domain: string(c.Config.Email.Domain), Contact: c.Config.Email.Contact,
		Footer: c.Config.Email.Footer, Agent: func(handle string) string {
			if seat := c.Org.AgentSeatByHandle(handle); seat != nil {
				return seat.Name
			}
			return ""
		}}
}

// triedEmail is what one try came to, to the company's relay or straight: for the book, and in a word for
// the count of tries.
func triedEmail(said smtptalk.Result, relayed bool, err error) (o email.Outcome, came string) {
	switch {
	case errors.Is(err, smtptalk.ErrUnfit):
		return email.Outcome{State: email.StateUndelivered, Reason: book.ReasonUnfit}, "unfit"
	case err != nil:
		return email.Outcome{}, "broke_off"
	}
	o.Reason = serverAnswer(said)
	switch said.Outcome {
	case smtptalk.Delivered:
		o.State, o.Encryption = email.StateDelivered, emailEncryption(said, relayed)
	case smtptalk.Refused:
		o.State, o.Dead = email.StateUndelivered, said.NoSuchAddress()
	case smtptalk.Unsure:
		o.Unsure = true
	}
	return o, string(said.Outcome)
}

// emailEncryption is how an email went to the server that took it. A RELAY GETS NONE IN THE CLEAR, since
// nobody logs in there without encryption ([smtptalk.LogIn]).
func emailEncryption(said smtptalk.Result, relayed bool) email.Encryption {
	switch {
	case relayed:
		return email.EncryptionToRelay
	case said.Encrypted:
		return email.EncryptionToServer
	}
	return email.EncryptionNone
}

// serverAnswer is the other server's answer as the book keeps it, for the company's people.
//
// THEY ARE A STRANGER'S WORDS, so no log has them, and no agent is told more than a word of a
// closed list ([emailwake.Why]). The step in it keeps it from ever being one of those.
func serverAnswer(said smtptalk.Result) string {
	var parts []string
	if said.Code != 0 {
		parts = append(parts, strconv.Itoa(said.Code))
	}
	if said.Enhanced != "" {
		parts = append(parts, said.Enhanced)
	}
	return strings.TrimSpace(strings.Join(append(parts, "("+string(said.Step)+")", said.Text), " "))
}
