package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// requests is a connection whose every request it answers itself, by subject.
type requests func(ctx context.Context, subject string) (*nats.Msg, error)

func (r requests) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	return r(ctx, subject)
}

// A READ THAT ASKS ITS SECOND QUESTION WAITS NO LONGER THAN ONE THAT NEED NOT. A
// boot's and a duty's reads carry no deadline, and what they may wait is counted at
// one request's bound a read. EXACT, IN A BUBBLE: every request is answered at
// 1.5 s, so the two rounds of a read are over at 6 s and its bound is 5.
//
// Mutation: give each question a bound of its own ([Leader.within]), and every read
// here ends at 6 s or later.
func TestAReadAndItsSecondQuestionShareOneBound(t *testing.T) {
	t.Parallel()
	const bound, slow = 5 * time.Second, 1500 * time.Millisecond
	reply := func(v any) []byte {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	none := reply(server.JSApiMsgGetResponse{ApiResponse: server.ApiResponse{
		Type: server.JSApiMsgGetResponseType, Error: server.NewJSNoMessageFoundError()}})
	named := reply(server.JSApiStreamInfoResponse{
		ApiResponse: server.ApiResponse{Type: server.JSApiStreamInfoResponseType},
		StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage},
			State: server.StreamState{Subjects: map[string]uint64{"log.a": 1}}},
	})
	for name, read := range map[string]func(context.Context, *Leader) (Message, error){
		"Last":        func(ctx context.Context, l *Leader) (Message, error) { return l.Last(ctx, "log.a") },
		"LastIfNamed": func(ctx context.Context, l *Leader) (Message, error) { return l.LastIfNamed(ctx, "log.a") },
		"First":       func(ctx context.Context, l *Leader) (Message, error) { return l.First(ctx, "log.a") },
		"Next":        func(ctx context.Context, l *Leader) (Message, error) { return l.Next(ctx, "log.a", 1) },
		"At":          func(ctx context.Context, l *Leader) (Message, error) { return l.At(ctx, "log.a", 1) },
		"Since":       func(ctx context.Context, l *Leader) (Message, error) { return l.Since(ctx, time.Unix(1, 0)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				leader := &Leader{stream: "LOG", msgGet: "get", info: "info", timeout: bound, paged: new(atomic.Int64),
					conn: requests(func(ctx context.Context, subject string) (*nats.Msg, error) {
						answered := time.NewTimer(slow)
						defer answered.Stop()
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-answered.C:
						}
						if subject == "info" {
							return &nats.Msg{Data: named}, nil
						}
						return &nats.Msg{Data: none}, nil
					})}
				start := time.Now()
				msg, err := read(t.Context(), leader)
				if took := time.Since(start); took != bound || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the read ended after %v with %q, %v; want its deadline at %v", took, msg.Data, err, bound)
				}
			})
		})
	}
}
