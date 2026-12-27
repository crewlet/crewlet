package boxrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// Run runs job's child in the box that start runs a command in, helper its end
// there, and says what became of it, as [childrun.Run] does on this machine.
//
// AN ERROR MEANS NO CHILD RAN: a box's end that never came up, a network found
// open ([ErrOpen]), a harness that could not start. Whatever happened to a child
// that did, a box lost under it too, is in the outcome, since by then the run may
// have done something. Nothing of job's is called or read once Run has returned.
//
// ITS CONTEXT'S END ENDS THE CHILD, as there: the box's end is told, gives it the
// grace, and answers with what it printed. One that says nothing within the grace
// and [stopMargin] is given up.
func Run(ctx context.Context, start Exec, helper Helper, job Job) (*Outcome, error) {
	if err := job.check(); err != nil {
		return nil, fmt.Errorf("%s was not started in a box: %w", job.Child.Binary, err)
	}
	message, err := messageOf(&job)
	if err != nil {
		return nil, err
	}
	e := newEngineEnd(ctx, job, message)
	defer e.giveUp(nil)
	endPuts := func() {}
	if job.Puts != nil {
		if e.puts, endPuts = job.Puts.begin(); e.puts == nil {
			return nil, fmt.Errorf("%s was not started in a box: another run has its files", job.Child.Binary)
		}
	}
	defer endPuts()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	out := bufio.NewReader(outR)
	gone := make(chan struct{})
	link := &streams{Reader: out, Writer: inW, close: sync.OnceValue(func() error {
		close(gone)
		return errors.Join(outR.Close(), inW.Close())
	})}
	// NOT THE RUN'S OWN CONTEXT: a run that is stopped is told so over the exec,
	// which outlives it to bring back what the child printed.
	execCtx, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	said, over := &tail{}, make(chan struct{})
	var execErr error
	go func() {
		defer close(over)
		execErr = start(execCtx, Command(Program), inR, outW, said)
		_ = inR.Close()
		_ = outW.Close()
	}()
	srv := &http.Server{
		Handler: e.routes(), Protocols: plainHTTP2(), ErrorLog: stdlog.New(io.Discard, "", 0),
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: maxAtOnce, MaxReceiveBufferPerStream: streamWindow,
			MaxReceiveBufferPerConnection: linkWindow, SendPingTimeout: pingAfter, PingTimeout: pingWithin},
	}
	served := make(chan struct{})
	var unhanded error
	go func() {
		defer close(served)
		if unhanded = handHelper(out, inW, helper); unhanded != nil {
			_ = link.Close()
			return
		}
		_ = srv.Serve(newOneConn(link))
	}()

	lost := e.wait(over, gone)
	if !lost {
		// IT LEAVES BY ITSELF: cut off before it heard that its last word was
		// taken, it would say that it could not give it.
		select {
		case <-over:
		case <-time.After(leaveWithin):
		}
	}
	_ = srv.Close()
	_ = link.Close()
	kill()
	<-over
	<-served
	endPuts()
	e.leave()
	if words := said.String(); words != "" && !lost {
		log.WarnContext(ctx, "harness_box_said", "binary", job.Child.Binary, "said", words)
	}
	if unhanded != nil && !errors.Is(unhanded, io.EOF) && !errors.Is(unhanded, io.ErrClosedPipe) {
		// Not merely that the box was gone, which its own error explains.
		execErr = unhanded
	}
	return e.outcome(lost, execErr, said.String())
}

// handed is what the box's first command says once it has the helper.
const handed = "ready"

// Command is a box's first command: it says what machine it is, takes the helper
// from its stdin, at program, and becomes it. IT IS GIVEN NOTHING MORE UNTIL IT HAS
// SAID THAT IT HAS THE HELPER, since a head may read past the bytes it was asked for.
func Command(program string) []string {
	return []string{"/bin/sh", "-c", `umask 077; { uname -sm 2> /dev/null || ` +
		`{ read -r m < /proc/sys/kernel/arch && echo "Linux $m"; }; } && ` +
		`read -r n && head -c "$n" > "$1" && chmod 700 "$1" && echo ` + handed + ` && exec "$1" -adapter ` + Adapter,
		"sh", program}
}

