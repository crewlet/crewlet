package walled

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"
)

// facing is one side of a channel, and the bare socket of the other.
func facing(t testing.TB) (*Channel, *os.File) {
	t.Helper()
	mine, its, err := pair()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = mine.Close(), its.Close() })
	return newChannel(mine).ahead(), its
}

// between is both sides of one.
func between(t testing.TB) (*Channel, *Channel) {
	t.Helper()
	mine, its := facing(t)
	return mine, newChannel(its).ahead()
}

// raw is a frame that announces size bytes and holds body.
func raw(what kind, size int, body string) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{byte(what)}, uint32(size)), body...)
}

// framed is one as it is to be.
func framed(what kind, body string) []byte { return raw(what, len(body), body) }

type note struct {
	Said  string `json:"said"`
	Count int    `json:"count"`
	In    []note `json:"in"`
}

// NOTHING IS TAKEN FROM A CHANNEL BUT WHAT IT MAY CARRY, and an error names the rule, never
// what came: that can be out of somebody's email.
func TestAChannelTakesNothingElse(t *testing.T) {
	const theirs = "a-stranger-wrote-this"
	message := func(ch *Channel) error { return ch.Receive(t.Context(), &note{}) }
	stream := func(ch *Channel) error {
		_, err := ch.ReceiveStream(t.Context(), io.Discard, 10)
		return err
	}
	sum := func(ch *Channel) error { return ch.Receive(t.Context(), &struct{ Sum [2]any }{}) }
	for name, c := range map[string]struct {
		says []byte
		to   func(*Channel) error
	}{
		"a kind there is not":        {framed(kindEnd+1, theirs), message},
		"no kind":                    {framed(0, theirs), message},
		"a message of nothing":       {framed(kindMessage, ""), message},
		"a message too long":         {raw(kindMessage, MaxMessage+1, theirs), message},
		"the longest length":         {raw(kindMessage, 1<<32-1, theirs), message},
		"a stream for a message":     {framed(kindPiece, theirs), message},
		"an end for a message":       {framed(kindWhole, ""), message},
		"a break for a message":      {framed(kindBroken, ""), message},
		"no JSON":                    {framed(kindMessage, theirs), message},
		"a name there is not":        {framed(kindMessage, `{"`+theirs+`":1}`), message},
		"one further in":             {framed(kindMessage, `{"in":[{"in":[{"`+theirs+`":1}]}]}`), message},
		"a name in capitals":         {framed(kindMessage, `{"SAID":"`+theirs+`"}`), message},
		"a name twice":               {framed(kindMessage, `{"said":"x","said":"`+theirs+`"}`), message},
		"a word for a number":        {framed(kindMessage, `{"count":"`+theirs+`"}`), message},
		"more than an array has":     {framed(kindMessage, `{"Sum":[1,2,"`+theirs+`"]}`), sum},
		"less than an array has":     {framed(kindMessage, `{"Sum":["`+theirs+`"]}`), sum},
		"a second value":             {framed(kindMessage, `{"said":"x"}{"said":"`+theirs+`"}`), message},
		"what is no text":            {framed(kindMessage, "{\"said\":\""+theirs+"\xff\"}"), message},
		"a message for a stream":     {framed(kindMessage, `{"said":"`+theirs+`"}`), stream},
		"a piece of nothing":         {framed(kindPiece, ""), stream},
		"a piece too long":           {raw(kindPiece, maxPiece+1, theirs), stream},
		"an end that holds some":     {framed(kindWhole, theirs), stream},
		"a break that holds some":    {framed(kindBroken, theirs), stream},
		"a last word that says more": {framed(kindEnd, theirs), message},
		"a stream too long at once":  {framed(kindPiece, "eleven char"), stream},
		"one too long by degrees": {append(framed(kindPiece, "ten chars."), framed(kindPiece, "x")...),
			stream},
		"a last word in a stream": {append(framed(kindPiece, "some"), framed(kindEnd, "")...), stream},
	} {
		t.Run(name, func(t *testing.T) {
			ch, other := facing(t)
			if _, err := other.Write(c.says); err != nil {
				t.Fatal(err)
			}
			err := c.to(ch)
			var rule unruly
			if !errors.As(err, &rule) {
				t.Fatalf("it came to %v, want it refused", err)
			}
			if strings.Contains(err.Error(), theirs) {
				t.Errorf("the error quotes what came: %v", err)
			}
			if again := message(ch); !errors.Is(again, err) {
				t.Errorf("what comes after it came to %v, want nothing taken from there any more", again)
			}
		})
	}
}

