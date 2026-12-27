package boxrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// errStopped ends a child whose engine asked for it, or left.
var errStopped = errors.New("the run was ended")

// Do is the box's end, which [Command] becomes: it asks for its run over stdin and
// stdout, does it and says how it ended. An error is a run nobody was told the end
// of.
func Do(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	return do(ctx, stdin, stdout, openNetwork)
}

// do is [Do] with what says which of the box's network is open.
func do(ctx context.Context, stdin io.Reader, stdout io.Writer, open func() string) error {
	b := newBoxEnd(stdin, stdout)
	defer b.client.CloseIdleConnections()
	job, err := b.job(ctx, open())
	if err != nil {
		return fmt.Errorf("asking for the run: %w", err)
	}
	end, err := json.Marshal(b.run(ctx, job))
	if err != nil {
		return err
	}
	if err := b.send(context.WithoutCancel(ctx), pathEnd, bytes.NewReader(end)); err != nil {
		return fmt.Errorf("saying how the run ended: %w", err)
	}
	return nil
}

// boxEnd asks the engine's end.
type boxEnd struct{ client *http.Client }

func newBoxEnd(stdin io.Reader, stdout io.Writer) *boxEnd {
	gone := make(chan struct{})
	link := &streams{Reader: stdin, Writer: stdout, close: sync.OnceValue(func() error {
		close(gone)
		return nil
	})}
	var given atomic.Bool
	return &boxEnd{client: &http.Client{Transport: &http.Transport{
		Protocols: plainHTTP2(), DisableCompression: true,
		HTTP2: &http.HTTP2Config{StrictMaxConcurrentRequests: true, MaxReceiveBufferPerStream: streamWindow,
			SendPingTimeout: pingAfter, PingTimeout: pingWithin},
		// THERE IS ONE LINK, and an engine that is gone does not come back over
		// another. Nor is a second one refused while the first stands: the
		// transport asks for it where a request comes before the one that dialed has
		// put the link among those it shares, and takes the first as it is there.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if given.CompareAndSwap(false, true) {
				return link, nil
			}
			select {
			case <-gone:
				return nil, errors.New("the engine is gone")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}}}
}

