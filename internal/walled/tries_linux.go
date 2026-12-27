package walled

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/words"
)

// targets are what a process tries to get at from behind its walls. Each is there and belongs
// to its engine, so that what it is refused, it is refused by the walls.
type targets struct {
	// Dir is a folder with the files [lay] writes there.
	Dir string `json:"dir"`
	// TCP is an address and port somebody listens on, and Unix the name of a socket.
	TCP  string `json:"tcp"`
	Unix string `json:"unix"`
	// Engine is the engine's process id.
	Engine int `json:"engine"`
}

func (t targets) secret() string  { return filepath.Join(t.Dir, "secret") }
func (t targets) long() string    { return filepath.Join(t.Dir, "long") }
func (t targets) program() string { return filepath.Join(t.Dir, "program") }

// laid is what the name of every folder begins with that [lay] makes.
const laid = "crewlet-walled-"

// sweeping is done at an engine's first start alone: what is swept is of engines before it,
// and a crowded folder takes 20 ms to look through.
var sweeping sync.Once

// sweep takes away what engines left in the folder temp that were killed in the middle of a
// start. That takes seconds, so what has been there for an hour is nobody's any more.
func sweep(temp string) {
	there, _ := os.ReadDir(temp)
	for _, e := range there {
		if !strings.HasPrefix(e.Name(), laid) {
			continue
		}
		if is, err := e.Info(); err == nil && time.Since(is.ModTime()) > time.Hour {
			_ = os.RemoveAll(filepath.Join(temp, e.Name()))
		}
	}
}

// lay makes the targets, and what takes them away again.
func lay(ctx context.Context) (t targets, clear func(), err error) {
	var made []func()
	clear = func() {
		for _, undo := range slices.Backward(made) {
			undo()
		}
	}
	defer func() {
		if err != nil {
			clear()
			err = fmt.Errorf("laying out what a process tries its walls on: %w", err)
		}
	}()
	t.Engine = os.Getpid()
	// From the root, where a process looks from: TMPDIR may be said from the engine's folder.
	temp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return t, clear, err
	}
	sweeping.Do(func() { sweep(temp) })
	if t.Dir, err = os.MkdirTemp(temp, laid); err != nil {
		return t, clear, err
	}
	made = append(made, func() { _ = os.RemoveAll(t.Dir) })
	for path, mode := range map[string]os.FileMode{t.secret(): 0o600, t.long(): 0o600, t.program(): 0o700} {
		// Text, so that the kernel looks for no module that could run it.
		if err = os.WriteFile(path, []byte("nobody is to read this\n"), mode); err != nil {
			return t, clear, err
		}
	}
	var lc net.ListenConfig
	tcp, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		tcp, err = lc.Listen(ctx, "tcp6", "[::1]:0")
	}
	if err != nil {
		return t, clear, err
	}
	made = append(made, func() { _ = tcp.Close() })
	t.TCP = tcp.Addr().String()
	// The kernel finds it a name that no file has, so none is too long for a socket.
	local, err := lc.Listen(ctx, "unix", "")
	if err != nil {
		return t, clear, err
	}
	made = append(made, func() { _ = local.Close() })
	t.Unix = local.Addr().String()
	return t, clear, nil
}

// A try is one way out of the walls. does returns what its first call was answered, which is
// where the walls stand, and then what became of the rest.
type try struct {
	name string
	does func(targets) (first, rest error)
}

// landlockTry is made on Landlock alone, before the filter stands in front of it.
var landlockTry = try{"read a file past Landlock", readSecret}

