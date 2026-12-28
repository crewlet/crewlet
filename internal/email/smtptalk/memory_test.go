package smtptalk

import (
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// inUse is what this process holds.
func inUse() int {
	runtime.GC()
	runtime.GC() // what the first one found is free only behind the second
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int(stats.HeapAlloc + stats.StackInuse)
}

// hangs holds two hundred talks that go no further to what each may hold, the other side's
// half included.
func hangs(t *testing.T, most int, begin func(conn net.Conn), until func(conn net.Conn) net.Conn) {
	t.Helper()
	const talks = 200
	done := make(chan struct{}, talks)
	others := make([]net.Conn, talks)
	before := inUse()
	for at := range others {
		near, other := net.Pipe()
		go func() {
			begin(near)
			done <- struct{}{}
		}()
		others[at] = until(other)
	}
	each := (inUse() - before) / talks
	t.Logf("a talk holds %d bytes", each)
	if each > most {
		t.Errorf("a talk holds %d bytes, want no more than %d", each, most)
	}
	for _, conn := range others {
		_ = conn.Close()
	}
	for range others {
		<-done
	}
}

// TestTwoHundredTalksInTheMiddleOfAHandshake is the most that strangers can leave hanging:
// Go makes a slice of every two bytes of a hello, and keeps it until the handshake is over. A
// talk holds twenty times what may come before it has a word, and no more.
func TestTwoHundredTalksInTheMiddleOfAHandshake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &Server{Name: "mx.example.com"}
		server.TLS, _ = withKeyElsewhere(t)
		hello := weighty(t, maxWordless-1)
		hangs(t, 20*maxWordless, func(conn net.Conn) {
			if err := server.Serve(t.Context(), conn, here, discards{}); err == nil {
				t.Error("Serve says that all went well")
			}
		}, func(conn net.Conn) net.Conn {
			d := newDialog(t, conn)
			d.hears("220 ")
			d.says("EHLO client.example")
			d.hears("250-", "250-", "250-", "250-", "250-", "250 ")
			d.says("STARTTLS")
			d.hears("220 ")
			if _, err := conn.Write(hello); err != nil {
				t.Fatal(err)
			}
			// A pipe holds nothing, so the hello was read. What the server has to say to it comes
			// in one piece, and behind that it waits.
			if count, err := conn.Read(make([]byte, 16<<10)); err != nil || count < 200 {
				t.Fatalf("the server says %d bytes to the hello (%v), want its certificate", count, err)
			}
			return conn
		})
	})
}

// TestTwoHundredTalksInTheMiddleOfAMessage: WHAT A TALK HOLDS DOES NOT GROW WITH THE MESSAGE.
// 240 kB of it have come or gone, nothing more moves, and it holds less than that.
func TestTwoHundredTalksInTheMiddleOfAMessage(t *testing.T) {
	piece := strings.Repeat(strings.Repeat("x", 998)+"\r\n", 240)
	for name, protocols := range map[string][]string{
		"receiving": nil, "receiving, encrypted": {"smtp"},
		// Go keeps the room that the hello took.
		"receiving, encrypted, with a long hello": slices.Repeat([]string{strings.Repeat("x", 255)}, 70),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &Server{Name: "mx.example.com"}
				if protocols != nil {
					server.TLS, _ = withKeyElsewhere(t)
				}
				hangs(t, len(piece), func(conn net.Conn) {
					if err := server.Serve(t.Context(), conn, here, discards{}); err == nil {
						t.Error("Serve says that all went well")
					}
				}, func(conn net.Conn) net.Conn {
					d := newDialog(t, conn)
					d.hears("220 ")
					if protocols != nil {
						d.says("EHLO client.example")
						d.hears("250-", "250-", "250-", "250-", "250-", "250 ")
						d.says("STARTTLS")
						d.hears("220 ")
						d = d.encrypts(protocols...)
					}
					d.says("HELO client.example")
					d.hears("250 ")
					d.says("MAIL FROM:<>")
					d.hears("250 ")
					d.says("RCPT TO:<maya@mx.example.com>")
					d.hears("250 ")
					d.says("DATA")
					d.hears("354 ")
					d.says(piece) // a pipe holds nothing, so all of it was read when this returns
					return d.conn
				})
			})
		})
	}
	t.Run("sending", func(t *testing.T) {
		message := strings.Repeat(piece, 2)
		hangs(t, len(piece), func(conn net.Conn) {
			delivery := letter(t)
			delivery.Message = strings.NewReader(message)
			if got, err := Deliver(t.Context(), conn, delivery); err != nil || got.Outcome != Later {
				t.Errorf("Deliver gives %+v and %v, want later", got, err)
			}
		}, func(conn net.Conn) net.Conn {
			d := newDialog(t, conn)
			for _, answer := range []string{"220 hi", "250 EHLO", "250 MAIL", "250 RCPT", "354 DATA"} {
				d.says(answer)
				if answer != "354 DATA" {
					if _, err := d.in.ReadString('\n'); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := io.ReadFull(d.in, make([]byte, len(piece))); err != nil {
				t.Fatal(err)
			}
			return d.conn
		})
	})
}
