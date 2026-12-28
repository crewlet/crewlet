package mailserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// talker has the one process in which every talk is. The first talk has it started, and so has
// the next one once it has ended.
type talker struct {
	mu    sync.Mutex
	now   *speaker // nil while there is none
	pause pause
	lives sync.WaitGroup // of each that there was
}

// speaker is that process, from its start to its end.
type speaker struct {
	kill  context.CancelFunc
	ready chan struct{}   // closed once one of the two below stands
	p     *walled.Process // which may have ended since
	err   error           // why there is none
	over  chan struct{}   // closed once it has ended and another may be started

	mu   sync.Mutex
	said error // the lie that ended it
}

// lied ends it with all its talks, for what one of them said.
func (o *speaker) lied(what lie) {
	o.mu.Lock()
	if o.said == nil {
		o.said = what
	}
	o.mu.Unlock()
	_ = o.p.Close()
}

// why is how it ended, and nil while it lives.
func (o *speaker) why() error {
	err := o.p.Err()
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil && o.said != nil {
		return o.said
	}
	return err
}

// pause is how long there is no process behind one that ended. It is none behind the first, and
// from then on longer each time that one ends soon: whoever knows how to end one could else
// have this machine do nothing but start the next.
type pause struct {
	row   int // how many ended soon, one after the other
	until time.Time
}

const (
	// firstPause is the first one there is: ten times what a start takes.
	firstPause = time.Second
	// longestPause is less than any mail server waits until it comes again (RFC 5321 section
	// 4.5.4.1 asks for half an hour, and Postfix has five minutes). A process that lived for
	// longer than this did not end soon.
	longestPause = time.Minute
)

func (p *pause) ended(lived time.Duration, now time.Time) {
	if lived > longestPause {
		p.row = 0
	}
	if p.row++; p.row > 1 {
		p.until = now.Add(backoff.Doubling(p.row-1, firstPause, longestPause))
	}
}

// errPause is a talk that comes in one.
var errPause = errors.New("mailserver: the process that talks has ended several times just now, and is started again in a moment")

// connect hands a connection to the process, whose own it is from then on. Where there is an
// error it is still the caller's.
func (s *Server) connect(ctx context.Context, c *net.TCPConn) (*speaker, *walled.Channel, error) {
	for {
		one, err := s.speaker(ctx)
		if err != nil {
			return nil, nil, err
		}
		ch, err := one.p.Open(ctx, c)
		switch {
		case err == nil:
			return one, ch, nil
		case one.p.Err() != nil:
			<-one.over // it has just ended, and the next one has this talk
		case ctx.Err() != nil:
			return nil, nil, context.Cause(ctx)
		default:
			return nil, nil, s.unserved(fmt.Errorf("handing the connection to the process that talks: %w", err))
		}
	}
}

// speaker is the process, which is started where there is none.
func (s *Server) speaker(ctx context.Context) (*speaker, error) {
	s.talker.mu.Lock()
	one := s.talker.now
	if one == nil {
		if time.Now().Before(s.talker.pause.until) {
			s.talker.mu.Unlock()
			return nil, errPause
		}
		// It outlives the talk that has it started.
		life, kill := context.WithCancel(context.WithoutCancel(ctx))
		one = &speaker{kill: kill, ready: make(chan struct{}), over: make(chan struct{})}
		s.talker.now = one
		s.talker.lives.Go(func() { s.live(life, one) })
	}
	s.talker.mu.Unlock()
	select {
	case <-one.ready:
		return one, one.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// live starts one and waits for its end, which it counts and says.
func (s *Server) live(ctx context.Context, one *speaker) {
	defer one.kill()
	defer close(one.over)
	began := time.Now()
	p, err := walled.Start(ctx, walled.Command{Name: s.command, Memory: s.limits[JobTalk].memory})
	if err != nil {
		err = fmt.Errorf("%w: %w", errNotStarted, err)
		one.err = fmt.Errorf("mailserver: %s: %w", JobTalk, err)
	}
	one.p = p
	close(one.ready)
	if err == nil {
		<-p.Done()
		err = one.why()
	}
	how, why := judged(ctx, err)
	s.metrics.Add(metrics.EmailWorkerRuns, 1, metrics.Attrs{"job": string(JobTalk), "outcome": string(how)})
	s.tell(event{JobTalk, how}, why)
	s.talker.mu.Lock()
	defer s.talker.mu.Unlock()
	s.talker.now = nil
	s.talker.pause.ended(time.Since(began), time.Now())
}

// close ends the process, and returns once it is gone. No talk may begin any more.
func (t *talker) close() {
	t.mu.Lock()
	if t.now != nil {
		t.now.kill()
	}
	t.mu.Unlock()
	t.lives.Wait()
}
