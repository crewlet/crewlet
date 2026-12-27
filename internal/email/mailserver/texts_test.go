package mailserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailread"
)

// keeping is a server that keeps texts, however little of this machine's disk is free.
func keeping(t testing.TB) *Server {
	t.Helper()
	s := opened(t, Options{Folder: t.TempDir()})
	s.texts.free = 0
	return s
}

// nothing is a text of as many zeros as anybody wants.
type nothing struct{}

func (nothing) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// keeps has a server keep a text of size bytes from client.
func keeps(t testing.TB, s *Server, client string, size int64) (*os.File, error) {
	t.Helper()
	f, err := s.Keep(t.Context(), netip.MustParseAddr(client), io.LimitReader(nothing{}, size))
	if (f == nil) == (err == nil) {
		t.Errorf("there is the file %v beside the error %v", f, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, err
}

// STRANGERS CANNOT FILL THE DISK, on which the engine's own store is: what they take has an
// end for one network, however many addresses that has, and for all of them. It is free again
// once whoever has a text has closed it, and that is all that anybody has to do for it.
func TestStrangersCannotFillTheDisk(t *testing.T) {
	s := keeping(t)
	s.texts.most, s.texts.each = 600, 100
	files := map[string]*os.File{}
	for n, c := range []struct {
		client string
		size   int64
		fits   bool
	}{
		{"93.184.215.1", 100, true},
		{"93.184.215.2", 1, false}, // the same network
		{"93.184.216.1", 101, false},
		{"93.184.216.1", 60, true}, // what the one before had taken is free again
		{"93.184.216.1", 41, false},
		{"93.184.216.1", 40, true},
		{"2606:4700:0:1::1", 100, true},
		{"2606:4700:0:1::2", 1, false},
		{"2606:4700:0:2::1", 100, true},
		{"2606:4700:0:3::1", 1, false}, // whoever has a /48 has it all, and it may take as much as two
		{"93.184.217.1", 100, true},
		{"93.184.218.1", 99, true},
		{"93.184.219.1", 2, false}, // of all
		{"93.184.219.1", 1, true},
		{"93.184.220.1", 1, false},
	} {
		f, err := keeps(t, s, c.client, c.size)
		if (err == nil) != c.fits || err != nil && !errors.Is(err, ErrNoRoom) {
			t.Errorf("%d: %d bytes from %s come to %v", n, c.size, c.client, err)
		}
		files[c.client] = f
	}
	_ = files["93.184.215.1"].Close()
	if _, err := keeps(t, s, "93.184.220.1", 100); err != nil {
		t.Errorf("a text that was closed still takes its room: %v", err)
	}
	if _, err := keeps(t, s, "93.184.221.1", 1); !errors.Is(err, ErrNoRoom) {
		t.Errorf("there is more room than the closed one had: %v", err)
	}
}

// ALSO WHERE MANY COME AT ONCE: each has its room before it is written.
func TestManyAtOnceHaveNoMoreRoom(t *testing.T) {
	s := keeping(t)
	s.texts.most = 20
	var kept atomic.Int64
	var all sync.WaitGroup
	for n := range 60 {
		all.Go(func() {
			if _, err := keeps(t, s, fmt.Sprintf("93.184.%d.1", n), 1); err == nil {
				kept.Add(1)
			}
		})
	}
	if all.Wait(); kept.Load() != s.texts.most {
		t.Errorf("%d bytes are kept where there is room for %d", kept.Load(), s.texts.most)
	}
}

// Whoever sends slowly takes what he has sent, and not what he may send some day: a few such
// would else keep everybody's email out for half an hour.
func TestASlowTextTakesWhatHasCome(t *testing.T) {
	s := keeping(t)
	s.texts.each = 100
	from, into := io.Pipe()
	over := make(chan error, 1)
	go func() {
		f, err := s.Keep(t.Context(), netip.MustParseAddr("93.184.215.1"), from)
		if err == nil {
			err = f.Close()
		}
		over <- err
	}()
	for _, piece := range []string{"0123456789", "x"} { // the second is read once the first is written
		if _, err := io.WriteString(into, piece); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := keeps(t, s, "93.184.215.2", 95); !errors.Is(err, ErrNoRoom) {
		t.Errorf("what has come does not count: %v", err)
	}
	if _, err := keeps(t, s, "93.184.215.2", 80); err != nil {
		t.Errorf("beside a slow text of eleven bytes there is no room for eighty: %v", err)
	}
	_ = into.Close()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// A TEXT IS THERE WHOLE OR NOT AT ALL: half of one is no email, and might be read as one.
func TestATextIsWholeOrNotThere(t *testing.T) {
	s := keeping(t)
	at := netip.MustParseAddr(client)
	letter := strings.Repeat("0123456789", 20_000)
	for name, from := range map[string]io.Reader{
		"at once": strings.NewReader(letter), "in halves": iotest.HalfReader(strings.NewReader(letter)),
		"with its end": iotest.DataErrReader(strings.NewReader(letter)),
	} {
		f, err := s.Keep(t.Context(), at, from)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		size, _ := f.Seek(0, io.SeekEnd)
		got, err := io.ReadAll(io.NewSectionReader(f, 0, size+1))
		if _ = f.Close(); err != nil || string(got) != letter {
			t.Errorf("%s: %d bytes of %d come out, or others (%v)", name, len(got), len(letter), err)
		}
	}

	why := errors.New("it broke off")
	for _, no := range []error{why, fmt.Errorf("the talk: %w", io.EOF), io.ErrUnexpectedEOF} {
		f, err := s.Keep(t.Context(), at, io.MultiReader(strings.NewReader(letter), iotest.ErrReader(no)))
		if f != nil || !errors.Is(err, no) {
			t.Errorf("one that ends in %q is %v, %v", no, f, err)
		}
	}
	ctx, leave := context.WithCancelCause(t.Context())
	leave(why)
	if f, err := s.Keep(ctx, at, nothing{}); f != nil || !errors.Is(err, why) {
		t.Errorf("one whose sender has gone is %v, %v", f, err)
	}
	if s.texts.most = 1; s.texts.room(email.NetworkOf(at)) != nil {
		t.Error("one that did not come whole still takes its room")
	}
}

// NOBODY CAN FIND A TEXT BY A NAME, nor is there one to take away behind it: also on a disk
// that has no files without one from the start.
func TestATextHasNoName(t *testing.T) {
	for name, makes := range map[string]func(string) (*os.File, error){"as here": nameless, "as anywhere": unnamed} {
		folder := t.TempDir()
		f, err := makes(folder)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, err = f.WriteString("Hello")
		got, bad := io.ReadAll(io.NewSectionReader(f, 0, 10))
		if err = errors.Join(err, bad); err != nil || string(got) != "Hello" {
			t.Errorf("%s: it holds %q, %v", name, got, err)
		}
		if left, err := os.ReadDir(folder); err != nil || len(left) > 0 {
			t.Errorf("%s: the folder has %v, %v", name, left, err)
		}
		if err = f.Close(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// No email is longer, so whoever sends more has the last of it refused, and not for want of
// room.
func TestATextIsNoLongerThanAnEmail(t *testing.T) {
	s := keeping(t)
	if _, err := keeps(t, s, client, mailread.MaxMessage); err != nil {
		t.Errorf("the longest is %v", err)
	}
	if _, err := keeps(t, s, "93.184.216.1", mailread.MaxMessage+1); err == nil || errors.Is(err, ErrNoRoom) {
		t.Errorf("one byte more is %v", err)
	}
}

// Where there can be none it says so before it reads.
func TestWithoutADiskNoTextIsRead(t *testing.T) {
	full, none, gone, closed := keeping(t), opened(t, Options{}), opened(t, Options{Folder: "/there/is/none"}), keeping(t)
	full.texts.free = math.MaxInt64 / 2
	_ = closed.Close()
	for name, c := range map[string]struct {
		s    *Server
		want error
	}{"a full disk": {full, ErrNoRoom}, "no folder": {none, nil}, "one that is not there": {gone, os.ErrNotExist}, "a closed server": {closed, ErrClosed}} {
		letter := bytes.NewReader([]byte("Hello"))
		f, err := c.s.Keep(t.Context(), netip.MustParseAddr(client), letter)
		if f != nil || err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: it is %v, %v", name, f, err)
		}
		if letter.Len() != 5 {
			t.Errorf("%s: something of it was read", name)
		}
	}
}
