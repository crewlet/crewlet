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

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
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
			answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LOG", func() []any { asked.Add(1); return []any{tc.first} })
			answers(t, nc, everyAnswer+"STREAM.INFO.LOG", func() []any { return tc.all })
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
			if tc.leader != "" || tc.err != nil {
				// THE ANSWER COMES HOWEVER BUSY THIS MACHINE IS: here it counts that it goes first.
				waits = func(time.Duration) time.Duration { return time.Minute }
			}
			got, err := settings(ctx, jsprovision.Clustered(true).Timing(), js, "LOG", waits, existing)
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

// answers has nc answer every request on subject with all that give says.
func answers(t *testing.T, nc *nats.Conn, subject string, give func() []any) {
	t.Helper()
	jsapitest.Handle(t, nc, subject, func(m *nats.Msg) {
		for _, answer := range give() {
			body, err := json.Marshal(answer)
			if err := errors.Join(err, m.Respond(body)); err != nil {
				t.Errorf("answer on %s: %v", m.Subject, err)
			}
		}
	})
}

// AN ANSWER GOES BEFORE A MEMBER'S WORD, also one that comes just as the member's time is over: that
// word stands for an asking that was called off then, and for a stream nobody leads. Of a stream that
// was just made it goes before the answer that it isn't there.
//
// Mutations: in [settings] take the member's word whatever the asking ended in once its time is over;
// have [justMade] take it only where nobody leads.
func TestAnAnswerGoesBeforeAMembersWordAlsoAsItsTimeEnds(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	js, err := Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LOG", func() []any { return []any{setTo("", 0, "a member's")} })
	for name, tc := range map[string]struct {
		read  reading[Settings]
		ended error // what the asking ended in once the member's time was over, nil for being called off
		err   error
	}{
		"called off":                {existing, nil, nil},
		"nobody leads":              {existing, LeaderlessInfo(), nil},
		"the stream is gone":        {existing, ClientError(server.NewJSStreamNotFoundError()), jetstream.ErrStreamNotFound},
		"the client closed":         {existing, nats.ErrConnectionClosed, nats.ErrConnectionClosed},
		"just made, and called off": {justMade, nil, nil},
		"just made, and not there":  {justMade, ClientError(server.NewJSStreamNotFoundError()), nil},
		"just made, and the client": {justMade, nats.ErrConnectionClosed, nats.ErrConnectionClosed},
	} {
		got, err := settings(t.Context(), jsprovision.Clustered(true).Timing(), js, "LOG", func(time.Duration) time.Duration { return 0 },
			reading[Settings]{after: tc.read.after, ask: func(ctx context.Context, _ jsprovision.Timing, one func(context.Context) (Settings, error)) (Settings, error) {
				if _, err := one(ctx); !errors.Is(err, ErrLeaderless) {
					t.Errorf("premise: the member answered %v, want that nobody leads", err)
				}
				<-ctx.Done()
				if tc.ended == nil {
					return Settings{}, ctx.Err()
				}
				return Settings{}, tc.ended
			}})
		if !errors.Is(err, tc.err) || err == nil != (got.Config.Metadata["by"] == "a member's") {
			t.Errorf("%s: what it is set to = %+v, %v; want %v", name, got, err, tc.err)
		}
	}
}

// A STREAM THAT A MEMBER HAS WAS MADE: read back, it is what that member says, though the next answer is
// that it isn't there. By the same answers a stream that has existed is gone.
//
// Mutations: have [justMade] take the member's word only where nobody leads; have [existing] take it as
// [justMade] does.
func TestAReadBackTakesTheWordOfAMemberThatHasTheStream(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	js, err := Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	has, absent := setTo("", 0, "a member's"), server.ApiResponse{Error: server.NewJSStreamNotFoundError()}
	answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LOG", func() []any { return []any{has} })
	answers(t, nc, everyAnswer+"STREAM.INFO.LOG", func() []any { return []any{has, absent} })
	timing := jsprovision.Clustered(true).Timing()
	if got, err := SettledSettings(t.Context(), timing, js, "LOG"); err != nil || got.Config.Metadata["by"] != "a member's" {
		t.Errorf("just made, it is set to %+v, %v; want the member's word", got, err)
	}
	got, err := settings(t.Context(), timing, js, "LOG", func(time.Duration) time.Duration { return time.Minute }, existing)
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("one that existed is set to %+v, %v; want that it isn't there", got, err)
	}
}

// A STREAM THAT WAS JUST MADE IS WAITED FOR while the read-back's window is open, and isn't there once
// that is over.
//
// Mutation: have [justMade] ask as [existing] does.
func TestAReadBackWaitsForItsStreamAsLongAsItsWindow(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	js, err := Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	absent, asks := server.ApiResponse{Error: server.NewJSStreamNotFoundError()}, 0
	answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LATE", func() []any {
		if asks++; asks < 3 {
			return []any{absent}
		}
		return []any{setTo("a", 0, "its leader's")}
	})
	answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.NEVER", func() []any { return []any{absent} })
	timing := jsprovision.Clustered(true).Timing()
	timing.ReadBack = time.Minute
	if got, err := SettledSettings(t.Context(), timing, js, "LATE"); err != nil || got.Config.Metadata["by"] != "its leader's" {
		t.Errorf("one that is there at the third ask is set to %+v, %v; want its leader's word", got, err)
	}
	timing.ReadBack = 3 * timing.PlacementRetry
	if got, err := SettledSettings(t.Context(), timing, js, "NEVER"); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("one that never appears is set to %+v, %v; want that it isn't there", got, err)
	}
}

