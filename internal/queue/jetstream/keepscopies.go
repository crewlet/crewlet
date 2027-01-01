package jetstream

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// CopiesKept is in how many copies a broker keeps a stream.
type CopiesKept struct {
	Copies int

	// More is what it said to more, nil where it keeps as many as it was asked for.
	More error

	// Alone is that it is one server in no cluster, which never keeps more than one. Any other may, once more of its servers run.
	Alone bool
}

// CopiesTrial is the stream that [Coordination.KeepsCopies] asks with, which is there for that long. One that a killed process left goes as
// the next one asks.
const CopiesTrial = "CREWLET_COPIES_TRIAL"

// KeepsCopies is in how many copies the broker keeps a stream now, most at most. It has wait to find the servers for that many, which may
// be about to start, and waiting is told once where it has to.
//
// BY MAKING AN EMPTY STREAM, which goes again. A broker tells no client how many servers it has, and a restore that finds out by the first
// stream it brings has deleted by then what that one replaces. It reserves nothing, so no account is too full for it.
func (c *Coordination) KeepsCopies(ctx context.Context, most int, wait time.Duration, waiting func()) (CopiesKept, error) {
	kept := CopiesKept{Copies: 1}
	for copies := most; copies > 1; copies-- {
		err := c.tryCopies(ctx, copies, wait, waiting)
		switch {
		case err == nil:
			kept.Copies = copies
			return kept, nil
		case jsprovision.Unclustered(err):
			kept.More, kept.Alone = err, true
			return kept, nil
		case !jsprovision.Unplaceable(err) && !jsprovision.NoApplicableLimit(err):
			return CopiesKept{}, fmt.Errorf("make an empty stream in %d copies: %w", copies, err)
		case kept.More == nil:
			kept.More = err
		}
		wait = 0 // Whichever servers there are had that long to start.
	}
	return kept, nil
}

// tryCopies makes a stream in so many copies and deletes it again, and answers why the broker made none.
func (c *Coordination) tryCopies(ctx context.Context, copies int, wait time.Duration, waiting func()) error {
	if err := jsapi.DeleteStream(ctx, c.timing, c.js, CopiesTrial); err != nil {
		return err
	}
	create := func(ctx context.Context) error {
		//metaterm:bound asked below, through Timing.Place or once through Timing.Write
		_, err := c.js.CreateStream(ctx, jetstream.StreamConfig{Name: CopiesTrial, Replicas: copies, MaxMsgs: 1})
		return err
	}
	var err error
	if wait > 0 {
		placing, cancel := context.WithTimeout(ctx, wait)
		err = c.timing.Place(placing, create, waiting)
		cancel()
	} else {
		err = c.timing.Write(ctx, create, nil)
	}
	// HOWEVER THAT WENT, since an answer may be lost of one that was made, and whoever asked may have gone.
	removing, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timing.AskTerm)
	defer cancel()
	if left := jsapi.DeleteStream(removing, c.timing, c.js, CopiesTrial); err == nil && left != nil {
		return fmt.Errorf("delete it again: %w", left)
	}
	return err
}
