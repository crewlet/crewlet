package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE TWO STEPS OF AN EMAIL THAT AN AGENT WROTE: a model checks it, and then it is delivered.
// Each has a lane of the loop (emailwake.go) and begins with a claim in the book: whose step it
// is, and from when on it is anybody's again. So a server that ends in the middle leaves
// nothing to repair. The book gives a delivery to an email that a model let through, to the
// engine's own fixed sentence, and to nothing else.
//
// WHAT CAN BE KNOWN WITHOUT A CLAIM IS ASKED BEFORE IT. The first claim of an answer's
// delivery counts it as sent and ends the promise to whoever wrote, so a server that could know
// that it gets no further takes none.
//
// HOW A STEP ENDED IS WRITTEN UNTIL IT STANDS, and by no defer: a claim without an end counts
// against the email, which is how a draft that breaks every step comes to rest.

const (
	// emailToAnybody is how many of a server's deliveries may be to domains that never took an
	// email of ours. So a writer whose servers hang holds up half of them at most.
	emailToAnybody = mailserver.Deliveries / 2

	// emailTryTime is how long one try may take, with every mail server of the domain that it
	// comes to. RFC 5321, section 4.5.3.2.6, has a sender wait ten minutes for the answer to
	// the last bytes. It is less than the twenty minutes that the claim of a try holds at
	// least, or two servers would try at once.
	emailTryTime = 15 * time.Minute

	// emailCheckStep is how long the step of a check may take, with what is read for it. It is
	// less than the five minutes that its claim holds, or two servers would ask the model.
	emailCheckStep = 4 * time.Minute

	// emailEndTime is how long this server goes on writing down how a step ended: as long as
	// the claim of a try holds at least, since after that the email is anybody's.
	emailEndTime = 20 * time.Minute
	// emailEndAsk is what one attempt at that may take: several times what a write takes that
	// lands. It is all that is left of a delivery when its server goes down.
	emailEndAsk = 10 * time.Second
	// emailEndRest is the pause behind the first attempt, twice as long behind each further
	// one, and emailEndRestMost the longest.
	emailEndRest     = time.Second
	emailEndRestMost = 30 * time.Second
)

// emailAtOnce brings the next step of an email forward to now, as the book's own clock has it:
// a moment that has passed counts as that ([email.Outcome.Due]).
var emailAtOnce = time.Unix(0, 0)

// takeEmail claims m and takes the step that the claim is for. THAT CAN BE THE OTHER ONE OF THE
// TWO: between this server's look and its claim another one may have ended the step it saw.
func (e *Engine) takeEmail(ctx, work context.Context, book allEmails, road emailRoad, m email.Message) error {
	if err := cmp.Or(ctx.Err(), e.emailOn()); err != nil {
		return err
	}
	left, err := e.hasLeft(ctx, m)
	if err != nil {
		return err
	}
	by := uuid.NewString()
	// UNDER WORK, or a claim that was broken off could stand with nobody at it.
	if m, err = book.Claim(work, m.ID, by); err != nil {
		return err
	}
	var o email.Outcome
	switch {
	case m.State == email.StateChecking:
		o, err = e.wordAbout(ctx, book, m)
	case left:
		o = emailForNobody
	default:
		o, err = e.tryEmail(ctx, work, book, road, m, by)
	}
	switch {
	case errors.Is(err, email.ErrLost):
		return err
	case errors.Is(err, emaildomain.ErrUnreadable):
		// LEFT TO ITS CLAIM, WHICH ENDS BY ITSELF. Another server may be able to read it, as one
		// that runs a newer version, and the book lets no email be claimed without end.
		return err
	case err != nil && ctx.Err() != nil && o.State == "" && !o.Unsure:
		// Email went off, and that is why. Whoever goes on with it need not wait.
		o, err = email.Outcome{Due: emailAtOnce}, nil
	}
	return errors.Join(err, e.endEmail(work, book, m.ID, by, o))
}

// emailForNobody is what becomes of an email whose receiver has left the company.
var emailForNobody = email.Outcome{State: email.StateUndelivered, Reason: book.ReasonLeft}

// hasLeft is whether m was written for a colleague who has left the company since, or has
// another address. The check let through what only a colleague may read, so it is for nobody
// now. The fixed sentence tells nothing and goes to them all the same.
func (e *Engine) hasLeft(ctx context.Context, m email.Message) (bool, error) {
	if m.Kind == email.KindSentence {
		return false, nil
	}
	_, still, err := e.stillAColleague(ctx, m)
	return !still, err
}

