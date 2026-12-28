package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// acted is a talk's process that a case plays itself, over a channel that is none. Each text of
// it is empty.
type acted struct {
	says  chan talking   // closed once it leaves
	hears chan answering // from the engine
	over  chan struct{}  // closed once the engine has given it up
}

func (*acted) ReceiveStream(context.Context, io.Writer, int64) (int64, error) { return 0, nil }

func (p *acted) Send(_ context.Context, v any) error {
	if say, is := v.(answering); is {
		p.hears <- say
	}
	return nil
}

func (p *acted) Receive(ctx context.Context, v any) error {
	select {
	case said, more := <-p.says:
		if !more {
			return io.EOF
		}
		*v.(*talking) = said
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ask puts a question, and is false where nobody answers any more. The engine may say that the
// talk is to end before it does.
func (p *acted) ask(q talking) (smtptalk.Answer, bool) {
	select {
	case p.says <- q:
	case <-p.over:
		return smtptalk.Answer{}, false
	}
	for {
		select {
		case say := <-p.hears:
			if say.Answer != nil {
				return *say.Answer, true
			}
		case <-p.over:
			return smtptalk.Answer{}, false
		}
	}
}

// slow is a door that takes a while over a recipient, or, where that is less than nothing, for
// as long as it may.
type slow struct {
	porter
	takes time.Duration
}

//fixedwait:bubble
func (s *slow) Rcpt(ctx context.Context, to mailtext.Address) smtptalk.Answer {
	if s.takes < 0 {
		<-ctx.Done()
	} else {
		time.Sleep(s.takes) // whatever ctx does
	}
	return s.porter.Rcpt(ctx, to)
}

// acts has the engine's side of a talk go on with a process that a case plays, from where an
// email has one recipient. It is what the engine makes of that, and how long it took from when
// begins has come back.
//
//fixedwait:bubble
func acts(ctx context.Context, t *testing.T, door smtptalk.Door, plays func(*acted), begins func()) (error, time.Duration) {
	t.Helper()
	p := &acted{says: make(chan talking), hears: make(chan answering, smtptalk.MaxRecipients), over: make(chan struct{})}
	c := &conversation{s: New(Options{}), door: door, ch: p}
	if _, err := c.course.goes(said{talking{What: askedMail, Helo: "out.example.com"}, 250, false},
		said{talking{What: askedRcpt, Address: address(t, "ann@example.org")}, 250, false}); err != nil {
		t.Fatal(err)
	}
	var err error
	left := make(chan struct{})
	go func() { defer close(p.over); err = c.run(ctx, order{}) }()
	go func() { defer close(left); plays(p) }()
	synctest.Wait()
	begins()
	began := time.Now()
	<-p.over
	took := time.Since(began)
	<-left
	return err, took
}

// WHO IS TOLD TO END HAS SIX SECONDS FOR IT, whatever he asks meanwhile, or somebody who got in
// would hold up [Server.Close], and with it whoever stops this engine. What the door takes does
// not count: its yes to an email would else be cut off, and that one brought again.
func TestAGoodbyeHasAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		asks    int           // questions behind the stop
		every   time.Duration // each after so long
		ponders time.Duration // the door, over each
		leaves  bool          // the process, once it has its answers
		took    time.Duration // from the stop
	}{
		"it stays":                      {took: 6 * time.Second},
		"it asks on and on":             {asks: 99, every: 2500 * time.Millisecond, took: 6 * time.Second},
		"it leaves behind an answer":    {asks: 1, every: 5 * time.Second, ponders: time.Minute, leaves: true, took: 65 * time.Second},
		"it stays behind one":           {asks: 1, every: 5 * time.Second, ponders: time.Minute, took: 66 * time.Second},
		"its door takes long each time": {asks: 99, every: 2500 * time.Millisecond, ponders: time.Minute, took: 126 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancelCause(t.Context())
				err, took := acts(ctx, t, &slow{takes: c.ponders}, func(p *acted) {
					if say := <-p.hears; say.Answer != nil {
						t.Errorf("it hears %+v, want that it is to end", say.Answer)
					}
					for n := range c.asks {
						time.Sleep(c.every)
						a, more := p.ask(talking{What: askedRcpt, Address: address(t, fmt.Sprintf("a%d@example.org", n))})
						if !more {
							return
						}
						if a.Code != 250 {
							t.Errorf("the door's yes is %+v", a)
						}
					}
					if c.leaves {
						close(p.says)
					}
				}, func() { stop(errHasGone) })
				if took != c.took {
					t.Errorf("it takes %v, want %v", took, c.took)
				}
				if c.leaves != (err == nil) || err != nil && !errors.Is(err, errHasGone) {
					t.Errorf("it is %v", err)
				}
			})
		})
	}
}

// NOBODY HOLDS A TALK FOR LONGER THAN THERE IS ONE. The process ends each after half an hour, so
// one that does not is no talk any more. But where the engine's own door does not answer that
// is no lie, for which everybody else's talk would end.
func TestATalkDoesNotGoOnForever(t *testing.T) {
	for name, c := range map[string]struct {
		plays func(*acted)
		want  error // nil for a lie
	}{
		"it stays":                 {func(*acted) {}, nil},
		"its door does not answer": {func(p *acted) { p.ask(talking{What: askedRcpt, Address: address(t, "bob@example.org")}) }, errDoorLate},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				err, took := acts(t.Context(), t, &slow{takes: -1}, c.plays, func() {})
				if want := smtptalk.MaxTalk + time.Minute; took != want {
					t.Errorf("it takes %v, want %v", took, want)
				}
				var bad lie
				if errors.As(err, &bad) != (c.want == nil) || c.want != nil && !errors.Is(err, c.want) {
					t.Errorf("it is %v, want %v", err, c.want)
				}
			})
		})
	}
}

// late is a door that says yes to an email, and keeps the context by which it hears that nobody
// heard that.
type late struct {
	porter
	by []error
}

func (d *late) Unheard(ctx context.Context) {
	d.by = append(d.by, ctx.Err())
	d.porter.Unheard(ctx)
}

// A DOOR THAT HEARS THAT NOBODY HEARD IT HAS TIME TO WRITE THAT DOWN ([smtptalk.Door]), though the
// server stops: also where the engine says so itself, since the door read nothing of the email.
func TestThatNobodyHeardItOutlivesTheTalk(t *testing.T) {
	for name, unread := range map[string]bool{"by the process": false, "by the engine": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				door := &late{porter: porter{unread: unread}}
				err, _ := acts(ctx, t, door, func(p *acted) {
					if unread {
						stop()
					}
					p.ask(talking{What: askedMessage})
					stop()
					p.ask(talking{What: askedUnheard})
					close(p.says)
				}, func() {})
				if err != nil || !slices.Equal(door.by, []error{nil}) {
					t.Errorf("the talk is %v, and the door hears so once, by a context that lives: %v", err, door.by)
				}
			})
		})
	}
}
