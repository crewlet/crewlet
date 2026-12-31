package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/nativelib"
)

// alone is a host with a folder of its own, for a case that counts compiles or damages
// what one left.
func alone(t *testing.T, change ...func(*limits)) *Host {
	h := node(t, change...)
	h.dir = filepath.Join(t.TempDir(), "programs")
	return h
}

// A FILE THAT IS NO PROGRAM is refused before anything runs, in words for whoever
// built it.
func TestAProgramThatCouldNeverRun(t *testing.T) {
	const i32 = 0x7f
	nothing := section(1, list(signature(nil, 0)))
	start := join(section(3, list(u(0))), section(5, list([]byte{0, 1})))
	starts := section(7, list(exported("_start", 0, 0), exported("memory", 2, 0)))
	body := section(10, list(function(0, nil)))
	for _, c := range []struct {
		name, words string
		wasm        []byte
	}{
		{"it is something else", "does not compile", []byte("#!/bin/sh\n")},
		{"it is a component", "is a WebAssembly component", []byte("\x00asm\x0d\x00\x01\x00")},
		{"it is a library", "is a library", module(nothing, start, section(7, list(exported("memory", 2, 0))), body)},
		{"it keeps its memory to itself", "is a library", module(nothing, start, section(7, list(exported("_start", 0, 0))), body)},
		{"it needs another host", `needs the function log of env`, module(nothing,
			section(2, list(imported("env", "log", 0))), start,
			section(7, list(exported("_start", 0, 1), exported("memory", 2, 0))), body)},
		{"it needs what WASI does not have", "needs the function sock_open of wasi_snapshot_preview1", module(nothing,
			section(2, list(imported("wasi_snapshot_preview1", "sock_open", 0))), start,
			section(7, list(exported("_start", 0, 1), exported("memory", 2, 0))), body)},
		{"it wants more memory than a run may have", "does not compile", module(nothing,
			section(3, list(u(0))), section(5, list(join([]byte{0}, u(memoryCap/page+1)))), starts, body)},
		{"its code is wrong", "does not compile", module(section(1, list(signature(nil, 0))), start, starts,
			section(10, list(function(0, []byte{i32}))))},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := node(t).Prepare(t.Context(), shipped("tracker", c.wasm))
			wantReason(t, err, Unloadable, c.words)
		})
	}
}

func TestAProgramIsHeldToWhatItWasInstalledAs(t *testing.T) {
	h := alone(t)
	p := shipped("tracker", answers)

	other := p
	other.Open = shipped("tracker", asks).Open
	if err := h.Prepare(t.Context(), other); err == nil || !strings.Contains(err.Error(), p.SHA256) {
		t.Errorf("another file than the one installed was taken: %v", err)
	}
	later := p
	later.Protocol = protocol.Version + 1
	wantReason(t, h.Prepare(t.Context(), later), Unloadable, "speaks version 2 of the protocol, and this engine speaks version 1")

	large := p
	large.Open = func(context.Context) (io.ReadCloser, error) { return io.NopCloser(nulls{}), nil }
	wantReason(t, h.Prepare(t.Context(), large), Unloadable, "larger than 64 MiB")

	for _, none := range []Program{{Module: "tracker", SHA256: p.SHA256, Protocol: 1}, {SHA256: p.SHA256, Protocol: 1, Open: p.Open}} {
		if err := h.Prepare(t.Context(), none); err == nil {
			t.Errorf("a program was taken without a part of what it needs: %+v", none)
		}
	}
	// The last is what is remembered: a file that is too large is not fetched again
	// for each run.
	wantReason(t, h.Prepare(t.Context(), p), Unloadable, "larger than 64 MiB")
}

