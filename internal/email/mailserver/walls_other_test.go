//go:build !linux

package mailserver

import (
	"errors"
	"net"
	"testing"

	"github.com/crewlet/crewlet/internal/walled"
)

// WITHOUT WALLS NO EMAIL IS OPENED, and nobody hears a no for that: the email is to come again.
func TestWithoutWallsNoEmailIsOpened(t *testing.T) {
	s := New(Options{Names: dns(nil)})
	defer func() { _ = s.Close() }()
	later := func(what string, err error) {
		t.Helper()
		var bad *Broken
		if !errors.Is(err, walled.ErrNoLock) || errors.As(err, &bad) {
			t.Errorf("%s comes to %v", what, err)
		}
	}
	email := fileOf(t, "From: ada@example.com\r\n\r\nHello\r\n")
	_, err := s.Read(t.Context(), email)
	later("a reading", err)
	_, err = s.Prove(t.Context(), envelope(), email)
	later("a proof", err)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Greet(t.Context(), c.(*net.TCPConn), "out.example.com")
	later("a hello", err)
}
