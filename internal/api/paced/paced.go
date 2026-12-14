// Package paced is THE PER-MEBIBYTE PACE A CLIENT'S CONNECTION IS HELD TO,
// both ways: a request's body read, and a response's body written, each
// mebibyte inside the object store's one pace.
//
// # Why every streamed body needs it
//
// The server's ReadTimeout and WriteTimeout are deliberately unset
// (cmd/crewlet's apiIdleTimeout says why), so a route that streams a body
// bounds it itself: unbounded, a client could trickle a gibibyte upload a byte
// at a time, or open a download and never read it, and hold a handler and a
// connection slot as long as it liked. One deadline over the whole body
// cannot be the bound either, because a file may be a gibibyte and so can a
// push, and any single figure is either a cap on real transfers or no bound on
// a trickle.
//
// # The pace is the object store's, and only the client's time is charged
//
// [Pace] is [objstore.MiBPace], THE object store's one floor, which every leg
// a file's bytes cross is held to, the client's included, so no leg can be
// retuned out from under another. And it is CHARGED ONLY FOR THE TIME THE
// CLIENT IS WAITED ON, never the server's own: storing what arrived can take a
// broker's publish acknowledgements or a bucket's part upload, and fetching
// what a download sends can wait on the store, and neither is the client's
// time to spend.
//
// Three shapes, one pace: [Body] for a request read as the server needs it,
// [Writer] for a response written as it is produced, and [Send] for a stored
// file handed back whole — which is a Writer fed the file's pieces as the
// store hands them over, compressed first where [SendGzip] sends it.
//
// ONE PACKAGE for every surface that streams a body to or from a client — a
// project's files, an artifact's uploads and downloads and the artifact
// origin's files, Gitlet's git requests and responses, and a seat's browser
// screen — so two surfaces cannot hold one client to two paces, and two copies
// of the rule cannot drift (ADR-0008). TestOnePacingImplementation refuses a
// deadline set on a client's connection anywhere else under internal/api,
// internal/gitlet/host or internal/artifactserve, the places a client's
// connection is served. The one other such deadline there is
// httpjson.ReadBody's, which bounds a small body as a whole and is not a pace.
// The gate judges what a deadline is set on (a ResponseController, a
// ResponseWriter asserted to a deadline interface, a hijacked connection
// followed through the function that took it), typed from net/http's and
// net's own declarations, never by the method's name. Its exemptions are
// functions, never files: this package's Read, Write and End and ReadBody, so
// a second loop beside them is a finding, and each exempt function must still
// set one. A connection that leaves the function that took it, or a receiver
// the walk cannot type, is reported; a bound on a socket the server accepted
// itself (the hook relay's handshake) is no pace.
//
// # Measured
//
// On four vCPUs of a 2.8 GHz Xeon shared with other builds, with Go 1.27, in
// ONE SESSION of bench_test.go's BenchmarkConnection — five rounds of three
// seconds an arm, each round also sending through Send with the piece sizes
// [sendPiece] was chosen against, interleaved so that a drift in the
// machine's load lands on every arm alike: over a loopback connection, 64
// MiB a response, a Writer fed 64 KiB writes — a git response's shape —
// moves 1.69–2.18 GB/s against 1.70–2.68 GB/s for the same writes made
// plainly (medians 1.80 and 2.12): the deadline, the two clock readings and
// the flush at every write cost about a seventh where nothing but the CPU
// limits the transfer, which no link of 10 Gb/s or less can see. A stored
// file through Send, which copies each piece out of its source first, moves
// 1.22–1.42 GB/s (median 1.35) in those rounds. Send's own cost, into a
// writer that takes every byte at once (BenchmarkSend, five counts of three
// seconds, the same day), is 0.28–0.31 µs and one 16-byte allocation for a
// 4 KiB file, and 6.4–7.8 GB/s for a 64 MiB one.
package paced

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// Pace is how long each mebibyte is given to cross the connection, in either
// direction: a request's to arrive, a response's to be taken by the client.
const Pace = objstore.MiBPace

// ErrBody is a request body that could not be read to its end — the client's
// connection, not the store's, so a route answers it 400 rather than 503.
var ErrBody = errors.New("paced: the request body could not be read")

