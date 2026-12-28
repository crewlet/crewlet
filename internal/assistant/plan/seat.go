package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// SeatTool is the write a seat goal's turn-on step is proposed with: the
// Agents tab's own save, for one agent's lane.
const SeatTool = "set_seat_access"

// SeatSteps are a seat goal's own steps' ids: its agent turned on, its own
// account invited, and its row read until it works.
type SeatSteps struct{ On, Invite, Ready string }

// seatStepPrefixes begin every seat goal's step id, and nothing else's: a
// colon is no handle's ([agentSteps]' "seat-<handle>").
var seatStepPrefixes = []string{"seat-on:", "seat-invite:", "seat-ready:", "seat-own:"}

// SeatStepsOf are seat's step ids, KEYED BY THE AGENT, ITS LANE AND ITS
// LEVEL: a goal for another agent or level is new steps, which inherit no
// check, run, proposal or hold an earlier goal's steps recorded (ADR-0186).
// The key is a digest, so an id stays within what a tool's step argument
// takes (40 bytes) whatever the handle's length.
func SeatStepsOf(seat wire.PlanSeat) SeatSteps {
	sum := sha256.Sum256([]byte(seat.Handle + "\x00" + seat.Lane + "\x00" + seat.Level))
	key := hex.EncodeToString(sum[:5])
	return SeatSteps{On: seatStepPrefixes[0] + key, Invite: seatStepPrefixes[1] + key,
		Ready: seatStepPrefixes[2] + key}
}

// ownStepID is the id of a step seat takes for itself at a module ([ownSteps]):
// one of its file's, or a box of the agent's form, keyed as [SeatStepsOf] keys.
func ownStepID(seat wire.PlanSeat, of string) string {
	sum := sha256.Sum256([]byte(seat.Handle + "\x00" + seat.Lane + "\x00" + seat.Level + "\x00" + of))
	return seatStepPrefixes[3] + hex.EncodeToString(sum[:5])
}

// IsSeatStep reports whether id is a seat goal's step, of any agent or level.
func IsSeatStep(id string) bool {
	return slices.ContainsFunc(seatStepPrefixes, func(p string) bool { return strings.HasPrefix(id, p) })
}

