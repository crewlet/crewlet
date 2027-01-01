package walled

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
)

// here are the terms of this package's cases. A KERNEL WITHOUT LANDLOCK has the filter tried
// alone, which [TestAProcessBehindItsWalls] says, and every other case goes on as it would.
var here = terms{must: landlocked, starting: time.Minute, settling: 5 * time.Second}

// hurried are those of the cases that wait for an end to be forced. The process that they start
// as "hurried" goes by them too, and does what "many" does.
var hurried = terms{must: landlocked, starting: time.Minute, settling: time.Second}

var landlocked = func() bool { _, err := landlockVersion(); return err == nil }()

// jobs are what the processes of this package's cases do, by the names they start under.
var jobs = map[string]Job{
	// echo says each message again, until there are no more.
	"echo": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
		for n := (note{}); ch.Receive(ctx, &n) == nil; n = (note{}) {
			if ch.Send(ctx, n) != nil {
				return
			}
		}
	},
	// many does as the first message says, once it has said so.
	"many": func(ctx context.Context, ch *Channel, conn *net.TCPConn) {
		var what note
		if ch.Receive(ctx, &what) == nil && ch.Send(ctx, what) == nil {
			does[what.Said](ctx, ch, conn)
		}
	},
}

func init() {
	runs := func(on terms, name string, job Job) func() {
		return func() {
			if err := on.run(name, os.Args[2:], job); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
	for name, job := range jobs {
		standIns[name] = runs(here, name, job)
	}
	standIns["hurried"] = runs(hurried, "hurried", jobs["many"])
}

// theirs is what a job of a stranger's email would hold, and no error may.
const theirs = "a-stranger-wrote-this"

// does is what a job of a process that was taken over could do, and one that is only
// broken.
var does map[string]Job

func init() {
	says := func(frames ...[]byte) Job {
		return func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_, _ = ch.sock.Write(slices.Concat(frames...))
			<-ctx.Done()
		}
	}
	does = map[string]Job{
		"a frame of no kind":     says(framed(99, theirs)),
		"a message too long":     says(raw(kindMessage, MaxMessage+1, theirs)),
		"a name there is not":    says(framed(kindMessage, `{"`+theirs+`":1}`)),
		"no JSON":                says(framed(kindMessage, theirs)),
		"a stream for a message": says(framed(kindPiece, theirs)),
		"half a stream":          says(framed(kindPiece, "half"), framed(kindEnd, "")),
		"a word on the line": func(ctx context.Context, _ *Channel, _ *net.TCPConn) {
			_, _ = os.Stdin.Write([]byte(theirs))
			<-ctx.Done()
		},
		"a stream too long": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_, _ = ch.SendStream(ctx, strings.NewReader(theirs))
			<-ctx.Done()
		},
		"nothing any more": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_ = ch.sock.Close()
			<-ctx.Done()
		},
		"goodbye to its engine": func(context.Context, *Channel, *net.TCPConn) {
			_ = os.Stdin.Close()
			select {}
		},

		"panic":       func(context.Context, *Channel, *net.TCPConn) { panic(theirs + ": out of memory") },
		"break Go":    func(context.Context, *Channel, *net.TCPConn) { new(sync.Mutex).Unlock() },
		"leave":       func(context.Context, *Channel, *net.TCPConn) { os.Exit(0) },
		"leave badly": func(context.Context, *Channel, *net.TCPConn) { fmt.Fprintln(os.Stderr, theirs); os.Exit(3) },
		"take memory": func(context.Context, *Channel, *net.TCPConn) {
			type piece struct {
				before *piece
				of     [1 << 20]byte
			}
			var last *piece
			for {
				last = &piece{before: last}
				for i := 0; i < len(last.of); i += 4096 {
					last.of[i] = 1
				}
			}
		},
		// As it ends where the kernel starts it no thread, for want of memory or of threads.
		"be refused a thread": func(context.Context, *Channel, *net.TCPConn) {
			fmt.Fprintln(os.Stderr, "runtime/cgo: "+noThread+": Resource temporarily unavailable\nSIGABRT: abort")
			os.Exit(2)
		},
		"kill itself": func(context.Context, *Channel, *net.TCPConn) {
			_ = unix.Tgkill(os.Getpid(), unix.Gettid(), unix.SIGKILL)
		},
		"compute": func(context.Context, *Channel, *net.TCPConn) { compute() },
		// As one goes on that somebody took over.
		"compute whatever it is told": func(context.Context, *Channel, *net.TCPConn) {
			signal.Notify(make(chan os.Signal, 1), unix.SIGXCPU)
			compute()
		},
		// For longer than a second, which is less than the two that the kernel then gives it.
		"compute a little": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			for spent := (unix.Timespec{}); spent.Nano() < 1100*time.Millisecond.Nanoseconds(); {
				if err := unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &spent); err != nil {
					panic(err)
				}
			}
			_ = ch.Send(ctx, note{})
			<-ctx.Done()
		},
		// A stream sent back as it comes, and one that nobody asked for.
		"mirror": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			back, to := io.Pipe()
			var both errgroup.Group
			both.Go(func() error { _, err := ch.SendStream(ctx, back); return err })
			_, err := ch.ReceiveStream(ctx, to, 1<<40)
			_ = to.CloseWithError(err)
			_ = both.Wait()
		},
		"send without an end": func(ctx context.Context, ch *Channel, _ *net.TCPConn) { _, _ = ch.SendStream(ctx, &endless{}) },

		"nothing":          func(ctx context.Context, _ *Channel, _ *net.TCPConn) { <-ctx.Done() },
		"panic at the end": func(ctx context.Context, _ *Channel, _ *net.TCPConn) { <-ctx.Done(); panic(theirs) },
		"stay":             func(context.Context, *Channel, *net.TCPConn) { select {} },
		"say goodbye": func(ctx context.Context, _ *Channel, conn *net.TCPConn) {
			_, _ = io.WriteString(conn, "220 here\r\n")
			<-ctx.Done()
			_, _ = io.WriteString(conn, "421 going away\r\n")
		},
		"close its half": func(ctx context.Context, ch *Channel, conn *net.TCPConn) {
			_, _ = io.WriteString(conn, "221 bye\r\n")
			_ = conn.CloseWrite()
			said, _ := io.ReadAll(conn)
			_ = ch.Send(ctx, note{Said: fmt.Sprint(conn.RemoteAddr()) + " said " + string(said)})
		},
		"write down more than anybody reads": func(ctx context.Context, _ *Channel, _ *net.TCPConn) {
			for ctx.Err() == nil {
				_, _ = os.Stderr.Write(bytes.Repeat([]byte(theirs), 1000))
			}
		},
		"count processors": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_ = ch.Send(ctx, note{Count: runtime.GOMAXPROCS(0)})
		},
		"count memory": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_ = ch.Send(ctx, note{Count: int(debug.SetMemoryLimit(-1))})
		},
		"start a thread that is its own root": func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
			_ = ch.Send(ctx, note{Said: itsOwnRoot().Error()})
		},
	}
}

