package module

import (
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/words"
)

// PermissionLevel is how much of one of an app's permissions an agent holds. The zero
// value is no access, and the document leaves such a one out.
type PermissionLevel string

// The two there are, least first.
const (
	PermissionRead  PermissionLevel = "read"
	PermissionWrite PermissionLevel = "write"
)

// Valid reports whether l is one of the two.
func (l PermissionLevel) Valid() bool { return l == PermissionRead || l == PermissionWrite }

// Label is what a person calls it: "Read-only", "Read and write", or "No access" for
// an absent one.
func (l PermissionLevel) Label() string {
	switch l {
	case PermissionRead:
		return "Read-only"
	case PermissionWrite:
		return "Read and write"
	default:
		return "No access"
	}
}

// Rank is its place: no access, read, write.
func (l PermissionLevel) Rank() int {
	switch l {
	case PermissionRead:
		return 1
	case PermissionWrite:
		return 2
	default:
		return 0
	}
}

// Permission is one an agent holds for reading, for writing or not at all, at a vendor
// whose apps have no levels.
type Permission struct {
	// Key is what the vendor's API calls it, and Label what its settings page does.
	Key   string
	Label string

	// WriteOnly is one the vendor does not give for reading, and Administers one whose
	// writing nobody gives without signing in again.
	WriteOnly   bool
	Administers bool

	// Needs is what it does nothing without, and Because why.
	Needs   []PermissionNeed
	Because string
}

// PermissionNeed is another permission, at that level or more.
type PermissionNeed struct {
	Key   string
	Level PermissionLevel
}

// Offers reports whether an agent can hold p at level.
func (p Permission) Offers(level PermissionLevel) bool {
	return level == PermissionWrite || level == PermissionRead && !p.WriteOnly
}

// maxAppPermissions is what one form still shows whole, one under another.
const maxAppPermissions = 40

// Permissions are the ones an agent is given one by one, in the file's order, and none
// for a module that has levels or neither.
func (d *Definition) Permissions() []Permission {
	if d.Agent == nil || d.Agent.Access == nil {
		return nil
	}
	return d.Agent.Access.Permissions
}

// Permission is the one with that key.
func (d *Definition) Permission(key string) (Permission, bool) {
	all := d.Permissions()
	i := slices.IndexFunc(all, func(p Permission) bool { return p.Key == key })
	if i < 0 {
		return Permission{}, false
	}
	return all[i], true
}

// Carries is all that the credential of an agent with these permissions is asked for
// with: those, and what each one has ([Access.Always]).
func (d *Definition) Carries(held map[string]PermissionLevel) map[string]PermissionLevel {
	out := map[string]PermissionLevel{}
	if d.Agent != nil && d.Agent.Access != nil {
		maps.Copy(out, d.Agent.Access.Always)
	}
	for key, level := range held {
		if level.Valid() {
			out[key] = level
		}
	}
	return out
}

// Lacking is what stands in the way of an agent holding these: each one whose need they
// do not have, in the file's words.
func (d *Definition) Lacking(held map[string]PermissionLevel) []Fault {
	var out []Fault
	for _, p := range d.Permissions() {
		if held[p.Key].Rank() == 0 {
			continue
		}
		for _, need := range p.Needs {
			if held[need.Key].Rank() < need.Level.Rank() {
				with, _ := d.Permission(need.Key)
				out = append(out, Fault{Setting: p.Key, Says: p.Label + " needs " + with.Label + " at " + need.Level.Label() + ": " + p.Because})
			}
		}
	}
	return out
}

// PermissionWords is what a person reads of these, in the file's order: "Contents: Read
// and write, Issues: Read-only".
func (d *Definition) PermissionWords(held map[string]PermissionLevel, keys []string) string {
	var out []words.Said
	for _, p := range d.Permissions() {
		if slices.Contains(keys, p.Key) {
			out = append(out, words.Said(p.Label+": "+held[p.Key].Label()))
		}
	}
	return words.And(out)
}

// appPermissions reads what is given one by one.
func (a at) appPermissions() []Permission {
	var out []Permission
	a.named(maxAppPermissions, func(key string, v at) {
		p := Permission{Key: key}
		v.object(keys{
			"label": func(v at) { p.Label = v.phrase(maxLabel) },
			"only":  func(v at) { p.WriteOnly = v.writes() },

			"administers": func(v at) { p.Administers = v.writes() },
			"needs": func(v at) {
				v.named(maxAppPermissions, func(key string, v at) {
					p.Needs = append(p.Needs, PermissionNeed{Key: key, Level: oneOf(v, permissionLevels)})
				})
			},
			"because": func(v at) { p.Because = v.phrase(maxHint) },
		}, "label")
		if (p.Needs == nil) != (p.Because == "") {
			v.fail("says needs and because together: which permission it does nothing without, and why")
		}
		out = append(out, p)
	})
	if out == nil && a.node.Kind == yaml.MappingNode {
		a.fail("has no permission: name each one an agent can be given")
	}
	return out
}

var permissionLevels = []PermissionLevel{PermissionRead, PermissionWrite}

// writes reads the one word there is for a rule about writing.
func (a at) writes() bool {
	return oneOf(a, []PermissionLevel{PermissionWrite}) == PermissionWrite
}

func (a at) always() map[string]PermissionLevel {
	out := map[string]PermissionLevel{}
	a.named(maxAppPermissions, func(key string, v at) { out[key] = oneOf(v, permissionLevels) })
	return out
}

// settleAppPermissions holds what is given one by one to what else the file says of an
// agent, and each to the others.
func (r *reader) settleAppPermissions(acc *Access) {
	if acc.Permissions == nil {
		if acc.Always != nil {
			r.access.fail("says under always what every agent has beside its permissions, and has no permissions")
		}
		return
	}
	switch {
	case !acc.makes():
		r.access.fail("gives permissions one by one, and only the program can read back which ones an account holds: write by: %s", ByProgram)
	case acc.Levels != nil || acc.Listed:
		r.access.fail("has levels, and gives permissions one by one: an agent has the one or the other")
	}
	of := &Definition{Agent: &Agent{Access: acc}}
	for _, p := range acc.Permissions {
		for _, need := range p.Needs {
			with, there := of.Permission(need.Key)
			switch {
			case !there || need.Key == p.Key:
				r.access.fail("says that %q needs %q, which is no other permission here", p.Key, need.Key)
			case need.Level.Valid() && !with.Offers(need.Level):
				r.access.fail("says that %q needs %q at %s, which nobody can be given", p.Key, need.Key, need.Level)
			}
		}
		if acc.Always[p.Key] != "" {
			r.access.fail("has %q under always, and lets a person choose it", p.Key)
		}
	}
}
