package api

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/oidc"
)

// A NODE THAT ASKS NOBODY SAYS SO WHERE NOBODY ELSE DOES: how many sign-ins wait, and
// what has to run. Within the grace the open connections stay. Mutation: answer on the
// duty's holder alone.
func TestHealthSaysThatNoNodeAsksTheIssuer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old := iamdomain.IssuerCheckedSession{Lineage: "l", PersonID: "p",
			Check: session.IssuerCheck{ID: "sign-in", Since: fleettime.New(nil, nil).Proved()}}
		watch, err := issuercheck.NewWatch(issuercheck.WatchOptions{Passes: coordmemory.NewFleet(),
			Fleet: fleettime.New(nil, nil), Grace: func() time.Duration { return 4 * time.Hour },
			Recheck: func() { t.Error("the open connections were decided again within the grace") },
			Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
				return []iamdomain.IssuerCheckedSession{old}, true, nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		a := &App{issuerWatch: watch}
		if got := a.issuerChecksHealth(); got != nil {
			t.Errorf("with nothing waiting: %+v, want nothing", got)
		}
		for range 2 * time.Hour / issuercheck.Tick {
			time.Sleep(issuercheck.Tick)
			if err := watch.Step(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := a.issuerChecksHealth(); got == nil || got.Waiting != 1 || got.SignIns != 1 ||
			got.Detail != issuerWaitingDetail {
			t.Errorf("with one waiting: %+v", got)
		}
	})
}

// willing is an issuer that confirms everybody, and takesNone a store that keeps no
// answer of it.
type willing struct{ noIssuer }

func (willing) Renew(_ context.Context, held oidc.RefreshToken, _ string) (oidc.Refresh, error) {
	return oidc.Refresh{Token: held}, nil
}

type takesNone struct{ *coordmemory.Fleet }

func (takesNone) UpdateIssuerCheck(context.Context, coord.IssuerCheck) (coord.IssuerCheck, bool, error) {
	return coord.IssuerCheck{}, false, errors.New("the store takes no write")
}

// A NODE WITH AN ANSWER THE STORE HASN'T TAKEN SAYS SO, though it no longer asks the
// issuer: the token that came with it is only there. Mutation: answer on the duty's
// holder and on who waits alone.
func TestHealthSaysAnAnswerIsUnkeptWhoeverAsksTheIssuer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		held, id, asked, fleet := true, uuid.New(), fleettime.New(nil, nil).Proved(), coordmemory.NewFleet()
		if err := issuercheck.File(t.Context(), fleet, noIssuer{}, id, oidc.Identity{Issuer: noIssuer{}.Issuer(),
			ClientID: noIssuer{}.ClientID(), Subject: "jane", Refresh: oidc.Refresh{Token: "rt"}}, asked); err != nil {
			t.Fatal(err)
		}
		duty, err := issuercheck.New(issuercheck.Options{
			Issuer: willing{}, Cipher: noIssuer{}, Records: takesNone{fleet}, Fleet: fleettime.New(nil, nil),
			Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
				return []iamdomain.IssuerCheckedSession{{Lineage: "a", PersonID: "b", Check: session.IssuerCheck{
					ID: id.String(), Since: asked}}}, true, nil
			},
			End:   func(context.Context, iamdomain.IssuerCheckedSession, issuercheck.Why) error { return nil },
			Grace: func() time.Duration { return 4 * time.Hour },
			Claim: func(context.Context, bool) (bool, error) { return held, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		a := &App{issuerChecks: duty}
		time.Sleep(2 * time.Hour)
		for _, held = range []bool{true, false} {
			stepErr := duty.Step(t.Context())
			if got := a.issuerChecksHealth(); got == nil || got.Unkept != 1 {
				t.Errorf("held %v: %+v (the step: %v), want one answer not kept", held, got, stepErr)
			}
			time.Sleep(issuercheck.Tick)
		}
	})
}
