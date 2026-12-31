package walled

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// terms are what every process is started under. Only this package's cases change them.
type terms struct {
	// must is whether there is no process without Landlock.
	must bool

	// starting is how long a process may take to be ready, which takes a tenth of a
	// second: it is for a machine that is short of everything.
	starting time.Duration

	// settling is how long an end that has begun may take until it is forced: for a
	// job to say its last to whoever it talks with, and for the kernel to clear a
	// process away on such a machine.
	settling time.Duration
}

var standard = terms{must: true, starting: 30 * time.Second, settling: 5 * time.Second}

const (
	// channels is how many a process may have open: twice the 100 connections that Postfix
	// takes at once where nobody says otherwise (default_process_limit), and some to spare
	// for jobs that have none.
	channels = 256

	// descriptors is how many files a process may have open, each of which is memory of
	// the kernel's that no limit of [Hold]'s counts: two for each channel, and as many
	// again for jobs that go on after their channel has closed.
	descriptors = 4 * channels

	// processors is how many a process computes on at once, where the engine has as many:
	// more than one, or a job that computes would hold up all others. Eight streams of 25
	// MB there and back took 147 ms on one, 99 on two, 80 on four and 100 on eight, and
	// each takes a thread with 8 MiB of the process's addresses for its stack.
	processors = 4
)

// environment is all that a process has for one, since the engine's holds its secrets.
// The C library would otherwise set 64 MiB of addresses aside for each thread, out of
// those [Hold] leaves.
var environment = []string{"MALLOC_ARENA_MAX=1"}

// Process is a process behind its walls, as the engine sees it. NOTHING IT SAYS IS
// TRUSTED: what it could not say if it were as it was started ends it.
type Process struct {
	terms
	cmd  *exec.Cmd
	line *Channel // its standard input: once either end closes, it is to end
	said beginning
	cpu  time.Duration // what the kernel ends it after, where it does
	open atomic.Int64  // its channels

	mu  sync.Mutex
	why error // why its engine ended it, nil while it has not

	ending chan struct{} // closed once its line has closed, which begins its end
	done   chan struct{} // closed once it has ended, and err says how
	err    error
}

// Start starts this binary again as c, and returns once the process is behind its walls
// and was seen to be: it has tried to get past them, and was refused at each try. The
// process lives until it is told to end, or ctx is over, which kills it.
//
// The error is [ErrNoLock] where this machine cannot hold it, and [ErrNotHeld] where it
// did not. None is an [EndError], however the process ended: it never had a job.
func Start(ctx context.Context, c Command) (*Process, error) { return standard.start(ctx, c) }

func (on terms) start(ctx context.Context, c Command) (*Process, error) {
	if c.Name == "" || c.Memory <= 0 || c.CPU < 0 {
		return nil, fmt.Errorf("walled: a process needs a name and memory, and cannot have less than no time: %+v", c)
	}
	if err := CanLock(); on.must && err != nil {
		return nil, err
	}
	at, clear, err := lay(ctx)
	if err != nil {
		return nil, err
	}
	defer clear()
	mine, its, err := pair()
	if err != nil {
		return nil, err
	}
	s := settings{memory: c.Memory, cpus: min(processors, runtime.GOMAXPROCS(0))}
	cmd := exec.CommandContext(ctx, sandbox.SelfExe(), append([]string{c.Name}, s.args()...)...) //nolint:gosec // this binary
	p := &Process{terms: on, cmd: cmd, line: newChannel(mine),
		ending: make(chan struct{}), done: make(chan struct{})}
	cmd.Args[0], cmd.Env, cmd.Dir = "crewlet", environment, "/"
	cmd.Stdin, cmd.Stderr, cmd.WaitDelay = its, &p.said, on.settling
	err = cmd.Start()
	_ = its.Close()
	if err != nil {
		_ = mine.Close()
		return nil, fmt.Errorf("starting a process behind walls: %w", err)
	}
	within, cancel := context.WithTimeout(ctx, on.starting)
	defer cancel()
	if err := p.ready(within, c, at); err != nil {
		return nil, fmt.Errorf("starting crewlet %s behind its walls: %w", c.Name, p.unready(ctx, err))
	}
	go p.live(ctx)
	return p, nil
}

