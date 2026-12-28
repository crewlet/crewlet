package advisor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// AccessKey is one grant an agent may ask a person for, from a closed list
// (ADR-0118). It is also the id of the option that grants it, so a decision
// names the grant and nothing else: the change is built here, from the
// company document, for the agent that asked, never from words it wrote.
type AccessKey string

// AccessPrefix begins every [AccessKey], so a reader tells a grant option
// from any other option by its id: an id no other decision may use.
const AccessPrefix = decision.ReservedOptionPrefix

// AccessHealth is the grant of the engine's health tools. Every other grant is
// one permission at one level ([PermissionKey]), derived from what the company's
// integrations give an agent one by one rather than listed by hand.
const AccessHealth AccessKey = "grant-health"

// PermissionKey is the grant of permission at level where lane gives its agents
// permissions one by one: `grant-<lane>-<permission>-<level>`. No lane, permission or
// level holds a hyphen, so a key is read back in one way.
func PermissionKey(lane seataccess.Lane, permission string, level config.PermissionLevel) AccessKey {
	return AccessKey(AccessPrefix + string(lane) + "-" + permission + "-" + string(level))
}

// accessGrant is one key's meaning: what it lets an agent do, whether a seat
// holds it, and the fields of the seat's entity that grant it.
type accessGrant struct {
	// does finishes "Allow <agent> to ..." and "<agent> can ...".
	does string
	// place is where an administrator sets it, "" for one no integration holds.
	place string
	// takes reports whether a seat can be granted it at all, and held whether it has it.
	takes, held func(seat *config.Role) bool
	// set is the top-level fields of the role entity that grant it to seat, and
	// merge the nested ones; either may be nil.
	set, merge func(seat *config.Role) map[string]any
}

var healthGrant = accessGrant{
	does:  "watch the engine's health and wake on its alarms",
	takes: func(*config.Role) bool { return true },
	held:  func(s *config.Role) bool { return s.HealthTools },
	set:   func(*config.Role) map[string]any { return map[string]any{"health_tools": true} },
}

// permissionGrant is the grant of permission p at level on lane, which the seat must
// have on already: that field and whatever p needs, merged into the seat's entity as
// the person's preview reads it.
func permissionGrant(c *config.Company, spec seataccess.LaneSpec, p seataccess.PermissionSpec,
	level config.PermissionLevel) accessGrant {

	lane, name := spec.Lane, seataccess.LaneNameIn(c, spec.Lane)
	wants := map[string]config.PermissionLevel{p.Key: level}
	does := "hold the " + p.Name + " permission on " + name + " at " + level.Label()
	for _, need := range spec.Needs(p.Key) {
		wants[need.Key] = need.Level
		does += ", with " + spec.PermissionName(need.Key) + " at " + need.Level.Label() + ", which it needs"
	}
	has := func(s *config.Role) seataccess.Desired {
		held, _ := seataccess.DesiredOf(c, s, lane)
		return held
	}
	return accessGrant{
		does:  does,
		place: seataccess.GrantPlaceAt(seataccess.KindNameIn(c, lane.Kind())),
		takes: func(s *config.Role) bool { return has(s).Enabled },
		held:  func(s *config.Role) bool { return has(s).Permissions[p.Key].Rank() >= level.Rank() },
		merge: func(s *config.Role) map[string]any {
			held, fields := has(s).Permissions, map[string]any{}
			for key, at := range wants {
				if held[key].Rank() < at.Rank() {
					fields[key] = string(at)
				}
			}
			return map[string]any{"integrations": map[string]any{string(lane): map[string]any{"permissions": fields}}}
		},
	}
}

// ErrAccessHeld is a grant the seat holds already; ErrAccessNotTakable one it
// cannot be given (a permission where the agent is off); ErrAccessUnknown a key the
// company has no such access for; ErrAccessNoSeat an asker that is no agent of it.
var (
	ErrAccessHeld       = errors.New("advisor: the agent already has this access")
	ErrAccessNotTakable = errors.New("advisor: the agent has nothing this access could be added to")
	ErrAccessUnknown    = errors.New("advisor: no such access")
	ErrAccessNoSeat     = errors.New("advisor: no such agent")
)

