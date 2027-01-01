//go:build !linux

package mailserver

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/walled"
)

// WITHOUT WALLS NO EMAIL IS OPENED, and nobody hears a no for that: the email is to come again.
func TestWithoutWallsNoEmailIsOpened(t *testing.T) {
	s := New(Options{Names: dns(nil), Folder: t.TempDir(), Name: func() string { return "mx.example.org" }})
	defer func() { _ = s.Close() }()
	s.texts.free = 0
	later := func(what string, err error) {
		t.Helper()
		var bad *Broken
		if !errors.Is(err, walled.ErrNoLock) || errors.As(err, &bad) {
			t.Errorf("%s comes to %v", what, err)
		}
	}
	at := netip.MustParseAddr(client)
	letter, err := s.Keep(t.Context(), email.NetworkOf(at), strings.NewReader("From: ada@example.com\r\n\r\nHello\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = letter.Close() }()
	_, err = s.Read(t.Context(), letter)
	later("a reading", err)
	_, err = s.Prove(t.Context(), envelope(), letter)
	later("a proof", err)
	connected := func() (its, mine *net.TCPConn) {
		mine, its, err := loopback(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return its, mine
	}
	its, _ := connected()
	_, err = s.Greet(t.Context(), its, "out.example.com")
	later("a hello", err)
	its, mine := connected()
	over := make(chan error, 1)
	go func() { over <- s.Serve(t.Context(), its, at, &porter{}) }()
	if heard, err := io.ReadAll(mine); err != nil || string(heard) != comeAgain+"\r\n" {
		t.Errorf("a mail server hears %q, %v", heard, err)
	}
	later("a talk", <-over)
	later("a trial", s.Try(t.Context()))
}