// WHAT IS CUT IS NEVER READ AS WHOLE: a side that goes away says no last word, wherever it
// was in what it said.
func TestAChannelThatClosesWithoutAWord(t *testing.T) {
	whole := framed(kindMessage, `{"said":"all of it"}`)
	for cut := range len(whole) {
		ch, other := facing(t)
		if _, err := other.Write(whole[:cut]); err != nil {
			t.Fatal(err)
		}
		_ = other.Close()
		if err := ch.Receive(t.Context(), &note{}); !errors.Is(err, errSilent) {
			t.Errorf("a message cut after %d bytes of %d came to %v, want %v", cut, len(whole), err, errSilent)
		}
	}
	stream := append(framed(kindPiece, "all"), framed(kindWhole, "")...)
	for cut := range len(stream) {
		ch, other := facing(t)
		if _, err := other.Write(stream[:cut]); err != nil {
			t.Fatal(err)
		}
		_ = other.Close()
		if _, err := ch.ReceiveStream(t.Context(), io.Discard, 10); !errors.Is(err, errSilent) {
			t.Errorf("a stream cut after %d bytes of %d came to %v, want %v", cut, len(stream), err, errSilent)
		}
	}
	// One that says its last word has ended as it was to.
	ch, other := facing(t)
	if _, err := other.Write(append(whole, framed(kindEnd, "")...)); err != nil {
		t.Fatal(err)
	}
	_ = other.Close()
	var n note
	if err := ch.Receive(t.Context(), &n); err != nil || n.Said != "all of it" {
		t.Errorf("the message before the end came to %+v (%v)", n, err)
	}
	for range 2 {
		if err := ch.Receive(t.Context(), &n); !errors.Is(err, io.EOF) {
			t.Errorf("the end came to %v, want %v", err, io.EOF)
		}
	}
	// But no stream has: whoever reads on would take io.EOF for the end of one.
	if n, err := ch.ReceiveStream(t.Context(), io.Discard, 10); n != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a stream after the last word came to %d bytes and %v, want %v", n, err, io.ErrUnexpectedEOF)
	}
}

// AN ENGINE THAT CLOSES A CHANNEL, OR DIES, SAYS NO WORD OF IT, and its job hears that apart: a
// wait for a message has come to the end of the channel, and a stream was cut, wherever it was.
func TestWhatAJobHearsOfAnEngineThatIsDone(t *testing.T) {
	hears := func(said []byte, waits func(context.Context, *Channel) error) error {
		mine, its, err := pair()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mine.Write(said); err != nil {
			t.Fatal(err)
		}
		_ = mine.Close()
		var heard error
		do(t.Context(), func(ctx context.Context, ch *Channel, _ *net.TCPConn) { heard = waits(ctx, ch) }, []*os.File{its})
		return heard
	}
	message := func(ctx context.Context, ch *Channel) error { return ch.Receive(ctx, &note{}) }
	if err := hears(nil, message); !errors.Is(err, io.EOF) {
		t.Errorf("a wait for a message came to %v, want %v", err, io.EOF)
	}
	stream := append(framed(kindPiece, "all"), framed(kindWhole, "")...)
	for cut := range len(stream) {
		var came bytes.Buffer
		err := hears(stream[:cut], func(ctx context.Context, ch *Channel) error {
			_, err := ch.ReceiveStream(ctx, &came, 10)
			return err
		})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a stream cut after %d bytes of %d came to %q and %v, want %v", cut, len(stream), &came, err, io.ErrUnexpectedEOF)
		}
	}
}

// torn is a reader that fails after what it has.
type torn struct {
	has io.Reader
	err error
}

