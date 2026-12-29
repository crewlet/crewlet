package mailout

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/keylock"
)

const (
	// atOncePort is where a relay's connection is encrypted from its first byte (RFC 8314
	// section 3.3). At every other port that begins with STARTTLS.
	atOncePort = 465

	// loginTime is how long a relay has to be reached and to take a login. A server that lives of
	// taking its customers' email answers each step within seconds, and the others wait meanwhile.
	loginTime = time.Minute

	// loginRest is how long nobody logs in again once the relay said no to the login, or to any
	// email behind one. What locks people out by itself counts, as fail2ban does, five such noes in
	// ten minutes, and each server of the company makes one of them.
	loginRest = 10 * time.Minute
)

// Account is the company's at a relay, and where that is (`email.relay`).
type Account struct {
	smtptalk.Account
	Port int
}

// RelayCarrier speaks with a relay over a connection that is logged in already, and closes it at
// the end. Its result is as [Carrier]'s, and it reads the email no earlier.
type RelayCarrier interface {
	Carry(ctx context.Context, c net.Conn, d smtptalk.Delivery) (smtptalk.Result, error)
}

// Relay is the way through a mail server where the company has an account, for a host that keeps
// port 25 shut. It is for several emails at once, and for one account at a time: with another one
// it begins anew.
//
// ONCE IT SAID NO TO THE ACCOUNT NOBODY NEED TRY until a [Relay.Check] went well, which is what
// [Relay.Shut] is for: the next email would hear the same.
type Relay struct {
	// Carrier speaks with the relay once somebody is logged in.
	Carrier RelayCarrier
	// Dial connects to a host and a port. Nil is this machine's own way. THE COMPANY'S SETTINGS
	// NAME THE HOST and no stranger, so it may be one on the company's own network (ADR-0072).
	Dial func(ctx context.Context, address string) (net.Conn, error)

	turns keylock.Lock[string] // one login at a time to each host

	mu   sync.Mutex
	last refusal
}

// refusal is the last no to an account, the zero value where a check has gone well since.
type refusal struct {
	of  Account
	why *smtptalk.NoLogin
	at  time.Time
	// from is the sender that it said no to, if not at this time then before.
	from mailtext.Address
}

// Try takes a signed email to the relay once, as [Road.Try] does to the receiver's own server.
//
// WHAT IS WRONG WITH THE ACCOUNT IS NO WORD ABOUT THE EMAIL, which goes later: a password that was
// changed, a certificate that ran out, a relay that is away, or that says before the email begins
// that it wants none from the company's domain, or no more for now. The error is a
// [*smtptalk.NoLogin] then. What it says of the receiver, or behind the whole email, counts as
// another server's word, and so does a no to the empty return address, which some take from nobody.
//
// A NO TO THE RECEIVER CAN BE ONE TO THE SENDER, which many say only there. So the relay is asked
// at once whether it would take that sender's email for the company's own postmaster.
func (r *Relay) Try(ctx context.Context, a Account, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error) {
	conn, err := r.logIn(ctx, d.Name, a)
	if err != nil {
		return smtptalk.Result{}, err
	}
	result, _, err := carry(message, func() error { return ahead(ctx) }, func(email io.Reader) (smtptalk.Result, error) {
		d.Message, d.Ready = email, true
		return r.Carrier.Carry(ctx, conn, d)
	})
	if err != nil || result.Outcome != smtptalk.Refused || result.NoSuchAddress() {
		return result, err
	}
	why := smtptalk.WhySender
	switch {
	case result.Step == smtptalk.StepData:
		why = smtptalk.WhyNoEmail
	case result.Step == smtptalk.StepMessage, d.From.IsZero():
		return result, nil
	case result.Step == smtptalk.StepRcpt:
		own, err := mailtext.ParseAddress("postmaster@" + d.From.Domain())
		if err == nil {
			err = r.ask(ctx, a, d.Name, d.From, own)
		}
		if err != nil {
			return smtptalk.Result{}, err // also where nobody can say whom it was about
		}
		return result, nil
	}
	no := &smtptalk.NoLogin{Why: why, Code: result.Code, Enhanced: result.Enhanced}
	r.refused(a, no, d.From)
	return smtptalk.Result{}, no
}

