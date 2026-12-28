package host

import (
	"io"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/version"
)

// A WORKER ENDS WITH ITS ENGINE, however that ended, and not before: its input closes
// then, and a signal meant for the engine's whole group is the engine's to act on.
func TestAWorkerEndsWithItsEngine(t *testing.T) {
	h := node(t)
	p := shipped("tracker", asks)
	h.prepared(t, p)
	s := settings{version: version.String(), dir: h.folder(p), digest: p.SHA256, memory: memoryCap, room: programRoom, cpus: 1}

	loaded := startedWorker(t, s)
	if f, err := loaded.from.next(); err != nil || f.kind != frameLoaded {
		t.Fatalf("it said %+v (%v), want that it loaded", f, err)
	}
	if err := loaded.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// A run it still takes says that the signal did not end it.
	if _, err := loaded.in.Write(append(frame{frameStart, 1, nil}.bytes(), frame{frameInput, 1, []byte("{}\n")}.bytes()...)); err != nil {
		t.Fatal(err)
	}
	for f, err := loaded.from.next(); f.kind != frameOutput; f, err = loaded.from.next() {
		if err != nil {
			t.Fatalf("it ended with a signal that is its engine's: %v", err)
		}
	}
	loaded.ends(t)

	// Also while it compiles, which can take minutes.
	s.compile, s.dir = true, t.TempDir()
	startedWorker(t, s).ends(t)
}

type startedProcess struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	from *frameReader
}

func startedWorker(t *testing.T, s settings) *startedProcess {
	t.Helper()
	cmd := workerProcess(s.args())
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return &startedProcess{cmd, in, &frameReader{from: out}}
}

// ends closes the process's input, and wants it gone.
func (p *startedProcess) ends(t *testing.T) {
	t.Helper()
	if err := p.in.Close(); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := p.from.next(); err != nil {
			break
		}
	}
	_ = p.cmd.Wait()
	if status := p.cmd.ProcessState; !status.Exited() {
		t.Errorf("it did not end by itself: %v", status)
	}
}

// A WORKER RUNS WHAT ITS ENGINE MEANT OR NOTHING. Where an upgrade replaced the engine's
// binary under it, the two may not mean the same by a frame, and a file that is not the
// one installed is nobody's program.
func TestAWorkerRefuses(t *testing.T) {
	h := node(t)
	p := shipped("tracker", answers)
	h.prepared(t, p)
	for _, c := range []struct{ version, digest, says string }{
		{"v0.0.1", p.SHA256, "restart the engine"},
		{version.String(), shipped("tracker", asks).SHA256, "has SHA-256 " + p.SHA256},
	} {
		w := startedWorker(t, settings{version: c.version, dir: h.folder(p), digest: c.digest, memory: memoryCap, room: programRoom, cpus: 1})
		if f, err := w.from.next(); err != nil || f.kind != frameFailed || !strings.Contains(string(f.body), c.says) {
			t.Errorf("it said %d %q (%v), want %q", f.kind, f.body, err, c.says)
		}
		w.ends(t)
	}
}

// A PERSON WHO TYPES THE COMMAND is told that it is not for them.
func TestTheWorkerIsNotForPeople(t *testing.T) {
	err := RunWorker(nil, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not for people") {
		t.Errorf("without settings it answers %v", err)
	}
}

// What is kept of a program's standard error is its start and its end.
func TestTheEndsOfWhatAProgramSaidAreKept(t *testing.T) {
	var e ends
	if e.String() != "" {
		t.Errorf("of nothing it kept %q", e.String())
	}
	for _, part := range []string{"first\n", strings.Repeat("a", 3*endBytes), strings.Repeat("b", 3*endBytes), "\nlast\n"} {
		if n, err := e.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatalf("it took %d of %d bytes: %v", n, len(part), err)
		}
	}
	got := e.String()
	if !strings.HasPrefix(got, "first\naaa") || !strings.HasSuffix(got, "bbb\nlast") ||
		!strings.Contains(got, "\n[8204 bytes left out]\n") {
		t.Errorf("it kept %d bytes: %.40q … %q", len(got), got, got[len(got)-40:])
	}
}
