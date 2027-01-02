package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Whom a run's question is for. The harness names its audience in its own words
// (`requester`, `manager`, `team`, or a colleague's name), and that label is
// resolved against the chart WHENEVER SOMEBODY ASKS, never kept: the reply's
// match, every list and the live panel ask the one function here, so a question
// that waited for a seat's lead waits for its new lead from the moment the chart
// names them. A label that names nobody the chart has FALLS BACK to the seat's
// lead chain ([leadChain]) and says so, so a question never waits on nobody while
// somebody is answerable for the seat.

// audienceResolver resolves a run's audience against the live epoch.
type audienceResolver struct{ engine *Engine }

// Audience says whom a run's question is for, as this node's running company
// has it ([sandbox.AudienceResolver]).
func (e *Engine) Audience() sandbox.AudienceResolver { return audienceResolver{engine: e} }

var _ sandbox.AudienceResolver = audienceResolver{}

// AudienceOf implements [sandbox.AudienceResolver].
func (r audienceResolver) AudienceOf(run sandbox.PendingRun) (sandbox.Audience, error) {
	if run.EngineAnswers() {
		// A WAIT IS PUT TO NOBODY: the engine answers it once the run it waits
		// for leaves (ADR-0176), or its own calls return, and a person carrying
		// it on early answers it on the dashboard's route, by authority.
		return sandbox.Audience{}, nil
	}
	company := r.engine.Company()
	if company == nil || company.Org == nil {
		return sandbox.Audience{}, errNoOrg
	}
	if run.HeldCall != nil {
		// A HELD CALL IS PUT TO WHO MAY ANSWER IT, whatever the run named.
		return heldAudience(company, run), nil
	}
	named := resolveAudience(company.Org, r.engine.LookupSecret, r.engine.WithheldContacts(), run)
	if run.AsksApproval() {
		return approvalAudience(company.Org, run, named), nil
	}
	return named, nil
}

// Administers implements [sandbox.AudienceResolver], by the routed point read a
// requester is composed from, whose cost doesn't grow with the directory.
func (r audienceResolver) Administers(ctx context.Context, seat string) (bool, error) {
	rows, ok := r.engine.callerRows(ctx)
	if !ok || r.engine.router == nil {
		return false, errNoDirectory
	}
	h, held, err := rows.requester(ctx, r.engine.router, seat)
	if err != nil {
		return false, err
	}
	return held && !h.Removed && h.Stage.MayAct() && slices.Contains(h.Grants, iam.GrantAdmin), nil
}

// MayAnswer reports whether whoever holds seat may answer run's question in the
// conversation now ([sandbox.AudienceResolver.MayAnswer]), as the authority
// table composes the seat's holder ([turnRequesters.Requester]).
func (r audienceResolver) MayAnswer(ctx context.Context, run sandbox.PendingRun, seat string) (bool, error) {
	p, err := turnRequesters(r).Requester(ctx, seat)
	return holderMayAnswer(p, err, run.AsksApproval())
}