// Check logs in at the relay, asks whether it takes email from own, an address of the company's,
// for that same one, and sends none. The error is a [*smtptalk.NoLogin] where nothing can be sent,
// or ctx's own. WHERE AN EMAIL WAS REFUSED FOR ITS SENDER THAT ONE IS ASKED ABOUT: a relay that
// takes one address of a domain and not another would else say yes here and no to each email. One
// at another domain than own's is of a company that has a new one, and says nothing of that.
func (r *Relay) Check(ctx context.Context, a Account, name string, own mailtext.Address) error {
	from := own
	r.mu.Lock()
	if r.last.of == a && r.last.from.Domain() == own.Domain() {
		from = r.last.from
	}
	r.mu.Unlock()
	err := r.ask(ctx, a, name, from, own)
	if err == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.last = refusal{}
	}
	return err
}

// ask logs in at the relay and asks whether it takes an email from one address for another. It
// keeps a no.
func (r *Relay) ask(ctx context.Context, a Account, name string, from, to mailtext.Address) error {
	conn, err := r.logIn(ctx, name, a)
	if err != nil {
		return err
	}
	asking, done := context.WithTimeout(ctx, loginTime)
	defer done()
	err = smtptalk.Offer(asking, conn, name, from, to)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if no, is := errors.AsType[*smtptalk.NoLogin](err); is {
		r.refused(a, no, from)
	}
	return err
}

// Shut is why nothing can be sent through the relay with that account, and nil where nobody knows
// of a reason.
func (r *Relay) Shut(a Account) *smtptalk.NoLogin {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last.of != a {
		return nil
	}
	return r.last.why
}

// logIn is a connection to the relay that is ready for an email. ONE LOGIN AT A TIME, and whoever
// waited behind one that came to nothing has the same answer. So a wrong password is said once and
// not eight times, by which a relay would lock the account, and one that is silent has all of them
// wait for one minute.
func (r *Relay) logIn(ctx context.Context, name string, a Account) (net.Conn, error) {
	came := time.Now()
	done, err := r.turns.Take(ctx, a.Host)
	if err != nil {
		return nil, err
	}
	defer done()
	if no := r.rests(a, came); no != nil {
		return nil, no
	}
	conn, err := r.reach(ctx, name, a)
	if ctx.Err() != nil { // which says nothing of the relay
		if err == nil {
			_ = conn.Close()
		}
		return nil, ctx.Err()
	}
	if no, is := errors.AsType[*smtptalk.NoLogin](err); is {
		r.refused(a, no, mailtext.Address{})
	}
	return conn, err
}

// rests is why nobody logs in now, for whoever came for it at that time, and nil where they do. A
// NO TO ANY EMAIL STANDS AS LONG AS ONE TO THE LOGIN: a check sends none, so it can't hear that it is
// over, and the next email finds out.
func (r *Relay) rests(a Account, came time.Time) *smtptalk.NoLogin {
	r.mu.Lock()
	defer r.mu.Unlock()
	no := r.last.why
	if no == nil || r.last.of != a {
		return nil
	}
	stands := slices.Contains([]smtptalk.Why{smtptalk.WhyLogin, smtptalk.WhyLoginLater, smtptalk.WhyNoEmail}, no.Why)
	if r.last.at.Before(came) && (!stands || time.Since(r.last.at) >= loginRest) {
		return nil
	}
	return no
}

// refused keeps a no to the account, or to a sender.
func (r *Relay) refused(a Account, why *smtptalk.NoLogin, from mailtext.Address) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if from.IsZero() && r.last.of == a {
		from = r.last.from // a relay that is away for a moment has not taken that no back
	}
	r.last = refusal{of: a, why: why, at: time.Now(), from: from}
}

// reach connects to the relay and logs in. Without a user name or a password it stays where it is.
func (r *Relay) reach(ctx context.Context, name string, a Account) (net.Conn, error) {
	if a.User == "" || a.Password == "" {
		return nil, &smtptalk.NoLogin{Why: smtptalk.WhyAccount}
	}
	ctx, done := context.WithTimeout(ctx, loginTime)
	defer done()
	dial := r.Dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", address)
		}
	}
	conn, err := dial(ctx, net.JoinHostPort(a.Host, strconv.Itoa(a.Port)))
	if err != nil {
		if mailproof.IsNone(err) {
			return nil, &smtptalk.NoLogin{Why: smtptalk.WhyNoHost}
		}
		return nil, &smtptalk.NoLogin{Why: smtptalk.WhyAway}
	}
	a.AtOnce = a.Port == atOncePort
	return smtptalk.LogIn(ctx, conn, name, a.Account)
}
