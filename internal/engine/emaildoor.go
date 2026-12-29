package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// WHERE OTHER MAIL SERVERS COME IN: the port that this server takes the agents' email at, and
// where the parts of email meet. The door says who may come and what becomes of an email
// (internal/email/door), walled-off processes hold each talk and open what it brings
// (internal/email/mailserver), the checks ask two models (emailchecks.go), and the book keeps
// it (internal/emaildomain). Nothing here reads a word of what a stranger sent.
//
// THE PORT IS OPEN ONLY WHILE THIS SERVER'S TESTS HAVE THE DOOR OPEN (emailtests.go), and shut in
// the moment that this ends. No email is lost by that: the other server keeps it and comes again,
// for days.

// emailEntrance is this server's port for email.
type emailEntrance struct {
	// mu is held while the port is opened or shut, so that its test never finds the port taken by
	// this very server.
	mu sync.Mutex
	at *emailListener // nil while the port is shut
}

// emailListener is the port while it is open, and the door behind it.
type emailListener struct {
	socket *net.TCPListener
	door   *door.Door
	shut   chan struct{} // closed with the socket
	over   chan struct{} // closed once it takes nobody any more
	lines  atomic.Int32  // how many load balancers are waited for to say whom they bring

	mu      sync.Mutex
	leaving bool
	// talks are with whoever came while this server took email, and refusals with whoever came
	// after that.
	talks, refusals sync.WaitGroup
}

// How long the port rests after it could not take a connection: from firstAcceptWait, twice as long each
// time and mostAcceptWait at most, as a server of net/http does. Most often one client left while it
// waited in the kernel's line, and the next is there already. Where this process has no descriptor left,
// whoever comes waits in that line, which other mail servers do for minutes.
const (
	firstAcceptWait = 5 * time.Millisecond
	mostAcceptWait  = time.Second
)

// emailDoorWorker is the worker that has the port open.
func (e *Engine) emailDoorWorker() emailWorker {
	return emailWorker{name: "door", need: emailNeedsOpen, run: e.openEmailPort,
		stop: func(ctx context.Context) {
			if e.emailDoorOpen() { // so email is off, which the worker of no test has heard yet
				e.forgetEmailTests(ctx)
			}
			e.leaveEmailPort()
		}}
}

// openEmailPort opens the port with a new door behind it, unless it is open. One that can't be
// opened is a no of its test, which shuts the door.
func (e *Engine) openEmailPort(ctx, _ context.Context) error {
	p := &e.email.entrance
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at != nil {
		select {
		case <-p.at.over: // It broke off, and the log says how.
			e.takeEmailAt(ctx, p.at)
		default:
		}
		return nil
	}
	book, err := e.allEmails()
	if err != nil {
		return err
	}
	socket, err := e.listenForEmail(ctx)
	if err != nil {
		if ctx.Err() == nil { // else email went off meanwhile
			e.foundEmailTest(ctx, emailPortTest, e.portShut(err))
		}
		return nil
	}
	p.at = &emailListener{socket: socket, shut: make(chan struct{}), door: door.New(e.emailDoorOptions(book))}
	log.InfoContext(ctx, "email_port_opened", "address", socket.Addr().String())
	e.takeEmailAt(ctx, p.at)
	return nil
}

// emailDoorOptions is what the door of this server is made of, with the company's book.
func (e *Engine) emailDoorOptions(book door.Book) door.Options {
	return door.Options{
		Mail: e.emailProcesses(), Checks: emailChecker{e: e}, Company: newEmailWho(e), Book: book,
		Domain:  func() string { return e.emailSettings().Domain },
		Contact: func() string { return e.emailSettings().Contact },
		Broken:  func(err error) bool { return errors.As(err, new(*mailserver.Broken)) },
		Count:   e.countEmailAtDoor,
	}
}

// listenForEmail opens the port, for whoever holds [emailEntrance].mu.
func (e *Engine) listenForEmail(ctx context.Context) (*net.TCPListener, error) {
	return e.emailOutside().listen(ctx, e.boot.Mail.Address())
}

// listenAt is [emailWorld.listen] on this machine.
func listenAt(ctx context.Context, address string) (*net.TCPListener, error) {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return l.(*net.TCPListener), nil //nolint:errcheck,forcetypeassert // what net has for "tcp"
}

// clientOf is [emailWorld.client] on this machine: the address at the other end.
func clientOf(conn *net.TCPConn) netip.Addr {
	if at, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return at.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
}

