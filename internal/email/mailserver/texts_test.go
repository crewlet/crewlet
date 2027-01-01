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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/machine"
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

// pieces is one of which others come between each thousand bytes.
type pieces struct{ nothing }

func (p pieces) Read(b []byte) (int, error) { return p.nothing.Read(b[:min(len(b), 1000)]) }

// keeps has a server keep a text of size bytes from client.
func keeps(t testing.TB, s *Server, client string, size int64) (*os.File, error) {
	t.Helper()
	f, err := s.Keep(t.Context(), email.NetworkOf(netip.MustParseAddr(client)), io.LimitReader(nothing{}, size))
	if (f == nil) == (err == nil) {
		t.Errorf("there is the file %v beside the error %v", f, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, err
}

// STRANGERS CANNOT FILL THE DISK, on which the engine's own store is: what they take has an
// end for one address, for one network, however many addresses that has, for all that one hoster has of
// IPv6, and for all of them. It is free again once whoever has a text has closed it, and that is all that
// anybody has to do for it.
func TestStrangersCannotFillTheDisk(t *testing.T) {
	s := keeping(t)
	s.texts.most, s.texts.each = 600, 100
	var first *os.File
	for n, c := range []struct {
		client string
		size   int64
		fits   bool
	}{
		{"93.184.215.1", 50, true}, // half of what a network may
		{"93.184.215.1", 1, false},
		{"93.184.215.2", 50, true},
		{"93.184.215.3", 1, false}, // the same network
		{"93.184.216.1", 51, false},
		{"93.184.216.1", 30, true}, // what the one before had taken is free again
		{"93.184.216.1", 21, false},
		{"93.184.216.1", 20, true},
		{"93.184.216.2", 50, true},
		{"2606:4700:0:1::1", 50, true},
		{"2606:4700:0:1::2", 50, true},
		{"2606:4700:0:1::3", 1, false},
		{"2606:4700:0:2::1", 50, true},
		{"2606:4700:0:2::2", 50, true},
		{"2606:4700:0:3::1", 1, false}, // whoever has a /48 has it all, and it may take as much as two
		{"2606:4700:1:1::1", 50, true},
		{"2606:4700:1:1::2", 50, true},
		{"2606:4700:2:1::1", 1, false}, // and whoever has a /32 has those
		{"93.184.217.1", 50, true},
		{"93.184.218.1", 49, true},
		{"93.184.219.1", 2, false}, // of all
		{"93.184.219.1", 1, true},
		{"93.184.220.1", 1, false},
	} {
		f, err := keeps(t, s, c.client, c.size)
		if (err == nil) != c.fits || err != nil && !errors.Is(err, ErrNoRoom) {
			t.Errorf("%d: %d bytes from %s come to %v", n, c.size, c.client, err)
		}
		if first == nil {
			first = f
		}
	}
	_ = first.Close()
	if _, err := keeps(t, s, "93.184.220.1", 50); err != nil {
		t.Errorf("a text that was closed still takes its room: %v", err)
	}
	if _, err := keeps(t, s, "93.184.221.1", 1); !errors.Is(err, ErrNoRoom) {
		t.Errorf("there is more room than the closed one had: %v", err)
	}
}

// THE ERROR SAYS WHOSE BOUND IT IS AND HOW MUCH THAT IS, since the log has it: an address has one, one that is known
// has another, and so has each block around it.
//
// Mutation, red: say of each what holds for a network.
func TestTheErrorSaysWhoseRoomIsTaken(t *testing.T) {
	for want, is := range map[string]struct {
		texts int    // of the longest there are
		from  string // the number of the text goes in for the %
		known bool
	}{
		"one address may take 25 MiB": {1, "93.184.1.1", false},
		"one /24 may take 50 MiB":     {2, "93.184.1.%d", false},
		"one address may take 50 MiB": {2, "93.184.1.1", true},
		"one /64 may take 50 MiB":     {2, "2606:4700:0:1::%d", false},
		"one /48 may take 100 MiB":    {4, "2606:4700:0:%d::1", false},
		"one /32 may take 150 MiB":    {6, "2606:4700:%d::1", false},
	} {
		s := keeping(t)
		text := func(n int) *text {
			from := is.from
			if strings.Contains(from, "%") {
				from = fmt.Sprintf(from, n)
			}
			in := email.NetworkOf(netip.MustParseAddr(from))
			if is.known {
				in = in.Alone()
			}
			one, err := s.texts.begin(in)
			if err != nil {
				t.Fatalf("premise: text %d finds no room before %s: %v", n, want, err)
			}
			t.Cleanup(func() { _ = one.file.Close() })
			return one
		}
		last := text(is.texts + 1)
		for n := range is.texts {
			text(1 + n).size = mailread.MaxMessage
		}
		if err := s.texts.grow(last, 1); !errors.Is(err, ErrNoRoom) || !strings.HasSuffix(err.Error(), ": those from "+want+" of the disk") {
			t.Errorf("behind %d of the longest from %s one more comes to %v, want that those from %s", is.texts, is.from, err, want)
		}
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
		f, err := s.Keep(t.Context(), email.NetworkOf(netip.MustParseAddr("93.184.215.1")), from)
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
	if _, err := keeps(t, s, "93.184.215.1", 45); !errors.Is(err, ErrNoRoom) {
		t.Errorf("what has come does not count: %v", err)
	}
	if _, err := keeps(t, s, "93.184.215.1", 35); err != nil {
		t.Errorf("beside a slow text of eleven bytes there is no room for thirty-five: %v", err)
	}
	_ = into.Close()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// SLOW SENDERS KEEP NOBODY'S EMAIL OUT. A text that is not whole yet takes room, and has no place
// at the check, so nothing else would keep the owner of six networks from holding all there is.
func TestSlowSendersKeepNobodyOut(t *testing.T) {
	s := keeping(t)
	s.texts.most, s.texts.each = 600, 200
	type coming struct {
		into *io.PipeWriter
		over chan error
	}
	var slow []coming
	for n := range 6 {
		from, into := io.Pipe()
		one := coming{into, make(chan error, 1)}
		slow = append(slow, one)
		go func() {
			f, err := s.Keep(t.Context(), email.NetworkOf(netip.AddrFrom4([4]byte{93, 184, byte(n), 1})), from)
			_, _ = f.Close(), from.Close()
			one.over <- err
		}()
		for _, piece := range [][]byte{make([]byte, 100), nil} { // the second is read once the first is written
			if _, err := into.Write(piece); err != nil {
				t.Fatal(err)
			}
		}
	}
	s.texts.mu.Lock()
	first := s.texts.kept[0].file
	s.texts.mu.Unlock()
	if _, err := keeps(t, s, client, 100); !errors.Is(err, ErrNoRoom) {
		t.Errorf("whoever would take as much as each of them hears %v", err)
	}
	if _, err := first.Stat(); err != nil {
		t.Errorf("one gave way for nothing: %v", err)
	}
	if _, err := keeps(t, s, client, 99); err != nil {
		t.Errorf("whoever takes less hears %v", err)
	}
	if _, err := first.Stat(); !errors.Is(err, os.ErrClosed) { // though its sender says nothing more
		t.Errorf("the one that gave way still has its room: %v", err)
	}
	if _, err := keeps(t, s, "93.184.216.1", 1); err != nil { // the last byte that is free by now
		t.Errorf("whoever comes behind hears %v", err)
	}
	_, _ = slow[0].into.Write([]byte("more")) // for which nobody else gives way
	for n, one := range slow {
		_ = one.into.Close()
		if err := <-one.over; errors.Is(err, ErrNoRoom) != (n == 0) || n > 0 && err != nil {
			t.Errorf("%d comes to %v, and the first alone was to give way", n, err)
		}
	}
}

// WHOEVER TAKES THE MOST GIVES WAY TO WHO TAKES LESS, and nobody for nothing: an address by what it takes, and
// a network by half of what all in it do. One that is known counts as a network of its own, so it gives way
// later. Here there are 100 bytes for all, and 120 for each network, so that nobody has had too much.
func TestWhoGivesWay(t *testing.T) {
	const a, b, c, wide, wider = "93.184.1.1", "93.184.2.1", "93.184.3.1", "2606:4700:0:1::1", "2606:4700:0:2::1"
	type one struct {
		client string
		size   int64
	}
	for name, is := range map[string]struct {
		texts      []one
		whole      []int // of them
		from       string
		more, disk int64
		give       []int // nil and no for where there is no room
		no         bool
	}{
		"there is room":                   {texts: []one{{a, 50}, {b, 40}}, from: c, more: 10, disk: 10},
		"the network that takes the most": {texts: []one{{a, 30}, {b, 40}, {c, 30}}, from: client, more: 1, disk: 99, give: []int{1}},
		"its oldest text":                 {texts: []one{{b, 45}, {a, 20}, {a, 35}}, from: c, more: 10, disk: 99, give: []int{1}},
		"as many as it takes":             {texts: []one{{b, 40}, {a, 10}, {a, 50}}, from: c, more: 15, disk: 99, give: []int{1, 2}},
		"one after the other":             {texts: []one{{a, 30}, {b, 40}, {c, 30}}, from: client, more: 15, disk: -20, give: []int{1}},
		"the next one too":                {texts: []one{{a, 30}, {b, 40}, {c, 30}}, from: client, more: 15, disk: -40, give: []int{1, 0}},
		"none for as much":                {texts: []one{{a, 50}, {b, 50}}, from: c, more: 50, disk: 99, no: true},
		"none for one of its own":         {texts: []one{{a, 55}, {b, 45}}, from: a, more: 5, disk: 99, no: true},
		"none that is whole":              {texts: []one{{a, 50}, {b, 50}}, whole: []int{0}, from: c, more: 1, disk: 99, give: []int{1}},
		"nor where all are":               {texts: []one{{a, 50}, {b, 50}}, whole: []int{0, 1}, from: c, more: 1, disk: 99, no: true},
		"none of which nothing has come":  {texts: []one{{a, 0}, {a, 60}, {b, 40}}, from: c, more: 1, disk: 99, give: []int{1}},
		"a wide network may have twice":   {texts: []one{{wide, 30}, {wider, 30}, {a, 40}}, from: c, more: 1, disk: 99, give: []int{2}},
		"as it is one, whatever is in it": {texts: []one{{a, 19}, {wide, 16}, {wider, 16}, {"2606:4700:0:3::1", 16}, {"2606:4700:0:4::1", 16},
			{"2606:4700:0:5::1", 16}}, from: c, more: 5, disk: 99, give: []int{1}},
		"and so is a near one":              {texts: []one{{b, 20}, {a, 14}, {"93.184.1.2", 14}, {"93.184.1.3", 14}}, from: c, more: 5, disk: 0, give: []int{1}},
		"a known one later":                 {texts: []one{{"known " + a, 40}, {b, 30}}, from: c, more: 5, disk: 0, give: []int{1}},
		"on a disk that is full before":     {texts: []one{{a, 20}, {b, 10}}, from: c, more: 5, disk: 0, give: []int{0}},
		"on one where it would not be much": {texts: []one{{a, 20}, {b, 10}}, from: c, more: 5, disk: -26, no: true},
	} {
		all := &texts{folder: t.TempDir(), volume: machine.StatVolume, most: 100, each: 120}
		for n, one := range is.texts {
			address, known := strings.CutPrefix(one.client, "known ")
			from := email.NetworkOf(netip.MustParseAddr(address))
			if known {
				from = from.Alone()
			}
			text, err := all.begin(from)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = text.file.Close() }()
			text.size, text.done = one.size, slices.Contains(is.whole, n)
		}
		kept := slices.Clone(all.kept)
		give, err := all.fits(&text{from: email.NetworkOf(netip.MustParseAddr(is.from))}, is.more, is.disk)
		var which []int
		for _, one := range give {
			which = append(which, slices.Index(kept, one))
		}
		if !slices.Equal(which, is.give) || errors.Is(err, ErrNoRoom) != is.no || !is.no && err != nil {
			t.Errorf("%s: %v give way (%v), want %v", name, which, err, is.give)
		}
	}
}

// ALSO WHERE MANY COME AT ONCE a text is there whole, or whoever sent it hears that there was no
// room: never half of one, because somebody else had the rest.
func TestManyAtOnceAreWholeOrNotThere(t *testing.T) {
	s := keeping(t)
	s.texts.most = 100_000
	var whole atomic.Int64
	var all sync.WaitGroup
	for n := range 60 {
		all.Go(func() {
			size := int64(1000 * (n + 1))
			f, err := s.Keep(t.Context(), email.NetworkOf(netip.AddrFrom4([4]byte{93, 184, byte(n), 1})), io.LimitReader(pieces{}, size))
			if err != nil {
				if !errors.Is(err, ErrNoRoom) {
					t.Errorf("%d comes to %v", n, err)
				}
				return
			}
			if is, err := f.Stat(); err != nil || is.Size() != size {
				t.Errorf("%d is %v, %v", n, is, err)
			}
			_ = f.Close()
			whole.Add(1)
		})
	}
	if all.Wait(); whole.Load() == 0 {
		t.Error("nobody has any room")
	}
	if s.texts.most = 1; s.texts.room(email.NetworkOf(netip.MustParseAddr(client))) != nil {
		t.Error("they are over, and still take some")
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
		f, err := s.Keep(t.Context(), email.NetworkOf(at), from)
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
		f, err := s.Keep(t.Context(), email.NetworkOf(at), io.MultiReader(strings.NewReader(letter), iotest.ErrReader(no)))
		if f != nil || !errors.Is(err, no) {
			t.Errorf("one that ends in %q is %v, %v", no, f, err)
		}
	}
	ctx, leave := context.WithCancelCause(t.Context())
	leave(why)
	if f, err := s.Keep(ctx, email.NetworkOf(at), nothing{}); f != nil || !errors.Is(err, why) {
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
		f, err := c.s.Keep(t.Context(), email.NetworkOf(netip.MustParseAddr(client)), letter)
		if f != nil || err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: it is %v, %v", name, f, err)
		}
		if letter.Len() != 5 {
			t.Errorf("%s: something of it was read", name)
		}
	}
}

// A FULL DISK SHOWS WITHOUT AN EMAIL, so that whoever runs the machine hears of it before the first
// one is put off: one that has a byte less than the longest email beside what has to stay free. What
// emails on their way in take says nothing: it comes back by itself.
//
// Mutations, each red: ask for the room of the texts; leave out what has to stay free; ask for any
// room at all, or for more than an email's.
func TestAFullDiskShowsWithoutAnEmail(t *testing.T) {
	none, busy := opened(t, Options{}), keeping(t)
	for left, want := range map[int64]error{staysFree + mailread.MaxMessage - 1: ErrNoRoom, staysFree + mailread.MaxMessage: nil} {
		disk := opened(t, Options{Folder: t.TempDir()})
		disk.texts.volume = func(string) (machine.VolumeStat, error) { return machine.VolumeStat{Available: left}, nil }
		if err := disk.Room(); !errors.Is(err, want) {
			t.Errorf("a disk with %d bytes left is %v, want %v", left, err, want)
		}
	}
	busy.texts.most = 0
	if err := none.Room(); err == nil || errors.Is(err, ErrNoRoom) {
		t.Errorf("no folder is %v", err)
	}
	if err := busy.Room(); err != nil {
		t.Errorf("a disk with room, whose texts have none, is %v", err)
	}
}
