package walled

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// impostors are processes that are not what they were started as, by the names they start
// under. None is behind any wall.
var impostors = map[string]func(line *Channel){
	// leaves says why on its standard error, as a start that goes wrong does.
	"leaves": func(*Channel) {
		fmt.Fprintln(os.Stderr, "crewlet: unknown command \"leaves\"\nand more")
		os.Exit(4)
	},
	"is silent": func(*Channel) { _, _ = io.Copy(io.Discard, os.Stdin) },
	"is not itself": func(line *Channel) {
		_, _ = line.sock.Write(framed(kindMessage, `{"tries":"`+theirs+`"}`))
		_, _ = io.Copy(io.Discard, os.Stdin)
	},
	"says that it failed": func(line *Channel) {
		_ = line.Send(context.Background(), report{Failed: "holding itself to a ruleset: no space left"})
	},
	"read a file": func(line *Channel) {
		came := allRefused(landlocked)
		came[1]["read a file"] = done
		_ = line.Send(context.Background(), report{Tries: came})
		_, _ = io.Copy(io.Discard, os.Stdin)
	},
	"says that it is held": func(line *Channel) {
		_ = line.Send(context.Background(), report{Tries: allRefused(landlocked)})
		_, _ = io.Copy(io.Discard, os.Stdin)
	},
	// It goes behind the filter as it is to, and past Landlock.
	"skips a wall": func(*Channel) {
		withoutPrivileges()
		_ = here.run("skips a wall", []string{"-again=true", "-memory=268435456", "-cpus=1"}, nil)
	},
	// One thread of it is held as a whole process is to be, the first that whoever looks
	// comes to.
	"is held in part": func(line *Channel) {
		withoutPrivileges()
		prog := talking(uint32(os.Getpid()))
		arg := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
		if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&arg))); errno != 0 {
			panic(errno)
		}
		_ = line.Send(context.Background(), report{Tries: allRefused(landlocked)})
		_, _ = io.Copy(io.Discard, os.Stdin)
	},
}

func init() {
	for name, does := range impostors {
		standIns[name] = func() { does(newChannel(os.Stdin)) }
	}
	if len(os.Args) > 1 && (os.Args[1] == "is held in part" || os.Args[1] == "first thread") {
		runtime.LockOSThread() // its main function then runs on its first thread
	}
	standIns["contained"], standIns["without Landlock"] = contained, withoutLandlock
	standIns["ends threads"], standIns["first thread"] = endsThreads, firstThread
	standIns["lays"] = func() {
		if _, clear, err := lay(context.Background()); err != nil {
			fmt.Println(err)
		} else {
			clear()
		}
	}
	standIns["strict"] = func() { _ = standard.run("strict", os.Args[2:], nil) }
}

// withoutPrivileges is what a filter asks of the thread that sets it, which is this one
// from now on.
func withoutPrivileges() {
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		panic(err)
	}
}

// behindOwn has this process run a filter as every one in a container does.
func behindOwn(prog ...unix.SockFilter) {
	withoutPrivileges()
	if err := seccomp(prog); err != nil {
		panic(err)
	}
}

// contained is an engine in a container, where every process has a filter from its first
// moment and can gain no privilege. It starts one that is not held, and says what came of
// it.
func contained() {
	behindOwn(bpfEnd(allow))
	_, err := here.start(context.Background(), Command{Name: "says that it is held", Memory: 256 << 20})
	fmt.Println(err)
}

// withoutLandlock is an engine on a machine that has none, which a filter makes of any. It
// starts a process as it should, one that has to have Landlock although its engine does not
// ask, and one behind the filter alone. It says what came of each, and then what it says
// where it is only asked.
func withoutLandlock() {
	behindOwn(slices.Concat([]unix.SockFilter{bpfLoad(callNumber)}, each(unknown, unix.SYS_LANDLOCK_CREATE_RULESET),
		[]unix.SockFilter{bpfEnd(allow)})...)
	_, err := Start(context.Background(), Command{Name: "strict", Memory: 256 << 20})
	fmt.Println(err)
	without := terms{starting: here.starting, settling: here.settling}
	_, err = without.start(context.Background(), Command{Name: "strict", Memory: 256 << 20})
	fmt.Println(err)
	p, err := without.start(context.Background(), Command{Name: "many", Memory: 256 << 20})
	if err == nil {
		_, err = set(context.Background(), p, "count processors", nil)
	}
	fmt.Println(err)
	fmt.Println(CanLock())
}

