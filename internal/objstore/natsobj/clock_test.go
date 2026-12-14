package natsobj_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/objstore"
)

// stampedClient is a client whose every stream info carries the timestamp
// stamp holds, where it holds one, in place of the server's: a leader whose
// clock is not this machine's.
type stampedClient struct {
	jetstream.JetStream
	stamp *atomic.Pointer[time.Time]
}

func (c stampedClient) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := c.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return stampedStream{Stream: stream, stamp: c.stamp}, nil
}

type stampedStream struct {
	jetstream.Stream
	stamp *atomic.Pointer[time.Time]
}

func (s stampedStream) CachedInfo() *jetstream.StreamInfo {
	info := *s.Stream.CachedInfo()
	if at := s.stamp.Load(); at != nil {
		info.TimeStamp = *at
	}
	return &info
}

// THE BUCKET'S CLOCK IS ITS STREAM'S: the timestamp the leader puts on the
// stream info it answers, the clock it stamps every message on, to the
// nanosecond and in UTC — never this node's. A leader answering no timestamp
// is no clock.
func TestTheBucketsClockIsItsStreamsTime(t *testing.T) {
	t.Parallel()
	stamp := &atomic.Pointer[time.Time]{}
	b := open(t, stampedClient{JetStream: memberClient(t), stamp: stamp})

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
