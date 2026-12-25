package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// answering is a client that answers the requests put on it itself, as a
// test's fake does ([Meta]'s seam). It answers none here: the case reads only
// where a listing would put them.
type answering struct {
	jetstream.JetStream
}

func (*answering) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return nil, nats.ErrNoResponders
}

// THE ENGINE'S CLIENTS ARE LISTED THROUGH THEIR CONNECTIONS, and only a
// client that answers requests itself is listed through the client.
//
// A Meta puts its pages on the client it is built over where the client
// answers requests itself (a test's fake, in a synctest bubble), else on the
// client's connection. Every client [API.Client] builds is the library's and
// answers none: a release giving it a RequestWithContext would turn every
// listing onto that method unannounced, and this case shows it.
//
// Mutation: put the pages on the connection whatever the client, and a fake's
// never reach the fake; anywhere but the connection, and the engine's never
// reach the broker.
func TestTheEnginesClientsAreListedThroughTheirConnections(t *testing.T) {
	t.Parallel()
	nc := new(nats.Conn)
	for _, api := range []API{Embedded(), Account()} {
		js, err := api.Client(nc)
		if err != nil {
			t.Fatalf("the %v client: %v", api, err)
		}
		m, err := NewMeta(js)
		if err != nil {
			t.Fatalf("a listing over the %v client: %v", api, err)
		}
		if m.conn != requester(nc) {
			t.Errorf("a listing over the %v client puts its pages on %T %p, want the client's "+
				"own connection, %p", api, m.conn, m.conn, nc)
		}

		fake := &answering{JetStream: js}
		if m, err = NewMeta(fake); err != nil {
			t.Fatalf("a listing over a fake of the %v client: %v", api, err)
		}
		if m.conn != requester(fake) {
			t.Errorf("a listing over a fake of the %v client that answers requests itself puts "+
				"its pages on %T, want the fake", api, m.conn)
		}
	}
}

// leaders is a client whose streams' own leaders answer: refusals by stream, and a stream
// with neither a refusal nor silence as led.
type leaders struct {
	jetstream.JetStream
	refused map[string]*server.ApiError
	silent  map[string]bool
	asked   atomic.Int32
}

func (l *leaders) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	l.asked.Add(1)
	name := subject[strings.LastIndex(subject, ".")+1:]
	want, err := Embedded().Subject(fmt.Sprintf(server.JSApiStreamInfoT, name))
	if err != nil {
		return nil, err
	}
	if subject != want {
		return nil, fmt.Errorf("asked on %s, want only the streams' own leaders asked", subject)
	}
	if l.silent[name] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	said := server.JSApiStreamInfoResponse{ApiResponse: server.ApiResponse{Error: l.refused[name]}}
	if said.Error == nil {
		said.StreamInfo = &server.StreamInfo{Config: server.StreamConfig{Name: name, Replicas: 3, Storage: server.FileStorage}, Cluster: &server.ClusterInfo{Leader: "node-b"}}
	}
	body, err := json.Marshal(said)
	return &nats.Msg{Data: body}, err
}

// EACH STREAM IS ASKED OF ITS OWN LEADER, never through the metadata leader, which a member
// whose list of streams stopped knows none of. One that nobody leads or answers for is told of
// as that, the first at once: that member asks for every stream it holds, and an election waited
// out for each would hold up what it asks for. One that is gone isn't told of.
//
// Mutation: ask for a listing; wait an election out; leave out a stream nobody answers for, or
// fail on it; tell of one that is gone; or take any other refusal for an answer.
func TestNamedStreamsAreAskedOfTheirOwnLeaders(t *testing.T) {
	t.Parallel()
	js, err := Embedded().Client(new(nats.Conn))
	if err != nil {
		t.Fatal(err)
	}
	led := func(name string) Stream { return Stream{Name: name, Replicas: 3, Leader: "node-b"} }
	for name, c := range map[string]struct {
		refused map[string]*server.ApiError
		silent  map[string]bool
		want    []Stream
		within  time.Duration
		fails   bool
	}{
		"all led":   {want: []Stream{led("B"), led("A")}},
		"one gone":  {refused: map[string]*server.ApiError{"A": server.NewJSStreamNotFoundError()}, want: []Stream{led("B")}},
		"one unled": {refused: map[string]*server.ApiError{"B": server.NewJSClusterNotAvailError()}, want: []Stream{{Name: "B", Unanswered: true}, led("A")}},
		"one offline": {refused: map[string]*server.ApiError{"A": server.NewJSStreamOfflineReasonError(errors.New("made by a newer server"))},
			want: []Stream{led("B"), {Name: "A", Unanswered: true}}},
		"one silent": {silent: map[string]bool{"B": true}, want: []Stream{{Name: "B", Unanswered: true}, led("A")}, within: js.Options().DefaultTimeout},
		"refused":    {refused: map[string]*server.ApiError{"A": server.NewJSBadRequestError()}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fake := &leaders{JetStream: js, refused: c.refused, silent: c.silent}
				m, err := NewMeta(fake)
				if err != nil {
					t.Fatal(err)
				}
				var got []Stream
				began := time.Now()
				err = m.StreamsNamed(t.Context(), []string{"B", "A"}, func(s Stream) error {
					got = append(got, s)
					return nil
				})
				if (err != nil) != c.fails || !reflect.DeepEqual(got, c.want) {
					t.Errorf("told of %+v (%v), want %+v", got, err, c.want)
				}
				if took := time.Since(began); took != c.within {
					t.Errorf("told after %v, want %v", took, c.within)
				}
				if asked := fake.asked.Load(); c.silent == nil && asked != 2 {
					t.Errorf("asked %d times, want each stream once", asked)
				}
			})
		})
	}
	// Nobody waits for an answer any more.
	ctx, stop := context.WithCancel(t.Context())
	stop()
	m, err := NewMeta(&leaders{JetStream: js, silent: map[string]bool{"A": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StreamsNamed(ctx, []string{"A"}, func(Stream) error { return nil }); err == nil || jsprovision.Unanswered(ctx, err) {
		t.Errorf("a reading given up ends with %v, want it said", err)
	}
}