// setTo is a stream's info by leader, or by a member where that is "": its followers were heard from
// silent ago, and by is what it is set to.
func setTo(leader string, silent time.Duration, by string) any {
	cluster := &server.ClusterInfo{Leader: leader}
	for _, name := range []string{"b", "c"} {
		cluster.Replicas = append(cluster.Replicas, &server.PeerInfo{Name: name, Current: true, Active: silent})
	}
	return server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{Cluster: cluster, Config: server.StreamConfig{
		Name: "LOG", Replicas: 3, Storage: server.FileStorage, Metadata: map[string]string{"by": by}}}}
}

// A CHANGE IS MADE OF WHAT THE STREAM IS SET TO RIGHT BEFORE IT, each time it is asked for, and by the word
// of a leader that still leads: one that was cut off goes on naming itself, and has what was set before
// that. Without one nothing is written, and it ends as a stream that nobody leads.
//
// Mutations: in [ChangeSettings] read once before all requests; take any leader's word.
func TestAChangeIsMadeOfWhatIsSetRightBeforeIt(t *testing.T) {
	t.Parallel()
	const gone, well = 5 * time.Second, 500 * time.Millisecond
	before, since, cutOff := setTo("a", well, "before"), setTo("b", well, "the others"), setTo("a", gone, "before")
	for name, tc := range map[string]struct {
		first, all []any    // the answers until the first request
		then       []any    // and after it
		made       []string // what each request was made of
		leaderless bool
	}{
		"a request nobody answers, and others set something": {first: []any{before}, then: []any{since},
			made: []string{"before", "the others"}},
		"a leader that was cut off, and the next one": {first: []any{cutOff}, all: []any{cutOff, since}, then: []any{since},
			made: []string{"the others"}},
		"a leader that is cut off by the second request": {first: []any{before}, then: []any{cutOff}, all: []any{since},
			made: []string{"before", "the others"}},
		"only one that is cut off": {first: []any{cutOff}, all: []any{cutOff}, leaderless: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			nc := nobodys(t)
			js, err := Embedded().Client(nc)
			if err != nil {
				t.Fatal(err)
			}
			var requested atomic.Bool
			answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LOG", func() []any {
				if requested.Load() {
					return tc.then
				}
				return tc.first
			})
			answers(t, nc, everyAnswer+"STREAM.INFO.LOG", func() []any { return tc.all })
			ctx, cancel := t.Context(), context.CancelFunc(func() {})
			if tc.leaderless {
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second) // it is waited past until this ends
			}
			defer cancel()
			var made []string
			err = ChangeSettings(ctx, jsprovision.Clustered(true).Timing(), js, "LOG",
				func(_ context.Context, is *jetstream.StreamInfo) error {
					made = append(made, is.Config.Metadata["by"])
					if requested.Swap(true); len(made) < len(tc.made) {
						return nats.ErrTimeout
					}
					return nil
				})
			if !slices.Equal(made, tc.made) || jsprovision.Leaderless(err) != tc.leaderless || !tc.leaderless && err != nil {
				t.Errorf("the requests were made of %q, %v; want %q and that nobody leads %t", made, err, tc.made, tc.leaderless)
			}
		})
	}
}

// A REFUSAL TO PLACE A COPY IS THE ANSWER TO WHOEVER TRIES BY ITSELF, and waited out for everybody else.
//
// Mutation: have [TryChangeSettings] ask as [ChangeSettings] does.
func TestOnlyAChangeThatWaitsAsksAgainWhereNoCopyCanBePlaced(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	js, err := Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	answers(t, nc, "$JS."+Domain+".API.STREAM.INFO.LOG", func() []any { return []any{setTo("a", 500*time.Millisecond, "before")} })
	refusal := &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement"}
	if !jsprovision.Unplaceable(refusal) {
		t.Fatalf("premise: %v is a refusal to place a copy", refusal)
	}
	for name, tc := range map[string]struct {
		change func(context.Context, jsprovision.Timing, jetstream.JetStream, string, func(context.Context, *jetstream.StreamInfo) error) error
		asks   int
	}{"tried": {TryChangeSettings, 1}, "waited for": {ChangeSettings, 2}} {
		asked := 0
		err := tc.change(t.Context(), jsprovision.Clustered(true).Timing(), js, "LOG", func(context.Context, *jetstream.StreamInfo) error {
			if asked++; asked == 1 {
				return refusal
			}
			return nil
		})
		if asked != tc.asks || jsprovision.Unplaceable(err) != (tc.asks == 1) {
			t.Errorf("a change that is %s was asked for %d times and ended with %v, want %d", name, asked, err, tc.asks)
		}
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
