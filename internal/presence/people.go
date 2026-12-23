package presence

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
)

// PeopleChannel is the key domain every [PeopleFrame] is sealed under, apart
// from [Channel], so neither kind of frame is ever opened as the other.
const PeopleChannel = "presence.people"

// PeopleWire is the one-way sealed channel [People] tells the fleet on. The
// engine builds it as it builds [Wire], in [PeopleChannel] with
// [FrameClockAllowance].
type PeopleWire = signedask.OneWay[PeopleFrame]

// InUseFor is how long a person counts as using the dashboard after a tab last
// said they are.
//
// A MINUTE: a tab says so every twenty seconds while its person types, points or
// scrolls (IN_USE_EVERY_MS in contract/presence.ts), so one lost on its way ends
// nothing, and somebody who walked away is told what is new a minute later.
const InUseFor = time.Minute

// tellEvery is the shortest interval between two frames this node sends about
// one person: under a tab's own twenty seconds, so each thing one tab says
// crosses the fleet, and several tabs of one person cost what one does.
const tellEvery = 15 * time.Second

// framePeople is how many people one frame names, some ten kilobytes of ids; a
// node with more to tell of sends another.
const framePeople = 256

// ErrNotHeardYet is a question about the dashboard's use asked before this node
// has heard the fleet for [InUseFor]: somebody using it on another node may not
// have been heard of yet, so nobody can be said not to be.
var ErrNotHeardYet = errors.New("presence: this node has not yet heard the fleet for long enough to " +
	"say who is using the dashboard")

// PeopleFrame is one node telling its peers whom its dashboards say are using
// them now: always sealed, never stored.
//
// EXPORTED ONLY SO THE ENGINE CAN BUILD THE [PeopleWire] it travels in; nothing
// but this package builds or reads one.
type PeopleFrame struct {
	V int `json:"v"`

	// From is the process that sent it, a name of its own minted at its start.
	From string `json:"from"`

	People []uuid.UUID `json:"people"`

	// Until is the instant the frame expires, as [Frame.Until] is, and later on
	// each frame of a process than on the one before it.
	Until time.Time `json:"until"`
}

// Expires is the instant [signedask.OneWay] judges the frame by.
func (f PeopleFrame) Expires() time.Time { return f.Until }

// PeopleOptions configure a [People].
type PeopleOptions struct {
	// Queue is the broker the fleet's frames cross. REQUIRED.
	Queue Queue

	// Wire seals what this node sends and opens what it hears. REQUIRED: a
	// frame names a person, and an unsealed one would let anything on the
	// broker keep somebody from being told what waits on them.
	Wire *PeopleWire

	// Now is the clock each person's last use is stamped by; nil is the wall
	// clock.
	Now func() time.Time
}

// People is when each person last used a dashboard, on whichever node serves it.
//
// TOLD, NEVER STORED, as a room's members are: a person's own tab says they are
// using it, and each node remembers when it heard so, by its own clock, for as
// long as it runs. It holds one entry per person who has used the dashboard since.
type People struct {
	queue Queue
	wire  *PeopleWire
	now   func() time.Time
	from  string

	mu sync.Mutex

	// since is when this node began to hear the fleet, zero until it has.
	since time.Time
	uses  map[uuid.UUID]use

	// due is whom the next frame names, sent the expiry of the last one, and
	// heard the expiry of the newest frame believed from each process.
	due   map[uuid.UUID]struct{}
	sent  time.Time
	heard map[string]time.Time

	// The goroutine that sends, asked by wake, and what ends it and the
	// listening ([People.Stop]).
	wake     chan struct{}
	telling  sync.WaitGroup
	stop     context.CancelFunc
	withdraw queue.Unsubscribe
	stopped  sync.Once
}

// use is what this node knows of one person: when they last used a dashboard,
// and when it last told its peers so.
type use struct{ at, told time.Time }

// NewPeople builds a [People], refusing a missing requirement by name.
func NewPeople(opts PeopleOptions) (*People, error) {
	switch {
	case opts.Queue == nil:
		return nil, errors.New("presence: a broker is required: who uses the dashboard crosses the fleet on it")
	case opts.Wire == nil:
		return nil, errors.New("presence: a sealed wire is required: a frame names people")
	}
	p := &People{queue: opts.Queue, wire: opts.Wire, now: opts.Now, from: rand.Text(),
		uses: map[uuid.UUID]use{}, due: map[uuid.UUID]struct{}{}, heard: map[string]time.Time{},
		wake: make(chan struct{}, 1)}
	if p.now == nil {
		p.now = time.Now
	}
	return p, nil
}

