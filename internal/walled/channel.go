package walled

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sync"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/jsonwhole"
)

// A Channel is one talk between the engine and a job behind the walls. Each side sends
// and receives in the order the two agreed on: messages, and streams of bytes for what is
// longer than a message. One goroutine may send while another receives, and has to where
// the other side sends as well: two that both send and neither receive wait for each other.
//
// A call that fails ends its direction of the channel for good, also where its context ended
// in the middle of it, since nobody could tell what comes after apart. Only what says so
// below leaves the channel as it was.
//
// In the engine, receiving from a process that is gone says how it ended ([EndError]), from
// a job that went without a word it is [io.ErrUnexpectedEOF], and what a job could not have
// said ends the process.
type Channel struct {
	sock    *os.File
	from    io.Reader // reads sock, or what was read ahead of it
	in, out direction
	head    [headBytes]byte // of the frame that [Channel.next] reads

	// told is what a failure is to the side that has it.
	told func(context.Context, error) error
	// last is what this side does before its end closes.
	last func()
	shut sync.Once
}

// MaxMessage is the longest message, as JSON. What is longer goes as a stream: the engine
// holds a message whole before it knows what it says, for as many channels as there are.
const MaxMessage = 1 << 20

// maxPiece is the most of a stream that goes at once. Longer ones make none faster: 25 MB
// took some 28 ms by 4 KiB, and 11 by any length from 16 KiB to a mebibyte.
const maxPiece = 64 << 10

// A channel carries frames: a byte that says what it is, four for the length, big endian,
// and as many bytes as that says.
const headBytes = 1 + 4

type kind byte

const (
	// kindMessage holds a message, as JSON.
	kindMessage kind = iota + 1
	// kindPiece holds a piece of a stream, kindWhole ends one that is complete, and
	// kindBroken one whose sender could not read it to its end.
	kindPiece
	kindWhole
	kindBroken
	// kindEnd is a job's last word: a process that died says none.
	kindEnd
)

// ErrBrokenOff is a stream whose sender could not read it to its end. The channel is as it
// was, but what came of the stream is not the whole.
var ErrBrokenOff = errors.New("the stream broke off before its end")

var (
	// errSilent is an end that closed without a word.
	errSilent = errors.New("the other side closed the channel without a word")
	// errGone is a write to a side that reads no more.
	errGone = fmt.Errorf("the other side has ended: %w", io.ErrClosedPipe)
)

// unruly is what no side of a channel says, by the rule it breaks. It never holds what
// came: that can be a stranger's.
type unruly string

func (u unruly) Error() string { return string(u) }

// newChannel is a channel over a non-blocking socket, which reads no byte past a frame.
func newChannel(sock *os.File) *Channel {
	return &Channel{sock: sock, from: sock,
		in:   direction{turn: make(turn, 1), deadline: sock.SetReadDeadline},
		out:  direction{turn: make(turn, 1), deadline: sock.SetWriteDeadline},
		told: func(_ context.Context, err error) error { return err },
		last: func() {}}
}

// ahead has the channel read what has come of the next frames too. A side that sends a
// stream a byte at a time then costs the other no call to the kernel for each, neither to
// read it nor to keep it ([Channel.ReceiveStream]).
func (c *Channel) ahead() *Channel {
	c.from = bufio.NewReader(c.sock)
	return c
}

// ready is how many bytes of what comes next can be read without a wait.
func (c *Channel) ready() int {
	if has, reads := c.from.(*bufio.Reader); reads {
		return has.Buffered()
	}
	return 0
}

// Send sends v as a message. One that is no JSON or longer than [MaxMessage] is not sent,
// and leaves the channel as it was. Where the other side has ended the error is
// [io.ErrClosedPipe], and what that said before is there for [Channel.Receive].
func (c *Channel) Send(ctx context.Context, v any) error {
	body, err := jsonv2.Marshal(v, spelled)
	if err != nil {
		return fmt.Errorf("a message that cannot be sent: %w", err)
	}
	if len(body) > MaxMessage {
		return fmt.Errorf("a message of %d bytes cannot be sent: %d is the most", len(body), MaxMessage)
	}
	return c.tell(ctx, c.out.use(ctx, func() error { return c.write(kindMessage, frameOf(body)) }))
}

