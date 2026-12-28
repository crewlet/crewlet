package kv

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
)

// A NOTICE'S MARK STANDS ACROSS A CHANGE OF ITS BUCKET'S LEADER: each member in turn
// is given the lead, and through every one of them the mark reads as the later of the
// notices so far, whichever leader took them. Mutation: keep the notice written last.
func TestANoticeMarkStandsAcrossAChangeOfItsBucketsLeader(t *testing.T) {
	t.Parallel()
	c := jetstreamtest.StartCluster(t, 3, js.Config{})
	ctx := t.Context()
	at := func(minute int) fleettime.Happened {
		return fleettime.StoredHappened(time.Date(2026, 5, 4, 12, minute, 0, 0, time.UTC))
	}
	stores := make([]*FleetStore, len(c.Servers))
	for i, member := range c.Servers {
		nc, err := member.Conn()
		if err != nil {
			t.Fatalf("member %d: connect: %v", i, err)
		}
		t.Cleanup(nc.Close)
		client, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("member %d: client: %v", i, err)
		}
		if stores[i], err = OpenFleet(ctx, client, FleetConfig{
			BucketPrefix: "noticeleads", Clustered: true, Replicas: 3, Reach: InProcess,
			MaxRateWindow: time.Minute, MaxClaimTTL: 10 * time.Minute,
			LedgerRetention: 10 * time.Minute, FireRetention: 10 * time.Minute,
			FollowRetention: 10 * time.Minute, BudgetRetention: time.Minute,
			RebaseRetention: 10 * time.Minute, StatusFreshness: 10 * time.Minute,
			CustodyRetention: 10 * time.Minute,
		}); err != nil {
			t.Fatalf("member %d: OpenFleet: %v", i, err)
		}
	}
	const key = "subject"
	if err := stores[0].MarkNotice(ctx, key, at(5)); err != nil {
		t.Fatalf("the first notice's mark: %v", err)
	}
	stream, latest := bucketStream(stores[0].notices), 5
	for i, member := range c.Configs {
		body, err := json.Marshal(server.JSApiLeaderStepdownRequest{
			Placement: &server.Placement{Preferred: member.ServerName}})
		if err != nil {
			t.Fatal(err)
		}
		for streamOf(ctx, t, stores[0].js, stream).Cluster.Leader != member.ServerName {
			if err := stores[0].js.Conn().Publish("$JS.API.STREAM.LEADER.STEPDOWN."+stream, body); err != nil {
				t.Fatalf("give %s the lead: %v", member.ServerName, err)
			}
			for through, store := range stores {
				if got, ok, err := store.NoticeMark(ctx, key); err == nil && (!ok || !got.Equal(at(latest))) {
					t.Fatalf("through member %d as the lead moved the mark reads %v, %v; want %d minutes",
						through, got, ok, latest)
				}
			}
			time.Sleep(250 * time.Millisecond) //fixedwait:liveness
		}
		// ONE NOTICE LATER THAN THE MARK, AND THEN ONE EARLIER, under the new leader.
		for _, minute := range []int{latest + 1, 1} {
			if err := stores[i].MarkNotice(ctx, key, at(minute)); err != nil {
				t.Fatalf("a notice under leader %s: %v", member.ServerName, err)
			}
		}
		latest++
		for through, store := range stores {
			if got, ok, err := store.NoticeMark(ctx, key); err != nil || !ok || !got.Equal(at(latest)) {
				t.Errorf("through member %d the mark reads %v, %v (%v); want %d minutes",
					through, got, ok, err, latest)
			}
		}
	}
}

// The store the case opens is the one a sign-in reads.
var _ coord.NoticeMarks = (*FleetStore)(nil)