// A PROGRAM'S DIGEST IS A FOLDER'S NAME ON THE NODE, so what is no digest is refused
// before anything is read or written under it.
func TestOnlyADigestNamesAProgram(t *testing.T) {
	h := alone(t)
	good := shipped("tracker", answers)
	for name, digest := range map[string]string{
		"nothing":        "",
		"a path upwards": "../" + good.SHA256[3:],
		"a path within":  good.SHA256[:31] + "/" + good.SHA256[32:],
		"capitals":       strings.ToUpper(good.SHA256),
		"one too few":    good.SHA256[1:],
		"one too many":   good.SHA256 + "0",
	} {
		p := good
		p.SHA256 = digest
		p.Open = func(context.Context) (io.ReadCloser, error) {
			t.Errorf("%s: its file was opened", name)
			return nil, errors.New("not here")
		}
		if err := h.Prepare(t.Context(), p); err == nil || !strings.Contains(err.Error(), "want 64 hex digits") {
			t.Errorf("%s was taken for a digest: %v", name, err)
		}
	}
	if _, err := os.Stat(h.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something was written for them (%v)", err)
	}
}

// nulls is a file without an end.
type nulls struct{}

func (nulls) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// A COMPILE THAT HANGS IS ENDED, and its program is not tried again for a while: a
// node does not spend its time on one that never compiles.
func TestACompileThatHangs(t *testing.T) {
	h := alone(t, func(l *limits) { l.compiling = 100 * time.Millisecond })
	started := h.first(true, "hangs")
	p := shipped("tracker", answers)
	for range 2 {
		_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
		wantReason(t, err, Unloadable, "not compiled within 100ms")
	}
	if n := started.Load(); n != 1 {
		t.Errorf("it was compiled %d times, want once", n)
	}
	// Meanwhile another module's program is prepared and runs.
	h.limits.compiling = time.Minute
	serves(t, h, "docs")

	h.tried(p)
	serves(t, h, "tracker")
}

// A COMPILER THAT BREAKS leaves its last words for whoever built the program.
func TestACompilerThatBreaks(t *testing.T) {
	h := alone(t)
	h.first(true, "breaks")
	failed := wantReason(t, h.Prepare(t.Context(), shipped("tracker", answers)), Unloadable, "compiling it ended with exit status 2")
	if failed.Said != "panic: index out of range" {
		t.Errorf("it left the words %q", failed.Said)
	}
}

// WHAT A WORKER SAYS OF ITSELF IS TOLD AS TEXT, and no more of it than somebody reads,
// whichever of the two kinds it is.
func TestWhatAWorkerSaysOfItselfIsText(t *testing.T) {
	for _, compile := range []bool{true, false} {
		h := alone(t)
		h.command = func(args []string) *exec.Cmd {
			if compiles(args) != compile {
				return workerProcess(args)
			}
			return exec.Command(os.Args[0], "babbles")
		}
		_, err := h.Run(t.Context(), shipped("tracker", answers), json.RawMessage(`{}`), newVendor())
		if failed := wantReason(t, err, Unloadable, "a\uFFFDa"); !utf8.ValidString(failed.Why) || len(failed.Why) > 2*endBytes {
			t.Errorf("compiling %v, it says %d bytes, as text %v", compile, len(failed.Why), utf8.ValidString(failed.Why))
		}
	}
}

// A PROGRAM IS COMPILED ONCE ON A NODE, however many runs wait for it and however many
// engines keep their programs in one folder.
func TestAProgramIsCompiledOnce(t *testing.T) {
	one, other := alone(t), alone(t)
	other.dir = one.dir
	var compiled atomic.Int32
	p := shipped("tracker", answers)
	var runs []<-chan outcome
	for _, h := range []*Host{one, other} {
		h.command = func(args []string) *exec.Cmd {
			if compiles(args) {
				compiled.Add(1)
			}
			return workerProcess(args)
		}
		for range 3 {
			runs = append(runs, begun(t, h, p, `{}`, newVendor()))
		}
	}
	for _, run := range runs {
		wantAnswer(t, <-run, `{"protocol":1,"question":{}}`)
	}
	if n := compiled.Load(); n != 1 {
		t.Errorf("it was compiled %d times, want once", n)
	}
}

