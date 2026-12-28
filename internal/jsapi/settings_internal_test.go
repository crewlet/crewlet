package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// WHAT A STREAM IS SET TO IS ITS LEADER'S WORD, AND WHERE IT HAS NONE A MEMBER'S, taken before
// the question is asked a second time: a start asks it of every stream, and waited for a leader that
// two members away keep from being elected, a node never got through. A stream that isn't there is
// not there, whoever said something of it before; and refusals alone say nothing.
//
// Mutations: in [settings] take the member's word at once, or not at all, or before the answer that
// the stream isn't there; have [settingsIn] leave out who leads.
func TestWhatAStreamIsSetToIsAMembersWordOnlyWhereNobodyLeads(t *testing.T) {
	t.Parallel()
	info := func(leader string, copies int) any {
		return server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{Created: time.Unix(int64(copies), 0).UTC(),
			Config: server.StreamConfig{Name: "LOG", Replicas: copies, Storage: server.FileStorage}, State: server.StreamState{LastSeq: 9},
			Cluster: &server.ClusterInfo{Leader: leader}}}
	}
	refusal := server.ApiResponse{Error: server.NewJSClusterNotAvailError()}
	absent := server.ApiResponse{Error: server.NewJSStreamNotFoundError()}
	for _, tc := range []struct {
		name   string
		first  any   // the first answer to the question
		all    []any // every member's, where each comes back
		leader string
		copies int
		err    error
	}{
		{"the leader's at once", info("a", 3), nil, "a", 3, nil},
		{"a member's, then the leader's", info("", 1), []any{info("", 1), info("a", 3)}, "a", 3, nil},
		{"a refusal, then the leader's", refusal, []any{refusal, info("a", 3)}, "a", 3, nil},
		{"a member's, and nobody leads", info("", 1), []any{info("", 1), refusal}, "", 1, nil},
		{"a refusal, then a member's, and nobody leads", refusal, []any{refusal, info("", 1)}, "", 1, nil},
		{"a member's, of a stream that is gone", info("", 1), []any{info("", 1), absent}, "", 0, jetstream.ErrStreamNotFound},
		{"refusals alone", refusal, []any{refusal, refusal}, "", 0, ClientError(server.NewJSClusterNotAvailError())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nc := nobodys(t)
			var asked atomic.Int32
			answers := func(subject string, give []any, count *atomic.Int32) {
				if _, err := nc.Subscribe(subject, func(m *nats.Msg) {
					count.Add(1)
					for _, answer := range give {
						body, err := json.Marshal(answer)
						if err := errors.Join(err, m.Respond(body)); err != nil {
							t.Errorf("answer on %s: %v", m.Subject, err)
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			answers("$JS."+Domain+".API.STREAM.INFO.LOG", []any{tc.first}, &asked)
			answers(everyAnswer+"STREAM.INFO.LOG", tc.all, new(atomic.Int32))
			js, err := Embedded().Client(nc)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := t.Context(), context.CancelFunc(func() {})
			if tc.err != nil {
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second) // refusals are waited past until it ends
			}
			defer cancel()
			waits := wordFor
			if tc.leader != "" {
				// ITS WORD COMES HOWEVER BUSY THIS MACHINE IS: here it counts that it goes first.
				waits = func(time.Duration) time.Duration { return time.Minute }
			}
			got, err := settings(ctx, jsprovision.Clustered(true).Timing(), js, "LOG", waits, readSettings)
			if !errors.Is(err, tc.err) || got.Leader != tc.leader || got.Config.Replicas != tc.copies ||
				tc.err == nil && !got.Created.Equal(time.Unix(int64(tc.copies), 0)) {
				t.Errorf("the stream is set to %+v, %v; want %q's word of %d copies, %v", got, err, tc.leader, tc.copies, tc.err)
			}
			if n := asked.Load(); tc.err == nil && n != 1 {
				t.Errorf("asked %d times, want once: whoever answers says it in time", n)
			}
		})
	}
}

// A MEMBER'S WORD IS HELD FOR THE LEADER'S to come as far as the member's came, and for no
// election.
//
// Mutation: hold it for one round trip, or without an end.
func TestAMembersWordWaitsForOneThatIsOnItsWay(t *testing.T) {
	t.Parallel()
	got := make([]time.Duration, 0, 3)
	for _, took := range []time.Duration{time.Millisecond, 300 * time.Millisecond, time.Minute} {
		got = append(got, wordFor(took))
	}
	if want := []time.Duration{25 * time.Millisecond, 600 * time.Millisecond, jsprovision.ReadTerm}; !slices.Equal(got, want) {
		t.Errorf("the leader has %v to answer in, want %v", got, want)
	}
}
