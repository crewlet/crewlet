package seataccess

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
)

// Unconnected reports an integration of the engine's own that c has no use of:
// absent, switched off, or without what the engine signs with. A module has a
// lane only while the company is connected to it, so none is.
func Unconnected(c *config.Company, kind integration.Kind) bool {
	return kind.Valid() && !c.SeatAccessProvisioned(string(kind))
}

// Disconnecting reports whether kind's integration, whose status on the fleet is state, is being
// taken away from c. One that c no longer connects is gone, whatever its status still says: a
// forced disconnect can leave the row for the reconcile loop to sweep.
func Disconnecting(c *config.Company, kind integration.Kind, state integration.State) bool {
	return state.TearingDown() && c.SeatAccessConnected(string(kind))
}

// DisconnectingWords is why no agent's access changes at the integration called name while it is
// being disconnected.
func DisconnectingWords(name string) string { return "Crewlet is disconnecting " + name + "." }

// ToolStateOf is whether an agent can use lane through its tools right now: off
// while the seat, its account or the integration is off, else builtin, since
// every lane's tools are the engine's own (`ssh_read`, `ssh_operate`) or its
// module's.
func ToolStateOf(c *config.Company, lane Lane, want Desired, have Observed) ToolState {
	if laneSpecOf(c, lane).SharesAccount(want) {
		return ToolBuiltin // the company's account, whatever became of the seat's own
	}
	if !want.Enabled || !have.Exists || !have.Enabled || Unconnected(c, lane.Kind()) {
		return ToolOff
	}
	return ToolBuiltin
}

// laneSpecOf is lane's spec as its vendor for c offers it, the zero spec for a
// kind that has none.
func laneSpecOf(c *config.Company, lane Lane) LaneSpec {
	v, ok := VendorOf(c, lane.Kind())
	if !ok {
		return LaneSpec{}
	}
	spec, _ := v.Catalog().Lane(lane)
	return spec
}

// ToolOf is [ToolStateOf] with the grant the lane's last sync left settling
// ([LaneRecord.Settling]): a tool the seat could use reads waiting, for the
// settling's reason, until its end has passed on fleet, and as ever after it.
// A settling grant never makes the sync itself waiting, which is a person's
// step.
func ToolOf(c *config.Company, lane Lane, want Desired, have Observed,
	settling *Settling, fleet fleettime.Clock) (ToolState, string) {
	state := ToolStateOf(c, lane, want, have)
	if state == ToolOff || !settling.active(fleet) || laneSpecOf(c, lane).SharesAccount(want) {
		return state, ""
	}
	return ToolWaiting, settling.Reason
}

// Credential reports whether f holds one of the seat's credentials, which is
// the integration's, rather than a setting, which is a person's ([BoxSet]).
func (f BoxFile) Credential() bool { return f.Content.Secret() }

// BoxOf is the seat with handle's box as kind's vendor fills it while the seat
// has one of its lanes on ([BoxDefaults]): every variable, those naming its
// files' paths ([BoxFile.PathEnv]) among them, by name, and the files it
// writes, by path. Nil where there is none of them.
func BoxOf(c *config.Company, kind integration.Kind, handle string) *Box {
	sets, _ := boxSets(c, roleOf(c, handle), VendorsOf(c))
	return boxOf(sets[kind])
}

// boxOf is [BoxOf] of what its vendor supplies.
func boxOf(set BoxSet) *Box {
	supplied := map[string]string{}
	for name, value := range set.Env {
		supplied[name] = value.String()
	}
	for name, value := range set.Credentials {
		supplied[name] = value.String()
	}
	var files []BoxFileLine
	for _, f := range set.Files {
		line := BoxFileLine{Path: f.Path, Value: f.Content.String(), Rewritten: f.Rewritten}
		if f.Git != nil {
			line.Git = f.Git.Said()
		}
		files = append(files, line)
		if _, setting := set.Env[f.PathEnv]; f.PathEnv != "" && !setting {
			// THE PATH AS EVERY BOX READS IT, from its home: the launch joins
			// it onto the box's own, and a setting of the same name wins.
			supplied[f.PathEnv] = "~/" + f.Path
		}
	}
	// A LIST ON THE WIRE, never null, for a box the engine fills with files
	// alone.
	lines := []BoxLine{}
	for _, name := range slices.Sorted(maps.Keys(supplied)) {
		lines = append(lines, BoxLine{Name: name, Value: supplied[name]})
	}
	slices.SortFunc(files, func(a, b BoxFileLine) int { return strings.Compare(a.Path, b.Path) })
	if len(lines) == 0 && len(files) == 0 {
		return nil
	}
	return &Box{Env: lines, Files: files}
}

// BoxDefault is one thing a vendor puts in a seat's box ([BoxSet]) for the
// integration Kind: Env set to Value, a credential where Credential is set,
// or, where File is set, a file.
type BoxDefault struct {
	Kind       integration.Kind
	Env        string
	Value      BoxValue
	Credential bool

	// File is one of the vendor's [BoxSet.Files], with Env empty and Value nil.
	File *BoxFile
}

// BoxDefaults is everything c's vendors ([VendorsOf]) put in the box of the
// seat with handle, each for a vendor with a lane the seat has on: the
// credentials by variable, then the settings by variable, then the files by
// path. Nil where there are none.
func BoxDefaults(c *config.Company, handle string) []BoxDefault {
	return boxDefaults(c, handle, VendorsOf(c))
}