// PermissionLanes are the lanes of c's that give their agents permissions one by one,
// so the ones an agent may ask a permission at one level on.
func PermissionLanes(c *config.Company) []seataccess.LaneSpec {
	var out []seataccess.LaneSpec
	for _, v := range seataccess.VendorsOf(c) {
		for _, spec := range v.Catalog().Lanes {
			if len(spec.Permissions) > 0 {
				out = append(out, spec)
			}
		}
	}
	return out
}

// grantOf is what k means in c.
func grantOf(c *config.Company, k AccessKey) (accessGrant, bool) {
	if k == AccessHealth {
		return healthGrant, true
	}
	rest, reserved := strings.CutPrefix(string(k), AccessPrefix)
	parts := strings.Split(rest, "-")
	if !reserved || len(parts) != 3 {
		return accessGrant{}, false
	}
	level := config.PermissionLevel(parts[2])
	for _, spec := range PermissionLanes(c) {
		if string(spec.Lane) != parts[0] {
			continue
		}
		for _, p := range spec.Permissions {
			if p.Key == parts[1] && p.Offers(level) {
				return permissionGrant(c, spec, p, level), true
			}
		}
	}
	return accessGrant{}, false
}

// Known reports whether k is an access c's agents may ask for.
func (k AccessKey) Known(c *config.Company) bool {
	_, ok := grantOf(c, k)
	return ok
}

// Does is what the grant lets an agent of c's do, to finish "Allow <agent> to ...".
func (k AccessKey) Does(c *config.Company) string {
	g, _ := grantOf(c, k)
	return g.does
}

// Place is where in Crewlet an administrator sets the integration grant k is
// part of ([seataccess.GrantPlaceAt]), "" for a grant no integration holds.
func (k AccessKey) Place(c *config.Company) string {
	g, _ := grantOf(c, k)
	return g.place
}

// CanAsk reports whether c's agent seat with handle may ask for k: a key it does not
// hold, on something it has, or the error saying why not.
func CanAsk(c *config.Company, handle string, k AccessKey) error {
	_, _, err := asked(c, handle, k)
	return err
}

func asked(c *config.Company, handle string, k AccessKey) (accessGrant, seataccess.Seat, error) {
	g, ok := grantOf(c, k)
	if !ok {
		return accessGrant{}, seataccess.Seat{}, ErrAccessUnknown
	}
	for _, seat := range seataccess.SeatsOf(c) {
		switch {
		case seat.Handle != handle:
			continue
		case !g.takes(seat.Role):
			return g, seat, ErrAccessNotTakable
		case g.held(seat.Role):
			return g, seat, ErrAccessHeld
		}
		return g, seat, nil
	}
	return g, seataccess.Seat{}, fmt.Errorf("%w: %q", ErrAccessNoSeat, handle)
}

// AccessFix is the fix that grants k to the agent seat with handle, built from
// c as the config surface reads it: one entity change, previewed and sent by
// a person (ADR-0115), never applied here.
func AccessFix(c *config.Company, handle string, k AccessKey) (Fix, error) {
	g, seat, err := asked(c, handle, k)
	if err != nil {
		return Fix{}, err
	}
	change := Change{Entity: EntityRoles, ID: handle, Set: map[string]any{},
		Summary: fmt.Sprintf("Allow %s to %s", handle, g.does)}
	if g.set != nil {
		change.Set = g.set(seat.Role)
	}
	if g.merge != nil {
		change.Merge = g.merge(seat.Role)
	}
	allow := fmt.Sprintf("Allow %s to %s", seat.Name, g.does)
	return Fix{
		Kind: FixConfigChange, Sentence: allow + ".",
		Unchanged: fmt.Sprintf("%s gets no other new access.", seat.Name),
		Options:   []Option{{Label: allow, Change: change}},
	}, nil
}