// Receive receives the next message into v, a pointer. The message has to hold nothing that
// the type of v does not declare, and what v held before is gone. That type also decides
// how much memory a message of [MaxMessage] can take. The error is [io.EOF] where the
// other side is done with the channel: a job has returned, or an engine has closed it or is
// gone.
func (c *Channel) Receive(ctx context.Context, v any) error {
	return c.tell(ctx, c.in.use(ctx, func() error {
		what, size, err := c.next()
		switch {
		case err != nil:
			return err
		case what != kindMessage:
			return unruly("it sent a piece of a stream where a message was to come")
		}
		// Memory grows with what comes, and not with what was announced.
		var body bytes.Buffer
		if _, err := io.CopyN(&body, c.from, int64(size)); err != nil {
			return readFailed(err)
		}
		reflect.ValueOf(v).Elem().SetZero()
		if err := jsonv2.Unmarshal(body.Bytes(), v, strict); err != nil {
			// Its own words could quote the message.
			return unruly(fmt.Sprintf("it sent a message that is no %T", v))
		}
		return nil
	}))
}

// spelled writes a message as [json.Marshal] does, with what is no text replaced, but not
// what that does for browsers: an email is full of angle brackets, and each would take six
// bytes.
var spelled = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsontext.EscapeForHTML(false), jsontext.EscapeForJS(false))

// strict reads one whole or not at all. Its sender is this very binary, which spells each
// name as it is, and once, and fills an array to its length.
var strict = jsonv2.JoinOptions(jsonwhole.Rule, jsonv2.MatchCaseInsensitiveNames(false),
	json.UnmarshalArrayFromAnyLength(false), jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false))

// SendStream sends what r holds, and returns how much that was. Where r fails the other
// side is told that the stream broke off, r's error is returned, and the channel is as it
// was. Only [io.EOF] itself is r's end: inside another error it is that something else
// ended. Any other error is one of [Channel.Send]'s. The context is for the channel: r has
// to end by itself.
func (c *Channel) SendStream(ctx context.Context, r io.Reader) (int64, error) {
	var sent int64
	var failed error
	err := c.out.use(ctx, func() error {
		frame := make([]byte, headBytes+maxPiece)
		for {
			n, end := r.Read(frame[headBytes:])
			if n > 0 {
				if err := c.write(kindPiece, frame[:headBytes+n]); err != nil {
					return err
				}
				sent += int64(n)
			}
			switch {
			case end == io.EOF: //nolint:errorlint // a reader's end is io.EOF itself
				return c.write(kindWhole, frame[:headBytes])
			case end != nil:
				failed = end
				return c.write(kindBroken, frame[:headBytes])
			}
		}
	})
	if err != nil {
		return sent, c.tell(ctx, err)
	}
	return sent, failed
}

// ReceiveStream writes the next stream to w, and returns how much w took. More than most
// bytes is a stream the other side was not to send. The error is [ErrBrokenOff] where the
// stream was cut at its sender's, and the channel is then as it was.
//
// WITH ANY ERROR w HAS LESS THAN THE WHOLE, and none is [io.EOF], which whoever reads on
// from w would take for the end of it: a side that was done before its stream was is
// [io.ErrUnexpectedEOF].
func (c *Channel) ReceiveStream(ctx context.Context, w io.Writer, most int64) (int64, error) {
	var took int64
	broke := false
	err := c.in.use(ctx, func() error {
		var came int64
		var held []byte // has come, and w has yet to take it
		hand := func() error {
			if len(held) == 0 {
				return nil
			}
			n, err := w.Write(held)
			took, held = took+int64(n), held[:0]
			if err != nil {
				return fmt.Errorf("keeping a stream: %w", err)
			}
			return nil
		}
		for {
			// Before each wait for more w is given what there is, so a stream that comes
			// slowly is handed on as it comes.
			if c.ready() < headBytes {
				if err := hand(); err != nil {
					return err
				}
			}
			what, size, err := c.next()
			switch {
			case errors.Is(err, io.EOF) && held != nil:
				return unruly("it said its last word in the middle of a stream")
			case err != nil:
				return err
			case what == kindWhole, what == kindBroken:
				broke = what == kindBroken
				return hand()
			case what != kindPiece:
				return unruly("it sent a message where a stream was to come")
			case int64(size) > most-came:
				return unruly(fmt.Sprintf("it sent a stream of more than %d bytes", most))
			}
			if held == nil {
				held = make([]byte, 0, maxPiece)
			}
			if c.ready() < size || len(held)+size > maxPiece {
				if err := hand(); err != nil {
					return err
				}
			}
			held = held[:len(held)+size]
			if _, err := io.ReadFull(c.from, held[len(held)-size:]); err != nil {
				return readFailed(err)
			}
			came += int64(size)
		}
	})
	if err != nil {
		if err = c.tell(ctx, err); errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return took, err
	}
	if broke {
		return took, ErrBrokenOff
	}
	return took, nil
}

