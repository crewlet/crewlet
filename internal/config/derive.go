package config

import (
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
)

// Derived is the hierarchy the engine derives from a company document, as data:
// every conclusion a reader would otherwise reach again by re-implementing the
// org model.
//
// # Why the engine says it rather than a client working it out
//
// Each rule is one a second implementation gets wrong: a handle is a slug with
// Go's own case mapping, a root seat carrying `unit:` moves into that unit, a
// lead and a channel cascade to child units that set none, a `manages` entry
// naming a unit stands for its seats, a lead manages the members nobody else
// manages, and the primary manager is the first seat listing one. Every list is
// null when empty, as Go marshals a nil slice.
type Derived struct {
	// Seats is every seat, in the engine's own order (root seats first, then
	// each unit's subtree), which is the order the primary manager is chosen
	// in.
	Seats []DerivedSeat `json:"seats"`
	// Units is every unit, depth first, parents before children.
	Units []DerivedUnit `json:"units"`
	// SeatSettings is every setting of the company's integrations that holds a
	// seat's handle, so a client taking a seat away, or giving it another handle,
	// knows where else it may be named. Omitted where there is no document to have
	// written one in, as a seat's Path is.
	SeatSettings []SeatSetting `json:"seat_settings,omitempty"`
}

// SeatSetting is one setting that holds an agent's handle. It says where the answer
// is written and never what it is, which the document does.
type SeatSetting struct {
	// Path is the keys down to the answer: from the company, or from each seat
	// where PerSeat says every one has its own.
	Path    []string `json:"path"`
	PerSeat bool     `json:"per_seat"`
	// Integration and Label are how a person reads which one it is.
	Integration string `json:"integration"`
	Label       string `json:"label"`
	// Optional is a setting that may be left without an answer, and None the words
	// for the answer [module.NoAgent], where it takes that.
	Optional bool   `json:"optional"`
	None     string `json:"none,omitempty"`
}

// DerivedSeat is one seat as the engine runs it.
type DerivedSeat struct {
	// Path is where the seat was written in the document (units[0].roles[1]),
	// even when its `unit:` reference moved it. Omitted where there is no
	// document to point into; see [Derived.WithoutPaths].
	Path string `json:"path,omitempty"`
	// Handle is the seat's identity: its declared handle, or the slug of its
	// name.
	Handle string `json:"handle"`
	Name   string `json:"name"`
	// Kind is agent or human, never empty: an unannotated seat is an agent.
	Kind string `json:"kind"`
	// UnitPath is the authored path of the unit the seat sits in once root
	// seats are placed, and empty for a seat at the root. Omitted with Path.
	UnitPath string `json:"unit_path,omitempty"`
	// PlacedByRef is a seat written at the root that its `unit:` reference
	// moved into a unit.
	//
	// A FACT ABOUT A DOCUMENT, so ABSENT rather than false for an organisation
	// derived without one: it says where a seat was WRITTEN versus where it
	// ended up, and a built organisation records no such thing. A POINTER for
	// that reason: "not moved" and "no document to move it in" differ, and a
	// bool collapses them. See [DeriveFrom], which sets it on nothing, and
	// [Derived.WithoutPaths].
	PlacedByRef *bool `json:"placed_by_ref,omitempty"`
	// Manager is the handle of the primary manager, the first seat in
	// engine order whose manages lists this one ([org.Organization.Manager]),
	// and empty for a seat nobody manages.
	Manager string `json:"manager"`
	// Managers is every seat whose manages lists this one once unit
	// references are expanded, in engine order, the primary manager first.
	Managers []string `json:"managers"`
	// Reports is the handles of the seats this one manages, explicit and
	// automatic, in the order its normalized manages list holds them. An
	// entry naming nothing is not a report.
	Reports []string `json:"reports"`
	// AutoReports is the subset of Reports this seat manages because it leads
	// their unit, not because anyone wrote it.
	AutoReports []string `json:"auto_reports"`
}

// DerivedUnit is one unit as the engine runs it.
type DerivedUnit struct {
	// Path is where the unit was written. Omitted with a seat's.
	Path string `json:"path,omitempty"`

	// ID is the unit's KEY (its `id`, or its name where it declares none),
	// which every reference in the document resolves: a `manages:` entry, a
	// seat's `unit:`, and the unit column on every stored row.
	//
	// IT IS ON THE PROJECTION BECAUSE NOTHING ELSE IN IT CARRIES ONE: a client
	// reading a `manages` entry has nothing to resolve the key against, and
	// matching on the name fails once a unit declares an id.
	//
	// SPELLED `id` ON THE WIRE, as the authored field and the public projection
	// spell it: one value under two names in one payload has a client picking
	// whichever it read first.
	ID string `json:"id"`

	// Name is what a person reads. It is display only: nothing in the
	// document resolves a unit by it.
	Name string `json:"name"`
	// Type is the effective type: what the unit declares, or team.
	Type string `json:"type"`
	// Lead is the handle of the effective lead, declared or inherited, and
	// empty when the unit has none or names a seat that does not exist.
	Lead string `json:"lead"`
	// LeadInherited is a lead the unit took from an ancestor rather than
	// declaring itself.
	LeadInherited bool `json:"lead_inherited"`
	// Channel is the effective channel, declared or inherited.
	Channel string `json:"channel"`
	// ChannelInherited is a channel taken from an ancestor.
	ChannelInherited bool `json:"channel_inherited"`
	// Seats is the handles of the unit's direct members once root seats are
	// placed, in the order the engine holds them.
	Seats []string `json:"seats"`
}