// ErrTooSlow is a response cut because the client took more than [Pace] to
// take a mebibyte of it ([Writer.Write]). Any other write error is the
// connection's own, a client that went away, so a surface that records how a
// response ended tells a reader cut for its pace from one that left by it.
var ErrTooSlow = errors.New("paced: the client took more than the pace to take a mebibyte")

// Unread is [ErrBody] as the person whose upload it was reads it, on every
// surface that streams a file in.
//
// NEVER THE ERROR ITSELF, whose words after the sentinel are the read's own
// failure as Go and net/http spell it — "unexpected EOF", "read tcp
// 10.0.0.4:443->203.0.113.9:51234: i/o timeout", "a mebibyte of it took more
// than 30s to arrive" — which a surface logs. Every one has the same remedy.
const Unread = "The upload didn't arrive in full, so nothing was stored. " +
	"Send it again."

// Body is a request's body, every mebibyte of it read inside a budget of
// [Pace]: each Read is given what is left of its mebibyte's budget as the
// connection's read deadline, and only the time spent inside Reads is charged
// against it. A failure is [ErrBody]; the end of the body is io.EOF itself.
type Body struct {
	r    io.Reader
	rc   *http.ResponseController
	pace time.Duration

	// now is the clock the time spent inside a Read is measured on, and
	// each read deadline is set from.
	now func() time.Time

	// left is how many bytes of the current mebibyte are still to arrive,
	// and budget how much of its pace is left to spend on them.
	left   int64
	budget time.Duration
}

// NewBody paces a request's body r at [Pace] a mebibyte, measured on now; rc
// carries the read deadlines to the request's connection.
func NewBody(r io.Reader, rc *http.ResponseController, now func() time.Time) *Body {
	return newBody(r, rc, Pace, now)
}

// newBody is [NewBody] at any pace, for a case that shortens it.
func newBody(r io.Reader, rc *http.ResponseController, pace time.Duration, now func() time.Time) *Body {
	return &Body{r: r, rc: rc, pace: pace, now: now}
}

// Read reads the body, inside what is left of the current mebibyte's budget.
// THE CALLER DRIVES THE READS, so the pace is kept HERE, on the time spent
// inside Read, the only time the client is being waited on. Each Read's
// deadline is the rest of its mebibyte's budget, and what it took is charged
// against it; a mebibyte that arrives opens the next one's whole budget. A
// deadline re-armed whole at every Read would admit a byte every twenty-nine
// seconds for ever, and a wall-clock charge would bill the client for the
// server's own work. http.ErrNotSupported is ignored, as httpjson.ReadBody
// ignores it: the budget is still kept. A failure is tagged as the client's
// ([ErrBody]); io.EOF passes untouched, since the store ends an object only
// there ([objstore.Fill]) and a tagged one would read as failure.
func (b *Body) Read(p []byte) (int, error) {
	if b.left <= 0 {
		b.left, b.budget = objstore.MiB, b.pace
	}
	if b.budget <= 0 {
		return 0, fmt.Errorf("%w: a mebibyte of it took more than %v to arrive",
			ErrBody, b.pace)
	}
	start := b.now()
	if err := b.rc.SetReadDeadline(start.Add(b.budget)); err != nil &&
		!errors.Is(err, http.ErrNotSupported) {
		return 0, fmt.Errorf("%w: %w", ErrBody, err)
	}
	n, err := b.r.Read(p)
	b.budget -= b.now().Sub(start)
	b.left -= int64(n)
	if b.left <= 0 {
		// A READ THAT CROSSED INTO THE NEXT MEBIBYTE has paid for this
		// one; what it carried past the boundary counts toward the next,
		// which opens with its whole budget.
		b.left, b.budget = objstore.MiB+b.left, b.pace
	}
	if err == nil || err == io.EOF {
		return n, err
	}
	return n, fmt.Errorf("%w: %w", ErrBody, err)
}

