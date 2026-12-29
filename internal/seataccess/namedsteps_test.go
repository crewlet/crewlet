package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// namingVendor is the fake vendor drawing its steps with the lane's Options,
// as a vendor whose levels are live does.
type namingVendor struct{ *seataccesstest.Vendor }

func (v namingVendor) StepsFor(in seataccess.StepsInput) []seataccess.Step {
	name := in.Want.Level
	if level, _, ok := in.Options.Level(in.Want.Level); ok {
		name = level.Name
	}
	return []seataccess.Step{{Op: in.Op, Verb: seataccess.VerbCreate, Text: "Create it as " + name,
		By: seataccess.ByCrewlet}}
}

// THE PLAN NAMES A LEVEL BY THE VENDOR'S NAME where the vendor draws with
// the lane's Options, and a vendor that does not is drawn as before.
func TestThePlanHandsTheLanesOptionsToAVendorThatNamesItsLevels(t *testing.T) {
	t.Parallel()
	in := seataccess.SeatInput{
		Seat: seataccess.SeatRef{Handle: "sre"},
		Want: map[seataccess.Lane]seataccess.Desired{
			robots: {Enabled: true, Level: "role-1"},
		},
		Options: map[seataccess.Lane]seataccess.Options{robots: {
			Levels: []seataccess.Level{{ID: "role-1", Name: "Build"}},
		}},
	}
	named := namingVendor{seataccesstest.NewVendor(robotsKind)}
	plan, err := seataccess.Plan(named, in)
	if err != nil {
		t.Fatal(err)
	}
	steps := plan[robots]
	if len(steps) != 1 || steps[0].Text != "Create it as Build" {
		t.Fatalf("steps = %+v", steps)
	}
	plain, err := seataccess.Plan(seataccesstest.NewVendor(robotsKind), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain[robots]) == 0 {
		t.Fatal("a vendor drawing without Options drew nothing")
	}
}
