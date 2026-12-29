package natsobj_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/objstore"
)

// statedClient is a client that is asked for the stream's info by asked, and has
// states change what its leader stated, each where it is set. A page of the
// stream's subjects goes by untouched.
type statedClient struct {
	jetstream.JetStream
	asked  func(context.Context) error
	states func(*jetstream.StreamInfo)
}

func (c *statedClient) RequestWithContext(ctx context.Context, subject string, req []byte) (*nats.Msg, error) {
	info := len(req) == 0 && strings.Contains(subject, ".STREAM.INFO.")
	if info && c.asked != nil {
		if err := c.asked(ctx); err != nil {
			return nil, err
		}
	}
	reply, err := c.Conn().RequestWithContext(ctx, subject, req)
	if err != nil || !info || c.states == nil {
		return reply, err
	}
	var said jetstream.StreamInfo
	if err := json.Unmarshal(reply.Data, &said); err != nil {
		return nil, err
	}
	if said.Created.IsZero() {
		return reply, nil // An error, as "no such stream" is before the bucket is made.
	}
	c.states(&said)
	reply.Data, err = json.Marshal(said)
	return reply, err
}

// THE BUCKET'S CLOCK IS ITS STREAM'S: the timestamp the leader puts on the
// stream info it answers, the clock it stamps every message on, to the
// nanosecond and in UTC — never this node's. A leader answering no timestamp
// is no clock.
func TestTheBucketsClockIsItsStreamsTime(t *testing.T) {
	t.Parallel()
	stamp := &atomic.Pointer[time.Time]{}
	b := open(t, &statedClient{JetStream: memberClient(t), states: func(info *jetstream.StreamInfo) {
		if at := stamp.Load(); at != nil {
			info.TimeStamp = *at
		}
	}})

	leader := time.Date(2031, 3, 4, 5, 6, 7, 891011, time.FixedZone("leader", 2*3600))
	stamp.Store(&leader)
	got, err := b.Clock(t.Context())
	if err != nil || !got.Equal(leader) || got.Location() != time.UTC {
		t.Fatalf("Clock = %v, %v; want the stream's %v, in UTC", got, err, leader.UTC())
	}

	stamp.Store(&time.Time{})
	if got, err := b.Clock(t.Context()); !errors.Is(err, objstore.ErrNoClock) {
		t.Fatalf("Clock of a stream info with no timestamp = %v, %v; want ErrNoClock", got, err)
	}
}