// begun starts a process of this package's, which ends with its case.
func begun(t *testing.T, name string, with Command) *Process {
	t.Helper()
	with.Name = name
	return begunUnder(t, here, with)
}

// begunUnder is [begun] under terms of the case's own.
func begunUnder(t *testing.T, on terms, c Command) *Process {
	t.Helper()
	c.Memory = cmp.Or(c.Memory, 256<<20)
	p, err := on.start(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	endsWith(t, p)
	return p
}

// endsWith has a process end with its case, which fails for a data race on the process's side
// as for one on its own.
func endsWith(t *testing.T, p *Process) {
	t.Helper()
	t.Cleanup(func() {
		_ = p.Close()
		if raced(p) {
			t.Errorf("behind its walls:\n%s", p.said.String())
		}
	})
}

// raced is whether the race detector found one in a process. It says so there alone, on the
// standard error that the engine keeps to itself.
func raced(p *Process) bool { return strings.Contains(p.said.String(), "DATA RACE") }

// set has a process do what, and returns once it has begun to.
func set(ctx context.Context, p *Process, what string, conn *net.TCPConn) (*Channel, error) {
	ch, err := p.Open(ctx, conn)
	if err != nil {
		return nil, err
	}
	var begins note
	if err = ch.Send(ctx, note{Said: what}); err == nil {
		err = ch.Receive(ctx, &begins)
	}
	if err == nil && begins.Said != what {
		err = fmt.Errorf("it began to %q, and not to %q", begins.Said, what)
	}
	if err != nil {
		_ = ch.Close()
		return nil, err
	}
	return ch, nil
}

// doing is [set] for a case, which has its channel closed.
func doing(t *testing.T, p *Process, what string, conn *net.TCPConn) *Channel {
	t.Helper()
	if does[what] == nil {
		t.Fatalf("no job is called %q", what)
	}
	ch, err := set(t.Context(), p, what, conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	return ch
}

// answers is whether a process still does what it is asked.
func answers(t *testing.T, p *Process) error {
	t.Helper()
	ch, err := set(t.Context(), p, "count processors", nil)
	if err == nil {
		_ = ch.Close()
	}
	return err
}

// connected is a TCP connection's two ends.
func connected(t *testing.T) (its, mine *net.TCPConn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	out, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	in, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = in.Close(), out.Close() })
	return in.(*net.TCPConn), out.(*net.TCPConn)
}

