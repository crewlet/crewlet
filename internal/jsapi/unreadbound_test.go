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

	"github.com/crewlet/crewlet/internal/jsprovision"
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
		ApiPaged:    server.ApiPaged{Total: 1},
		StreamInfo:  &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage}},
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

// THE INDEX IS ASKED AGAIN WHILE ITS GROUP ELECTS, as a message is, within the one
// bound a read has: a member answers for itself then and names no leader, and every
// create asks the index before anything else. EXACT, IN A BUBBLE: a leader elected
// at 2.5 s answers the ask at 3, and with none elected the bound ends it at 5.
//
// Mutation: hand a leaderless page on ([ErrLeaderless]), and both end at once.
func TestTheIndexIsAskedAgainWhileItsGroupElects(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	for name, c := range map[string]struct {
		elected, took time.Duration
		named         bool
	}{
		"a leader in time": {elected: 2500 * time.Millisecond, took: 3 * jsprovision.ReAsk, named: true},
		"none in time":     {elected: time.Minute, took: bound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				leader := &Leader{stream: "LOG", info: "info", timeout: bound, paged: new(atomic.Int64),
					conn: requests(func(context.Context, string) (*nats.Msg, error) {
						cluster := &server.ClusterInfo{Name: "fleet"}
						if time.Since(start) >= c.elected {
							cluster.Leader = "member"
						}
						data, err := json.Marshal(server.JSApiStreamInfoResponse{ApiPaged: server.ApiPaged{Total: 1},
							StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage}, Cluster: cluster}})
						return &nats.Msg{Data: data}, err
					})}
				named, err := leader.Names(t.Context(), "log.a")
				if took := time.Since(start); took != c.took || named != c.named ||
					errors.Is(err, context.DeadlineExceeded) == c.named {
					t.Errorf("the index named it %v after %v, %v; want %v after %v", named, took, err, c.named, c.took)
				}
			})
		})
	}
}
