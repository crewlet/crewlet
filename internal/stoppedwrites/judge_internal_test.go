package stoppedwrites

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// THE CHECK'S OWN WORDS TELL A STOP FROM EVERYTHING ELSE IT REPORTS. A copy that is
// behind is not one, and a fault of the group itself hides the streams behind it, so
// their silence proves nothing.
//
// Mutations: take every error of a stream; take the group's fault for all being well.
func TestOnlyAWriteErrorIsAStop(t *testing.T) {
	t.Parallel()
	broken := func(kind server.HealthZErrorType, stream, consumer, said string) server.HealthzError {
		return server.HealthzError{Type: kind, Account: "$G", Stream: stream, Consumer: consumer, Error: said}
	}
	for name, c := range map[string]struct {
		health server.HealthStatus
		want   []Stop
		unread bool
	}{
		"nothing wrong": {},
		"no stream yet": {health: server.HealthStatus{StatusCode: http.StatusNotFound,
			Errors: []server.HealthzError{broken(server.HealthzErrorAccount, "", "", `JetStream account "$G" not found`)}}},
		"a copy that is behind and one without a majority": {health: server.HealthStatus{Errors: []server.HealthzError{
			broken(server.HealthzErrorStream, "A", "", "JetStream stream '$G > A' is not current: stream catching up"),
			broken(server.HealthzErrorStream, "B", "", "JetStream stream '$G > B' is not current: group node unhealthy"),
		}}},
		"a consumer's copy after a stream's, whatever came first": {
			health: server.HealthStatus{Errors: []server.HealthzError{
				broken(server.HealthzErrorConsumer, "A", "c", "is not current: node write error: no space"),
				broken(server.HealthzErrorStream, "B", "", "is not current: stream write error: no space"),
			}},
			want: []Stop{{Scope: Stream, Stream: "B"}, {Scope: Consumer, Stream: "A", Consumer: "c"}},
		},
		"the group's own log": {
			health: server.HealthStatus{Errors: []server.HealthzError{
				broken(server.HealthzErrorJetStream, "", "", "JetStream meta layer write error: no space")}},
			want: []Stop{{Scope: Metadata}}, unread: true,
		},
		"a group without a leader": {
			health: server.HealthStatus{Errors: []server.HealthzError{
				broken(server.HealthzErrorJetStream, "", "", "JetStream has not established contact with a meta leader")}},
			unread: true,
		},
	} {
		got, err := judge(&c.health)
		if errors.Is(err, ErrUnread) != c.unread {
			t.Errorf("%s: the error is %v, want unread %t", name, err, c.unread)
		}
		if !slices.EqualFunc(got, c.want, func(a, b Stop) bool { return a.same(b) }) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// A STOP ENDS ONLY WITH THE SERVER'S OWN WORD. A look that can't tell keeps it, and adds
// what it did find; one within [lookEvery] of the last asks nothing.
//
// Mutations: forget on a look that can't tell; look at every call.
func TestALookThatCannotTellKeepsWhatStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, b := Stop{Scope: Stream, Stream: "A"}, Stop{Scope: Metadata}
		var says []Stop
		var fails error
		looks := 0
		w := &Watch{read: func() ([]Stop, error) { looks++; return says, fails }}
		at := func(when string, want ...Stop) {
			t.Helper()
			if got := w.Stops(); !slices.EqualFunc(got, want, Stop.same) {
				t.Errorf("%s: %+v, want %+v", when, got, want)
			}
		}
		says = []Stop{a}
		at("the first look", a)
		says = nil
		at("a second call at once", a)
		if looks != 1 {
			t.Errorf("two calls at once took %d looks, want 1", looks)
		}
		time.Sleep(lookEvery)
		says, fails = []Stop{b}, ErrUnread
		at("a look that can't tell", b, a)
		time.Sleep(lookEvery)
		says, fails = nil, nil
		at("the server's word that all is well")
	})
	var none *Watch
	if got := none.Stops(); got != nil {
		t.Errorf("a node whose broker holds no streams: %+v, want none", got)
	}
}
