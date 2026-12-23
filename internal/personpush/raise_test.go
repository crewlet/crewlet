package personpush

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// leads is a chart in which one seat leads one unit, unread while down.
type leads struct {
	authz.NoChart
	lead, unit string
	down       bool
}

func (c leads) LeadsUnit(_ context.Context, actor, unit string) (bool, error) {
	if c.down {
		return false, authz.ErrNoChart
	}
	return actor == c.lead && unit == c.unit, nil
}

// A SPENT LIMIT IS TOLD TO WHO CAN RAISE IT: an administrator any, a lead those
// of the seats they lead, and nobody else. A step-up long past does not hide it,
// and a chart that cannot be read is no "no".
//
// Mutation: decide it at the write's own proof, and an administrator away since
// yesterday is not told the company has stopped.
func TestWhoMayRaiseASpentLimit(t *testing.T) {
	t.Parallel()
	// Nobody here has confirmed who they are lately.
	person := func(seat string, grants ...iam.Grant) iam.Principal {
		return iam.Principal{ID: uuid.New(), Login: seat + ".login", Kind: iam.KindPerson, Seat: seat,
			Stage: iam.StageActive, Grants: grants}
	}
	chart := leads{lead: "eng-lead", unit: "engineering"}
	clock := fleettime.New(nil, nil)
	for _, tc := range []struct {
		name         string
		who          iam.Principal
		handle, unit string
		want         bool
	}{
		{"an administrator, the company's", person("ana", iam.GrantAdmin), "", "", true},
		{"an administrator, a seat's", person("ana", iam.GrantAdmin), "dev", "engineering", true},
		{"a lead, a seat they lead", person("eng-lead"), "dev", "engineering", true},
		{"a lead, a seat of another unit", person("eng-lead"), "writer", "marketing", false},
		{"a lead, the company's", person("eng-lead"), "", "", false},
		{"a colleague, a seat's", person("cy"), "dev", "engineering", false},
	} {
		got, err := MayRaise(t.Context(), tc.who, tc.handle, tc.unit, chart, clock)
		if err != nil || got != tc.want {
			t.Errorf("%s: may raise it %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	chart.down = true
	if got, err := MayRaise(t.Context(), person("eng-lead"), "dev", "engineering", chart, clock); err == nil || got {
		t.Errorf("over a chart nobody can read a lead may raise it: %v, %v; want an error", got, err)
	}
	admin := person("ana", iam.GrantAdmin)
	if got, err := MayRaise(t.Context(), admin, "dev", "engineering", chart, clock); err != nil || !got {
		t.Errorf("over a chart nobody can read an administrator may raise it: %v, %v; want they may", got, err)
	}
}