// A PROCESS HAS NOTHING OF ITS ENGINE'S but the line and what was put into it, and is held
// to what it may have for good.
func TestAProcessBehindItsWalls(t *testing.T) {
	if !landlocked {
		t.Log("this kernel has no Landlock: the filter is tried alone")
	}
	t.Setenv("CREWLET_TEST_KEY", "a-key-of-the-engine's")
	// A file that is not to be closed when a program starts, as one of a library's.
	left, err := unix.Open(os.Args[0], unix.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(left) }()
	const memory = 256 << 20
	p := begun(t, "many", Command{Memory: memory, CPU: time.Hour})
	proc := "/proc/" + strconv.Itoa(p.cmd.Process.Pid)
	if b, err := os.ReadFile(proc + "/environ"); err != nil || string(b) != "MALLOC_ARENA_MAX=1\x00" {
		t.Errorf("its environment is %q (%v)", b, err)
	}
	if b, err := os.ReadFile(proc + "/cmdline"); err != nil || !strings.HasPrefix(string(b), "crewlet\x00many\x00-again=true\x00") {
		t.Errorf("it was started as %q (%v)", b, err)
	}
	if at, err := os.Readlink(proc + "/cwd"); err != nil || at != "/" {
		t.Errorf("it is in the folder %s (%v), want /", at, err)
	}
	files, err := filepath.Glob(proc + "/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]string{}
	for _, file := range files {
		is, err := os.Readlink(file)
		if err != nil {
			t.Fatal(err)
		}
		open[filepath.Base(file)], _, _ = strings.Cut(is, ":[")
	}
	for fd, is := range open {
		want := map[string][]string{"0": {"socket"}, "1": {"/dev/null"}, "2": {"pipe"}}[fd]
		if want == nil {
			want = []string{"anon_inode"} // Go's own, to wait with
			is, _, _ = strings.Cut(is, ":")
		}
		if !slices.Contains(want, is) {
			t.Errorf("its descriptor %s is %s: it has %v", fd, is, open)
		}
	}
	if len(open) < 3 {
		t.Errorf("it has the descriptors %v", open)
	}

	// The kernel ends it before its engine, and gives it a processor after everybody else.
	score := func(of string) int {
		b, err := os.ReadFile(of + "/oom_score_adj")
		n, wrong := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || wrong != nil {
			t.Fatal(err, wrong)
		}
		return n
	}
	if its, engines := score(proc), score("/proc/self"); its <= engines && engines < 1000 {
		t.Errorf("its oom_score_adj is %d, and the engine's %d", its, engines)
	}
	if yields, err := unix.Getpriority(unix.PRIO_PROCESS, p.cmd.Process.Pid); err != nil || yields > 20-Niceness {
		t.Errorf("its niceness is %d (%v), want %d or more", 20-yields, err, Niceness)
	}

	limits, err := os.ReadFile(proc + "/limits")
	if err != nil {
		t.Fatal(err)
	}
	has, err := FootprintOf(p.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]func(uint64) bool{
		// Beside what it has it may map as much as it was given, or a little less
		// or more by what it has mapped or given back since.
		"Max address space": func(n uint64) bool {
			left := int64(n) - has.Mapped
			return left > memory/2 && (left < memory*3/2 || raceBuild)
		},
		"Max cpu time":       func(n uint64) bool { return n == 3602 },
		"Max stack size":     func(n uint64) bool { return n == threadStack },
		"Max open files":     func(n uint64) bool { return n <= descriptors && n > 2*channels },
		"Max core file size": func(n uint64) bool { return n == 0 },
	} {
		_, rest, _ := strings.Cut(string(limits), name)
		soft, _ := strconv.ParseUint(strings.Fields(rest)[0], 10, 64)
		hard, err := strconv.ParseUint(strings.Fields(rest)[1], 10, 64)
		// Its time ends with a word it could pass over, and a second later without one.
		if name == "Max cpu time" {
			soft++
		}
		if err != nil || soft != hard || !want(hard) {
			t.Errorf("%s is %d now and %d at the most (%v)", name, soft, hard, err)
		}
	}
}

// itsOwnRoot asks for a thread in a user namespace of its own, where it would be root. There can
// be none, since a thread is in its process's: the kernel answers EINVAL, where it is asked.
func itsOwnRoot() error {
	_, _, errno := unix.RawSyscall6(unix.SYS_CLONE, unix.CLONE_VM|unix.CLONE_FS|unix.CLONE_FILES|unix.CLONE_SIGHAND|
		unix.CLONE_THREAD|unix.CLONE_NEWUSER, 0, 0, 0, 0, 0)
	return errno
}

// NOBODY IN A PROCESS BECOMES ROOT OF A NAMESPACE: the filter answers before the kernel does.
func TestAProcessMakesNoNamespace(t *testing.T) {
	switch err := itsOwnRoot(); {
	case errors.Is(err, unix.EPERM):
		t.Log("a filter around this machine answers for every process")
	case !errors.Is(err, unix.EINVAL):
		t.Errorf("without walls it came to %v, want %v", err, unix.EINVAL)
	}
	ch := doing(t, begun(t, "many", Command{}), "start a thread that is its own root", nil)
	var n note
	if err := ch.Receive(t.Context(), &n); err != nil || n.Said != unix.EPERM.Error() {
		t.Errorf("behind its walls it came to %q (%v), want %v", n.Said, err, unix.EPERM)
	}
}

// ITS JOBS HAVE SEVERAL PROCESSORS, where the engine has.
func TestAProcessComputesOnSeveralProcessors(t *testing.T) {
	ch := doing(t, begun(t, "many", Command{}), "count processors", nil)
	var n note
	if err := ch.Receive(t.Context(), &n); err != nil || n.Count != min(processors, runtime.GOMAXPROCS(0)) {
		t.Errorf("it has %d (%v), want %d", n.Count, err, min(processors, runtime.GOMAXPROCS(0)))
	}
	// Its job has returned, which is the end of the channel and of nothing else.
	if err := ch.Receive(t.Context(), &n); !errors.Is(err, io.EOF) {
		t.Errorf("the end of a job came to %v, want %v", err, io.EOF)
	}
}

// GO COLLECTS ITS GARBAGE BEFORE THE KERNEL REFUSES IT MORE, so that a process does not end
// for what nobody uses any more.
func TestAProcessCollectsInTime(t *testing.T) {
	const room = 256 << 20
	ch := doing(t, begun(t, "many", Command{Memory: room}), "count memory", nil)
	var n note
	if err := ch.Receive(t.Context(), &n); err != nil || n.Count <= room/2 || !raceBuild && n.Count >= room {
		t.Errorf("it collects from %d MiB on (%v), want that below the %d it may have", n.Count>>20, err, room>>20)
	}
}

// A PROCESS THAT SAYS WHAT IT COULD NOT IS ENDED, whatever it says, with all its channels,
// and none of its words are repeated.
func TestAProcessThatLiesIsEnded(t *testing.T) {
	message := func(ctx context.Context, ch *Channel) error { return ch.Receive(ctx, &note{}) }
	for what, rule := range map[string]string{
		"a frame of no kind":     "it sent a frame of kind 99, which there is not",
		"a message too long":     "it sent a frame of kind 1 with 1048577 bytes",
		"a name there is not":    "it sent a message that is no *walled.note",
		"no JSON":                "it sent a message that is no *walled.note",
		"a stream for a message": "it sent a piece of a stream where a message was to come",
		"a stream too long":      "it sent a stream of more than 5 bytes",
		"half a stream":          "it said its last word in the middle of a stream",
		"a word on the line":     "it spoke where nothing was asked of it",
		"goodbye to its engine":  "it closed its line and went on",
	} {
		t.Run(what, func(t *testing.T) {
			on := here
			if what == "goodbye to its engine" {
				on.settling = 500 * time.Millisecond // which it takes
			}
			p := begunUnder(t, on, Command{Name: "many"})
			beside := doing(t, p, "nothing", nil)
			besides := make(chan error, 1)
			go func() { besides <- message(t.Context(), beside) }()

			ask := message
			if what == "a stream too long" || what == "half a stream" {
				ask = func(ctx context.Context, ch *Channel) error {
					_, err := ch.ReceiveStream(ctx, io.Discard, 5)
					return err
				}
			}
			err := ask(t.Context(), doing(t, p, what, nil))
			var end *EndError
			if !errors.As(err, &end) || end.Reason != BrokeRules || end.Why != rule || !end.Reason.Valid() {
				t.Fatalf("it came to %v, want %q", err, rule)
			}
			if err := <-besides; !errors.As(err, &end) || end.Why != rule {
				t.Errorf("the channel beside it came to %v, want %q", err, rule)
			}
			<-p.Done()
			if err := p.Err(); !errors.As(err, &end) || end.Why != rule || strings.Contains(err.Error(), theirs) {
				t.Errorf("the process ended with %v, want %q", err, rule)
			}
			if _, err := p.Open(t.Context(), nil); !errors.As(err, &end) || end.Why != rule {
				t.Errorf("a channel after it came to %v, want %q", err, rule)
			}
		})
	}
}

// compute takes every processor it is let use, and never ends.
func compute() {
	for range runtime.GOMAXPROCS(0) {
		go func() {
			for n := 0; ; n++ {
				_ = n
			}
		}()
	}
	select {}
}

// HOW A PROCESS ENDED IS TOLD BY ITS KIND, and never with its words. What this machine did to it
// is not told as a fault of its job, whose email would be refused for that.
func TestHowAProcessEnded(t *testing.T) {
	for what, want := range map[string]EndError{
		"panic":                       {Crashed, "a Go panic"},
		"break Go":                    {Crashed, "an error that Go does not go on after"},
		"leave":                       {Crashed, "it left without being told to"},
		"leave badly":                 {Crashed, "exit status 3"},
		"take memory":                 {OutOfRoom, ""},
		"be refused a thread":         {OutOfThreads, ""},
		"compute":                     {OutOfTime, ""},
		"compute whatever it is told": {OutOfTime, ""},
		"kill itself":                 {Killed, ""},
		// These two by this case.
		"nothing":          {Killed, ""},
		"compute a little": {Killed, ""},
	} {
		t.Run(what, func(t *testing.T) {
			c := Command{}
			if strings.HasPrefix(what, "compute") {
				c.CPU = time.Second
			}
			p := begun(t, "many", c)
			ch := doing(t, p, what, nil)
			if what == "compute a little" {
				if err := ch.Receive(t.Context(), &note{}); err != nil {
					t.Fatal(err)
				}
			}
			if want.Reason == Killed && what != "kill itself" {
				if err := unix.Kill(p.cmd.Process.Pid, unix.SIGKILL); err != nil {
					t.Fatal(err)
				}
			}
			err := ch.Receive(t.Context(), &note{})
			var end *EndError
			if !errors.As(err, &end) || *end != want || !end.Reason.Valid() {
				t.Errorf("it came to %#v, want %#v", err, want)
			}
			if strings.Contains(err.Error(), theirs) {
				t.Errorf("the error quotes it: %v", err)
			}
			if what == "compute" { // of which its engine is told, and does not guess
				<-p.Done()
				if by := p.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal(); by != unix.SIGXCPU {
					t.Errorf("it was ended by the signal %v", by)
				}
			}
		})
	}
	if Reason("bored").Valid() {
		t.Error("a reason there is not is one")
	}
}

// A PROCESS IS LET SAY ONLY SO MUCH on its standard error, and what nobody reads ends it.
func TestAProcessThatWritesDownTooMuch(t *testing.T) {
	p := begun(t, "many", Command{})
	ch := doing(t, p, "write down more than anybody reads", nil)
	err := ch.Receive(t.Context(), &note{})
	var end *EndError
	if !errors.As(err, &end) || end.Reason != Crashed || strings.Contains(err.Error(), theirs) {
		t.Errorf("it came to %v, want it crashed", err)
	}
	if p.said.took > mostSaid+32<<10 {
		t.Errorf("%d bytes of it were read, want no more than %d and a pipe's worth", p.said.took, mostSaid)
	}
}

// A JOB THAT GIVES ITS CHANNEL UP WITHOUT A WORD loses that one. The process goes on, and so
// do the others in it.
func TestAChannelThatClosesInALivingProcess(t *testing.T) {
	on := here
	on.settling = 50 * time.Millisecond
	p := begunUnder(t, on, Command{Name: "many"})
	ch := doing(t, p, "nothing any more", nil)
	if err := ch.Receive(t.Context(), &note{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("it came to %v, want %v", err, io.ErrUnexpectedEOF)
	}
	if err := answers(t, p); err != nil {
		t.Errorf("a channel after it came to %v", err)
	}
}

// A HAND-OVER THAT FINDS NO ROOM IS LOST AS A WHOLE, and by itself: a process with too few
// descriptors left does no job with half of it, its engine hears that, and what goes on
// there goes on. It takes three: one for the channel, one for the connection, and one more
// for a moment, when Go makes a [net.TCPConn] of that.
func TestAProcessWithoutADescriptorLeft(t *testing.T) {
	echoes := func(ch *Channel) error {
		if err := ch.Send(t.Context(), note{Said: "x"}); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			return err
		}
		return ch.Receive(t.Context(), &note{})
	}
	for _, left := range []uint64{0, 1, 2} {
		on := here
		on.settling = 50 * time.Millisecond
		p := begunUnder(t, on, Command{Name: "echo"})
		before, err := p.Open(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = before.Close() })
		if err := echoes(before); err != nil {
			t.Fatal(err)
		}
		has, err := os.ReadDir("/proc/" + strconv.Itoa(p.cmd.Process.Pid) + "/fd")
		if err != nil {
			t.Fatal(err)
		}
		most := uint64(len(has)) + left
		if err := unix.Prlimit(p.cmd.Process.Pid, unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: most, Max: most}, nil); err != nil {
			t.Fatal(err)
		}

		its, mine := connected(t)
		ch, err := p.Open(t.Context(), its)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ch.Close() })
		if err := echoes(ch); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a channel to one with %d left came to %v, want %v", left, err, io.ErrUnexpectedEOF)
		}
		if n, err := mine.Read(make([]byte, 1)); n != 0 || err == nil {
			t.Errorf("its connection is still open: %d bytes, %v", n, err)
		}
		if err := echoes(before); err != nil {
			t.Errorf("one beside it came to %v", err)
		}
	}
}