// endEmail writes down how the step ended that was claimed as by, until it stands or is
// somebody else's to say. Once work is over it is tried once more.
func (e *Engine) endEmail(work context.Context, book allEmails, id uuid.UUID, by string, o email.Outcome) error {
	try := func() error {
		ctx, done := context.WithTimeout(context.WithoutCancel(work), emailEndAsk)
		defer done()
		return book.End(ctx, id, by, o)
	}
	for began, rest := time.Now(), emailEndRest; ; rest = min(2*rest, emailEndRestMost) {
		last := work.Err() != nil || time.Since(began) >= emailEndTime
		switch err := try(); {
		case err == nil, errors.Is(err, email.ErrLost): // Also where the attempt before it landed after all.
			return nil
		case last:
			return fmt.Errorf("how a step of an email ended can't be written down: %w", err)
		}
		select {
		case <-time.After(rest):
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

// emailChecksShut is why the first model can't be asked about an email of ours now, in the
// words that its test has for it, and nil where it can.
func (e *Engine) emailChecksShut(ctx context.Context, _ []emailBegun) (email.Ripe, error) {
	c := emailChecker{e}
	if err := e.emailOn(); err != nil {
		return email.Ripe{}, err
	}
	company := e.Company()
	m, err := c.model(ctx, company, false)
	if err == nil {
		err = c.meter(company, checkFirst).room(ctx)
	}
	if err != nil {
		return email.Ripe{}, errors.New(m.told(err).Said)
	}
	return email.Ripe{}, nil
}

// wordAbout is what the check says of m, which this server has claimed.
func (e *Engine) wordAbout(ctx context.Context, book allEmails, m email.Message) (email.Outcome, error) {
	ctx, done := context.WithTimeout(ctx, emailCheckStep)
	defer done()
	letter, err := e.letterOf(ctx, book, m)
	if err != nil {
		return email.Outcome{}, err
	}
	look, err := emailChecker{e}.Out(ctx, letter)
	return email.Outcome{Word: look.Word, Silent: errors.Is(err, mailcheck.ErrNoWord)}, err
}

// letterOf is m as the check gets it.
func (e *Engine) letterOf(ctx context.Context, book allEmails, m email.Message) (email.Letter, error) {
	l := email.Letter{To: m.Party}
	if m.Kind != email.KindAnswer { // The subject of an answer is the other side's.
		l.Subject = m.Subject
	}
	var err error
	if l.Body, err = book.Body(ctx, m.ID); err != nil {
		return email.Letter{}, fmt.Errorf("what an email of %s says can't be read: %w", m.Agent, err)
	}
	if l.Theirs, err = theirWords(ctx, book, m.Thread); err != nil {
		return email.Letter{}, fmt.Errorf("what an email of %s answers can't be read: %w", m.Agent, err)
	}
	return l, nil
}

// theirWords is what the other side wrote in a thread and an agent has, the newest first, and
// of a long one as much as the check compares.
func theirWords(ctx context.Context, book allEmails, thread uuid.UUID) (string, error) {
	var words strings.Builder
	f := email.Filter{Thread: thread, States: []email.State{email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed}}
	for more := true; more && words.Len() < mailcheck.MaxTheirs; {
		var page []email.Message
		var err error
		if page, more, err = book.List(ctx, f); err != nil {
			return "", err
		}
		for _, in := range page {
			f.Before, f.BeforeID = in.At, in.ID
			if in.Out || words.Len() >= mailcheck.MaxTheirs {
				continue
			}
			body, err := book.Body(ctx, in.ID)
			if err != nil && !errors.Is(err, email.ErrLost) { // Erased by now, so there is nothing to compare with.
				return "", err
			}
			words.WriteString(body.Text + "\n\n")
		}
		more = more && len(page) > 0
	}
	return words.String(), nil
}

// emailRoad takes an email out of here once: to the receiver's own mail server ([mailout.Road]), or
// to the company's relay ([emailWayOut]).
type emailRoad interface {
	Try(ctx context.Context, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error)
}

// emailRoad is the way that this node's emails leave by.
func (e *Engine) emailRoad() emailRoad {
	straight := e.email.road
	if straight == nil {
		outside := e.emailOutside()
		straight = &mailout.Road{Names: outside.names, Dial: outside.dial, Carrier: e.emailProcesses()}
	}
	return emailWayOut{engine: e, straight: straight}
}

// errEmailKeyUnread is a node that can't sign an email yet.
var errEmailKeyUnread = errors.New("This server hasn't read the key yet that agents' emails are signed with. " + //nolint:staticcheck // a sentence for people, beside those of the tests
	"It asks again by itself, and its log says what fails.")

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

// emailForbidden is why no email may leave this server now, whatever its way out. ONE THAT ANOTHER
// SERVER HAS AGREED TO TAKE ASKS NO MORE THAN THAT: it is through already where the next one may be
// turned away, as at a relay that takes so many logins at once and no more.
func (e *Engine) emailForbidden() error {
	if err := e.emailOn(); err != nil {
		return err
	}
	if held := e.emailSendingHeld(); held != nil && held.Name != emailOutTest {
		return errors.New(held.Said)
	}
	if e.emailKey() == nil {
		return errEmailKeyUnread
	}
	return nil
}

// emailDeliverable leaves out what can't be delivered beside inHand. ONE EMAIL TO A DOMAIN AT A
// TIME, since a server that knows the sender little takes several at once for an attack.
func (e *Engine) emailDeliverable(_ context.Context, inHand []emailBegun) (r email.Ripe, err error) {
	if err := e.emailSendingShut(); err != nil {
		return email.Ripe{}, err
	}
	anybody := 0
	for _, m := range inHand {
		r.Domains = append(r.Domains, m.Party.Address.Domain())
		if !m.known {
			anybody++
		}
	}
	r.Known = anybody >= emailToAnybody
	return r, nil
}

// emailTakenBefore is whether m goes to a domain that has taken an email of ours before. m is
// among the first r.Most that were due for r, so it is among as many of known domains, if its own
// is one.
func emailTakenBefore(ctx context.Context, book allEmails, r email.Ripe, m email.Message) (bool, error) {
	if r.Known {
		return true, nil
	}
	r.Known = true
	known, err := book.Due(ctx, r)
	if err != nil {
		return false, fmt.Errorf("which domains have taken an email can't be read: %w", err)
	}
	return slices.ContainsFunc(known, func(o email.Message) bool { return o.ID == m.ID }), nil
}

// errEmailCut is a try that ended before its last bytes, because email went off.
var errEmailCut = errors.New("email went off before the last bytes left")

// tryEmail tries once to deliver m, which this server has claimed as by, and is what came of
// it.
//
// UNTIL ITS LAST BYTES MAY LEAVE A TRY ENDS WITH CTX, that is with email itself. From then on
// the other server may have the email, and only its answer says so. So the try goes on until
// work is over.
func (e *Engine) tryEmail(ctx, work context.Context, book allEmails, road emailRoad, m email.Message, by string) (email.Outcome, error) {
	try, cut := context.WithTimeout(work, emailTryTime)
	defer cut()
	stays := context.AfterFunc(ctx, cut)
	defer stays()
	if err := e.emailSendingShut(); err != nil {
		return email.Outcome{Due: emailAtOnce}, err
	}
	c := e.Company()
	message, err := e.signedEmail(try, book, c, m)
	if err != nil {
		return email.Outcome{}, err
	}
	said, err := road.Try(try, mailout.Envelope(c.Config.Email.ServerName, m), message, func(ctx context.Context) error {
		if lost := book.Ahead(ctx, m.ID, by); lost != nil {
			return lost
		}
		// BEHIND THE BOOK'S YES, which took a moment, and so right before they leave.
		if !stays() {
			return errEmailCut
		}
		return e.emailForbidden()
	})
	o, came := triedEmail(said, err)
	if no, is := errors.AsType[*smtptalk.NoLogin](err); is {
		o, came, err = email.Outcome{Reason: e.relayFault(c, no)}, string(smtptalk.Later), nil
	}
	if try.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
		o, came, err = email.Outcome{Reason: "it took longer than a try may"}, string(smtptalk.Later), nil
	}
	e.metrics.Add(metrics.EmailTries, 1, metrics.Attrs{"outcome": came})
	return o, err
}

// signedEmail is m as it leaves.
func (e *Engine) signedEmail(ctx context.Context, book allEmails, c *Company, m email.Message) ([]byte, error) {
	house, domain := emailHouse(c), m.Return.Domain()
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
		body, err := book.Body(ctx, m.ID)
		if err != nil {
			return nil, fmt.Errorf("the finished email of %s can't be read: %w", m.Agent, err)
		}
		message = body.Bytes
	}
	return mailout.Sign(message, domain, e.emailKey(), e.now())
}

// emailHouse is the company as its agents' emails show it.
func emailHouse(c *Company) mailout.House {
	return mailout.House{Company: c.Config.Name, Domain: c.Config.Email.Domain, Contact: c.Config.Email.Contact,
		Footer: c.Config.Email.Footer, Agent: func(handle string) string {
			if seat := c.Org.AgentSeatByHandle(handle); seat != nil {
				return seat.Name
			}
			return ""
		}}
}

// triedEmail is what one try came to: for the book, and in a word for the count of tries.
func triedEmail(said smtptalk.Result, err error) (o email.Outcome, came string) {
	switch {
	case errors.Is(err, smtptalk.ErrUnfit):
		return email.Outcome{State: email.StateUndelivered, Reason: book.ReasonUnfit}, "unfit"
	case err != nil:
		return email.Outcome{}, "broke_off"
	}
	o.Reason = serverAnswer(said)
	switch said.Outcome {
	case smtptalk.Delivered:
		o.State = email.StateDelivered
	case smtptalk.Refused:
		o.State, o.Dead = email.StateUndelivered, said.NoSuchAddress()
	case smtptalk.Unsure:
		o.Unsure = true
	}
	return o, string(said.Outcome)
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