// Start has this node hear its peers and tell them of its own people, once,
// until [People.Stop], whatever ctx does after.
func (p *People) Start(ctx context.Context) error {
	withdraw, err := p.queue.Listen(ctx, topics.PeopleUsing, p.hear)
	if err != nil {
		return fmt.Errorf("presence: hear who is using the dashboard on other nodes: %w", err)
	}
	p.mu.Lock()
	p.since = p.now()
	p.mu.Unlock()
	lifetime, stop := context.WithCancel(context.WithoutCancel(ctx))
	p.withdraw, p.stop = withdraw, stop
	p.telling.Go(func() { p.tell(lifetime) })
	return nil
}

// Stop ends what [People.Start] began, bounded by ctx. Nobody is told that this
// node's people left: they go on using a dashboard on another node, or are
// counted as gone in [InUseFor].
func (p *People) Stop(ctx context.Context) {
	p.stopped.Do(func() {
		if p.stop == nil {
			return
		}
		p.stop()
		p.telling.Wait()
		if err := p.withdraw(ctx); err != nil {
			log.WarnContext(ctx, "presence_people_not_withdrawn", "error", err.Error())
		}
	})
}

// Using says that person is using a dashboard this node serves, and has its
// peers told, at most every [tellEvery]. It never waits on the broker.
func (p *People) Using(person uuid.UUID) {
	now := p.now()
	p.mu.Lock()
	u := p.uses[person]
	u.at = now
	tell := u.told.IsZero() || now.Sub(u.told) >= tellEvery
	if tell {
		u.told = now
		p.due[person] = struct{}{}
	}
	p.uses[person] = u
	p.mu.Unlock()
	if !tell {
		return
	}
	select {
	case p.wake <- struct{}{}:
	default: // a frame already asked for names them too
	}
}

// LastUse is when person was last heard to be using a dashboard, by this node's
// clock, zero for somebody not heard of since it began to listen, and
// [ErrNotHeardYet] until it has listened for [InUseFor].
func (p *People) LastUse(person uuid.UUID) (time.Time, error) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.since.IsZero() || now.Sub(p.since) < InUseFor {
		return time.Time{}, ErrNotHeardYet
	}
	return p.uses[person].at, nil
}

// tell sends a frame each time one is asked for, until ctx ends.
func (p *People) tell(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		for _, f := range p.frames() {
			p.send(ctx, f)
		}
	}
}

// frames is whom this node has yet to tell its peers of, taken.
func (p *People) frames() []PeopleFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []PeopleFrame
	for people := range slices.Chunk(slices.Collect(maps.Keys(p.due)), framePeople) {
		// LATER THAN THE LAST, whatever this node's clock did meanwhile, or a
		// peer takes the frame for a copy of it ([People.hear]).
		until := p.now().UTC().Add(FrameValidity)
		if !until.After(p.sent) {
			until = p.sent.Add(time.Nanosecond)
		}
		p.sent = until
		out = append(out, PeopleFrame{V: frameVersion, From: p.from, People: people, Until: until})
	}
	clear(p.due)
	return out
}

// send seals and broadcasts one frame. One that does not go out is logged and
// otherwise forgotten: a person still at it is told of again in [tellEvery].
func (p *People) send(ctx context.Context, f PeopleFrame) {
	sealed, err := p.wire.Seal(f)
	if err != nil {
		log.ErrorContext(ctx, "presence_people_not_sealed", "error", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendBudget)
	defer cancel()
	if err := p.queue.Broadcast(ctx, topics.PeopleUsing, sealed); err != nil {
		log.DebugContext(ctx, "presence_people_not_sent", "people", len(f.People), "error", err.Error())
	}
}

// hear stamps the people a peer's frame names as using a dashboard now.
//
// NOW, and not by the instant in the frame, which is another clock's. So a copy
// of a frame sent again later would say its people never left, and what waits on
// them would be taken as seen: a frame no newer than one already believed from
// the same process is dropped.
func (p *People) hear(_ string, payload []byte) {
	now := p.now()
	f, d, err := p.wire.Open(payload, now)
	if d != signedask.Admitted {
		refused(d, err)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if f.From == p.from || !f.Until.After(p.heard[f.From]) {
		return // the broker echoes this node's own too
	}
	p.heard[f.From] = f.Until
	for _, person := range f.People {
		u := p.uses[person]
		u.at = now
		p.uses[person] = u
	}
}
