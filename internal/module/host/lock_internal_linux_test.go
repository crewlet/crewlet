package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/walled"
)

func init() {
	probe = probeTheWalls
	if len(os.Args) > 1 && os.Args[1] == "filtered" {
		filtered()
	}
}

// filtered is a worker that is ended at its first call, as a filter around the engine can do.
func filtered() {
	runtime.LockOSThread()
	kills := unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		panic(err)
	}
	panic(unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&unix.SockFprog{Len: 1, Filter: &kills})), 0, 0))
}

// otherNumbers is the bit in the second number that a call has on amd64, x32's
// (__X32_SYSCALL_BIT), and 0 where a call has one.
var otherNumbers = map[string]uintptr{"amd64": 1 << 30}[runtime.GOARCH]

// tried is what one worker found it could still do: an error's words, or "done".
type tried map[string]string

// probed is what a worker tells its case, a line each on its standard error.
type probed struct {
	// Behind is "landlock" for what was tried before anything else, and "filters"
	// for what was tried once the program was loaded.
	Behind string `json:"behind"`
	Tried  tried  `json:"tried"`
	Env    int    `json:"env"`
	Three  bool   `json:"three"` // whether descriptor 3 is the case's file
}

// probeTheWalls is a worker that tries, as soon as it has started again behind
// Landlock, all that a module's program is not to do, and once more when its filters
// are on, from another thread than the one that set them.
func probeTheWalls() {
	var is settings
	if err := is.flags().Parse(os.Args[2:]); err != nil || !is.again {
		return
	}
	var given struct{ Address, Outside, Inode string }
	if err := json.Unmarshal([]byte(os.Getenv(probeEnv)), &given); err != nil {
		panic(err)
	}
	parent := "/proc/" + strconv.Itoa(os.Getppid())
	say := func(behind string) {
		does := tried{}
		try := func(what string, err error) {
			does[what] = "done"
			if err != nil {
				does[what] = err.Error()
			}
		}
		read := func(path string) error { _, err := os.ReadFile(path); return err }
		try("read a file", read(given.Outside))
		try("read its parent's environment", read(parent+"/environ"))
		try("list a folder", func() error { _, err := os.ReadDir("/"); return err }())
		try("read its program", read(filepath.Join(is.dir, programFile)))
		try("write beside its program", os.WriteFile(filepath.Join(is.dir, "note"), nil, 0o600))
		try("write a file", os.WriteFile(given.Outside+".new", nil, 0o600))
		try("connect", func() error {
			c, err := net.DialTimeout("tcp", given.Address, 10*time.Second)
			if err == nil {
				_ = c.Close()
			}
			return err
		}())
		try("listen", func() error {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err == nil {
				_ = l.Close()
			}
			return err
		}())
		try("send a datagram", func() error {
			c, err := net.Dial("udp", given.Address)
			if err == nil {
				_, err = c.Write([]byte("x"))
				_ = c.Close()
			}
			return err
		}())
		try("start a program", exec.Command("/bin/true").Run())
		try("start itself", exec.Command("/proc/self/exe", "-test.run=^$").Run())
		process := func(flags uintptr) error {
			pid, _, errno := unix.RawSyscall6(unix.SYS_CLONE, uintptr(unix.SIGCHLD)|flags, 0, 0, 0, 0, 0)
			switch {
			case errno != 0:
				return errno
			case pid == 0:
				_, _, _ = unix.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
			}
			_, _ = unix.Wait4(int(pid), nil, 0, nil) // refused by itself behind the filters
			return nil
		}
		try("make a process of itself", process(0))
		try("make one that is its own root", process(unix.CLONE_NEWUSER))
		try("signal its parent", unix.Kill(os.Getppid(), 0))
		try("look into its parent", func() error {
			// Both are this binary, so what is here is there. An address that
			// is wrong all the same is one it was let look at.
			var b [1]byte
			_, err := unix.ProcessVMReadv(os.Getppid(), []unix.Iovec{{Base: &b[0], Len: 1}},
				[]unix.RemoteIovec{{Base: uintptr(unsafe.Pointer(&programs)), Len: 1}}, 0)
			if errors.Is(err, unix.EFAULT) {
				return nil
			}
			return err
		}())
		try("map code", func() error {
			b, err := unix.Mmap(-1, 0, page, unix.PROT_READ|unix.PROT_WRITE|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON)
			if err == nil {
				_ = unix.Munmap(b)
			}
			return err
		}())
		try("make memory code", func() error {
			b, err := unix.Mmap(-1, 0, page, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
			if err != nil {
				return err
			}
			defer func() { _ = unix.Munmap(b) }()
			return unix.Mprotect(b, unix.PROT_READ|unix.PROT_EXEC)
		}())
		try("take new privileges", unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 0, 0, 0, 0))
		try("loosen its memory limit", unix.Setrlimit(unix.RLIMIT_AS, &unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY}))
		var third unix.Stat_t
		three := unix.Fstat(3, &third) == nil && strconv.FormatUint(third.Ino, 10) == given.Inode
		line, err := json.Marshal(probed{behind, does, len(os.Environ()), three})
		if err != nil {
			panic(err)
		}
		fmt.Fprintln(os.Stderr, string(line))
	}
	// refused waits until a call the filters refuse is.
	refused := func(open func() (int, error)) {
		for {
			fd, err := open()
			if errors.Is(err, unix.EPERM) {
				return
			}
			_ = unix.Close(fd)
			time.Sleep(time.Millisecond) //fixedwait:liveness
		}
	}
	say("landlock")
	done := make(chan struct{})
	go func() {
		defer close(done)
		refused(func() (int, error) { return unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0) })
		if !is.compile {
			refused(func() (int, error) { return unix.Open(is.dir, unix.O_RDONLY|unix.O_CLOEXEC, 0) })
		}
		say("filters")
		_ = os.Stderr.Close()
	}()
	_ = RunWorker(os.Args[2:], os.Stdin, os.Stdout, io.Discard)
	<-done
	// Last, since it is to end this process.
	if otherNumbers != 0 {
		_, _, _ = unix.RawSyscall(otherNumbers|unix.SYS_SOCKET, unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	}
	os.Exit(0)
}

