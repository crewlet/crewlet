package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// FleetTimeWait bounds how long GET /fleet/time waits for this node's clock
// to be measured against the fleet's: two beats, since a node measures from
// two of its own clock rows and so first at its second beat
// (statelog.PositionHeartbeat apart). A node still unmeasured past that has
// missed a beat, which waiting on a request does not mend; the caller is sent
// back a beat later. The CLI's client waits this long plus its own bound.
const FleetTimeWait = 2 * statelog.PositionHeartbeat

// fleetTimeRetry is the Retry-After of a stamp the wait ran out on: one beat,
// the soonest the measure can change.
var fleetTimeRetry = httpjson.RetrySeconds(statelog.PositionHeartbeat)

// FleetTimeAnswer is GET /fleet/time's answer: an instant on the fleet's
// time, stamped at the latest edge of this node's measure, for the caller to
// record as when something happened ([fleettime.Happened]).
type FleetTimeAnswer struct {
	Happened fleettime.Happened `json:"happened"`
}

// serveFleetTime answers GET /fleet/time: the CLI's stamp of a login it
// installs on a host beside a running node, so another node orders it on the
// fleet's time rather than this host's clock.
//
// THE BOUND IS THE SERVER'S, never the client's context alone: a client that
// waits for ever would hold a request open on a node whose beat has stopped.
func (a *App) serveFleetTime(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), FleetTimeWait)
	defer cancel()
	at, err := a.fleet.Happened(ctx)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, FleetTimeAnswer{Happened: at})
	case r.Context().Err() != nil:
		// The caller left; nobody reads an answer.
	case errors.Is(err, context.DeadlineExceeded):
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, fleetTimeRetry, httpjson.Detail{
			"detail": "this node's clock is not measured against the fleet's within " +
				fleettime.WindowClockErr.String() + ", so it cannot stamp an instant another node orders",
			"hint": "ask again shortly; if this persists, the node's log says why (clock_unmeasured), " +
				"or ask another node with -api",
		})
	default:
		log.ErrorContext(r.Context(), "fleet_time_failed", "error", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
	}
}