// handHelper gives the box its end of the run.
func handHelper(from *bufio.Reader, to io.Writer, helper Helper) error {
	uname, err := saidLine(from)
	if err != nil {
		return fmt.Errorf("asking what machine the box is: %w", err)
	}
	program, err := helper(uname)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintln(to, len(program)); err == nil {
		_, err = to.Write(program)
	}
	if err != nil {
		return fmt.Errorf("giving the box its helper: %w", err)
	}
	if got, err := saidLine(from); err != nil || got != handed {
		return fmt.Errorf("the box did not take its helper: %w", errors.Join(err, errors.New("it said "+strconv.Quote(got))))
	}
	return nil
}

// saidLine is one short line of the box's.
func saidLine(from *bufio.Reader) (string, error) {
	line, err := from.ReadSlice('\n')
	return string(bytes.TrimSpace(line)), err
}

func newEngineEnd(ctx context.Context, job Job, message jobMessage) *engineEnd {
	e := &engineEnd{job: job, message: message, handed: make(chan struct{}), ended: make(chan struct{})}
	e.ctx, e.giveUp = context.WithCancelCause(ctx)
	for range job.Copies {
		e.copies = append(e.copies, map[string]int64{})
	}
	return e
}

// engineEnd answers what the box's end asks, for one run.
type engineEnd struct {
	// ctx is the run's, which giveUp ends for a reason of this end's own.
	ctx     context.Context
	giveUp  context.CancelCauseFunc
	job     Job
	message jobMessage

	// handed is closed as the job is given away, from when on a child may have
	// run, and ended once the box said how the run ended.
	handed, ended chan struct{}
	// Each of these is heard once.
	asked, started, lines atomic.Bool

	// copies is how much each file of the job's copies holds, by its name. One
	// change is taken at a time.
	copying sync.Mutex
	copies  []map[string]int64

	// puts is the job's while this run has it, given what the file that the box was
	// last given waits to be told, and putting a question for the next.
	puts    *putRun
	given   chan<- error
	putting atomic.Bool

	mu             sync.Mutex
	open           string
	stdout, stderr []byte
	kept           []byte
	end            *endMessage
	// cut is a file that could not be followed, whether or not the child had
	// ended by then.
	cut *childrun.Cut
	// left is Run on its way out: a question that comes after is refused, and
	// those before it are waited for.
	left    bool
	running sync.WaitGroup
}

// wait is until the box said how the run ended, or is lost: its exec ended or its
// link was given up before it did, or it did not ask for the run, or say how a
// stopped one ended, in time.
func (e *engineEnd) wait(over, gone <-chan struct{}) (lost bool) {
	select {
	case <-e.handed:
	case <-over:
	case <-gone:
	case <-e.ctx.Done():
	case <-time.After(askWithin):
	}
	if !closed(e.handed) {
		return true
	}
	select {
	case <-e.ended:
	case <-over:
	case <-gone:
	case <-e.ctx.Done():
		select {
		case <-e.ended:
		case <-over:
		case <-gone:
		case <-time.After(e.job.Child.Grace + stopMargin):
		}
	}
	return !closed(e.ended)
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// enter counts one question among those [engineEnd.leave] waits for, and is
// false once Run is on its way out.
func (e *engineEnd) enter() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.left {
		e.running.Add(1)
	}
	return !e.left
}

func (e *engineEnd) leave() {
	e.mu.Lock()
	e.left = true
	e.mu.Unlock()
	e.running.Wait()
}

