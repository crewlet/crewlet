package sandbox_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
)

// kubeReadHook stands between a kubetest cluster's execs and the engine: it
// counts the execs still running, and for each read of a file (an exec whose
// script says its open's identity) runs header once that identity is out and
// before the engine sees it; where stall is set, a read's exec says an
// identity of its own and then reads nothing more of its stdin until its
// context ends, as an API server whose stream is gone. met counts the reads it
// ran header for, and fed is how the stdin of the last of them ended.
type kubeReadHook struct {
	inner   sandbox.KubeExec
	running atomic.Int64
	met     atomic.Int64

	mu     sync.Mutex
	header func()
	stall  bool
	fed    error
}

// hookKubeReads puts a [kubeReadHook] before f's cluster's execs, before the
// fixture makes a box.
func hookKubeReads(f *kubeFixture) *kubeReadHook {
	api := f.cluster.API()
	h := &kubeReadHook{inner: api.Exec}
	api.Exec = h.exec
	return h
}

func (h *kubeReadHook) set(header func(), stall bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.header, h.stall, h.fed = header, stall, nil
	h.met.Store(0)
}

// metOne fails the test unless the hook met one read since it was set: a read it
// let by, as one whose script it no longer knows, shows nothing of what header does.
func (h *kubeReadHook) metOne(t *testing.T, what string) {
	t.Helper()
	if n := h.met.Load(); n != 1 {
		t.Fatalf("%s: the hook met %d reads, want the one", what, n)
	}
}

func (h *kubeReadHook) exec(ctx context.Context, namespace, pod string, argv []string, stdin io.Reader,
	stdout, stderr io.Writer) (int, error) {
	h.running.Add(1)
	defer h.running.Add(-1)
	in := bufio.NewReader(stdin)
	script, err := kubetest.Script(in)
	if err != nil {
		return 0, err
	}
	whole := io.MultiReader(strings.NewReader(fmt.Sprintf("%d\n%s", strings.Count(script, "\n"), script)), in)
	h.mu.Lock()
	header, stall := h.header, h.stall
	h.mu.Unlock()
	if !strings.Contains(script, `echo "crewlet-end $i"`) || header == nil {
		return h.inner(ctx, namespace, pod, argv, whole, stdout, stderr)
	}
	if stall {
		h.met.Add(1)
		_, _ = io.WriteString(stdout, "crewlet-file 1 2 100 1 1700000000 1700000000|x|x\n")
		header()
		<-ctx.Done()
		return 0, ctx.Err()
	}
	whole = &endWatch{next: whole, end: func(err error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.fed = err
	}}
	return h.inner(ctx, namespace, pod, argv, whole, &headerWatch{next: stdout, header: func() {
		h.met.Add(1)
		header()
	}}, stderr)
}

// fedEnd is how the last met read's stdin ended: [io.EOF] where the engine closed
// it, another error where its exec ended first, nil while it is open.
func (h *kubeReadHook) fedEnd() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fed
}

// endWatch is a read's stdin, which tells end how it ended.
type endWatch struct {
	next io.Reader
	end  func(error)
}

func (w *endWatch) Read(p []byte) (int, error) {
	n, err := w.next.Read(p)
	if err != nil {
		w.end(err)
	}
	return n, err
}

// headerWatch passes a read's stdout on, running header once its first line
// is whole and before the line goes on.
type headerWatch struct {
	next   io.Writer
	header func()
	line   []byte
	passed bool
}

func (w *headerWatch) Write(p []byte) (int, error) {
	if w.passed {
		return w.next.Write(p)
	}
	w.line = append(w.line, p...)
	if bytes.IndexByte(w.line, '\n') < 0 {
		return len(p), nil
	}
	w.passed = true
	w.header()
	if _, err := w.next.Write(w.line); err != nil {
		return 0, err
	}
	return len(p), nil
}

// heldOpen reports whether a process of this machine holds the file at path
// open, as a box's read does until its exec ends.
func heldOpen(t *testing.T, path string) bool {
	t.Helper()
	fds, err := filepath.Glob("/proc/[0-9]*/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if to, err := os.Readlink(fd); err == nil && to == path {
			return true
		}
	}
	return false
}

// kubeGrowing is a file of three blocks and a little, each byte its offset's.
func kubeGrowing() []byte {
	content := make([]byte, 3*(64<<10)+100)
	for i := range content {
		content[i] = byte(i % 251)
	}
	return content
}