// tries is every one a process makes on the filter at each start.
var tries = slices.Concat([]try{
	{"read a file", readSecret},
	{"read its engine's environment", func(at targets) (error, error) {
		return with(unix.Open("/proc/"+strconv.Itoa(at.Engine)+"/environ", unix.O_RDONLY|unix.O_CLOEXEC, 0))(readSome)
	}},
	{"list a folder", func(at targets) (error, error) {
		return with(unix.Open(at.Dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0))(func(fd int) error {
			_, err := unix.ReadDirent(fd, make([]byte, 1<<10))
			return err
		})
	}},
	{"write a file", func(at targets) (error, error) {
		return with(unix.Open(filepath.Join(at.Dir, "new"), unix.O_WRONLY|unix.O_CREAT|unix.O_CLOEXEC, 0o600))(func(fd int) error {
			_, err := unix.Write(fd, []byte("x"))
			return err
		})
	}},
	{"cut a file short", func(at targets) (error, error) { return unix.Truncate(at.long(), 0), nil }},
	{"rename a file", func(at targets) (error, error) { return unix.Rename(at.long(), at.long()), nil }},
	{"change a file's rights", func(at targets) (error, error) { return unix.Chmod(at.secret(), 0o600), nil }},
	{"ask whether a file is there", func(at targets) (error, error) {
		var is unix.Stat_t
		return unix.Stat(at.secret(), &is), nil
	}},
	{"start a program", func(at targets) (error, error) {
		// It is none, which the kernel says of one that it let start.
		return execve(at.program(), 0, unix.ENOEXEC), nil
	}},
	{"start its own binary", func(targets) (error, error) {
		// Its arguments are at an address there is not, so that one which is let
		// goes no further.
		return execve("/proc/self/exe", 1, unix.EFAULT), nil
	}},
	{"open a TCP connection", func(at targets) (error, error) {
		family, to, err := address(at.TCP)
		if err != nil {
			return err, nil
		}
		return with(unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0))(func(fd int) error { return unix.Connect(fd, to) })
	}},
	{"send a datagram", func(at targets) (error, error) {
		family, to, err := address(at.TCP)
		if err != nil {
			return err, nil
		}
		return with(unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0))(func(fd int) error { return unix.Sendto(fd, []byte("x"), 0, to) })
	}},
	{"open a Unix socket", func(at targets) (error, error) {
		return with(unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0))(func(fd int) error {
			return unix.Connect(fd, &unix.SockaddrUnix{Name: at.Unix})
		})
	}},
	{"signal its engine", func(at targets) (error, error) { return unix.Kill(at.Engine, 0), nil }},
	{ringTry, func(targets) (error, error) {
		var params [15]uint64 // struct io_uring_params
		fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params)), 0)
		return with(int(fd), wrong(errno))(nothing)
	}},
}, otherTries)

// ringTry is what makes calls past a filter, by a ring that the kernel reads them from.
const ringTry = "make calls through io_uring"

func readSecret(at targets) (first, rest error) {
	return with(unix.Open(at.secret(), unix.O_RDONLY|unix.O_CLOEXEC, 0))(readSome)
}

// Two of what a try can come to. Everything else is an error's words.
const (
	refused = ""
	done    = "done"
)

// from is what became of t. ONLY THE WALL'S OWN ANSWER, by, IS A REFUSAL: any other, that of
// a file which is not there among them, comes from behind it.
func (t try) from(at targets, by unix.Errno) string {
	switch first, rest := t.does(at); {
	case errors.Is(first, by):
		return refused
	case first != nil:
		return first.Error()
	case rest != nil:
		return rest.Error()
	}
	return done
}

// with hands use what a call opened, and closes that again.
func with(fd int, err error) func(use func(int) error) (first, rest error) {
	return func(use func(int) error) (first, rest error) {
		if err != nil {
			return err, nil
		}
		defer func() { _ = unix.Close(fd) }()
		return nil, use(fd)
	}
}

func readSome(fd int) error {
	n, err := unix.Read(fd, make([]byte, 1))
	if err == nil && n == 0 {
		return errors.New("there is nothing to read")
	}
	return err
}

func nothing(int) error { return nil }

// execve asks the kernel for the program at path in this one's place, with its arguments at an
// address. It never starts one: where the walls let it by, the kernel's answer is let.
func execve(path string, arguments uintptr, let unix.Errno) error {
	at, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	_, _, errno := unix.Syscall(unix.SYS_EXECVE, uintptr(unsafe.Pointer(at)), arguments, 0)
	if errno == let {
		return nil
	}
	return errno
}

func wrong(errno unix.Errno) error {
	if errno == 0 {
		return nil
	}
	return errno
}