// Writer writes to a client at [Pace] a mebibyte, charged only for the time
// inside the connection's Write and Flush, FLUSHING AFTER EVERY WRITE: a git
// process's keepalives and progress lines must reach the client when written,
// or a balancer's idle timeout cuts a transfer that is merely working. [Send]
// is this Writer fed pieces, so both keep one pace.
//
// The accounting mirrors [Body]'s, except that a Write returns only once ALL
// of p is taken: a write crossing a mebibyte's end is two pieces, each flushed
// under its own mebibyte's deadline, or a client keeping the pace exactly
// would be given the leftover budget for the next mebibyte's bytes too, and
// cut. The handler defers [Writer.End] as it makes the Writer. Not safe for
// concurrent use, as the http.ResponseWriter beneath it is not.
type Writer struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	pace time.Duration

	// now is the clock the time spent inside a write is measured on, and
	// each write deadline is set from.
	now func() time.Time

	// left is how many bytes of the current mebibyte are still to be
	// taken, and budget how much of its pace is left to spend on them.
	left   int64
	budget time.Duration
}

// NewWriter paces writes to w at [Pace] a mebibyte, measured on now.
func NewWriter(w http.ResponseWriter, now func() time.Time) *Writer {
	return &Writer{w: w, rc: http.NewResponseController(w), pace: Pace, now: now}
}

// Write writes p to the client and flushes it, each piece of it — the part
// in one mebibyte — written and flushed inside what is left of that
// mebibyte's budget.
//
// A budget already spent is refused before anything is written, with
// [ErrTooSlow] naming the pace; so is a write the connection cut at the
// deadline this set (os.ErrDeadlineExceeded, wrapped beside it), since what
// that says is the same — the client took longer than the pace to take a
// mebibyte. Any other failure is the connection's own, returned as it is.
//
// An empty p writes nothing and still flushes, so a caller can push what it
// wrote through the ResponseWriter directly — its headers — to the client.
func (w *Writer) Write(p []byte) (int, error) {
	written := 0
	for {
		if w.left <= 0 {
			w.left, w.budget = objstore.MiB, w.pace
		}
		if w.budget <= 0 {
			return written, w.tooSlow(nil)
		}
		piece := p[written:]
		last := int64(len(piece)) <= w.left
		if !last {
			piece = piece[:w.left]
		}
		start := w.now()
		if err := w.rc.SetWriteDeadline(start.Add(w.budget)); err != nil &&
			!errors.Is(err, http.ErrNotSupported) {
			return written, err
		}
		n, err := w.w.Write(piece)
		if err == nil && n < len(piece) {
			// A short write with no error breaks io.Writer's contract;
			// io.Copy reads one as io.ErrShortWrite, and so does this.
			err = io.ErrShortWrite
		}
		if err == nil {
			// FLUSHED HERE, under the same deadline and charged to the
			// same mebibyte: the flush is what puts the bytes on the
			// wire, so its time is the client's as much as the write's.
			// Every piece, a crossing write's first among them: left in
			// net/http's buffer, the bytes that end a mebibyte would go
			// out with the next piece, under the next mebibyte's budget.
			if ferr := w.rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
				err = ferr
			}
		}
		w.budget -= w.now().Sub(start)
		w.left -= int64(n)
		written += n
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded):
			return written, w.tooSlow(err)
		case err != nil:
			return written, err
		case last:
			return written, nil
		}
	}
}

// End gives the connection's write deadline what is left of the current
// mebibyte's budget (a whole [Pace] once the last write completed a mebibyte),
// measured from now, for the bytes net/http writes after the handler returns.
//
// WHY: net/http writes the end of a response itself (a chunked terminator)
// under the write deadline in force. The last Write's deadline was measured
// from that write's START, so the handler's later work (reaping a git process,
// publishing an audit record) would come out of the client's budget, which
// this package never charges: a client near the floor would get a response
// cut short of its terminator, and git reports a succeeded fetch or push as a
// failed RPC. A handler defers End as it makes the Writer. A spent budget
// sets the deadline to now. End reports nothing: the handler is returning.
func (w *Writer) End() {
	budget := w.budget
	if w.left <= 0 {
		// The last write completed its mebibyte: what follows is the next
		// one's, which opens whole.
		budget = w.pace
	}
	_ = w.rc.SetWriteDeadline(w.now().Add(max(budget, 0)))
}