// ask makes one request and answers its body, once the engine took it.
func (b *boxEnd) ask(ctx context.Context, method, path string, body io.Reader) (io.ReadCloser, error) {
	// The host is nobody's: there is one connection, whatever its name.
	req, err := http.NewRequestWithContext(ctx, method, "http://engine"+path, body)
	if err != nil {
		return nil, err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= http.StatusBadRequest {
		why, _ := io.ReadAll(io.LimitReader(res.Body, maxSaid))
		_ = res.Body.Close()
		return nil, fmt.Errorf("the engine refused %s: %s", path, bytes.TrimSpace(why))
	}
	return res.Body, nil
}

// send tells the engine one part of the run.
func (b *boxEnd) send(ctx context.Context, path string, body io.Reader) error {
	answer, err := b.ask(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	return answer.Close()
}

// job asks for the run, saying what of the network is open.
func (b *boxEnd) job(ctx context.Context, open string) (*jobMessage, error) {
	path := pathJob
	if open != "" {
		path += "?" + url.Values{openParam: {open}}.Encode()
	}
	body, err := b.ask(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	job := &jobMessage{}
	return job, json.NewDecoder(body).Decode(job)
}

// run is the whole of a run but the word of its end.
func (b *boxEnd) run(ctx context.Context, job *jobMessage) endMessage {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(errStopped)
	go func() {
		// AN ENGINE THAT IS GONE STOPS THE RUN TOO, failing what it was asked:
		// there is nobody left to run for.
		if answer, err := b.ask(ctx, http.MethodGet, pathStop, nil); err == nil {
			_ = answer.Close()
		}
		stop(errStopped)
	}()

	if err := b.layOut(ctx, job); err != nil {
		return endMessage{NotStarted: "laying out its files in the box: " + err.Error()}
	}
	closeWays, err := b.listen(ctx, job.Listen)
	defer closeWays()
	if err != nil {
		return endMessage{NotStarted: "opening its ways out of the box: " + err.Error()}
	}
	lines, copied, given := b.lines(ctx), b.copies(context.WithoutCancel(ctx), job.Copies), b.puts(ctx, job.Puts)
	res, err := childrun.Run(ctx, childrun.Spec{
		Binary: job.Binary, Args: job.Args, Dir: job.Dir, Stdin: stdinOf(job),
		// THE RUN'S LAST: of two values of one name os/exec gives a child the
		// later.
		Env: append(os.Environ(), job.Env...),
		// In memory: the room a file is given ahead would come out of the box's
		// memory too, for output that is mostly small.
		OutDir: os.TempDir(), Setting: "the box's " + os.TempDir(), InMemory: true,
		Out: lines.of(job.Out, stdoutLine), Err: lines.of(job.Err, stderrLine), Grace: job.Grace,
		Started: func() { _ = b.send(ctx, pathStarted, nil) },
	})
	// The engine has read every line and every file before it hears of the end.
	lines.end()
	copied()
	given()
	if err != nil {
		return endMessage{NotStarted: err.Error()}
	}
	end := endOf(res)
	end.Unkept = b.handBack(context.WithoutCancel(ctx), job, res)
	return end
}

// handBack sends what the child left, a stopped one's too, and answers why the
// directory to keep is lost. A part that cannot be sent is a link that is
// gone, which the word of the end meets as well.
func (b *boxEnd) handBack(ctx context.Context, job *jobMessage, res *childrun.Result) (unkept string) {
	_ = b.send(ctx, pathOutput+"stdout", strings.NewReader(res.Stdout))
	_ = b.send(ctx, pathOutput+"stderr", strings.NewReader(res.Stderr))
	if job.Keep == "" {
		return ""
	}
	kept, err := Pack(job.Keep, job.KeepBytes)
	if err == nil && kept != nil {
		err = b.send(ctx, pathKept, bytes.NewReader(kept))
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// openFile opens a file that a child may have made, and refuses anything else at
// its name. NOT BLOCKING, since opening a pipe waits for whoever writes to it.
func openFile(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is no file", name)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// layOut makes what the child finds.
func (b *boxEnd) layOut(ctx context.Context, job *jobMessage) error {
	for _, dir := range append(append([]string{}, job.Dirs...), job.Trees...) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for at, dir := range job.Trees {
		archive, err := b.ask(ctx, http.MethodGet, pathTree+strconv.Itoa(at), nil)
		if err != nil {
			return err
		}
		err = unpack(dir, archive)
		_ = archive.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	return nil
}

// listen stands at each address in the engine's place, until closeAll.
func (b *boxEnd) listen(ctx context.Context, at []Address) (closeAll func(), err error) {
	var (
		open    []net.Listener
		serving sync.WaitGroup
	)
	ctx, cancel := context.WithCancel(ctx)
	closeAll = func() {
		cancel()
		for _, ln := range open {
			_ = ln.Close()
		}
		serving.Wait()
	}
	for way, a := range at {
		if a.Network == "unix" {
			if err := os.MkdirAll(filepath.Dir(a.Address), 0o700); err != nil {
				return closeAll, err
			}
		}
		ln, err := (&net.ListenConfig{}).Listen(ctx, a.Network, a.Address)
		if err != nil {
			return closeAll, err
		}
		open = append(open, ln)
		serving.Go(func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				serving.Go(func() { b.forward(ctx, way, conn) })
			}
		})
	}
	return closeAll, nil
}

// forward carries one connection of the child's out by way.
func (b *boxEnd) forward(ctx context.Context, way int, conn net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() { _ = conn.Close() }()
	// The run's end reaches a connection that nobody closes.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	// ITS READING HALF ALONE: a request's body is closed once it is sent, and the
	// child, done asking, still waits for its answer.
	answer, err := b.ask(ctx, http.MethodPost, pathForward+strconv.Itoa(way), io.NopCloser(conn))
	if err != nil {
		return
	}
	defer func() { _ = answer.Close() }()
	_, _ = io.Copy(conn, answer)
	closeWrite(conn)
}

// lineSender carries the child's lines to the engine as they come, those of a
// stopped child too.
type lineSender struct {
	w    *io.PipeWriter
	sent chan struct{}
}

func (b *boxEnd) lines(ctx context.Context) *lineSender {
	r, w := io.Pipe()
	s := &lineSender{w: w, sent: make(chan struct{})}
	go func() {
		defer close(s.sent)
		_ = b.send(context.WithoutCancel(ctx), pathLines, r)
		// A link that is gone takes no line, and must hold up no child.
		_ = r.Close()
	}()
	return s
}

// of is m as childrun takes it, its lines, where they are wanted, sent as stream's.
func (s *lineSender) of(m streamMessage, stream byte) childrun.Stream {
	out := childrun.Stream{Kind: m.Kind, Keep: m.Keep, Last: m.Last}
	if m.Lines {
		out.OnLine = func(line string) { _ = writeLine(s.w, stream, line) }
	}
	return out
}

// end is every line sent and read.
func (s *lineSender) end() {
	_ = s.w.Close()
	<-s.sent
}

// stdinOf is nil for a child that is told nothing, which childrun takes for a
// child without a stdin.
func stdinOf(job *jobMessage) io.Reader {
	if len(job.Stdin) == 0 {
		return nil
	}
	return bytes.NewReader(job.Stdin)
}

// openNetwork is what this box still has of a network, "" for none.
func openNetwork() string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "its interfaces could not be read: " + err.Error()
	}
	return openOf(interfaces)
}

// openOf names each interface that is up beside the loopback. One that is down
// carries nothing, and a kernel puts a few of those into every new network.
func openOf(interfaces []net.Interface) string {
	var up []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 {
			up = append(up, i.Name)
		}
	}
	if len(up) == 0 {
		return ""
	}
	return "up in it beside the loopback: " + strings.Join(up, ", ")
}
