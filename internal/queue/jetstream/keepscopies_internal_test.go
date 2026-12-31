package jetstream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// askedCopies is a broker that refuses a stream by the number of its copies, as often as it says, and makes any other in one.
type askedCopies struct {
	jetstream.JetStream
	refuses map[int]error
	times   int // 0 for every time
	asked   []int
	made    func() // once it has made one, unless nil
}

func (a *askedCopies) CreateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	a.asked = append(a.asked, cfg.Replicas)
	if err := a.refuses[cfg.Replicas]; err != nil && (a.times == 0 || len(a.asked) <= a.times) {
		return nil, err
	}
	if cfg.Replicas = 1; a.made != nil {
		defer a.made()
	}
	return a.JetStream.CreateStream(ctx, cfg)
}

// externalBroker is a connection to a server that somebody else runs.
func externalBroker(t *testing.T, configure ...func(*server.Options)) *Coordination {
	t.Helper()
	c, err := OpenCoordination(t.Context(), Config{URL: externaltest.Start(t, queue.MaxPayloadBytes, configure...).URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// A BROKER SAYS IN HOW MANY COPIES IT KEEPS A STREAM BY WHAT IT DOES WITH AN EMPTY ONE. Where it lacks the servers for as many, or its account a
// limit, it is asked for fewer, and a server in no cluster for nothing more. ANY OTHER REFUSAL IS AN ERROR, since it says nothing about the number.
// The stream is gone whatever came of it, and so is what a killed run left.
//
// Mutations: take every refusal for too few servers; ask a server in no cluster on; tell the last refusal for that of the number asked for; leave
// what an earlier run left; leave the stream.
func TestABrokerSaysInHowManyCopiesItKeepsAStream(t *testing.T) {
	t.Parallel()
	refusal := func(code jetstream.ErrorCode) error {
		return &jetstream.APIError{ErrorCode: code, Code: 400, Description: "refused"}
	}
	tooFew, noLimit, alone, overlap := refusal(10005), refusal(10120), refusal(10074), refusal(10065)
	for name, tc := range map[string]struct {
		refuses map[int]error
		asked   []int
		want    CopiesKept
		fails   error
	}{
		"as many as it is asked for":     {asked: []int{3}, want: CopiesKept{Copies: 3}},
		"servers for fewer":              {refuses: map[int]error{3: tooFew}, asked: []int{3, 2}, want: CopiesKept{Copies: 2, More: tooFew}},
		"one of its servers has streams": {refuses: map[int]error{3: tooFew, 2: tooFew}, asked: []int{3, 2}, want: CopiesKept{Copies: 1, More: tooFew}},
		"no limit for as many":           {refuses: map[int]error{3: noLimit}, asked: []int{3, 2}, want: CopiesKept{Copies: 2, More: noLimit}},
		"nor for fewer":                  {refuses: map[int]error{3: tooFew, 2: noLimit}, asked: []int{3, 2}, want: CopiesKept{Copies: 1, More: tooFew}},
		"a server in no cluster":         {refuses: map[int]error{3: alone, 2: alone}, asked: []int{3}, want: CopiesKept{Copies: 1, More: alone, Alone: true}},
		"another refusal":                {refuses: map[int]error{3: overlap}, asked: []int{3}, fails: overlap},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := externalBroker(t)
			is := &askedCopies{JetStream: c.js, refuses: tc.refuses}
			c.js = is
			if _, err := is.JetStream.CreateStream(t.Context(), jetstream.StreamConfig{Name: CopiesTrial, MaxMsgs: 7}); err != nil {
				t.Fatal(err)
			}
			got, err := c.KeepsCopies(t.Context(), 3, 0, nil)
			if got != tc.want || !errors.Is(err, tc.fails) || (err == nil) != (tc.fails == nil) {
				t.Errorf("it says %+v, %v, want %+v, %v", got, err, tc.want, tc.fails)
			}
			if !slices.Equal(is.asked, tc.asked) {
				t.Errorf("it was asked for streams in %v copies, want %v", is.asked, tc.asked)
			}
			if _, err := is.Stream(t.Context(), CopiesTrial); !errors.Is(err, jetstream.ErrStreamNotFound) {
				t.Errorf("the stream that it was asked with: %v, want it gone", err)
			}
		})
	}
}

// SERVERS THAT ARE ABOUT TO START ARE WAITED FOR, and whoever waits hears of it once: a smaller number is asked for at once, since whichever
// servers there are had that long.
//
// Mutations: take the first refusal for the answer; wait for each number.
func TestServersThatStartAreWaitedForWithTheirCopies(t *testing.T) {
	t.Parallel()
	c := externalBroker(t)
	broker, tooFew := c.js, &jetstream.APIError{ErrorCode: 10005, Code: 400}
	is, said := &askedCopies{JetStream: broker, refuses: map[int]error{3: tooFew}, times: 2}, 0
	c.js = is
	got, err := c.KeepsCopies(t.Context(), 3, time.Minute, func() { said++ })
	if err != nil || got != (CopiesKept{Copies: 3}) || said != 1 || !slices.Equal(is.asked, []int{3, 3, 3}) {
		t.Errorf("it says %+v, %v, asked for %v and telling of the wait %d times, want three copies at the third time, and once", got, err, is.asked, said)
	}
	c.js, said = &askedCopies{JetStream: broker, refuses: map[int]error{3: tooFew, 2: tooFew}}, 0
	if got, err = c.KeepsCopies(t.Context(), 3, 300*time.Millisecond, func() { said++ }); err != nil || got.Copies != 1 || said != 1 {
		t.Errorf("where no server starts it says %+v, %v, telling of the wait %d times, want one copy, and once", got, err, said)
	}
}

// WHOEVER ASKED AND WENT AWAY LEAVES NO STREAM THERE, though the broker has made it by then.
//
// Mutation: delete it for as long as somebody waits.
func TestTheStreamThatABrokerIsAskedWithGoesWithWhoeverAsked(t *testing.T) {
	t.Parallel()
	c := externalBroker(t)
	asks, leave := context.WithCancel(t.Context())
	defer leave()
	c.js = &askedCopies{JetStream: c.js, made: leave}
	if got, err := c.KeepsCopies(asks, 3, 0, nil); err != nil || got.Copies != 3 || asks.Err() == nil {
		t.Errorf("it says %+v, %v, want three copies once whoever asked has gone (%v)", got, err, asks.Err())
	}
	if _, err := c.js.Stream(t.Context(), CopiesTrial); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("the stream that it was asked with: %v, want it gone", err)
	}
}

// A SERVER ALONE KEEPS ONE COPY, ALSO ONE THAT WAS GIVEN A CLUSTER'S NAME. What it says of itself is no answer once it is gone.
//
// Mutations: go by the name; take a lost connection for a server in no cluster.
func TestAServerAloneKeepsOneCopyWhateverItIsCalled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		called string
		says   bool
	}{"by no name": {says: true}, "by a cluster's": {called: "hub"}} {
		c := externalBroker(t, func(o *server.Options) { o.Cluster.Name = tc.called })
		if says := c.OneServer(); says != tc.says {
			t.Errorf("%s: it says %t that it is one server, want %t", name, says, tc.says)
		}
		if got, err := c.KeepsCopies(t.Context(), 3, time.Minute, nil); err != nil || got.Copies != 1 || !got.Alone || got.More == nil {
			t.Errorf("%s: it says %+v, %v, want one copy, alone, and its refusal of three", name, got, err)
		}
		if c.conn.Close(); c.OneServer() {
			t.Errorf("%s: it is one server without a connection to it", name)
		}
	}
}