// ChangeKey is what a change step's proposal is prepared for: its tool and
// its arguments, digested. A step whose change moves since (a revision, the
// connection listing other apps) carries that proposal no more.
func ChangeKey(c wire.PlanChange) string {
	raw, err := json.Marshal(struct {
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	}{c.Tool, c.Args})
	if err != nil {
		// A CHANGE THAT DOES NOT ENCODE matches no proposal, so none is bound.
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// PreparedFor is the proposal state records for step, where it was prepared
// for change exactly ([ChangeKey]); false for none, or for one prepared for
// another change, which no Approve on the step may apply.
func PreparedFor(state assistantdomain.PlanState, step string, change wire.PlanChange) (uuid.UUID, bool) {
	id, ok := state.Prepared[step]
	key := ChangeKey(change)
	return id, ok && key != "" && state.PreparedFor[step] == key
}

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
	// (seataccess.LaneView), in the engine's words; Refusal is the vendor's
	// own words for its last sync's refusal, which no plan's words carry and
	// a run is told only fenced as the vendor's.
	Status                       seataccess.LaneStatus
	StatusLabel, Reason, Refusal string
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
	// Status is the identity's status and Said the sheet's line for it;
	// CheckedAt is when Crewlet last read it at the vendor, zero for never.
	Status    seataccess.IdentityStatus
	Said      string
	CheckedAt time.Time
}

// reached reports a row whose agent reaches what it is granted: in sync, or
// with a role the vendor shows only to an admin (Google Play without an
// admin sign-in), which the row says.
func reached(status seataccess.LaneStatus) bool {
	return status == seataccess.StatusInSync || status == seataccess.StatusRoleUnchecked
}

// holds reports whether seat's goal holds as read: its row works, on, at the
// level the goal names. A row in sync at another level (an earlier goal's
// change applied) is not this goal's.
func holds(seat wire.PlanSeat, read SeatRead) bool {
	return reached(read.Status) && read.Enabled && (seat.Level == "" || read.Level == seat.Level)
}

// otherLevel reports a row that works at a level other than the one seat's
// goal names.
func otherLevel(seat wire.PlanSeat, read SeatRead) bool {
	return reached(read.Status) && read.Enabled && !holds(seat, read)
}

// seatApps are the entries the turn-on step gives the agent: its scope where
// the document names one, else everything the company's connection lists;
// none on a lane that narrows nobody. They are a set, sorted as seataccess
// keeps a scope, so a vendor listing them in another order changes neither
// the change nor its key, and never unbinds the proposal prepared for it.
func seatApps(read SeatRead) []string {
	switch {
	case !read.Scoped:
		return nil
	case len(read.Scope) > 0:
		return slices.Sorted(slices.Values(read.Scope))
	}
	return slices.Sorted(slices.Values(read.Listed))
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
	ids := SeatStepsOf(*seat)
	on = &step{PlanStep: wire.PlanStep{ID: ids.On, Where: setup.Here}, required: true, live: true}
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
		if id, ok := PreparedFor(in.State, ids.On, *on.Change); ok {
			on.Change.ProposalID, on.Change.ProposalState = &id, in.Proposals[id]
		}
		on.done = read.Enabled && read.Level == seat.Level &&
			!slices.ContainsFunc(apps, func(a string) bool { return !slices.Contains(read.Scope, a) })
	}
	if id := read.Identity; id != nil {
		invite = &step{PlanStep: wire.PlanStep{ID: ids.Invite, Title: "Invite " + who + "'s own account",
			Where: where, Kind: wire.PlanOutside,
			Text: who + "'s own account is not the company reader (Crewlet's read-only account): invite " +
				"it too, with the permissions below, on " + entryWords(apps, read.Names) + "."},
			required: true, live: true, done: id.Status.Works()}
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
		if id.Status == seataccess.IdentityPreparing {
			invite.Text = id.Said
		} else {
			invite.Browser = BrowserOf(in.Vendors, invite.Outside, "")
		}
		if !invite.done && id.Status != seataccess.IdentityNone && id.Status != seataccess.IdentityPreparing &&
			id.Said != "" {
			invite.Text = id.Said
		}
		// READ AFTER ITS RUN: Crewlet's read of the identity since says what
		// the run's word cannot, and refutes it only where none is there.
		if run, ran := in.State.Runs[ids.Invite]; ran && run.Outcome.Finished() && !invite.done {
			invite.Check = inviteChecked(who, where, *id, run)
		}
	}
	ready = &step{PlanStep: wire.PlanStep{ID: ids.Ready, Kind: wire.PlanCheckStep, Where: setup.Here,
		Title: "Check " + who + "'s " + name + " row is In sync"}, required: true, live: true,
		done: holds(*seat, read)}
	ready.Watch = wire.PlanWatchRead
	if agentRow.Href != "" {
		ready.Open = &agentRow
	}
	switch {
	case otherLevel(*seat, read):
		ready.Text = who + " works on " + name + " at another level than " + seat.LevelName + " yet."
	case read.Status == seataccess.StatusRoleUnchecked:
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

// inviteChecked is what Crewlet's read of the agent's own identity after the
// invite step's browser run says of it, in the engine's words: missing where
// none is added at the vendor, pending while the vendor prepares it, and nil
// where no read came after the run or the identity is there in another state
// (another role, a refused token), which inviting again would not mend.
func inviteChecked(who, where string, id SeatIdentity, run wire.PlanRun) *wire.PlanCheck {
	if id.CheckedAt.IsZero() {
		return nil
	}
	at := id.CheckedAt.UTC().Format(time.RFC3339)
	if !checkedSince(at, run.At) {
		return nil
	}
	switch id.Status {
	case seataccess.IdentityNone:
		return &wire.PlanCheck{Outcome: wire.PlanCheckMissing, At: at, Said: "Crewlet read " + who +
			"'s own account at " + where + " after the browser run, and it is not added there yet."}
	case seataccess.IdentityPreparing:
		return &wire.PlanCheck{Outcome: wire.PlanCheckPending, At: at, Said: who +
			"'s own account is still being prepared, so " + where + " cannot find it yet."}
	}
	return nil
}

// seatGoal is a seat goal's own check: its agent's row works, and where not,
// what still blocks it in one line.
func seatGoal(in Input, name string) *wire.PlanGoal {
	seat, read := in.Seat, in.SeatRead
	said := seat.Name + " works on " + name
	if seat.LevelName != "" {
		said += " at " + seat.LevelName
	}
	goal := &wire.PlanGoal{Said: said, Met: holds(*seat, read)}
	switch {
	case goal.Met:
	case otherLevel(*seat, read):
		goal.Blocks = seat.Name + " works on " + name + " at another level than " + seat.LevelName + " yet."
	case read.StatusLabel == "" || read.Status == seataccess.StatusOff:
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

// DroppedProposals are the proposals state records for the steps rev
// dropped: what a revision that replaced them withdraws.
func DroppedProposals(rev *wire.PlanRevision, state assistantdomain.PlanState) []uuid.UUID {
	if rev == nil {
		return nil
	}
	var out []uuid.UUID
	for _, d := range rev.Dropped {
		if id, ok := state.Prepared[d.ID]; ok {
			out = append(out, id)
		}
	}
	return out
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