// holderMayAnswer is [audienceResolver.MayAnswer]'s decision over the seat's
// holder as the authority table composed it: an agent seat the chart holds
// answers, but for an approval, which no agent gives; a human seat answers only
// where a person holds it and may act now.
//
// Not a seat nobody holds, though the authority table lets its contacts keep
// its shares: a question is put to the person holding the seat. Not a seat the
// chart lost (errNoSuchSeat). Any other error is UNKNOWN.
func holderMayAnswer(p iam.Principal, err error, approval bool) (bool, error) {
	switch {
	case errors.Is(err, errNoSuchSeat):
		return false, nil
	case err != nil:
		return false, err
	case p.Kind == iam.KindSeat:
		return !approval, nil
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
	run sandbox.PendingRun) sandbox.Audience {
	seat := o.SeatByHandle(run.AgentHandle)
	named := namedAudience(o, lookup, withheld, seat, run)
	if len(named) > 0 {
		return sandbox.Audience{Handles: named}
	}
	return sandbox.Audience{Handles: leadChain(o, seat), Fallback: true}
}

// approvalAudience is who a step or a plan run's harness asks about is put to: the
// people among named, else the people who lead its seat, nearest first, else the
// administrators. PEOPLE ALONE, as a held call's is ([heldAudience]): no agent may let
// a run go on, so one put to an agent reaches nobody who may.
func approvalAudience(o *org.Organization, run sandbox.PendingRun, named sandbox.Audience) sandbox.Audience {
	people := slices.DeleteFunc(slices.Clone(named.Handles), func(handle string) bool {
		seat := o.Role(handle)
		return seat == nil || !seat.IsHuman()
	})
	if len(people) > 0 {
		return sandbox.Audience{Handles: people, Fallback: named.Fallback}
	}
	people = orgchart.PeopleLeading(o, run.AgentHandle)
	return sandbox.Audience{Handles: people, Administrators: len(people) == 0, Fallback: true}
}

// namedAudience is the seats run's label ([sandbox.PendingRun.Audience]) names, or
// nothing when it names nobody this chart has.
func namedAudience(o *org.Organization, lookup org.EnvLookup, withheld func(handle string) bool,
	seat *org.Role, run sandbox.PendingRun) []string {
	label := strings.TrimPrefix(strings.TrimSpace(run.Audience), "@")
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

// askBrief is the standing instruction that tells an executor run when to ask a
// person ([askFirst]), how to get their answer, and whom it can name when it asks.
// It gives TWO WAYS ([askWays]): a run told only of the park holds its box on every
// question, and told of neither it guesses. What a park takes is its tool's to say
// ([builtin.AskAndWait]). The roster and manager are handles, so a `to` copying
// either resolves through [exactTiers] rather than falling back. Beside it go
// the PEOPLE who lead the seat, to whom a browser seat's brief sends its run:
// the manager this text names may be an agent. A run whose harness reviews its steps, reviewed,
// is told what that goes by too ([reviewBrief]).
func askBrief(o *org.Organization, seat *org.Role, reviewed *sandbox.AutoMode) sandbox.AskBrief {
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
	var named []string
	if len(roster) > 0 {
		named = append(named, "Teammates you can name: "+strings.Join(roster, ", ")+".")
	}
	if manager != "" {
		named = append(named, "Your manager: "+manager+".")
	}
	brief := sandbox.AskBrief{Leads: leads, Text: func(tools []string) string {
		return strings.Join(append([]string{"## When you need a person's answer", askFirst, askWays(tools)}, named...), "\n")
	}}
	if reviewed != nil {
		brief.Reviewed = func(mayAsk bool) string { return reviewBrief(reviewed.People, mayAsk) }
	}
	return brief
}

// askFirst is when a run asks: what it may change is what its work asks for and what whoever
// asked has allowed in words, whether or not its harness holds a step back for it.
const askFirst = "Ask before you change something this work doesn't ask for. The steps the work itself takes need no " +
	"question, nor does anything whoever asked for it said you may do."

// askWays is the two ways a run gets a person's answer: with the comment tool
// where tools, the run's, hold it, which a run of a company on another tracker
// or none does not, or a message, answered in its next turn; and the park, for
// an answer the work cannot proceed without (ADR-0068). It names no place to
// send a message: a turn a schedule woke was asked nowhere.
func askWays(tools []string) string {
	with := "a message"
	if slices.Contains(tools, builtin.CommentOnWorkTool) {
		with = "`" + builtin.CommentOnWorkTool + "`'s `ask` or a message"
	}
	return "Nobody is at the terminal to answer you. If you can go on without the answer, ask whoever owes it " +
		"with " + with + ", and finish as usual, saying in `" + runner.SubmitWorkTool + "` what waits on whom: " +
		"their answer wakes a new turn. If you can't, don't guess: park this run with `" + builtin.AskAndWaitTool +
		"`, and end your turn without `" + runner.SubmitWorkTool + "`."
}
