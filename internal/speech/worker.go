package speech

import (
	"bufio"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/walled"
)

// WorkerCommand is the subcommand the recognizer runs as: `crewlet
// speech-worker`. One name for the binary's dispatch, the argv [Local]
// starts, and test binaries ([DispatchIfWorker]).
const WorkerCommand = "speech-worker"

// recognizer is what a worker serves streams from: the loaded library, or a
// test's script.
type recognizer interface {
	newStream() recognizerStream
	close()
}

// recognizerStream is one stream's decoder.
type recognizerStream interface {
	// accept feeds samples and answers what changed.
	accept(samples []float32) []Result
	// finish ends the input and answers the remaining finals.
	finish() []Result
	close()
}

// workerQueue is how many frames one stream may have waiting for its decoder
// before the worker stops reading: about six seconds of 100 ms frames, past
// any honest jitter, and backpressure on the pipe beyond it.
const workerQueue = 64

// settings are what a worker is started with. None of it is secret: whoever
// lists the machine's processes reads their arguments.
type settings struct {
	library, model, dir string

	// again is whether it has started itself again behind its walls, and wall
	// the name of the one that is not on every kernel ([walled.StartAgain]).
	again bool
	wall  string

	// cpus is how many processors it uses at once, which Go works out from
	// limits that cannot be read behind the walls. 0 leaves it to Go.
	cpus int
}

func (s *settings) flags() *flag.FlagSet {
	fs := flag.NewFlagSet(WorkerCommand, flag.ContinueOnError)
	fs.StringVar(&s.library, "library", "", "path of the sherpa-onnx C API library")
	fs.StringVar(&s.model, "model", "", "name of the pinned model to load")
	fs.StringVar(&s.dir, "model-dir", "", "directory holding the model's files")
	fs.BoolVar(&s.again, "again", false, "started by itself, behind its walls")
	fs.StringVar(&s.wall, "wall", "", "the wall that is not on every kernel")
	fs.IntVar(&s.cpus, "cpus", 0, "the processors to use")
	return fs
}

// args are what [settings.flags] reads these settings from.
func (s *settings) args() []string {
	return []string{"-library=" + s.library, "-model=" + s.model, "-model-dir=" + s.dir,
		"-again=" + strconv.FormatBool(s.again), "-wall=" + s.wall, "-cpus=" + strconv.Itoa(s.cpus)}
}

// program is what a worker runs: the pinned library, or a test's own.
type program struct {
	open func(library string) error
	load func(library string, m Model, dir string) (recognizer, error)
}

// RunWorker loads the recognizer the flags name and serves streams over
// stdin and stdout until stdin closes. Audio and text never leave the frames:
// the error is why it could not load, or what was wrong with a frame.
func RunWorker(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return runWorker(args, stdin, stdout, stderr, program{open: openLibrary, load: loadRecognizer})
}

func runWorker(args []string, stdin io.Reader, stdout, stderr io.Writer, p program) error {
	var s settings
	fs := s.flags()
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	m, ok := models[s.model]
	if !ok || s.library == "" || s.dir == "" {
		return fmt.Errorf("speech: usage: crewlet %s -library PATH -model NAME -model-dir DIR "+
			"(Not for people: the engine starts it for dictation)", WorkerCommand)
	}
	out := &frameWriter{w: stdout}
	rec, walls, err := s.confined(m, p)
	if err != nil {
		err = walled.NameFolder(err)
		_ = out.write(frame{kind: frameFailed, payload: []byte(err.Error())})
		return err
	}
	defer rec.close()
	return serve(stdin, out, rec, walls)
}

// theMachine is what onnxruntime reads to find out which processor it runs on
// and how many there are. Without it, it says so and guesses.
var theMachine = []string{"/proc/cpuinfo", "/sys/devices/system/cpu"}

// confined loads the recognizer, and returns it with the names of its walls once
// this process can do nothing but compute with it: NO AUDIO IS READ BEFORE.
func (s *settings) confined(m Model, p program) (recognizer, []string, error) {
	if !s.again {
		if err := s.startAgain(m, p); err != nil {
			return nil, nil, err
		}
	}
	if err := walled.RefuseStarts(); err != nil {
		return nil, nil, err
	}
	if s.cpus > 0 {
		runtime.GOMAXPROCS(s.cpus)
	}
	rec, err := s.load(m, p)
	if err != nil {
		return nil, nil, walled.Closed(err)
	}
	walls, err := walled.GiveUp(s.wall)
	if err != nil {
		rec.close()
		return nil, nil, err
	}
	return rec, walls, nil
}

