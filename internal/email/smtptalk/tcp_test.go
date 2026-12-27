package smtptalk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

// loopback is one TCP connection of this machine to itself, by both its ends.
func loopback(t testing.TB) (client, server net.Conn) {
	t.Helper()
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var dial net.Dialer
	if client, err = dial.DialContext(t.Context(), "tcp", listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if server, err = listener.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return client, server
}

// listening is a connection that keeps the last 24 bytes that came: one encrypted alert.
type listening struct {
	net.Conn
	last []byte
}

func (l *listening) Read(into []byte) (int, error) {
	count, err := l.Conn.Read(into)
	l.last = append(l.last, into[:count]...)
	l.last = l.last[max(0, len(l.last)-24):]
	return count, err
}

// TestALastWordIsHeard although more is on its way: a connection that is closed with
// something unread is reset, and a reset would take the word back.
func TestALastWordIsHeard(t *testing.T) {
	for name, encrypted := range map[string]bool{"in the clear": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			server := &Server{Name: "mx.example.com"}
			if encrypted {
				server.TLS, _ = withKeyElsewhere(t)
			}
			client, conn := loopback(t)
			done := make(chan error, 1)
			go func() { done <- server.Serve(t.Context(), conn, here, &record{}) }()
			seen := &listening{Conn: client}
			d := newDialog(t, seen)
			d.hears("220 ")
			if encrypted {
				d.says("EHLO client.example")
				d.hears("250-", "250-", "250-", "250-", "250-", "250 ")
				d.says("STARTTLS")
				d.hears("220 ")
				d = d.encrypts()
			}
			// Everything the client has to say is on its way before it listens.
			if _, err := io.WriteString(d.conn, strings.Repeat("x", 256<<10)); err != nil {
				t.Fatalf("the talk was gone while the client spoke: %v", err)
			}
			d.hears("421 4.5.2 ")
			if _, err := d.in.ReadByte(); !errors.Is(err, io.EOF) {
				t.Errorf("behind the last word comes %v, want the end", err)
			}
			// An alert in TLS 1.3 is a record of 19 bytes: the end is said, not only there.
			if encrypted && !bytes.HasPrefix(seen.last, []byte{0x17, 3, 3, 0, 19}) {
				t.Errorf("the last record is %x, want the one that says that nothing more comes", seen.last)
			}
			_ = client.Close()
			<-done
		})
	}
}

// withData is a talk over TCP as far as it takes a message, seen from the client.
func withData(t *testing.T, door Door) (d *dialog, client *net.TCPConn, done <-chan error) {
	t.Helper()
	near, conn := loopback(t)
	ended := make(chan error, 1)
	go func() { ended <- mx.Serve(t.Context(), conn, here, door) }()
	d = newDialog(t, near)
	d.hears("220 ")
	d.says("HELO client.example")
	d.hears("250 ")
	d.says("MAIL FROM:<>", "RCPT TO:<maya@mx.example.com>", "DATA")
	d.hears("250 ", "250 ", "354 ")
	return d, near.(*net.TCPConn), ended
}

// TestAClientThatLeftIsKnownToHaveLeft: over TCP an answer to a closed connection seems to
// go out, so the door would think that the client has it. One that has only closed its own
// side may still listen. Nobody can tell the two apart, so it hears what the door says by
// then, and the door is told that nobody may have.
func TestAClientThatLeftIsKnownToHaveLeft(t *testing.T) {
	for name, test := range map[string]struct {
		leaves func(*net.TCPConn)
		hears  string
	}{
		"closed":         {leaves: func(c *net.TCPConn) { _ = c.Close() }},
		"reset":          {leaves: func(c *net.TCPConn) { _ = c.SetLinger(0); _ = c.Close() }},
		"closed by half": {leaves: func(c *net.TCPConn) { _ = c.CloseWrite() }, hears: "250 2.0.0 Taken\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			whole := make(chan struct{})
			door := &record{}
			door.message = func(ctx context.Context, envelope Envelope, message io.Reader) Answer {
				answer := door.read(envelope, message)
				close(whole)
				<-ctx.Done()
				return answer
			}
			d, client, done := withData(t, door)
			d.says(".")
			<-whole
			test.leaves(client)
			if err := <-done; !errors.Is(err, errGone) || door.unheard != 1 {
				t.Errorf("Serve says %v, and the door was told %d times that nobody heard it; want that the client left, and once", err, door.unheard)
			}
			if heard, _ := io.ReadAll(d.in); string(heard) != test.hears {
				t.Errorf("behind its message the client hears %q, want %q", heard, test.hears)
			}
		})
	}
}

// TestAClientThatHasSaidAllStillListens: one that sends its QUIT along, and then says that
// nothing more comes, is not gone. It has its answers.
func TestAClientThatHasSaidAllStillListens(t *testing.T) {
	door := &record{}
	d, client, done := withData(t, door)
	d.says(".", "QUIT")
	_ = client.CloseWrite()
	d.hears("250 2.0.0 Taken", "221 ")
	if err := <-done; err != nil || door.unheard != 0 {
		t.Errorf("Serve says %v, and the door was told %d times that nobody heard it; want nothing of both", err, door.unheard)
	}
}