// Close gives the channel up, and ends what still goes on in it. A job's ends when the job
// returns.
func (c *Channel) Close() error {
	var err error
	c.shut.Do(func() {
		c.last()
		err = c.sock.Close()
	})
	return err
}

func (c *Channel) tell(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	return c.told(ctx, err)
}

// next reads the head of the next frame. WHAT IT ANNOUNCES IS HELD TO WHAT A FRAME OF ITS
// KIND MAY BE before anything is set aside for it.
func (c *Channel) next() (kind, int, error) {
	if _, err := io.ReadFull(c.from, c.head[:]); err != nil {
		return 0, 0, readFailed(err)
	}
	what, size := kind(c.head[0]), binary.BigEndian.Uint32(c.head[1:])
	least, most := uint32(1), uint32(0)
	switch what {
	case kindMessage:
		most = MaxMessage
	case kindPiece:
		most = maxPiece
	case kindWhole, kindBroken, kindEnd:
		least = 0
	default:
		return 0, 0, unruly(fmt.Sprintf("it sent a frame of kind %d, which there is not", what))
	}
	if size < least || size > most {
		return 0, 0, unruly(fmt.Sprintf("it sent a frame of kind %d with %d bytes", what, size))
	}
	if what == kindEnd {
		return 0, 0, io.EOF
	}
	return what, int(size), nil
}

// frameOf is body with room for a frame's head before it.
func frameOf(body []byte) []byte {
	return append(make([]byte, headBytes, headBytes+len(body)), body...)
}

// write writes a frame, whose head it fills in.
func (c *Channel) write(what kind, frame []byte) error {
	frame[0] = byte(what)
	binary.BigEndian.PutUint32(frame[1:], uint32(len(frame)-headBytes)) //nolint:gosec // at most MaxMessage
	_, err := c.sock.Write(frame)
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
		return errGone
	}
	return err
}

// readFailed is what a read's failure is. A side that goes away while there is something
// it has not read resets the channel.
func readFailed(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return errSilent
	}
	return err
}

// direction is one of a channel's two.
type direction struct {
	turn     turn
	deadline func(time.Time) error
	over     error // why nothing goes here any more
}

// use has op go this way alone. Its error is the direction's from then on.
func (d *direction) use(ctx context.Context, op func() error) error {
	if err := d.turn.take(ctx); err != nil {
		return err
	}
	defer d.turn.give()
	if d.over == nil {
		d.over = until(ctx, d.deadline, op)
	}
	return d.over
}

// turn is had by one at a time.
type turn chan struct{}

func (t turn) take(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case t <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t turn) give() { <-t }

// until runs op, which waits for a socket, and cuts that wait short once ctx is over.
func until(ctx context.Context, deadline func(time.Time) error, op func() error) error {
	cut := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cut)
		_ = deadline(time.Unix(1, 0)) // any time that is past
	})
	err := op()
	if stop() {
		return err
	}
	// It has been cut, or was as it ended. Whoever comes next waits again.
	<-cut
	_ = deadline(time.Time{})
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return ctx.Err()
	}
	return err
}