// takeEmailAt has l take whoever comes, until its socket is closed. Each has a talk of its own, which
// is told to end with ctx.
func (e *Engine) takeEmailAt(ctx context.Context, l *emailListener) {
	over := make(chan struct{})
	l.over = over
	go func() {
		defer close(over)
		_ = e.emailStep(ctx, "door", func(ctx context.Context) error {
			l.take(ctx, l.socket.AcceptTCP, func(conn *net.TCPConn) { e.talkOfEmail(ctx, l, conn) })
			return nil
		})
	}()
}

// take hands each connection that accept gives to talk, on a goroutine of its own. HOW MANY THERE ARE AT
// ONCE THE DOOR SAYS, which turns the others away in one line.
func (l *emailListener) take(ctx context.Context, accept func() (*net.TCPConn, error), talk func(*net.TCPConn)) {
	failing, failed := "", 0
	for {
		conn, err := accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		failing = sayFailing(ctx, failing, err, "email_accept_failing", "email_accept_passing",
			"this server can't take connections at its port for email; it tries again at once, and other mail servers wait")
		if err == nil {
			failed = 0
			l.begin(func() { talk(conn) })
			continue
		}
		failed++
		select {
		case <-time.After(backoff.Doubling(failed, firstAcceptWait, mostAcceptWait)):
		case <-l.shut:
		}
	}
}

// begin runs a talk beside the port.
func (l *emailListener) begin(talk func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.leaving {
		l.refusals.Go(talk)
		return
	}
	l.talks.Go(talk)
}

// isLeaving is whether whoever comes now comes too late.
func (l *emailListener) isLeaving() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.leaving
}

// talkOfEmail has the door answer whoever is at the other end of conn, over a process that holds the
// talk. NOBODY MEETS SILENCE: whoever can't be served hears 421, which is "later", from [mailserver.Server.Serve].
func (e *Engine) talkOfEmail(ctx context.Context, l *emailListener, conn *net.TCPConn) {
	defer func() { _ = conn.Close() }()
	_ = e.emailStep(ctx, "door", func(ctx context.Context) error {
		l.talk(ctx, func(ctx context.Context, talk *door.Talk) {
			// What whoever runs this machine has to know of an error stands in the log already, and more
			// would be a line for each stranger that hangs up.
			if client, stays := e.clientOfEmail(ctx, l, conn, talk); stays {
				_ = e.emailProcesses().Serve(ctx, conn, client, talk)
			}
		})
		return nil
	})
}

// talk has serve answer somebody who has come. What it runs under is over with ctx, and once the door
// wants the talk to end.
func (l *emailListener) talk(ctx context.Context, serve func(context.Context, *door.Talk)) {
	ctx, hangUp := context.WithCancel(ctx)
	defer hangUp()
	talk := l.door.Talk()
	defer talk.End()
	talk.HangUp = hangUp
	serve(ctx, talk)
}

// emailFull is since when strangers have found no room at this server, nil while they find some or the
// port is shut.
func (e *Engine) emailFull() *door.Full {
	p := &e.email.entrance
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at == nil {
		return nil
	}
	return p.at.door.Full()
}

// leaveEmailPort takes no more email: whoever is in hears goodbye, and no check goes on.
//
// WHILE THE WHOLE NODE GOES DOWN THE PORT STAYS OPEN, as its others do, until it has: whoever comes
// then hears 421, and doesn't have to guess why nobody is there. [Engine.stopEmail] shuts it.
func (e *Engine) leaveEmailPort() {
	p := &e.email.entrance
	p.mu.Lock()
	l := p.at
	p.mu.Unlock()
	if l == nil {
		return
	}
	if !e.ShuttingDown() {
		e.shutEmailPort()
	}
	l.mu.Lock()
	l.leaving = true
	l.mu.Unlock()
	l.door.Close() // so nobody who comes from now on gets in, whatever else is so
	l.talks.Wait()
}

// shutEmailPort shuts the port, if it is open, and comes back once nobody is taken any more.
func (e *Engine) shutEmailPort() {
	p := &e.email.entrance
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at == nil {
		return
	}
	close(p.at.shut)
	_ = p.at.socket.Close()
	<-p.at.over
	p.at.refusals.Wait()
	p.at = nil
	log.Info("email_port_shut")
}

// emailSettings is what the company's settings say of its email now, nothing where there are none.
func (e *Engine) emailSettings() config.Email {
	if c := e.Company(); c != nil && c.Config != nil {
		return c.Config.Email
	}
	return config.Email{}
}

// countEmailAtDoor counts what became of a connection, a message or a recipient.
func (e *Engine) countEmailAtDoor(o door.Outcome) {
	if o.OfConnection() {
		e.email.told.meets(o)
		e.metrics.Add(metrics.EmailConnections, 1, metrics.Attrs{"outcome": string(o)})
		return
	}
	e.metrics.Add(metrics.EmailMessages, 1, metrics.Attrs{"outcome": string(o)})
}
