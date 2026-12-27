package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A PERSON'S TRIP to an app and back for an agent's account at a connected module: what
// the module's program is asked as they leave and as they are back. Who may go, and that
// nobody lands in another's place, is for package trips to see to.

// tripAddresses are this deployment's for an agent of c's, nil where its module sends
// nobody anywhere.
func (e *Engine) tripAddresses(c *connection.Connection) func(agent string) ask.Addresses {
	if len(c.Module.Trips()) == 0 {
		return nil
	}
	return func(agent string) ask.Addresses {
		var out ask.Addresses
		if e.externalBase != "" {
			out.Back = e.externalBase + auth.TripLanding(c.Name)
		}
		if path := cmp.Or(c.Inbound(agent), c.Inbound("")); path != "" && e.webhookBase != "" {
			out.Webhook = e.webhookBase + path
		}
		return out
	}
}

// tripOf is the connection in q's company that t is at, what its program is asked with,
// and t as it is told of it.
func (a *SeatAccessAPI) tripOf(ctx context.Context, q setupapi.AccessQuery, t trips.Trip) (
	*connection.Connection, connection.Reads, connection.Trip, error) {

	none := func(err error) (*connection.Connection, connection.Reads, connection.Trip, error) {
		return nil, connection.Reads{}, connection.Trip{}, err
	}
	c, err := connection.Of(q.Company, string(q.Kind))
	if err != nil {
		return none(err)
	}
	seats := seataccess.SeatsOf(q.Company)
	at := slices.IndexFunc(seats, func(s seataccess.Seat) bool { return s.Handle == t.Agent })
	if at < 0 {
		return none(fmt.Errorf("%w: %s", setupapi.ErrNoSuchAccessSeat, t.Agent))
	}
	ledger, err := a.engine.SeatAccessLedger()
	if err != nil {
		return none(err)
	}
	rec, held, err := ledger.SeatRecord(ctx, q.Kind, t.Agent)
	if errors.Is(err, coord.ErrUnavailable) {
		return none(fmt.Errorf("%w: %w", setupapi.ErrAccessUnavailable, err))
	}
	if err != nil {
		return none(err)
	}
	// AS THE STORE HAS IT NOW: another node may have sealed what the trip before this one
	// brought, a moment ago, and this one signs with it.
	a.engine.refreshSecrets(ctx)
	reads, err := a.engine.readsOf(string(q.Kind), q.Company)
	if err != nil {
		return none(err)
	}
	trip := connection.Trip{Name: t.Name, Agent: seats[at].SeatRef, Fleet: a.engine.FleetTime()}
	if held {
		trip.Record = &rec
	}
	return c, reads, trip, nil
}

// SetOut is where a person goes who leaves on t ([setupapi.Access]).
func (a *SeatAccessAPI) SetOut(ctx context.Context, q setupapi.AccessQuery, t trips.Trip, state string) (trips.Way, error) {
	c, reads, trip, err := a.tripOf(ctx, q, t)
	if err != nil {
		return trips.Way{}, err
	}
	way, err := c.SetOut(ctx, reads, trip, state)
	switch {
	case err != nil:
		return trips.Way{}, err
	case way.Send != nil:
		return trips.Way{URL: way.Send.URL, Form: way.Send.Fields}, nil
	}
	return trips.Way{URL: way.Open}, nil
}

// CameBack sees to what a person came back from t with, sealed as by ([setupapi.Access]).
func (a *SeatAccessAPI) CameBack(ctx context.Context, q setupapi.AccessQuery, t trips.Trip,
	query url.Values, by iam.Actor) (connection.Landed, error) {

	c, reads, trip, err := a.tripOf(ctx, q, t)
	if err != nil {
		return connection.Landed{}, err
	}
	seal, err := a.engine.sealer(by)
	if err != nil {
		return connection.Landed{}, err
	}
	return c.CameBack(ctx, reads, seal, trip, query)
}
