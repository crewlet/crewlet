package plan

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/setup"
)

// SeatTool is the write a seat goal's turn-on step is proposed with: the
// Agents tab's own save, for one agent's lane.
const SeatTool = "set_seat_access"

// The seat goal's own steps, by id.
const (
	SeatOnStep     = "seat-on"
	SeatInviteStep = "seat-invite"
	SeatReadyStep  = "seat-ready"
)

// AgentsOnStep is the guide step, shared by the integrations whose agents
// are turned on from the Agents tab, that a seat goal's turn-on step takes
// the place of.
const AgentsOnStep = "turn-agents-on"

// InviteAgentsStep is Google Play's guide step inviting each agent's own
// account, which a seat goal's invite step takes the place of.
const InviteAgentsStep = "invite-each-agents-account"

// SeatRead is what a seat goal's plan reads of its agent at the integration,
// as the person, every value the engine's own: the lane as the company
// document holds it, the row's words, the agent's own identity at the
// vendor, and what the company's connection lists.
type SeatRead struct {
	// Enabled, Level and Scope are the lane as the document holds it.
	Enabled bool
	Level   string
	Scope   []string
	// Status, StatusLabel and Reason are the row as the Agents tab says it
	// (seataccess.LaneView).
	Status, StatusLabel, Reason string
	// Integration is the vendor's name for the lane.
	Integration string
	// Identity is the agent's own identity at the vendor where a person
	// invites it there (a standing identity, ADR-0172), nil for any other.
	Identity *SeatIdentity
	// Listed is what the company's connection lists (the apps its reader
	// reaches), Names each one's name where it has one apart from its id.
	Listed []string
	Names  map[string]string
	// Levelled is a lane granted by a level; Scoped one whose agents are
	// narrowed to entries, and ScopeRequired one where an agent that is on
	// must name at least one.
	Levelled, Scoped, ScopeRequired bool
}

// SeatIdentity is the agent's own identity at the vendor, as its identity
// sheet says it: who to invite, with what, where, and where it stands.
type SeatIdentity struct {
	// Email is the identity to invite and Needs the permissions its level
	// needs, in the vendor's words; Pages the sheet's vendor pages.
	Email string
	Needs string
	Pages []string
	// Status is the identity's status (seataccess.IdentityStatus) and Said
	// the sheet's line for it.
	Status string
	Said   string
}

// works reports an identity status whose identity signs the agent's calls.
func works(status string) bool {
	return status == "ready" || status == "replacing" || status == "unchecked"
}

// reached reports a row whose agent reaches what it is granted: in sync, or
// with a role the vendor shows only to an admin (Google Play without an
// admin sign-in), which the row says.
func reached(status string) bool { return status == "in_sync" || status == "role_unchecked" }

// seatApps are the entries the turn-on step gives the agent: its scope where
// the document names one, else everything the company's connection lists;
// none on a lane that narrows nobody.
func seatApps(read SeatRead) []string {
	switch {
	case !read.Scoped:
		return nil
	case len(read.Scope) > 0:
		return slices.Clone(read.Scope)
	}
	return slices.Clone(read.Listed)
}

// entryWords are entries by their names where the connection names them.
func entryWords(entries []string, names map[string]string) string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if n := names[e]; n != "" && n != e {
			e = n + " (" + e + ")"
		}
		out = append(out, e)
	}
	return strings.Join(out, ", ")
}

