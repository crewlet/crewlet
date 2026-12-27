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

// TestTwoHundredTalksInTheMiddleOfAMessage is what strangers can leave hanging in one
// process. WHAT A TALK HOLDS DOES NOT GROW WITH THE MESSAGE: 240 kB of it have come or
// gone, nothing more moves, and it holds less than that, the other side's half included.
func TestTwoHundredTalksInTheMiddleOfAMessage(t *testing.T) {
	const talks = 200
	piece := strings.Repeat(strings.Repeat("x", 998)+"\r\n", 240)
	hangs := func(t *testing.T, begin func(conn net.Conn), until func(conn net.Conn) net.Conn) {
		t.Helper()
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
		if each > len(piece) {
			t.Errorf("a talk holds %d bytes, want less than the %d of its message", each, len(piece))
		}
		for _, conn := range others {
			_ = conn.Close()
		}
		for range others {
			<-done
		}
	}
	for name, protocols := range map[string][]string{
		"receiving": nil, "receiving, encrypted": {"smtp"},
		// Go takes a hello of 64 KiB, and keeps the room that it took.
		"receiving, encrypted, with a long hello": slices.Repeat([]string{strings.Repeat("x", 255)}, 235),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &Server{Name: "mx.example.com"}
				if protocols != nil {
					server.TLS, _ = withKeyElsewhere(t)
				}
				hangs(t, func(conn net.Conn) {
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
		hangs(t, func(conn net.Conn) {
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
