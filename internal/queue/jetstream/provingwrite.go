package jetstream

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// A WRITE THE FLEET ACKNOWLEDGES PROVES THE LINK IT CROSSED, whatever the probe hears: most copies
// of its stream have it, so the brokers this node reaches reach each other. The probe alone can't
// tell a member cut off from its peers, which this gate is for (ADR-0173), from a fleet in which one
// member no longer writes its list of streams: that one answers everybody's probe "not available"
// while every stream goes on. A member cut off gets no acknowledgement, so there the gate still falls.
//
// Only the link it crossed: a leaf's two links land on members of their own.

// proving is a client whose acknowledged writes prove links.
type proving struct {
	jetstream.JetStream
	links func() []*dataPath
}

// PublishMsg is the client's own, and an acknowledgement proves the links it began on.
func (p proving) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	proved := provedBy(p.links())
	ack, err := p.JetStream.PublishMsg(ctx, msg, opts...)
	proved(err)
	return ack, err
}

// provedBy is what a write that begins now tells once it ends: acknowledged, it proves each of links,
// unless that one's proof was started anew meanwhile, its link another by then.
func provedBy(links []*dataPath) func(error) {
	began := make([]uint64, len(links))
	for i, d := range links {
		began[i] = d.proof()
	}
	return func(err error) {
		if err != nil {
			return
		}
		for i, d := range links {
			d.answer(began[i], nil)
		}
	}
}

// DataWrites is js, a client of this queue's own connection, with each write acknowledged through it
// proving the data path.
func (q *Queue) DataWrites(js jetstream.JetStream) jetstream.JetStream {
	return proving{js, q.dataLinks}
}

// LeaseWrites is js, a client of the lease connection ([Queue.DialLeases]), with each write
// acknowledged through it proving the lease link; on a member the data path too, since both
// connections end in this process's own server.
func (q *Queue) LeaseWrites(js jetstream.JetStream) jetstream.JetStream {
	return proving{js, func() []*dataPath {
		q.mu.Lock()
		defer q.mu.Unlock()
		links := []*dataPath{q.leasePath}
		if q.embedded != nil && !q.embedded.leaf {
			links = append(links, q.path)
		}
		return started(links)
	}}
}

// dataLinks is the data path, once its probe has started.
func (q *Queue) dataLinks() []*dataPath {
	q.mu.Lock()
	defer q.mu.Unlock()
	return started([]*dataPath{q.path})
}

// started is those of links whose probe has started.
func started(links []*dataPath) []*dataPath {
	var is []*dataPath
	for _, d := range links {
		if d != nil {
			is = append(is, d)
		}
	}
	return is
}
