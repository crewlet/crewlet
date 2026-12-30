package connection

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// TurnsOn is what a save of an agent's own form turns the agent on with.
//
// THE FORM SAYS IT AND HAS NOTHING TO CHOOSE IT BY. A level is chosen on the Agents tab, with
// its review and the sign-in that some levels ask for.
type TurnsOn struct {
	// Says is that in one sentence: "Saving turns Ada on at Read."
	Says string `json:"says"`

	// Choose is what of it the Agents tab has to choose, as a sentence goes on after "To
	// choose": "another level and its projects".
	Choose string `json:"choose"`
}

// TurnsOn is that of agent. It is nil for one that is on, and at a module whose agents are on or
// off and no more. Grants are not in it: an agent without any has its level alone.
func (c *Connection) TurnsOn(agent string) *TurnsOn {
	v, own := vendor{c}, c.agents()[agent]
	if own.on {
		return nil
	}
	with := ""
	var choose, lacks []words.Said
	switch {
	case v.ofPermissions():
		with = " with " + v.levelOf(seataccess.StepsInput{Op: seataccess.OpCreate, Want: own.want})
		choose = append(choose, "its permissions")
	case !v.hasLevels():
	case own.want.Level == "":
		choose, lacks = append(choose, "its level"), append(lacks, "no level")
	default:
		with = " at " + v.levelNamed(own.want.Level)
		choose = append(choose, "another level")
	}
	if reach := c.Module.Reach(); reach != nil {
		choose = append(choose, words.Said("its "+(setup.Requirement{Label: reach.Label}).Noun()))
		if reach.Required && len(own.want.Scope) == 0 {
			lacks = append(lacks, words.Said("no "+reach.One))
		} else {
			with += " for " + v.scopeNamed(seataccess.Options{}, own.want.Scope)
		}
	}
	if len(choose) == 0 {
		return nil
	}
	if len(lacks) > 0 {
		with += ", with " + words.And(lacks) + " chosen, so it can do nothing there yet"
	}
	return &TurnsOn{Says: "Saving turns " + own.name + " on" + with + ".", Choose: words.And(choose)}
}

// other refuses an account that may do something else at the vendor than agent is to have there.
//
// NOBODY CHOSE WHAT AN AGENT THAT IS OFF IS TURNED ON WITH, where the document says nothing of
// it. The account is then held to what the form gives, in words that say so: a person has the
// account changed at the vendor, or chooses the same on the Agents tab.
func (c *Connection) other(agent string, has seataccess.Desired) (setup.Verdict, bool) {
	const unlike = "Its account may do something else than you chose here."
	v, own, reach := vendor{c}, c.agents()[agent], c.Module.Reach()
	has = has.Normalized()
	in := seataccess.StepsInput{Seat: seataccess.SeatRef{Handle: agent, Name: own.name}, Want: own.want, Have: seataccess.Observed{Grants: has.Grants}}
	switch {
	case v.hasLevels() && (has.Level == "" || !own.want.SameLevel(has)):
		return v.otherLevel(own, in, has.Level), true
	case reach != nil && !own.want.SameScope(has):
		if own.on || len(own.want.Scope) > 0 {
			return v.unlikeChosen(unlike), true
		}
		said := "Its account reaches only " + v.scopeNamed(in.Options, has.Scope)
		if reach.Required {
			return refusedFor(said+", and no "+reach.One+" is chosen for "+own.name+".", "", "the same"), true
		}
		return refusedFor(said+", and this turns "+own.name+" on for "+reach.Empty+".", v.atVendor(seataccess.OpScope, in), "the same"), true
	case c.Module.Grantable() != nil && !seataccess.SameGrants(own.want.Grants, has.Grants):
		if own.on || len(own.want.Grants) > 0 {
			return v.unlikeChosen(unlike), true
		}
		return refusedFor("Its account may do more than this turns "+own.name+" on with.", v.atVendor(seataccess.OpGrants, in), "the same"), true
	}
	return setup.Verdict{}, false
}

// otherLevel is the no to an account at the level has, empty for none that Crewlet knows.
func (v vendor) otherLevel(own part, in seataccess.StepsInput, has string) setup.Verdict {
	said, gives, choose := "Its account has no level that Crewlet knows", v.levelNamed(own.want.Level), ""
	if has != "" {
		choose = v.levelNamed(has)
		said = "Its account has the level " + choose
	}
	switch {
	case gives == "":
		return refusedFor(said+", and no level is chosen for "+own.name+".", "", cmp.Or(choose, "one"))
	case own.on || own.level:
		return v.unlikeChosen(said + ", and you chose " + gives + ".")
	}
	return refusedFor(said+", and this turns "+own.name+" on at "+gives+".", v.atVendor(seataccess.OpLevel, in), choose)
}

// atVendor is what a person does there for the change op, without its full stop.
func (v vendor) atVendor(op seataccess.Op, in seataccess.StepsInput) string {
	in.Op = op
	return unstopped(v.worded(in, seataccess.ByYou)[0].Text)
}

// unlikeChosen is the no to an account that has something else than somebody chose.
func (v vendor) unlikeChosen(said string) setup.Verdict {
	return setup.Refused(said, setup.Warning{Action: "Change that at " + v.Module.Title + ", or choose here what it has there."})
}

// refusedFor is the no to an account that has something else than a save of the form gives. A
// person does do at the vendor, or chooses choose for the agent. Either is empty where it is no
// way out.
func refusedFor(said, do, choose string) setup.Verdict {
	const tab = " on the Agents tab first"
	switch {
	case do == "":
		do = "Choose " + choose + tab
	case choose != "":
		do += ", or choose " + choose + tab
	}
	return setup.Refused(said, setup.Warning{Action: do + "."})
}
