package kv

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// electing is a broker that answers the first asks for a bucket with the group's having no leader.
type electing struct {
	jetstream.JetStream
	left atomic.Int32
}

func (e *electing) KeyValue(ctx context.Context, bucket string) (jetstream.KeyValue, error) {
	if e.left.Add(-1) >= 0 {
		return nil, &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
	}
	return e.JetStream.KeyValue(ctx, bucket)
}

// A NODE THAT STARTS READS WHAT THE FLEET HAS SET BEFORE IT MAKES ANYTHING, and makes nothing to read it: where no store is
// there yet nobody has set anything, which is no reason to refuse a start, and an election is waited out.
//
// Mutations: open the fleet's store in place of finding the one bucket; have a missing bucket fail; ask for it once, so that
// an election fails the start; say nothing of the copies.
func TestTheFleetsSettingsAreFoundAndNothingIsMade(t *testing.T) {
	t.Parallel()
	ctx, js := t.Context(), jsOf(embeddedNATS(t))
	var cfg FleetConfig
	fleet := openFleetOf(t, js, "settings", func(c *FleetConfig) { cfg = *c })
	streams := func() (n int) {
		for range js.StreamNames(ctx).Name() {
			n++
		}
		return n
	}
	before := streams()
	elsewhere := cfg
	elsewhere.BucketPrefix = "nobody"
	for name, where := range map[string]struct {
		cfg    FleetConfig
		copies int
	}{"no store is there": {elsewhere, 0}, "nobody has set anything": {cfg, 1}} {
		if s, copies, err := FindFleetSettings(ctx, js, where.cfg); err != nil || len(s.Settings) > 0 || copies != where.copies {
			t.Errorf("where %s it reads %s in %d copies (%v), want %d", name, s.Settings, copies, err, where.copies)
		}
	}
	const given = `{"stream":{"replicas":3}}`
	if _, ok, err := fleet.SetFleetSettings(ctx, coord.FleetSettings{Settings: json.RawMessage(given), By: "alice",
		ByKind: iam.ActorHuman, At: fleet.now()}); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	slow := &electing{JetStream: js}
	slow.left.Store(1)
	if s, _, err := FindFleetSettings(ctx, slow, cfg); err != nil || string(s.Settings) != given {
		t.Errorf("past an election it reads %s (%v), want %s", s.Settings, err, given)
	}
	if after := streams(); after != before {
		t.Errorf("%d streams came to be %d", before, after)
	}
}