// A COMPILE THAT TAKES TOO MUCH MEMORY HAS ANOTHER TRY WITH ALL THERE IS, on one processor, since
// what it needs grows with how many work on it, and only that try says that the node can't. The
// line is charged what each may have and no more. Any other fault would be the same again.
func TestACompileThatTakesTooMuchHasAnotherTry(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(8))
	type try struct {
		cpus string
		room int64
	}
	least, most := try{"-cpus=2", compileRoom}, try{"-cpus=1", mostCompileRoom}
	for name, c := range map[string]struct {
		fails string // how it ends, but in the try that fits
		fits  try
		want  []try
		says  string
	}{
		"it fits":       {"swells", least, []try{least}, ""},
		"with all":      {"swells", most, []try{least, most}, ""},
		"never":         {"swells", try{}, []try{least, most}, "compiling it takes more than the 640 MiB a node has for that"},
		"another fault": {"breaks", most, []try{least}, "compiling it ended with exit status 2"},
	} {
		t.Run(name, func(t *testing.T) {
			h := alone(t)
			var had []try
			h.command = func(args []string) *exec.Cmd {
				if !compiles(args) {
					return workerProcess(args)
				}
				this := try{args[len(args)-1], h.Holds()}
				had = append(had, this)
				if held := "-room=" + strconv.FormatInt(this.room, 10); !slices.Contains(args, held) {
					t.Errorf("a compile charged %d is held to %q", this.room, args)
				}
				if this != c.fits {
					return exec.Command(os.Args[0], c.fails)
				}
				return workerProcess(args)
			}
			err := h.Prepare(t.Context(), shipped("tracker", answers))
			if c.says != "" {
				wantReason(t, err, Unloadable, c.says)
			} else if err != nil {
				t.Error(err)
			}
			if !slices.Equal(had, c.want) {
				t.Errorf("it was compiled with %+v, want %+v", had, c.want)
			}
		})
	}
}

// WHOEVER WAITS FOR A PROGRAM HAS IT COMPILED NEXT, whatever a start of the node had begun to
// prepare before, and the rest goes on after it.
func TestAProgramSomebodyWaitsForIsCompiledNext(t *testing.T) {
	h := alone(t)
	h.limits.line = h.limits.compile // one at a time
	began, goOn := make(chan string, 5), make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	defer release()
	h.command = func(args []string) *exec.Cmd {
		if compiles(args) {
			for _, arg := range args {
				if digest, ok := strings.CutPrefix(arg, "-digest="); ok {
					began <- digest
				}
			}
			<-goOn
		}
		return workerProcess(args)
	}
	programs := map[string]Program{}
	ahead := make(chan error, 4)
	for i, name := range []string{"first", "second", "third", "fourth"} {
		p := shipped(name, built(hear(1), say(`{"answer":"`+name+`"}`)))
		programs[p.SHA256] = p
		go func() { ahead <- h.PrepareAhead(t.Context(), p) }()
		if i == 0 {
			<-began
		} else {
			h.queued(t, i)
		}
	}
	answer, wanted := make(chan outcome, 1), shipped("third", built(hear(1), say(`{"answer":"third"}`)))
	go func() {
		said, err := h.Run(t.Context(), wanted, json.RawMessage(`{}`), newVendor())
		answer <- outcome{said, err}
	}()
	eventually(t, "the third to be at the front", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.waiting[0].compiles == h.programs[programID{"third", wanted.SHA256}].prepared
	})
	release()
	for _, name := range []string{"third", "second", "fourth"} {
		if next := programs[<-began].Module; next != name {
			t.Errorf("%s was compiled where %s was to be", next, name)
		}
	}
	wantAnswer(t, <-answer, `"third"`)
	for range 4 {
		if err := <-ahead; err != nil {
			t.Error(err)
		}
	}
}

// A CALLER THAT LEAVES DURING A COMPILE leaves it to go on, for whoever comes next.
func TestACompileOutlivesItsCaller(t *testing.T) {
	h := alone(t)
	began, goOn := make(chan struct{}, 2), make(chan struct{})
	h.command = func(args []string) *exec.Cmd {
		if compiles(args) {
			began <- struct{}{}
			<-goOn
		}
		return workerProcess(args)
	}
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() { left <- h.Prepare(ctx, shipped("tracker", answers)) }()
	<-began
	leave()
	err := <-left
	close(goOn)
	if !errors.Is(wantReason(t, err, NotReady, whyCompiling), context.Canceled) {
		t.Errorf("the caller that left was told %v, want %v", err, context.Canceled)
	}
	serves(t, h, "tracker")
	if len(began) != 0 {
		t.Error("it was compiled again for the next")
	}
}

