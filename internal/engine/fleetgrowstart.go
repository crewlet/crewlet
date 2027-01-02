package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// A GROWTH IS BEGUN BY ITS RECORD, as a removal is: the server that keeps the data finds it and sees to the rest (fleetgrowduty.go). It is
// looked at once more as it begins, since what was in order an hour ago may not be.

// FleetGrowthOrder is a growth that somebody has begin.
type FleetGrowthOrder struct {
	FleetGrowthAsk
	// Now is that none of the three waits for its agents' work. Of a growth that is under way it is added to that.
	Now bool
	By  iam.Actor
}

// FleetGrowthStarted is a growth as it was begun.
type FleetGrowthStarted struct {
	Growth FleetGrowthView `json:"growth"`
	// Again is that it was under way already.
	Again bool `json:"again"`
	// Warnings are sentences on what whoever asks should know beforehand, and StillSeconds is about how long the company stands still. A
	// growth that is under way says neither again.
	Warnings     []string `json:"warnings"`
	StillSeconds int      `json:"still_seconds"`
}

// FleetGrowthView is a growth as the operator surfaces say it.
type FleetGrowthView struct {
	ID      string                    `json:"id"`
	Keeper  string                    `json:"keeper"`
	Servers []coord.FleetGrowthServer `json:"servers"`
	Port    int                       `json:"port"`
	Now     bool                      `json:"now"`

	// By, ByKind and OperatorID are who asked for it, and At is when.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	At         time.Time     `json:"at"`

	// Step is how far it has come, Since when it last came further, Waits what it waits for since and Why what it failed by, each of the
	// two as a sentence's words.
	Step  coord.FleetGrowthStep `json:"step"`
	Since time.Time             `json:"since"`
	Waits string                `json:"waits,omitempty"`
	Why   string                `json:"why,omitempty"`
}

func viewOfFleetGrowth(g coord.FleetGrowth) FleetGrowthView {
	return FleetGrowthView{ID: g.ID, Keeper: g.Keeper, Servers: g.Servers, Port: g.Port, Now: g.Now, By: g.By, ByKind: g.ByKind,
		OperatorID: g.OperatorID, At: g.At, Step: g.Step, Since: g.Since.Shown(), Waits: g.Waits, Why: g.Why}
}

var (
	// ErrFleetGrows is a growth onto other servers than the one that is under way.
	ErrFleetGrows = errors.New("engine: the company is growing already")

	// ErrFleetNotGrowing is a growth to call off where none is under way.
	ErrFleetNotGrowing = errors.New("engine: the company isn't growing")

	// ErrFleetGrowthMoved is a growth that came further each time it was to be changed: ask again.
	ErrFleetGrowthMoved = errors.New("engine: the company's growth changed meanwhile")

	// ErrFleetGrowthUnanswered is a write that nobody answered, so that it may stand all the same.
	ErrFleetGrowthUnanswered = errors.New("engine: whether the company's growth was kept isn't known")

	// ErrFleetGrowthUnread is that nobody could read whether the company is growing.
	ErrFleetGrowthUnread = errors.New("engine: whether the company is growing couldn't be read")
)

// FleetGrowthRefused is a growth that something speaks against.
type FleetGrowthRefused struct {
	// Whys are sentences on what does.
	Whys []string `json:"whys"`
}

func (r *FleetGrowthRefused) Error() string {
	return "engine: the company can't grow onto these servers: " + strings.Join(r.Whys, " ")
}

// growTries is how often a growth that is under way is changed anew where the record has moved, for [removalTries]'s reason.
const growTries = removalTries

// Last is the last growth that was asked for, nil where none ever was.
func (g *FleetGrowing) Last(ctx context.Context) (*FleetGrowthView, error) {
	is, found, err := g.e.backends.Fleet.FleetGrowth(ctx)
	if err != nil || !found {
		return nil, unreadFleetGrowth(err)
	}
	view := viewOfFleetGrowth(is)
	return &view, nil
}

func unreadFleetGrowth(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrFleetGrowthUnread, err)
}