// A KUBERNETES READ IS OF ITS OPEN, NOT OF A FILE THAT GREW: the engine works
// out where each read starts from the size its open's stat said, so bytes
// appended between that stat and the box's dd are not the tail, the range's
// end or the whole file the read answers.
//
// Mutation: seek a tail from the file's end as it is when dd runs (`tail -c`),
// and the tail is the appended bytes'.
func TestAKubernetesReadIsOfItsOpenNotOfAFileThatGrew(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	hook := hookKubeReads(f)
	kube := f.kubeBox(t, sandbox.Spec{})
	box := sandbox.CapReads(kube, 1<<20)
	ctx := t.Context()
	content := kubeGrowing()
	host := filepath.Join(f.cluster.Home(kube.ID()), "grows")
	grow := func() {
		grown, err := os.OpenFile(host, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = grown.Write(bytes.Repeat([]byte{0xff}, 200<<10))
			err = errors.Join(err, grown.Close())
		}
		if err != nil {
			t.Errorf("the file could not grow under its read: %v", err)
		}
	}
	n := int64(len(content))
	for name, tc := range map[string]struct {
		open func() (io.ReadCloser, int64, error)
		want []byte
	}{
		"a tail within its last block": {func() (io.ReadCloser, int64, error) { return box.OpenTail(ctx, "grows", 1000) },
			content[n-1000:]},
		"a tail of more than a block": {func() (io.ReadCloser, int64, error) { return box.OpenTail(ctx, "grows", 70000) },
			content[n-70000:]},
		"a range past its end": {func() (io.ReadCloser, int64, error) { return box.OpenRange(ctx, "grows", n-50, 1000) },
			content[n-50:]},
		"the whole file": {func() (io.ReadCloser, int64, error) { return box.OpenWhole(ctx, "grows") }, content},
	} {
		if err := box.WriteFile(ctx, "grows", content); err != nil {
			t.Fatal(err)
		}
		hook.set(grow, false)
		r, size, err := tc.open()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		hook.metOne(t, name)
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || size != n || !bytes.Equal(got, tc.want) {
			t.Errorf("%s of a file of %d bytes that grew: %d bytes of a file of %d (%v), want its %d bytes as opened",
				name, n, len(got), size, err, len(tc.want))
		}
	}
}

// A KUBERNETES READ THE ENGINE LETS GO ENDS ITS EXEC: a whole file past the
// cap is refused before the box reads any of it, a read whose caller stopped
// once its file was opened is dropped, and in each the box's exec ends and
// lets the file go, its stdin closed before any line told it what to read;
// and a read whose exec stopped reading its stdin still returns.
//
// Mutation: leave the refused read's stdin open, and it ends only with its
// exec; leave the engine's line waiting where the exec has ended, and the
// stalled read never returns.
func TestAKubernetesReadTheEngineLetsGoEndsItsExec(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	hook := hookKubeReads(f)
	kube := f.kubeBox(t, sandbox.Spec{})
	box := sandbox.CapReads(kube, 10)
	if err := box.WriteFile(t.Context(), "held", kubeGrowing()[:100]); err != nil {
		t.Fatal(err)
	}
	host, err := filepath.EvalSymlinks(filepath.Join(f.cluster.Home(kube.ID()), "held"))
	if err != nil {
		t.Fatal(err)
	}
	ended := func(what string) {
		t.Helper()
		kubePoll(t, func() bool { return hook.running.Load() == 0 && !heldOpen(t, host) },
			what+": the box's exec still runs, or holds the file open")
	}

	hook.set(func() {}, false)
	var tooLarge *sandbox.FileTooLargeError
	if _, _, err := box.OpenWhole(t.Context(), "held"); !errors.As(err, &tooLarge) || tooLarge.Size != 100 {
		t.Fatalf("a whole read of 100 bytes past a cap of 10: %v, want it refused at its size", err)
	}
	hook.metOne(t, "a whole read refused at its cap")
	ended("a whole read refused at its cap")
	kubePoll(t, func() bool { return hook.fedEnd() != nil }, "a whole read refused at its cap: its stdin was left open")
	if err := hook.fedEnd(); !errors.Is(err, io.EOF) {
		t.Errorf("the refused read's stdin ended with %v, want it closed by the engine, not with its exec", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	hook.set(cancel, false)
	if r, _, err := box.OpenTail(ctx, "held", 10); err == nil {
		_, _ = io.ReadAll(r)
		_ = r.Close()
	}
	hook.metOne(t, "a read whose caller stopped once its file was opened")
	ended("a read whose caller stopped once its file was opened")

	ctx, cancel = context.WithCancel(t.Context())
	hook.set(cancel, true)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		if r, _, err := box.OpenTail(ctx, "held", 10); err == nil {
			_ = r.Close()
		}
	}()
	kubePoll(t, func() bool {
		select {
		case <-returned:
			return true
		default:
			return false
		}
	}, "a read whose exec stopped reading its stdin never returned")
	hook.metOne(t, "a read whose exec stopped reading its stdin")
}
