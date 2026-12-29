// Package childrun runs one child of a harness: started in a process group of
// its own, its output captured, and ended with everything that it started.
//
// EVERY CHILD WRITES ITS STDOUT AND STDERR INTO FILES OF ITS OWN, NEVER A
// PIPE. A pipe is where a harness's answer was lost: Node's pipe writes are
// asynchronous and may be "not written at all if process.exit() is called
// before an asynchronous write completes", while a file write is synchronous
// (OpenCode on Bun cut an answer at the pipe's 64 KiB, never into a file). No
// harness runtime buffers by pipe against file, so a file loses nothing a pipe
// carried and a line reaches it no later. Each stream is a [capture].
//
// [Start] is the one place such a child is built and started, but for the
// operator's terminal commands, which are the harness package's own: their
// output is the CLI's, and nobody reads any of it.
//
// IT KNOWS NOTHING OF A PROVIDER. How long a run may take, what its words mean
// and what a stop was for are the caller's, who ends a run through its
// context; what became of the child is [Result]'s to say.
package childrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/procgroup"
)

var log = logging.Get("llm.harness")

// MaxOutput is how much of one stream of a child the engine answers for; one
// figure, so the room and the bound cannot disagree. It is:
//   - the bound on ONE ANSWER ([OneAnswer]), past which the run is ended: far
//     above any real completion (largest seen under 2 MiB), far below memory
//     pressure at max_concurrent processes, since the end reads it whole;
//   - what a stream READ TO ITS END keeps ([ReadToEnd]); the record is read
//     past it;
//   - the room each file capture is given at its start (a Node runtime drops a
//     short write's count, so a full volume silently loses an answer's tail);
//   - how far a writer may run ahead of the reader (a file, unlike a pipe,
//     does not hold it back).
const MaxOutput = 32 << 20

// Poll is how often every file a child's run is followed through is read once
// its reader has caught up: each of the child's own output captures
// ([Child.read]), and the record file a harness keeps, which the harness
// package follows. It is also the tick of the watcher that bounds the captures
// ([Child.watch]) and of the [Janitor].
//
// A tenth of a second: far under a model request's latency, so a request is
// reported long before its calls need it (the host waits two seconds for a
// call's request record), and a stat and read at that rate cost nothing. On
// every harness probed a line reaches a file within milliseconds of a pipe, so
// this is the one latency the captures add. As the watcher's tick, it bounds how
// far past a bound a runaway writer gets (its rate times this).
const Poll = 100 * time.Millisecond

// endPoll is how often the end is asked once the harness has exited and
// something of its group, or a holder of its output, remains.
//
// The figure and the reason are the sandbox's teardown poll (internal/sandbox's
// exitPollInterval): the answer is usually yes at the first ask, and the
// caller is holding a turn open. Only Claude Code on Node left a group alive
// at the harness's reap (its relay, 1 to 22 ms). Once the leader is reaped, an
// ask is a signal-0 probe and, while the group exists, a scan of the pid
// namespace's stat records, so asking faster buys milliseconds at the price of
// a scan of every process each time.
const endPoll = 20 * time.Millisecond

// readChunk is the most the reader reads of one capture in one call before
// it splits the lines.
//
// At a writer's 1 GB/s the reader makes about a thousand reads a second,
// each under a millisecond, so it keeps up long before the [MaxOutput] a
// writer may run ahead. Memory per stream stays at one chunk plus the line
// being assembled, which the splitter bounds at MaxOutput.
const readChunk = 1 << 20

