package boxrun

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// What the box's end asks, in its order.
const (
	// pathNetwork answers the addresses that must not be reached, and is told, for as
	// long as the box stands, what a look at its network found open, "" for nothing.
	pathNetwork = "/network"
	openParam   = "open"
	// pathJob hands over the run ([jobMessage]), and is held until there is one.
	pathJob = "/job"
	// pathTree is one archive to lay out, by its place among the job's.
	pathTree = "/tree/"
	// pathStop is answered once the run is to end, and held until then.
	pathStop = "/stop"
	// pathStarted says that the child runs.
	pathStarted = "/started"
	// pathLines carries the child's lines as they come ([writeLine]).
	pathLines = "/lines"
	// pathForward is one connection out, by its place among the job's ways.
	pathForward = "/forward/"
	// pathCopy is what is new of a file, by the place of its [Copy] among the job's:
	// its name, and where in it this goes on.
	pathCopy  = "/copy/"
	nameParam = "name"
	fromParam = "from"
	// pathPut says what became of the last file that the child was given, "" for one
	// that is there, and is answered with the next ([Puts]).
	pathPut = "/put"
	// What the child left: what its streams keep, by their name, and the kept
	// directory.
	pathOutput = "/output/"
	pathKept   = "/kept"
	// pathEnd says how it ended ([endMessage]), and is the last.
	pathEnd = "/end"
)

// jobMessage is a [Job] on the wire, its archives sent apart and nothing of the
// engine's machine in it.
type jobMessage struct {
	Binary    string        `json:"binary"`
	Args      []string      `json:"args"`
	Dir       string        `json:"dir"`
	Env       []string      `json:"env"`
	Stdin     []byte        `json:"stdin"`
	Out       streamMessage `json:"out"`
	Err       streamMessage `json:"err"`
	Grace     time.Duration `json:"grace"`
	Dirs      []string      `json:"dirs"`
	Trees     []string      `json:"trees"`
	Listen    []Address     `json:"listen"`
	Copies    []copyMessage `json:"copies"`
	Puts      bool          `json:"puts"`
	Keep      string        `json:"keep"`
	KeepBytes int64         `json:"keep_bytes"`
}

// copyMessage is a [Copy] on the wire.
type copyMessage struct {
	At    string `json:"at"`
	Grows bool   `json:"grows"`
}

// streamMessage is a [childrun.Stream] on the wire, with whether its lines are
// wanted in place of who wants them.
type streamMessage struct {
	Kind  childrun.StreamKind `json:"kind"`
	Keep  int64               `json:"keep"`
	Lines bool                `json:"lines"`
	Last  childrun.LastLine   `json:"last"`
}

// messageOf is j as the box hears it.
func messageOf(j *Job) (jobMessage, error) {
	c := &j.Child
	stream := func(s childrun.Stream) streamMessage {
		return streamMessage{Kind: s.Kind, Keep: s.Keep, Lines: s.OnLine != nil, Last: s.Last}
	}
	m := jobMessage{
		Binary: c.Binary, Args: c.Args, Dir: c.Dir, Env: c.Env, Out: stream(c.Out), Err: stream(c.Err),
		Grace: c.Grace, Dirs: j.Dirs, Keep: j.Keep, KeepBytes: j.KeepBytes, Puts: j.Puts != nil,
	}
	for _, tree := range j.Trees {
		m.Trees = append(m.Trees, tree.Dir)
	}
	for _, way := range j.Forward {
		m.Listen = append(m.Listen, way.At)
	}
	for _, c := range j.Copies {
		m.Copies = append(m.Copies, copyMessage{At: c.At, Grows: c.Grows})
	}
	if c.Stdin == nil {
		return m, nil
	}
	var err error
	if m.Stdin, err = io.ReadAll(c.Stdin); err != nil {
		return m, fmt.Errorf("reading what its child is told on stdin: %w", err)
	}
	return m, nil
}

// endMessage is how a run in a box ended: a [childrun.Result] without what its
// streams keep, or why no child ran.
type endMessage struct {
	NotStarted string `json:"not_started"`

	// Stopped is a child that was ended because its run was, and not over its
	// output.
	Stopped  bool   `json:"stopped"`
	Exited   bool   `json:"exited"`
	ExitCode int    `json:"exit_code"`
	WaitErr  string `json:"wait_err"`
	CutLine  bool   `json:"cut_line"`
	Shrunk   string `json:"shrunk"`

	HeldStdout bool `json:"held_stdout"`
	HeldStderr bool `json:"held_stderr"`
	Escaped    bool `json:"escaped"`

	Cut *cutMessage `json:"cut"`

	Unkept string `json:"unkept"`
}

