package iamapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SESSION LISTED LIVE IS THE ONE ITS STANDING ANSWERS LIVE: both are judged
// at the fleet's earliest, so a node whose own clock runs 50 minutes ahead of
// the fleet's lists a session another node stamped to end in 10 minutes of
// the fleet's time as live, and one whose end has passed as ended (ADR-0203).
//
// Mutation: judge the listing on the node's own clock, and the live session
// is listed ended.
func TestASessionIsListedLiveOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	fleet := at.Add(-50 * time.Minute)
	r := newRig(t, func(o *iamapi.Options) { o.Fleet = fleettime.New(func() time.Time { return fleet }, nil) })
	r.directory.sessions = []iamdomain.SessionRecord{
		{Lineage: "live", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleettime.StoredDeadline(fleet.Add(10 * time.Minute))},
		{Lineage: "over", PersonID: bob.String(), Epoch: 1, ExpiresAt: fleettime.StoredDeadline(fleet.Add(-time.Second))},
	}
	got := r.as(administrator(), http.MethodGet, "/iam/people/"+bob.String()+"/sessions", nil)
	if got.status != http.StatusOK {
		t.Fatalf("the listing answered %d: %v", got.status, got.body)
	}
	listed, _ := got.body["sessions"].([]any)
	live := map[string]bool{}
	for _, row := range listed {
		view, _ := row.(map[string]any)
		lineage, _ := view["lineage"].(string)
		live[lineage], _ = view["live"].(bool)
	}
	if len(live) != 2 || !live["live"] || live["over"] {
		t.Errorf("the listing judged the sessions live %v, want live alone the one ending in 10 minutes", live)
	}
}

// WHAT A KEY SIGNED ENDS FIRST, then what has a row, for one operation: a token that somebody got through a session which they had made with a key
// that got out is there by the time that the number moves, and so it ends. Asked again under its own id, it is the same operation.
//
// Mutations: move the number first; ask for the key under an id of its own.
func TestEverybodyIsSignedOutByAnotherKeyFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.keys.does = func(context.Context) ([]fleetkeys.Waiting, error) {
		if ends := r.writer.ops["invalidate"]; len(ends) != len(r.keys.asked)-1 {
			t.Errorf("asked for a key the %d. time, the number had moved %d times", len(r.keys.asked), len(ends))
		}
		return nil, nil
	}
	first := r.as(administrator(), http.MethodPost, "/iam/invalidate-all", nil)
	op, _ := first.body["op_id"].(string)
	again := r.asWith(administrator(), http.MethodPost, "/iam/invalidate-all", nil, http.Header{"Idempotency-Key": {op}})
	for what, got := range map[string]answered{"the first": first, "sent again it": again} {
		if got.status != http.StatusOK || got.body["op_id"] != op || got.body["older_keys_accepted"] != nil || got.body["detail"] != nil {
			t.Errorf("%s answered %d %v, want it made under %s, and no word of older keys", what, got.status, got.body, op)
		}
	}
	other := r.as(administrator(), http.MethodPost, "/iam/invalidate-all", nil)
	asked, ends := r.keys.asked, r.writer.ops["invalidate"]
	if len(asked) != 3 || !slices.Equal(asked, ends) || asked[0] != asked[1] || asked[1] == asked[2] {
		t.Errorf("the keys were asked under %q and the number moved under %q, want the same, the first two alike and the third not (%v)",
			asked, ends, other.body)
	}
}

// WHERE A SERVER MAY STILL TAKE WHAT AN OLDER KEY SIGNED THE ANSWER SAYS SO, what to do about it, and to do it once more after that. The number
// moves all the same. Where it didn't, nothing is said of the keys: whoever tries again hears about both.
//
// Mutations: say nothing; move no number where no key could be made; say it beside an end that nobody can confirm.
func TestAnEndOfEverybodysSaysWhereAnOlderKeyStillCounts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		waits  []fleetkeys.Waiting
		err    error
		ends   statelog.Outcome
		status int
		says   []string // in the detail
	}{
		"one has to read it": {waits: []fleetkeys.Waiting{{Node: "node-b"}}, ends: statelog.OutcomeApplied, status: http.StatusOK,
			says: []string{"older sessions may still work", "node-b", "once more after that"}},
		"the file of one lacks a key": {waits: []fleetkeys.Waiting{{Node: "node-b"}, {Node: "node-c", Needs: []string{"k2"}}},
			ends: statelog.OutcomePending, status: http.StatusAccepted, says: []string{"node-b", `node-c needs the key called "k2"`, "once more after that"}},
		"no key could be made": {err: errors.New("the shared store didn't answer"), ends: statelog.OutcomeApplied, status: http.StatusOK,
			says: []string{"older sessions may still work", "once more in a minute", "the server's log"}},
		"nobody can confirm the end": {waits: []fleetkeys.Waiting{{Node: "node-b"}}, ends: statelog.OutcomeUnknown, status: http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.keys.does = func(context.Context) ([]fleetkeys.Waiting, error) { return tc.waits, tc.err }
			r.writer.outcomes = map[string]statelog.Outcome{"invalidate": tc.ends}
			got := r.as(administrator(), http.MethodPost, "/iam/invalidate-all", nil)
			if ends := r.writer.ops["invalidate"]; got.status != tc.status || len(ends) != 1 {
				t.Fatalf("answered %d %v with the number moved %d times, want %d, and once", got.status, got.body, len(ends), tc.status)
			}
			detail, _ := got.body["detail"].(string)
			waits, _ := got.body["waits_for"].([]any)
			if of := len(tc.says) > 0; (got.body["older_keys_accepted"] == true) != of || of && len(waits) != len(tc.waits) || !of && waits != nil {
				t.Errorf("answered %v, want it to say that an older key counts: %v, with the %d that it waits for", got.body, of, len(tc.waits))
			}
			for _, part := range tc.says {
				if !strings.Contains(detail, part) {
					t.Errorf("it says %q, want %q in it", detail, part)
				}
			}
		})
	}
}

// A CALLER THAT LEAVES COSTS NOBODY THE END, and neither does a store that never answers: the key is waited for as long as ever, and no longer, and
// the number moves after that.
//
// Mutations: either under the request's own context; the key without a bound.
func TestAnEndOfEverybodysIsMadeForACallerThatLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.keys.does = func(ctx context.Context) ([]fleetkeys.Waiting, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, leaves := context.WithTimeout(iam.WithPrincipal(t.Context(), administrator()), 2*time.Second)
		defer leaves()
		start := time.Now()
		r.mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/iam/invalidate-all", nil).WithContext(ctx))
		if waited := time.Since(start); waited != iamapi.KeysWait {
			t.Errorf("the end was made after %v, want %v", waited, iamapi.KeysWait)
		}
		if ends := r.writer.ops["invalidate"]; len(ends) != 1 {
			t.Errorf("%d ends were made, want the one that was asked for", len(ends))
		}
	})
}