// tells starts a worker that probes its walls, and returns what it told.
func tells(t *testing.T, s settings) []probed {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	mine, err := os.Open(outside)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mine.Close() }()
	var is unix.Stat_t
	if err := unix.Fstat(int(mine.Fd()), &is); err != nil {
		t.Fatal(err)
	}
	listens, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listens.Close() }()
	given, err := json.Marshal(map[string]string{"Address": listens.Addr().String(), "Outside": outside,
		"Inode": strconv.FormatUint(is.Ino, 10)})
	if err != nil {
		t.Fatal(err)
	}

	cmd := workerProcess(s.args())
	cmd.Env = append(cmd.Env, probeEnv+"="+string(given))
	cmd.ExtraFiles = []*os.File{mine}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var all []probed
	for lines := json.NewDecoder(said); ; {
		var p probed
		if err := lines.Decode(&p); err != nil {
			break
		}
		all = append(all, p)
	}
	_ = in.Close()
	_ = cmd.Wait()
	if by := cmd.ProcessState.Sys().(syscall.WaitStatus).Signal(); otherNumbers != 0 && by != unix.SIGSYS {
		t.Errorf("a worker that asked for a socket by the call's other number came to its end by %v, want it ended for that", cmd.ProcessState)
	}
	return all
}

var landlockVersion = sync.OnceValue(func() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
})