// load loads the recognizer, once each of the model's files has been seen to
// open: without some of them the library says nothing and ends at the first
// word, or hears worse.
func (s *settings) load(m Model, p program) (recognizer, error) {
	for _, f := range m.Files {
		file, err := os.Open(filepath.Join(s.dir, f.Name))
		if err != nil {
			return nil, fmt.Errorf("loading the model: %w", err)
		}
		_ = file.Close()
	}
	return p.load(s.library, m, s.dir)
}

// startAgain starts this binary again as the same worker, left with nothing to
// read but its library, its model and what the machine says of its processors.
// It returns where that failed, and nil where the platform has no walls.
//
// THE LIBRARY IS OPENED HERE AND ONCE MORE THERE: the process that follows is
// left what this one has mapped ([walled.StartAgain]), and only the loader knows
// which libraries of the system's that one is linked to, and where they are.
func (s *settings) startAgain(m Model, p program) (err error) {
	if s.library, err = filepath.Abs(s.library); err != nil { // the process can be moved to the model's folder
		return err
	}
	if err = p.open(s.library); err != nil {
		return err
	}
	s.cpus = runtime.GOMAXPROCS(0)
	reads := slices.Clone(theMachine)
	for _, f := range m.Files {
		reads = append(reads, f.Name) // by name too, since each can be a link out of the folder
	}
	// A PERSON WAITS FOR EVERY WORD, so it weighs as much as the engine.
	keep := walled.Keep{Dir: s.dir, Reads: reads, Prompt: true}
	return walled.StartAgain(keep, func(wall, dir string) []string {
		s.again, s.wall, s.dir = true, wall, dir
		return append([]string{WorkerCommand}, s.args()...)
	})
}

// serve announces readiness, with what holds the worker, and runs every stream
// the engine opens, each on its own goroutine, until stdin ends.
func serve(stdin io.Reader, out *frameWriter, rec recognizer, walls []string) error {
	if err := out.write(frame{kind: frameReady, payload: []byte(strings.Join(walls, " "))}); err != nil {
		return err
	}
	in := bufio.NewReader(stdin)
	streams := map[uint32]chan frame{}
	var running sync.WaitGroup
	defer func() {
		for _, q := range streams {
			close(q)
		}
		running.Wait()
	}()
	for {
		f, err := readFrame(in)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("speech: reading the engine's frames: %w", err)
		}
		switch f.kind {
		case frameOpen:
			if _, open := streams[f.id]; open {
				continue
			}
			q := make(chan frame, workerQueue)
			streams[f.id] = q
			running.Go(func() { runStream(f.id, q, rec, out) })
		case frameAudio, frameFinish, frameClose:
			q, open := streams[f.id]
			if !open {
				continue
			}
			q <- f
			if f.kind != frameAudio {
				close(q)
				delete(streams, f.id)
			}
		}
	}
}

// runStream decodes one stream's frames and reports frameDone when it ends,
// however it ends.
func runStream(id uint32, q <-chan frame, rec recognizer, out *frameWriter) {
	st := rec.newStream()
	defer st.close()
	defer func() { _ = out.write(frame{kind: frameDone, id: id}) }()
	for f := range q {
		switch f.kind {
		case frameAudio:
			out.results(id, st.accept(samples(f.payload)))
		case frameFinish:
			out.results(id, st.finish())
			return
		case frameClose:
			return
		}
	}
}

// samples converts 16-bit little-endian PCM to the [-1, 1] floats the
// recognizer takes.
func samples(pcm []byte) []float32 {
	out := make([]float32, len(pcm)/2)
	for i := range out {
		out[i] = float32(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768
	}
	return out
}

// frameWriter writes whole frames from many goroutines.
type frameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (fw *frameWriter) write(f frame) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return writeFrame(fw.w, f)
}

func (fw *frameWriter) results(id uint32, rs []Result) {
	for _, r := range rs {
		kind := framePartial
		if r.Final {
			kind = frameFinal
		}
		_ = fw.write(frame{kind: kind, id: id, payload: []byte(r.Text)})
	}
}

// DispatchIfWorker runs this process as the worker when it was started as
// one (`<binary> speech-worker ...`) and exits; otherwise it returns at once.
// For test binaries that stand in for the engine, as mcprelay's is.
func DispatchIfWorker() {
	if len(os.Args) < 2 || os.Args[1] != WorkerCommand {
		return
	}
	if err := RunWorker(os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
