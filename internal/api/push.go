package api

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/pushduty"
)

// TELLING PEOPLE WHAT IS NEW, on their devices ([pushduty]): here for the
// Advisor's reason, that what waits on a person is read through the questions
// this surface answers.

// Push is what that duty takes of the engine. The rest is the app's own: what
// waits on a person, and who they are.
type Push struct {
	Devices pushduty.Devices
	People  pushduty.People
	Records coord.PushTolds
	// Claim claims or renews the duty's lease ([engine.Engine.PushClaim]).
	Claim func(context.Context) (bool, error)
	// External is the address a message opens the dashboard at.
	External string
}

// pushOf is what the duty takes of e, or nil on a node that can send no push
// message: its dashboard has no https address ([pushdevice.Devices.Available]),
// or it has no broker to hear on who is using one.
func pushOf(boot *config.Bootstrap, e *engine.Engine) *Push {
	devices, people := e.PushDevices(), e.PeopleUsing()
	if devices == nil || people == nil || !devices.Available() {
		return nil
	}
	return &Push{Devices: devices, People: people, Records: e.Backends().Fleet, Claim: e.PushClaim(),
		External: boot.API.ExternalBase()}
}

// pushDuty is the duty over this node's sources, which are complete, or nil
// where push is.
func (a *App) pushDuty(push *Push, sources queries.Sources) (*pushduty.Duty, error) {
	if push == nil {
		return nil, nil
	}
	duty, err := pushduty.New(pushduty.Options{Devices: push.Devices, People: push.People, Records: push.Records,
		Claim: push.Claim, External: push.External, Waits: sources, As: a.guard.Person})
	if err != nil {
		return nil, fmt.Errorf("api: telling people what is new on their devices: %w", err)
	}
	return duty, nil
}
