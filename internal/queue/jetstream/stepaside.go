package jetstream

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A MEMBER WHOSE LIST OF STREAMS STOPPED STEPS ASIDE. nats-server goes on answering for it then, and
// answers nearly every request in the cluster with "no leader", ahead of the member that could
// serve it (server/jetstream_cluster.go, isLeaderless, v2.15.4). So where the others go on without it
// (internal/brokerleave) the member switches its own streams off, as the server does by itself on
// a full disk, and its engine runs on as the others' client. Its files stay.
//
// ONLY A NEW PROCESS BRINGS IT BACK. The start tries the volume ([takeStore]) and looks for copies
// that came out short, and neither is done by switching the streams on again. And a volume that
// works for a minute would have the member come and go.

// stepEvery is the time between two looks at the list: more than the five seconds that
// [stoppedwrites.Watch] keeps a reading, so that two looks are two readings. With the four that the
// others have to answer a member is aside within about 20 s, and its agents keep their seats for 45.
const stepEvery = 6 * time.Second

// StepAside is how a member that no longer writes its list of streams stands.
type StepAside struct {
	// Off is whether it has switched its streams off, so that the others go on without it. A
	// broker whose server did so by itself, on a full disk, never stepped aside.
	Off bool
	// Kept is what keeps it otherwise, in a sentence's words. Empty while nobody was asked yet.
	Kept string
}

// stepper is one member's part in it.
type stepper struct {
	e      *embeddedServer
	system *nats.Conn
	member *brokerleave.Member
	stop   context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	stood StepAside
	// told is the kind of what stood says, as it was last logged.
	told string
}

// watchList has the member answer those that want to leave, and look after its own list.
func (e *embeddedServer) watchList(ctx context.Context) error {
	if e.copies == nil {
		return nil // A leaf, or a member with no others.
	}
	system, err := e.auth.system.connect(e.ns)
	if err != nil {
		return fmt.Errorf("jetstream: connect to tell the other members where this one stands: %w", err)
	}
	a := &stepper{e: e, system: system, done: make(chan struct{})}
	if a.member, err = brokerleave.Join(brokerleave.System{Conn: system}, e.ns.Name(), e.ns.Node(), a.own); err != nil {
		system.Close()
		return fmt.Errorf("jetstream: %w", err)
	}
	running, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stop = stop
	e.steps = a
	go func() {
		defer close(a.done)
		stepsAside(running, func() time.Duration { return brokerleave.Pause(rand.N[time.Duration]) }, a.stopped, a.goes)
	}()
	return nil
}

// close ends it, and tells whether the member had stepped aside. Nil is one that has nobody to leave.
func (a *stepper) close() (off bool) {
	if a == nil {
		return false
	}
	a.member.Goes()
	a.stop()
	<-a.done
	a.member.Close()
	a.system.Close()
	return a.stood.Off
}

// own is what this member says of its copies, read now.
func (a *stepper) own() brokerleave.Own {
	out := brokerleave.Own{List: brokerleave.ListBehind}
	info, err := a.e.ns.Jsz(&server.JSzOptions{})
	switch {
	case err != nil:
		return out
	case info.Disabled:
		out.List = brokerleave.ListOff
		return out
	case info.Meta == nil:
		return out
	}
	if group := metaGroupOf(info.Meta, a.e.ns.Name(), a.e.ns.Node()); group.Counts(a.e.ns.Node()) {
		out.Voters = len(group.Peers)
	}
	health := a.e.ns.Healthz(&server.HealthzOptions{JSMetaOnly: true})
	list, unwritten := a.stops()
	switch {
	case list:
		out.List = brokerleave.ListStopped
	case health.Error == "" && health.Status == "ok":
		out.List = brokerleave.ListLevel
	}
	for stream := range unwritten {
		out.Stopped = append(out.Stopped, stream)
	}
	return out
}

// stops is whether this member's list of streams stopped, and which streams it no longer writes.
func (a *stepper) stops() (list bool, streams map[string]bool) {
	streams = map[string]bool{}
	for _, stop := range a.e.stopped.Stops() {
		switch stop.Scope {
		case stoppedwrites.Metadata:
			list = true
		case stoppedwrites.Stream:
			streams[stop.Stream] = true
		case stoppedwrites.Broker, stoppedwrites.Consumer: // Off already; and its stream's copy is written.
		}
	}
	return list, streams
}

// off is whether this member's streams are switched off, whoever did it: [stepper.goes], or
// nats-server itself on a full disk. One that is still starting can't report its group, and isn't off.
func (a *stepper) off() bool { return !a.e.ns.JetStreamEnabled() }

// need is what has to go on without this member.
func (a *stepper) need(ctx context.Context, broken bool) (brokerleave.Need, error) {
	voters, err := a.voters()
	need := brokerleave.Need{Broken: broken, Voters: voters}
	if err != nil {
		return need, err
	}
	_, unwritten := a.stops()
	need.Streams, err = a.e.copies.Held(ctx, unwritten, broken)
	return need, err
}