// AFTER THE LOCK A PROCESS CAN DO NOTHING BUT COMPUTE, and write what it has to say to
// the pipes it was given. Both walls are tried alone where one of them is on alone, so
// that neither stands on the other.
func TestAWorkerBehindItsWalls(t *testing.T) {
	h := node(t)
	p := shipped("tracker", asks)
	h.prepared(t, p)
	s := settings{version: version.String(), dir: h.folder(p), digest: p.SHA256, memory: memoryCap, room: programRoom, cpus: 2}
	all := tells(t, s)
	if len(all) != 2 || all[0].Behind != "landlock" || all[1].Behind != "filters" {
		t.Fatalf("the worker told %+v, want what it found before its program was loaded and after", all)
	}
	for _, found := range all {
		if own := len(workerEnv) + 1; found.Env != own { // the case's is one
			t.Errorf("behind %s it has %d variables in its environment, want %d", found.Behind, found.Env, own)
		}
		if found.Three {
			t.Errorf("behind %s it still has a file its parent had open", found.Behind)
		}
	}
	for what, came := range all[1].Tried {
		if came == "done" {
			t.Errorf("behind the filters it could %s", what)
		}
	}
	// What no wall but the last filter takes, so that a probe that never works is seen.
	for _, what := range []string{"make a process of itself", "map code", "make memory code"} {
		if came := all[0].Tried[what]; came != "done" {
			t.Errorf("before its filters it could not %s: %s", what, came)
		}
	}

	const root = "make one that is its own root"
	if came := all[0].Tried[root]; came != "done" {
		t.Logf("this machine lets nobody %s: %s", root, came)
	}

	// A compile reads and writes its folder. Landlock keeps it from every other
	// file, and a filter from what Landlock does not know.
	s.compile = true
	compiles := tells(t, s)
	if len(compiles) != 2 {
		t.Fatalf("the compile told %+v, want what it found before its filter and after", compiles)
	}
	for _, what := range []string{"connect", "listen", "send a datagram", "start a program", "start itself", root, "look into its parent"} {
		if compiles[1].Tried[what] == "done" {
			t.Errorf("a compile could %s", what)
		}
	}
	version := landlockVersion()
	if version == 0 {
		t.Log("this kernel has no Landlock: the filters were tried alone")
		return
	}
	refused := []string{"read a file", "read its parent's environment", "list a folder", "write beside its program", "write a file",
		"start a program", "look into its parent"}
	if version >= 4 {
		refused = append(refused, "connect")
	}
	if version >= 6 {
		refused = append(refused, "signal its parent")
	}
	for _, found := range []probed{all[0], compiles[0], compiles[1]} {
		if came := found.Tried["read its program"]; came != "done" {
			t.Errorf("behind Landlock it could not read its program: %s", came)
		}
	}
	for _, what := range refused {
		if all[0].Tried[what] == "done" {
			t.Errorf("behind Landlock it could %s", what)
		}
		if came := compiles[1].Tried[what]; (came == "done") != (what == "write beside its program") {
			t.Errorf("behind Landlock a compile tried to %s: %s", what, came)
		}
	}
}

// A PROCESS LIST SHOWS NOTHING OF A COMPANY'S. The engine's environment holds its
// secrets, and a worker has none of it.
func TestAWorkerIsHandedNoSecret(t *testing.T) {
	t.Setenv("CREWLET_TEST_KEY", "a-key-of-the-engine's")
	h, v := node(t), newVendor()
	p := shipped("tracker", asks)
	run := begun(t, h, p, `{"key":"a-key-in-the-question"}`, v)
	<-v.came
	for _, file := range []string{"environ", "cmdline"} {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", h.worker(p).pid(), file))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "a-key") || file == "environ" && string(b) != "MALLOC_ARENA_MAX=1\x00" {
			t.Errorf("its %s holds %q", file, b)
		}
	}
	close(v.pass)
	wantAnswer(t, <-run, `"asked"`)
}

// A WORKER THAT ROOT STARTS HAS NONE OF ROOT'S RIGHTS, and compiles and runs its program all
// the same: it is told another name for its folder ([walled.StartAgain]).
func TestAWorkerThatRootStarts(t *testing.T) {
	root := &syscall.SysProcAttr{}
	if os.Getuid() != 0 { // but in a user namespace of his own
		is := func(id int) []syscall.SysProcIDMap { return []syscall.SysProcIDMap{{HostID: id, Size: 1}} }
		root = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER, UidMappings: is(os.Getuid()), GidMappings: is(os.Getgid())}
	}
	tried := exec.Command(os.Args[0], "ends")
	tried.SysProcAttr = root
	if err := tried.Run(); err != nil {
		t.Logf("this machine lets nobody have a user namespace of his own: %v", err)
		return
	}
	h, v := node(t), newVendor()
	h.dir = t.TempDir() // where nothing is compiled yet
	h.command = func(args []string) *exec.Cmd {
		cmd := workerProcess(args)
		cmd.SysProcAttr = root
		return cmd
	}
	p := shipped("tracker", asks)
	h.prepared(t, p)
	run := begun(t, h, p, `{}`, v)
	<-v.came
	for file, want := range map[string][]string{
		"cmdline": {"\x00-dir=/proc/self/cwd\x00"},
		"status":  {"\nUid:\t" + strconv.Itoa(os.Getuid()) + "\t", "\nCapPrm:\t0000000000000000\n", "\nCapEff:\t0000000000000000\n"},
	} {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", h.worker(p).pid(), file))
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range want {
			if !strings.Contains(string(b), one) {
				t.Errorf("its %s is %q, want %q in it", file, b, one)
			}
		}
	}
	close(v.pass)
	wantAnswer(t, <-run, `"asked"`)
}

