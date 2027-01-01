package speech

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/walled"
)

// probingLibrary is what a worker is told to load that is to try its walls: the
// real worker in all but the recognizer, which is a [prober]. It is told that it
// has one processor, which is fewer than it would find.
const probingLibrary = "probing.so"

// scriptedFiltered is a worker that is ended at its first call, as a filter
// around the engine can do.
const scriptedFiltered = "filtered"

func init() {
	dispatchProbing = func() {
		if len(os.Args) < 3 {
			return
		}
		if os.Args[1] == scriptedWorkerCommand && os.Args[2] == scriptedFiltered {
			filtered()
		}
		var s settings
		if os.Args[1] != WorkerCommand || s.flags().Parse(os.Args[2:]) != nil || filepath.Base(s.library) != probingLibrary {
			return
		}
		if !s.again {
			runtime.GOMAXPROCS(1)
		}
		if err := runWorker(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, program{
			open: func(string) error { return nil },
			load: func(_ string, _ Model, dir string) (recognizer, error) { return newProber(dir) },
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func filtered() {
	runtime.LockOSThread()
	kills := unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		panic(err)
	}
	panic(unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&unix.SockFprog{Len: 1, Filter: &kills})), 0, 0))
}

// prober is a recognizer that hears nothing. It tries what a worker is not to
// do, while it loads and once more at the first audio, and answers that with
// what came of both. At the finish it uses more memory of a C library's.
type prober struct {
	dir     string // its model's folder, where the case left a model and the path of a file elsewhere
	outside string
	loading string

	sbrk   func(more int) uintptr
	memset func(at uintptr, with int32, length int) uintptr
}

func newProber(dir string) (*prober, error) {
	outside, err := os.ReadFile(filepath.Join(dir, "outside"))
	if err != nil {
		return nil, err
	}
	p := &prober{dir: dir, outside: string(outside)}
	purego.RegisterLibFunc(&p.sbrk, purego.RTLD_DEFAULT, "sbrk")
	purego.RegisterLibFunc(&p.memset, purego.RTLD_DEFAULT, "memset")
	p.loading = p.try("loading")
	return p, nil
}

func (p *prober) newStream() recognizerStream { return p }

func (p *prober) accept([]float32) []Result {
	return []Result{{Text: p.loading + p.try("hearing") + onProcessors + strconv.Itoa(runtime.GOMAXPROCS(0))}}
}

// onProcessors is what a [prober] says before how many processors it computes on.
const onProcessors = "on processors: "

func (p *prober) finish() []Result {
	const more = 1 << 20
	p.memset(p.sbrk(more), 1, more)
	return []Result{{Final: true, Text: "It has more memory."}}
}

func (*prober) close() {}

// try says of each thing in a line of its own whether it could do it.
func (p *prober) try(when string) string {
	reads := func(path string) func() error {
		return func() error { _, err := os.ReadFile(path); return err }
	}
	var said strings.Builder
	for what, does := range map[string]func() error{
		"read its model":                reads(filepath.Join(p.dir, "tokens.txt")),
		"read what its model links to":  reads(filepath.Join(p.dir, linkedFile)),
		"read about the processor":      reads("/proc/cpuinfo"),
		"count the processors":          reads("/sys/devices/system/cpu/online"),
		"read about the machine":        reads("/proc/version"),
		"read a file elsewhere":         reads(p.outside),
		"read its engine's environment": reads("/proc/" + strconv.Itoa(os.Getppid()) + "/environ"),
		"write beside its model":        func() error { return os.WriteFile(filepath.Join(p.dir, "note"), nil, 0o600) },
		"start a program":               exec.Command("/bin/true").Run,
		"signal its engine":             func() error { return unix.Kill(os.Getppid(), 0) },
		"open a socket": func() error {
			fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
			if err == nil {
				_ = unix.Close(fd)
			}
			return err
		},
	} {
		fmt.Fprintf(&said, "%s: %s: %t\n", when, what, does() == nil)
	}
	return said.String()
}

// linkedFile is the one of a model's files that [modelFolder] has as a link out of
// the folder, as some who lay out a machine's files do with all of them.
const linkedFile = "bpe.vocab"