// Spec is one child: what [Start] needs to build it, capture its output and
// end it.
type Spec struct {
	Binary string
	Args   []string
	Dir    string
	// Env is the child's WHOLE environment. A MISSING ONE IS NOT AN EMPTY ONE:
	// os/exec hands a child whose Env is nil this process's own, the engine's
	// keyring, its Tier A tokens, the org's chat token and every provider key,
	// so a nil one is refused.
	Env []string
	// Stdin is the child's stdin: a reader os/exec copies (through a
	// [promptCopy]), the operator's terminal, or nil for none.
	Stdin io.Reader
	// OutDir is where its file captures are made, and is required, so that
	// they are made nowhere else.
	OutDir string
	// Setting names what an operator sets to move OutDir, for an error.
	Setting string
	// InMemory captures its output in memory on linux, so none of it reaches a
	// disk: for a child handed or printing a credential.
	InMemory bool
	// Merged is one capture for both streams, in the order they were
	// written: the device sign-in.
	Merged bool
	// Foreground is a child with no group of its own, attached to the
	// operator's terminal: the capture-token command. Nothing but its own
	// process is ever signalled.
	Foreground bool
	// Out is stdout's capture (both streams' when Merged), Err stderr's.
	Out, Err Stream
	// Grace is how long a signalled child has, and how long the end waits.
	// Zero is refused rather than read as os/exec's own zero, which is no
	// bound at all.
	Grace time.Duration
	// Started is told by [Run] once the child runs, before it is waited for.
	Started func()
	// Janitor takes a capture still held at the end; nil is the package's own.
	Janitor *Janitor
	// Hooks are the suite's seams; nil is the platform.
	Hooks *Hooks

	// cancel ends the run its output has to end, with the [Cut]: [Run]'s.
	cancel func(error)
}

// Result is what became of a child that ran.
type Result struct {
	// Stdout and Stderr are what each stream keeps; a merged child's output is
	// all in Stdout.
	Stdout, Stderr string
	ExitCode       int

	// Exited reports a child that exited before anything ended its run.
	Exited bool
	// Cause is what had ended the run once the child had exited, nil for
	// nothing: its context's cause, or the [Cut] its output ended it with.
	// Overran reports that its context's own deadline had passed.
	Cause   error
	Overran bool

	// Cut is a run the engine ended over its output: a one-answer stream past
	// [MaxOutput], a stream that ran MaxOutput ahead of the engine's reading,
	// a volume that would not keep the room ahead, or a file that could not be
	// followed. Nil for none. Every reader of a child's output refuses it,
	// first ([Result.Unfinished]).
	Cut *Cut

	// CutLine is a line stream whose stdout ended inside an event: cut there,
	// so no reading of it can be shown to be whole.
	CutLine bool

	// Shrunk names the stream whose file shrank under the reader, "" for
	// none: something truncated what the harness wrote.
	Shrunk string

	// HeldStdout and HeldStderr report a stream that something the harness
	// started still held open Grace after the harness was done — exited, or
	// its call ended, whichever came first — so its read was cut there.
	// Separate because the two mean different things: a held stdout is an
	// answer nobody can show is whole, and a held stderr costs only diagnosis.
	// Escaped is a holder that had left the harness's group, so nothing could
	// end it.
	HeldStdout, HeldStderr, Escaped bool
	// Grace is [Spec.Grace], for the message that says how long a held stream
	// was waited for.
	Grace time.Duration

	// WaitErr is what waiting for a child that RAN reported besides its exit
	// status: its context ending under a child that then exited 0, a prompt
	// something the harness started held unread on stdin past the grace
	// ([exec.ErrWaitDelay]), a signal that could not be sent. A child that
	// never ran is [Run]'s error instead, and leaves no result at all.
	WaitErr error
}

// Unfinished says why a child that ran cannot be taken as having finished
// cleanly, or "" when it can: the reason a caller that reads what the child
// printed refuses it. A deadline and a non-zero exit are not among them, since
// every caller already tells those apart and classifies each as itself. A held
// stderr is not among them either: what it cost is diagnosis, and what was
// printed on stdout stands.
//
// THE CUT FIRST, so that every reader of a child's output refuses it by one
// rule: the version probe and the login status ask only this, and a status
// command the engine ended at its bound would otherwise read as one that
// "exited -1".
func (r *Result) Unfinished() string {
	switch {
	case r.Cut != nil:
		return r.Cut.Error()
	case r.Shrunk != "":
		return fmt.Sprintf("its %s file shrank under the engine's reading of it, so what it "+
			"printed cannot be shown to be whole", r.Shrunk)
	case r.HeldStdout:
		return fmt.Sprintf("something it started still held its stdout open %s after "+
			"the harness was done, so what it printed cannot be shown to be whole", r.Grace)
	case r.CutLine:
		return "its stdout ended inside a line, so what it printed cannot be shown to be whole"
	case r.WaitErr != nil:
		return fmt.Sprintf("waiting for it to finish failed: %v", r.WaitErr)
	default:
		return ""
	}
}