// A PROCESS THAT TAKES NOTHING IN HOLDS UP ITS ENGINE FOR NO LONGER THAN A CONTEXT SAYS, and
// what was cut there is not cut for good.
func TestAProcessThatTakesNothingIn(t *testing.T) {
	p := begun(t, "many", Command{})
	if err := unix.Kill(p.cmd.Process.Pid, unix.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	for {
		ch, err := p.Open(ctx, nil)
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("it came to %v, want %v", err, context.DeadlineExceeded)
			}
			break
		}
		_ = ch.Close()
	}
	if err := unix.Kill(p.cmd.Process.Pid, unix.SIGCONT); err != nil {
		t.Fatal(err)
	}
	// Nor did it take a place for good: there is one for each channel there may be.
	for _, ch := range opened(t, p, channels) {
		_ = ch.Close()
	}
	if err := answers(t, p); err != nil {
		t.Errorf("a channel after them came to %v", err)
	}
}

// opened is so many new channels of a process.
func opened(t *testing.T, p *Process, n int) []*Channel {
	t.Helper()
	all := make([]*Channel, n)
	for i := range all {
		var err error
		if all[i], err = p.Open(t.Context(), nil); err != nil {
			t.Fatalf("channel %d of %d came to %v", i+1, n, err)
		}
	}
	return all
}