// boxDefaults is [BoxDefaults] over vendors.
func boxDefaults(c *config.Company, handle string, vendors []Vendor) []BoxDefault {
	var out []BoxDefault
	sets, _ := boxSets(c, roleOf(c, handle), vendors)
	for _, v := range vendors {
		set := sets[v.Kind()]
		for env, value := range set.Credentials {
			out = append(out, BoxDefault{Kind: v.Kind(), Env: env, Value: value, Credential: true})
		}
		for env, value := range set.Env {
			out = append(out, BoxDefault{Kind: v.Kind(), Env: env, Value: value})
		}
		for _, f := range set.Files {
			out = append(out, BoxDefault{Kind: v.Kind(), File: &f})
		}
	}
	slices.SortFunc(out, func(a, b BoxDefault) int {
		ar, ak := a.order()
		br, bk := b.order()
		return cmp.Or(cmp.Compare(ar, br), strings.Compare(ak, bk), strings.Compare(string(a.Kind), string(b.Kind)))
	})
	return out
}

// BoxClash is what a connection would set in a seat's box and By has already: the
// variable Env, or the account that git signs in to the host Git as. The box has one,
// and the connection's other tools reach the second account.
type BoxClash struct {
	Env, Git string
	Kind, By integration.Kind
}

// BoxClashes is each [BoxClash] in the box of the seat with handle, by host and
// variable.
func BoxClashes(c *config.Company, handle string) []BoxClash {
	_, clashes := boxSets(c, roleOf(c, handle), VendorsOf(c))
	return clashes
}

// boxSets is what each of vendors supplies to role's box, by its kind, less every
// variable and every host of git's of a connection's that another has already, and
// those.
//
// AN INTEGRATION OF THE ENGINE'S OWN HAS IT FIRST, so installing an app changes
// nothing an agent already had. Then the connection named like its module, which
// is the company's main one, and then the first by name.
func boxSets(c *config.Company, role *config.Role, vendors []Vendor) (map[integration.Kind]BoxSet, []BoxClash) {
	rank := func(v Vendor) int {
		connected, ok := connectionOf(c, v.Kind())
		switch {
		case !ok:
			return 0
		case connected.Module == "" || connected.Module == string(v.Kind()):
			return 1
		}
		return 2
	}
	order := slices.Clone(vendors)
	slices.SortStableFunc(order, func(a, b Vendor) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(string(a.Kind()), string(b.Kind())))
	})
	sets := map[integration.Kind]BoxSet{}
	has, signsIn := map[string]integration.Kind{}, map[string]integration.Kind{}
	var clashes []BoxClash
	for _, v := range order {
		kind, set := v.Kind(), vendorDefaults(c, role, v)
		connected := rank(v) > 0
		take := func(vars map[string]BoxValue) {
			for _, name := range slices.Sorted(maps.Keys(vars)) {
				if by, taken := has[name]; taken && connected {
					delete(vars, name)
					clashes = append(clashes, BoxClash{Env: name, Kind: kind, By: by})
				} else if !taken {
					has[name] = kind
				}
			}
		}
		take(set.Credentials)
		take(set.Env)
		var files []BoxFile
		for _, f := range set.Files {
			if f.Git != nil {
				at := strings.ToLower(f.Git.Said())
				if by, taken := signsIn[at]; taken && connected {
					clashes = append(clashes, BoxClash{Git: f.Git.Said(), Kind: kind, By: by})
					continue
				} else if !taken {
					signsIn[at] = kind
				}
			}
			if _, taken := has[f.PathEnv]; f.PathEnv != "" && !taken {
				has[f.PathEnv] = kind
			}
			files = append(files, f)
		}
		set.Files = files
		sets[kind] = set
	}
	slices.SortFunc(clashes, func(a, b BoxClash) int {
		return cmp.Or(strings.Compare(a.Git, b.Git), strings.Compare(a.Env, b.Env), strings.Compare(string(a.Kind), string(b.Kind)))
	})
	return sets, clashes
}

// connectionOf is the company's connection of that name.
func connectionOf(c *config.Company, kind integration.Kind) (config.Connection, bool) {
	if c == nil {
		return config.Connection{}, false
	}
	connected, ok := c.Integrations.Connections[string(kind)]
	return connected, ok
}

// order is where d sorts among a seat's defaults: the credentials first, by
// variable, then the settings, then the files, by path.
func (d BoxDefault) order() (int, string) {
	switch {
	case d.File != nil:
		return 2, d.File.Path
	case d.Credential:
		return 0, d.Env
	}
	return 1, d.Env
}

// vendorDefaults is what v supplies to role's box as a [BoxDefaulter]: nothing
// unless role has one of v's lanes on.
func vendorDefaults(c *config.Company, role *config.Role, v Vendor) BoxSet {
	defaulter, ok := v.(BoxDefaulter)
	if !ok || role == nil || !laneOn(c, v.Catalog(), role) {
		return BoxSet{}
	}
	set := defaulter.BoxDefaults(c, role)
	set.Env, set.Credentials = maps.Clone(set.Env), maps.Clone(set.Credentials)
	return set
}

// laneOn reports whether role has one of cat's lanes on. Any lane, since what
// a vendor's box CLI needs follows the seat at the vendor, whether the lane's
// tool is that CLI, a server beside it, or both.
func laneOn(c *config.Company, cat Catalog, role *config.Role) bool {
	for _, spec := range cat.Lanes {
		if d, _ := DesiredOf(c, role, spec.Lane); d.Enabled {
			return true
		}
	}
	return false
}

// roleOf is the agent seat with handle in c, or nil.
func roleOf(c *config.Company, handle string) *config.Role {
	if c == nil || strings.TrimSpace(handle) == "" {
		return nil
	}
	for role := range c.EachRole() {
		if strings.TrimSpace(role.IdentityKey()) == handle {
			return role
		}
	}
	return nil
}
