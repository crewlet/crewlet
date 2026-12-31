package seataccess

import (
	"cmp"
	"fmt"
	"maps"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// The company document's per-seat blocks, read as [Desired] and written back.
//
// ONE MAPPING, both directions. The reconcile reads the document through
// [DesiredOf]; the access routes' save, the "Keep the vendor's setting" action
// and the migration write it through [SetDesired]; so the lane a pass holds the
// vendor to and the lane a save wrote cannot be two spellings of one setting.

// Seat is one agent seat of the document with its blocks.
type Seat struct {
	SeatRef
	Role *config.Role
}

// SeatsOf is every agent seat in the document, in document order. A human
// seat is a person with their own accounts and is never provisioned.
func SeatsOf(c *config.Company) []Seat {
	if c == nil {
		return nil
	}
	var out []Seat
	for role := range c.EachRole() {
		// BY THE DERIVED HANDLE, the org model's key and the one every
		// sealed name is spelled from: a seat that declares none takes its
		// handle from its name.
		handle := strings.TrimSpace(role.IdentityKey())
		if role.Kind == org.KindHuman || handle == "" {
			continue
		}
		out = append(out, Seat{
			SeatRef: SeatRef{Handle: handle, Name: role.Name},
			Role:    role,
		})
	}
	return out
}

// DesiredOf is what role's block for lane asks for, and whether the block is
// there at all. An absent block is off (D9), and so is a block whose
// `enabled` is unset; the document's rules refuse the second on submit.
//
// c is the document role stands in, whose installed modules say what their own
// levels are: an unsaid level is the lane's first, on every lane that has any.
func DesiredOf(c *config.Company, role *config.Role, lane Lane) (Desired, bool) {
	if role == nil {
		return Desired{}, false
	}
	in := role.Integrations
	var d Desired
	switch lane {
	case LaneSSH:
		b := in.SSH
		if b == nil {
			return Desired{}, false
		}
		d = Desired{Enabled: config.SeatAccessOn(b.Enabled), Level: b.LevelOrDefault()}
	default:
		part, ok := in.Connections[string(lane)]
		if !ok {
			return Desired{}, false
		}
		return atConnection(c, lane, part), true
	}
	_, d.Scope = role.SeatScope(string(lane))
	return d.Keyed(), true
}

// Unchosen is what a block at a connection that says nothing asks for: what an agent with none
// is turned on with by whoever chooses nothing else for it. [DesiredOf] says none of an absent
// block, so that who turns the agent on where levels are chosen has to choose one.
func Unchosen(c *config.Company, lane Lane) Desired {
	return atConnection(c, lane, config.RoleConnection{})
}

// atConnection is what a role's part at the connection of lane asks for.
func atConnection(c *config.Company, lane Lane, part config.RoleConnection) Desired {
	d := Desired{Enabled: config.SeatAccessOn(part.Enabled), Level: strings.TrimSpace(part.Level), Scope: part.Scope, Grants: part.Grants,
		Identity: IdentityMode(part.Identity)}
	if len(part.Permissions) > 0 {
		d.Permissions = Permissions(part.Permissions)
	}
	if of, read := c.Connected(string(lane)); read && d.Level == "" && len(of.Levels()) > 0 {
		d.Level = of.Levels()[0].Value
	}
	return d.Keyed()
}

// SetDesired writes d into role's block for lane, creating the block where it
// is absent, and leaves every field the setting does not cover as it was. The
// block's `enabled` is always written, so the document states it.
func SetDesired(role *config.Role, lane Lane, d Desired) error {
	if role == nil {
		return fmt.Errorf("seataccess: no seat to write the %s setting into", lane)
	}
	d = d.Keyed()
	on := d.Enabled
	in := &role.Integrations
	switch lane {
	case LaneSSH:
		if in.SSH == nil {
			in.SSH = &config.RoleSSH{}
		}
		in.SSH.Enabled, in.SSH.Level, in.SSH.Hosts = &on, d.Level, d.Scope
	default:
		if !lane.Valid() {
			// A connection's own answers are its form's to write.
			parts := maps.Clone(in.Connections)
			if parts == nil {
				parts = map[string]config.RoleConnection{}
			}
			part := parts[string(lane)]
			part.Enabled, part.Level, part.Scope, part.Grants = &on, d.Level, d.Scope, d.Grants
			// A DRAFT THAT NAMES NO IDENTITY KEEPS THE ONE WRITTEN, and none stays none: what
			// the module says of an agent nobody chose for is its next version's to change.
			part.Identity = cmp.Or(string(d.Identity), part.Identity)
			part.Permissions = nil
			if len(d.Permissions) > 0 {
				part.Permissions = map[string]config.PermissionLevel(d.Permissions)
			}
			parts[string(lane)], in.Connections = part, parts
			return nil
		}
		return fmt.Errorf("seataccess: %q is not a lane this build manages", lane)
	}
	return nil
}

// FieldAt is the part of a seat's setting that key of lane's block holds, as [SetDesired]
// writes each, or "" for a key that is no part of it (whether the seat is on, a module's own
// answers).
func FieldAt(lane Lane, key string) RefusalField {
	if lane == LaneSSH && key == "hosts" {
		return FieldScope
	}
	if part := RefusalField(key); part.Valid() {
		return part
	}
	return ""
}
