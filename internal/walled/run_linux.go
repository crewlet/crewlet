package walled

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// settings are what a process is started with. NONE OF IT IS SECRET, since whoever lists
// the machine's processes reads their arguments.
type settings struct {
	// again is whether it has started itself again ([StartAgain]).
	again bool

	// memory is [Command.Memory], and cpus how many processors it uses at once.
	memory int64
	cpus   int
}

func (s *settings) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.BoolVar(&s.again, "again", false, "started by itself, behind its walls")
	fs.Int64Var(&s.memory, "memory", 0, "the bytes it may map for its work")
	fs.IntVar(&s.cpus, "cpus", 1, "the processors to use")
	return fs
}

// args are what [settings.flags] reads these settings from.
func (s *settings) args() []string {
	return []string{"-again=" + strconv.FormatBool(s.again), "-memory=" + strconv.FormatInt(s.memory, 10),
		"-cpus=" + strconv.Itoa(s.cpus)}
}

// report is what a process says of its walls. It has read nothing of a stranger's yet.
type report struct {
	// Failed is why it is not behind them.
	Failed string `json:"failed,omitempty"`
	// Tries is what became of each try to get past them, on each of the threads that
	// tried ([tryAll]).
	Tries []map[string]string `json:"tries,omitempty"`
}

// Run is the whole of a process that [Start] starts, under the command name with the
// arguments args: it goes behind its walls, tries to get past them and says what came of
// that, and does job for each channel until its engine closes the line. It returns then,
// and the process is to end.
func Run(name string, args []string, job Job) error { return standard.run(name, args, job) }

func (on terms) run(name string, args []string, job Job) error {
	var s settings
	fs := s.flags(name)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil || s.memory <= 0 || s.cpus <= 0 {
		return fmt.Errorf("crewlet %s is not for people: the engine starts it to read what strangers send", name)
	}
	// Its end is its engine's: a stop reaches every process of a service and of a
	// terminal, and what is under way here is to be told first.
	signal.Ignore(syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	line := newChannel(os.Stdin)
	failed := func(err error) error {
		_ = line.Send(context.Background(), report{Failed: err.Error()})
		return err
	}
	if !s.again {
		if err := holdStacks(); err != nil {
			return failed(err)
		}
		// Its engine holds it to its memory, before there is anything to read
		// ([Process.limit]).
		return failed(StartAgain(Keep{Must: on.must}, func(string, string) []string {
			s.again = true
			return append([]string{name}, s.args()...)
		}))
	}
	if err := endOnTime(); err != nil {
		return failed(err)
	}
	runtime.GOMAXPROCS(s.cpus)
	collectBefore(s.memory)
	var at targets
	if err := line.Receive(context.Background(), &at); err != nil {
		return failed(err)
	}
	came, err := tryAll(at, on.must, func() error {
		return seccomp(talking(uint32(os.Getpid()))) //nolint:gosec // a process id
	})
	if err != nil {
		return failed(err)
	}
	if err := line.Send(context.Background(), report{Tries: came}); err != nil {
		return err
	}
	return on.serve(line.sock, job)
}

// threadStack is what each thread takes of the process's addresses for its stack, as on any
// Linux where nobody says otherwise.
const threadStack = 8 << 20

// holdStacks has every thread take [threadStack] once this process has started itself again.
// The C library goes by RLIMIT_STACK as a process starts, which would be the engine's: with 64
// MiB there, four threads would take a [Command.Memory] of 256 between them.
func holdStacks() error {
	var was unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_STACK, &was); err != nil {
		return fmt.Errorf("reading how long its stacks may be: %w", err)
	}
	long := min(threadStack, was.Max)
	if err := unix.Setrlimit(unix.RLIMIT_STACK, &unix.Rlimit{Cur: long, Max: long}); err != nil {
		return fmt.Errorf("holding its stacks to %d KiB: %w", long>>10, err)
	}
	return nil
}

