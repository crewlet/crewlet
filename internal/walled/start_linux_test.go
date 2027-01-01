package walled

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/programtest"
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
	// It is behind the filter, with every right of its engine's.
	"keeps its rights": func(line *Channel) {
		withoutPrivileges()
		if err := seccomp(talking(uint32(os.Getpid()))); err != nil {
			panic(err)
		}
		_ = line.Send(context.Background(), report{Tries: allRefused(landlocked)})
		_, _ = io.Copy(io.Discard, os.Stdin)
	},
	// One thread of it is held as a whole process is to be, the first that whoever looks
	// comes to.
	"is held in part": func(line *Channel) {
		withoutPrivileges()
		if _, err := giveUpRights(""); err != nil {
			panic(err)
		}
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
	standIns["entitled"], standIns["keeper"], standIns["closed"] = entitledEngine, keeper, closed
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

// entitledEngine is an engine that can have rights of root's. It says which it has, starts the
// process it is told, and says which that has. Where capset is to be answered in another way, it
// is behind a filter that does.
func entitledEngine() {
	fmt.Println(rights(os.Getpid()))
	how, err := strconv.ParseUint(os.Args[3], 10, 32)
	if err != nil {
		panic(err)
	}
	if how != allow {
		behindOwn(slices.Concat([]unix.SockFilter{bpfLoad(callNumber)}, each(uint32(how), unix.SYS_CAPSET),
			[]unix.SockFilter{bpfEnd(allow)})...)
	}
	p, err := here.start(context.Background(), Command{Name: os.Args[2], Memory: 256 << 20})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rights(p.cmd.Process.Pid))
}

// keeper starts itself again with a folder that is left to it, and says what the file in there
// holds and what it is told the folder is called.
func keeper() {
	b, err := os.ReadFile(filepath.Join(os.Args[2], "kept"))
	if err == nil && len(os.Args) == 3 {
		err = StartAgain(Keep{Dir: os.Args[2]}, func(_, dir string) []string { return []string{"keeper", dir, "again"} })
	}
	fmt.Printf("%q in %s (%v)\n", b, os.Args[2], err)
}

// closed starts itself again from a binary that nobody may execute by then, as somebody else's can
// be to root that has given up its rights, and says what came of it.
func closed() {
	if err := os.Chmod(os.Args[0], 0); err != nil {
		panic(err)
	}
	fmt.Print(StartAgain(Keep{}, func(string, string) []string { return []string{"first thread"} }))
}