func (r *torn) Read(p []byte) (int, error) {
	n, err := r.has.Read(p)
	if errors.Is(err, io.EOF) {
		err = r.err
	}
	return n, err
}

// A STREAM THAT ITS SENDER CANNOT READ TO ITS END is told as that, and the two talk on. An error
// that has an io.EOF inside is one: something ended there, and not the stream.
func TestAStreamThatBreaksOff(t *testing.T) {
	here, there := between(t)
	gone := fmt.Errorf("asking whether it may go: %w", io.EOF)
	var both errgroup.Group
	both.Go(func() error {
		n, err := there.SendStream(t.Context(), &torn{strings.NewReader("half of it"), gone})
		if n != 10 || !errors.Is(err, gone) {
			t.Errorf("sending it came to %d bytes and %v, want 10 and %v", n, err, gone)
		}
		return there.Send(t.Context(), note{Said: "it broke"})
	})
	var came bytes.Buffer
	if n, err := here.ReceiveStream(t.Context(), &came, 100); n != 10 || came.String() != "half of it" || !errors.Is(err, ErrBrokenOff) {
		t.Errorf("it came to %d bytes, %q and %v, want 10 and %v", n, &came, err, ErrBrokenOff)
	}
	var n note
	if err := here.Receive(t.Context(), &n); err != nil || n.Said != "it broke" {
		t.Errorf("the message after it came to %+v (%v)", n, err)
	}
	if err := both.Wait(); err != nil {
		t.Error(err)
	}
}

// Streams of any length arrive as they were, one after another and beside messages, and one
// of nothing too.
func TestStreamsArriveWhole(t *testing.T) {
	here, there := between(t)
	var both errgroup.Group
	lengths := []int{0, 1, maxPiece - 1, maxPiece, maxPiece + 1, 3*maxPiece + 7}
	one := func(n int) []byte { return bytes.Repeat([]byte{byte(n), 'x'}, n/2+1)[:n] }
	both.Go(func() error {
		for _, n := range lengths {
			if err := there.Send(t.Context(), note{Count: n}); err != nil {
				return err
			}
			if sent, err := there.SendStream(t.Context(), bytes.NewReader(one(n))); err != nil || sent != int64(n) {
				t.Errorf("sending %d bytes came to %d and %v", n, sent, err)
			}
		}
		return nil
	})
	for _, n := range lengths {
		var next note
		if err := here.Receive(t.Context(), &next); err != nil || next.Count != n {
			t.Fatalf("the message came to %+v (%v), want %d", next, err, n)
		}
		var came bytes.Buffer
		// Exactly as much as it may be.
		if got, err := here.ReceiveStream(t.Context(), &came, int64(n)); err != nil || got != int64(n) || !bytes.Equal(came.Bytes(), one(n)) {
			t.Fatalf("%d bytes came to %d and %v", n, got, err)
		}
	}
	if err := both.Wait(); err != nil {
		t.Error(err)
	}
}

// HOW A STREAM IS CUT INTO PIECES IS ITS SENDER'S TO CHOOSE, who can be somebody that took the
// process over: a piece for each byte costs its receiver no write for each.
func TestAStreamInSmallPieces(t *testing.T) {
	here, other := facing(t)
	const pieces = 10_000
	var sends errgroup.Group
	sends.Go(func() error {
		var all []byte
		for said := (&counting{}); said.at < pieces; {
			all = append(all, framed(kindPiece, "?")...)
			_, _ = said.Read(all[len(all)-1:])
		}
		_, err := other.Write(append(all, framed(kindWhole, "")...))
		return err
	})
	came := &counted{}
	if n, err := here.ReceiveStream(t.Context(), came, pieces); n != pieces || err != nil || came.wrong {
		t.Errorf("it came as %d bytes (%v), as they were: %t", n, err, !came.wrong)
	}
	if err := sends.Wait(); err != nil {
		t.Error(err)
	}
	if most := pieces / 100; came.writes > most {
		t.Errorf("%d pieces took %d writes, want %d at most", pieces, came.writes, most)
	}
}

