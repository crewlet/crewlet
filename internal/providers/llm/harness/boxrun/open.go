package boxrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Box is a box that stands, its network found closed, until its one run is given to it
// ([Box.Run]) or it is closed.
type Box struct {
	unreached []netip.AddrPort
	srv       *http.Server
	link      *streams

	// over is closed once its exec has ended, which failed as execErr says, and served
	// once nobody answers it any more, which never began where unhanded says why.
	over, served      chan struct{}
	execErr, unhanded error
	said              tail

	// shut is closed as its network is first found closed, given as it has a run.
	shut, given chan struct{}

	mu sync.Mutex
	// open is what the last look at its network, at looked, found open there. The first was
	// at first.
	open          string
	first, looked time.Time
	run           *engineEnd
}

// Open starts a box's end by start, helper its program there, and answers once it is up and
// has found its network closed. unreached are addresses that must not answer from in the
// box; where there are none it must have no network at all.
//
// ctx BOUNDS THE OPENING ALONE, so whoever opens a box says how long it may take: a box
// outlives whoever it was opened for, until its run is over or it is closed.
//
// An error is a box of which nothing is left: one that never came up, or a network that is
// not closed ([ErrOpen]).
func Open(ctx context.Context, start Exec, helper Helper, unreached []netip.AddrPort) (*Box, error) {
	b := &Box{unreached: unreached, over: make(chan struct{}), served: make(chan struct{}),
		shut: make(chan struct{}), given: make(chan struct{})}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	out := bufio.NewReader(outR)
	execCtx, kill := context.WithCancel(context.WithoutCancel(ctx))
	// A LINK THAT IS GIVEN UP TAKES THE EXEC WITH IT, whoever gave it up.
	b.link = &streams{Reader: out, Writer: inW, close: sync.OnceValue(func() error {
		defer kill()
		return errors.Join(outR.Close(), inW.Close())
	})}
	go func() {
		defer close(b.over)
		b.execErr = start(execCtx, Command(Program), inR, outW, &b.said)
		_ = inR.Close()
		_ = outW.Close()
	}()
	b.srv = &http.Server{
		Handler: b.routes(), Protocols: plainHTTP2(), ErrorLog: stdlog.New(io.Discard, "", 0),
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: maxAtOnce, MaxReceiveBufferPerStream: streamWindow,
			MaxReceiveBufferPerConnection: linkWindow, SendPingTimeout: pingAfter, PingTimeout: pingWithin},
	}
	go func() {
		defer close(b.served)
		if b.unhanded = handHelper(out, inW, helper); b.unhanded != nil {
			_ = b.link.Close()
			return
		}
		_ = b.srv.Serve(newOneConn(b.link))
	}()

	select {
	case <-b.shut:
		return b, nil
	case <-b.over:
	case <-ctx.Done():
	}
	b.Close()
	if err := b.isOpen(); err != nil {
		return nil, err
	}
	why := b.ended()
	if ctx.Err() != nil {
		why = fmt.Errorf("%w: %w", context.Cause(ctx), why)
	}
	return nil, fmt.Errorf("the box did not come up: %w", why)
}

// Close ends the box and whatever runs in it, and returns once it is gone. It may be called
// again, and after a run.
func (b *Box) Close() {
	_ = b.srv.Close()
	_ = b.link.Close()
	<-b.over
	<-b.served
}

// Gone is closed once the box can be given no run any more: it ended, or its network was
// found open.
func (b *Box) Gone() <-chan struct{} { return b.over }

// isOpen is [ErrOpen] with what the last look found open, nil where that was nothing.
func (b *Box) isOpen() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open == "" {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrOpen, b.open)
}

// ended is why a box that is gone went.
func (b *Box) ended() error {
	why := b.execErr
	switch {
	case b.unhanded != nil && !errors.Is(b.unhanded, io.EOF) && !errors.Is(b.unhanded, io.ErrClosedPipe):
		// Not merely that the box was gone, which its own error explains.
		return b.unhanded
	case why == nil:
		why = errors.New("its command ended")
	case errors.Is(why, context.Canceled):
		// This end's own, which gave it up.
		why = errors.New("nothing was heard of it in time")
	}
	if said := b.said.String(); said != "" {
		why = fmt.Errorf("%w (it said: %s)", why, said)
	}
	return why
}

// routes is every question of the box's end: of its network, and then of its run.
func (b *Box) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathNetwork, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(b.unreached)
	})
	mux.HandleFunc("POST "+pathNetwork, b.takeNetwork)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathJob {
			// HELD UNTIL THERE IS A RUN: the box asks once, as soon as it is there.
			select {
			case <-b.given:
			case <-r.Context().Done():
				return
			}
		}
		if !closed(b.given) {
			http.Error(w, "it was given no run yet", http.StatusConflict)
			return
		}
		b.run.answers.ServeHTTP(w, r)
	})
	return mux
}

// takeNetwork hears what a look at the box's network found. ONE THAT OPENS IS NOT CLOSED
// AGAIN: a standing box is ended, and a run stopped as any other is, for what it said by then.
// So is a box whose network nothing will close: one that must have none, or that had its time.
func (b *Box) takeNetwork(w http.ResponseWriter, r *http.Request) {
	open := r.FormValue(openParam)
	if len(open) > maxSaid {
		http.Error(w, "more than a look finds", http.StatusRequestEntityTooLarge)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if closed(b.shut) && b.open != "" {
		refuseTwice(w)
		return
	}
	b.open, b.looked = open, time.Now()
	if b.first.IsZero() {
		b.first = b.looked
	}
	switch {
	case open == "" && !closed(b.shut):
		close(b.shut)
	case open == "":
	case b.run != nil:
		b.run.giveUp(fmt.Errorf("%w: %s", ErrOpen, open))
	case closed(b.shut) || len(b.unreached) == 0 || b.looked.Sub(b.first) > closesWithin:
		defer func() { _ = b.link.Close() }()
	}
	w.WriteHeader(http.StatusNoContent)
}

// give has e be the box's one run, and is why it cannot be.
func (b *Box) give(e *engineEnd) error {
	if err := b.isOpen(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run != nil {
		return errors.New("it had its run already")
	}
	if ago := time.Since(b.looked); ago > lookedWithin {
		return fmt.Errorf("it last said that its network is closed %s ago", ago.Round(time.Second))
	}
	b.run = e
	close(b.given)
	return nil
}
