package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

// What can't be sent as it is given ([smtptalk.ErrUnfit]).
var (
	errUnfit = fmt.Errorf("%w: the email has to have a host's name to say, a recipient, and nothing but ASCII in lines "+
		"that end in CRLF (smtptalk.Delivery)", smtptalk.ErrUnfit)
	errNoName = fmt.Errorf("%w: the name to say hello with is no host's", smtptalk.ErrUnfit)
)

// Deliver hands one email to the server at the other end of c, which it closes
// ([smtptalk.Deliver]). d.Message is read once that server has agreed to take the email.
// WHERE ITS READER FAILS THE EMAIL HAS NO END AND REACHES NOBODY, so whoever may still forbid
// it can do so there, before the last bytes. Any error but [io.EOF] itself is such a no.
//
// An error says why the email reached nobody. It is [smtptalk.ErrUnfit] where the next try
// would come to the same, since it can't be sent as it is written, which may show at its last
// byte. Whatever else goes wrong once the last bytes were handed over is [smtptalk.Unsure],
// since nobody here can know any more.
//
// It takes as long as the other server lets it, and ctx is what bounds that. IT WAITS FOR THE
// READER AS WELL, and so does [Server.Close], so a Read that waits has to end with ctx.
func (s *Server) Deliver(ctx context.Context, c *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
	return s.visit(ctx, c, visit{Name: d.Name, From: d.From, To: d.To, Plain: d.Plain}, d.Message)
}

// Greet says hello to the server at the other end of c, which it closes, and leaves
// ([smtptalk.Greet]). An error is about this machine, or [smtptalk.ErrUnfit]: name is no host's.
func (s *Server) Greet(ctx context.Context, c *net.TCPConn, name string) (smtptalk.Result, error) {
	return s.visit(ctx, c, visit{Name: name, Greet: true}, nil)
}

func (s *Server) visit(ctx context.Context, c *net.TCPConn, to visit, email io.Reader) (smtptalk.Result, error) {
	defer func() { _ = c.Close() }() // also where the process never had it
	if email == nil && !to.Greet {
		return smtptalk.Result{}, errUnfit
	}
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return smtptalk.Result{}, err
	}
	defer leave()
	v := visiting{to: to, email: email}
	_, err = s.run(ctx, order{Job: JobDeliver, Visit: to}, nil, c, v.hear)
	switch {
	case err == nil:
		return v.result, nil
	case v.gone && !errors.Is(err, smtptalk.ErrUnfit):
		return smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}, nil
	}
	return smtptalk.Result{}, err
}

// visiting is the engine's side of a visit.
type visiting struct {
	to    visit
	email io.Reader

	wanted bool // the process has asked for the email
	gone   bool // it has all of it, and so may the other server
	result smtptalk.Result
}

func (v *visiting) hear(ctx context.Context, ch *walled.Channel) error {
	for {
		var said delivering
		err := ch.Receive(ctx, &said)
		if errors.Is(err, io.EOF) && !v.wanted {
			// The other server had reset the connection before anybody could use it, and
			// then there is no job ([walled.Job]).
			v.result = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting}
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case said == delivering{Wants: true} && !v.wanted && !v.to.Greet:
			v.wanted = true
			gave := give(ctx, ch, v.email)
			if v.gone = gave == nil; !v.gone && !isGone(gave) {
				return gave
			}
			// A process that takes no more of it has a result: the other server broke off.
		case said == delivering{Unfit: true} && v.to.Greet:
			return errNoName
		case said == delivering{Unfit: true}:
			return errUnfit
		case said == delivering{Result: said.Result} && v.can(said.Result):
			v.result = *said.Result
			return nil
		default:
			return lie("it said what no visit comes to")
		}
	}
}

// can is whether r is a result that there can be by now.
func (v *visiting) can(r *smtptalk.Result) bool {
	switch {
	case r == nil || !r.Valid(), (v.to.Plain || v.to.Greet) && (r.Encrypted || r.EncryptionFailed):
		return false
	case v.to.Greet:
		return r.Step == smtptalk.StepGreeting || r.Step == smtptalk.StepHello
	case r.Step != smtptalk.StepMessage:
		return !v.wanted && r.Outcome != smtptalk.Greeted
	}
	// What the other server says of the email, and that it says nothing, comes behind its end.
	return v.gone || v.wanted && r.Outcome == smtptalk.Later && r.Code == 0
}

// errCut is that an email did not come whole.
var errCut = errors.New("the email was cut on its way here")

// deliver is a visit inside its process.
func deliver(ctx context.Context, ch *walled.Channel, conn *net.TCPConn, to visit) {
	var r smtptalk.Result
	var err error
	if to.Greet {
		r, err = smtptalk.Greet(ctx, conn, to.Name)
	} else {
		from, into := io.Pipe()
		r, err = smtptalk.Deliver(ctx, conn, smtptalk.Delivery{Name: to.Name, From: to.From, To: to.To, Plain: to.Plain,
			Message: wanted{from, sync.OnceFunc(func() {
				go func() {
					bad := ch.Send(ctx, delivering{Wants: true})
					if bad == nil {
						_, bad = ch.ReceiveStream(ctx, into, math.MaxInt64)
					}
					if bad != nil {
						bad = errCut // and never io.EOF, which would send half an email as a whole one
					}
					_ = into.CloseWithError(bad)
				}()
			})}})
		_ = from.Close() // where the other server broke off, more of it may be on its way
	}
	if err != nil {
		_ = ch.Send(ctx, delivering{Unfit: true})
		return
	}
	_ = ch.Send(ctx, delivering{Result: &r})
}

// wanted is an email that is asked for with its first read, which comes once the other server
// has agreed to take it.
type wanted struct {
	io.Reader
	ask func()
}

func (w wanted) Read(p []byte) (int, error) {
	w.ask()
	return w.Reader.Read(p)
}
