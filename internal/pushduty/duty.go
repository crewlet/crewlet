package pushduty

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/webpush"
)

var log = logging.Get("push_duty")

// Tick is how often the holder looks at what waits on each person: a question
// reaches a phone within half a minute.
const Tick = 20 * time.Second

// LeaseTTL is how long a holder's claim lasts unrenewed: three ticks, so a node
// that stops is replaced within a minute, and one person's step, at most
// [stepFor] and [writeFor] on a claim at most a tick old, ends within it.
const LeaseTTL = 3 * Tick

const (
	// stepFor bounds one person's step. The reads are this node's own and take
	// milliseconds; a push service that does not answer holds the first
	// message to it for 15 s and every later one not at all.
	stepFor = 30 * time.Second

	// writeFor bounds keeping what a person was told, which their step's end
	// does not cut short: a message that went is told again otherwise.
	writeFor = 5 * time.Second

	// restsFor is how many times longer than its last pass the duty rests at
	// the least: a company it takes a minute to look through is looked through
	// every five, and the node stays its people's.
	restsFor = 4
)

// slower is each part read less often than at every look. The atlas is put
// together whole to ask one question of it, and what a newer report contradicts
// has waited for days; the platform's notices are read off every node's alarms,
// and an alarm is a notice only once it has stood for half an hour.
var slower = map[personpush.Source]time.Duration{
	personpush.SourceAtlas:    10 * time.Minute,
	personpush.SourcePlatform: time.Minute,
}

// Devices is the browsers people are told on ([pushdevice.Devices]).
type Devices interface {
	On(ctx context.Context) ([]pushdevice.To, error)
	Tell(ctx context.Context, to pushdevice.To, m webpush.Message) webpush.Outcome
}

// Waits is what waits on the person a context acts for (queries.Sources).
type Waits interface {
	PersonWaits(ctx context.Context, without ...personpush.Source) (personpush.Waits, error)
	PersonQuiet(ctx context.Context) (time.Time, error)
}

// People is when each person last used a dashboard ([presence.People]).
type People interface {
	LastUse(person uuid.UUID) (time.Time, error)
}

// Options builds a [Duty]. All but Now are required.
type Options struct {
	Devices Devices
	Waits   Waits
	People  People
	// As is a person as this node's requests know them, signed in or not
	// (auth.Guard.Person): what waits on them is read as they would read it.
	As func(ctx context.Context, person uuid.UUID) (iam.Principal, iam.Resolution)
	// Records is what each person was told.
	Records coord.PushTolds
	// External is the address the dashboard is served at (`api.external_url`).
	External string
	// Claim claims or renews the duty's lease, where this node is fit to hold it.
	Claim func(ctx context.Context) (bool, error)
	// Now is nil for time.Now.
	Now func() time.Time
}

// Duty tells people what is new, on the node that holds its lease.
type Duty struct {
	o Options

	// claimed is when the claim was last won, zero while it is somebody else's,
	// and due when the next pass may begin.
	claimed, due time.Time

	// people is what this holder knows of each person, nil until the records
	// are read: everything told is written there, so a holder reads them once.
	people map[uuid.UUID]*person
}

