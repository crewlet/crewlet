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

// AN INFO IS ASKED AGAIN WHILE ITS GROUP ELECTS, as a message is, within the one
// bound a read has: a member answers for itself then and names no leader, from a copy
// that names nothing here. EXACT, IN A BUBBLE: a leader elected at 2.5 s answers the
// ask at 3, and with none elected the bound ends the read at 5, as the election it is.
//
// Mutation: read the info once the asking is over ([Leader.answerTo]), and all end at once.
func TestAnInfoIsAskedAgainWhileItsGroupElects(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	for read, answers := range map[string]func(context.Context, *Leader) (bool, error){
		"what the index names": func(ctx context.Context, l *Leader) (bool, error) { return l.Names(ctx, "log.a") },
		"a listing": func(ctx context.Context, l *Leader) (named bool, err error) {
			err = l.Subjects(ctx, "log.>", func(page map[string]uint64) error {
				named = page["log.a"] == 1
				return nil
			})
			return named, err
		},
		"a count": func(ctx context.Context, l *Leader) (bool, error) {
			held, _, err := l.SubjectCount(ctx, "log.>")
			return held == 1, err
		},
		"who leads": func(ctx context.Context, l *Leader) (bool, error) {
			name, _, err := l.Leading(ctx)
			return name == "member", err
		},
	} {
		for name, c := range map[string]struct {
			elected, took time.Duration
			answered      bool
		}{
			"a leader in time": {elected: 2500 * time.Millisecond, took: 3 * jsprovision.ReAsk, answered: true},
			"none in time":     {elected: time.Minute, took: bound},
		} {
			t.Run(read+"/"+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					leader := &Leader{stream: "LOG", info: "info", timeout: bound, paged: new(atomic.Int64),
						conn: requests(func(context.Context, string) (*nats.Msg, error) {
							return infoOf(t, time.Since(start) >= c.elected), nil
						})}
					answered, err := answers(t.Context(), leader)
					if took := time.Since(start); took != c.took || answered != c.answered ||
						errors.Is(err, ErrLeaderless) == c.answered || jsprovision.Leaderless(err) == c.answered {
						t.Errorf("it answered %v after %v, %v; want %v after %v", answered, took, err, c.answered, c.took)
					}
				})
			})
		}
	}
}

// infoOf is the info of a stream that holds a message on log.a, by its leader where it
// has one, and otherwise by a member whose own copy holds nothing yet.
func infoOf(t *testing.T, led bool) *nats.Msg {
	t.Helper()
	info := server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{
		Config: server.StreamConfig{Storage: server.FileStorage}, Cluster: &server.ClusterInfo{Name: "fleet"}}}
	if led {
		info.Total, info.State.Subjects = 1, map[string]uint64{"log.a": 1}
		info.Cluster.Leader = "member"
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Error(err)
	}
	return &nats.Msg{Data: data}
}

// A PAGE THAT REACHED NO LEADER SAYS NOTHING OF HOW LONG ONE TAKES, whether its group
// had none or nobody was there: the page after it is given the read term, so a request
// a member drops is asked again two seconds on. EXACT, IN A BUBBLE.
//
// Mutations: count either as a page's time ([Leader.outlasted]), and the dropped
// request is waited for until the bound ends the read.
func TestAPageThatReachedNoLeaderTeachesNoneItsTerm(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(context.Context, *Leader) error{
		"a listing": func(ctx context.Context, l *Leader) error {
			return l.Subjects(ctx, "log.>", func(map[string]uint64) error { return nil })
		},
		"a count": func(ctx context.Context, l *Leader) error {
			_, _, err := l.SubjectCount(ctx, "log.>")
			return err
		},
	} {
		for met, unled := range map[string]func(*testing.T) (*nats.Msg, error){
			"an election":  func(t *testing.T) (*nats.Msg, error) { return infoOf(t, false), nil },
			"nobody there": func(*testing.T) (*nats.Msg, error) { return nil, nats.ErrNoResponders },
		} {
			t.Run(name+"/"+met, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var led, dropped atomic.Bool
					leader := &Leader{stream: "LOG", info: "info", timeout: 5 * time.Second, paged: new(atomic.Int64),
						conn: requests(func(ctx context.Context, _ string) (*nats.Msg, error) {
							switch {
							case !led.Load():
								return unled(t)
							case dropped.CompareAndSwap(false, true):
								<-ctx.Done()
								return nil, ctx.Err()
							}
							return infoOf(t, true), nil
						})}
					start := time.Now()
					if err := read(t.Context(), leader); err == nil || time.Since(start) != leader.timeout {
						t.Fatalf("a read that reached no leader = %v after %v, want an error at its bound", err, time.Since(start))
					}
					led.Store(true)
					start = time.Now()
					err := read(t.Context(), leader)
					if took, want := time.Since(start), jsprovision.ReadTerm+jsprovision.ReAsk; err != nil || took != want {
						t.Errorf("the read after it took %v, %v; want %v, the one more request a dropped one costs", took, err, want)
					}
				})
			})
		}
	}
}
