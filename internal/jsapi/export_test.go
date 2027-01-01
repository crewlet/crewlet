package jsapi

import (
	"context"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// ProvenFor is how long the end of a stream is gone by.
const ProvenFor = provenFor

// BetweenTries is the pause before a read asks again.
const BetweenTries = betweenTries

// MembersMost is how many questions go to the members for one read.
const MembersMost = membersMost

// Patient is l for a case that counts who was asked: a member's answer is waited for that long, however
// slow the box is.
func (l *Leader) Patient(wait time.Duration) *Leader {
	c := *l
	c.patience = wait
	return &c
}

// Spoken returns once a word of the leader has arrived behind all that it had sent.
func (l *Leader) Spoken(ctx context.Context) error { return l.spoken(ctx, jsprovision.ReadTerm) }

// Leads is one look of f's at who leads the stream.
func (f *Following) Leads(ctx context.Context) (Reign, error) { return f.leads(ctx) }

// FirstFrom is the first message under p's filters from sequence from on, or none.
func (l *Leader) FirstFrom(ctx context.Context, p Pass, from uint64) ([]Delivery, error) {
	p.first = from
	return l.messages(ctx, server.DeliverByStartSequence, p)
}
