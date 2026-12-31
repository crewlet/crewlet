package mailserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// Carry hands one email to the relay at the other end of c, which it closes. c is what
// [smtptalk.LogIn] made of a connection: encrypted, logged in, and waiting for an email. It is as
// [Server.Deliver] in everything else.
//
// NO PROCESS HAS THE LOGIN, OR WHAT THE CONNECTION IS ENCRYPTED WITH. The engine keeps both, and
// the process has one end of a connection that this machine has with itself. What passes there
// the engine hands on and looks at none of it.
func (s *Server) Carry(ctx context.Context, c net.Conn, d smtptalk.Delivery) (smtptalk.Result, error) {
	defer func() { _ = c.Close() }() // also where nothing went over it
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return smtptalk.Result{}, err
	}
	defer leave()
	its, ours, err := loopback(ctx)
	if err != nil {
		return smtptalk.Result{}, fmt.Errorf("mailserver: connecting this machine with itself: %w", err)
	}
	between := join(ours, c)
	r, err := s.visit(ctx, its, visit{Name: d.Name, From: d.From, To: d.To, Ready: true}, d.Message)
	whole := between.end()
	if err != nil {
		return smtptalk.Result{}, err
	}
	if r.Outcome == smtptalk.Unsure && r.Code == 0 && !whole {
		// THE ENGINE KNOWS WHAT THE PROCESS CAN'T: its last bytes never got to the relay, which so
		// has no email with an end.
		r = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage}
	}
	r.Encrypted = true
	return r, nil
}

// joined is a delivery's two connections, and what goes from each to the other.
type joined struct {
	process half
	relay   net.Conn
	both    sync.WaitGroup
	lost    atomic.Bool // the relay did not take all that the process said
}

// half is a connection of which one direction can end before the other.
type half interface {
	net.Conn
	CloseWrite() error
}

// lastWords is how long a relay has at the end to take what was still on its way there, which is
// a QUIT: a round trip to anywhere, and one packet that had to be sent again.
const lastWords = 2 * time.Second

// join hands on what each of the two says, until both have ended or [joined.end] has them end.
func join(process half, relay net.Conn) *joined {
	j := &joined{process: process, relay: relay}
	j.both.Go(func() {
		_, _ = io.Copy(process, relay)
		_ = process.CloseWrite() // it hears that the relay has ended, and ends itself
	})
	j.both.Go(func() {
		_, _ = io.Copy(taking{j}, process)
		// The process has ended, or the relay takes nothing any more, which the process hears so.
		_ = process.Close()
		_ = relay.Close()
	})
	return j
}

// taking is the relay as it takes what the process says.
type taking struct{ *joined }

func (t taking) Write(p []byte) (int, error) {
	count, err := t.relay.Write(p)
	if err != nil {
		t.lost.Store(true)
	}
	return count, err
}

// end waits until neither has anything more to say, which is soon since the process is over, and
// says whether the relay took all that it said.
func (j *joined) end() (whole bool) {
	until := time.Now().Add(lastWords)
	_ = j.relay.SetDeadline(until)
	_ = j.process.SetDeadline(until)
	j.both.Wait()
	return !j.lost.Load()
}
