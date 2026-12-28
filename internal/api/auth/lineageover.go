package auth

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// LineageRows is the identity rows a credential's name is resolved over, where
// they are not the ones a guard was wired with: one snapshot of them.
type LineageRows interface {
	session.Directory
	TokenDirectory
	SessionStandings
	BindingDirectory
}

// LineageSettings is what a node's own configuration says of its callers, apart
// from any row.
type LineageSettings struct {
	// Admin is `api.auth.admin`, and StepUp the step-up window in force.
	Admin  iam.AdminPosture
	StepUp time.Duration

	// Token is the Tier A entry the caller's authority rests on, by its id and
	// grants alone, zero for a caller resting on none.
	Token config.APIToken

	// Enrolling lets a session that may only enrol a second factor stand for its
	// person, for that enrolment and nothing else.
	Enrolling bool
}

// LineageSettings is this node's, for the caller of one request, whose Tier A
// entry [TierA] answers.
func (g *Guard) LineageSettings(ctx context.Context) LineageSettings {
	entry, _ := TierA(ctx)
	return LineageSettings{Admin: g.admin, StepUp: g.proof(),
		Token: config.APIToken{ID: entry.ID, Grants: entry.Grants}}
}

// LineagesOver resolves names over rows, under another node's settings: the
// principal is the one that node's guard composes from rows that hold the same.
//
// A SEAT IS TAKEN AS THE ROWS BIND IT, never checked against this node's chart,
// which may be another revision's: that node checked it at its door.
func LineagesOver(rows LineageRows, settings LineageSettings, fleet fleettime.Clock) (*Lineages, error) {
	switch {
	case rows == nil:
		return nil, errors.New("auth: a lineage resolver needs the rows it resolves over")
	case fleet.IsZero():
		return nil, errors.New("auth: a lineage resolver needs the fleet's time a credential's end " +
			"is judged on; pass the engine's FleetTime()")
	}
	clock := fleet.WithinAtMost(fleettime.WindowClockErr)
	tokens := tierATokens{}
	if settings.Token.ID != "" {
		tokens[settings.Token.ID] = settings.Token
	}
	return &Lineages{standing: rows, enrolling: settings.Enrolling, guard: &Guard{
		tokens: tokens, admin: settings.Admin, fleet: clock,
		proof:    func() time.Duration { return settings.StepUp },
		bindings: SeatBindings{Directory: rows, Chart: boundSeats{}},
		sessions: &Sessions{directory: rows, chart: boundSeats{}},
		machine:  &Tokens{directory: rows, chart: boundSeats{}, fleet: clock},
	}}, nil
}

// sessionClock is the clock a session's end is judged on: its signer's, or the
// guard's own where its session arm only reads rows ([LineagesOver]).
func (g *Guard) sessionClock() fleettime.Clock {
	if g.sessions.signer == nil {
		return g.fleet
	}
	return g.sessions.signer.Clock()
}

// boundSeats is a chart holding every seat a row binds somebody to.
type boundSeats struct{}

func (boundSeats) Seat(_ context.Context, handle string) (session.Seat, bool, error) {
	return session.Seat{Handle: handle, Kind: session.SeatKindHuman}, true, nil
}