// ready waits until the process is behind its walls, looks at them from both sides, and
// holds it to what it may have.
func (p *Process) ready(ctx context.Context, c Command, at targets) error {
	if err := p.line.Send(ctx, at); err != nil {
		return err
	}
	var r report
	if err := p.line.Receive(ctx, &r); err != nil {
		return err
	}
	if r.Failed != "" {
		return errors.New(r.Failed)
	}
	if err := judge(r.Tries, p.must); err != nil {
		return err
	}
	if err := p.look(); err != nil {
		return err
	}
	return p.limit(c)
}

// unready ends a process that did not get ready, and returns why: err, or how it ended where
// err is only that. The process's own words can be in it, as in no other error: it has read
// nobody else's yet.
func (p *Process) unready(ctx context.Context, err error) error {
	_ = p.cmd.Process.Kill()
	end := p.reap(ctx)
	_ = p.line.Close()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("it was not ready within %s", p.starting)
	case errors.Is(err, errSilent), errors.Is(err, errGone):
		if filtered := Filtered(p.cmd.ProcessState); filtered != nil {
			return filtered
		}
		first, _, _ := strings.Cut(p.said.String(), "\n")
		// %v, since an [EndError] is taken for a job's.
		return fmt.Errorf("it ended before it was ready: %v: %q", end, first) //nolint:errorlint // on purpose
	}
	return err
}

// look checks from outside that every thread of the process is behind a filter which this
// engine is not behind, has none of root's rights and can gain no privilege.
func (p *Process) look() error {
	own, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	all, err := filepath.Glob("/proc/" + strconv.Itoa(p.cmd.Process.Pid) + "/task/*/status")
	if err != nil {
		return err
	}
	seen := 0
	for _, path := range all {
		thread, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH) {
			continue // it has ended since
		}
		if err != nil {
			return err
		}
		if !held(thread, own) {
			return notHeld("a thread of it is behind no filter")
		}
		if entitled(thread) {
			return notHeld("a thread of it has rights of root's")
		}
		seen++
	}
	if seen == 0 {
		return notHeld("it has no thread to look at")
	}
	return nil
}

// held is whether the thread with one status is behind a filter that the engine, whose own
// is the other, is not behind, and can gain no privilege that would free it of that.
func held(thread, own []byte) bool {
	const filters = 2 // what decides the calls of a thread
	if of(thread, "Seccomp") != filters || of(thread, "NoNewPrivs") != 1 {
		return false
	}
	// Linux counts them from 5.9 on, and says nothing before that.
	was := of(own, "Seccomp_filters")
	return was < 0 || of(thread, "Seccomp_filters") > was
}

// entitled is whether the thread with that status has a right of root's, in any of its sets but
// the one that bounds what it could be given (CapBnd). The kernel writes them in hexadecimal, of
// which none but an empty set is 0 to [of].
func entitled(thread []byte) bool {
	return slices.ContainsFunc([]string{"CapInh", "CapPrm", "CapEff", "CapAmb"}, func(set string) bool { return of(thread, set) != 0 })
}

// of is the number that a status of the kernel's has for name, or -1 where it has none.
func of(status []byte, name string) int {
	_, rest, found := bytes.Cut(status, []byte("\n"+name+":"))
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	n, err := strconv.Atoi(string(bytes.TrimSpace(line)))
	if !found || err != nil {
		return -1
	}
	return n
}

// limit holds the process to its memory, its time and its descriptors, for good.
func (p *Process) limit(c Command) error {
	pid := p.cmd.Process.Pid
	if err := Hold(pid, c.Memory, true); err != nil {
		return err
	}
	if c.CPU > 0 {
		// The kernel counts whole seconds, and what it took to start. At the first of the
		// two it sends a signal that ends the process and says why ([endOnTime]), and a
		// second later one that nobody can pass over.
		seconds := uint64((c.CPU + 2*time.Second - 1) / time.Second)
		if err := unix.Prlimit(pid, unix.RLIMIT_CPU, &unix.Rlimit{Cur: seconds, Max: seconds + 1}, nil); err != nil {
			return fmt.Errorf("holding process %d to its time of computing: %w", pid, err)
		}
		p.cpu = time.Duration(seconds) * time.Second //nolint:gosec // it was one a moment ago
	}
	var was unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_NOFILE, nil, &was); err != nil {
		return fmt.Errorf("reading how many files process %d may open: %w", pid, err)
	}
	most := min(descriptors, was.Max)
	if err := unix.Prlimit(pid, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: most, Max: most}, nil); err != nil {
		return fmt.Errorf("holding process %d to %d open files: %w", pid, most, err)
	}
	return nil
}

