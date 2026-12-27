package host

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// A worker and its engine speak in frames over the worker's standard input and
// output: a byte for the kind, eight for the run, four for the length, all big
// endian, then as many bytes as the length says.
//
// Both ends are one version of one program ([settings]), so the frames carry none.
type frame struct {
	kind frameKind
	run  uint64
	body []byte
}

// frameKind says what a frame is about.
type frameKind byte

const (
	// The engine's. frameStart begins a run in a fresh instance, frameInput is
	// what it reads next, and frameCancel ends it.
	frameStart frameKind = iota + 1
	frameInput
	frameCancel

	// The worker's. Its first is frameLoaded, with a [loaded], or frameFailed,
	// with the reason it could not load its program. The rest is about one run:
	// what it waits for ([waits]), what it wrote to its standard output, and how it
	// ended (an [ending]), which is the last of it.
	frameLoaded
	frameFailed
	frameWaiting
	frameOutput
	frameEnded
)

const (
	frameHead = 1 + 8 + 4

	// maxFrame is the most a frame holds: a pipe's own size on Linux, so more
	// would only be handed over in several steps.
	maxFrame = 64 << 10
)

// waits is a frameWaiting's body: what a run waits for, and how many frameInput it had
// had by then. The two cross on their way, and a run that has yet to get what it was
// sent waits for nothing.
type waits struct {
	on  waiting
	had uint64
}

const waitsBytes = 1 + 8

func (w waits) bytes() []byte { return binary.BigEndian.AppendUint64([]byte{byte(w.on)}, w.had) }

// readWaits is false where the body is no such thing.
func readWaits(body []byte) (waits, bool) {
	if len(body) != waitsBytes || waiting(body[0]) > waitingForever {
		return waits{}, false
	}
	return waits{waiting(body[0]), binary.BigEndian.Uint64(body[1:])}, true
}

// waiting is what a run waits for.
type waiting byte

const (
	// waitingNot is a run that went on without the input it had asked for.
	waitingNot waiting = iota
	// waitingBriefly is one that waits for input until a time of its own.
	waitingBriefly
	// waitingForever is one that does nothing until it has input.
	waitingForever
)

// loaded is a frameLoaded's body.
type loaded struct {
	// Walls name what holds the program beside WebAssembly.
	Walls []string `json:"walls"`
}

// ending is a frameEnded's body: how an instance ended.
type ending struct {
	// Fault is why the runtime ended it, empty where it ended itself.
	Fault string `json:"fault,omitempty" untrusted:"fence"`
	// Exit is its exit code.
	Exit uint32 `json:"exit,omitempty"`
	// Said is what it wrote to its standard error.
	Said string `json:"said,omitempty" untrusted:"fence"`
}

// frameReader reads frames into one buffer: a frame's body is good until the next.
type frameReader struct {
	from io.Reader
	buf  []byte
}

func (r *frameReader) next() (frame, error) {
	if r.buf == nil {
		r.buf = make([]byte, maxFrame)
	}
	head := r.buf[:frameHead]
	if _, err := io.ReadFull(r.from, head); err != nil {
		return frame{}, err
	}
	f := frame{kind: frameKind(head[0]), run: binary.BigEndian.Uint64(head[1:])}
	n := binary.BigEndian.Uint32(head[9:])
	if n > maxFrame {
		return frame{}, fmt.Errorf("a frame says it holds %d bytes, and one holds %d at most", n, maxFrame)
	}
	f.body = r.buf[:n]
	if _, err := io.ReadFull(r.from, f.body); err != nil {
		return frame{}, fmt.Errorf("a frame ends before its %d bytes: %w", n, err)
	}
	return f, nil
}

// frameWriter writes frames from many goroutines, each whole.
type frameWriter struct {
	mu sync.Mutex
	to io.Writer
}

func (w *frameWriter) write(kind frameKind, run uint64, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.to.Write(frame{kind, run, body}.bytes())
	return err
}

// bytes is the frame as it goes over a pipe.
func (f frame) bytes() []byte {
	out := make([]byte, frameHead, frameHead+len(f.body))
	out[0] = byte(f.kind)
	binary.BigEndian.PutUint64(out[1:], f.run)
	binary.BigEndian.PutUint32(out[9:], uint32(len(f.body))) //nolint:gosec // at most maxFrame, whoever builds one
	return append(out, f.body...)
}
