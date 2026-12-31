package host

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	expsys "github.com/tetratelabs/wazero/experimental/sys"
	wasys "github.com/tetratelabs/wazero/sys"

	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/walled"
)

// WorkerCommand is the subcommand a worker runs as: `crewlet module-worker`. One name
// for the binary's dispatch, what a [Host] starts, and a test's binary
// ([DispatchIfWorker]).
const WorkerCommand = "module-worker"

// settings are what a worker is started with. NONE OF IT IS SECRET, since whoever
// lists the machine's processes reads their arguments.
type settings struct {
	// version is the engine's, for a worker to know that it is the same program.
	version string

	// again is whether it has started itself again behind its walls ([confine]), and
	// wall the name of the one that is not on every kernel.
	again bool
	wall  string

	// compile has it write its program's compiled form into dir and end, where it
	// otherwise runs the program from there.
	compile bool
	dir     string
	digest  string

	// memory is an instance's cap, and room what loading may take ([walled.Hold]).
	memory, room int64

	// cpus is how many processors it uses at once.
	cpus int
}

func (s *settings) flags() *flag.FlagSet {
	fs := flag.NewFlagSet(WorkerCommand, flag.ContinueOnError)
	fs.StringVar(&s.version, "version", "", "the engine's version")
	fs.BoolVar(&s.again, "again", false, "started by itself, behind its walls")
	fs.StringVar(&s.wall, "wall", "", "the wall that is not on every kernel")
	fs.BoolVar(&s.compile, "compile", false, "compile the program and end")
	fs.StringVar(&s.dir, "dir", "", "the program's folder")
	fs.StringVar(&s.digest, "digest", "", "the program's SHA-256")
	fs.Int64Var(&s.memory, "memory", 0, "the bytes one run may have")
	fs.Int64Var(&s.room, "room", 0, "the bytes loading may take")
	fs.IntVar(&s.cpus, "cpus", 1, "the processors to use")
	return fs
}

// args are what [settings.flags] reads these settings from.
func (s *settings) args() []string {
	return []string{"-version=" + s.version, "-again=" + strconv.FormatBool(s.again), "-wall=" + s.wall,
		"-compile=" + strconv.FormatBool(s.compile), "-dir=" + s.dir, "-digest=" + s.digest,
		"-memory=" + strconv.FormatInt(s.memory, 10), "-room=" + strconv.FormatInt(s.room, 10),
		"-cpus=" + strconv.Itoa(s.cpus)}
}

// RunWorker runs one module's program for the engine that started this process, until
// that closes its input: it goes behind its walls, loads the program, gives up the
// rest of what it could do, and answers runs.
func RunWorker(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var s settings
	fs := s.flags()
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if s.dir == "" || s.digest == "" || s.memory <= 0 || s.room <= 0 {
		return fmt.Errorf("crewlet %s is not for people: the engine starts it to run a module's program", WorkerCommand)
	}
	ignoreSignals()
	w := &worker{out: &frameWriter{to: stdout}, runs: map[uint64]*input{}}
	// macOS starts whatever its path holds by now ([sandbox.SelfExe]).
	if is := version.String(); s.version != is {
		return w.fail(fmt.Errorf("the engine runs version %s and its binary on disk is version %s by now: "+
			"restart the engine", s.version, is))
	}
	if !s.again {
		if err := w.fail(confine(s)); err != nil {
			return err
		}
	}
	if err := walled.RefuseStarts(); err != nil {
		return w.fail(err)
	}
	runtime.GOMAXPROCS(s.cpus)

	// Read from the first moment: the input's end is its engine's, and a program
	// that takes minutes to compile would otherwise outlive it by as much.
	ready := make(chan error, 1)
	go func() { ready <- w.load(s) }()
	frames := make(chan error, 1)
	go func() { frames <- w.serve(&frameReader{from: stdin}) }()
	select {
	case err := <-frames:
		return err
	case err := <-ready:
		if err != nil || s.compile {
			return w.fail(err)
		}
	}
	return <-frames
}

