package jsapi_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// messagesOf is a reading of LOG by p, each message as "subject@sequence=data".
func messagesOf(ctx context.Context, t *testing.T, js jetstream.JetStream, p jsapi.Pass) ([]string, error) {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	held, err := leader.Messages(ctx, p)
	var got []string
	for _, d := range held {
		got = append(got, fmt.Sprintf("%s@%d=%s", d.Subject, d.Sequence, d.Data))
	}
	return got, err
}

// A READING OF A STREAM'S MESSAGES IS EVERY ONE UNDER ITS FILTERS, in the stream's order: older ones
// of a subject too.
//
// Mutations: read the newest of each subject; look for the messages of the first filter alone.
func TestAReadingIsEveryMessageUnderItsFilters(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t) // log.a@1=held
	for _, subject := range []string{"log.b", "log.a", "log.c", "log.a"} {
		if _, err := js.Publish(t.Context(), subject, []byte("more")); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		filters []string
		headers bool
		want    []string
	}{
		{"one subject", []string{"log.a"}, false, []string{"log.a@1=held", "log.a@3=more", "log.a@5=more"}},
		{"two subjects, the first of which holds nothing", []string{"log.none", "log.b", "log.c"}, false,
			[]string{"log.b@2=more", "log.c@4=more"}},
		{"headers alone", []string{"log.b"}, true, []string{"log.b@2="}},
		{"nothing there", []string{"log.none"}, false, nil},
	} {
		p := generous(tc.filters...)
		p.HeadersOnly = tc.headers
		got, err := messagesOf(t.Context(), t, js, p)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: read %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

// A PASS THAT WAS LOST LEAVES NOTHING IN A READING: what it handed over before is not there twice.
//
// Mutation: keep what a lost pass delivered.
func TestALostPassLeavesNothingInAReading(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	infos := jsapitest.Hold(t, srv, jsapitest.StreamInfo("LOG"))
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type reading struct {
		got []string
		err error
	}
	answered := make(chan reading, 1)
	go func() {
		got, err := messagesOf(ctx, t, js, generous("log.a"))
		answered <- reading{got, err}
	}()
	// THE FIRST PASS HAS TO GO FURTHER THAN ITS COPY DOES, which it learns once it has delivered
	// all of it: the leader says that more is stored. The second doesn't.
	for _, further := range []bool{true, false} {
		index, err := infos.Next(ctx)
		if err != nil {
			t.Fatalf("no index was asked for: %v", err)
		}
		if err := index.Changed(func(info *server.StreamInfo) {
			if further {
				info.State.LastSeq++
			}
		}); err != nil {
			t.Fatal(err)
		}
		pass, err := creates.Next(ctx)
		if err != nil {
			t.Fatalf("no pass was made: %v", err)
		}
		if err := pass.Pass(); err != nil {
			t.Fatal(err)
		}
	}
	if got := <-answered; got.err != nil || !slices.Equal(got.got, []string{"log.a@1=held"}) {
		t.Errorf("read %q, %v; want what the stream holds, once", got.got, got.err)
	}
}

// THE LEADER'S NEXT WORD IS ASKED FOR AGAIN where the first asking was lost: what a pass waits on says
// that nothing is on its way, and a link that lost the pass's consumer may have lost that word too.
//
// Mutation: ask for it once.
func TestTheLeadersNextWordIsAskedForAgain(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	spoken := make(chan error, 1)
	go func() { spoken <- leader.Spoken(ctx) }()
	if _, err := creates.Next(ctx); err != nil { // Lost: nobody answers it.
		t.Fatalf("no word was asked for: %v", err)
	}
	again, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the word that was lost was not asked for again: %v", err)
	}
	select {
	case err := <-spoken:
		t.Fatalf("it is taken for said before the leader said anything: %v", err)
	default:
	}
	if err := again.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-spoken; err != nil {
		t.Errorf("the leader's word = %v", err)
	}
}