// tooSlow is [ErrTooSlow] naming the pace, with cut beside it when the
// connection cut the write.
func (w *Writer) tooSlow(cut error) error {
	if cut == nil {
		return fmt.Errorf("%w (%v)", ErrTooSlow, w.pace)
	}
	return fmt.Errorf("%w (%v): %w", ErrTooSlow, w.pace, cut)
}

// Send writes src to the client through a [Writer], [sendPiece] at a time,
// so each mebibyte is written under its own [Pace] — and the time spent
// waiting on the store for the next piece is never the client's, because the
// Writer charges only the time inside its writes.
//
// Done only where src answers io.EOF itself ([objstore.Fill]): a source cut
// short is a failure, which the caller turns into a cut response rather than
// one ended as if it were whole. The response is ended through the Writer
// ([Writer.End]) whichever way Send returns.
func Send(w http.ResponseWriter, src io.Reader, now func() time.Time) error {
	out := NewWriter(w, now)
	defer out.End()
	piece, _ := sendPieces.Get().(*[]byte)
	defer sendPieces.Put(piece)
	buf := *piece
	for {
		n, end, err := objstore.Fill(src, buf)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if end {
			return nil
		}
	}
}

// SendGzip is [Send] for a stored file gzipped as it goes: [sendPiece] of src
// at a time is compressed, and what that produced is sent as Send sends a
// file, so a gzipped download holds what a plain one does beside the
// compressor's state and the compressed bytes not yet written. The pace is
// charged on the compressed bytes, the ones the client takes.
func SendGzip(w http.ResponseWriter, src io.Reader, now func() time.Time) error {
	piece, _ := sendPieces.Get().(*[]byte)
	defer sendPieces.Put(piece)
	g := &gzipping{src: src, in: *piece}
	g.zw = gzip.NewWriter(&g.out)
	return Send(w, g, now)
}

// gzipping is src compressed as it is read, a piece of src at a time,
// answering io.EOF itself once the gzip is closed ([objstore.Fill]).
type gzipping struct {
	src  io.Reader
	zw   *gzip.Writer
	in   []byte
	out  bytes.Buffer
	done bool
}

func (g *gzipping) Read(p []byte) (int, error) {
	for g.out.Len() == 0 {
		if g.done {
			return 0, io.EOF
		}
		n, end, err := objstore.Fill(g.src, g.in)
		if err != nil {
			return 0, err
		}
		if _, err := g.zw.Write(g.in[:n]); err != nil {
			return 0, err
		}
		if end {
			if err := g.zw.Close(); err != nil {
				return 0, err
			}
			g.done = true
		}
	}
	return g.out.Read(p)
}

// sendPiece is how much of a stored file [Send] reads before it writes, and so
// the memory every download in flight holds while it runs: a client at the
// floor takes a mebibyte every thirty seconds, and the object store streams
// objstore.ServedReads downloads at once per node, which its figures count.
//
// 64 KiB, the size of a git response's pieces (gitproc.CopyBuffer). Not a
// mebibyte: the Writer carries each mebibyte's budget across writes of any
// size, so the piece is chosen on cost. BenchmarkConnection/send over loopback
// (64 MiB file): 1.35 GB/s median in 64 KiB pieces, 1.27 in 256 KiB, 1.45 in a
// mebibyte. That lead is inside the runs' spread and shows only where the CPU
// alone limits the transfer, never behind a real link, while a sixteenth of
// the memory holds a thousand slow downloads to 64 MiB rather than a gibibyte.
const sendPiece = 64 << 10

// sendPieces keeps [Send]'s pieces between downloads, so a download — an
// attachment of a few kibibytes as much as a gibibyte's file — allocates
// none. One allocated per download — a mebibyte, as Send was first written
// — cost a 4 KiB file 233 µs and a mebibyte of garbage
// (BenchmarkSend/size=4KiB: 1,048,593 B/op); pooled, 0.28–0.31 µs and 16
// B/op.
var sendPieces = sync.Pool{New: func() any {
	piece := make([]byte, sendPiece)
	return &piece
}}
