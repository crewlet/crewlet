package jsapi_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// WHAT FOLLOWS A SEQUENCE IS ONE REQUEST, "nothing" too: a listing asks it every time,
// and confirming "nothing" would read the newest message whole, of any size and across
// links ([jsapi.Leader.Next]).
//
// Mutation: answer [jsapi.Leader.Past] by Next, and "nothing" costs more requests.
func TestWhatFollowsASequenceIsAskedOnce(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	// log.a is at 1 already.
	for _, subject := range []string{"log.b", "log.a", "log.b"} {
		if _, err := js.Publish(t.Context(), subject, []byte("held")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	asked := make([]*nats.Subscription, 0, 2)
	for _, api := range []string{server.JSApiMsgGetT, server.JSApiStreamInfoT} {
		sub, err := js.Conn().SubscribeSync(fmt.Sprintf(api, "LOG"))
		if err != nil {
			t.Fatal(err)
		}
		asked = append(asked, sub)
	}
	for i, tc := range []struct {
		subject string
		seq     uint64
		want    uint64 // 0 is nothing
	}{
		{"log.a", 0, 1}, {"log.a", 1, 3}, {"log.a", 3, 0}, {"log.*", 3, 4}, {"log.*", 4, 0}, {"log.never", 0, 0},
	} {
		msg, err := leader.Past(context.Background(), tc.subject, tc.seq)
		if none := errors.Is(err, jsapi.ErrNoMessage); none != (tc.want == 0) || (err != nil && !none) || msg.Sequence != tc.want {
			t.Errorf("past %d on %s = %d, %v; want %d", tc.seq, tc.subject, msg.Sequence, err, tc.want)
		}
		if err := js.Conn().Flush(); err != nil {
			t.Fatal(err)
		}
		requests := 0
		for _, sub := range asked {
			n, _, err := sub.Pending()
			if err != nil {
				t.Fatal(err)
			}
			requests += n
		}
		if requests != i+1 {
			t.Fatalf("past %d on %s took request %d of the leader, want %d: one each", tc.seq, tc.subject, requests, i+1)
		}
	}
}