// CLOSING A HOST ENDS A COMPILE, which could else keep the engine for minutes.
func TestAHostIsClosedDuringACompile(t *testing.T) {
	h := alone(t)
	started := h.first(true, "hangs")
	prepared := make(chan error, 1)
	go func() { prepared <- h.Prepare(t.Context(), shipped("tracker", answers)) }()
	eventually(t, "the compile to start", func() bool { return started.Load() == 1 })
	h.Close()
	if err := <-prepared; !errors.Is(err, ErrClosed) {
		t.Errorf("the compile under way ended with %v, want %v", err, ErrClosed)
	}
}

// WHAT A NODE COULD NOT DO IS NOT HELD AGAINST A PROGRAM: what was kept of it stays, and
// the next run tries again at once.
func TestANodesFailureIsNotItsPrograms(t *testing.T) {
	away := errors.New("the registry does not answer")
	opens := func(from io.Reader, err error) func(*Host, *Program) {
		return func(_ *Host, p *Program) {
			p.Open = func(context.Context) (io.ReadCloser, error) { return io.NopCloser(from), err }
		}
	}
	startsNo := func(compile bool) func(*Host, *Program) {
		return func(h *Host, _ *Program) {
			starts := h.command
			h.command = func(args []string) *exec.Cmd {
				if compiles(args) == compile {
					return exec.Command("/no/such/program")
				}
				return starts(args)
			}
		}
	}
	for what, spoil := range map[string]func(*Host, *Program){
		"its file cannot be had":      opens(nil, away),
		"its file breaks off":         opens(iotest.ErrReader(away), nil),
		"its compiler does not start": startsNo(true),
		"its worker does not start":   startsNo(false),
	} {
		t.Run(what, func(t *testing.T) {
			h, compiled := alone(t), 0
			starts := func(args []string) *exec.Cmd {
				if compiles(args) {
					compiled++
				}
				return workerProcess(args)
			}
			h.command = starts
			whole := shipped("tracker", answers)
			p := whole
			spoil(h, &p)
			_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
			if blamed := (*RunError)(nil); err == nil || errors.As(err, &blamed) || !strings.Contains(err.Error(), "the program of the module tracker") {
				t.Errorf("the run came to %v, want this node's error", err)
			}
			h.command = starts
			answer, err := h.Run(t.Context(), whole, json.RawMessage(`{}`), newVendor())
			wantAnswer(t, outcome{answer, err}, `{"protocol":1,"question":{}}`)
			if compiled != 1 {
				t.Errorf("it was compiled %d times, want once", compiled)
			}
		})
	}
}

// A WORKER THAT DOES NOT SAY THAT IT HAS LOADED, in time and in words the engine reads, is
// ended, and the run has another.
func TestAWorkerThatDoesNotSayItHasLoaded(t *testing.T) {
	for what, as := range map[string][]string{"it says nothing": {"hangs"}, "it says it wrong": {"lies", "{", silent}} {
		t.Run(what, func(t *testing.T) {
			h, workers := alone(t), 0
			h.command = func(args []string) *exec.Cmd {
				if compiles(args) {
					return workerProcess(args)
				}
				h.limits.loading = time.Minute
				if workers++; workers > 1 {
					return workerProcess(args)
				}
				if as[0] == "hangs" {
					h.limits.loading = 50 * time.Millisecond
				}
				return exec.Command(os.Args[0], as...)
			}
			serves(t, h, "tracker")
			if workers != 2 {
				t.Errorf("it took %d workers, want two", workers)
			}
		})
	}
}

