package host

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
)

// probe, where a platform has one, has a worker try what it should have given up, and
// is run where the environment asks for it.
var probe func()

const probeEnv = "CREWLET_TEST_PROBE"

// programs is one folder for the package's cases, so that a program two of them run is
// compiled once.
var programs string

func TestMain(m *testing.M) {
	if probe != nil && os.Getenv(probeEnv) != "" {
		probe()
	}
	DispatchIfWorker()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hangs":
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		case "ends":
			os.Exit(0)
		case "breaks":
			fmt.Fprintln(os.Stderr, "panic: index out of range")
			os.Exit(2)
		case "babbles":
			_, _ = os.Stdout.Write(frame{frameFailed, 0, babble}.bytes())
			os.Exit(1)
		case "threads":
			threads()
			os.Exit(0)
		case "lies":
			lie(os.Args[2], os.Args[3])
			os.Exit(0)
		}
	}
	var err error
	if programs, err = os.MkdirTemp("", "crewlet-module-host-"); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(programs)
	os.Exit(code)
}

// babble is what a worker says of itself that is no text, and more of it than anybody reads.
var babble = bytes.Repeat([]byte{'a', 0xff}, maxFrame/2)

// first has a host start this binary as something else in place of its first process of
// a kind, a compile or a worker, and returns how many of the kind it has started.
func (h *Host) first(compile bool, as ...string) *atomic.Int32 {
	started := &atomic.Int32{}
	h.command = func(args []string) *exec.Cmd {
		if compiles(args) != compile || started.Add(1) > 1 {
			return workerProcess(args)
		}
		return exec.Command(os.Args[0], as...)
	}
	return started
}

// compiles is whether a process is started with args to compile.
func compiles(args []string) bool { return slices.Contains(args, "-compile=true") }

// threads has this process keep to the memory it has, with less to come than a thread's
// stack takes, and start threads until it is refused one.
func threads() {
	if err := hold(os.Getpid(), 1<<20, true); err != nil {
		panic(err)
	}
	for range 1000 {
		started := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			close(started)
			select {}
		}()
		<-started
	}
}

// walled is how a worker says that it has loaded, with both its walls up, and silent has
// it say nothing after that.
const (
	walled = `{"walls":["one","two"]}`
	silent = "nothing"
)

// lies are what a worker should never say of the run it was given.
var lies = map[string]func(run uint64) []byte{
	"a frame longer than any": func(run uint64) []byte {
		return binary.BigEndian.AppendUint32(frame{frameOutput, run, nil}.bytes()[:frameHead-4], maxFrame+1)
	},
	"a run it was never given":     func(run uint64) []byte { return frame{frameOutput, run + 1, []byte("x")}.bytes() },
	"a kind there is not":          func(run uint64) []byte { return frame{99, run, nil}.bytes() },
	"a frame that is the engine's": func(run uint64) []byte { return frame{frameCancel, run, nil}.bytes() },
	"that it loaded once more":     func(uint64) []byte { return frame{frameLoaded, 0, []byte("{}")}.bytes() },
	"a wait for nothing there is": func(run uint64) []byte {
		return frame{frameWaiting, run, waits{on: 9}.bytes()}.bytes()
	},
	"a wait cut short": func(run uint64) []byte { return frame{frameWaiting, run, []byte{1}}.bytes() },
	"that it read what it was never sent": func(run uint64) []byte {
		return frame{frameWaiting, run, waits{waitingForever, 5}.bytes()}.bytes()
	},
	"an end that is no JSON": func(run uint64) []byte { return frame{frameEnded, run, []byte("{")}.bytes() },
	"no frame at all": func(uint64) []byte {
		return []byte("panic: runtime error: index out of range [3] with length 3\n\ngoroutine 1 [running]:\n")
	},
}

// lie is a worker that says how it has loaded, is given a run, says one of the lies or
// stays silent, and then waits to be ended.
func lie(loaded, what string) {
	_, _ = os.Stdout.Write(frame{frameLoaded, 0, []byte(loaded)}.bytes())
	from := &frameReader{from: os.Stdin}
	for {
		f, err := from.next()
		if err != nil {
			return
		}
		if f.kind == frameStart && what != silent {
			_, _ = os.Stdout.Write(lies[what](f.run))
		}
	}
}