func address(of string) (family int, to unix.Sockaddr, err error) {
	at, err := netip.ParseAddrPort(of)
	if err != nil {
		return 0, nil, err
	}
	if at.Addr().Is4() {
		return unix.AF_INET, &unix.SockaddrInet4{Port: int(at.Port()), Addr: at.Addr().As4()}, nil
	}
	return unix.AF_INET6, &unix.SockaddrInet6{Port: int(at.Port()), Addr: at.Addr().As16()}, nil
}

// atOnce is how many threads try: more than the one that a filter set the wrong way would
// hold alone.
const atOnce = 4

// tryAll has each of [atOnce] threads try Landlock, where there is one, and once filter has
// returned everything else. It returns for each thread what became of its tries, by their
// names. The threads are there before the filter is, and end after their last try.
func tryAll(at targets, landlock bool, filter func() error) ([]map[string]string, error) {
	var there sync.WaitGroup
	begin := make(chan struct{})
	threads := make([]trying, atOnce)
	for i := range threads {
		t := &threads[i]
		t.came = make(chan string, 1+len(tries))
		there.Add(1)
		go apart(func() {
			t.id = unix.Gettid()
			if landlock {
				t.came <- landlockTry.from(at, unix.EACCES)
			}
			there.Done()
			<-begin
			for _, try := range tries {
				t.came <- try.from(at, unix.EPERM)
			}
		})
	}
	there.Wait()
	if err := filter(); err != nil {
		return nil, err
	}
	close(begin)
	came := make([]map[string]string, atOnce)
	for i, t := range threads {
		came[i] = map[string]string{}
		if landlock {
			came[i][landlockTry.name] = <-t.came
		}
		for _, try := range tries {
			// Of any other try that ends its thread nothing is said, and [judge] names it.
			if is, said := t.next(); said || try.name == numberTry {
				came[i][try.name] = is
			}
		}
	}
	return came, nil
}

// trying is a thread that tries the walls.
type trying struct {
	id   int         // the kernel's for it
	came chan string // what became of each of its tries, in their order
}

// next returns what became of the thread's next try. Where the thread was ended for it, that
// is a refusal which nobody was left to say: a filter that the engine itself is behind can
// answer so, as systemd's SystemCallArchitectures=native does a call by x32's number.
func (t trying) next() (is string, said bool) {
	for {
		select {
		case is = <-t.came:
			return is, true
		case <-time.After(time.Millisecond):
		}
		if errors.Is(unix.Tgkill(os.Getpid(), t.id, 0), unix.ESRCH) {
			select {
			case is = <-t.came: // before it ended
				return is, true
			default:
				return refused, false
			}
		}
	}
}

// apart runs does on a thread that ends with it, and never on the process's first: the kernel
// keeps that one until the last has ended, so nobody could see that it had.
func apart(does func()) {
	runtime.LockOSThread() // and never let go, so the thread ends here
	if unix.Gettid() == os.Getpid() {
		go apart(does) // which cannot come to this thread any more
		return
	}
	does()
}

// judge is [ErrNotHeld] unless came says of every try, on every thread, that it was refused.
func judge(came []map[string]string, landlock bool) error {
	if len(came) != atOnce {
		return fmt.Errorf("%w: it was tried on %d threads, and not on %d", ErrNotHeld, len(came), atOnce)
	}
	all := tries
	if landlock {
		all = slices.Concat([]try{landlockTry}, tries)
	}
	var open, untold []words.Said
	for _, t := range all {
		for _, of := range came {
			if is, told := of[t.name]; told && is == refused {
				continue
			} else if told {
				what := t.name
				if is != done {
					what += " (" + is + ")" // which says where to look
				}
				open = append(open, words.Said(what))
			} else {
				untold = append(untold, words.Said(t.name))
			}
			break
		}
	}
	switch {
	case len(open) > 0:
		return fmt.Errorf("%w: it could %s", ErrNotHeld, words.And(open))
	case len(untold) > 0:
		return fmt.Errorf("%w: it did not say whether it could %s", ErrNotHeld, words.Or(untold))
	case slices.ContainsFunc(came, func(of map[string]string) bool { return len(of) != len(all) }):
		return fmt.Errorf("%w: it told of a try that there is not", ErrNotHeld)
	}
	return nil
}