// ignoreSignals leaves a worker's end to its engine: a stop reaches every process of a
// service and a terminal, and a run under way is the engine's to finish.
func ignoreSignals() { signal.Ignore(syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP) }

// confine starts this binary again as the same worker, with no file but those a worker
// still reads. It returns where that failed, and nil where the platform has no walls. What
// it may map is for good where it only compiles, and else until its engine knows what the
// program holds.
func confine(s settings) error {
	keep := walled.Keep{Dir: s.dir, Writes: s.compile, Room: s.room, Good: s.compile}
	return walled.StartAgain(keep, func(wall, dir string) []string {
		s.again, s.wall, s.dir = true, wall, dir
		return append([]string{WorkerCommand}, s.args()...)
	})
}

// DispatchIfWorker runs this process as a worker where it was started as one, and ends
// it. For test binaries that stand in for the engine's.
func DispatchIfWorker() {
	if len(os.Args) < 2 || os.Args[1] != WorkerCommand {
		return
	}
	if err := RunWorker(os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// worker is the process's own side of what [process] is to the engine.
type worker struct {
	out     *frameWriter
	program *program

	mu   sync.Mutex
	runs map[uint64]*input
}

// fail tells the engine why there is no program to run, where there is none. The program's folder
// has the engine's name for it there, also where this process was told another ([walled.Here]).
func (w *worker) fail(err error) error {
	if err == nil {
		return nil
	}
	if dir, no := os.Readlink(walled.Here); no == nil {
		err = errors.New(strings.ReplaceAll(err.Error(), walled.Here, dir))
	}
	_ = w.out.write(frameFailed, 0, []byte(err.Error())[:min(len(err.Error()), maxFrame)])
	return err
}

// load loads the program, and then gives up what only loading needed. In this order:
// NO CODE OF A MODULE'S RUNS BEFORE THE LOCK IS ON, and no lock is a reason not to run.
func (w *worker) load(s settings) (err error) {
	ctx := context.Background()
	if w.program, err = load(ctx, s); err != nil || s.compile {
		return err
	}
	debug.FreeOSMemory() // what loading took and the program does not hold
	filter, err := walled.GiveUp()
	if err != nil {
		return err
	}
	walls := slices.DeleteFunc([]string{filter, s.wall}, func(name string) bool { return name == "" })
	body, err := json.Marshal(loaded{Walls: walls})
	if err != nil {
		return err
	}
	return w.out.write(frameLoaded, 0, body)
}

// serve does what the engine's frames say until there are no more. One for a run that
// is over is passed over: the engine wrote it before it heard.
func (w *worker) serve(from *frameReader) error {
	for {
		f, err := from.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the engine's frames: %w", err)
		}
		w.mu.Lock()
		run := w.runs[f.run]
		w.mu.Unlock()
		switch {
		case f.kind == frameStart && run == nil:
			w.start(f.run)
		case f.kind == frameInput && run != nil:
			run.add(f.body)
		case f.kind == frameCancel && run != nil:
			run.cancel()
		}
	}
}

// start begins run id in an instance of its own.
func (w *worker) start(id uint64) {
	ctx, cancel := context.WithCancel(context.Background())
	in := &input{run: id, out: w.out, cancel: cancel, over: ctx.Done(), came: make(chan struct{}, 1)}
	w.mu.Lock()
	w.runs[id] = in
	w.mu.Unlock()
	go func() {
		defer cancel()
		end := w.program.run(ctx, in, output{run: id, out: w.out})
		w.mu.Lock()
		delete(w.runs, id)
		w.mu.Unlock()
		body, err := json.Marshal(end)
		if err != nil {
			body = []byte("{}")
		}
		_ = w.out.write(frameEnded, id, body)
	}()
}

// output is a run's standard output.
type output struct {
	run uint64
	out *frameWriter
}

func (o output) Write(p []byte) (int, error) {
	for wrote := 0; wrote < len(p); {
		n := min(len(p)-wrote, maxFrame)
		if err := o.out.write(frameOutput, o.run, p[wrote:wrote+n]); err != nil {
			return wrote, err
		}
		wrote += n
	}
	return len(p), nil
}

// written is where a run writes, which ends there once it is over.
type written struct {
	by *input
	to io.Writer
}

func (w written) Write(p []byte) (int, error) {
	w.by.endIfOver()
	return w.to.Write(p)
}

// input is a run's standard input. It is asked of the engine as the program reads, so
// the engine knows when a run does nothing but wait: its clock then stands still, and
// where nothing is owed to it, it is over.
type input struct {
	run    uint64
	out    *frameWriter
	cancel context.CancelFunc
	over   <-chan struct{}

	// atOnce is whether a read is told at once that nothing has come. It is the
	// program's own to say, and its thread's alone.
	atOnce bool

	mu   sync.Mutex
	got  []byte
	had  uint64        // how many frames of it there were
	came chan struct{} // told, at most once ahead, that got has grown
}

// add takes what the engine sent.
func (i *input) add(p []byte) {
	i.mu.Lock()
	i.got = append(i.got, p...)
	i.had++
	i.mu.Unlock()
	select {
	case i.came <- struct{}{}:
	default:
	}
}

// endIfOver ends the program that calls it, there and then, where its run is over. It is
// in whatever a program that goes on has to call again and again: to read, write, wait or
// look at the clock.
func (i *input) endIfOver() {
	if isClosed(i.over) {
		panic(wasys.NewExitError(wasys.ExitCodeContextCanceled))
	}
}

// Read gives the program what has come. Where nothing has, it waits, or says so where
// the program asked for that.
func (i *input) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !i.atOnce {
		i.wait(waitingForever, nil)
	} else if !i.wait(waitingBriefly, past) {
		// Told to the engine as a wait all the same: one that reads until something
		// comes would else be sent nothing.
		return 0, syscall.EAGAIN
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	n := copy(p, i.got)
	i.got = i.got[n:]
	return n, nil
}

// past is the time of a wait that is over as it begins.
var past = func() <-chan time.Time {
	c := make(chan time.Time)
	close(c)
	return c
}()

// aDay is what a program that polls for input alone waits, in effect: the runtime
// hands on no end as some three weeks.
const aDay = 24 * time.Hour

// Poll tells the program whether it could read now, or within timeout. It is what lets
// one program wait for an answer and a time of its own together.
func (i *input) Poll(flag expsys.Pflag, timeout int32) (bool, expsys.Errno) {
	if flag != expsys.POLLIN {
		return false, expsys.ENOTSUP
	}
	within := time.Duration(timeout) * time.Millisecond
	if timeout < 0 || within >= aDay {
		return i.wait(waitingForever, nil), 0
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	return i.wait(waitingBriefly, timer.C), 0
}

// wait waits until there is something to read, and is false where the time is up first.
func (i *input) wait(how waiting, up <-chan time.Time) bool {
	has, had := i.has()
	if has {
		return true
	}
	_ = i.out.write(frameWaiting, i.run, waits{how, had}.bytes())
	for !has {
		select {
		case <-i.came:
			has, _ = i.has()
		case <-i.over:
			i.endIfOver()
		case <-up:
			has, had = i.has()
			_ = i.out.write(frameWaiting, i.run, waits{waitingNot, had}.bytes())
			return has
		}
	}
	return true
}

// has is whether there is something to read, and how many frames there were.
func (i *input) has() (bool, uint64) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.got) > 0, i.had
}

// nap is a run's sleep, which its end cuts short.
func (i *input) nap(ns int64) {
	timer := time.NewTimer(time.Duration(ns))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-i.over:
	}
	i.endIfOver()
}

// started is what a program's own clock counts from.
var started = time.Now()

func (i *input) nanotime() int64 {
	i.endIfOver()
	return time.Since(started).Nanoseconds()
}

func (i *input) walltime() (seconds int64, nanoseconds int32) {
	i.endIfOver()
	now := time.Now()
	return now.Unix(), int32(now.Nanosecond()) //nolint:gosec // below a thousand million
}