// WHAT IS KEPT OF A PROGRAM CAN BE DAMAGED OR TAKEN AWAY, and the next worker's first run
// then brings it back, as often as that happens.
func TestAProgramIsBroughtBack(t *testing.T) {
	compiled := func(t *testing.T, dir string) string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(dir, "wazero-*", "*"))
		if err != nil || len(found) != 1 {
			t.Fatalf("the compiled forms in its folder are %v (%v), want one", found, err)
		}
		return found[0]
	}
	damage := func(t *testing.T, path string) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 0xff
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for what, do := range map[string]func(t *testing.T, dir string){
		"its compiled form is damaged": func(t *testing.T, dir string) { damage(t, compiled(t, dir)) },
		"its compiled form is gone": func(t *testing.T, dir string) {
			if err := os.Remove(compiled(t, dir)); err != nil {
				t.Fatal(err)
			}
		},
		"its file is damaged": func(t *testing.T, dir string) { damage(t, filepath.Join(dir, programFile)) },
		"its folder is gone": func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			h := alone(t)
			p := shipped("tracker", answers)
			if err := h.Prepare(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				do(t, h.folder(p))
				serves(t, h, "tracker")
				i := h.installed(p)
				h.mu.Lock()
				h.end(i, errIdle)
				h.mu.Unlock()
			}
		})
	}
}

// A PROGRAM THAT NEVER LOADS is prepared from nothing once, and then not tried for a
// while: a compile for each event a module hears would take a node's processors for
// nothing.
func TestAProgramThatNeverLoads(t *testing.T) {
	h := alone(t)
	var compiled, workers atomic.Int32
	broken := true
	h.command = func(args []string) *exec.Cmd {
		if compiles(args) {
			compiled.Add(1)
		} else if workers.Add(1); broken {
			return exec.Command(os.Args[0], "ends")
		}
		return workerProcess(args)
	}
	p := shipped("tracker", answers)
	for range 3 {
		_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
		wantReason(t, err, Unloadable, "exit status 0")
	}
	if c, w := compiled.Load(), workers.Load(); c != 2 || w != 2 {
		t.Errorf("it was compiled %d times and started %d times, want each twice", c, w)
	}
	broken = false
	h.tried(p)
	serves(t, h, "tracker")
}

// tried has the time be up for which p is not tried again.
func (h *Host) tried(p Program) {
	i := h.installed(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	i.prepared.until = time.Now()
}

// A folder everybody can write to is not where programs are kept: what is in it runs.
func TestAFolderOthersWriteToIsRefused(t *testing.T) {
	h := alone(t)
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.dir, 0o777); err != nil { //nolint:gosec // what the case is about
		t.Fatal(err)
	}
	err := h.Prepare(t.Context(), shipped("tracker", answers))
	if err == nil || !strings.Contains(err.Error(), "that not everybody writes to") {
		t.Fatalf("a folder anybody writes to was taken: %v", err)
	}
	if failed := (*RunError)(nil); errors.As(err, &failed) {
		t.Errorf("the node's fault is told as the program's: %v", err)
	}
	// The error says how to have another.
	another := t.TempDir()
	t.Setenv(nativelib.CacheEnv, another)
	if h := New(Config{}); !strings.HasPrefix(h.dir, another) {
		t.Errorf("with %s set to %s, programs are kept in %s", nativelib.CacheEnv, another, h.dir)
	}
}

// A program nothing has started for a month and more is dropped. One that has been is
// kept, and so is what is no program's.
func TestUnusedProgramsAreDropped(t *testing.T) {
	h := alone(t)
	old, used := shipped("old", answers), shipped("used", asks)
	for _, p := range []Program{old, used} {
		if err := h.Prepare(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(h.dir, "another's")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-keep - time.Hour)
	for _, folder := range []string{h.folder(old), h.folder(used), other} {
		if err := os.Chtimes(folder, long, long); err != nil {
			t.Fatal(err)
		}
	}
	v := newVendor()
	close(v.pass)
	answer, err := h.Run(t.Context(), used, json.RawMessage(`{}`), v)
	wantAnswer(t, outcome{answer, err}, `"asked"`)
	h.sweep()
	if _, err := os.Stat(h.folder(old)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a program nothing uses is still there (%v)", err)
	}
	if _, err := os.Stat(h.folder(used)); err != nil {
		t.Errorf("a program that is used was dropped: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a folder that is no program's was dropped: %v", err)
	}
}