// live is the process's life from when it is ready.
func (p *Process) live(ctx context.Context) {
	// It has nothing more to say here, so this waits until its end closes.
	if n, _ := p.line.sock.Read(make([]byte, 1)); n > 0 {
		p.end(&EndError{Reason: BrokeRules, Why: "it spoke where nothing was asked of it"})
	}
	close(p.ending)
	p.err = p.reap(ctx)
	close(p.done)
	_ = p.line.Close()
}

// end ends the process for the reason why. The first is the one that is told.
func (p *Process) end(why error) {
	p.because(why)
	_ = p.cmd.Process.Kill()
}

func (p *Process) because(why error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.why == nil {
		p.why = why
	}
}

// reap waits for an end that has begun, and returns how the process came to it.
func (p *Process) reap(ctx context.Context) error {
	late := time.AfterFunc(p.settling, func() { p.end(&EndError{Reason: BrokeRules, Why: "it closed its line and went on"}) })
	_ = p.cmd.Wait() // its state says more
	late.Stop()
	p.mu.Lock()
	why := p.why
	p.mu.Unlock()
	if why == nil && ctx.Err() != nil {
		why = ErrStopped
	}
	state, said := p.cmd.ProcessState, p.said.String()
	// A fault of its own is told as that, whatever it was told at the time.
	switch status, _ := state.Sys().(syscall.WaitStatus); {
	case status.Signaled() && (status.Signal() == unix.SIGXCPU || status.Signal() == unix.SIGKILL):
		if why != nil {
			return why
		}
		// The second is the kernel's too for one that passed over the first, which nothing
		// here does but whoever took it over. It has had a second more than that.
		if status.Signal() == unix.SIGXCPU || p.cpu > 0 && state.UserTime()+state.SystemTime() >= p.cpu {
			return &EndError{Reason: OutOfTime}
		}
		return &EndError{Reason: Killed}
	case status.Exited() && status.ExitStatus() == 0:
		if why != nil {
			return why
		}
		return &EndError{Reason: Crashed, Why: "it left without being told to"}
	case strings.HasPrefix(said, "panic: "):
		// First, since what follows can be a stranger's.
		return &EndError{Reason: Crashed, Why: "a Go panic"}
	case strings.Contains(said, noThread):
		return &EndError{Reason: OutOfThreads}
	case OutOfMemory(said):
		return &EndError{Reason: OutOfRoom}
	case strings.HasPrefix(said, "fatal error: "):
		return &EndError{Reason: Crashed, Why: "an error that Go does not go on after"}
	}
	return &EndError{Reason: Crashed, Why: state.String()}
}

// Open begins a job in the process, and is its channel. A connection is the process's own
// from then on, and closed here; where there is an error it is still the caller's.
func (p *Process) Open(ctx context.Context, conn *net.TCPConn) (*Channel, error) {
	if p.open.Add(1) > channels {
		p.open.Add(-1)
		return nil, fmt.Errorf("a process behind walls has %d channels open, which is the most", channels)
	}
	mine, its, err := pair()
	if err == nil {
		err = p.handOver(ctx, its, conn)
		_ = its.Close()
	}
	if err != nil {
		p.open.Add(-1)
		if mine != nil {
			_ = mine.Close()
		}
		if ended := p.Err(); ended != nil {
			return nil, ended
		}
		return nil, p.told(ctx, err)
	}
	if conn != nil {
		_ = conn.Close()
	}
	ch := newChannel(mine).ahead()
	ch.told, ch.last = p.told, func() { p.open.Add(-1) }
	return ch, nil
}

