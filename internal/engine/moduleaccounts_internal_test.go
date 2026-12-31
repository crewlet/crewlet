package engine

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// whoIs is the agent that the desk's id belongs to on this node, "" for nobody.
func whoIs(e *Engine, id string) string {
	party, _ := e.Registry().ByExternalID("desk", id)
	return party.Handle
}

// WHO AN AGENT IS AT AN APP REACHES THE NODES THAT TAKE ITS EVENTS: from the
// token pasted for it, signed in with on one node, to the registry of every
// node, with no revision of the company, and into each later registry of it. A
// node that starts later has nothing but the first answer of its watch to go by.
func TestWhoAnAgentSignsInAsIsKnownWhereItsEventsArrive(t *testing.T) {
	t.Parallel()
	url := deskServer(t)
	e := connectedEngine(t, atDesk(url, "true"))
	e.refreshParties(t.Context(), e.Company())
	e.startModuleAccounts(t.Context())
	t.Cleanup(e.stopModuleAccounts)

	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), adasToken, "pat-ada"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	adaAtDesk(t, e)
	waitFor(t, "Ada to be known by the account she signs in to", func() bool { return whoIs(e, "U-ada") == "ada" })

	e.refreshParties(t.Context(), e.Company())
	if got := whoIs(e, "U-ada"); got != "ada" {
		t.Errorf("once the company was applied again, her account is %q's", got)
	}

	e.stopModuleAccounts()
	e.notify.accounts = nil
	e.refreshParties(t.Context(), e.Company())
	e.startModuleAccounts(t.Context())
	waitFor(t, "a node that starts later to know her", func() bool { return whoIs(e, "U-ada") == "ada" })

	runs(t, e, atDesk(url, "false"), moduletest.Desk)
	adaAtDesk(t, e)
	waitFor(t, "her account to be forgotten once she is off", func() bool { return whoIs(e, "U-ada") == "" })
}

// lostWatch is a store whose watch of the ledger ends when it is told to.
type lostWatch struct {
	innerFleet
	end  atomic.Pointer[context.CancelFunc]
	away atomic.Bool
}

func (f *lostWatch) WatchSeatAccess(ctx context.Context) (<-chan coord.SeatAccessUpdate, error) {
	if f.away.Load() {
		return nil, coord.ErrUnavailable
	}
	ctx, end := context.WithCancel(ctx)
	f.end.Store(&end)
	return f.innerFleet.WatchSeatAccess(ctx)
}

// AN ACCOUNT WITHDRAWN WHILE NOBODY LISTENED IS GONE once the node listens again, and until then
// the node keeps what it knew. It keeps what it knew of a record nobody can read as well. One
// that waits for a person is known as not on yet, and one that somebody turned off there as lost.
// A record of one of the engine's own integrations is not this watch's.
func TestAnAccountWithdrawnWhileTheWatchWasLostIsForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &lostWatch{innerFleet: coordmem.NewFleet()}
		e := &Engine{backends: &Backends{Fleet: store}}
		ledger, err := seataccess.NewCoordLedger(store)
		if err != nil {
			t.Fatal(err)
		}
		applied := &seataccess.Desired{Enabled: true}
		waits := seataccess.LaneRecord{Observed: seataccess.Observed{Exists: true}} // for a person to let it in
		on := seataccess.LaneRecord{Observed: seataccess.Observed{Exists: true, Enabled: true}, Applied: applied}
		off := seataccess.LaneRecord{Observed: seataccess.Observed{Exists: true}, Applied: applied} // by somebody there
		signedIn := func(kind, handle, id string, lane seataccess.LaneRecord) {
			t.Helper()
			rec := seataccess.Record{Kind: integration.Kind(kind), Handle: handle,
				Account: &seataccess.Account{ID: id, Also: []string{"old-" + id}, Name: handle},
				Lanes:   map[seataccess.Lane]seataccess.LaneRecord{seataccess.Lane(kind): lane}}
			if err := ledger.Put(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
		}
		known := func(want notify.Accounts) {
			t.Helper()
			synctest.Wait()
			e.notify.rebuilding.Lock()
			defer e.notify.rebuilding.Unlock()
			for _, handle := range []string{"ada", "ben"} {
				got, is := e.notify.accounts["desk"][handle]
				if expect, wanted := want["desk"][handle]; is != wanted || !reflect.DeepEqual(got, expect) {
					t.Errorf("%s is known as %+v (%t), want %+v", handle, got, is, expect)
				}
			}
			if own := e.notify.accounts["ssh"]; len(own) > 0 {
				t.Errorf("an integration of the engine's own is among them: %+v", own)
			}
		}
		is := func(handle, id string) notify.Account {
			return notify.Account{IDs: []string{id, "old-" + id}, Name: handle, On: true}
		}
		waiting, lost := is("ada", "U-1"), is("ada", "U-1")
		waiting.On, lost.On, lost.Lost = false, false, true

		signedIn("desk", "ada", "U-1", waits)
		signedIn("ssh", "ada", "77", on)
		e.startModuleAccounts(t.Context())
		defer e.stopModuleAccounts()
		known(notify.Accounts{"desk": {"ada": waiting}})
		signedIn("desk", "ada", "U-1", on)
		known(notify.Accounts{"desk": {"ada": is("ada", "U-1")}})
		signedIn("desk", "ada", "U-1", off)
		known(notify.Accounts{"desk": {"ada": lost}})
		signedIn("desk", "ben", "U-2", on)
		signedIn("desk", "ada", "U-3", on)
		both := notify.Accounts{"desk": {"ada": is("ada", "U-3"), "ben": is("ben", "U-2")}}
		known(both)

		if err := store.PutSeatAccessRecord(t.Context(), "desk", "ben", []byte("{")); err != nil {
			t.Fatal(err)
		}
		known(both)

		store.away.Store(true)
		(*store.end.Load())()
		if err := ledger.Drop(t.Context(), integration.Kind("desk"), "ada"); err != nil {
			t.Fatal(err)
		}
		known(both)
		store.away.Store(false)
		time.Sleep(modelRetryRewatchCeiling)
		known(notify.Accounts{"desk": {"ben": is("ben", "U-2")}})
	})
}