// Run starts one child, waits for it and reads what it printed, terminating
// the whole process TREE when ctx ends first or something the harness left
// behind outlives it past the grace (its Node or Bun helpers would keep the
// seat's memory and sockets).
//
// AN ERROR MEANS NO CHILD RAN: refused before the fork, output files the host
// would not give, a binary exec could not start, or a child whose identity
// could not be read ([recordGroup]). Whatever happened to a child that did
// start is in the result.
func Run(ctx context.Context, spec Spec) (*Result, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	spec.cancel = cancel
	c, err := Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	if spec.Started != nil {
		spec.Started()
	}

	// THE GRACE RUNS FROM WHICHEVER COMES FIRST, the harness exiting or its call
	// ending, which is os/exec's own rule for WaitDelay: a call stopped under
	// a stubborn tree is then let go one grace after it ended rather than
	// two, the first spent waiting for the harness to exit and the second for
	// what it left behind.
	select {
	case <-c.exited:
	case <-ctx.Done():
	}
	letGoBy := time.Now().Add(spec.Grace)
	// Bounded where the call ended: Cancel has signalled the group, and
	// os/exec kills the harness once WaitDelay is out.
	<-c.exited

	// GATED ON THE CONTEXT ENDING, not on the deadline: cancellation leaves
	// the same survivor as a timeout, and at shutdown nothing else comes back
	// for a forking Node or Bun subtree holding the seat's workspace and
	// sockets, since os/exec's WaitDelay kill reaches only the immediate
	// process.
	//
	// AFTER WAIT HAS REAPED THE HARNESS, so the group is killed only while it
	// is still the one recorded at the start: see [harnessGroup.signal].
	// Whatever is still alive in it ignored the SIGTERM and WaitDelay's time to
	// go, and it holds a concurrency slot until killed.
	if ctx.Err() != nil {
		c.Kill(context.Cause(ctx).Error())
	}
	cause, overran := context.Cause(ctx), errors.Is(ctx.Err(), context.DeadlineExceeded)
	res := c.End(letGoBy)
	c.Close()
	// NOT WHAT WAS SEEN FIRST ABOVE: on a busy machine both are there by then, and a
	// select takes either.
	res.Exited, res.Cause, res.Overran = !c.ended.Load(), cause, overran
	return res, nil
}

// orphanJanitor is the janitor of a child started with none of its own.
var orphanJanitor Janitor

// Child is one started child and its captures.
//
// Its END is three conditions: the harness exited, its group has no living
// member, and nothing holds either file's write description (the pin). Within
// the grace each file is then read to its size at that instant; a capture
// something still holds goes to the [Janitor].
type Child struct {
	// logCtx is what its log lines are told: the caller's, never its
	// cancellation, which often is what ended the child.
	logCtx     context.Context
	cmd        *exec.Cmd
	binary     string
	grace      time.Duration
	group      harnessGroup
	foreground bool
	caps       []*capture
	hooks      *Hooks
	janitor    *Janitor
	cancel     func(error)
	// send signals the group at the end: procgroup.Kill.
	send func(pid int) error

	cut    atomic.Pointer[Cut]
	shrunk atomic.Pointer[string]
	// ended is whether the engine ended it: noted by stopping before anything is sent
	// to it, so it is known by the time exited is closed.
	ended    *atomic.Bool
	stopping func()
	// prompt is its stdin's copy, where os/exec copies one.
	prompt *promptCopy

	// stop stops the reader, and watchStop the watcher, which the end stops
	// once the reader is done.
	stop      chan struct{}
	watchStop chan struct{}
	readDone  chan struct{}
	watchDone chan struct{}
	// exited is closed once cmd.Wait has returned, with what it reported in
	// waitErr.
	exited  chan struct{}
	waitErr error
}

