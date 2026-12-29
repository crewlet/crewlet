package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

var log = logging.Get("email.mailserver")

// Options is what a [Server] is made of.
type Options struct {
	// Names answers the DNS questions of a proof, held to what [Names] says of names and of
	// errors. Nil is [Names] itself.
	Names mailproof.Resolver
	// Name is the host name by which this server answers whoever connects
	// (`email.server_name`), as the company's settings have it now. [Server.Serve] needs it.
	Name func() string
	// Folder is where the texts of emails lie on their way in, which has to be on a disk: the
	// one of the engine's store. [Server.Keep] and [Server.Serve] need it.
	Folder string
	// Metrics counts the processes and the questions. Nil counts nothing.
	Metrics *metrics.Recorder
	// NotHeld is told each time that a process got past a wall as it tried, whose error is
	// [walled.ErrNotHeld]: this machine may open no more emails until a trial ([Server.Try]) shows
	// that its walls hold. It isn't told of a trial, whose caller has the error, and must not wait.
	NotHeld func(error)
}

// atOnce is how many emails are worked on at the same time, and the rest wait for their turn.
// The heaviest that are known take 320 MiB of this machine's memory each, and one may take 540
// ([limits]), so a small server has no more to give.
const atOnce = 2

// mostResting is how long the emails may be together whose proofs wait for the DNS without a
// place: four of the longest, or any number of short ones. Such a process holds its email and
// some 10 MiB, for a stranger as long as his DNS servers say nothing. One for which there is no
// room keeps its place while it waits.
const mostResting = 4 * mailread.MaxMessage

// limit is what a process may take for its job, beside what it took to start
// ([walled.Command]).
type limit struct {
	memory int64
	cpu    time.Duration
}

// limits leave room above what the heaviest email takes, since one that takes more is refused
// for good. Measured by BenchmarkRoom, with every email of 25 MB: a proof took 321 MiB and 2.6
// seconds at most, a reading 257 MiB and 4.1. The memory is three more of the pieces of 64 MiB
// that Go's heap comes in. The time is more than twice as long, since a slower machine, or one
// that others keep busier, computes longer over the same email.
//
// A delivery took 8 MiB and 0.4 seconds. What it may have is two of those pieces beside its
// own, and the stacks of its threads, at 8 MiB each. Its time is the others': what it computes
// over is our own email, so only somebody who got in needs more.
//
// Two hundred talks that stop in the handshake took 130 MiB, the most that talks took. That is two
// of those pieces, and they may have two more. Their time has no limit, since their process lives as
// long as its engine.
var limits = map[Job]limit{
	JobProof:   {memory: 512 << 20, cpu: 10 * time.Second},
	JobReading: {memory: 512 << 20, cpu: 10 * time.Second},
	JobDeliver: {memory: 256 << 20, cpu: 10 * time.Second},
	JobTalk:    {memory: 256 << 20},
}

// ErrClosed is a server that was closed.
var ErrClosed = errors.New("mailserver: the mail server is closed")

// Server takes emails, opens them, and carries them to other mail servers, all of it in
// processes of its own. It is safe for concurrent use.
type Server struct {
	names   mailproof.Resolver
	metrics *metrics.Recorder
	command string        // [WorkerCommand], or a test's own
	limits  map[Job]limit // [limits], or a test's own
	places  chan struct{} // holds one for each email that is worked on
	resting atomic.Int64  // the bytes of the ones whose proofs wait for the DNS
	lines   lines
	notHeld func(error)   // [Options].NotHeld
	name    func() string // [Options].Name
	texts   texts
	talker  talker

	mu     sync.Mutex
	closed bool
	last   int
	calls  map[int]context.CancelCauseFunc // the ones under way
	ended  sync.WaitGroup                  // of them
}

// New is a server that has started nothing yet.
func New(o Options) *Server {
	asked := Names()
	if o.Names != nil {
		asked = names{o.Names}
	}
	return &Server{names: asked, metrics: o.Metrics, command: WorkerCommand, limits: limits,
		places: make(chan struct{}, atOnce), calls: map[int]context.CancelCauseFunc{}, name: o.Name, notHeld: o.NotHeld,
		texts: texts{folder: o.Folder, volume: machine.StatVolume, most: mostTexts, each: textsOfNetwork, free: staysFree}}
}

// Close ends every process with what goes on in it, and refuses every later call. Each talk says
// goodbye first, for which its process has six seconds ([smtptalk.MaxGoodbye]) beside what its
// door still takes for an answer. It returns once nothing of the server's is left, and so not
// before the reader of each email that was on its way has come back: whoever closes a server ends
// the contexts of its calls first. Its error is always nil.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	for _, end := range s.calls {
		end(ErrClosed)
	}
	s.mu.Unlock()
	s.ended.Wait()
	s.talker.close()
	s.lines.rest()
	return nil
}

// enter begins a call. Its context is over with the caller's, or once the server closes,
// which waits for leave.
func (s *Server) enter(ctx context.Context) (_ context.Context, leave func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, ErrClosed
	}
	ctx, end := context.WithCancelCause(ctx)
	s.last++
	call := s.last
	s.calls[call] = end
	s.ended.Add(1)
	return ctx, func() {
		end(nil)
		s.mu.Lock()
		delete(s.calls, call)
		s.mu.Unlock()
		s.ended.Done()
	}, nil
}