// A STOP OF THE SERVICE REACHES EVERY PROCESS OF IT, and this one waits for its engine's
// word: what it talks with is to be told.
func TestAProcessThatIsSignalled(t *testing.T) {
	p := begun(t, "many", Command{})
	for _, sig := range []unix.Signal{unix.SIGTERM, unix.SIGINT, unix.SIGHUP} {
		if err := unix.Kill(p.cmd.Process.Pid, sig); err != nil {
			t.Fatal(err)
		}
		if err := answers(t, p); err != nil {
			t.Errorf("after %v it came to %v", sig, err)
		}
	}
}

// A JOB THAT HANGS IS LEFT BY ITS CALLER'S CONTEXT, and its process ended by whoever has it.
func TestAProcessThatHangs(t *testing.T) {
	p := begun(t, "many", Command{})
	ch := doing(t, p, "stay", nil)
	ctx, cancel := context.WithCancel(t.Context())
	waits := make(chan error)
	go func() { waits <- ch.Receive(ctx, &note{}) }()
	turnTaken(t, ch.in.turn)
	cancel()
	if err := <-waits; !errors.Is(err, context.Canceled) {
		t.Errorf("the wait came to %v, want %v", err, context.Canceled)
	}
	if err := answers(t, p); err != nil {
		t.Errorf("a channel beside it came to %v", err)
	}
	if p.Err() != nil {
		t.Errorf("it has ended: %v", p.Err())
	}
	beside := doing(t, p, "stay", nil)
	go func() { waits <- beside.Receive(t.Context(), &note{}) }()
	turnTaken(t, beside.in.turn)
	if err := p.Close(); err != nil {
		t.Error(err)
	}
	if err := <-waits; !errors.Is(err, ErrStopped) {
		t.Errorf("a wait in a process that is closed came to %v, want %v", err, ErrStopped)
	}
	if !errors.Is(p.Err(), ErrStopped) {
		t.Errorf("it ended with %v, want %v", p.Err(), ErrStopped)
	}
}