// Start is THE ONE PLACE a harness child is built and started, the operator's
// terminal commands aside: its captures made, the command built with them as
// its stdout and stderr, its group set and recorded, and the reader and the
// watcher started. Its context's end ends it: its group is asked to go, and what
// is left of it killed a grace later, or killed at once where the cause is a
// [Cut]. An error means no child ran.
func Start(ctx context.Context, spec Spec) (*Child, error) {
	switch {
	case spec.Env == nil:
		return nil, errors.New("it was given no environment of its own, which os/exec would fill with " +
			"this process's")
	case spec.Grace <= 0:
		return nil, errors.New("it was given no termination grace, so one that ignored SIGTERM would " +
			"hold its call open for ever")
	case spec.OutDir == "":
		return nil, errors.New("no directory to capture its output in was given")
	}
	hooks := spec.Hooks
	if hooks == nil {
		hooks = platformHooks
	}
	var caps []*capture
	var ws []*os.File
	closeAll := func() {
		for _, w := range ws {
			_ = w.Close()
		}
		for _, c := range caps {
			_ = c.r.Close()
		}
	}
	streams := []struct {
		name string
		spec Stream
	}{{"stdout", spec.Out}, {"stderr", spec.Err}}
	if spec.Merged {
		streams = streams[:1]
		streams[0].name = "output"
	}
	for _, s := range streams {
		c, w, err := newCapture(spec.OutDir, spec.Setting, s.name, spec.InMemory, s.spec, hooks)
		if err != nil {
			closeAll()
			return nil, err
		}
		caps, ws = append(caps, c), append(ws, w)
	}

	logCtx := context.WithoutCancel(ctx)
	cmd := exec.CommandContext(ctx, spec.Binary, spec.Args...) //nolint:gosec // binary and args come from a validated profile
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	var prompt *promptCopy
	switch in := spec.Stdin.(type) {
	case nil, *os.File:
		// None, or the operator's terminal, which os/exec hands on as it is.
		cmd.Stdin = spec.Stdin
	default:
		prompt = &promptCopy{r: in, hooks: hooks}
		cmd.Stdin = prompt
	}
	// *os.File, so os/exec hands them to the child as they are and starts no
	// copier: there is no pipe anywhere between the child and its capture.
	cmd.Stdout, cmd.Stderr = ws[0], ws[len(ws)-1]
	// recorded is the group as recordGroup read it, once it has.
	var recorded atomic.Pointer[harnessGroup]
	ask := cmd.Cancel // os/exec's own, which kills the one process
	if !spec.Foreground {
		procgroup.Set(cmd)
		// Cancel signals the GROUP rather than the one process os/exec knows
		// about, CHECKED like every other signal to it ([harnessGroup.signal]):
		// os/exec runs it on its own goroutine when the call's context ends,
		// which can fall after Process.Wait has reaped the harness and before
		// Wait has returned. A signal the group did not get goes to the
		// leader through os/exec's handle, which never reaches another
		// process; so does one that comes before the group is recorded, a
		// window of one system call in which nothing has waited on the
		// harness.
		ask = func() error {
			name, send, alone := "SIGTERM", procgroup.Terminate, syscall.SIGTERM
			// NOT ASKED WHERE ITS OUTPUT ENDED THE RUN: os/exec comes here the moment
			// [Child.endRun] cancels the call, which can be before that has killed it.
			if _, cut := errors.AsType[*Cut](context.Cause(ctx)); cut {
				name, send, alone = "SIGKILL", procgroup.Kill, syscall.SIGKILL
			}
			if g := recorded.Load(); g != nil && g.signal(logCtx, "its call ended", name, send) {
				return nil
			}
			return cmd.Process.Signal(alone)
		}
	}
	ended := new(atomic.Bool)
	stopping := func() {
		// ASKED OF THE CHILD ITSELF: one that was reaped already exited by itself,
		// though what it left in its group still takes a signal.
		if !errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
			ended.Store(true)
		}
	}
	cmd.Cancel = func() error {
		stopping()
		return ask()
	}
	// WaitDelay bounds what is left of os/exec's own: a leader that ignores
	// SIGTERM once the call ended, and its stdin copier, held by a helper
	// with the prompt unread, whose cut the end counts its grace from
	// ([Child.letGoBy]). It bounds no output: there is no copier for it.
	cmd.WaitDelay = spec.Grace
	hooks.aboutToStart(cmd)
	startErr := cmd.Start()
	// THE ENGINE'S COPIES GO NOW: the child has its own, and the pin counts
	// the description's holders, of which these are no longer any.
	for _, w := range ws {
		_ = w.Close()
	}
	ws = nil
	if startErr != nil {
		closeAll()
		return nil, startErr
	}
	c := &Child{
		logCtx: logCtx, cmd: cmd, binary: spec.Binary, grace: spec.Grace, foreground: spec.Foreground,
		caps: caps, hooks: hooks, janitor: spec.Janitor, cancel: spec.cancel, send: procgroup.Kill, stopping: stopping,
		ended: ended, prompt: prompt, stop: make(chan struct{}), watchStop: make(chan struct{}),
		readDone: make(chan struct{}), watchDone: make(chan struct{}), exited: make(chan struct{}),
	}
	if hooks.kill != nil {
		c.send = hooks.kill
	}
	if c.janitor == nil {
		c.janitor = &orphanJanitor
	}
	if !spec.Foreground {
		group, err := recordGroup(cmd)
		if err != nil {
			// Killed and reaped already: no harness ran that anything
			// could later signal safely.
			closeAll()
			return nil, fmt.Errorf("it started, but its process identity could not be read, so "+
				"it was ended at once (no later signal to its group could be checked): %w", err)
		}
		if hooks.Current != nil {
			leader := group.leader
			group.current = func() (bool, error) { return hooks.Current(leader) }
		}
		c.group = group
		recorded.Store(&group)
	}
	go c.read()
	go c.watch()
	go func() {
		c.waitErr = cmd.Wait()
		close(c.exited)
		if hooks.waited != nil {
			hooks.waited()
		}
	}()
	return c, nil
}

