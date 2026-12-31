package engine

import (
	"context"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// oneAway is a store that can't list the accounts at one integration.
type oneAway struct {
	innerFleet
	kind string
}

func (f oneAway) SeatAccessRecords(ctx context.Context, kind string) (map[string][]byte, error) {
	if kind == f.kind {
		return nil, coord.ErrUnavailable
	}
	return f.innerFleet.SeatAccessRecords(ctx, kind)
}

// THE ANSWER SAYS OF AN ACCOUNT CREWLET MADE WHERE ELSE IT IS USED, of an agent that left the
// company too, or somebody who disconnects the one deletes it for both. With the other's accounts
// unread the tab is still answered. An account that a person gave is not Crewlet's to speak of.
//
// Mutations: leave it out for an agent that left; fail the answer where the other can't be read;
// or say it of an account that a person gave.
func TestTheAnswerSaysWhereElseAnAccountIsUsed(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	new(standInHost).on(e)
	e.epoch.current.Store(revisedWith(t, e, moduletest.InstalledSuite, `integrations:
  suite: {settings: {account: acme, key: k}}
  suite_mail: {base: suite, settings: {domain: acme.example}}
  suite_ads: {base: suite}
roles:
  - {name: Ada, integrations: {suite_mail: {enabled: true}, suite_ads: {enabled: true}}}
  - {name: Bob, integrations: {suite_mail: {enabled: true}, suite_ads: {enabled: true}}}
`, moduletest.Suite()))
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	for kind, ids := range map[integration.Kind]map[string]string{
		"suite_mail": {"ada": "acc-1", "bob": "acc-2", "cy": "acc-3"},
		"suite_ads":  {"ada": "acc-1", "bob": "acc-22", "cy": "acc-3"},
	} {
		for handle, id := range ids {
			rec := seataccess.Record{Kind: kind, Handle: handle, Account: &seataccess.Account{ID: id, Name: handle}}
			if err := ledger.Put(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	said := func(kind integration.Kind) map[string][]seataccess.OtherUse {
		t.Helper()
		answer, err := e.SeatAccessAPI(nil).Answer(t.Context(), setupapi.AccessQuery{
			Kind: kind, Company: e.Company().Config, Roster: e.Company().Org, Revision: "rev-1"})
		if err != nil || len(answer.Seats) != 3 {
			t.Fatalf("%s answers %+v (%v)", kind, answer.Seats, err)
		}
		out := map[string][]seataccess.OtherUse{}
		for _, seat := range answer.Seats {
			out[seat.Handle] = seat.Lanes[seataccess.Lane(kind)].AlsoAt
		}
		return out
	}
	ads := []seataccess.OtherUse{{Kind: "suite_ads", Name: "Acme Ads"}}
	if got, want := said("suite_mail"), (map[string][]seataccess.OtherUse{"ada": ads, "bob": nil, "cy": ads}); !reflect.DeepEqual(got, want) {
		t.Errorf("the accounts for mail are also used at %+v, want %+v", got, want)
	}
	if got, want := said("suite_ads"), (map[string][]seataccess.OtherUse{"ada": nil, "bob": nil, "cy": nil}); !reflect.DeepEqual(got, want) {
		t.Errorf("the accounts that people gave are said to be used at %+v", got)
	}

	e.backends.Fleet = oneAway{e.backends.Fleet, "suite_ads"}
	open := []seataccess.OtherUse{{Kind: "suite_ads", Name: "Acme Ads", Unread: true}}
	if got, want := said("suite_mail"), (map[string][]seataccess.OtherUse{"ada": open, "bob": open, "cy": open}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the ads' accounts unread they are also used at %+v, want %+v", got, want)
	}
}
