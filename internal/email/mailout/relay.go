package mailout

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

const (
	// atOncePort is where a relay's connection is encrypted from its first byte (RFC 8314
	// section 3.3). At every other port that begins with STARTTLS.
	atOncePort = 465

	// loginTime is how long a relay has to be reached and to take a login. A server that lives of
	// taking its customers' email answers each step within seconds, and the others wait meanwhile.
	loginTime = time.Minute

	// loginRest is how long nobody logs in again once the relay said no to the login. What locks
	// people out by itself counts, as fail2ban does, five such noes in ten minutes, and each server
	// of the company makes one of them.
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
type Relay struct {
	// Carrier speaks with the relay once somebody is logged in.
	Carrier RelayCarrier
	// Dial connects to a host and a port. Nil is this machine's own way. THE COMPANY'S SETTINGS
	// NAME THE HOST and no stranger, so it may be one on the company's own network (ADR-0072).
	Dial func(ctx context.Context, address string) (net.Conn, error)

	turns turns // one login at a time

	mu   sync.Mutex
	last attempt
}

// attempt is one to get an account ready for an email, and why it came to nothing, nil where it
// did not.
type attempt struct {
	of  Account
	why *smtptalk.NoLogin
	at  time.Time
}

// Try takes a signed email to the relay once, as [Road.Try] does to the receiver's own server.
//
// WHAT IS WRONG WITH THE ACCOUNT IS NO WORD ABOUT THE EMAIL, which goes later: a password that was
// changed, a certificate that ran out, a relay that is away, or one that wants no email from the
// company's domain. [Relay.Shut] says so from then on, and what the relay says of the receiver and
// of the email itself counts as another server's.
func (r *Relay) Try(ctx context.Context, a Account, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error) {
	conn, err := r.logIn(ctx, d.Name, a)
	if no, is := errors.AsType[*smtptalk.NoLogin](err); is {
		return smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting, Text: "nothing could be sent through the relay: " + string(no.Why)}, nil
	}
	if err != nil {
		return smtptalk.Result{}, err
	}
	result, _, err := carry(message, func() error { return ahead(ctx) }, func(email io.Reader) (smtptalk.Result, error) {
		d.Message, d.Ready = email, true
		return r.Carrier.Carry(ctx, conn, d)
	})
	if err == nil && result.Outcome == smtptalk.Refused && result.Step == smtptalk.StepMail {
		r.note(a, &smtptalk.NoLogin{Why: smtptalk.WhySender, Code: result.Code, Enhanced: result.Enhanced})
		result.Outcome = smtptalk.Later
	}
	return result, err
}

// Check logs in at the relay, asks whether it takes email from that address, and sends none. The
// error is a [*smtptalk.NoLogin] where nothing can be sent, or ctx's own.
func (r *Relay) Check(ctx context.Context, a Account, name string, from mailtext.Address) error {
	conn, err := r.logIn(ctx, name, a)
	if err != nil {
		return err
	}
	asking, done := context.WithTimeout(ctx, loginTime)
	defer done()
	err = smtptalk.Offer(asking, conn, name, from)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.note(a, err)
	return err
}

// Shut is why nothing can be sent through the relay, by the last that was tried there, and nil
// where that came about. Of another account than that nobody knows, which is nil as well.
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
	done, err := r.turns.take(ctx, a.Host)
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
	r.note(a, err)
	return conn, err
}

// rests is why nobody logs in now, for whoever came for it at that time, and nil where they do.
func (r *Relay) rests(a Account, came time.Time) *smtptalk.NoLogin {
	r.mu.Lock()
	defer r.mu.Unlock()
	no := r.last.why
	if no == nil || r.last.of != a {
		return nil
	}
	refused := no.Why == smtptalk.WhyLogin || no.Why == smtptalk.WhyLoginLater
	if r.last.at.Before(came) && !(refused && time.Since(r.last.at) < loginRest) {
		return nil
	}
	return no
}

// note keeps what an attempt came to.
func (r *Relay) note(a Account, err error) {
	why, _ := errors.AsType[*smtptalk.NoLogin](err)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = attempt{of: a, why: why, at: time.Now()}
}

// reach connects to the relay and logs in.
func (r *Relay) reach(ctx context.Context, name string, a Account) (net.Conn, error) {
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
		if nowhere, is := errors.AsType[*net.DNSError](err); is && nowhere.IsNotFound && !nowhere.Temporary() {
			return nil, &smtptalk.NoLogin{Why: smtptalk.WhyNoHost}
		}
		return nil, &smtptalk.NoLogin{Why: smtptalk.WhyAway}
	}
	a.AtOnce = a.Port == atOncePort
	return smtptalk.LogIn(ctx, conn, name, a.Account)
}