// cutMessage is a [childrun.Cut] on the wire.
type cutMessage struct {
	Stream string          `json:"stream"`
	Why    childrun.CutWhy `json:"why"`
	Size   int64           `json:"size"`
	Dir    string          `json:"dir"`
	Err    string          `json:"err"`
}

// endOf is res as the box says it.
func endOf(res *childrun.Result) endMessage {
	m := endMessage{
		Stopped: errors.Is(res.Cause, errStopped), Exited: res.Exited, ExitCode: res.ExitCode,
		CutLine: res.CutLine, Shrunk: res.Shrunk,
		HeldStdout: res.HeldStdout, HeldStderr: res.HeldStderr, Escaped: res.Escaped,
	}
	if res.WaitErr != nil {
		m.WaitErr = res.WaitErr.Error()
	}
	if c := res.Cut; c != nil {
		m.Cut = &cutMessage{Stream: c.Stream, Why: c.Why, Size: c.Size, Dir: c.Dir}
		if c.Err != nil {
			m.Cut.Err = c.Err.Error()
		}
	}
	return m
}

// result is m as this machine's own run would have said it, but for what
// stopped it, which the engine's end knows.
func (m *endMessage) result(grace time.Duration) childrun.Result {
	res := childrun.Result{
		Exited: m.Exited, ExitCode: m.ExitCode, CutLine: m.CutLine, Shrunk: m.Shrunk,
		HeldStdout: m.HeldStdout, HeldStderr: m.HeldStderr, Escaped: m.Escaped, Grace: grace,
	}
	if m.WaitErr != "" {
		res.WaitErr = errors.New(m.WaitErr)
	}
	if c := m.Cut; c != nil {
		res.Cut = &childrun.Cut{Stream: c.Stream, Why: c.Why, Size: c.Size, Dir: c.Dir}
		if c.Err != "" {
			res.Cut.Err = errors.New(c.Err)
		}
	}
	if res.Cut != nil && !m.Stopped {
		res.Cause = res.Cut
	}
	return res
}

// The two streams a line may be of.
const (
	stdoutLine = 'o'
	stderrLine = 'e'
)

// writeLine frames one line of the child's: its stream, its length and its
// bytes, in one write.
func writeLine(w io.Writer, stream byte, line string) error {
	_, err := w.Write(append(binary.AppendUvarint([]byte{stream}, uint64(len(line))), line...))
	return err
}

// eachLine hands on each line of r ([writeLine]) until its end. No line of a
// child is longer than its run may print.
func eachLine(r io.Reader, on func(stream byte, line string)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		stream, err := in.ReadByte()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		size, err := binary.ReadUvarint(in)
		if err != nil {
			return err
		}
		if size > childrun.MaxOutput {
			return fmt.Errorf("a line of %d bytes, more than a whole run may print", size)
		}
		line := make([]byte, size)
		if _, err := io.ReadFull(in, line); err != nil {
			return err
		}
		on(stream, string(line))
	}
}

// plainHTTP2 is HTTP/2 without TLS and nothing else: nobody but the two ends
// has the exec's streams.
func plainHTTP2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

// streams is an exec's stdin and stdout as the one connection net/http speaks
// over. It takes no deadline: each end's ping and the exec's end bound it.
type streams struct {
	io.Reader
	io.Writer
	close func() error
}

func (s *streams) Close() error                     { return s.close() }
func (s *streams) LocalAddr() net.Addr              { return execAddr{} }
func (s *streams) RemoteAddr() net.Addr             { return execAddr{} }
func (s *streams) SetDeadline(time.Time) error      { return nil }
func (s *streams) SetReadDeadline(time.Time) error  { return nil }
func (s *streams) SetWriteDeadline(time.Time) error { return nil }

// execAddr is the address of either end.
type execAddr struct{}

func (execAddr) Network() string { return "exec" }
func (execAddr) String() string  { return "exec" }

// closeWrite says on conn that no more is coming, and still reads: an answer to
// what was sent may be on its way.
func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = conn.Close()
}