// outcome is what became of the run. lost is a box that went before it said, exec
// how its exec ended, and said its last words.
func (e *engineEnd) outcome(lost bool, exec error, said string) (*Outcome, error) {
	if e.open != "" {
		return nil, fmt.Errorf("%w: %s", ErrOpen, e.open)
	}
	stopped := context.Cause(e.ctx)
	neverRan := lost && !closed(e.handed) || !lost && e.end.NotStarted != ""
	if neverRan && stopped != nil {
		return nil, fmt.Errorf("%s was not started in its box: %w", e.job.Child.Binary, stopped)
	}
	if neverRan && !lost {
		return nil, errors.New(e.end.NotStarted)
	}
	if lost {
		switch {
		case exec == nil:
			exec = errors.New("its command ended")
		case errors.Is(exec, context.Canceled):
			// [Run]'s own, which gave it up.
			exec = errors.New("nothing was heard of it in time")
		}
		if said != "" {
			exec = fmt.Errorf("%w (it said: %s)", exec, said)
		}
	}
	if neverRan {
		return nil, fmt.Errorf("the box did not ask for its run of %s: %w", e.job.Child.Binary, exec)
	}
	out := &Outcome{}
	if lost {
		out.Result = childrun.Result{ExitCode: -1, Grace: e.job.Child.Grace, WaitErr: fmt.Errorf("its box was lost: %w", exec)}
		if e.job.Keep != "" {
			out.Unkept = out.WaitErr.Error()
		}
	} else {
		out.Result = e.end.result(e.job.Child.Grace)
		out.Stdout, out.Stderr = string(e.stdout), string(e.stderr)
		out.Kept, out.Unkept = e.kept, e.end.Unkept
	}
	if out.Cut == nil {
		out.Cut = e.cut
	}
	if out.Cause == nil && (lost || e.end.Stopped || e.cut != nil) {
		out.Cause, out.Overran = stopped, errors.Is(e.ctx.Err(), context.DeadlineExceeded)
	}
	return out, nil
}

// routes is every question of the box's end.
func (e *engineEnd) routes() http.Handler {
	mux := http.NewServeMux()
	for pattern, answer := range map[string]http.HandlerFunc{
		"GET " + pathJob:                e.handJob,
		"GET " + pathTree + "{at}":      e.handTree,
		"GET " + pathStop:               e.holdStop,
		"POST " + pathStarted:           e.takeStarted,
		"POST " + pathLines:             e.takeLines,
		"POST " + pathForward + "{at}":  e.forward,
		"POST " + pathOutput + "{name}": e.takeOutput,
		"POST " + pathCopy + "{at}":     e.takeCopy,
		"POST " + pathPut:               e.handPut,
		"POST " + pathKept:              e.takeKept,
		"POST " + pathEnd:               e.takeEnd,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !e.enter() {
				http.Error(w, "the run is over", http.StatusGone)
				return
			}
			defer e.running.Done()
			answer(w, r)
		})
	}
	return mux
}

// refuseTwice answers a part of the run that was taken already.
func refuseTwice(w http.ResponseWriter) {
	http.Error(w, "it was said already", http.StatusConflict)
}

// handJob gives the box its run, once, and only where its network is closed.
func (e *engineEnd) handJob(w http.ResponseWriter, r *http.Request) {
	if open := r.FormValue(openParam); open != "" {
		e.mu.Lock()
		e.open = open
		e.mu.Unlock()
		http.Error(w, ErrOpen.Error(), http.StatusForbidden)
		return
	}
	if !e.asked.CompareAndSwap(false, true) {
		refuseTwice(w)
		return
	}
	close(e.handed)
	_ = json.NewEncoder(w).Encode(&e.message)
}

func (e *engineEnd) handTree(w http.ResponseWriter, r *http.Request) {
	if at, ok := place(w, r, len(e.job.Trees)); ok {
		_, _ = w.Write(e.job.Trees[at].Archive)
	}
}

func (e *engineEnd) holdStop(w http.ResponseWriter, r *http.Request) {
	select {
	case <-e.ctx.Done():
		w.WriteHeader(http.StatusNoContent)
	case <-r.Context().Done():
	}
}

func (e *engineEnd) takeStarted(w http.ResponseWriter, _ *http.Request) {
	if e.job.Child.Started != nil && e.started.CompareAndSwap(false, true) {
		e.job.Child.Started()
	}
	w.WriteHeader(http.StatusNoContent)
}