// seatSteps are the seat goal's own steps on a setup plan, every value the
// engine's (ADR-0183): the agent turned on at its level on its entries, its
// own identity invited at the vendor where a person invites it there, and
// its row read until it works. where is the vendor's place the invite is
// taken at.
func seatSteps(in Input, name, where string) (on, invite, ready *step) {
	seat, read := in.Seat, in.SeatRead
	who := seat.Name
	apps := seatApps(read)
	agentRow := in.Page
	if in.Agent != nil {
		agentRow = in.Agent(seat.Handle, seat.Name)
	}
	on = &step{PlanStep: wire.PlanStep{ID: SeatOnStep, Where: setup.Here}, required: true, live: true}
	if agentRow.Href != "" {
		on.Open = &agentRow
	}
	switch {
	case seat.Level == "" && read.Levelled:
		// A CHOICE THE GOAL DID NOT SETTLE: Ask Crewlet asks it, then names
		// the level, and the step becomes the change.
		on.Title, on.Kind = "Choose "+who+"'s level on "+name, wire.PlanCrewlet
		on.Text = "Ask Crewlet asks which level " + who + " needs here, with the closest one recommended."
	case len(apps) == 0 && read.ScopeRequired:
		on.Title, on.Kind = "Choose "+who+"'s "+name+" entries", wire.PlanCrewlet
		on.Text = "The company's connection lists nothing " + who + " can be given yet, so Ask Crewlet asks " +
			"which to give once it can see them."
	default:
		on.Title, on.Kind = "Turn "+who+" on", wire.PlanChangeStep
		args := map[string]any{"handle": seat.Handle, "integration": seat.Lane, "enabled": true}
		grant, reach := "access", name
		if seat.Level != "" {
			on.Title += " at " + seat.LevelName
			args["access"], grant = seat.Level, seat.LevelName
		}
		if len(apps) > 0 {
			args["scope"], reach = apps, entryWords(apps, read.Names)
		}
		on.Text = who + " gets " + grant + " on " + reach + "."
		on.Change = &wire.PlanChange{Tool: SeatTool, Summary: on.Text, Args: args}
		if id, ok := in.State.Prepared[SeatOnStep]; ok {
			on.Change.ProposalID, on.Change.ProposalState = &id, in.Proposals[id]
		}
		on.done = read.Enabled && read.Level == seat.Level &&
			!slices.ContainsFunc(apps, func(a string) bool { return !slices.Contains(read.Scope, a) })
	}
	if id := read.Identity; id != nil {
		invite = &step{PlanStep: wire.PlanStep{ID: SeatInviteStep, Title: "Invite " + who + "'s own account",
			Where: where, Kind: wire.PlanOutside,
			Text: who + "'s own account is not the company reader (Crewlet's read-only account): invite " +
				"it too, with the permissions below, on " + entryWords(apps, read.Names) + "."},
			required: true, live: true, done: works(id.Status)}
		// READ, NEVER SAID: the row's own check reads the identity at the vendor.
		invite.Watch = wire.PlanWatchRead
		invite.Copy = []wire.PlanCopy{{Label: "Email to invite", Value: id.Email}}
		if id.Needs != "" {
			invite.Copy = append(invite.Copy, wire.PlanCopy{Label: "Permissions to give", Value: id.Needs})
		}
		if len(apps) > 0 {
			invite.Copy = append(invite.Copy, wire.PlanCopy{Label: "Apps", Value: strings.Join(apps, ", ")})
		}
		invite.Outside = pageOf(in, in.Setup.Kind, id.Pages)
		// NOT ADDABLE YET: the vendor cannot find an identity made a moment
		// ago, so no browser run starts until it can; the plan reads it again.
		if id.Status == "preparing" {
			invite.Text = id.Said
		} else {
			invite.Browser = BrowserOf(invite.Outside, "")
		}
		if !invite.done && id.Status != "none" && id.Status != "preparing" && id.Said != "" {
			invite.Text = id.Said
		}
	}
	ready = &step{PlanStep: wire.PlanStep{ID: SeatReadyStep, Kind: wire.PlanCheckStep, Where: setup.Here,
		Title: "Check " + who + "'s " + name + " row is In sync"}, required: true, live: true,
		done: reached(read.Status)}
	ready.Watch = wire.PlanWatchRead
	if agentRow.Href != "" {
		ready.Open = &agentRow
	}
	switch {
	case read.Status == "role_unchecked":
		// MET, SAID PLAINLY: the vendor shows roles only to an admin.
		ready.Text = "Invited. " + name + " shows roles only to an admin, so Crewlet cannot confirm " +
			who + "'s permissions."
	case !ready.done && read.StatusLabel != "":
		ready.Text = who + "'s row reads " + read.StatusLabel
		if read.Reason != "" {
			ready.Text += ": " + read.Reason
		} else {
			ready.Text += "."
		}
	}
	return on, invite, ready
}

// seatGoal is a seat goal's own check: its agent's row works, and where not,
// what still blocks it in one line.
func seatGoal(in Input, name string) *wire.PlanGoal {
	seat, read := in.Seat, in.SeatRead
	said := seat.Name + " works on " + name
	if seat.LevelName != "" {
		said += " at " + seat.LevelName
	}
	goal := &wire.PlanGoal{Said: said, Met: reached(read.Status)}
	switch {
	case goal.Met:
	case read.StatusLabel == "" || read.Status == "off":
		goal.Blocks = seat.Name + " is not turned on at " + name + " yet."
	default:
		goal.Blocks = seat.Name + "'s " + name + " row is still " + read.StatusLabel
		if read.Reason != "" {
			goal.Blocks += ": " + read.Reason
		} else {
			goal.Blocks += "."
		}
	}
	return goal
}

// setupGoal is a setup plan's goal where it names no seat: the integration
// set up, every step it needs done.
func setupGoal(card wire.PlanCard, name string) *wire.PlanGoal {
	return &wire.PlanGoal{Said: name + " is set up", Met: SetupDone(card)}
}

// SeatNamed is the agent of seats a seat goal names: by its handle, or by its
// name as people say it; false for none.
func SeatNamed(seats []wire.PlanSeat, named string) (wire.PlanSeat, bool) {
	named = strings.TrimSpace(named)
	for _, s := range seats {
		if s.Handle == named || strings.EqualFold(s.Name, named) {
			return s, true
		}
	}
	return wire.PlanSeat{}, false
}

// Revised is what card, the next revision of prev, changed: the steps it
// added and edited, and those it dropped, each with reason, as the card's
// "Updated after:" says.
func Revised(prev, card wire.PlanCard, reason string) *wire.PlanRevision {
	rev := &wire.PlanRevision{Reason: reason}
	was := map[string]wire.PlanStep{}
	for _, s := range prev.Steps {
		was[s.ID] = s
	}
	now := map[string]bool{}
	for _, s := range card.Steps {
		now[s.ID] = true
		switch w, ok := was[s.ID]; {
		case !ok:
			rev.Added = append(rev.Added, s.ID)
		case fingerprint(w) != fingerprint(s):
			rev.Edited = append(rev.Edited, s.ID)
		}
	}
	for _, s := range prev.Steps {
		if !now[s.ID] {
			rev.Dropped = append(rev.Dropped, wire.PlanDropped{ID: s.ID, Title: s.Title, Reason: reason,
				Revision: card.Revision})
		}
	}
	return rev
}
