package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

var log = logging.Get("email.mailserver")

// Options is what a [Server] is made of.
type Options struct {
	// Names answers the DNS questions of a proof. Nil is [Names].
	Names mailproof.Resolver
	// Metrics counts the processes and the questions. Nil counts nothing.
	Metrics *metrics.Recorder
}

// atOnce is how many emails are open at the same time, and the rest wait for their turn. Each
// can take 340 MiB of this machine's memory, and a small server has no more to give.
const atOnce = 2

// limit is what a process may take for its job, beside what it took to start
// ([walled.Command]).
type limit struct {
	memory int64
	cpu    time.Duration
}

// limits leave room above what the heaviest email takes, since one that takes more is refused
// for good. Measured by BenchmarkRoom, with every email of 25 MB: a proof took 321 MiB and 1.4
// seconds at most, a reading 258 MiB and 3.5. The time is three times that, which is by how
// much it grew for the same email while others kept the processors of its machine busy.
//
// A delivery took 1 MiB and 0.4 seconds. What it may have is two more of the pieces of 64 MiB
// that Go's heap comes in, and the stacks of its threads, at 8 MiB each.
var limits = map[Job]limit{
	JobProof:   {memory: 512 << 20, cpu: 10 * time.Second},
	JobReading: {memory: 512 << 20, cpu: 10 * time.Second},
	JobDeliver: {memory: 256 << 20, cpu: 10 * time.Second},
}

// ErrClosed is a server that was closed.
var ErrClosed = errors.New("mailserver: the mail server is closed")

// Server opens emails and carries them to other mail servers, each in a process of its own.
// It is safe for concurrent use.
type Server struct {
	names   mailproof.Resolver
	metrics *metrics.Recorder
	command string        // [WorkerCommand], or a test's own
	limits  map[Job]limit // [limits], or a test's own
	places  chan struct{} // holds one for each email that is open
	lines   lines

	mu     sync.Mutex
	closed bool
	last   int
	calls  map[int]context.CancelCauseFunc // the ones under way
	ended  sync.WaitGroup                  // of them
}

// New is a server that has started nothing yet.
func New(o Options) *Server {
	if o.Names == nil {
		o.Names = Names()
	}
	return &Server{names: o.Names, metrics: o.Metrics, command: WorkerCommand, limits: limits,
		places: make(chan struct{}, atOnce), calls: map[int]context.CancelCauseFunc{}}
}

// Close ends every process with what goes on in it, and refuses every later call. It returns
// once nothing of the server's is left. Its error is always nil.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	for _, end := range s.calls {
		end(ErrClosed)
	}
	s.mu.Unlock()
	s.ended.Wait()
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

// talk is the engine's side of a job, from when its process has begun with it.
type talk func(ctx context.Context, ch *walled.Channel) error

// open has a new process do a job on one email, once there is a place for it. hear is the
// engine's side from when the process has the whole of it.
func (s *Server) open(ctx context.Context, do order, email *os.File, hear talk) error {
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
	select {
	case s.places <- struct{}{}:
		defer func() { <-s.places }()
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	how, err := s.run(ctx, do, nil, func(ctx context.Context, ch *walled.Channel) (err error) {
		// By its places, since the file may be read somewhere else as well.
		if err = give(ctx, ch, io.NewSectionReader(email, 0, do.Size)); err == nil {
			err = hear(ctx, ch)
		}
		return err
	})
	if why := Why(how); why.Valid() {
		return &Broken{Job: do.Job, Why: why}
	}
	return err
}

// run has a new process do a job, with a connection where it needs one, and says how that
// one ended, which it has when run returns.
func (s *Server) run(ctx context.Context, do order, conn *net.TCPConn, hear talk) (outcome, error) {
	began := time.Now()
	err := s.start(ctx, do, conn, hear)
	how, why := judged(ctx, err)
	s.metrics.Add(metrics.EmailWorkerRuns, 1, metrics.Attrs{"job": string(do.Job), "outcome": string(how)})
	switch how {
	case outcomeDone:
		s.metrics.Observe(metrics.EmailWorkerDuration, time.Since(began), metrics.Attrs{"job": string(do.Job)})
		return how, nil
	case outcomeStopped:
		return how, context.Cause(ctx)
	}
	s.tell(do.Job, how, why)
	return how, fmt.Errorf("mailserver: %s: %w", do.Job, err)
}

func (s *Server) start(ctx context.Context, do order, conn *net.TCPConn, hear talk) error {
	may := s.limits[do.Job]
	p, err := walled.Start(ctx, walled.Command{Name: s.command, Memory: may.memory, CPU: may.cpu})
	if err != nil {
		return fmt.Errorf("%w: %w", errNotStarted, err)
	}
	defer func() { _ = p.Close() }()
	ch, err := p.Open(ctx, conn)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotStarted, err)
	}
	if err = ch.Send(ctx, do); err == nil {
		err = hear(ctx, ch)
	}
	if isGone(err) {
		// How it ended is there to be heard.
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

// source is an email as the engine reads it. ONLY [io.EOF] ITSELF IS ITS END. One inside of
// another error is that something else ended, as the connection to whoever may forbid a
// delivery, and the stream would take it for the end of the email all the same. So failed
// keeps what went wrong, and the stream is only told that it is cut.
type source struct {
	io.Reader
	failed error
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err != nil && err != io.EOF { //nolint:errorlint // which is the point
		s.failed = err
		err = errCut
	}
	return n, err
}

var errCut = errors.New("the email was not read to its end")

// isGone is whether err is that a process takes nothing in any more.
func isGone(err error) bool {
	var ours *unread // whose own error may be the same
	return errors.Is(err, io.ErrClosedPipe) && !errors.As(err, &ours)
}