// THE CONTEXT IT WAS STARTED WITH ENDS A PROCESS, there and then.
func TestTheContextOfAProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	p, err := here.start(ctx, Command{Name: "many", Memory: 256 << 20})
	if err != nil {
		t.Fatal(err)
	}
	endsWith(t, p)
	ch := doing(t, p, "stay", nil)
	cancel()
	if err := ch.Receive(t.Context(), &note{}); !errors.Is(err, ErrStopped) {
		t.Errorf("a wait in it came to %v, want %v", err, ErrStopped)
	}
	<-p.Done()
	if !errors.Is(p.Err(), ErrStopped) {
		t.Errorf("it ended with %v, want %v", p.Err(), ErrStopped)
	}
}

// A PROCESS THAT IS TOLD TO END HAS ITS JOBS SAY SO to whoever they talk with. One that does
// not end is killed.
func TestAProcessIsToldToEnd(t *testing.T) {
	p := begun(t, "many", Command{})
	its, mine := connected(t)
	doing(t, p, "say goodbye", its)
	hears := bufio.NewReader(mine)
	if said, err := hears.ReadString('\n'); err != nil || said != "220 here\r\n" {
		t.Fatalf("who it talks with heard %q (%v)", said, err)
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Errorf("stopping it came to %v", err)
	}
	if said, err := io.ReadAll(hears); err != nil || string(said) != "421 going away\r\n" {
		t.Errorf("who it talked with heard %q (%v)", said, err)
	}
	if !errors.Is(p.Err(), ErrStopped) {
		t.Errorf("it ended with %v, want %v", p.Err(), ErrStopped)
	}

	over, cancel := context.WithCancel(t.Context())
	cancel()
	for want, ctx := range map[error]context.Context{
		context.Canceled: over,
		// Nobody has to say how long: what was taken over would be waited for for ever.
		context.DeadlineExceeded: t.Context(),
	} {
		p := begunUnder(t, hurried, Command{Name: "hurried"})
		doing(t, p, "stay", nil)
		if err := p.Stop(ctx); !errors.Is(err, want) {
			t.Errorf("stopping one that stays came to %v, want %v", err, want)
		}
		select {
		case <-p.Done():
		default:
			t.Error("it has not ended")
		}
		if !errors.Is(p.Err(), ErrStopped) {
			t.Errorf("it ended with %v, want %v", p.Err(), ErrStopped)
		}
	}
}