// rights are those of root's that the threads of a process have, each set of them once.
func rights(pid int) string {
	statuses, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", pid))
	var has []string
	for _, status := range statuses {
		b, _ := os.ReadFile(status)
		for line := range strings.Lines(string(b)) {
			// What it could be given (CapBnd) is not what it has.
			if strings.HasPrefix(line, "Cap") && !strings.HasPrefix(line, "CapBnd") {
				has = append(has, strings.Join(strings.Fields(line), " "))
			}
		}
	}
	slices.Sort(has)
	return strings.Join(slices.Compact(has), ", ")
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

// A RIGHT OF ROOT'S IS SEEN IN WHICHEVER SET A THREAD HAS IT. One that it could be given
// (CapBnd) is none that it has.
func TestARightIsSeen(t *testing.T) {
	const thread = "Name:\tcrewlet\nCapInh:\t%016x\nCapPrm:\t%016x\nCapEff:\t%016x\nCapBnd:\t000001ffffffffff\nCapAmb:\t%016x\n"
	if entitled(fmt.Appendf(nil, thread, 0, 0, 0, 0)) {
		t.Error("one that has none is seen to have one")
	}
	for set := range 4 {
		for _, right := range []uint64{1 << unix.CAP_NET_BIND_SERVICE, 1 << unix.CAP_SYS_ADMIN, 1<<41 - 1, 1 << 63} {
			sets := make([]any, 4)
			for i := range sets {
				sets[i] = uint64(0)
			}
			sets[set] = right
			if !entitled(fmt.Appendf(nil, thread, sets...)) {
				t.Errorf("one that has %x in its set %d is seen to have none", right, set)
			}
		}
	}
	if !entitled(nil) {
		t.Error("one that says nothing is seen to have none")
	}
}

// aUser is whoever runs these cases, or somebody else where that is root.
var aUser = cmp.Or(os.Getuid(), 1000)

// saidAs is what a stand-in says that the user uid starts, who has these rights of root's. An
// ordinary user can be root in a user namespace of his own, or have such a right there. It is
// nothing where this machine lets nobody have one, or where root runs this for somebody else.
func saidAs(t *testing.T, uid int, rights []uintptr, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Stderr = os.Stderr
	himself := uid == os.Getuid() && rights == nil
	if !himself {
		if os.Getuid() == 0 {
			t.Logf("root runs this, and not the user %d", uid)
			return ""
		}
		is := func(id int) []syscall.SysProcIDMap {
			return []syscall.SysProcIDMap{{ContainerID: uid, HostID: id, Size: 1}}
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER,
			UidMappings: is(os.Getuid()), GidMappings: is(os.Getgid()), AmbientCaps: rights}
	}
	said, err := cmd.Output()
	if ended := (*exec.ExitError)(nil); err != nil && !himself && !errors.As(err, &ended) {
		t.Logf("this machine lets nobody have a user namespace of his own: %v", err)
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(said)
}

// A PROCESS HAS NONE OF ROOT'S RIGHTS, whoever its engine runs as, or there is no process, and why
// is said. One whose engine has none does not ask to give them up: a service's filter can end
// whoever does (SystemCallFilter=~@privileged).
func TestAProcessHasNoRightOfRoots(t *testing.T) {
	const none = "CapAmb: 0000000000000000, CapEff: 0000000000000000, CapInh: 0000000000000000, CapPrm: 0000000000000000"
	const starting = "starting crewlet %s behind its walls: "
	for _, c := range []struct {
		engine int       // the user it runs as
		rights []uintptr // those it is given beside, as by its unit (AmbientCapabilities)
		starts string
		capset uint32 // how that call is answered
		want   string // which rights the process has, or why there is none
	}{
		{aUser, nil, "many", unix.SECCOMP_RET_KILL_PROCESS, none},
		{aUser, []uintptr{unix.CAP_NET_BIND_SERVICE}, "many", allow, none},
		{0, nil, "many", allow, none},
		{0, nil, "many", refuse, fmt.Sprintf(starting, "many") +
			"giving up root's rights, for which a filter around the engine has to let it call capset: operation not permitted"},
		{aUser, []uintptr{unix.CAP_NET_BIND_SERVICE}, "many", unix.SECCOMP_RET_KILL_PROCESS, fmt.Sprintf(starting, "many") +
			"a system call filter ended its process: one around the engine has to allow seccomp, landlock_create_ruleset, " +
			"landlock_add_rule, landlock_restrict_self and, where the engine has a right of root's, capset (the kernel's audit " +
			"log names the call that it ended it for)"},
		{0, nil, "keeps its rights", allow, fmt.Sprintf(starting, "keeps its rights") +
			"the lock on this process does not hold: a thread of it has rights of root's (Linux " + release() + ")"},
	} {
		said := saidAs(t, c.engine, c.rights, "entitled", c.starts, strconv.FormatUint(uint64(c.capset), 10))
		if said == "" {
			continue
		}
		has, came, _ := strings.Cut(strings.TrimSpace(said), "\n")
		if entitled := c.engine == 0 || c.rights != nil; !strings.HasPrefix(has, "CapAmb") || (has != none) != entitled {
			t.Errorf("the engine of the user %d, given %v, has the rights %q", c.engine, c.rights, has)
		}
		if came != c.want {
			t.Errorf("starting %q, the engine of the user %d with %v came to %q, want %q", c.starts, c.engine, c.rights, came, c.want)
		}
	}
}

// AN END THAT NOBODY KNOWS IS NOT TOLD AS A FILTER'S, as that of a process which something else
// here has waited for.
func TestAnEndThatIsNotKnown(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Wait4(cmd.Process.Pid, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); !errors.Is(err, unix.ECHILD) {
		t.Fatalf("waiting for it once more came to %v, want %v", err, unix.ECHILD)
	}
	if err := Filtered(cmd.ProcessState); err != nil {
		t.Errorf("it is told as %q", err)
	}
}

// A PROCESS GETS AT THE FOLDER THAT IS LEFT TO IT, also where its engine does so by a right of
// root's alone: it is in there before it gives that up, and is told another name for it.
func TestAProcessGetsAtItsFolder(t *testing.T) {
	above := t.TempDir()
	dir := filepath.Join(above, "own")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kept"), []byte("this"), 0o600); err != nil {
		t.Fatal(err)
	}
	const roots = `"this" in /proc/self/cwd (<nil>)` + "\n"
	for uid, want := range map[int]string{aUser: `"this" in ` + dir + " (<nil>)\n", 0: roots} {
		if said := saidAs(t, uid, nil, "keeper", dir); said != "" && said != want {
			t.Errorf("the process of the user %d came to %q, want %q", uid, said, want)
		}
	}
	if err := os.Chmod(above, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(above, 0o700) }() //nolint:gosec // a folder of this case's
	if said := saidAs(t, 0, nil, "keeper", dir); strings.HasPrefix(said, `"" in `+dir) {
		t.Logf("this machine gives root of a user namespace no such right: %s", said)
	} else if said != "" && said != roots {
		t.Errorf("root's process came to %q below a closed folder, want %q", said, roots)
	}
}

// A BINARY THAT A PROCESS MAY NOT START AGAIN IS NAMED, with what there is to do.
func TestABinaryThatIsClosed(t *testing.T) {
	b, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "crewlet")
	if err := programtest.WriteFile(binary, b, 0o700); err != nil {
		t.Fatal(err)
	}
	want := "starting itself again, with no right of root's: permission denied: " + binary +
		" has to be root's own, or executable for everybody (chmod a+x)"
	if said, err := exec.CommandContext(t.Context(), binary, "closed").Output(); err != nil || string(said) != want {
		t.Errorf("starting it again came to %q (%v), want %q", said, err, want)
	}
}

