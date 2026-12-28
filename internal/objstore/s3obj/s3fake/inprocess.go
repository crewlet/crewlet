package s3fake

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
)

// InProcess is a client served by the bucket's handler in the caller's
// process, over no socket: for a case in a synctest bubble, whose clock stands
// still while a goroutine waits on a socket. There the bucket's latency, pace
// and hooks' waits are the bubble's time and the client's own work takes none
// of it, so a case decides by what the bucket made its client wait, not by how
// a loaded machine scheduled it. AN ANSWER'S BODY CROSSES A BUFFER
// ([inProcessBuffer]), as loopback's socket buffers let the bucket finish a
// range its client has not read yet. Start the server outside the bubble.
func (s *Server) InProcess() *http.Client {
	return &http.Client{Transport: inProcess{s: s}}
}

// inProcessBuffer is how many of a body's writes the bucket may make ahead of
// its client: at [pacedWriter]'s five milliseconds a write, far more than any
// range a case reads, so the buffer never paces an answer that loopback's
// socket would not.
const inProcessBuffer = 1 << 12

// inProcess serves a request through s's handler on a goroutine of its own,
// answering once the handler has written its status.
type inProcess struct{ s *Server }

// errCut is the body of an answer whose handler dropped its connection.
var errCut = errors.New("s3fake: the bucket dropped the connection")

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	in := req.Clone(req.Context())
	in.RequestURI = req.URL.RequestURI()
	in.Proto, in.ProtoMajor, in.ProtoMinor = "HTTP/1.1", 1, 1
	if in.Body == nil {
		in.Body = http.NoBody
	}
	w := &pipeWriter{ctx: req.Context(), header: http.Header{}, headed: make(chan struct{}),
		pieces: make(chan []byte, inProcessBuffer), gone: make(chan struct{})}
	go func() {
		defer func() {
			if p := recover(); p != nil {
				if p != http.ErrAbortHandler { //nolint:errorlint // the handler panics with the value itself
					panic(p)
				}
				w.end(errCut)
				return
			}
			w.end(nil)
		}()
		t.s.serve(w, in)
	}()
	select {
	case <-w.headed:
	case <-req.Context().Done():
		return nil, context.Cause(req.Context())
	}
	res := &http.Response{Status: strconv.Itoa(w.status) + " " + http.StatusText(w.status),
		StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: w.sent,
		ContentLength: -1, Body: &pipeBody{w: w}, Request: req}
	if n, err := strconv.ParseInt(w.sent.Get("Content-Length"), 10, 64); err == nil {
		res.ContentLength = n
	}
	if req.Method == http.MethodHead {
		res.Body = http.NoBody
	}
	return res, nil
}

// pipeWriter is the handler's side of one answer: its status and headers,
// then its body's writes, each a piece its client reads.
type pipeWriter struct {
	ctx    context.Context
	header http.Header
	status int
	sent   http.Header // the headers as the status was written
	headed chan struct{}
	pieces chan []byte
	// gone is closed once the client closed the body: every write after it
	// fails, as one to a closed connection does.
	gone     chan struct{}
	goneOnce sync.Once
	// held is the last write, sent at the next or as the handler returns:
	// a paced write waits out its piece's crossing after it is made, so a
	// piece reaches the client once crossed, and the last only once the
	// bucket has let the request go and counts it out of its hand.
	held []byte
	// err is how the body ends, set before pieces is closed.
	err error
}

func (w *pipeWriter) Header() http.Header { return w.header }

func (w *pipeWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status, w.sent = status, w.header.Clone()
	close(w.headed)
}

func (w *pipeWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if err := w.send(); err != nil {
		return 0, err
	}
	w.held = append([]byte(nil), b...)
	return len(b), nil
}

// send hands the client the held write, if there is one.
func (w *pipeWriter) send() error {
	if w.held == nil {
		return nil
	}
	select {
	case w.pieces <- w.held:
		w.held = nil
		return nil
	case <-w.gone:
		return io.ErrClosedPipe
	case <-w.ctx.Done():
		return context.Cause(w.ctx)
	}
}

// Flush is [http.Flusher]'s: every write already reaches the client's side.
func (w *pipeWriter) Flush() {}

// end closes the body as the handler returned, with err (nil: whole).
func (w *pipeWriter) end(err error) {
	w.WriteHeader(http.StatusOK)
	if err == nil {
		err = w.send()
	}
	w.err = err
	close(w.pieces)
}

// pipeBody is the client's side of one answer's body.
type pipeBody struct {
	w    *pipeWriter
	left []byte
	// ended is what the read that ended the body answered, and what every
	// read after it answers, as net/http's body does: a client may cancel
	// the request's context at the end and read once more, and that read is
	// still the end, never the cancellation.
	ended error
}

func (b *pipeBody) Read(p []byte) (int, error) {
	if b.ended != nil {
		return 0, b.ended
	}
	for len(b.left) == 0 {
		select {
		case piece, ok := <-b.w.pieces:
			if !ok {
				b.ended = cmp.Or(b.w.err, io.EOF)
				return 0, b.ended
			}
			b.left = piece
		case <-b.w.gone:
			return 0, http.ErrBodyReadAfterClose
		case <-b.w.ctx.Done():
			return 0, context.Cause(b.w.ctx)
		}
	}
	n := copy(p, b.left)
	b.left = b.left[n:]
	return n, nil
}

func (b *pipeBody) Close() error {
	b.w.goneOnce.Do(func() { close(b.w.gone) })
	return nil
}