// Derive is the hierarchy the engine derives from c.
//
// It reads the organization [Company.Organization] builds, normalized as a
// running node normalizes it, and asks that organization's own readers every
// question a reader could get wrong; it decides no rule of its own, and does not
// validate: a person fixing a document needs to see its hierarchy.
//
// THROUGH ONE [org.Index], whose answers are the chart's own methods' (org's
// TestTheIndexAnswersWhatTheChartDoes): those each walk every seat, so asked of
// every seat and unit they made a derivation seats², on every configuration
// write. What is left is linear (BenchmarkDerivingTheHierarchy).
func Derive(c *Company) Derived {
	o, x := c.organization()
	d := deriveFrom(o, x)
	d.SeatSettings = c.seatSettings()
	return d
}

// seatSettings is every setting that holds an agent's handle: the engine's own
// integrations' and what each connected module asks for an agent. That is read
// off the definition attached to c ([Company.AttachModules]), so a module nobody
// read has none here.
func (c *Company) seatSettings() []SeatSetting {
	out := c.Integrations.seatSettings()
	for _, name := range c.Connections() {
		d, ok := c.Connected(name)
		if !ok {
			continue
		}
		title := module.ConnectionName(d.Title, d.Name, name)
		asks := func(p module.Party, perSeat bool) {
			for _, s := range p.Settings {
				if s.Kind == module.SettingAgent {
					out = append(out, SeatSetting{Path: []string{"integrations", name, "settings", s.Name},
						PerSeat: perSeat, Integration: title, Label: s.Label, Optional: s.Optional, None: s.None})
				}
			}
		}
		asks(d.Company, false)
		if d.Agent != nil {
			asks(d.Agent.Party, true)
		}
	}
	return out
}

// DeriveFrom is [Derive] over an organization that is already built — the
// one a node builds when it applies an epoch.
//
// # Why the derivation has two entry points
//
// [Derive] answers about a DOCUMENT and can therefore say where each seat was
// written; that is what `crewlet validate` and the guarded config reads use
// the paths for. The org projection is handed the organisation this node runs
// rather than the document, so this is the same derivation with the one thing
// it cannot answer left out — exactly what [Derived.WithoutPaths] produces,
// and it is the form every live reader asks for.
func DeriveFrom(o *org.Organization) Derived {
	if o == nil {
		return Derived{}
	}
	return deriveFrom(o, nil)
}

// deriveFrom is the one derivation. `paths` is the document index, or nil for
// an organization nobody authored a path for.
func deriveFrom(o *org.Organization, paths *identityIndex) Derived {
	chart := o.Index()
	var out Derived
	at := func(seat *org.Role) Path {
		if paths == nil {
			return nil
		}
		return paths.seats[seat]
	}
	unitAt := func(u *org.Unit) Path {
		if paths == nil {
			return nil
		}
		return paths.units[u]
	}

	homes := make(map[*org.Role]*org.Unit)
	for u := range o.AllUnits() {
		for _, r := range u.Roles {
			homes[r] = u
		}
	}

	for r := range o.AllRoles() {
		seat := DerivedSeat{
			Path:   at(r).String(),
			Handle: r.Handle(),
			Name:   r.Name,
			Kind:   string(org.KindAgent),
		}
		if r.IsHuman() {
			seat.Kind = string(org.KindHuman)
		}
		home := homes[r]
		if home != nil {
			seat.UnitPath = unitAt(home).String()
		}
		if paths != nil {
			// Written at the root and sitting in a unit: only a unit
			// reference moves a seat. STATED FOR EVERY SEAT, including
			// a genuine "no" for one that was not moved — and only
			// where there is a document to have written it in, because
			// absent is the answer for a company that has none.
			moved := home != nil && len(at(r)) > 0 && at(r)[0] == "roles"
			seat.PlacedByRef = &moved
		}
		if manager := chart.Manager(r); manager != nil {
			seat.Manager = manager.Handle()
		}
		// BY HANDLE, which is what a normalized manages list holds: an
		// authored entry names a seat by handle, and a unit key has been
		// expanded into the handles in it ([org.Index.Managers]).
		for _, m := range chart.Managers(r) {
			seat.Managers = append(seat.Managers, m.Handle())
		}
		for _, report := range chart.Reports(r) {
			seat.Reports = append(seat.Reports, report.Handle())
		}
		for _, handle := range r.AutoManaged {
			if report := chart.Role(handle); report != nil {
				seat.AutoReports = append(seat.AutoReports, report.Handle())
			}
		}
		out.Seats = append(out.Seats, seat)
	}

	for u := range o.AllUnits() {
		unit := DerivedUnit{
			Path:             unitAt(u).String(),
			ID:               u.Key(),
			Name:             u.Name,
			Type:             string(u.Type),
			Channel:          u.Channel,
			ChannelInherited: u.DeclaredChannel == "" && u.Channel != "",
		}
		if lead := chart.EffectiveLead(u); lead != nil {
			unit.Lead = lead.Handle()
			unit.LeadInherited = u.DeclaredLead == ""
		}
		for _, r := range u.Roles {
			unit.Seats = append(unit.Seats, r.Handle())
		}
		out.Units = append(out.Units, unit)
	}
	return out
}

// WithoutPaths is the hierarchy with every authored path removed: the form
// for a reader that is given no document to point into, such as the
// anonymous organization projection. Membership is still there, in each
// unit's seats.
func (d Derived) WithoutPaths() Derived {
	// Copied rather than written through, so the caller's value keeps its
	// paths; a nil list stays nil, which is what an empty one marshals as.
	var out Derived
	if d.Seats != nil {
		out.Seats = append([]DerivedSeat(nil), d.Seats...)
	}
	if d.Units != nil {
		out.Units = append([]DerivedUnit(nil), d.Units...)
	}
	for i := range out.Seats {
		out.Seats[i].Path, out.Seats[i].UnitPath = "", ""
	}
	for i := range out.Units {
		out.Units[i].Path = ""
	}
	return out
}
