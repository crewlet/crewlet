package seataccess_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// WHAT A PERMISSION NEEDS IS FOLLOWED TO ITS END, each once at the most any of them asks
// for, so a grant of one is a set the module's own rule admits. Two that need each other
// end it too.
func TestWhatAPermissionNeedsIsFollowedToItsEnd(t *testing.T) {
	t.Parallel()
	need := func(key string, level seataccess.Access) seataccess.PermissionNeed {
		return seataccess.PermissionNeed{Key: key, Level: level}
	}
	lane := seataccess.LaneSpec{Permissions: []seataccess.PermissionSpec{
		{Key: "deploy", Name: "Deploys", Needs: []seataccess.PermissionNeed{
			need("code", seataccess.AccessRead), need("runs", seataccess.AccessWrite)}},
		{Key: "runs", Name: "Runs", Needs: []seataccess.PermissionNeed{need("code", seataccess.AccessWrite)}},
		{Key: "code", Name: "Code", Needs: []seataccess.PermissionNeed{need("deploy", seataccess.AccessRead)}},
		{Key: "alone", Name: "Alone"},
	}}
	want := []seataccess.PermissionNeed{need("code", seataccess.AccessWrite), need("runs", seataccess.AccessWrite)}
	if got := lane.Needs("deploy"); !slices.Equal(got, want) {
		t.Errorf("deploying needs %v, want %v", got, want)
	}
	if got := lane.Needs("alone"); got != nil {
		t.Errorf("one that needs nothing needs %v", got)
	}
}