// WHAT ENDED A PROCESS FIRST IS WHAT IS TOLD, since the rest comes of it. A fault of its own
// is told all the same where it came to that after it was told to end.
func TestWhatEndedAProcess(t *testing.T) {
	first := &EndError{Reason: BrokeRules, Why: "it lied"}
	p := begun(t, "many", Command{})
	p.end(first)
	if err := p.Stop(t.Context()); err != nil {
		t.Errorf("stopping one that is ended came to %v", err)
	}
	if err := p.Err(); !errors.Is(err, first) {
		t.Errorf("it ended with %v, want %v", err, first)
	}

	p = begun(t, "many", Command{})
	doing(t, p, "panic at the end", nil)
	if err := p.Stop(t.Context()); err != nil {
		t.Errorf("stopping one that panics came to %v", err)
	}
	var end *EndError
	if err := p.Err(); !errors.As(err, &end) || end.Reason != Crashed || strings.Contains(err.Error(), theirs) {
		t.Errorf("it ended with %v, want it crashed", err)
	}
}

// A CONNECTION IS ONE SIDE'S OR THE OTHER'S: the process's once it is handed over, and still
// the caller's where it was not.
func TestAConnectionIsHandedOver(t *testing.T) {
	p := begun(t, "many", Command{})
	its, mine := connected(t)
	ch := doing(t, p, "nothing", its)
	if _, err := its.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the engine still has it (%v)", err)
	}
	// Not closed by that: it ends with its job.
	if err := p.Stop(t.Context()); err != nil {
		t.Error(err)
	}
	if n, err := mine.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("the other end read %d bytes and %v, want its end", n, err)
	}
	_ = ch.Close()

	// Nor does it stay with the process.
	p = begun(t, "many", Command{})
	its, mine = connected(t)
	doing(t, p, "count processors", its)
	if n, err := mine.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("after its job the other end read %d bytes and %v, want its end", n, err)
	}
	if err := p.Close(); err != nil {
		t.Error(err)
	}

	its, mine = connected(t)
	if _, err := p.Open(t.Context(), its); !errors.Is(err, ErrStopped) {
		t.Fatalf("a channel to a process that has ended came to %v, want %v", err, ErrStopped)
	}
	if _, err := its.Write([]byte("x")); err != nil {
		t.Errorf("the connection is not the caller's any more: %v", err)
	}
	if n, err := mine.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Errorf("the other end read %d bytes and %v", n, err)
	}
}

// A JOB CLOSES ITS OWN HALF OF A CONNECTION: its last word is heard, and it hears the other
// side out. A connection that is closed whole with something unread takes that word back. Who
// is there it has to be told: a job that found out by itself would not of who has just reset.
func TestAJobThatClosesItsHalf(t *testing.T) {
	its, mine := connected(t)
	ch := doing(t, begun(t, "many", Command{}), "close its half", its)
	if said, err := io.ReadAll(mine); err != nil || string(said) != "221 bye\r\n" {
		t.Errorf("the other side heard %q (%v)", said, err)
	}
	if _, err := io.WriteString(mine, "thanks"); err != nil {
		t.Fatal(err)
	}
	_ = mine.Close()
	var heard note
	if err := ch.Receive(t.Context(), &heard); err != nil || heard.Said != "<nil> said thanks" {
		t.Errorf("after its last word the job heard that %q (%v)", heard.Said, err)
	}
}

// WHO RESETS HIS CONNECTION BEFORE THE PROCESS HAS IT is one who is gone, to a job like any other
// that finds him so, and nobody else's talk ends for it.
func TestAConnectionThatWasReset(t *testing.T) {
	p := begun(t, "many", Command{})
	doing(t, p, "nothing", nil)
	its, mine := connected(t)
	if err := errors.Join(mine.SetLinger(0), mine.Close()); err != nil {
		t.Fatal(err)
	}
	raw, err := its.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for there := error(nil); there == nil; { // until the kernel has heard of it
		if err := raw.Control(func(fd uintptr) { _, there = unix.Getpeername(int(fd)) }); err != nil {
			t.Fatal(err)
		}
	}
	var heard note
	if err := doing(t, p, "close its half", its).Receive(t.Context(), &heard); err != nil || heard.Said != "<nil> said " {
		t.Errorf("its job heard that %q (%v)", heard.Said, err)
	}
	if err := answers(t, p); err != nil {
		t.Errorf("a channel after it came to %v", err)
	}
}

// ONE CHANNEL THAT IS STUCK HOLDS UP NO OTHER, and a large email goes both ways beside it.
func TestAChannelThatIsStuck(t *testing.T) {
	p := begun(t, "many", Command{})
	// Nobody takes what one job sends, and another takes nothing in: its channel is full
	// to the last byte.
	doing(t, p, "send without an end", nil)
	stuck := doing(t, p, "nothing", nil)
	for {
		if _, err := unix.Write(int(stuck.sock.Fd()), make([]byte, 4096)); err != nil {
			if !errors.Is(err, unix.EAGAIN) {
				t.Fatal(err)
			}
			break
		}
	}

	ch := doing(t, p, "mirror", nil)
	var both errgroup.Group
	both.Go(func() error {
		_, err := ch.SendStream(t.Context(), io.LimitReader(&counting{}, large))
		return err
	})
	came := &counted{}
	if n, err := ch.ReceiveStream(t.Context(), came, large); err != nil || n != large || came.wrong {
		t.Errorf("it came back as %d bytes (%v), as it was: %t", n, err, !came.wrong)
	}
	if err := both.Wait(); err != nil {
		t.Error(err)
	}
}