// takeLines hands on each line as it comes. Once, since a line's reader is
// called by one goroutine. A slow one holds the box's end back, which then ends
// a child that is too far ahead of it, as here.
func (e *engineEnd) takeLines(w http.ResponseWriter, r *http.Request) {
	if !e.lines.CompareAndSwap(false, true) {
		refuseTwice(w)
		return
	}
	of := map[byte]func(string){stdoutLine: e.job.Child.Out.OnLine, stderrLine: e.job.Child.Err.OnLine}
	if err := eachLine(r.Body, func(stream byte, line string) {
		if on := of[stream]; on != nil {
			on(line)
		}
	}); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// forward carries one connection of the child's.
func (e *engineEnd) forward(w http.ResponseWriter, r *http.Request) {
	at, ok := place(w, r, len(e.job.Forward))
	if !ok {
		return
	}
	to := e.job.Forward[at].To
	conn, err := (&net.Dialer{}).DialContext(r.Context(), to.Network, to.Address)
	if err != nil {
		http.Error(w, "nothing listens there", http.StatusBadGateway)
		return
	}
	defer func() { _ = conn.Close() }()
	// The link's end reaches a connection that nobody closes.
	defer context.AfterFunc(r.Context(), func() { _ = conn.Close() })()
	answer := http.NewResponseController(w)
	w.WriteHeader(http.StatusOK)
	if answer.Flush() != nil {
		return
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		_, _ = io.Copy(conn, r.Body)
		closeWrite(conn)
	}()
	_, _ = io.Copy(flushing{w: w, flush: answer.Flush}, conn)
	// It has said all it will, so what is still being sent there goes nowhere.
	_ = conn.Close()
	_ = r.Body.Close()
	<-sent
}

// flushing writes each piece as it comes, where a response is held back until
// something flushes it.
type flushing struct {
	w     io.Writer
	flush func() error
}

func (f flushing) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if err == nil {
		err = f.flush()
	}
	return n, err
}

func (e *engineEnd) takeOutput(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("name") {
	case "stdout":
		e.take(w, r, childrun.MaxOutput, &e.stdout)
	case "stderr":
		e.take(w, r, childrun.MaxOutput, &e.stderr)
	default:
		http.NotFound(w, r)
	}
}

func (e *engineEnd) takeKept(w http.ResponseWriter, r *http.Request) {
	if e.job.Keep == "" {
		http.NotFound(w, r)
		return
	}
	e.take(w, r, maxPacked(e.job.KeepBytes), &e.kept)
}

// take reads one part of what the child left into to, once and at most limit
// bytes.
func (e *engineEnd) take(w http.ResponseWriter, r *http.Request, limit int64, to *[]byte) {
	part, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if *to != nil || e.end != nil {
		refuseTwice(w)
		return
	}
	*to = part
	w.WriteHeader(http.StatusNoContent)
}

func (e *engineEnd) takeEnd(w http.ResponseWriter, r *http.Request) {
	end := &endMessage{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnd)).Decode(end); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.end != nil {
		refuseTwice(w)
		return
	}
	e.end = end
	close(e.ended)
	w.WriteHeader(http.StatusNoContent)
}

// maxEnd bounds how a run ended, of which an error's words are the longest part.
const maxEnd = 1 << 20

// place is the number a question names, of n.
func place(w http.ResponseWriter, r *http.Request, n int) (int, bool) {
	at, err := strconv.Atoi(r.PathValue("at"))
	if err != nil || at < 0 || at >= n {
		http.NotFound(w, r)
		return 0, false
	}
	return at, true
}

// oneConn is a listener that has one connection to give.
type oneConn struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newOneConn(conn net.Conn) *oneConn {
	l := &oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
	l.conn <- conn
	return l
}

func (l *oneConn) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conn:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return execAddr{} }

// maxSaid is how much is kept of what the box's end wrote on stderr, its last
// words, which are what says why it went.
const maxSaid = 2 << 10

// tail keeps the last [maxSaid] bytes of what is written to it.
type tail struct {
	mu   sync.Mutex
	last []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = append(t.last, b...)
	if over := len(t.last) - maxSaid; over > 0 {
		t.last = bytes.Clone(t.last[over:])
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(bytes.TrimSpace(bytes.ToValidUTF8(t.last, nil)))
}