// New builds the duty.
func New(o Options) (*Duty, error) {
	if o.Devices == nil || o.Waits == nil || o.People == nil || o.As == nil || o.Records == nil || o.Claim == nil ||
		o.External == "" {
		return nil, errors.New("pushduty: telling people what is new needs their devices, what waits on them, who " +
			"is using the dashboard, who they are, the record of what they were told, the lease on telling them " +
			"and the dashboard's address")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Duty{o: o}, nil
}

// Serve runs the duty until ctx ends.
func (d *Duty) Serve(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		if err := d.Step(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "push_duty_step_failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// errLost is a claim that is somebody else's now, or may be.
var errLost = errors.New("the lease on telling people what is new is no longer this node's")

// Step is one tick: claim the lease and, while it is held, look at everybody if
// the last pass has rested long enough.
func (d *Duty) Step(ctx context.Context) error {
	held, err := d.renew(ctx)
	if held {
		if began := d.o.Now(); !began.Before(d.due) {
			err = errors.Join(err, d.pass(ctx))
			ended := d.o.Now()
			d.due = ended.Add(restsFor * ended.Sub(began))
		}
	} else {
		d.forget()
	}
	return err
}

// forget drops what this holder knows of everybody: once somebody else may have
// told them something, only the records say what.
func (d *Duty) forget() { d.people = nil }

// renew claims the lease, or claims it again, and reports whether one more
// person's step fits in it: a claim nobody answered leaves it this node's for
// the rest of its TTL, and a step begun now must end within that.
func (d *Duty) renew(ctx context.Context) (bool, error) {
	at := d.o.Now()
	held, err := d.o.Claim(ctx)
	if err != nil {
		return at.Sub(d.claimed) < LeaseTTL-stepFor-writeFor, fmt.Errorf("claim the lease on telling people: %w", err)
	}
	d.claimed = time.Time{}
	if held {
		d.claimed = at
	}
	return held, nil
}

// pass looks at everybody with a device once.
func (d *Duty) pass(ctx context.Context) error {
	on, err := d.o.Devices.On(ctx)
	if err != nil {
		return err
	}
	if err := d.load(ctx); err != nil {
		return err
	}
	devices := map[uuid.UUID][]pushdevice.To{}
	var people []uuid.UUID
	for _, to := range on {
		if devices[to.Person] == nil {
			people = append(people, to.Person)
		}
		devices[to.Person] = append(devices[to.Person], to)
	}
	for _, id := range people {
		if d.o.Now().Sub(d.claimed) >= Tick {
			if held, err := d.renew(ctx); !held {
				d.forget()
				return errors.Join(errLost, err)
			}
		}
		if err := d.look(ctx, id, devices[id]); errors.Is(err, errLost) {
			d.forget()
			return err
		} else if err != nil {
			log.WarnContext(ctx, "push_person_failed", "person", id, "error", err.Error())
		}
	}
	return d.over(ctx, devices)
}

// load reads what everybody was told, once for each holder.
func (d *Duty) load(ctx context.Context) error {
	if d.people != nil {
		return nil
	}
	all, err := d.o.Records.ListPushTold(ctx)
	if err != nil {
		return fmt.Errorf("read what people were told: %w", err)
	}
	people := map[uuid.UUID]*person{}
	for _, told := range all {
		if id, err := uuid.Parse(told.Person); err == nil {
			people[id] = resume(id, told)
		}
	}
	d.people = people
	return nil
}

// over ends the record of everybody who has no device any more, so that what is
// new to them begins again with their next one.
func (d *Duty) over(ctx context.Context, devices map[uuid.UUID][]pushdevice.To) error {
	for id, p := range d.people {
		if devices[id] != nil {
			continue
		}
		if p.told.Version != 0 {
			if _, err := d.o.Records.DeletePushTold(ctx, p.told); err != nil {
				return fmt.Errorf("end the record of what %s was told: %w", id, err)
			}
		}
		delete(d.people, id)
	}
	return nil
}

// look looks at one person: what waits on them, what of it is new, and telling
// them. Whatever fails of it is theirs again at the next pass, except [errLost],
// which ends this one.
func (d *Duty) look(ctx context.Context, id uuid.UUID, devices []pushdevice.To) error {
	ctx, cancel := context.WithTimeout(ctx, stepFor)
	defer cancel()
	used, err := d.o.People.LastUse(id)
	if err != nil {
		// NOBODY CAN BE SAID NOT TO BE USING IT YET ([presence.ErrNotHeardYet]).
		return nil //nolint:nilerr // the next pass asks again
	}
	who, resolved := d.o.As(ctx, id)
	if resolved != iam.Resolved {
		// SOMEBODY WHO MAY NOT ACT is told nothing, and their devices end with
		// the sweep; one this node cannot place is asked about again.
		return nil
	}
	ctx = iam.WithPrincipal(ctx, who)
	p := d.people[id]
	if p == nil {
		p = begin(id)
	}
	l := look{at: d.o.Now(), used: used, devices: devices}
	quiet, err := d.o.Waits.PersonQuiet(ctx)
	if err != nil {
		// WHOEVER MAY HAVE ASKED NOT TO BE DISTURBED IS NOT.
		return fmt.Errorf("read whether they asked not to be disturbed: %w", err)
	}
	l.hold = l.at.Before(quiet) || l.at.Sub(used) < presence.InUseFor
	if l.waits, err = d.o.Waits.PersonWaits(ctx, p.without(l.at)...); err != nil {
		return fmt.Errorf("read what waits on them: %w", err)
	}
	p.missed(ctx, l.waits)
	d.people[id] = p
	p.see(l)
	d.send(ctx, p, p.outgoing(l), l.at)
	return d.keep(ctx, p)
}

// without is the parts a look begun at at leaves out ([slower]).
func (p *person) without(at time.Time) []personpush.Source {
	var out []personpush.Source
	for src, every := range slower {
		if at.Before(p.next[src]) {
			out = append(out, src)
			continue
		}
		p.next[src] = at.Add(every)
	}
	return out
}

// missed logs each part of the engine that could not be read, as it begins.
func (p *person) missed(ctx context.Context, waits personpush.Waits) {
	failed := map[personpush.Source]bool{}
	for _, part := range waits.Partial {
		if part.Err == nil || errors.Is(part.Err, personpush.ErrLeftOut) {
			continue
		}
		failed[part.Source] = true
		if !p.unread[part.Source] {
			log.WarnContext(ctx, "push_part_unread", "person", p.id, "part", string(part.Source),
				"error", part.Err.Error())
		}
	}
	p.unread = failed
}

// send hands each device its messages, one after another, the devices beside one
// another, and takes in what became of them.
func (d *Duty) send(ctx context.Context, p *person, batches []batch, at time.Time) {
	became := make([][]webpush.Outcome, len(batches))
	var all sync.WaitGroup
	for i, b := range batches {
		all.Go(func() { became[i] = d.tell(ctx, b) })
	}
	all.Wait()
	for i, b := range batches {
		for j, m := range b.messages {
			p.took(b.to.ID, m, became[i][j], at)
		}
	}
}

// tell hands one device its messages, and answers what became of each. One that
// cannot be reached is asked once: its push service rests after that
// ([pushdevice.Devices.Tell]).
func (d *Duty) tell(ctx context.Context, b batch) []webpush.Outcome {
	out := make([]webpush.Outcome, len(b.messages))
	for i, m := range b.messages {
		message, err := m.encode(d.o.External)
		if err != nil {
			// THE ENGINE'S OWN DEFECT, whatever the thing says: counted as one
			// no push service would have, or it would be tried at every look.
			log.ErrorContext(ctx, "push_message_unsaid", "person", b.to.Person, "about", m.says.Tag,
				"error", err.Error())
			out[i] = webpush.Refused
			continue
		}
		out[i] = d.o.Devices.Tell(ctx, b.to, message)
	}
	return out
}

// keep writes what a person was told, where anything changed.
//
// AFTER THE MESSAGES WENT, never before: a node that stops in between tells one
// again, in its own place on the device, where the other order loses it. A write
// that fails is made again at the next pass, and until then this holder's memory
// keeps anything from being told twice.
func (d *Duty) keep(ctx context.Context, p *person) error {
	if !p.dirty {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeFor)
	defer cancel()
	kept, won, err := d.o.Records.PutPushTold(ctx, p.told)
	if err != nil {
		return fmt.Errorf("keep what they were told: %w", err)
	}
	if !won {
		// SOMEBODY ELSE HAS WRITTEN IT, who holds the lease now or did a moment
		// ago: what this node knows is not all that was told.
		return fmt.Errorf("another node has written what %s was told: %w", p.id, errLost)
	}
	p.told.Version, p.dirty = kept.Version, false
	return nil
}
