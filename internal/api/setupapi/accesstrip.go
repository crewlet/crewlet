package setupapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A TRIP TO THE APP and back that an agent's account waits for (package trips): the button's
// route, and what the trip's two pages have done here.

// accessTrip serves POST /setup/integrations/{kind}/access/seats/{handle}/{lane}/trip: the page
// that a person leaves from. Its address is theirs alone, for ten minutes and once, so it is
// never stored, cached or logged.
func (s *Service) accessTrip(w http.ResponseWriter, r *http.Request) {
	kind, handle, lane, ok := accessSeat(w, r)
	// WHAT COMES BACK WITH THEM IS SEALED, so it is the credential write that a rotate is.
	if !ok || !s.mayWriteCredentials(w, r) {
		return
	}
	body, err := httpjson.ReadBody(w, r, MaxBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var req struct {
		Trip string `json:"trip"`
	}
	//nolint:govet // shadow: scoped to this block; see .golangci.yml
	if err := decode(body, &req); err != nil {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
			"detail": plainjson.Unreadable("the body", err), "hint": `send {"trip": "<its name>"}`,
		})
		return
	}
	// THEIR OWN BROWSER GOES THERE AND COMES BACK, and its session is what says who they are
	// then. Nothing else that acts as somebody could finish it.
	person, how := iam.From(r.Context())
	if how != iam.Resolved || !iam.ValidSessionName(person.Via) {
		httpjson.FailWith(w, http.StatusForbidden, httpjson.CodeForbidden, map[string]string{
			"detail": "a person does this in their own browser",
			"hint":   "sign in to the dashboard and press the button on the agent's row",
		})
		return
	}
	q, ok := s.accessQuery(w, r, kind)
	if !ok {
		return
	}
	current, ok := s.accessCurrent(w, r, q)
	if !ok {
		return
	}
	seat, found := seatOf(current, handle)
	if !found || seat.Departed {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNoSuchSeat, map[string]string{
			"detail": noAgent(q.Company, kind, handle),
		})
		return
	}
	if !s.accessStays(w, r, q) {
		return
	}
	if !waitsForTrip(seat.Lanes[lane], req.Trip) {
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeInvalidInput, map[string]string{
			"detail": "this agent is not waiting for that",
			"hint":   "its row has the button while the agent is on there and its last sync waits for a person",
		})
		return
	}
	if s.trips.Base == "" {
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeNoExternalURL, map[string]string{
			"config_path": "api.external_url",
			"hint":        "set api.external_url first: it is where the app sends people back to",
		})
		return
	}
	address, err := s.trips.Start(r.Context(), trips.Trip{Connection: string(kind), Agent: seat.Handle, Name: req.Trip}, person)
	if err != nil {
		log.WarnContext(r.Context(), "setup_access_trip_unrecorded", "kind", kind, "seat", seat.Handle, "trip", req.Trip,
			"error", err.Error())
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds,
			httpjson.Detail{"reason": "that somebody sets out could not be recorded in the coordination store"})
		return
	}
	log.InfoContext(r.Context(), "setup_access_trip_begun", "kind", kind, "seat", seat.Handle, "trip", req.Trip,
		"by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
	w.Header().Set("Cache-Control", "no-store")
	httpjson.Write(w, http.StatusOK, seataccess.TripLink{URL: address})
}

// waitsForTrip reports whether an agent that is on waits for somebody to go on the trip of
// that name.
func waitsForTrip(at seataccess.LaneAnswer, name string) bool {
	return at.Desired.Enabled && at.Sync != nil && at.Sync.Error != nil && at.Sync.Error.Trip != nil && at.Sync.Error.Trip.Name == name
}

// leg is t as the fleet's company stands ([trips.Options]).
func (s *Service) leg(ctx context.Context, t trips.Trip) (trips.Leg, error) {
	kind := integration.Kind(t.Connection)
	over := func(said string) (trips.Leg, error) {
		return trips.Leg{}, &seataccess.Refusal{Said: said, Remedy: "If that was a mistake, put it back in Crewlet and begin again there"}
	}
	fc, err := s.readCompany(ctx)
	switch {
	case errors.Is(err, configapi.ErrNoActiveRevision):
		return over("Crewlet has no company any more")
	case err != nil:
		return trips.Leg{}, err
	}
	c, err := connection.Of(fc.company, t.Connection)
	switch {
	case errors.Is(err, connection.ErrNone), err == nil && !c.Made:
		return over("The company is not connected to it any more")
	case err != nil:
		return trips.Leg{}, err
	}
	trip, ok := c.Module.Trip(t.Name)
	if !ok {
		return over(c.Module.Title + " sends nobody there any more")
	}
	seats := seataccess.SeatsOf(fc.company)
	at := slices.IndexFunc(seats, func(seat seataccess.Seat) bool { return seat.Handle == t.Agent })
	if at < 0 {
		return over("The company has no agent " + t.Agent + " any more")
	}
	agent := seats[at].Label()
	vendor, ok := seataccess.VendorOf(fc.company, kind)
	if !ok {
		return over(c.Module.Title + " has no agents any more")
	}
	refs, err := fc.company.References()
	if err != nil {
		return trips.Leg{}, err
	}
	// WHERE WHAT THEY BRING WOULD BE READ BY SOMETHING ELSE, they don't bring it: a sync
	// refuses to seal there as well.
	if shared := seataccess.SharedRefusal(vendor.Catalog(), t.Agent, refs); shared != nil {
		return trips.Leg{}, shared
	}
	q := AccessQuery{Kind: kind, Company: fc.company, Roster: fc.roster, Revision: fc.revision}
	return trips.Leg{
		App: c.Module.Title, Agent: agent, Button: trip.Label,
		SetOut: func(ctx context.Context, state string) (trips.Way, error) {
			if !c.On(t.Agent) {
				return trips.Way{}, &seataccess.Refusal{Said: agent + " is not on there any more", Remedy: "Turn it on and begin again"}
			}
			var leaving *leavingError
			if err := s.stays(ctx, q); errors.As(err, &leaving) {
				return trips.Way{}, &seataccess.Refusal{Said: strings.TrimSuffix(leaving.Error(), "."),
					Remedy: "Connect it again and begin again there"}
			} else if err != nil {
				return trips.Way{}, err
			}
			return s.access.SetOut(ctx, q, t, state)
		},
		// FOR AN AGENT THAT IS OFF BY NOW AS WELL, or whose integration is being
		// disconnected: what they made for it is recorded, so that it can be taken away.
		CameBack: func(ctx context.Context, query url.Values, by iam.Actor, session string) (string, error) {
			landed, err := s.access.CameBack(ctx, q, t, query, by, session)
			s.startSync(ctx, AccessSync{
				Kind: kind, By: by, Handles: []string{t.Agent}, AfterSave: true,
				Asks: []SeatAsk{{Handle: t.Agent, Lane: seataccess.Lane(kind), Ask: seataccess.Ask{Back: true, Brought: landed.Brought}}},
			})
			return landed.Then, err
		},
	}, nil
}