// steps is a reader that gives no more than so much at a time.
type steps struct {
	has []byte
	at  int
}

func (r *steps) Read(p []byte) (int, error) {
	if len(r.has) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), r.at)], r.has)
	r.has = r.has[n:]
	return n, nil
}

// SHORT PIECES BESIDE LONG ONES ARRIVE AS THEY WERE, wherever what comes at once ends.
func TestAStreamOfPiecesOfAnyLength(t *testing.T) {
	var stream, whole []byte
	for i, n := range []int{1, maxPiece, 1, 2, 4096, maxPiece - 1, 1, 300, maxPiece} {
		piece := strings.Repeat(string(rune('a'+i)), n)
		stream, whole = append(stream, framed(kindPiece, piece)...), append(whole, piece...)
	}
	stream = append(stream, framed(kindWhole, "")...)
	here, _ := facing(t)
	for at := 1; at < len(stream); at += 997 { // a prime, to end at each place of a frame
		here.from = bufio.NewReader(&steps{stream, at})
		var came bytes.Buffer
		if n, err := here.ReceiveStream(t.Context(), &came, int64(len(whole))); err != nil || int(n) != len(whole) || !bytes.Equal(came.Bytes(), whole) {
			t.Fatalf("by %d bytes at a time %d of %d came (%v), as they were: %t", at, n, len(whole), err, bytes.Equal(came.Bytes(), whole))
		}
	}
}

// NOTHING IS HELD BACK of a stream that comes slowly: before its receiver waits for more, all the
// pieces that came whole have been handed on.
func TestAStreamIsHandedOnAsItComes(t *testing.T) {
	pieces := []string{"one", "and two", "x"}
	var stream []byte
	whole := map[int]string{} // what is to be had after so many bytes
	for _, piece := range pieces {
		stream = append(stream, framed(kindPiece, piece)...)
		whole[len(stream)] = piece
	}
	want := ""
	for cut := range len(stream) + 1 {
		want += whole[cut]
		here, other := facing(t)
		if _, err := other.Write(stream[:cut]); err != nil {
			t.Fatal(err)
		}
		_ = other.Close()
		var came strings.Builder
		if n, err := here.ReceiveStream(t.Context(), &came, 100); int(n) != len(want) || came.String() != want || !errors.Is(err, errSilent) {
			t.Errorf("after %d bytes %q was handed on, and %d is said to be (%v), want %q", cut, &came, n, err, want)
		}
	}
}