// hearing is the engine's side of a job, from when its process has what that is about.
type hearing func(ctx context.Context, ch *walled.Channel) error

// place is one of a server's [atOnce], for a call that works on an email.
type place struct {
	s    *Server
	size int64 // of the email
	has  bool
}

// take waits for one, for as long as ctx lasts.
func (p *place) take(ctx context.Context) error {
	select {
	case p.s.places <- struct{}{}:
		p.has = true
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (p *place) give() {
	if p.has {
		p.has = false
		<-p.s.places
	}
}

// rest lets another email have the place for as long as wait takes, and then takes one again.
// WHOEVER WRITES AN EMAIL CHOOSES HOW LONG ITS PROOF WAITS FOR THE DNS: two such emails, of a
// hundred bytes each, would else be enough to keep every other one waiting.
func (p *place) rest(ctx context.Context, wait func() error) error {
	defer p.s.resting.Add(-p.size)
	if p.s.resting.Add(p.size) > mostResting {
		return wait()
	}
	p.give()
	if err := wait(); err != nil {
		return err
	}
	return p.take(ctx)
}

// open has a new process do a job on one email, once there is a place for it.
func (s *Server) open(ctx context.Context, do order, email *os.File, at *place, hear hearing) error {
	is, err := email.Stat()
	if err != nil {
		return fmt.Errorf("mailserver: looking how long an email is: %w", err)
	}
	do.Size = is.Size()
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return err
	}
	defer leave()
	at.s, at.size = s, do.Size
	if err = at.take(ctx); err != nil {
		return err
	}
	defer at.give()
	// By its places, since the file may be read somewhere else as well.
	how, err := s.run(ctx, do, io.NewSectionReader(email, 0, do.Size), nil, hear)
	if why := Why(how); why.Valid() {
		return &Broken{Job: do.Job, Why: why}
	}
	return err
}

// run has a new process do a job, and says how that one ended, which it has when run returns.
// The process first has the email whole where there is one to open, or the connection.
func (s *Server) run(ctx context.Context, do order, email io.Reader, conn *net.TCPConn, hear hearing) (outcome, error) {
	began := time.Now()
	err := s.start(ctx, do, email, conn, hear)
	how := s.over(ctx, do.Job, err)
	switch how {
	case outcomeDone:
		s.metrics.Observe(metrics.EmailWorkerDuration, time.Since(began), metrics.Attrs{"job": string(do.Job)})
		return how, nil
	case outcomeStopped:
		return how, context.Cause(ctx)
	}
	return how, fmt.Errorf("mailserver: %s: %w", do.Job, err)
}

// over counts how a process ended whose work came to err, and tells whoever has to know.
func (s *Server) over(ctx context.Context, job Job, err error) outcome {
	how, why := judged(ctx, err)
	s.metrics.Add(metrics.EmailWorkerRuns, 1, metrics.Attrs{"job": string(job), "outcome": string(how)})
	s.tell(event{job, how}, why)
	if how == outcomeNotHeld && s.notHeld != nil {
		s.notHeld(err)
	}
	return how
}

func (s *Server) start(ctx context.Context, do order, email io.Reader, conn *net.TCPConn, hear hearing) (err error) {
	has := false // the process its order, and the email whole
	defer func() {
		if err != nil && !has {
			// NOBODY LOOKS AT AN EMAIL BEFORE IT IS THERE WHOLE, so it did not end this process.
			err = fmt.Errorf("%w: %w", errNotStarted, err)
		}
	}()
	may := s.limits[do.Job]
	p, err := walled.Start(ctx, walled.Command{Name: s.command, Memory: may.memory, CPU: may.cpu})
	if err != nil {
		return err
	}
	defer func() { _ = p.Close() }()
	ch, err := p.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer func() { _ = ch.Close() }()
	if err = ch.Send(ctx, do); err == nil && email != nil {
		err = give(ctx, ch, email)
	}
	if err == nil {
		has = true
		err = hear(ctx, ch)
	}
	return heard(ctx, ch, err)
}

// heard is err, or how the process ended where err is only that it takes nothing in any more.
func heard(ctx context.Context, ch *walled.Channel, err error) error {
	if isGone(err) {
		if err = ch.Receive(ctx, new(struct{})); err == nil {
			err = lie("it spoke before it was asked")
		}
	}
	return err
}

// give sends a process an email. Where the engine itself cannot read that to its end the
// error is an [unread].
func give(ctx context.Context, ch *walled.Channel, email io.Reader) error {
	from := source{Reader: email}
	_, err := ch.SendStream(ctx, &from)
	if from.failed != nil {
		return &unread{from.failed}
	}
	return err
}

// source is an email as the engine reads it. It keeps what went wrong there, since that can be
// the very error that a process which has gone brings about.
type source struct {
	io.Reader
	failed error
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err != nil && err != io.EOF { //nolint:errorlint // inside another error it is that something else ended
		s.failed = err
	}
	return n, err
}

// isGone is whether err is that a process takes nothing in any more.
func isGone(err error) bool {
	var ours *unread // whose own error may be the same
	return errors.Is(err, io.ErrClosedPipe) && !errors.As(err, &ours)
}
