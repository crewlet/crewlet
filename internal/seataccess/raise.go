package seataccess

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// AsksStepUp is the one rule every write that sets an agent's access is held
// to (D10): whether moving one seat's lane from before to after needs a fresh
// step-up from a person. The Agents tab's save, its `keep` action and every
// authored write of the company document ask it.
//
// IT IS [NeedsStepUp], WHICH FAILS CLOSED: a level the offer cannot vouch for
// (unlisted, or any level of a lane whose offer could not be read) is a raise
// where a seat turns on or moves to it, so a vendor that did not answer never
// lets one through. Turning off, lowering and changing nothing never are.
//
// A LANE MANAGED OUTSIDE CREWLET IS NEVER A RAISE: the engine grants nothing
// on it ([ManagedExternal]).
func AsksStepUp(opts Options, before, after Desired) bool {
	if opts.Managed == ManagedExternal {
		return false
	}
	return NeedsStepUp(opts, before.Normalized(), after.Normalized())
}

// Raise is one agent seat's lane a write raises to an administration grant,
// or could not be told not to ([AsksStepUp]).
type Raise struct {
	Kind   integration.Kind `json:"kind"`
	Handle string           `json:"handle"`
	Lane   Lane             `json:"lane"`
}

// Offers is what each of one integration's lanes offers, for [RaisesBetween]:
// read once per integration, and only for an integration whose seats the write
// raises.
type Offers func(kind integration.Kind) map[Lane]Options

// RaisesBetween is every agent seat's lane that moving the company document
// from prior (nil for a first one) to next raises ([AsksStepUp]); managed is
// whether the operator writes it ([config.Company.SeatCredentialMode]).
//
// A KIND THE ENGINE STARTS GRANTING IS A TURN-ON FOR EVERY SEAT ON IT: with
// credentials handed in from outside a seat's setting granted nothing, so judged
// as it was, the next sync would grant that level with no person asked.
//
// WHAT THE DOCUMENT SHOWS TO BE LOWER IS NO RAISE ([config.RaisesSeatAccess]),
// even to a level that administers or where the offer could not be read: a
// unit's lead lowers an agent, and may ask nobody. So the offer is read only
// for an integration whose access the write raises.
func RaisesBetween(prior, next *config.Company, managed bool, offers Offers) []Raise {
	held := map[string]*config.Role{}
	for _, seat := range SeatsOf(prior) {
		held[seat.Handle] = seat.Role
	}
	var out []Raise
	kinds := Kinds()
	for _, name := range next.Connections() {
		kinds = append(kinds, integration.Kind(name))
	}
	for _, kind := range kinds {
		startsGranting := prior != nil &&
			prior.SeatCredentialMode(string(kind), managed) != config.SeatCredentialEngine &&
			next.SeatCredentialMode(string(kind), managed) == config.SeatCredentialEngine
		var offer map[Lane]Options
		for _, seat := range SeatsOf(next) {
			for _, lane := range LanesOf(kind) {
				after, _ := DesiredOf(next, seat.Role, lane)
				before, _ := DesiredOf(prior, held[seat.Handle], lane)
				if startsGranting {
					before = Desired{}
				} else if !config.RaisesSeatAccess(next, held[seat.Handle], seat.Role, string(lane)) {
					continue
				}
				before, after = before.Normalized(), after.Normalized()
				if before.Enabled == after.Enabled && before.SameAccess(after) {
					continue
				}
				if offer == nil {
					offer = offers(kind)
				}
				if AsksStepUp(offer[lane], before, after) {
					out = append(out, Raise{Kind: kind, Handle: seat.Handle, Lane: lane})
				}
			}
		}
	}
	return out
}

// UnreadOffers is every lane of kind as an offer nobody could read: no levels,
// so none is vouched for, and the static facts its vendor's catalog holds
// where this build registers one (GitHub's permissions, whether a lane is
// scoped and requires a scope). What [RaisesBetween]
// judges by when no vendor is asked, failing closed.
// external is a company whose credentials for kind are handed in from outside
// Crewlet ([config.Company.SeatCredentialMode]).
func UnreadOffers(kind integration.Kind, external bool) map[Lane]Options {
	vendor, registered := Lookup(kind)
	out := map[Lane]Options{}
	for _, lane := range LanesOf(kind) {
		o := Options{Lane: lane}
		if registered {
			if spec, ok := vendor.Catalog().Lane(lane); ok {
				o.Permissions = spec.Permissions
				o.Scoped, o.ScopeRequired = spec.Scoped, spec.ScopeRequired
			}
		}
		if external {
			o.Managed = ManagedExternal
		}
		out[lane] = o
	}
	return out
}