// A FILE THAT ROOT'S PROCESS MAY NOT READ IS TOLD WITH WHAT THERE IS TO DO, also where a dynamic
// loader met it, which has no error but its words. Anybody else's process may read what its engine
// may, so nothing is said there.
func TestAFileThatIsClosed(t *testing.T) {
	const todo = " (this process has none of root's rights: what it reads has to be root's own, or open to everybody with the " +
		"folders above it, chmod -R o+rX)"
	opened := fmt.Errorf("opening /a for a Landlock rule: %w", unix.EACCES)
	loaded := errors.New("libonnxruntime.so: cannot open shared object file: Permission denied")
	for _, c := range []struct {
		uid  int
		err  error
		told string
	}{
		{0, opened, todo}, {0, loaded, todo}, {1000, opened, ""}, {1000, loaded, ""},
		{0, unix.ENOENT, ""}, {0, unix.EPERM, ""}, // the second is a filter's answer
	} {
		if told := closedTo(c.uid, c.err); told.Error() != c.err.Error()+c.told || !errors.Is(told, c.err) {
			t.Errorf("the user %d is told %q as %q", c.uid, c.err, told)
		}
	}
}

// A PROCESS'S FOLDER IS CALLED WHAT ITS ENGINE CALLS IT, whatever the process was told.
func TestAFolderIsCalledByItsName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for said, want := range map[string]string{
		"open " + Here + "/a: no such file": "open " + dir + "/a: no such file",
		"open /b: no such file":             "open /b: no such file",
	} {
		if got := NameFolder(errors.New(said)); got.Error() != want {
			t.Errorf("%q is told as %q, want %q", said, got, want)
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