// counting is an endless stream in which no two pieces are alike, and counted checks one.
type counting struct{ at uint64 }

func (c *counting) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte((c.at * 2654435761) >> 24)
		c.at++
	}
	return len(p), nil
}

type counted struct {
	want   counting
	wrong  bool
	writes int
}

func (c *counted) Write(p []byte) (int, error) {
	c.writes++
	want := make([]byte, len(p))
	_, _ = c.want.Read(want)
	c.wrong = c.wrong || !bytes.Equal(p, want)
	return len(p), nil
}

// A PROCESS HAS ONLY SO MANY CHANNELS, and as many again once they close. One that was refused
// takes no place.
func TestAProcessHasOnlySoManyChannels(t *testing.T) {
	p := begun(t, "echo", Command{})
	for range 2 {
		all := opened(t, p, channels)
		if _, err := p.Open(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "has 256 channels open") {
			t.Errorf("one more came to %v", err)
		}
		for _, ch := range all {
			var n note
			if err := ch.Send(t.Context(), note{Said: "all at once"}); err != nil {
				t.Fatal(err)
			}
			if err := ch.Receive(t.Context(), &n); err != nil || n.Said != "all at once" {
				t.Fatalf("one of them came to %+v (%v)", n, err)
			}
			_ = ch.Close()
		}
	}
}

// NOTHING OF A PROCESS STAYS WITH ITS ENGINE, neither of one that has ended nor of one that never
// was ready: with a new process for each email it would run out of descriptors.
func TestAnEngineKeepsNothingOfAProcess(t *testing.T) {
	files := func() int {
		there, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(there)
	}
	starts := func() {
		if p, err := here.start(t.Context(), Command{Name: "many", Memory: 256 << 20}); err != nil {
			t.Fatal(err)
		} else if err := p.Close(); err != nil {
			t.Error(err)
		}
		if _, err := here.start(t.Context(), Command{Name: "leaves", Memory: 256 << 20}); err == nil {
			t.Error("one that leaves was ready")
		}
	}
	starts() // what an engine opens once is there after it
	// Go closes what is left behind too, whenever it collects its garbage.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	was := files()
	starts()
	for range 1000 { // the last is closed a moment after its process is told to have ended
		if files() <= was {
			return
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	t.Errorf("its engine has %d descriptors, and had %d", files(), was)
}

// engine is an engine that starts a process, says which it is, and stays.
func engine() {
	p, err := hurried.start(context.Background(), Command{Name: "hurried", Memory: 256 << 20, CPU: 2 * time.Second})
	if err != nil {
		panic(err)
	}
	if _, err := set(context.Background(), p, os.Args[2], nil); err != nil {
		panic(err)
	}
	fmt.Println(p.cmd.Process.Pid)
	select {}
}

func init() { standIns["engine"] = engine }

// A PROCESS ENDS WITH ITS ENGINE, however that ends, whether its jobs hear of it or not. One
// that computes on has the rest of its time.
func TestAnEngineThatGoesAway(t *testing.T) {
	for _, what := range []string{"nothing", "stay", "compute"} {
		t.Run(what, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "engine", what)
			cmd.Stderr = os.Stderr
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(out).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			pid := strings.TrimSpace(line)
			if !lives(pid) {
				t.Fatalf("the process %s has ended before its engine", pid)
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			for lives(pid) {
				time.Sleep(time.Millisecond) //fixedwait:liveness
			}
		})
	}
}

// lives is whether a process still runs. One that waits for somebody to ask how it ended
// does not.
func lives(pid string) bool {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	_, state, found := strings.Cut(string(stat), ") ")
	return err == nil && found && !strings.HasPrefix(state, "Z") && !strings.HasPrefix(state, "X")
}

// Nothing is started that has no name, no memory or less than no time.
func TestAProcessThatCannotBe(t *testing.T) {
	for _, c := range []Command{{Memory: 1}, {Name: "echo"}, {Name: "echo", Memory: -1}, {Name: "echo", Memory: 1, CPU: -1}} {
		if _, err := here.start(t.Context(), c); err == nil || !strings.Contains(err.Error(), "needs a name and memory") {
			t.Errorf("%+v came to %v", c, err)
		}
	}
	// And nobody runs one by hand.
	for _, args := range [][]string{nil, {"-memory=1", "-cpus=0"}, {"-fly"}} {
		if err := Run("echo", args, nil); err == nil || err.Error() != "crewlet echo is not for people: the engine starts it to read what strangers send" {
			t.Errorf("run by hand with %q it came to %v", args, err)
		}
	}
}
