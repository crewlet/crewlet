package smtptalk

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Why nothing more is read, besides the end of a connection or of a wait.
var (
	// errBareLF is a command that ends in an LF without a CR.
	errBareLF = errors.New("smtptalk: a command ended in a bare LF")
	// errWordless is a client that has maxWordless behind it.
	errWordless = errors.New("smtptalk: too much of TLS came without a word of the talk")
)

// past is a deadline that has gone by: a read that has it returns at once.
var past = time.Unix(1, 0)

// wire is the connection under a talk. Every wait on it ends: by the time it was
// given, or with the talk's context, whose end calls cut.
type wire struct {
	raw  net.Conn      // as it was handed over
	conn net.Conn      // raw, or TLS over it
	in   *bufio.Reader // over conn, and all that is read ahead

	mu      sync.Mutex // held while a deadline is set
	cutOff  bool       // the context has ended: no read waits any more
	leaving bool       // the last word is being said, which the context no longer cuts
}

func newWire(conn net.Conn) *wire {
	return &wire{raw: conn, conn: conn, in: bufio.NewReaderSize(conn, maxLine)}
}

// timed is the connection as TLS has it, which would give its own last word five
// seconds. How long a write may take is the wire's to say, on the connection itself.
type timed struct{ net.Conn }

// SetWriteDeadline does nothing.
func (timed) SetWriteDeadline(time.Time) error { return nil }

// scant is the connection as a server's TLS has it, which it hands maxWordless bytes and then
// none before a byte of the talk came out of them. TLS keeps a message of its own until that
// is whole. Go lets one have 64 KiB, and 256 where it says that it is a certificate, which
// nobody asks for here: in the handshake, and behind it too.
type scant struct {
	timed
	left int
}

func (s *scant) Read(into []byte) (int, error) {
	if s.left == 0 {
		return 0, errWordless
	}
	count, err := s.timed.Read(into[:min(len(into), s.left)])
	s.left -= count
	return count, err
}

// worded is the talk over TLS on a scant connection.
type worded struct {
	*tls.Conn
	under *scant
}

func (w worded) Read(into []byte) (int, error) {
	count, err := w.Conn.Read(into)
	if count > 0 {
		w.under.left = maxWordless
	}
	return count, err
}

// encrypt goes on over TLS. What was read ahead in the clear is thrown away, since it is
// no part of the encrypted talk.
func (w *wire) encrypt(conn net.Conn) {
	w.conn = conn
	w.in.Reset(conn)
}

// cut ends every read, now and later. A write keeps a moment, since what waits for a
// stopping server is told so, and TLS cannot go on after a write that broke off.
func (w *wire) cut() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.leaving {
		return
	}
	w.cutOff = true
	_ = w.raw.SetReadDeadline(past)
	_ = w.raw.SetWriteDeadline(time.Now().Add(lastTime))
}

// readUntil gives the reads to come their time, which they have together. The zero
// time is none. A deadline that cannot be set is one of a closed connection, and the
// read says so.
func (w *wire) readUntil(deadline time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.cutOff {
		_ = w.raw.SetReadDeadline(deadline)
	}
}

// writeUntil gives the writes to come their time: a moment, once the talk was cut.
func (w *wire) writeUntil(deadline time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cutOff {
		deadline = time.Now().Add(lastTime)
	}
	_ = w.raw.SetWriteDeadline(deadline)
}

// write sends bytes, all of them or an error.
func (w *wire) write(data []byte, most time.Duration) error {
	w.writeUntil(time.Now().Add(most))
	_, err := w.conn.Write(data)
	return err
}

// command reads one line that ends in CRLF, without it. The line is good until the
// next read.
func (w *wire) command() ([]byte, error) {
	w.readUntil(time.Now().Add(commandTime))
	line, err := w.in.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	line, whole := bytes.CutSuffix(line, []byte("\r\n"))
	if !whole {
		return nil, errBareLF
	}
	return line, nil
}

// early reports whether the other side has said more already. It looks for it on the
// connection too: what was read ahead ends where a stranger can reckon that it will.
func (w *wire) early() bool {
	w.readUntil(time.Now().Add(lookTime))
	_, err := w.in.Peek(1)
	return err == nil
}

// watch calls gone if the other side leaves, until it is stopped, which it has to be
// before anything else reads. It reads ahead and takes nothing: a client may send its
// next command before it has its answer (RFC 2920), and then the watch is over. An end
// behind that may come from one that has said all it has to say and still listens.
func (w *wire) watch(gone func()) (stop func()) {
	w.readUntil(time.Time{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := w.in.Peek(1); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			gone()
		}
	}()
	return func() {
		w.readUntil(past)
		<-done
	}
}

// leave has the last word heard. A connection that is closed with something unread is
// reset, and a reset takes back what the other side has not read yet. So this side
// only says that it is done, and reads on for a moment before the connection closes.
func (w *wire) leave() {
	w.mu.Lock()
	w.leaving = true
	_ = w.raw.SetDeadline(time.Now().Add(lastTime))
	w.mu.Unlock()
	if encrypted, is := w.conn.(worded); is {
		_ = encrypted.CloseWrite()
	}
	if half, can := w.raw.(interface{ CloseWrite() error }); can {
		_ = half.CloseWrite()
		_, _ = io.Copy(io.Discard, w.raw)
	}
}

// close ends the connection. TLS says that it ends, where that is not said yet.
func (w *wire) close() {
	w.writeUntil(time.Now().Add(lastTime))
	_ = w.conn.Close()
}