// endOnTime has SIGXCPU end this process, as it does where nobody asks for it. The kernel
// sends it to one that has computed for as long as it may ([Command.CPU]), and Go takes it
// and goes on. Its engine then sees what ended it, and need not guess ([Process.limit]).
func endOnTime() error {
	var plain [4]uint64 // the kernel's struct sigaction: no handler, flags, restorer or mask
	if _, _, errno := unix.RawSyscall6(unix.SYS_RT_SIGACTION, uintptr(unix.SIGXCPU),
		uintptr(unsafe.Pointer(&plain)), 0, unsafe.Sizeof(plain[3]), 0, 0); errno != 0 {
		return fmt.Errorf("having its end told once its time of computing is over: %w", errno)
	}
	return nil
}

// collectBefore has Go collect its garbage before the kernel refuses the process more than
// room bytes. It would else let as much gather as there is in use, and a process with
// 512 MiB died of that with 300 in use. With this it kept 350.
func collectBefore(room int64) {
	var has runtime.MemStats
	runtime.ReadMemStats(&has)
	// Three quarters: the rest is for the pieces of its heap that are part empty, and
	// for the stacks of its threads.
	debug.SetMemoryLimit(int64(has.Sys-has.HeapReleased) + room/4*3) //nolint:gosec // a process's memory
}

// serve does job for each channel the engine opens, until that closes the line. It then
// tells the jobs under way, and gives them time to end.
func (on terms) serve(line *os.File, job Job) error {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var jobs sync.WaitGroup
	var err error
	for {
		var ends []*os.File
		if ends, err = handed(line); err != nil {
			break
		}
		if len(ends) > 0 {
			jobs.Go(func() { do(ctx, job, ends) })
		}
	}
	stop()
	over := make(chan struct{})
	go func() { jobs.Wait(); close(over) }()
	select {
	case <-over:
	case <-time.After(2 * on.settling):
		// For an engine that is gone. One that is there has ended this process by now,
		// and knows that jobs were cut ([Process.Stop]).
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("reading what its engine hands over: %w", err)
}

// do runs one job, and then ends its channel and its connection.
func do(ctx context.Context, job Job, ends []*os.File) {
	ch := newChannel(ends[0]).ahead()
	defer func() { _ = ch.Close() }()
	ch.told = func(_ context.Context, err error) error {
		if errors.Is(err, errSilent) {
			return io.EOF // the engine's way to give a channel up
		}
		return err
	}
	var conn *net.TCPConn
	if len(ends) > 1 {
		c, err := net.FileConn(ends[1])
		_ = ends[1].Close()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		conn, _ = c.(*net.TCPConn)
	}
	job(ctx, ch, conn)
	_ = ch.out.use(ctx, func() error { return ch.write(kindEnd, make([]byte, headBytes)) })
}

// handed waits for the next channel, and returns this side's end of it, with its connection
// where it has one. It returns none where there were no descriptors left for them: the
// kernel has closed them, which is how the engine hears.
func handed(line *os.File) ([]*os.File, error) {
	raw, err := line.SyscallConn()
	if err != nil {
		return nil, err
	}
	var n, with, flags int
	var refused error
	control := make([]byte, unix.CmsgSpace(2*4)) // two descriptors
	err = raw.Read(func(fd uintptr) bool {
		n, with, flags, _, refused = unix.Recvmsg(int(fd), make([]byte, 1), control, unix.MSG_CMSG_CLOEXEC)
		return !errors.Is(refused, unix.EAGAIN)
	})
	switch {
	case err != nil:
		return nil, err
	case refused != nil:
		return nil, refused
	case n == 0:
		return nil, io.EOF
	}
	messages, err := unix.ParseSocketControlMessage(control[:with])
	if err != nil {
		return nil, err
	}
	var ends []*os.File
	for _, m := range messages {
		fds, err := unix.ParseUnixRights(&m)
		if err != nil {
			return nil, err
		}
		for _, fd := range fds {
			ends = append(ends, os.NewFile(uintptr(fd), "channel"))
		}
	}
	if flags&unix.MSG_CTRUNC != 0 {
		for _, end := range ends {
			_ = end.Close()
		}
		return nil, nil
	}
	return ends, nil
}