// voters is the others in the list's group, each one's name by its peer id.
func (a *stepper) voters() (map[string]string, error) {
	info, err := a.e.ns.Jsz(&server.JSzOptions{})
	switch {
	case err != nil:
		return nil, fmt.Errorf("jetstream: read the metadata group: %w", err)
	case info.Disabled || info.Meta == nil:
		return nil, ErrMetaGroupDown
	}
	others := map[string]string{}
	for _, p := range metaGroupOf(info.Meta, a.e.ns.Name(), a.e.ns.Node()).Peers {
		if p.Peer != a.e.ns.Node() {
			others[p.Peer] = p.Name
		}
	}
	return others, nil
}

// stopped is whether this member's list stopped. Of one that is written there is nothing to say.
func (a *stepper) stopped() bool {
	list, _ := a.stops()
	if !list {
		a.says(StepAside{}, "")
	}
	return list
}

// stepsAside has a member go once two looks in a row found its list stopped and the others go on
// without it. pause is the time until it asks them again.
func stepsAside(ctx context.Context, pause func() time.Duration, stopped func() bool, goes func(context.Context) bool) {
	next := time.NewTimer(stepEvery)
	defer next.Stop()
	for stood := 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		}
		wait := stepEvery
		if !stopped() {
			stood = 0
		} else if stood++; stood >= 2 {
			if goes(ctx) {
				return
			}
			wait = pause()
		}
		next.Reset(wait)
	}
}

// goes asks the others, and switches this member's streams off where they go on without it.
func (a *stepper) goes(ctx context.Context) bool {
	need, err := a.need(ctx, true)
	var leave *brokerleave.Leave
	if err == nil {
		leave, err = a.member.Ask(ctx, need)
	}
	log := logging.Get("queue.jetstream")
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		why, kind := "the others couldn't be asked", "unasked"
		if no, kept := errors.AsType[*brokerleave.NotSpared](err); kept {
			why, kind = no.Why(), no.Kind()
		}
		if a.says(StepAside{Kept: why}, kind) {
			log.ErrorContext(ctx, "broker_member_stays", "why", why, "error", err,
				"detail", "this node's broker no longer writes its list of streams, and refuses nearly every request about "+
					"streams and consumers in the fleet for it. It would switch its streams off, but the others can't "+
					"go on without its copies. Asked again every few seconds")
		}
		return false
	}
	// BEFORE THE SWITCH, which ends what the list of copies for the next start is read from.
	listed := a.e.copies.LeaveList()
	if err = a.e.ns.ShutdownJetStream(); err != nil {
		leave.Back()
		a.says(StepAside{Kept: "its streams couldn't be switched off"}, "switch")
		log.ErrorContext(ctx, "broker_member_switch_off_failed", "error", err)
		return false
	}
	a.says(StepAside{Off: true}, "off")
	if err = listed(); err != nil {
		log.WarnContext(ctx, "stream_blocks_unlisted", "error", err,
			"detail", "the next start can't tell whether files of this member's streams went missing while it was off")
	}
	log.ErrorContext(ctx, "broker_member_stepped_aside", "store_dir", a.e.storeDir,
		"detail", "this node's broker could no longer write its list of streams, so it switched its streams off, and the "+
			"others serve the fleet. This node runs on as their client. Mend the volume, then restart the node: "+
			"until then the fleet has one copy fewer")
	return true
}

// says keeps how this member stands, and reports whether its kind is news: a count or a name in the
// words changes from one asking to the next.
func (a *stepper) says(is StepAside, kind string) (news bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	news = a.told != kind
	a.stood, a.told = is, kind
	return news
}

// SteppedAside is how this node's embedded broker stands since its list of streams stopped; the zero
// value while it is written, and on a node with no copies of its own.
func (q *Queue) SteppedAside() StepAside {
	if q.embedded == nil || q.embedded.steps == nil {
		return StepAside{}
	}
	a := q.embedded.steps
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stood
}

// LeaveCluster asks the other members, as this node is about to go down, whether its member may go on
// terms, and has them count it as gone from then on. A [*brokerleave.NotSpared] says who keeps it.
// Where nobody could take over whoever goes, with fewer than three members or copies, there is
// nothing to ask (a list that stopped before the fleet grew counts too few, and its member isn't
// held either); and none has a copy to lose where this one's streams are off already: only its
// restart brings those back. back is for a node that stays after all.
func (q *Queue) LeaveCluster(ctx context.Context, terms brokerleave.Terms) (back func(), err error) {
	if q.embedded == nil || q.embedded.steps == nil {
		return func() {}, nil
	}
	a := q.embedded.steps
	if terms == brokerleave.Unasked || a.off() {
		return a.member.Goes().Back, nil
	}
	list, _ := a.stops()
	var need brokerleave.Need
	if terms == brokerleave.Alone {
		need = brokerleave.Need{Broken: list, Alone: true}
		need.Voters, err = a.voters()
	} else {
		need, err = a.need(ctx, list)
	}
	if err != nil {
		return nil, err
	}
	need.Streams = slices.DeleteFunc(need.Streams, func(s brokerleave.Stream) bool { return s.Copies < 3 })
	if len(need.Voters) < 2 {
		return a.member.Goes().Back, nil
	}
	leave, err := a.member.Ask(ctx, need)
	if err != nil {
		return nil, err
	}
	return leave.Back, nil
}
