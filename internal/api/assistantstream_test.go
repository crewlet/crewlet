package api_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/assistantapi"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/tabular"
)

// endlessTurn is the assistant's service while one turn runs on: its stream says that it
// is there, and then nothing until it is ended.
type endlessTurn struct{ assistantapi.Service }

func (endlessTurn) Eligible(iam.Principal) (bool, wire.ViewerReason) { return true, "" }

func (endlessTurn) Stream(ctx context.Context, _, _, _ uuid.UUID, _ uint64, w assistant.FrameWriter) error {
	if err := w.Keepalive(); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// AN ANSWER THAT IS STILL COMING IN ENDS WITH THE SESSION IT WAS OPENED IN: it is followed
// for as long as its turn runs, and dialled again its client is told to sign in.
//
// Mutations: follow the turn on the request's own context; hold it to nothing.
func TestAnAnswerStillComingInEndsWithItsSession(t *testing.T) {
	t.Parallel()
	surface, err := assistantapi.New(assistantapi.Options{Service: endlessTurn{}, Grants: struct{ approval.Grants }{},
		Tables: tabular.Tables{}, Chart: authz.NoChart{}, Clock: fleettime.New(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	delegations, err := auth.NewDelegations(cookieKeyring(), assistStanding{}, fleettime.New(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	n := newSocketNode(t, func() time.Time { return clock }, func(o *api.Options) {
		o.Assistant, o.Delegations, o.Dispatcher = surface, delegations, auth.NewDispatcher(delegations)
	})
	ana := n.signIn(t, "ana.diaz", clock.Add(8*time.Hour))
	dial := func() *http.Response {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			n.srv.URL+"/assistant/conversations/"+uuid.NewString()+"/stream?turn="+uuid.NewString(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(ana.cookie)
		res, err := n.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}

	open := dial()
	if open.StatusCode != http.StatusOK {
		t.Fatalf("the stream answered %d to somebody signed in, want it open", open.StatusCode)
	}
	n.rows.end(ana.person)
	n.feed.fire(t, iamdomain.Moved{Sessions: []string{ana.lineage}})
	if _, err := io.ReadAll(open.Body); err != nil {
		t.Errorf("signed out, the stream goes on: %v", err)
	}
	if again := dial(); again.StatusCode != http.StatusUnauthorized {
		t.Errorf("dialled again it answers %d, want 401", again.StatusCode)
	}
}
