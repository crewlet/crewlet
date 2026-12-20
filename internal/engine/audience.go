package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Who a parked executor's question is put to. The harness names its audience
// in its own words (`requester`, `manager`, `team`, or a colleague's name); the
// park resolves that label once, against the chart, into the seats the question
// waits on, and records whether they are what the run asked for or a FALLBACK
// because the label named nobody this chart has. The fallback is the seat's
// lead chain ([leadChain]), so a question never waits on nobody while somebody
// is answerable for the seat, and says it fell back.

// audienceResolver resolves a run's audience against the live epoch, read per
// park: the park may come hours after the launch, and a question is put to the
// people the company has when it is asked.
type audienceResolver struct{ engine *Engine }

var _ sandbox.AudienceResolver = audienceResolver{}

// ResolveAudience answers one park.
func (r audienceResolver) ResolveAudience(run sandbox.PendingRun, label string) sandbox.Audience {
	if run.EngineAnswers() {
		// A WAIT IS PUT TO NOBODY: the engine answers it once the run it waits
		// for leaves (ADR-0176), or its own calls return, and a person carrying
		// it on early answers it on the dashboard's route, by authority.
		return sandbox.Audience{}
	}
	company := r.engine.Company()
	if company == nil || company.Org == nil {
		return sandbox.Audience{Fallback: true}
	}
	if run.HeldCall != nil {
		// A HELD CALL IS PUT TO WHO MAY ANSWER IT, whatever the run named.
		return heldAudience(company, run, r.engine.adminSeats())
	}
	return resolveAudience(company.Org, r.engine.LookupSecret, r.engine.WithheldContacts(),
		run, label)
}

// MayAnswer reports whether whoever holds seat may answer a parked question in
// the conversation now ([sandbox.AudienceResolver.MayAnswer]), as the
// authority table composes the seat's holder ([turnRequesters.Requester]).
func (r audienceResolver) MayAnswer(ctx context.Context, seat string) (bool, error) {
	p, err := turnRequesters(r).Requester(ctx, seat)
	return holderMayAnswer(p, err)
}

// holderMayAnswer is [audienceResolver.MayAnswer]'s decision over the seat's
// holder as the authority table composed it: an agent seat the chart holds
// answers; a human seat answers only where a person holds it and may act now.
//
// Not a seat nobody holds, though the authority table lets its contacts keep
// its shares: a question is put to the person holding the seat. Not a seat the
// chart lost (errNoSuchSeat). Any other error is UNKNOWN.
func holderMayAnswer(p iam.Principal, err error) (bool, error) {
	switch {
	case errors.Is(err, errNoSuchSeat):
		return false, nil
	case err != nil:
		return false, err
	case p.Kind == iam.KindSeat:
		return true, nil
	}
	return p.Kind == iam.KindPerson && p.ID != uuid.Nil && p.Stage.MayAct(), nil
}

// The labels a run's ask names its audience by, beside a free name: the
// sandbox's own ([sandbox.AskToRequester] and its kin), which `ask_and_wait`
// describes to the run and [askBrief] repeats.
const (
	audienceRequester = sandbox.AskToRequester
	audienceManager   = sandbox.AskToManager
	audienceTeam      = sandbox.AskToTeam
)

// exactTiers are the colleague match methods a NAMED audience may resolve
// through, never a substring or fuzzy match: a question is put to a person on a
// harness's say-so, and a guessed person gets somebody else's question. An
// approximate name is one the chart does not have, so the question falls back.
var exactTiers = []colleague.Method{
	colleague.MethodExactHandle, colleague.MethodExternalID,
	colleague.MethodExactName, colleague.MethodExactTitle, colleague.MethodCaseInsensitive,
}

// resolveAudience is the rule itself, over a chart value so it is exercised
// without an engine. lookup resolves the chart's `${VAR}` contact ids, which a
// name may be ([builtin.Corpus]). withheld is [Engine.WithheldContacts]: a
// suspended or departed holder is not put a question by name, as a seat's own
// colleague lookup does not find them; nil withholds nobody.
func resolveAudience(o *org.Organization, lookup org.EnvLookup, withheld func(handle string) bool,
	run sandbox.PendingRun, label string) sandbox.Audience {
	seat := o.SeatByHandle(run.AgentHandle)
	named := namedAudience(o, lookup, withheld, seat, run, label)
	if len(named) > 0 {
		return sandbox.Audience{Handles: named}
	}
	return sandbox.Audience{Handles: leadChain(o, seat), Fallback: true}
}

// namedAudience is the seats a label names, or nothing when it names nobody
// this chart has.
func namedAudience(o *org.Organization, lookup org.EnvLookup, withheld func(handle string) bool,
	seat *org.Role, run sandbox.PendingRun, label string) []string {
	label = strings.TrimPrefix(strings.TrimSpace(label), "@")
	switch strings.ToLower(label) {
	case "":
		return nil
	case audienceRequester:
		// WHO WOKE THE TURN, recorded at the launch (the one frame that saw
		// the trigger) by its seat's handle; a seat the org lost is nobody.
		if found := o.Role(run.Requester); found != nil {
			return []string{found.Handle()}
		}
		return nil
	case audienceManager:
		if seat == nil {
			return nil
		}
		if manager := o.Manager(seat); manager != nil {
			return []string{manager.Handle()}
		}
		return nil
	case audienceTeam:
		return teamOf(o, seat)
	}
	found := colleague.Resolve(label, builtin.Corpus(o, lookup, withheld))
	if len(found) != 1 || !slices.Contains(exactTiers, found[0].Method) {
		return nil
	}
	return []string{found[0].Seat.Handle}
}

