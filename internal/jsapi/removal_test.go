package jsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// leaderSays is a client whose stream's leader gives answers, one a request, and the last of them
// from then on.
type leaderSays struct {
	jetstream.JetStream
	answers []any
	asks    int
}

func (a *leaderSays) API() (jsapi.API, error) { return jsapi.Embedded(), nil }

func (a *leaderSays) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: jsapi.RequestTerm}
}

func (a *leaderSays) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	answer := a.answers[min(a.asks, len(a.answers)-1)]
	a.asks++
	body, err := json.Marshal(answer)
	return &nats.Msg{Data: body}, err
}

// A MESSAGE THAT THE LEADER HOLDS NO MORE IS REMOVED, whoever removed it: a peer, or an earlier request
// of the same call, whose answer was lost or came after a refusal. The server says so in two ways, the
// second of which also says why a removal failed, and that is never taken for one.
//
// Mutation: take either for a failure; or every answer with the second one's code for a removal.
func TestARemovalThatFindsNothingIsDone(t *testing.T) {
	t.Parallel()
	refusal := func(e *server.ApiError) any {
		return server.JSApiMsgDeleteResponse{ApiResponse: server.ApiResponse{Error: e}}
	}
	for name, c := range map[string]struct {
		answers []any
		done    bool
		asks    int
	}{
		"removed":                        {[]any{server.JSApiMsgDeleteResponse{Success: true}}, true, 1},
		"none there":                     {[]any{refusal(server.NewJSSequenceNotFoundError(7))}, true, 1},
		"its file is gone":               {[]any{refusal(server.NewJSStreamMsgDeleteFailedError(server.ErrStoreMsgNotFound))}, true, 1},
		"it could not be removed":        {[]any{refusal(server.NewJSStreamMsgDeleteFailedError(errors.New("disk")))}, false, 1},
		"the answer states neither":      {[]any{server.JSApiMsgDeleteResponse{}}, false, 1},
		"refused, then none there still": {[]any{refusal(server.NewJSClusterNotAvailError()), refusal(server.NewJSSequenceNotFoundError(7))}, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				js := &leaderSays{answers: c.answers}
				leader, err := jsapi.NewLeader(js, "S")
				if err != nil {
					t.Fatal(err)
				}
				if err := leader.Delete(t.Context(), 7); (err == nil) != c.done || js.asks != c.asks {
					t.Errorf("remove 7 = %v after %d requests, want it done %t after %d", err, js.asks, c.done, c.asks)
				}
			})
		})
	}
}

// A PURGE SAYS WHAT THE ANSWER THAT CAME COUNTED, asked again past a refusal, though the leader made the
// one that was refused: a caller that adds them up never counts a message twice.
//
// Mutation: take the refusal for the purge's end.
func TestAPurgeIsAskedAgainPastARefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		js := &leaderSays{answers: []any{
			server.JSApiStreamPurgeResponse{ApiResponse: server.ApiResponse{Error: server.NewJSClusterNotAvailError()}},
			server.JSApiStreamPurgeResponse{Success: true, Purged: 0},
		}}
		leader, err := jsapi.NewLeader(js, "S")
		if err != nil {
			t.Fatal(err)
		}
		purged, err := leader.Purge(t.Context(), jsprovision.Clustered(true).Timing(), "s.a", 9)
		if err != nil || purged != 0 || js.asks != 2 {
			t.Errorf("purge = %d, %v after %d requests, want none counted, after two", purged, err, js.asks)
		}
	})
}