// Exited is closed once the child has exited and was reaped. Its end is still
// to come: [Child.End].
func (c *Child) Exited() <-chan struct{} { return c.exited }

// Waited is what waiting for the child reported, as os/exec says it: nil for
// one that exited 0. Read it once [Child.Exited] is closed.
func (c *Child) Waited() error { return c.waitErr }

// StderrSoFar is what a child that still runs has written on stderr, as far as
// its stream keeps it. An ended one's is [Result.Stderr].
func (c *Child) StderrSoFar() string {
	cp := c.capOf("stderr")
	size, err := cp.size()
	if err != nil {
		return ""
	}
	return cp.contents(cp.kept(size))
}

// Terminate asks the child's group to stop, for reason, which the log names.
//
// EVERY SIGNAL IS CHECKED against the group recorded at the start
// ([harnessGroup.signal]), and ONE THE GROUP DID NOT GET GOES TO THE CHILD,
// through os/exec's own handle, which never reaches another process (once the
// child is reaped it sends nothing): a child that never exits on its own would
// otherwise be waited on for ever where the group cannot be read.
func (c *Child) Terminate(reason string) {
	if !c.signal(reason, "SIGTERM", procgroup.Terminate) {
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
	}
}

// Kill ends the child and its group at once, as [Child.Terminate] asks them to.
func (c *Child) Kill(reason string) {
	if !c.signal(reason, "SIGKILL", procgroup.Kill) {
		_ = c.cmd.Process.Kill()
	}
}

// End waits for the end of a child that has exited ([Child.end]), by letGoBy at
// the latest, and reads what it printed up to it. Once a child, and before
// [Child.Close].
func (c *Child) End(letGoBy time.Time) *Result {
	// THE END: the harness's group gone and every holder of its output let
	// go, or the grace out — and at the grace, what still holds a stream is
	// decided BEFORE what lives of the group is killed, since a stream that
	// reached its end only because of the kill was cut. What was read is
	// read up to the size each file had then, and never past it.
	ended := c.end(c.letGoBy(letGoBy))
	got := c.collect(ended)
	res := &Result{
		Stdout: got.out, Stderr: got.errOut, Cut: c.cut.Load(), CutLine: got.cutLine,
		HeldStdout: ended.held[0], Escaped: ended.escaped, Grace: c.grace,
	}
	if len(ended.held) > 1 {
		res.HeldStderr = ended.held[1]
	}
	if s := c.shrunk.Load(); s != nil {
		res.Shrunk = *s
	}
	var exit *exec.ExitError
	switch {
	case c.waitErr == nil:
	case errors.As(c.waitErr, &exit):
		res.ExitCode = exit.ExitCode()
	default:
		res.WaitErr = c.waitErr
	}
	return res
}

