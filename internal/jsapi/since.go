package jsapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// Place is where a message lies in its stream and when it was stored. The zero
// value is no message.
type Place struct {
	Seq uint64
	At  time.Time
}

// placeOf is where msg lies, none for [ErrNoMessage].
func placeOf(msg Message, err error) (Place, error) {
	switch {
	case errors.Is(err, ErrNoMessage):
		return Place{}, nil
	case err != nil:
		return Place{}, err
	}
	return Place{Seq: msg.Sequence, At: msg.Time}, nil
}

// Since answers the oldest message stored at or after the instant at, on whatever
// subject, or [ErrNoMessage] where the leader holds none, as [Leader.ConfirmSince]
// takes it.
//
// THE NEXT ON ANY SUBJECT, never the instant alone: asked by instant alone the server
// loads exactly the sequence its search ends on, which on a stream with holes can
// hold nothing, and answers "none" over the messages after it (nats-server v2.15.4,
// jsMsgGetRequest).
func (l *Leader) Since(ctx context.Context, at time.Time) (Message, error) {
	ctx, cancel := l.within(ctx)
	defer cancel()
	var msg Message
	found, err := l.ConfirmSince(at, func() (Place, error) {
		var err error
		msg, err = l.get(ctx, server.JSApiMsgGetRequest{StartTime: &at, NextFor: ">"})
		return placeOf(msg, err)
	}, func() (Place, error) {
		return placeOf(l.Last(ctx, ">"))
	}, func(seq uint64) (Place, error) {
		return l.Before(ctx, seq)
	})
	switch {
	case err != nil:
		return Message{}, err
	case found.Seq == 0:
		return Message{}, ErrNoMessage
	}
	return msg, nil
}

// ConfirmSince answers the oldest message stored at or after the instant at, or none,
// as read finds it, and only where what stands right before that answer is OLDER:
// before of its sequence, or newest where read found none. For [Leader.Since], and a
// caller's read through a consumer.
//
// THE SERVER'S SEARCH BY TIME TAKES A FILE IT CANNOT READ FOR A GAP (nats-server
// v2.15.4, GetSeqFromTime): it answers the first message of the next file, and nothing
// in that says older ones were passed over. By sequence it stops at such a file, so what
// stands before is asked for so ([Leader.NewestBefore]). As new as asked, it was passed
// over, or written since: read is ASKED ONCE MORE, and one still there is [ErrUnread].
func (l *Leader) ConfirmSince(at time.Time, read, newest func() (Place, error),
	before func(seq uint64) (Place, error)) (Place, error) {

	for range 2 {
		found, err := read()
		if err != nil {
			return Place{}, err
		}
		var older Place
		switch {
		case found.Seq == 0:
			older, err = newest()
		case found.At.Before(at):
			return Place{}, fmt.Errorf("jsapi: the leader of %s answered with sequence %d, stored at %s, "+
				"for the oldest message since %s", l.stream, found.Seq,
				found.At.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano))
		default:
			older, err = before(found.Seq)
		}
		switch {
		case err != nil:
			return Place{}, fmt.Errorf("jsapi: ask what %s holds before the oldest message its leader found since %s: %w",
				l.stream, at.UTC().Format(time.RFC3339Nano), err)
		case older.Seq == 0 || older.At.Before(at):
			return found, nil
		}
	}
	return Place{}, fmt.Errorf("jsapi: read %s since %s from its leader: %w", l.stream,
		at.UTC().Format(time.RFC3339Nano), ErrUnread)
}

// Before answers where the newest message before seq lies, on whatever subject, or
// none, within one read's bound ([Leader.NewestBefore]).
func (l *Leader) Before(ctx context.Context, seq uint64) (Place, error) {
	ctx, cancel := l.within(ctx)
	defer cancel()
	return l.NewestBefore(ctx, seq, func(from uint64) (Place, error) {
		return placeOf(l.Next(ctx, ">", from))
	})
}

// NewestBefore is the newest message held before seq, or none, found through next: the
// first message held at or past a sequence, or none, and an error where the server
// could not read one ([Leader.Next]). For [Leader.Before], and a caller whose next
// goes through a consumer.
//
// ONE QUESTION WHERE THE STREAM HAS NO HOLE THERE. In one of n sequences it is about
// twice log2(n): stepped back over in doubling strides, no further than the stream's
// first message, then halved. The caller's ctx bounds them all, and running out of it
// is an error, never an answer.
func (l *Leader) NewestBefore(ctx context.Context, seq uint64, next func(from uint64) (Place, error)) (Place, error) {
	if seq <= 1 {
		return Place{}, nil
	}
	// NOTHING IS HELD FROM hole TO seq.
	var newest Place
	hole := seq
	ask := func(from uint64) error {
		found, err := next(from)
		switch {
		case err != nil:
			return err
		case found.Seq == 0 || found.Seq >= seq:
			hole = from
		default:
			newest = found
		}
		return nil
	}
	if err := ask(seq - 1); err != nil || newest.Seq > 0 {
		return newest, err
	}
	first, err := l.firstSeq(ctx)
	if err != nil {
		return Place{}, err
	}
	for back := uint64(2); newest.Seq == 0; back *= 2 {
		if hole <= first {
			return Place{}, nil
		}
		from := first
		if seq-first > back {
			from = seq - back
		}
		if err := ask(from); err != nil {
			return Place{}, err
		}
	}
	for newest.Seq+1 < hole {
		if err := ask(newest.Seq + (hole-newest.Seq)/2); err != nil {
			return Place{}, err
		}
	}
	return newest, nil
}

// firstSeq is the stream's first sequence, as its leader states it.
func (l *Leader) firstSeq(ctx context.Context) (uint64, error) {
	info, err := l.stated(ctx, "")
	if err != nil {
		return 0, err
	}
	return info.State.FirstSeq, nil
}
