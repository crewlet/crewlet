package configapi

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// raisedAccess is what a refused raise of an agent's access says
// ([RefusedChange.Detail]): the integration by its name and what would be
// raised there, in its vendor's own words where the vendor fixes them.
type raisedAccess struct {
	was, company  *config.Company
	before, after map[string]*config.Role
}

func raisedAccessOf(prior, next *config.Company) raisedAccess {
	byHandle := func(c *config.Company) map[string]*config.Role {
		out := map[string]*config.Role{}
		for _, seat := range seataccess.SeatsOf(c) {
			out[seat.Handle] = seat.Role
		}
		return out
	}
	return raisedAccess{was: prior, company: next, before: byHandle(prior), after: byHandle(next)}
}

// says is r in words, a clause with no full stop.
func (a raisedAccess) says(r config.OrgRaise) string {
	lane := seataccess.Lane(r.Lane)
	name := seataccess.LaneNameIn(a.company, lane)
	was, _ := seataccess.DesiredOf(a.was, a.before[r.Seat], lane)
	now, _ := seataccess.DesiredOf(a.company, a.after[r.Seat], lane)
	switch r.Kind {
	case config.RaiseOn:
		if r.New {
			// A CHANGED HANDLE ARRIVES HERE TOO: nothing in two documents ties
			// the agent under its new handle to the one under the old.
			return name + " would be on for a new agent, which an agent under another handle also is"
		}
		return name + " would be turned on"
	case config.RaiseLevel:
		return fmt.Sprintf("its %s level would be %s, was %s", name, levelWords(a.company, lane, now.Level),
			levelWords(a.was, lane, was.Level))
	case config.RaiseScope:
		return fmt.Sprintf("it would reach more at %s (%s)", name, r.Name)
	case config.RaisePermission:
		return fmt.Sprintf("its %s permissions would be raised (%s)", name,
			strings.Join(raisedPermissions(was.Permissions, now.Permissions), "; "))
	case config.RaiseGrant:
		return "it would hold another grant at " + name
	default:
		return fmt.Sprintf("its %s setting %s would change", name, r.Name)
	}
}

// levelWords is a level as its vendor names it, and as the document writes it
// where the vendor lists its levels live.
func levelWords(c *config.Company, lane seataccess.Lane, level string) string {
	if level == "" {
		return "none"
	}
	levels, _ := seataccess.KnownLevels(c, lane.Kind(), lane)
	for _, l := range levels {
		if l.ID == level {
			return l.Name
		}
	}
	return level
}

// raisedPermissions is each GitHub permission now holds above was, as
// `contents: Read and write, was Read-only`, sorted.
func raisedPermissions(was, now seataccess.Permissions) []string {
	var out []string
	for key, access := range now {
		if held := was[key]; access.Rank() > held.Rank() {
			out = append(out, fmt.Sprintf("%s: %s, was %s", key, access.Label(), held.Label()))
		}
	}
	slices.Sort(out)
	return out
}