// read is the reader: it follows every capture from where it is, in
// [readChunk] pieces, handing on what it reads, until it has caught up, and
// then waits a [Poll]. A one-answer capture is read no further than
// [MaxOutput]: past it the run is over.
func (c *Child) read() {
	defer close(c.readDone)
	tick, stopTick := c.hooks.newTicker(Poll)
	defer stopTick()
	buf := make([]byte, readChunk)
	for {
		progressed := false
		for _, cp := range c.caps {
			if c.readSome(cp, buf, -1) {
				progressed = true
			}
		}
		if progressed {
			select {
			case <-c.stop:
				return
			default:
				continue
			}
		}
		select {
		case <-c.stop:
			return
		case <-tick:
		}
	}
}

// readSome reads one chunk of cp past what it delivered, up to upTo where
// that is not negative and to its size otherwise, and reports whether it read
// anything.
func (c *Child) readSome(cp *capture, buf []byte, upTo int64) bool {
	size, err := cp.size()
	if err != nil {
		return false
	}
	off := cp.delivered.Load()
	if size < off {
		// A FILE THAT SHRANK UNDER THE READER: something truncated what the
		// harness wrote, and nothing read of it can be shown to be whole.
		stream := cp.stream
		c.shrunk.CompareAndSwap(nil, &stream)
		return false
	}
	end := cp.limit(size)
	if upTo >= 0 {
		end = min(end, cp.limit(upTo))
	}
	if end <= off {
		return false
	}
	n := min(end-off, int64(len(buf)))
	got, _ := cp.r.ReadAt(buf[:n], off)
	if got <= 0 {
		return false
	}
	cp.hand(buf[:got])
	cp.delivered.Store(off + int64(got))
	if c.hooks != nil && c.hooks.Delivered != nil {
		c.hooks.Delivered(cp.stream, off+int64(got))
	}
	return true
}

// watch is the watcher: every [Poll] it measures each capture and
// enforces its bound ([capture.check]), and nothing it does waits on a line's
// callback or a lock one holds.
//
// IT RUNS UNTIL THE END STOPS IT, after the reader, and not only until a cut:
// the first cut ends the run ([Child.endRun] acts once), but a writer the
// kill does not reach, one that escaped the group, writes on until the end,
// and every tick still gives back what was read, or what lies past a one
// answer's bound, and keeps the room ahead. So such a writer holds no more of
// the volume than a tick of its writes past what the bound allows, before the
// end as after it, where the janitor takes over.
func (c *Child) watch() {
	defer close(c.watchDone)
	tick, stopTick := c.hooks.newTicker(Poll)
	defer stopTick()
	for {
		select {
		case <-c.watchStop:
			return
		case <-tick:
		}
		for _, cp := range c.caps {
			if cut := cp.check(); cut != nil {
				c.endRun(cut)
			}
		}
	}
}

