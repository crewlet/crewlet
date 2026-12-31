package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/walled"
)

// preparation is a program being put on this node.
type preparation struct {
	// anew has it begin from nothing, since what was kept did not load, and loads is
	// whether a worker has loaded it since. That is the host's, under its lock.
	anew, loads bool

	// wanted is whether a caller waits for it, under the host's lock.
	wanted bool

	done chan struct{}
	err  error

	// until is when a failure is forgotten, and the program tried again.
	until time.Time
}

// over is whether p failed so long ago that it is worth another try.
func (p *preparation) over(now time.Time) bool {
	select {
	case <-p.done:
		return p.err != nil && !now.Before(p.until)
	default:
		return false
	}
}

// Prepare puts a program on this node and compiles it, for a caller that waits for it: ahead
// of all that nobody waits for. One that can never run here is a [RunError] with
// [Unloadable], in words for whoever built it, and one that is not ready as ctx ends has
// [NotReady]. Any other error is this node's, and the next run tries again: the file could
// not be had or kept, or a process not started.
func (h *Host) Prepare(ctx context.Context, p Program) error { return h.ready(ctx, p, true) }

// PrepareAhead is [Host.Prepare] before anybody waits for p, which takes some seconds that
// the first run would otherwise wait for. It gives way to all that somebody does wait for.
func (h *Host) PrepareAhead(ctx context.Context, p Program) error { return h.ready(ctx, p, false) }

func (h *Host) ready(ctx context.Context, p Program, wanted bool) error {
	if err := p.check(); err != nil {
		return err
	}
	i := h.installed(p)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrClosed
	}
	if i.prepared == nil || i.prepared.over(time.Now()) {
		fresh := &preparation{done: make(chan struct{}), anew: i.anew}
		i.prepared, i.anew = fresh, false
		h.running.Go(func() { h.prepare(p, fresh) }) //nolint:contextcheck // every run of it waits for this, not the first alone
	}
	prep := i.prepared
	if wanted {
		h.want(prep)
	}
	h.mu.Unlock()
	select {
	case <-prep.done:
		return prep.err
	case <-ctx.Done():
		return notReady(p, ctx.Err(), whyCompiling)
	}
}

// forget takes in that w did not load, and is whether another may: what is kept of its
// program can be damaged, or gone, so the next run prepares it from nothing. One that
// does not load then either is not tried again for a while, as one that did not compile
// is not.
func (h *Host) forget(w *process) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	never := w.from.anew && !w.from.loads
	// Of several runs that waited for w, the first has done this already.
	if w.i.prepared == w.from {
		if w.i.prepared, w.i.anew = nil, true; never {
			w.i.prepared, w.i.anew = &preparation{done: w.ready, err: w.failed, until: time.Now().Add(h.limits.again)}, false
		}
	}
	return !never
}

func (h *Host) folder(p Program) string { return filepath.Join(h.dir, p.SHA256) }

func (h *Host) prepare(p Program, prep *preparation) {
	defer close(prep.done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-h.stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	prep.err = h.bring(ctx, p, prep)
	var unloadable *RunError
	switch {
	case prep.err == nil:
	case ctx.Err() != nil:
		prep.err = ErrClosed
	case errors.As(prep.err, &unloadable):
		prep.until = time.Now().Add(h.limits.again)
		log.Error("module_program_unloadable", "module", p.Module, "sha256", p.SHA256,
			"hint", "the module's integration says why; it is tried again after "+h.limits.again.String())
		log.Debug("module_program_unloadable_why", "module", p.Module, "why", unloadable.Why)
	default:
		prep.err = fmt.Errorf("host: preparing the program of the module %s: %w", p.Module, prep.err)
	}
}

// bring has p's file and its compiled form in its folder.
func (h *Host) bring(ctx context.Context, p Program, prep *preparation) error {
	dir := h.folder(p)
	if prep.anew {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	for _, d := range []string{h.dir, dir} {
		if err := private(d); err != nil {
			return err
		}
	}
	mark := filepath.Join(dir, compiledMark())
	if _, err := os.Stat(mark); err == nil {
		return nil
	}
	// Another engine on this machine may be at it.
	if release, held := nativelib.Lock(ctx, dir); held {
		defer release()
	}
	if _, err := os.Stat(mark); err == nil {
		return nil
	}
	if err := fetch(ctx, p, filepath.Join(dir, programFile)); err != nil {
		return err
	}
	took, err := h.compile(ctx, p, dir, prep)
	if err != nil {
		return err
	}
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		return err
	}
	log.Info("module_program_compiled", "module", p.Module, "sha256", p.SHA256,
		"took", took.Round(time.Millisecond).String())
	h.sweep()
	return nil
}

// private makes dir where there is none, and refuses one that anybody could have put a
// program into: what is in it runs. A group may write to it, since Kubernetes gives a
// volume's group (fsGroup) that right to all that is on it.
func private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0o002 != 0 {
		return fmt.Errorf("%s has to be a directory of the engine's own user that not everybody writes to: "+
			"modules' programs are kept there. Set %s to another", dir, nativelib.CacheEnv)
	}
	return nil
}