// teamOf is the unit a seat sits in, as a question can be put to it: the
// unit's lead and the PEOPLE beside the seat. Agents are left out, since the
// seat could have asked a teammate agent itself, and so is the seat.
func teamOf(o *org.Organization, seat *org.Role) []string {
	if seat == nil {
		return nil
	}
	unit := o.UnitFor(seat)
	if unit == nil {
		return nil
	}
	var out []string
	add := func(r *org.Role) {
		if r == nil || r == seat || slices.Contains(out, r.Handle()) {
			return
		}
		out = append(out, r.Handle())
	}
	add(o.EffectiveLead(unit))
	for _, member := range unit.Roles {
		if member.IsHuman() {
			add(member)
		}
	}
	return out
}

// leadChain is the fallback: who is answerable for this seat, nearest first —
// its managers up to the top of the chart, or, for a seat nobody manages, the
// leads of the units that hold it from the innermost out.
func leadChain(o *org.Organization, seat *org.Role) []string {
	if seat == nil {
		return nil
	}
	var out []string
	add := func(r *org.Role) {
		if r == nil || r == seat || slices.Contains(out, r.Handle()) {
			return
		}
		out = append(out, r.Handle())
	}
	for _, manager := range o.Ancestors(seat) {
		add(manager)
	}
	if len(out) > 0 {
		return out
	}
	units := o.UnitChainFor(seat)
	for i := len(units) - 1; i >= 0; i-- {
		add(o.EffectiveLead(units[i]))
	}
	return out
}

// askBrief is the standing instruction that tells an executor run how to get
// a person's answer, and whom it can name when it asks. It gives TWO WAYS: a
// question the run can go on without is asked with the seat's own tools and
// answered in its next turn, and only one the work cannot proceed without parks
// the run through `ask_and_wait` (ADR-0068); a run told only of the park holds
// its box on every question, and told of neither it guesses. It asks for
// OPTIONS as the tool's options, never prose a person cannot answer with one
// press. The roster and manager are handles, so a `to` copying either resolves
// through [exactTiers] rather than falling back. Written for the tools the run
// is listed ([askWithoutWaiting]). Beside it go the PEOPLE who lead the seat,
// to whom a browser seat's brief sends its run: the manager this text names
// may be an agent.
func askBrief(o *org.Organization, seat *org.Role) sandbox.AskBrief {
	var roster, leads []string
	manager := ""
	if o != nil && seat != nil {
		leads = orgchart.PeopleLeading(o, seat.Handle())
		if unit := o.UnitFor(seat); unit != nil {
			for _, member := range unit.Roles {
				if member != seat {
					roster = append(roster, member.Handle())
				}
			}
		}
		if m := o.Manager(seat); m != nil {
			manager = m.Handle()
		}
	}
	parked := []string{
		"### If you cannot go on without the answer",
		"You CANNOT pause to ask interactively, so park this run rather than guess:",
		"1. Commit and push your work in progress.",
		"2. Call `" + builtin.AskAndWaitTool + "` with a specific, self-contained `question` " +
			"in one sentence, the `context` the person needs in Markdown (what you found, " +
			"what is at stake, links to what you cite), `to` (`" + sandbox.AskToRequester +
			"` for a clarification of what was asked, `" + sandbox.AskToTeam + "` for a " +
			"design or technical decision, `" + sandbox.AskToManager + "`, or a teammate's " +
			"handle) and the `branch` exactly as you pushed it.",
		fmt.Sprintf("   When the person has to CHOOSE, give %d to %d `options` (each an `id`, "+
			"a short `label` and a `detail` on what choosing it means), the one you "+
			"`recommended`, your `rationale`, and the `role` they answer in. Never write "+
			"the options into the question or the context: a person answers options with "+
			"one press, and prose with a reply they have to compose.",
			decision.MinOptions, decision.MaxOptions),
		"3. End your turn as soon as it is recorded, without calling `" + runner.SubmitWorkTool +
			"`. When they answer, this session continues where you stopped, with their " +
			"answer as your next prompt — on this machine, or on a fresh one from that " +
			"branch if this one is gone by then. Only where the session cannot be continued " +
			"does a fresh run start from that branch with your question and their answer.",
	}
	if len(roster) > 0 {
		parked = append(parked, "Teammates you can name: "+strings.Join(roster, ", ")+".")
	}
	if manager != "" {
		parked = append(parked, "Your manager: "+manager+".")
	}
	return sandbox.AskBrief{Leads: leads, Text: func(tools []string) string {
		return strings.Join(append([]string{
			"## When you need a person's answer",
			"### If you can go on without it",
			askWithoutWaiting(tools),
		}, parked...), "\n")
	}}
}

// askWithoutWaiting is how a run asks a question it can go on without: with the
// comment tool where tools, the run's, hold it, which a run of a company on
// another tracker or none does not, and in a message. It names no place to
// send one: a turn a schedule woke was asked nowhere.
func askWithoutWaiting(tools []string) string {
	with := "send whoever owes the answer a message"
	if slices.Contains(tools, builtin.CommentOnWorkTool) {
		with = "`" + builtin.CommentOnWorkTool + "` with `ask` naming whoever owes the answer puts " +
			"the question on the work item, or send them a message"
	}
	return "Ask with your tools and keep working: " + with + ". Then finish your turn as usual with `" +
		runner.SubmitWorkTool + "`, saying what is waiting on whom. Their answer wakes a new turn of " +
		"yours; do not wait for it here."
}
