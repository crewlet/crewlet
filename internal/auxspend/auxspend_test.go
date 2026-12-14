package auxspend_test

import (
	"context"
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// AN UNATTRIBUTED CALL IS REFUSED, not filed as "unknown": the zero attribution
// names no stage and no purpose, and spend filed under neither is a row every
// breakdown shows and nobody can place.
func TestAnUnattributedCallIsRefused(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]auxspend.Use{
		"the zero value":     {},
		"no purpose":         {Stage: types.AuxStageTurn},
		"an unknown purpose": {Stage: types.AuxStageTurn, Purpose: "a_later_worker"},
		"no stage":           {Purpose: types.AuxWakeTriage},
		// A TURN'S METER ON THE BACKGROUND STAGE would hold a pass that
		// serves no turn on a meter nothing asks again.
		"a background pass carrying a turn's meter": {Stage: types.AuxStageBackground,
			Purpose: types.AuxProviderProbe, Budget: openBudget{}},
	} {
		if err := use.Validate(); !errors.Is(err, auxspend.ErrUnattributed) {
			t.Errorf("%s: Validate = %v, want ErrUnattributed", name, err)
		}
	}
	ok := auxspend.Use{Stage: types.AuxStageTurn, Purpose: types.AuxWakeTriage, TurnID: "t-1",
		Budget: openBudget{}}
	if err := ok.Validate(); err != nil {
		t.Errorf("a turn's call with its meter: %v", err)
	}
	asked := auxspend.Use{Stage: types.AuxStageOperator, Purpose: types.AuxAssistantTitle,
		TurnID: "t-1", Budget: openBudget{}}
	if err := asked.Validate(); err != nil {
		t.Errorf("a person's assistant call with its turn's meter: %v", err)
	}
}

// openBudget is a turn's meter that holds nothing and records nothing.
type openBudget struct{}

func (openBudget) Held(context.Context) error                         { return nil }
func (openBudget) Record(context.Context, int, fleettime.Clock) error { return nil }