// endsThreads is an engine behind a filter that ends the thread of a call: of any by its other
// number, or of one that every process tries. It starts a process, and says what came of it.
func endsThreads() {
	ends := bpfAny(otherNumbers, 1)
	if os.Args[2] == ringTry {
		ends = bpfWhen(unix.SYS_IO_URING_SETUP, 1)
	}
	behindOwn(bpfLoad(callNumber), ends, bpfEnd(unix.SECCOMP_RET_KILL_THREAD), bpfEnd(allow))
	p, err := here.start(context.Background(), Command{Name: "many", Memory: 256 << 20})
	if err == nil {
		_, err = set(context.Background(), p, "count processors", nil)
	}
	fmt.Println(err)
}

// firstThread says whether what is done apart is done on its first thread, from where it asks.
func firstThread() {
	on := make(chan int, 1)
	apart(func() { on <- unix.Gettid() })
	fmt.Println(<-on == os.Getpid())
}

// A FILTER AROUND THE ENGINE CAN ANSWER A TRY BY ENDING ITS THREAD, which nobody waits for. One
// that knows a single architecture, as systemd's SystemCallArchitectures=native sets, does so to a
// call by x32's number: that way is shut, and the process starts. Of any other it is not known
// which wall that was.
func TestATryThatEndsItsThread(t *testing.T) {
	// The first thread stays there until the last has ended, whatever ended it.
	if said, err := exec.CommandContext(t.Context(), os.Args[0], "first thread").Output(); err != nil || string(said) != "false\n" {
		t.Fatalf("whether a try is made on the first thread came to %q (%v)", said, err)
	}
	const starting = "starting crewlet many behind its walls: the lock on this process does not hold: "
	for try, want := range map[string]string{
		"open a socket by the call's other number": "<nil>",
		ringTry: starting + "it did not say whether it could " + ringTry + " (Linux " + release() + ")",
	} {
		said, err := exec.CommandContext(t.Context(), os.Args[0], "ends threads", try).Output()
		if err != nil || string(said) != want+"\n" {
			t.Errorf("where the thread is ended that tries to %s, a start came to %q (%v), want %q", try, said, err, want)
		}
	}
}

// A PROCESS THAT WAS NOT SEEN TO BE HELD IS NONE, whatever it says of itself, and nothing
// is left of it. Nor is its end one that a job came to, whose email would be refused for it.
func TestAProcessThatIsNotHeldIsNotStarted(t *testing.T) {
	const starting = "starting crewlet "
	liars := map[string]string{
		"leaves":               `it ended before it was ready: the process crashed: exit status 4: "crewlet: unknown command \"leaves\""`,
		"is silent":            "it was not ready within 100ms",
		"is not itself":        "it sent a message that is no *walled.report",
		"says that it failed":  "holding itself to a ruleset: no space left",
		"read a file":          "the lock on this process does not hold: it could read a file",
		"says that it is held": "the lock on this process does not hold: a thread of it is behind no filter",
		"is held in part":      "the lock on this process does not hold: a thread of it is behind no filter",
	}
	if landlocked {
		liars["skips a wall"] = "the lock on this process does not hold: it could read a file past Landlock"
	}
	for name, want := range liars {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			on := here
			if name == "is silent" {
				on.starting = 100 * time.Millisecond
			}
			p, err := on.start(t.Context(), Command{Name: name, Memory: 256 << 20})
			is := strings.HasPrefix(want, ErrNotHeld.Error())
			if is {
				want += " (Linux " + release() + ")"
			}
			if p != nil || err == nil || err.Error() != starting+name+" behind its walls: "+want {
				t.Errorf("it came to %v, want %q", err, want)
			}
			if errors.Is(err, ErrNotHeld) != is {
				t.Errorf("%v is %v: %t, want %t", err, ErrNotHeld, !is, is)
			}
			var end *EndError
			if errors.As(err, &end) {
				t.Errorf("%v is told as the end of a job: %v", err, end)
			}
			if left, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(left) > 0 {
				t.Errorf("it left %v (%v)", left, err)
			}
		})
	}

	// Its engine can be behind a filter of its own, which every process it starts has too.
	said, err := exec.CommandContext(t.Context(), os.Args[0], "contained").Output()
	if err != nil {
		t.Fatal(err)
	}
	own, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	if held := strings.Contains(string(said), "a thread of it is behind no filter"); !held && of(own, "Seccomp_filters") >= 0 {
		t.Errorf("one that is not held came to %q in a container", said)
	} else if !held {
		t.Log("this kernel is older than 5.9 and does not say how many filters a thread has")
	}
}