// handOver sends the process its end of a channel, and a connection where there is one, in
// one message.
func (p *Process) handOver(ctx context.Context, its *os.File, conn *net.TCPConn) error {
	if conn == nil {
		return p.send(ctx, int(its.Fd()))
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sent error
	if err := raw.Control(func(fd uintptr) { sent = p.send(ctx, int(its.Fd()), int(fd)) }); err != nil {
		return err
	}
	return sent
}

func (p *Process) send(ctx context.Context, ends ...int) error {
	if err := p.line.out.turn.take(ctx); err != nil {
		return err
	}
	defer p.line.out.turn.give()
	return until(ctx, p.line.sock.SetWriteDeadline, func() error {
		raw, err := p.line.sock.SyscallConn()
		if err != nil {
			return err
		}
		var sent error
		if err := raw.Write(func(line uintptr) bool {
			sent = unix.Sendmsg(int(line), []byte{0}, unix.UnixRights(ends...), nil, unix.MSG_NOSIGNAL)
			return !errors.Is(sent, unix.EAGAIN)
		}); err != nil {
			return err
		}
		if errors.Is(sent, unix.EPIPE) || errors.Is(sent, unix.ECONNRESET) {
			return errSilent
		}
		return sent
	})
}

// told is what the failure of a channel means here. One that says what it could not ends
// its process. One that closes without a word is a process whose end has begun, which this
// waits for a moment to hear, or a job that gave up in the middle of what it sent.
func (p *Process) told(ctx context.Context, err error) error {
	var rule unruly
	switch {
	case errors.As(err, &rule):
		p.end(&EndError{Reason: BrokeRules, Why: string(rule)})
	case errors.Is(err, errSilent):
		late := time.NewTimer(p.settling)
		defer late.Stop()
		select {
		case <-p.ending:
		case <-late.C:
			return io.ErrUnexpectedEOF
		case <-ctx.Done():
			return ctx.Err()
		}
	default:
		return err
	}
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop tells the process to end, and waits until it has. Its jobs are told by their
// contexts, and have five seconds to say so to whoever they talk with. A process with a job
// that goes on after that, or when ctx is over, is killed, and that is the error.
func (p *Process) Stop(ctx context.Context) error {
	p.because(ErrStopped)
	if raw, err := p.line.sock.SyscallConn(); err == nil {
		_ = raw.Control(func(line uintptr) { _ = unix.Shutdown(int(line), unix.SHUT_WR) })
	}
	ctx, cancel := context.WithTimeout(ctx, p.settling)
	defer cancel()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		p.end(ErrStopped)
		<-p.done
		return ctx.Err()
	}
}

// Close ends the process there and then, with all that goes on in it.
func (p *Process) Close() error {
	p.end(ErrStopped)
	<-p.done
	return nil
}

// Done is closed once the process has ended, and [Process.Err] says how.
func (p *Process) Done() <-chan struct{} { return p.done }

// Err is how the process ended: [ErrStopped] where it was told to, else an [EndError], and
// nil while it lives.
func (p *Process) Err() error {
	select {
	case <-p.done:
		return p.err
	default:
		return nil
	}
}

// CanLock is nil where this machine can hold a process that talks, and otherwise the
// [ErrNoLock] that [Start] comes to here.
func CanLock() error {
	_, err := landlockVersion()
	if err != nil {
		return noLandlock(err)
	}
	return nil
}

// noLandlock is [ErrNoLock] for a kernel that answered err when it was asked for its
// Landlock, with what there is to do.
func noLandlock(err error) error {
	why := "something keeps it from this process: " + err.Error()
	switch {
	case errors.Is(err, unix.ENOSYS):
		why = "it needs 5.13 or later, built with it, and in a container a system call filter that knows it"
	case errors.Is(err, unix.EOPNOTSUPP):
		why = "it is built in and not switched on: add landlock to the lsm= list the kernel is started with"
	case errors.Is(err, unix.EPERM):
		why = "a system call filter keeps it from this process, as an old container runtime's does"
	}
	return fmt.Errorf("%w: Linux %s has no Landlock for it: %s", ErrNoLock, release(), why)
}

// notHeld is [ErrNotHeld] for what the process did or may have done, with the kernel, since every
// wall is that one's.
func notHeld(what string) error {
	return fmt.Errorf("%w: %s (Linux %s)", ErrNotHeld, what, release())
}

// release is which Linux this is.
func release() string {
	var is unix.Utsname
	_ = unix.Uname(&is)
	return unix.ByteSliceToString(is.Release[:])
}

// beginning keeps the beginning of what is written to it, and takes no more than [mostSaid]
// in all.
type beginning struct {
	mu   sync.Mutex
	kept []byte
	took int
}

const (
	// mostKept is enough to tell how a Go process ended: its last words begin with the
	// kind of the fault, and the first thing it was at comes four lines on.
	mostKept = 512

	// mostSaid is a crash's account of a few dozen goroutines. What says more is cut
	// off, and is ended by its next word.
	mostSaid = 64 << 10
)

func (b *beginning) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.took += len(p); b.took > mostSaid {
		return 0, errors.New("it said too much")
	}
	b.kept = append(b.kept, p[:min(len(p), mostKept-len(b.kept))]...)
	return len(p), nil
}

func (b *beginning) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.kept)
}