// A CONTEXT ENDS A WAIT, and with it the direction it was in: what comes later could be the
// rest of what was cut. The other goes on.
func TestAContextEndsAWait(t *testing.T) {
	here, there := between(t)
	late, cancel := context.WithCancel(t.Context())
	waits := make(chan error)
	go func() { waits <- here.Receive(late, &note{}) }()
	// It has begun once nobody else has the turn.
	turnTaken(t, here.in.turn)
	second, cancelSecond := context.WithCancel(t.Context())
	go func() { waits <- here.Receive(second, &note{}) }()
	cancelSecond()
	if err := <-waits; !errors.Is(err, context.Canceled) {
		t.Errorf("a wait for the turn came to %v, want %v", err, context.Canceled)
	}
	cancel()
	if err := <-waits; !errors.Is(err, context.Canceled) {
		t.Errorf("a wait for a message came to %v, want %v", err, context.Canceled)
	}
	if err := there.Send(t.Context(), note{Said: "too late"}); err != nil {
		t.Fatal(err)
	}
	if err := here.Receive(t.Context(), &note{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a wait after one that was cut came to %v, want %v", err, context.Canceled)
	}

	if err := here.Send(late, note{}); !errors.Is(err, context.Canceled) {
		t.Errorf("sending with a context that is over came to %v, want %v", err, context.Canceled)
	}
	// Which has sent nothing, and so has ended nothing.
	if err := here.Send(t.Context(), note{Said: "still here"}); err != nil {
		t.Errorf("sending after that came to %v", err)
	}
	var n note
	if err := there.Receive(t.Context(), &n); err != nil || n.Said != "still here" {
		t.Errorf("it came to %+v (%v)", n, err)
	}
}

// turnTaken waits until somebody has the turn.
func turnTaken(t *testing.T, of turn) {
	t.Helper()
	for len(of) == 0 {
		if t.Context().Err() != nil {
			t.Fatal("nobody took the turn")
		}
		runtime.Gosched()
	}
}

// endless is a reader without an end, which tells when it is first read.
type endless struct{ read chan<- struct{} }

func (r *endless) Read(p []byte) (int, error) {
	if r.read != nil {
		close(r.read)
		r.read = nil
	}
	return len(p), nil
}

// A WRITE IS CUT OFF AS A READ IS, where the other side takes nothing in.
func TestAContextEndsAWrite(t *testing.T) {
	here, _ := facing(t)
	ctx, cancel := context.WithCancel(t.Context())
	begun, sent := make(chan struct{}), make(chan error)
	go func() {
		_, err := here.SendStream(ctx, &endless{begun})
		sent <- err
	}()
	<-begun
	cancel() // which alone can end it
	if err := <-sent; !errors.Is(err, context.Canceled) {
		t.Errorf("it came to %v, want %v", err, context.Canceled)
	}
}

// CLOSING A CHANNEL ENDS WHAT GOES ON IN IT.
func TestAChannelClosedWhileItIsUsed(t *testing.T) {
	here, _ := facing(t)
	ended := make(chan error)
	go func() { ended <- here.Receive(t.Context(), &note{}) }()
	go func() { _, err := here.SendStream(t.Context(), &endless{}); ended <- err }()
	turnTaken(t, here.in.turn)
	turnTaken(t, here.out.turn)
	if err := here.Close(); err != nil {
		t.Error(err)
	}
	for range 2 {
		if err := <-ended; !errors.Is(err, os.ErrClosed) {
			t.Errorf("it came to %v, want %v", err, os.ErrClosed)
		}
	}
	if err := here.Close(); err != nil {
		t.Errorf("closing it twice came to %v", err)
	}
}

// What cannot be sent is not begun, and the channel is as it was.
func TestAMessageThatCannotBeSent(t *testing.T) {
	here, there := between(t)
	if err := here.Send(t.Context(), note{Said: strings.Repeat("x", MaxMessage)}); err == nil || !strings.Contains(err.Error(), "1048576 is the most") {
		t.Errorf("a message that is too long came to %v", err)
	}
	if err := here.Send(t.Context(), func() {}); err == nil {
		t.Error("a function was sent")
	}
	if err := here.Send(t.Context(), note{Said: "fits"}); err != nil {
		t.Fatal(err)
	}
	var n note
	if err := there.Receive(t.Context(), &n); err != nil || n.Said != "fits" {
		t.Errorf("the message after them came to %+v (%v)", n, err)
	}
	// The longest there is, of what a browser would have to be sent in another spelling.
	most := note{Said: strings.Repeat("<", MaxMessage-len(`{"said":"","count":0,"in":null}`))}
	var both errgroup.Group
	both.Go(func() error { return here.Send(t.Context(), most) })
	if err := there.Receive(t.Context(), &n); err != nil || n.Said != most.Said {
		t.Errorf("a message as long as one may be came to %d bytes (%v)", len(n.Said), err)
	}
	if err := both.Wait(); err != nil {
		t.Error(err)
	}
}

// A MESSAGE IS ALL THERE IS IN WHAT IT CAME TO: nothing of the one before it stays, and
// what is no text, as an email can hold, is replaced before it goes.
func TestAMessageLeavesNothingOfTheLast(t *testing.T) {
	here, there := between(t)
	n := note{Said: "of the last", Count: 7, In: []note{{Said: "too"}}}
	for _, c := range []struct {
		sent any
		want string
	}{
		{map[string]int{"count": 1}, `{"said":"","count":1,"in":null}`},
		{nil, `{"said":"","count":0,"in":null}`},
		{note{Said: "a\xffb"}, "{\"said\":\"a\ufffdb\",\"count\":0,\"in\":null}"},
	} {
		if err := there.Send(t.Context(), c.sent); err != nil {
			t.Fatal(err)
		}
		if err := here.Receive(t.Context(), &n); err != nil {
			t.Fatal(err)
		}
		if is, err := json.Marshal(n); err != nil || string(is) != c.want {
			t.Errorf("%#v came as %s (%v), want %s", c.sent, is, err, c.want)
		}
		n = note{Said: "of the last", Count: 7, In: []note{{Said: "too"}}}
	}
}

// A SIDE THAT ENDS EARLY IS HEARD: what it said before is there after a write to it failed.
func TestAWriteToASideThatHasEnded(t *testing.T) {
	here, other := facing(t)
	if _, err := other.Write(framed(kindMessage, `{"said":"no more, please"}`)); err != nil {
		t.Fatal(err)
	}
	_ = other.Close()
	if _, err := here.SendStream(t.Context(), &endless{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("a stream to it came to %v, want %v", err, io.ErrClosedPipe)
	}
	var n note
	if err := here.Receive(t.Context(), &n); err != nil || n.Said != "no more, please" {
		t.Errorf("what it said came to %+v (%v)", n, err)
	}
}

// A writer that cannot keep what comes ends what comes.
func TestAStreamThatCannotBeKept(t *testing.T) {
	here, other := facing(t)
	if _, err := other.Write(append(framed(kindPiece, "some"), framed(kindWhole, "")...)); err != nil {
		t.Fatal(err)
	}
	full := errors.New("the disk is full")
	if n, err := here.ReceiveStream(t.Context(), refusing{full}, 100); n != 0 || !errors.Is(err, full) {
		t.Errorf("it came to %d bytes and %v, want none and %v", n, err, full)
	}
	if err := here.Receive(t.Context(), &note{}); !errors.Is(err, full) {
		t.Errorf("what comes after it came to %v, want %v", err, full)
	}
}

type refusing struct{ err error }

func (w refusing) Write([]byte) (int, error) { return 0, w.err }

// WHATEVER A SIDE SAYS, the other takes a message that is one, a stream no longer than it
// may be, or an error that says which rule it was.
func FuzzAChannel(f *testing.F) {
	f.Add([]byte{0}, framed(kindMessage, `{"said":"x","count":1,"in":[{"said":"y","count":0,"in":null}]}`))
	f.Add([]byte{1}, append(framed(kindPiece, "some"), framed(kindWhole, "")...))
	f.Add([]byte{1, 0}, append(append(framed(kindPiece, "some"), framed(kindBroken, "")...), framed(kindMessage, `{}`)...))
	f.Add([]byte{0, 0}, append(framed(kindMessage, `null`), framed(kindEnd, "")...))
	f.Add([]byte{0}, raw(kindMessage, MaxMessage+1, ""))
	f.Fuzz(func(t *testing.T, asks, says []byte) {
		if len(says) > 32<<10 {
			return // more than a socket takes at once
		}
		ch, other := facing(t)
		if _, err := other.Write(says); err != nil {
			t.Fatal(err)
		}
		_ = other.Close()
		const most = 64
		taken := 0
		for _, ask := range asks {
			var err error
			if ask%2 == 0 {
				var n note
				if err = ch.Receive(t.Context(), &n); err == nil {
					taken += headBytes + 2
				}
			} else {
				var came bytes.Buffer
				n, failed := ch.ReceiveStream(t.Context(), &came, most)
				switch err = failed; {
				case errors.Is(err, io.EOF):
					t.Fatalf("a stream that did not end came to %v", err)
				case errors.Is(err, ErrBrokenOff):
					err = nil
				}
				if int64(came.Len()) > most || n != int64(came.Len()) {
					t.Fatalf("it took a stream of %d bytes and says it was %d", came.Len(), n)
				}
				if err == nil {
					taken += headBytes + came.Len()
				}
			}
			var rule unruly
			if err != nil && !errors.As(err, &rule) && !errors.Is(err, errSilent) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("it came to %v", err)
			}
		}
		if taken > len(says) {
			t.Fatalf("it took %d bytes of %d", taken, len(says))
		}
	})
}