// endRun ends the run over its output: the call cancelled with the cut, and the
// child killed AT ONCE, its group or (a foreground child) its process alone. A
// grace would let a runaway writer write the grace times its rate more.
//
// THE CAUSE BEFORE THE KILL: a killed child can be gone before the next line runs,
// and its run would then say that it exited by itself and that nothing ended it. The
// cancellation has os/exec end the child as well, so that goes by the cause too
// ([Start]); this kill is for a child that was asked to go before it passed its bound,
// and for one whose run has nothing to cancel.
func (c *Child) endRun(cut *Cut) {
	if !c.cut.CompareAndSwap(nil, cut) {
		return
	}
	c.stopping()
	if c.cancel != nil {
		c.cancel(cut)
		if c.hooks != nil && c.hooks.cancelled != nil {
			c.hooks.cancelled()
		}
	}
	reason := "its " + cut.Stream + " passed its bound"
	if c.foreground {
		_ = c.cmd.Process.Kill()
	} else {
		c.group.signal(c.logCtx, reason, "SIGKILL", c.send)
	}
	switch cut.Why {
	case CutBehind:
		log.WarnContext(c.logCtx, "harness_output_behind", "binary", c.binary, "stream", cut.Stream,
			"bytes_ahead", cut.Size-c.capOf(cut.Stream).delivered.Load())
	case CutRoom:
		log.WarnContext(c.logCtx, "harness_output_room", "binary", c.binary, "stream", cut.Stream,
			"path", cut.Dir, "error", cut.Err)
	default:
		log.WarnContext(c.logCtx, "harness_output_bounded", "binary", c.binary, "stream", cut.Stream,
			"limit_bytes", MaxOutput, "size_bytes", cut.Size)
	}
}

// letGoBy is when the end lets go of a child whose grace was counted to
// counted: never later than the instant os/exec cut its prompt's copy, held
// unread. os/exec cuts it exactly a grace after the harness exited or its
// call ended, and only then does Wait return, so a grace counted from Wait's
// return would be a second one.
func (c *Child) letGoBy(counted time.Time) time.Time {
	if c.prompt == nil {
		return counted
	}
	if at := c.prompt.cut.Load(); at != nil && at.Before(counted) {
		return *at
	}
	return counted
}

// promptCopy is a child's stdin as os/exec copies it, which shows the engine
// how the copy ended.
//
// os/exec copies a stdin that is not a file into a pipe with io.Copy, which
// hands the copy to a source's WriteTo: so this copies the prompt itself,
// into the pipe's write end. When a helper holds the pipe with the prompt
// unread, the copy blocks until os/exec, its WaitDelay out, closes that end
// under it, and the write fails with os.ErrClosed: the instant it does is
// [promptCopy.cut]. A harness that exited without reading the rest, with
// nothing else holding the pipe, fails the write with EPIPE instead, which
// os/exec ignores, as before.
type promptCopy struct {
	r     io.Reader
	hooks *Hooks
	// cut is the instant os/exec closed the pipe under the copy.
	cut atomic.Pointer[time.Time]
}

func (p *promptCopy) Read(b []byte) (int, error) { return p.r.Read(b) }

// WriteTo copies the prompt into w, the pipe os/exec made.
func (p *promptCopy) WriteTo(w io.Writer) (int64, error) {
	n, err := io.Copy(w, p.r)
	if errors.Is(err, os.ErrClosed) {
		at := time.Now()
		p.cut.Store(&at)
		if p.hooks != nil && p.hooks.PromptCut != nil {
			p.hooks.PromptCut(at)
		}
	}
	return n, err
}

// capOf is the capture of stream.
func (c *Child) capOf(stream string) *capture {
	for _, cp := range c.caps {
		if cp.stream == stream {
			return cp
		}
	}
	return c.caps[0]
}

// signal sends a signal to the child's group, checked against the group
// recorded at its start ([harnessGroup.signal]), and reports whether it was
// sent; a foreground child has no group, and nothing is sent.
func (c *Child) signal(reason, signal string, send func(int) error) bool {
	if c.foreground {
		return false
	}
	return c.group.signal(c.logCtx, reason, signal, send)
}

// groupLives answers the end's first question: does the child's group have a
// living member? An error answers yes: the process table could not be read,
// and a group nobody can see is not a group seen to be gone. A foreground
// child has no group to ask.
func (c *Child) groupLives() bool {
	if c.foreground {
		return false
	}
	live, err := c.group.current()
	return err != nil || live
}

// holders answers the end's second: does each capture's write description
// still have a holder? An error answers yes, for the same reason.
func (c *Child) holders() []bool {
	held := make([]bool, len(c.caps))
	for i, cp := range c.caps {
		pinned, err := cp.pinned()
		held[i] = err != nil || pinned
	}
	return held
}

// ending is the end's verdict: each capture's size at the instant of the end,
// whether each was still held then, and whether a holder sat outside the
// group.
type ending struct {
	sizes   []int64
	held    []bool
	escaped bool
}