// compiledMark is the file that says a program's compiled form is whole: written last,
// and named for what the form is good for.
var compiledMark = sync.OnceValue(func() string {
	version := "dev"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "github.com/tetratelabs/wazero" {
				version = d.Version
			}
		}
	}
	return "compiled-" + version + "-" + runtime.GOOS + "-" + runtime.GOARCH
})

// maxProgram is the largest program a node takes, which is the largest a package may
// hold (internal/module/pack).
const maxProgram = 64 << 20

// fetch has p's file at path, from where p has it unless it is there.
func fetch(ctx context.Context, p Program, path string) error {
	if got, err := nativelib.DigestFile(path); err == nil && got == p.SHA256 {
		return nil
	}
	from, err := p.Open(ctx)
	if err != nil {
		return fmt.Errorf("fetching its file: %w", err)
	}
	defer func() { _ = from.Close() }()
	most := &io.LimitedReader{R: from, N: maxProgram + 1}
	staged, err := nativelib.Stage(most, path, p.SHA256)
	if most.N == 0 {
		return &RunError{Module: p.Module, Reason: Unloadable, Why: fmt.Sprintf("it is larger than %d MiB", maxProgram>>20)}
	}
	if err != nil {
		return err
	}
	return nativelib.Commit(map[string]string{path: staged})
}

// compile has the program in dir compiled into it once it has its turn, and says how long the
// compiler took. IN THE ROOM THAT NEARLY ALL NEED FIRST, which leaves the other programs theirs.
// One that takes more has another turn, with all that a compile may have and on one processor,
// which needs less than several: each holds what it works on.
func (h *Host) compile(ctx context.Context, p Program, dir string, prep *preparation) (time.Duration, error) {
	var took time.Duration
	compiled := func(room int64, cpus int) (tooMuch bool, err error) {
		t := &ticket{room: room, compiles: prep, turn: make(chan struct{})}
		if err := h.take(ctx, t); err != nil {
			return false, err
		}
		defer h.leave(t)
		began := time.Now()
		defer func() { took += time.Since(began) }()
		return h.compileOn(ctx, p, dir, room, cpus)
	}
	tooMuch, err := compiled(h.limits.compile, min(h.limits.compilers, runtime.GOMAXPROCS(0)))
	if tooMuch {
		_, err = compiled(h.limits.mostCompile, 1)
	}
	return took, err
}

// compileOn has a process of its own compile the program in dir into it, and says whether it
// took more memory than room. What a program is made of can make its compiler slow, large
// or wrong, and all three end there.
func (h *Host) compileOn(ctx context.Context, p Program, dir string, room int64, cpus int) (tooMuch bool, err error) {
	unloadable := func(said, format string, args ...any) error {
		return &RunError{Module: p.Module, Reason: Unloadable, Why: fmt.Sprintf(format, args...), Said: said}
	}
	s := settings{version: version.String(), compile: true, dir: dir, digest: p.SHA256, memory: h.limits.memory, room: room, cpus: cpus}
	cmd := h.command(s.args())
	var said ends
	cmd.Stderr = &said
	in, err := cmd.StdinPipe() // held open: the process ends with its engine
	if err != nil {
		return false, err
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err = cmd.Start(); err != nil {
		return false, fmt.Errorf("starting its compiler: %w", err)
	}
	timer := time.AfterFunc(h.limits.compiling, func() { _ = cmd.Process.Kill() })
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	// It says something only where it fails.
	f, _ := (&frameReader{from: out}).next()
	why := ""
	if f.kind == frameFailed {
		why = words(f.body)
	}
	_, _ = io.Copy(io.Discard, out)
	err = cmd.Wait()
	switch inTime, filtered := timer.Stop(), walled.Filtered(cmd.ProcessState); {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case why != "":
		return false, unloadable("", "%s", why)
	case err != nil && !inTime:
		return false, unloadable("", "it was not compiled within %s", h.limits.compiling)
	case err != nil && walled.OutOfMemory(said.String()):
		return true, unloadable("", "compiling it takes more than the %d MiB a node has for that", room>>20)
	case filtered != nil:
		return false, unloadable("", "%v", filtered)
	case err != nil:
		return false, unloadable(said.String(), "compiling it ended with %v", err)
	}
	return false, nil
}

// keep is how long a program nothing starts is kept: longer than a module that is off
// for a month, whose return would otherwise be a download and a compile.
const keep = 40 * 24 * time.Hour

// sweep drops the programs nothing has started for that long. Another engine's are
// among them, and one it needs after all it prepares again.
func (h *Host) sweep() {
	folders, _ := os.ReadDir(h.dir)
	for _, f := range folders {
		if info, err := f.Info(); err == nil && isDigest(f.Name()) && time.Since(info.ModTime()) > keep {
			if err := os.RemoveAll(filepath.Join(h.dir, f.Name())); err == nil {
				log.Info("module_program_dropped", "sha256", f.Name(), "unused_for", keep.String())
			}
		}
	}
}