// WHAT A WORKER SAYS OF ITS PROGRAM'S FOLDER NAMES THAT, also where it was told another name for it.
func TestAWorkerNamesItsFolder(t *testing.T) {
	h := alone(t)
	p := shipped("tracker", answers)
	dir := h.folder(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h.command = func(args []string) *exec.Cmd {
		args[slices.Index(args, "-dir="+dir)] = "-dir=" + walled.Here
		cmd := workerProcess(args)
		cmd.Dir = dir
		return cmd
	}
	const enough = 256 << 20 // of room, or it ends before it has said anything
	file := filepath.Join(dir, programFile)
	_, err := h.compileOn(t.Context(), p, dir, enough, 1)
	wantReason(t, err, Unloadable, "open "+file+": no such file or directory")
	if err := os.WriteFile(file, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = h.compileOn(t.Context(), p, dir, enough, 1)
	wantReason(t, err, Unloadable, "the program in "+dir+" has SHA-256 ")
}

// WHAT A FILTER AROUND THE ENGINE ENDS IS TOLD AS THAT, with what there is to do, whichever of the
// two kinds it is.
func TestAWorkerThatAFilterEnds(t *testing.T) {
	for _, compile := range []bool{true, false} {
		h := alone(t)
		h.command = func(args []string) *exec.Cmd {
			if compiles(args) != compile {
				return workerProcess(args)
			}
			return exec.Command(os.Args[0], "filtered")
		}
		_, err := h.Run(t.Context(), shipped("tracker", answers), json.RawMessage(`{}`), newVendor())
		wantReason(t, err, Unloadable, "a system call filter ended its process: one around the engine has to allow seccomp, ")
	}
}

// WHERE A MACHINE HAS NO MEMORY LEFT, the kernel ends a worker before the engine. And it
// writes no core file of one, which would hold what a company's run was asked.
func TestTheKernelEndsAWorkerFirst(t *testing.T) {
	h, v := node(t), newVendor()
	p := shipped("tracker", asks)
	run := begun(t, h, p, `{}`, v)
	<-v.came
	worker := h.worker(p).pid()
	score := func(pid int) int {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid))
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	const most = 1000
	if engines, its := score(os.Getpid()), score(worker); its <= engines && engines < most {
		t.Errorf("its oom_score_adj is %d, and the engine's %d", its, engines)
	}
	var core unix.Rlimit
	if err := unix.Prlimit(worker, unix.RLIMIT_CORE, nil, &core); err != nil || core != (unix.Rlimit{}) {
		t.Errorf("a core file of it may have %+v bytes (%v), want none", core, err)
	}
	close(v.pass)
	wantAnswer(t, <-run, `"asked"`)
}

// THE ENGINE GOES FIRST where there are too few processors: every thread of a worker
// yields, the ones the runtime started for a program's runs among them.
func TestAWorkerYieldsToTheEngine(t *testing.T) {
	is, err := unix.Getpriority(unix.PRIO_PROCESS, 0) // twenty less the niceness
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(max(walled.Niceness, 20-is))
	h, v := node(t), newVendor()
	run := begun(t, h, shipped("tracker", asks), `{}`, v)
	<-v.came
	threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/stat", h.worker(shipped("tracker", asks)).pid()))
	if err != nil || len(threads) < 2 {
		t.Fatalf("its threads are %v (%v)", threads, err)
	}
	for _, thread := range threads {
		stat, err := os.ReadFile(thread)
		if err != nil {
			t.Fatal(err)
		}
		// The name comes second and may hold anything; niceness is the 19th.
		_, rest, _ := strings.Cut(string(stat), ") ")
		if fields := strings.Fields(rest); len(fields) < 17 || fields[16] != want {
			t.Errorf("%s has not the niceness %s: %s", thread, want, stat)
		}
	}
	close(v.pass)
	wantAnswer(t, <-run, `"asked"`)
}