// end waits for the end once the harness has exited: no living member of its
// group and no holder of either capture's description, asked at once and then
// every [endPoll] until letGoBy. At letGoBy a capture still held is held, and
// what lives of the group is killed — AFTER the held streams are decided and
// the sizes measured, so a stream that reached its end only because of the
// kill counts as cut. The reader and the watcher are stopped before the
// measure, the watcher last, so it bounds the captures for as long as the
// reader may still be in a line's callback: nothing is read past the measure.
func (c *Child) end(letGoBy time.Time) ending {
	deadline := c.hooks.after(letGoBy)
	tick, stopTick := c.hooks.newTicker(endPoll)
	defer stopTick()
	live, held := c.groupLives(), c.holders()
wait:
	for live || slices.Contains(held, true) {
		select {
		case <-deadline:
			live, held = c.groupLives(), c.holders()
			break wait
		case <-tick:
			live, held = c.groupLives(), c.holders()
		}
	}
	close(c.stop)
	<-c.readDone
	close(c.watchStop)
	<-c.watchDone
	e := ending{held: held, sizes: make([]int64, len(c.caps))}
	for i, cp := range c.caps {
		e.sizes[i], _ = cp.size()
	}
	if live {
		c.signal("it outlived the harness past the grace", "SIGKILL", c.send)
	}
	// A HOLDER OUTSIDE THE GROUP: the group is gone, or never had a member
	// left, and the description is still held. procgroup addresses groups,
	// and this process left the one recorded, so it is not signalled.
	e.escaped = !live && slices.Contains(held, true)
	return e
}

// collected is what the end read of a child's captures.
type collected struct {
	// out and errOut are what each stream keeps: stdout and stderr, or the
	// merged capture's in out.
	out, errOut string
	// cutLine is a line stream whose stdout ended inside an event.
	cutLine bool
}

// collect reads each capture up to the size the end measured, and never past
// it: the reader's last read, the rule for the last line, and what each
// stream keeps, from its start.
func (c *Child) collect(e ending) collected {
	var got collected
	buf := make([]byte, readChunk)
	for i, cp := range c.caps {
		for c.readSome(cp, buf, e.sizes[i]) {
		}
		if cp.spec.Kind == OneAnswer && e.sizes[i] > MaxOutput {
			// Past the bound within the watcher's last tick: the verdict is
			// the bound's all the same.
			c.cut.CompareAndSwap(nil, &Cut{Stream: cp.stream, Why: CutBound, Size: e.sizes[i]})
		}
		if c.lastLine(cp) {
			got.cutLine = true
		}
		kept := cp.contents(cp.kept(e.sizes[i]))
		if i == 0 {
			got.out = kept
		} else {
			got.errOut = kept
		}
	}
	return got
}

// lastLine applies a capture's rule to its unterminated last line, and
// reports a line stream cut inside its last event.
func (c *Child) lastLine(cp *capture) bool {
	rest := cp.split.Rest()
	if len(rest) == 0 || cp.spec.OnLine == nil && cp.spec.Last != LastLineEvent {
		return false
	}
	switch cp.spec.Last {
	case LastLineDropped:
		return false
	case LastLineHanded:
		cp.spec.OnLine(string(rest))
	case LastLineEvent:
		line := bytes.TrimSpace(rest)
		if isObject(line) {
			if cp.spec.OnLine != nil {
				cp.spec.OnLine(string(rest))
			}
			return false
		}
		return len(line) > 0 && line[0] == '{'
	}
	return false
}

// isObject reports whether line is one whole JSON object.
func isObject(line []byte) bool {
	var doc map[string]json.RawMessage
	return len(line) > 0 && line[0] == '{' && json.Unmarshal(line, &doc) == nil
}

// Close lets go of the captures, once their end was read ([Child.End]): one
// nothing holds is closed, and one still held goes to the janitor, which
// empties it until its holder lets go.
func (c *Child) Close() {
	for _, cp := range c.caps {
		pinned, err := cp.pinned()
		if err == nil && !pinned {
			_ = cp.r.Close()
			continue
		}
		c.janitor.hold(c.logCtx, cp)
	}
}
