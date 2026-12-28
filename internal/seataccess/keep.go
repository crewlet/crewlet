package seataccess

import (
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
)

// ErrNoGoogleCloudLevel refuses keeping a service account's roles that are no
// level's: different on two projects, or roles no level grants.
var ErrNoGoogleCloudLevel = errors.New("the agent's roles are not one Google Cloud level on every project: " +
	"save the level it should hold here, and Crewlet sets its roles to that")

// KeptAccess is one seat's lane as the vendor holds it, in the document's
// terms: what "Keep the vendor's setting" (after drift, D2) and "Keep off"
// (after the account was turned off at the vendor, D3) write, so the next sync
// finds nothing to restore. want is the lane as the document holds it, have
// what the vendor shows. EACH VENDOR'S SETTING IN ITS OWN TERMS:
//   - an account turned off is kept off with the access the document names, so
//     turning it back on restores that rather than nothing;
//   - Slack keeps only on or off (its scopes are its app's);
//   - an app keeps its permissions, and an account its level;
//   - a lane that narrows by scope keeps the vendor's scope.
func KeptAccess(lane Lane, want Desired, have Observed) (Desired, error) {
	kept := want.Normalized()
	kept.Enabled = have.Exists && have.Enabled
	if !kept.Enabled || lane == LaneSlack {
		return kept, nil
	}
	switch lane {
	case LaneGoogleCloud:
		if !slices.Contains(config.GoogleCloudLevels(), have.Level) {
			return Desired{}, ErrNoGoogleCloudLevel
		}
		kept.Level = have.Level
	default:
		kept.Level, kept.Permissions = have.Level, maps.Clone(have.Permissions)
	}
	if scoped(lane) {
		kept.Scope = have.Scope
	}
	return kept.Normalized(), nil
}

// scoped reports a lane that narrows by scope, by its vendor's catalog; a lane
// whose vendor this build does not register is taken as one, since the
// vendor's scope is what it shows.
func scoped(lane Lane) bool {
	vendor, ok := Lookup(lane.Kind())
	if !ok {
		return true
	}
	spec, ok := vendor.Catalog().Lane(lane)
	return !ok || spec.Scoped
}
