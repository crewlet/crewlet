package host

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/sandbox"
)

var log = logging.Get("module.host")

// Program is a module's program, as whoever installed the module names it.
type Program struct {
	// Module is the module's name.
	Module string

	// SHA256 is the digest of the program's file, in lower-case hex. It is what
	// this node keeps the file under, and what it runs or nothing.
	SHA256 string

	// Protocol is the version of the protocol the program speaks
	// ([protocol.Version]).
	Protocol int

	// Open opens the file, where this node does not have it yet. Reading it ends
	// with ctx.
	Open func(ctx context.Context) (io.ReadCloser, error)
}

// isDigest is whether s is a SHA-256 in lower-case hex, which is what makes it a
// folder's name here.
func isDigest(s string) bool {
	return len(s) == hex.EncodedLen(sha256.Size) && strings.Trim(s, "0123456789abcdef") == ""
}

func (p Program) check() error {
	switch {
	case p.Module == "" || p.Open == nil:
		return errors.New("host: a program needs its module's name and a way to open its file")
	case !isDigest(p.SHA256):
		return fmt.Errorf("host: %s's program has the digest %q, want 64 hex digits", p.Module, p.SHA256)
	case p.Protocol != protocol.Version:
		return &RunError{Module: p.Module, Reason: Unloadable, Why: fmt.Sprintf(
			"it speaks version %d of the protocol, and this engine speaks version %d", p.Protocol, protocol.Version)}
	}
	return nil
}

// Reason says why a run has no answer.
type Reason string

// The reasons. All but [Lost] and [NotReady] are the program's doing, and it would do the
// same again.
const (
	// Failed is a program that said it has no answer.
	Failed Reason = "failed"
	// Crashed is one that ended without a word.
	Crashed Reason = "crashed"
	// TooSlow is one that took more than its time.
	TooSlow Reason = "too_slow"
	// Broke is one that did not keep to the protocol.
	Broke Reason = "broke_protocol"
	// Unloadable is one this node cannot compile or load.
	Unloadable Reason = "unloadable"
	// Lost is a run whose process ended under it: another run's doing, or
	// something outside.
	Lost Reason = "lost"
	// NotReady is one that had not begun as its caller stopped waiting for it: it was
	// still being compiled, or others had what this node keeps for programs.
	NotReady Reason = "not_ready"
)

// Reasons are all of them.
var Reasons = []Reason{Failed, Crashed, TooSlow, Broke, Unloadable, Lost, NotReady}

// Valid is whether r is one of them.
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// RunError is a run that has no answer. What it had asked for by then is done.
type RunError struct {
	Module string
	Reason Reason

	// Why says what happened, and Said is what the program wrote to its standard
	// error. The program's own words may be in both.
	Why  string `untrusted:"fence"`
	Said string `untrusted:"fence"`

	// Err is why the caller of one that is [NotReady], or is given up as [TooSlow] by its
	// asker, waits no longer: its context's.
	Err error
}

// Unwrap is why the caller waits no longer, where it doesn't.
func (e *RunError) Unwrap() error { return e.Err }

func (e *RunError) Error() string {
	text := fmt.Sprintf("the program of the module %s has no answer (%s): %s", e.Module, e.Reason, e.Why)
	if e.Said != "" {
		text += "\n" + e.Said
	}
	return text
}

// Unready is whether err is a program's that this node had not begun with as its caller
// stopped waiting. Nothing asked is at fault, and the same works in a moment.
func Unready(err error) bool {
	run, ok := errors.AsType[*RunError](err)
	return ok && run.Reason == NotReady
}

// notReady is a program that a caller stopped waiting for as err says, and why it had to.
func notReady(p Program, err error, why string) *RunError {
	return &RunError{Module: p.Module, Reason: NotReady, Why: why, Err: err}
}

// Why a program is [NotReady], in words that may be shown.
const (
	whyCompiling = "it is still getting ready on this server"
	whyBusy      = "this server is busy with what other integrations asked, and has not begun with it"
)

// ErrClosed is a host that was closed.
var ErrClosed = errors.New("host: the engine is stopping")

// Config is what a host is made of.
type Config struct {
	// Dir is where programs are kept, each in a folder of its own. Empty is
	// beside the engine's native libraries ([nativelib.CacheRoot]).
	Dir string

	// Memory is what its processes may hold at once, the node's line for them
	// (internal/nodebudget), and never less than [MemoryOf] keeps. Zero is the most
	// that keeps.
	Memory int64
}

// Host runs the programs of a node's modules. It is safe for concurrent use.
type Host struct {
	dir     string
	limits  limits
	command func(args []string) *exec.Cmd // starts a worker, a test's where one brings its own

	// stopping is closed once, by Close, and running counts what it waits for.
	stopping chan struct{}
	running  sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	programs map[programID]*installed
	runs     int            // that have their turn
	of       map[string]int // how many of them each module has
	charged  int64          // what of the line is taken
	leaving  int64          // how much of that is a worker's that was told to end
	waiting  []*ticket      // in the order that they have their turn ([Host.join])
	compiles bool           // whether a compile has its turn, which one alone has at a time
	unlocked sync.Once      // says once that a worker runs without a wall
}

// programID names a program.
type programID struct{ module, digest string }

// installed is a program this node has run or prepared.
type installed struct {
	Program

	// prepared is its file and compiled form being put on this node, and anew has
	// the next one begin from nothing.
	prepared *preparation
	anew     bool

	// worker is the process that runs it, nil while none does.
	worker *process

	// holds is what its last worker held once it had loaded the program, zero
	// before the first.
	holds int64

	// runs is how many of them the worker has, and idle ends it once it has had
	// none for a while.
	runs  int
	since time.Time
	idle  *time.Timer
}

