package seataccess

import "maps"

// KeptAccess is one seat's lane as the vendor holds it, in the document's
// terms: what "Keep the vendor's setting" (after drift, D2) and "Keep off"
// (after the account was turned off at the vendor, D3) write, so the next sync
// finds nothing to restore. want is the lane as the document holds it, have
// what the vendor shows. EACH VENDOR'S SETTING IN ITS OWN TERMS:
//   - an account turned off is kept off with the access the document names, so
//     turning it back on restores that rather than nothing;
//   - an app keeps its permissions, and an account its level;
//   - a lane that narrows by scope keeps the vendor's scope.
func KeptAccess(lane Lane, want Desired, have Observed) Desired {
	kept := want.Normalized()
	kept.Enabled = have.Exists && have.Enabled
	if !kept.Enabled {
		return kept
	}
	kept.Level, kept.Permissions = have.Level, maps.Clone(have.Permissions)
	if scoped(lane) {
		kept.Scope = have.Scope
	}
	return kept.Normalized()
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