// Start has the company grow as o says. Refused it is a [*FleetGrowthRefused] or one of the errors above.
func (g *FleetGrowing) Start(ctx context.Context, o FleetGrowthOrder) (FleetGrowthStarted, error) {
	ask, err := o.checked(g.e.id)
	if err != nil {
		return FleetGrowthStarted{}, err
	}
	was, _, err := g.e.backends.Fleet.FleetGrowth(ctx)
	if err != nil {
		return FleetGrowthStarted{}, unreadFleetGrowth(err)
	}
	if was.Version != 0 && !was.Step.Over() {
		return g.again(ctx, ask, o)
	}
	said, err := g.Look(ctx, ask)
	switch {
	case err != nil:
		return FleetGrowthStarted{}, err
	case !said.Ready:
		return FleetGrowthStarted{}, &FleetGrowthRefused{Whys: said.Whys}
	}
	clock := g.e.FleetTime().Pinned()
	is, err := g.keep(ctx, coord.FleetGrowth{ID: uuid.NewString(), Keeper: g.e.id, Servers: said.Servers, Port: said.Port, Now: o.Now,
		By: o.By.Name, ByKind: o.By.Kind, OperatorID: o.By.OperatorID, At: coord.CutAt(clock), Step: coord.FleetGrowthPrepares,
		Since: clock.Started(), Extra: was.Extra, Version: was.Version})
	if err != nil {
		return FleetGrowthStarted{}, err
	}
	log.WarnContext(ctx, "fleet_growth_asked", "growth", is.ID, "servers", is.Servers, "port", is.Port, "now", is.Now, "by", is.By,
		"by_kind", string(is.ByKind), "operator_id", is.OperatorID)
	return FleetGrowthStarted{Growth: viewOfFleetGrowth(is), Warnings: said.Warnings, StillSeconds: said.StillSeconds}, nil
}

// again is the growth that is under way, asked for once more: what o adds to it is that nobody waits for any work.
func (g *FleetGrowing) again(ctx context.Context, ask FleetGrowthAsk, o FleetGrowthOrder) (FleetGrowthStarted, error) {
	is, err := g.change(ctx, func(is *coord.FleetGrowth) error {
		if two := slices.Sorted(slices.Values(othersOf(*is))); !slices.Equal(two, ask.With) {
			return fmt.Errorf("%w, onto %s", ErrFleetGrows, strings.Join(two, " and "))
		}
		is.Now = is.Now || o.Now
		return nil
	})
	if err != nil {
		return FleetGrowthStarted{}, err
	}
	return FleetGrowthStarted{Growth: viewOfFleetGrowth(is), Again: true, Warnings: []string{}}, nil
}

// Stop calls off the growth that is under way, for by. IT CAN BE UNTIL THE ONE SERVER GOES DOWN, and whoever has this engine do it has one
// that runs: its servers go on, or come back, with the settings that they have.
func (g *FleetGrowing) Stop(ctx context.Context, by iam.Actor) (FleetGrowthView, error) {
	is, err := g.change(ctx, func(is *coord.FleetGrowth) error {
		is.Step, is.Waits, is.Why = coord.FleetGrowthFailed, "", coord.FitText("called off by "+by.Name, coord.MaxFleetGrowthSaysBytes)
		is.Since = g.e.FleetTime().Started()
		return nil
	})
	if err != nil {
		return FleetGrowthView{}, err
	}
	log.WarnContext(ctx, "fleet_growth_called_off", "growth", is.ID, "by", by.Name, "by_kind", string(by.Kind), "operator_id", by.OperatorID)
	return viewOfFleetGrowth(is), nil
}

// change has the growth that is under way be as to makes it, judged anew where the keeper has written meanwhile.
func (g *FleetGrowing) change(ctx context.Context, to func(*coord.FleetGrowth) error) (is coord.FleetGrowth, err error) {
	for range growTries {
		is, _, err = g.e.backends.Fleet.FleetGrowth(ctx)
		switch {
		case err != nil:
			return is, unreadFleetGrowth(err)
		case is.Version == 0 || is.Step.Over():
			return is, ErrFleetNotGrowing
		}
		if err = to(&is); err != nil {
			return is, err
		}
		if is, err = g.keep(ctx, is); !errors.Is(err, ErrFleetGrowthMoved) {
			break
		}
	}
	return is, err
}

func (g *FleetGrowing) keep(ctx context.Context, is coord.FleetGrowth) (coord.FleetGrowth, error) {
	kept, ok, err := g.e.backends.Fleet.SetFleetGrowth(ctx, is)
	switch {
	case errors.Is(err, coord.ErrInvalidFleetGrowth):
		return is, fmt.Errorf("engine: keep the company's growth: %w", err)
	case err != nil:
		return is, fmt.Errorf("%w: %w", ErrFleetGrowthUnanswered, err)
	case !ok:
		return is, ErrFleetGrowthMoved
	}
	return kept, nil
}