// New is a host that has started nothing yet.
func New(c Config) *Host {
	if c.Dir == "" {
		c.Dir = filepath.Join(nativelib.CacheRoot(), "crewlet-modules")
	}
	l := standard
	l.line = max(cmp.Or(c.Memory, mostMemory), leastMemory)
	l.mostCompile = min(l.mostCompile, l.line)
	return &Host{dir: c.Dir, limits: l, command: workerProcess, stopping: make(chan struct{}),
		programs: map[programID]*installed{}, of: map[string]int{}}
}

// workerEnv is all a worker has for an environment, since the engine's holds its secrets.
// The C library would otherwise set 64 MiB of addresses aside for each thread, out of
// those [walled.Hold] leaves a worker.
var workerEnv = []string{"MALLOC_ARENA_MAX=1"}

// workerProcess is this very binary as a worker.
func workerProcess(args []string) *exec.Cmd {
	// NO CONTEXT: a worker outlives the run that starts it, and ends when its host
	// ends it or its input closes.
	cmd := exec.Command(sandbox.SelfExe(), append([]string{WorkerCommand}, args...)...) //nolint:gosec,noctx // this binary
	cmd.Args[0], cmd.Env, cmd.Dir = "crewlet", workerEnv, "/"
	return cmd
}

// Run asks p's program one question and returns its answer. A run without one is a
// [RunError], ctx's own error, [ErrClosed], or this node's error as of [Host.Prepare].
// calls answers what the program asks for meanwhile, and has been let go of when Run
// returns. IT ASKS THIS HOST FOR NO RUN of its own: that would wait for a turn which this
// run, or others like it, keep until calls has answered.
//
// ctx is how long the caller waits in all: for its turn, for the vendor, and for the
// program, which has a time of its own that stands still while it waits for calls.
func (h *Host) Run(ctx context.Context, p Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	for try := 1; ; try++ {
		if err := h.Prepare(ctx, p); err != nil {
			return nil, err
		}
		t := &ticket{program: h.installed(p), turn: make(chan struct{})}
		if err := h.take(ctx, t); err != nil {
			if errors.Is(err, ErrClosed) {
				return nil, err
			}
			return nil, notReady(p, err, whyBusy)
		}
		select {
		case <-t.worker.ready:
		case <-ctx.Done():
			h.leave(t)
			return nil, notReady(p, ctx.Err(), whyCompiling)
		}
		if err := t.worker.failed; err != nil {
			h.leave(t)
			// Any other error is this node's, or its end.
			if unloadable := (*RunError)(nil); !errors.As(err, &unloadable) || !h.forget(t.worker) || try == 3 {
				return nil, err
			}
			continue
		}
		r, err := t.worker.begin(ctx, question, calls, func() { h.leave(t) })
		if err != nil {
			return nil, err
		}
		if r != nil {
			return r.wait(ctx)
		}
		// The worker ended before this run reached it.
		h.leave(t)
		if try == 3 {
			return nil, &RunError{Module: p.Module, Reason: Lost, Why: "its process ended before the run began, three times"}
		}
	}
}

// installed is what the host knows of p.
func (h *Host) installed(p Program) *installed {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := programID{p.Module, p.SHA256}
	i := h.programs[id]
	if i == nil {
		i = &installed{Program: p}
		h.programs[id] = i
	}
	return i
}

// Holds is what its processes may take of the node's memory now, zero while none runs.
func (h *Host) Holds() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.charged
}

// Close ends every worker and refuses every later run. It returns once nothing of the
// host's is left.
func (h *Host) Close() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		close(h.stopping)
	}
	for _, i := range h.programs {
		if i.idle != nil {
			i.idle.Stop()
		}
		if i.worker != nil {
			i.worker.end(ErrClosed)
		}
	}
	h.mu.Unlock()
	h.running.Wait()
}

// limits are what a host holds programs to.
type limits struct {
	// runs is how many run at once on the node, and each how many of one module's.
	runs, each int

	// memory is what one run may have, program what a worker is charged while it
	// loads, compile what a compile may map at first and mostCompile once that was too
	// little, spare what a worker may map past what it is charged, and line what all that
	// is charged may come to.
	memory, program, compile, mostCompile, spare, line int64

	// own is the least that a run has of its own time ([limits.ownTime]), and grace what
	// one that is over has for its next call, after that, before its process is ended.
	own, grace time.Duration

	// compilers is how many processors a compile uses at once.
	compilers int

	// idle is how long a worker without a run is kept.
	idle time.Duration

	// loading and compiling bound the two.
	loading, compiling time.Duration

	// again is how long a program that did not compile is not tried again.
	again time.Duration
}

// ownTime is what a run may compute for a caller who waits until ctx ends: a tenth of
// that, so ten minutes of reading have one, and no less than own.
func (l limits) ownTime(ctx context.Context) time.Duration {
	if ends, bounded := ctx.Deadline(); bounded {
		return max(l.own, (time.Until(ends) / 10).Round(time.Second))
	}
	return l.own
}

// processors is how many a worker uses: one for each run its module may have and one for
// its own work, HOWEVER FEW THE MACHINE HAS. Go's scheduler cannot take one from a program
// between its calls, so with fewer a program that computes would keep the others' input
// from them. The kernel shares out what there is.
func (l limits) processors() int { return l.each + 1 }