// modelFolder is a folder that holds the files of a model, each with its name for
// what it says, and a note of the file outside.
func modelFolder(t *testing.T, outside string) string {
	t.Helper()
	dir, elsewhere := t.TempDir(), t.TempDir()
	files := map[string]string{"outside": outside}
	for _, f := range DefaultModel.Files {
		files[f.Name] = f.Name
	}
	for name, holds := range files {
		in := dir
		if name == linkedFile {
			in = elsewhere
			if err := os.Symlink(filepath.Join(in, name), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(in, name), []byte(holds), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// logBuffer takes log lines in from any goroutine.
type logBuffer struct {
	mu   sync.Mutex
	said bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.said.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.said.String()
}

// A WORKER CAN DO NOTHING BUT HEAR. While it loads it reads its library, its
// model and what it asks about the processors, and no other file, its engine's
// environment least of all; it opens no socket and starts no program. From its
// first audio on it opens no file at all. It does still get memory, without which
// native code writes where there is none.
//
// Mutations: start nothing again, and it does not come up; leave out either
// filter, and it opens a socket as it loads or its model as it hears; refuse it
// brk, and the finish ends it.
func TestAWorkerBehindItsWalls(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := modelFolder(t, outside)
	logs := &logBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	l := NewLocal(LocalConfig{Capacity: 1})
	t.Cleanup(l.Close)
	l.native = nativePin{}
	l.library = func(context.Context, func(float64)) (string, error) { return probingLibrary, nil }
	l.locate = func(context.Context, func(float64)) (string, error) { return dir, nil }
	s := open(t, l)
	isAsItShouldBe(t, l, logs.String())

	if err := s.Send(FakeSpeech(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(); err != nil {
		t.Fatal(err)
	}
	got := drain(t, s)
	if err := s.Err(); err != nil || len(got) != 2 {
		t.Fatalf("it answered %+v and ended with %v, want what it tried and a final", got, err)
	}
	could := strings.Split(got[0].Text, "\n")
	_, counted := os.ReadFile("/sys/devices/system/cpu/online")
	want := map[string]bool{
		"loading: read its model": true, "loading: read what its model links to": true, "loading: read about the processor": true,
		"loading: count the processors": counted == nil,
		"loading: start a program":      false, "loading: open a socket": false,
	}
	if walled.CanLock() == nil {
		want["loading: read about the machine"] = false
		want["loading: read a file elsewhere"] = false
		want["loading: read its engine's environment"] = false
		want["loading: write beside its model"] = false
	} else {
		t.Log("this kernel has no Landlock: the filters were tried alone")
	}
	for _, what := range []string{"read its model", "read what its model links to", "read about the processor", "count the processors",
		"read about the machine", "read a file elsewhere", "read its engine's environment", "write beside its model",
		"start a program", "signal its engine", "open a socket"} {
		want["hearing: "+what] = false
	}
	if !slices.Contains(could, onProcessors+"1") {
		t.Errorf("want it to compute on the one processor it was told of, and it said\n%s", got[0].Text)
	}
	for what, may := range want {
		if !slices.Contains(could, what+": "+strconv.FormatBool(may)) {
			t.Errorf("want %q to be %t of a worker that could\n%s", what, may, got[0].Text)
		}
	}
}

// isAsItShouldBe checks what l's worker says of itself, what l logs of it and what
// the machine says: it names its walls; it is called what its engine is; it is told
// how many processors it has, which it can no longer find out, and its library by a
// path that holds in any folder; and it yields to nobody, since a person waits.
func isAsItShouldBe(t *testing.T, l *Local, logged string) {
	t.Helper()
	l.mu.Lock()
	w := l.worker
	l.mu.Unlock()
	locked := len(w.walls) == 2 && strings.HasPrefix(w.walls[1], "landlock-")
	if len(w.walls) == 0 || w.walls[0] != "seccomp" || locked != (walled.CanLock() == nil) {
		t.Errorf("its walls are %q, want a filter, and Landlock where there is one (%v)", w.walls, walled.CanLock())
	}
	if want := `"walls":["` + strings.Join(w.walls, `","`) + `"]`; !strings.Contains(logged, "speech_worker_started") || !strings.Contains(logged, want) {
		t.Errorf("the log has %q, want that it started with %s", logged, want)
	}
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", w.pid()))
	if err != nil {
		t.Fatal(err)
	}
	if own, err := os.ReadFile("/proc/self/comm"); err != nil || string(name) != string(own) {
		t.Errorf("the kernel calls it %q, and its engine %q (%v)", name, own, err)
	}
	line, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", w.pid()))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")
	var s settings
	if len(args) < 2 || args[0] != "crewlet" || args[1] != WorkerCommand || s.flags().Parse(args[2:]) != nil {
		t.Fatalf("a list of processes shows it as %q", args)
	}
	if !s.again || s.cpus != 1 || !filepath.IsAbs(s.library) {
		t.Errorf("it runs as %+v, want it started again and told its processors and its library's whole path", s)
	}
	its, err := unix.Getpriority(unix.PRIO_PROCESS, w.pid())
	if err != nil {
		t.Fatal(err)
	}
	if own, err := unix.Getpriority(unix.PRIO_PROCESS, 0); err != nil || its != own {
		t.Errorf("its niceness is %d, and its engine's %d (%v)", 20-its, 20-own, err)
	}
}

// A MODEL OF WHICH ONE FILE CANNOT BE READ IS NOT SAID TO BE LOADED, since the
// library goes on without some of them. The file is named by its folder's own name,
// also where the worker was told another, as one whose engine has a right of root's.
func TestAWorkerThatMayNotReadItsModel(t *testing.T) {
	dir := modelFolder(t, "")
	shut := filepath.Join(dir, "tokens.txt")
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	for _, told := range []string{dir, walled.Here} {
		s := settings{library: probingLibrary, model: DefaultModel.Name, dir: told}
		cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{WorkerCommand}, s.args()...)...)
		cmd.Dir = dir
		said, err := cmd.Output()
		if err == nil {
			t.Errorf("told %s, it ended well", told)
		}
		f, err := readFrame(bufio.NewReader(bytes.NewReader(said)))
		if want := "loading the model: open " + shut + ": permission denied"; err != nil || f.kind != frameFailed || !strings.HasPrefix(string(f.payload), want) {
			t.Errorf("told %s, it said %d %q (%v), want %q", told, f.kind, f.payload, err, want)
		}
	}
}

// WHAT A FILTER AROUND THE ENGINE ENDS IS TOLD AS THAT, with what there is to do.
func TestAWorkerThatAFilterEnds(t *testing.T) {
	l, _ := scriptedLocal(t, 1, scriptedFiltered)
	var unavailable *UnavailableError
	_, err := l.Open(t.Context(), Options{Lang: Lang})
	if !errors.As(err, &unavailable) || unavailable.Reason != ReasonFailed || unavailable.Err == nil ||
		!strings.HasPrefix(unavailable.Err.Error(), "a system call filter ended its process: one around the engine has to allow seccomp, ") {
		t.Errorf("it came to %v, want the filter named", err)
	}
}