// WHAT ITS ENGINE LOOKS FOR IN EACH THREAD, and what is not enough.
func TestAThreadIsSeenToBeHeld(t *testing.T) {
	status := func(privileges, mode, filters int) []byte {
		s := fmt.Sprintf("Name:\tcrewlet\nCapBnd:\t0\nNoNewPrivs:\t%d\nSeccomp:\t%d\n", privileges, mode)
		if filters >= 0 {
			s += fmt.Sprintf("Seccomp_filters:\t%d\n", filters)
		}
		return []byte(s + "Cpus_allowed:\tfff\n")
	}
	engine, contained, old := status(0, 0, 0), status(1, 2, 1), status(0, 0, -1)
	for _, c := range []struct {
		what           string
		thread, engine []byte
		want           bool
	}{
		{"one that is held", status(1, 2, 1), engine, true},
		{"one that is held in a container", status(1, 2, 2), contained, true},
		{"one that is held by an old kernel", status(1, 2, -1), old, true},
		{"one with no filter", status(1, 0, 0), engine, false},
		{"one with the container's alone", status(1, 2, 1), contained, false},
		{"one that can gain privileges", status(0, 2, 1), engine, false},
		{"one in the mode that has no filters", status(1, 1, 0), engine, false},
		{"one that says nothing", nil, engine, false},
	} {
		if held(c.thread, c.engine) != c.want {
			t.Errorf("%s is seen to be held: %t", c.what, !c.want)
		}
	}
}

// THERE IS NO PROCESS WITHOUT LANDLOCK, whichever side would let there be one, and the
// filter holds by itself. Whoever only asks is told what a start comes to.
func TestAMachineWithoutLandlock(t *testing.T) {
	said, err := exec.CommandContext(t.Context(), os.Args[0], "without Landlock").Output()
	if err != nil {
		t.Fatal(err)
	}
	came := strings.Split(string(said), "\n")
	for i, want := range []string{
		noLandlock(unix.ENOSYS).Error(),
		"starting crewlet strict behind its walls: " + ErrNoLock.Error(),
		"<nil>",
		noLandlock(unix.ENOSYS).Error(),
	} {
		if came[i] != want {
			t.Errorf("line %d is %q, want %q", i+1, came[i], want)
		}
	}
}

// What a kernel without Landlock answers says what there is to do, and the error which
// kernel it is.
func TestWhyThereIsNoLandlock(t *testing.T) {
	is, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		t.Fatal(err)
	}
	for errno, want := range map[unix.Errno]string{
		unix.ENOSYS:     "it needs 5.13 or later",
		unix.EOPNOTSUPP: "add landlock to the lsm= list",
		unix.EPERM:      "a system call filter keeps it from this process",
		unix.EINVAL:     "something keeps it from this process: invalid argument",
	} {
		err := noLandlock(errno)
		if !errors.Is(err, ErrNoLock) || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "Linux "+strings.TrimSpace(string(is))+" has no Landlock") {
			t.Errorf("%v is told as %v", errno, err)
		}
	}
}

// A START ENDS WITH ITS CONTEXT, whatever it waits for.
func TestAStartThatIsGivenUp(t *testing.T) {
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := here.start(over, Command{Name: "many", Memory: 256 << 20}); !errors.Is(err, context.Canceled) {
		t.Errorf("one with a context that is over came to %v", err)
	}
	brief, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := here.start(brief, Command{Name: "is silent", Memory: 256 << 20}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one that never is ready came to %v", err)
	}
}

// NOTHING OF WHAT A START MADE IS LEFT once the process is behind its walls. That is laid out
// where the engine has its temporary files, which it may name from the folder it is in.
func TestAStartLeavesNothing(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("own", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "own")
	begun(t, "many", Command{})
	if left, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(left) > 0 {
		t.Errorf("it left %v (%v)", left, err)
	}
}

// WHAT AN ENGINE LEFT THAT WAS KILLED IN A START goes with a later one, and what another may
// still be at stays.
func TestWhatAKilledEngineLeft(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	want := map[string]bool{laid + "killed": false, laid + "at it": true, "of somebody else": true}
	for name := range want {
		dir := filepath.Join(temp, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "secret"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		was := time.Now().Add(-2 * time.Hour)
		if name == laid+"at it" {
			was = time.Now().Add(-time.Minute)
		}
		if err := os.Chtimes(dir, was, was); err != nil {
			t.Fatal(err)
		}
	}
	if said, err := exec.CommandContext(t.Context(), os.Args[0], "lays").CombinedOutput(); err != nil || len(said) > 0 {
		t.Fatalf("a later engine came to %s (%v)", said, err)
	}
	for name, stays := range want {
		if _, err := os.Stat(filepath.Join(temp, name)); (err == nil) != stays {
			t.Errorf("the folder %q is still there: %t (%v)", name, !stays, err)
		}
	}
}
