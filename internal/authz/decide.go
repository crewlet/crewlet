package authz

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// Class is one authority rule, shared by every action that obeys it.
//
// THE RULES ARE THE CLOSED SET, NOT THE VERBS. There are dozens of verbs and
// sixteen ways to decide one, so a table keyed on the verb would state
// sixteen rules dozens of times and drift on whichever copy somebody edited.
// A verb picks its class in [rules] and the class is written once, here.
type Class string

const (
	// ClassEverybody — everybody's overview: the org chart, the agents'
	// status, spend, schedules, who to ask, the routes that admit a request
	// a tool then decides. Any principal whose stage may act, and nothing
	// else asked.
	//
	// A CLASS RATHER THAN AN ABSENT ROW, because "no rule" is refused
	// ([ReasonUnknownAction]) — a verb somebody forgot must not ship open —
	// and a verb everybody may take is a decision that has to be written
	// down where a reader can see it was made.
	ClassEverybody Class = "everybody"

	// ClassApp — using one app: every tracker read and write, every page
	// read and write. Whoever holds the row's app ([rule.app]), which an
	// administrator holds through [iam.Expand].
	ClassApp Class = "app"

	// ClassAppOrAsked — a work item somebody may be ASKED about. Whoever
	// holds the row's app, OR the person an open ask on the item names
	// ([Object.Asked]): somebody asked a question must be able to read and
	// answer it without using Worklet.
	//
	// THE ASKED ARM IS NARROW. It admits only a caller an OPEN ask names,
	// and only once a surface has read the item and resolved its asks; an
	// unread object is [ErrUnresolved] for a caller without the app, so the
	// surface reads the row and decides again. The tracker's writer still
	// refuses an answer from anybody but the person asked.
	ClassAppOrAsked Class = "app_or_asked"

	// ClassSelf — the acting principal's OWN working state: its skills, a
	// tool skill it loads into this session, its executor sessions.
	//
	// NO ADMIN PATH, which makes it its own class rather than
	// [ClassOwnRecord]. internal/agent/builtin states the boundary: these
	// verbs take no handle at all, or one seat's state would become shared.
	// Somebody else READING a seat's trail is a different verb with its
	// own rule ([ActionSeatTrailRead]); admitting it here too would be a
	// second answer to one question, the drift this package exists to remove.
	ClassSelf Class = "self"

	// ClassOwnRecord — a person's own inbox and pins. The owner, or the
	// admin path that lets an administrator unstick a departed person's
	// queue — and the row's app beside either ([rule.app]).
	//
	// NO LEAD PATH. A lead may re-order what their report works on
	// ([ClassOwnOrLead]); marking somebody's mail read is not the same
	// gesture and nobody asked for it.
	ClassOwnRecord Class = "own_record"

	// ClassOwnOrLead — a person's priorities and their day, and a seat's
	// own controls and trail. The owner, whoever leads them, or the admin
	// path — and the row's app beside any of them, where the row names one.
	ClassOwnOrLead Class = "own_or_lead"

	// ClassSavedView — a saved view, whose authority follows what the view
	// IS rather than who is asking. A view naming an OWNER is that person's
	// own record; a view naming none is SHARED on its container, so it is
	// that container's lead.
	//
	// ONE CLASS AND NOT TWO VERBS: the table is keyed on the ACTION, so two
	// verbs would let the CALLER choose which question is asked, and a
	// caller writing a shared view would ask the personal one.
	// It reads the container's KIND for [Chart.LeadsUnit]'s reason; the
	// WORKSPACE container reaches no relation, so a company-wide tab is the
	// admin path alone.
	ClassSavedView Class = "saved_view"

	// ClassContainer — a container's own policy. For a PROJECT: its
	// fields, its default assignee, a task's routing unit, a tag rename, the
	// project's archive. Whoever leads that container, or the admin path —
	// and the object's KIND picks which of the two relations is asked.
	ClassContainer Class = "container"

	// ClassTidy — taking one's own work out of circulation and putting it
	// back: trashing, restoring and renaming a page, removing and restoring
	// a work item, archiving and reopening a chat room. Its container's
	// lead, the admin path, OR whoever WROTE it ([Object.Author]). A unit's
	// room has its UNIT as container; a named room has none, so only its
	// creator and admin tidy it.
	//
	// THE AUTHOR ARM MAKES IT ITS OWN CLASS rather than [ClassDestructive]:
	// withdrawing one's own work needs no lead. It does NOT reach anybody
	// else's: a subtree of items under theirs stays the lead's, and a PURGE,
	// which nothing undoes, stays admin's.
	ClassTidy Class = "tidy"

	// ClassSubtree — the org chart: the seats and units of the company
	// document. The admin path, or a LEAD over the part concerned: a unit
	// is in a principal's SUBTREE when they effectively lead it or any unit
	// above it ([Chart.LeadsUnit]); [Object.Container] names the unit a
	// change reaches, empty for the company root ([ReasonNotLead]).
	// The surface asks it of every place a write reaches, before and after
	// (internal/api/configapi), or a lead could hand their unit away and
	// gain authority outside their team. A WRITE NOBODY HAS READ YET
	// ([Object.Unresolved]) is admitted to anybody bound to a seat so the
	// surface can read it and decide; the gate asks NO CHART, or a lead
	// alone in a team they are about to staff would be refused.
	ClassSubtree Class = "subtree"

	// ClassDestructive — moving a task out of its project and removing a
	// file from one. The CONTAINER's lead, or the admin path: a colleague
	// may file work in a project and may not carry it away again.
	ClassDestructive Class = "destructive"

	// ClassAuthored — editing and removing a remark: a comment on a page or
	// on a work item, a chat message. Whoever wrote it, or the admin path —
	// and the admin path decides on the UNREAD remark ([Object.Unresolved]),
	// so a moderator never has to read a message to take it down.
	ClassAuthored Class = "authored"

	// ClassAdmin — running the company: configuration, secrets,
	// integrations, the catalogue, the tool-skill pages, the directory's
	// writes, the deployment, the company-wide trail, the purges. Admin,
	// and nobody else.
	ClassAdmin Class = "admin"

	// ClassDirectory — one person's directory row and what hangs off it:
	// reading it, their credentials, their sessions. The person the row is
	// ABOUT, or admin.
	//
	// THE OBJECT IS A PERSON ID, never a login or a handle — the one place
	// in the table where that holds, and it is forced: a person changes
	// their login, and a self check against a mutable name would open
	// somebody else's row the day they swapped.
	ClassDirectory Class = "directory"

	// ClassShared is one artifact, decided by the caller's ROLE on it, the
	// best of owning it, a share naming their seat, a unit they sit in or
	// the whole company, and leading the agent that owns it. The row names
	// the least role it admits ([rule.minRole]); the owner holds every role.
	// See "An artifact is decided per object, by its shares" in the package
	// doc, and [decideShared] for the order of its arms.
	//
	// A RELATION CLASS, so a row that also names the `artifacts` app asks it
	// beside the role ([withApp]): an editor without the app writes the
	// artifact's data and does not publish it.
	ClassShared Class = "shared"

	// ClassNamed is a gesture the company document reserves for
	// administrators and the people it names for it ([Object.Named]):
	// approving an agent's production command over SSH. Admin, or a principal
	// whose seat the object names: the list names seat handles, and a login
	// that spells one is nobody's. Nobody else, not a lead: who may approve is
	// a list the company wrote, not a line of the chart.
	ClassNamed Class = "named"
)

// Classes are the sixteen, in declaration order.
var Classes = []Class{
	ClassEverybody, ClassApp, ClassAppOrAsked, ClassSelf,
	ClassOwnRecord, ClassOwnOrLead, ClassSavedView, ClassContainer,
	ClassTidy, ClassSubtree, ClassDestructive, ClassAuthored, ClassAdmin,
	ClassDirectory, ClassShared, ClassNamed,
}

// relationClasses are the classes that decide on the principal's RELATION to
// the object (its owner, its lead, its author, a share) and that ask the
// row's app beside the relation ([withApp]).
var relationClasses = []Class{
	ClassOwnRecord, ClassOwnOrLead, ClassSavedView, ClassContainer,
	ClassTidy, ClassDestructive, ClassAuthored, ClassShared,
}

// Decide answers whether p may do a to o.
//
// # The order of the checks is the contract
//
// Stage first (a half-enrolled principal holds permissions it may not use).
// Then the class: none is REFUSED (a build mistake the completeness test and
// [Router.Handle] catch), with NO error: [Decision.Unknown] would 503 forever.
// Then the verb's bars ([rule.humanOnly], [rule.seatOnly], [rule.seatOwn],
// [rule.seated], [rule.presence]; before the class, or after where the bar
// spares the self arm; [assistBar], [concealed]), a seat grant ([rule.seatGrant];
// an agent's whole answer), the class (admin path before the chart, the row's
// app after it, [withApp]), the step-up proof last. [Combine] keeps the order.
func Decide(ctx context.Context, p iam.Principal, a Action, o Object, chart Chart,
	clock fleettime.Clock) Decision {

	return decide(ctx, p, a, o, chart, clock, Checking(ctx))
}

// checkKey marks a request context as a check ([WithCheck]).
type checkKey struct{}

// WithCheck is ctx marked as a check of its route's write: what the router
// sets for a request [IsCheck] admits, so every decision the handler asks
// beside the route's own (a seat decided where it sits, the company's own
// verb) is decided as the same check, at the read's proof.
func WithCheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, checkKey{}, true)
}

// Checking reports a context [WithCheck] marked.
func Checking(ctx context.Context) bool {
	marked, _ := ctx.Value(checkKey{}).(bool)
	return marked
}

// decide is [Decide] for a request that is, or is not, a check of its write
// ([IsCheck], ADR-0055). A check is the write's verb decided by every rule the
// write is, but two: the proof it asks is the read's, since it changes
// nothing, and an assistant's read grant may carry it on a row the assistant
// otherwise sends only as an approved request ([assistBar]).
func decide(ctx context.Context, p iam.Principal, a Action, o Object, chart Chart,
	clock fleettime.Clock, check bool) Decision {

	if !p.Stage.MayAct() {
		return Decision{Reason: ReasonStage}
	}
	r, known := ruleOf(a)
	if !known {
		return Decision{Reason: ReasonUnknownAction}
	}
	// AN AGENT NEVER TAKES A HUMAN-ONLY VERB, checked before the class so
	// the refusal names what it actually is: an agent holding the
	// permission is told it is a seat, not that it lacks a capability it
	// plainly has. See [rule.humanOnly].
	if r.humanOnly && p.Kind == iam.KindSeat {
		return concealed(ctx, p, r, o, chart, Decision{Reason: ReasonSeatRefused})
	}
	// AND NOTHING BUT AN AGENT TAKES A SEAT-ONLY ONE, for the mirror
	// reason: a person holding admin is told the verb is an agent's, not
	// sent to ask for a permission that would change nothing. See
	// [rule.seatOnly].
	if r.seatOnly && p.Kind != iam.KindSeat {
		return concealed(ctx, p, r, o, chart, Decision{Reason: ReasonSeatOnly})
	}
	// AND AN AGENT TAKES AN OWN-SEAT VERB ON ITS OWN OBJECT ALONE, before
	// the class could admit it as a seat's lead; an owner nobody has read yet
	// is to be resolved, as the class would say. See [rule.seatOwn].
	if r.seatOwn && p.Kind == iam.KindSeat {
		if o.Unresolved {
			return Decision{Reason: ReasonNotSelf, Err: ErrUnresolved}
		}
		if o.Owner == "" || p.Seat != o.Owner {
			return concealed(ctx, p, r, o, chart, Decision{Reason: ReasonNotSelf})
		}
	}
	// AND A VERB MADE AS A SEAT IS NOT A CREDENTIAL'S ACTING AS ITSELF,
	// whatever it holds: no permission gives it a seat to be answered or
	// attributed as. See [rule.seated].
	if r.seated && !seated(p) {
		return concealed(ctx, p, r, o, chart, Decision{Reason: ReasonUnseated})
	}
	_, throughToken := p.MachineToken()
	if throughToken && (r.presence == PresenceRequired || r.presence == PresencePerson) ||
		r.presence == PresencePerson && p.Kind != iam.KindPerson {
		return concealed(ctx, p, r, o, chart, Decision{Reason: ReasonTokenRefused})
	}
	if bar, barred := assistBar(p, a, r, check); barred {
		return concealed(ctx, p, r, o, chart, bar)
	}
	if bar, barred := engineBar(p, a, r); barred {
		return concealed(ctx, p, r, o, chart, bar)
	}
	var d Decision
	if r.seatGrant != "" && p.Kind == iam.KindSeat {
		d = decideSeatGrant(ctx, p, r.seatGrant, chart)
	} else {
		d = withApp(p, r, decideClass(ctx, p, r, o, chart))
	}
	// THE PROOF LAST, and only over an ADMISSION: a refusal is already
	// the answer, and an unknown is already "ask me again". See the
	// package doc and [rule.recency].
	if d.Unknown() || !d.Allowed {
		return d
	}
	// AN ARM ONLY A PERSON MAY TAKE, now that the class has said which arm
	// admitted: the self arm of a row that spares it is the token acting
	// as its own owner, and every other arm is somebody else's record.
	if throughToken && r.presence == PresenceRequiredForOthers &&
		d.Reason != ReasonSelf {

		return Decision{Reason: ReasonTokenRefused}
	}
	need := recencyFor(r, d)
	if check {
		need = iam.RecencyAny
	}
	if p.Proved(need, clock) {
		return d
	}
	return Decision{Reason: ReasonStepUp, Recency: need, Grants: d.Grants}
}

// assistBar is the bar a request made through the Dashboard Assistant meets
// on this row, and whether it meets one (ADR-0052).
//
// THE CREDENTIAL'S CLASS DECIDES, NEVER ITS SPELLING: a [iam.Principal.Via]
// naming the assistant's class is the assistant's even if the rest does not
// parse. Two bars, asked before the class (no chart answer lifts them): a
// verb the assistant never takes ([assistantNever]; the zero class fails
// closed) is [ReasonAssistRefused]; a read grant (any scope but exec) on an
// approved-request or person-present row is [ReasonAssistScope]. An EXEC
// grant is admitted to a person-present row: its one request was approved
// by the person in their own session at the step-up (ADR-0051), which IS the
// presence. A check of an approved row is a read's ([IsCheck], ADR-0055).
func assistBar(p iam.Principal, a Action, r rule, check bool) (Decision, bool) {
	if !strings.HasPrefix(p.Via, iam.AssistPrefix) {
		return Decision{}, false
	}
	class := assistOf(a, r)
	readable := class == AssistRead || (check && class == AssistApprove)
	switch {
	case class != AssistRead && class != AssistApprove:
		return Decision{Reason: ReasonAssistRefused}, true
	case p.AssistScope != iam.AssistScopeExec &&
		(!readable || r.presence != PresenceOptional):
		return Decision{Reason: ReasonAssistScope}, true
	}
	return Decision{}, false
}

// engineBar is the bar the engine's OWN principal ([iam.KindEngine], the
// Advisor) meets on this row, and whether it meets one (ADR-3361).
//
// NOBODY IS THERE, so whatever grants it holds it takes two kinds of verb: one
// that only reads, by the assistant's column, which already sorts every verb and
// carries the human-only list, and one whose row says it may act alone
// ([rule.alone]). A verb that needs a person present is neither.
func engineBar(p iam.Principal, a Action, r rule) (Decision, bool) {
	if p.Kind != iam.KindEngine {
		return Decision{}, false
	}
	if class := assistOf(a, r); r.presence == PresenceOptional &&
		(class == AssistRead || class == AssistApprove && r.alone) {
		return Decision{}, false
	}
	return Decision{Reason: ReasonNotAlone}, true
}

// assistedRead reports a principal acting through an assistant grant that is
// not an approved request's: a read grant, or one whose scope is missing or
// unknown, which reads as read.
func assistedRead(p iam.Principal) bool {
	return strings.HasPrefix(p.Via, iam.AssistPrefix) && p.AssistScope != iam.AssistScopeExec
}

// readMethod reports a method that only reads.
func readMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// concealed answers a bar on the VERB (an agent taking a person's verb, a
// token taking one needing somebody present, and so on) for the object it was
// asked of: the bar itself, except where the object is an artifact the caller
// holds NO RELATION to, which is answered as [ClassShared] answers such a
// caller, not found. Every bar takes it.
//
// THE BAR WOULD OTHERWISE BE AN EXISTENCE ORACLE: surfaces answer an unknown
// id 404, so a 403 for an existing artifact tells a caller with no relation
// that a private one exists (03 section 2.7). The bar keeps its own name for
// everybody the artifact is disclosed to (audience, administrator). A relation
// the chart could not answer is unknown: the node cannot tell which is true.
func concealed(ctx context.Context, p iam.Principal, r rule, o Object, chart Chart,
	bar Decision) Decision {

	if r.class != ClassShared || o.Unresolved || (o.Owner == "" && len(o.Shares) == 0) ||
		p.Can(adminGrant) {

		return bar
	}
	rel := relate(ctx, p, o, chart)
	switch {
	case rel.role != "":
		return bar
	case rel.err != nil:
		return Decision{Reason: ReasonNotShared, Err: rel.err}
	}
	return consulting(Decision{Reason: ReasonNotShared, Standing: rel.standing(false)},
		adminGrant)
}

// recencyFor is the proof a row asks of the arm that admitted d: the row's own
// window, or its self arm's where the row states one ([rule.selfRecency]).
//
// THE ARM IS READ OFF THE DECISION'S REASON, which is what the class
// concluded — never off the object, which says what was named and not which
// rule let the caller through: an administrator naming themselves is admitted
// as themselves, and asked what anybody is asked about their own record.
func recencyFor(r rule, d Decision) iam.Recency {
	if d.Reason == ReasonSelf && r.selfRecency != "" {
		return r.selfRecency
	}
	return r.recency
}

// decideClass is the class half of [Decide]: the one rule a row names, asked
// of this principal and this object, with every precondition [Decide] owns
// already settled.
func decideClass(ctx context.Context, p iam.Principal, r rule, o Object,
	chart Chart) Decision {

	switch r.class {
	case ClassEverybody:
		return Decision{Allowed: true, Reason: ReasonEverybody}

	case ClassApp:
		return granted(p, r.app)

	case ClassAppOrAsked:
		if p.Can(r.app) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, r.app)
		}
		// THE PERSON ASKED, by the seat they hold or the login they act
		// under — an ask names a seat handle, and a person acting as
		// their seat is named by it.
		if o.Asked != "" && (p.Seat != "" && p.Seat == o.Asked ||
			p.Login != "" && p.Login == o.Asked) {

			return Decision{Allowed: true, Reason: ReasonAsked}
		}
		if o.Unresolved {
			// NOBODY HAS READ THE ITEM YET, so nobody knows whether an
			// open ask on it names this caller: read it, resolve its
			// asks, and decide again on the row.
			return Decision{Reason: ReasonNoGrant, Err: ErrUnresolved}
		}
		return consulting(Decision{Reason: ReasonNoGrant}, r.app)

	case ClassSelf:
		// THE OBJECT IS THE CALLER, OR IT IS NOBODY. These verbs take no
		// handle, so an absent owner is not a caller who forgot to name
		// one — it is the shape of the verb, and reading it as
		// [ReasonUnnamed] would refuse every one of them. An owner that
		// names somebody else can only come from a caller inventing one.
		switch {
		case o.Owner == "":
			return Decision{Allowed: true, Reason: ReasonSelf}
		case p.Login != "" && p.Login == o.Owner,
			p.Seat != "" && p.Seat == o.Owner:
			return Decision{Allowed: true, Reason: ReasonSelf}
		}
		return Decision{Reason: ReasonNotSelf}

	case ClassOwnRecord, ClassOwnOrLead:
		// NO PERMISSION ON THE UNNAMED REFUSAL: it is taken before the
		// admin path is consulted, so no permission would have changed it.
		if o.Owner == "" {
			return Decision{Reason: ReasonUnnamed}
		}
		if p.Login != "" && p.Login == o.Owner {
			return consulting(Decision{Allowed: true, Reason: ReasonSelf}, adminGrant)
		}
		// THE SEAT COUNTS AS THE LOGIN for a principal acting as one.
		// A seat writes its own record as itself, and its login is the
		// machine or person behind it — comparing only the login would
		// refuse every seat its own inbox.
		if p.Seat != "" && p.Seat == o.Owner {
			return consulting(Decision{Allowed: true, Reason: ReasonSelf}, adminGrant)
		}
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		if r.class == ClassOwnRecord {
			return consulting(Decision{Reason: ReasonNotSelf}, adminGrant)
		}
		// A PERSON THE OBJECT NAMES FOR IT beside the leads: the people a
		// delegated-decisions rule puts the seat's request to, or whom a
		// seat's follow-up works for.
		for _, name := range o.Named {
			if name != "" && p.Seat == name {
				return consulting(Decision{Allowed: true, Reason: ReasonAsked}, adminGrant)
			}
		}
		if o.Unresolved {
			// NOBODY KNOWS WHOSE RECORD THIS IS YET — see
			// [Object.Unresolved] — and the only admission left is
			// leading whoever turns out to hold it.
			return consulting(leadsSomebody(ctx, chart, actorOf(p)), adminGrant)
		}
		return consulting(leads(ctx, chart, actorOf(p), o.Owner, ReasonNotSelf),
			adminGrant)

	case ClassSavedView:
		// EVERY ANSWER BELOW IS ONE THE ADMIN PATH WOULD HAVE
		// OVERRIDDEN, because it is consulted first.
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		// A PERSONAL VIEW IS A RECORD AND NOT A TAB, so it takes
		// [ClassOwnRecord]'s answer and not [ClassOwnOrLead]'s: a lead
		// re-orders what their report works on, and rearranging the
		// tabs above it is a gesture nobody asked a lead to make.
		if o.Owner != "" {
			if p.Login != "" && p.Login == o.Owner ||
				p.Seat != "" && p.Seat == o.Owner {

				return consulting(Decision{Allowed: true, Reason: ReasonSelf}, adminGrant)
			}
			return consulting(Decision{Reason: ReasonNotSelf}, adminGrant)
		}
		if o.Container == "" {
			return consulting(Decision{Reason: ReasonUnnamed}, adminGrant)
		}
		switch o.ContainerKind {
		case KindProject:
			return consulting(leadsProject(ctx, chart, actorOf(p), o.Container), adminGrant)
		case KindUnit:
			return consulting(leadsUnit(ctx, chart, actorOf(p), o.Container), adminGrant)
		case KindPerson:
			// A SHARED VIEW ON SOMEBODY'S PAGE, which is theirs and
			// their lead's — the opposite of the personal arm above,
			// because this one is a tab on a page other people read
			// rather than a strip only its owner sees.
			if p.Login != "" && p.Login == o.Container ||
				p.Seat != "" && p.Seat == o.Container {

				return consulting(Decision{Allowed: true, Reason: ReasonSelf}, adminGrant)
			}
			return consulting(leads(ctx, chart, actorOf(p), o.Container, ReasonNotSelf), adminGrant)
		}
		// THE WORKSPACE, and anything this build does not know. A tab
		// every person in the company lands on is the admin path,
		// which the check above is.
		return consulting(Decision{Reason: ReasonNotLead}, adminGrant)

	case ClassContainer, ClassDestructive:
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		if o.Unresolved && o.Container == "" {
			// THE ROW IS NOT READ YET, so nobody knows which project it
			// is filed in: read it and decide again. Answered as a
			// refusal naming nothing, a surface offering verbs before it
			// had read a row listed none of these to a project's own
			// lead.
			return Decision{Reason: ReasonNotLead, Err: ErrUnresolved}
		}
		if o.Container == "" {
			return consulting(Decision{Reason: ReasonUnnamed}, adminGrant)
		}
		return consulting(leadsByKind(ctx, chart, actorOf(p), o), adminGrant)

	case ClassTidy:
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		// THE AUTHOR TIDIES THEIR OWN, by the login they act under or the
		// seat they hold — a bound person's writes are recorded under
		// their seat's handle.
		if o.Author != "" && (p.Login != "" && p.Login == o.Author ||
			p.Seat != "" && p.Seat == o.Author) {

			return consulting(Decision{Allowed: true, Reason: ReasonAuthor}, adminGrant)
		}
		if o.Unresolved {
			// NOBODY HAS READ THE ROW, so neither its author nor its
			// container is known: read it and decide again.
			return Decision{Reason: ReasonNotLead, Err: ErrUnresolved}
		}
		if o.Container == "" {
			if o.Kind == KindChannel {
				// A NAMED ROOM BELONGS TO NO UNIT, which is its shape
				// rather than a field nobody filled: there is no lead
				// to ask, so it is its creator's and admin's. Refused
				// as unnamed, a colleague was told the call named no
				// container — a fix nobody could make.
				return consulting(Decision{Reason: ReasonNotAuthor}, adminGrant)
			}
			return consulting(Decision{Reason: ReasonUnnamed}, adminGrant)
		}
		return consulting(leadsByKind(ctx, chart, actorOf(p), o), adminGrant)

	case ClassSubtree:
		// THE ADMIN PATH, and it needs no chart.
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		if o.Unresolved {
			// THE BODY IS NOT READ YET. Anybody bound to a seat could
			// lead some unit, so the surface reads the write and
			// decides each place it reaches; nobody else leads any.
			if p.Seat == "" {
				return consulting(Decision{Reason: ReasonNotLead}, adminGrant)
			}
			return consulting(Decision{Allowed: true, Reason: ReasonLead}, adminGrant)
		}
		if o.Container == "" {
			// THE ROOT IS REFUSED AS A UNIT SOMEBODY ELSE LEADS IS, with
			// no chart asked: the remedy is the same permission, and the
			// surface decides a read of an id it cannot find at the root,
			// so a reason of its own would tell that read apart from a
			// seat in another team.
			return consulting(Decision{Reason: ReasonNotLead}, adminGrant)
		}
		return consulting(leadsUnit(ctx, chart, actorOf(p), o.Container), adminGrant)

	case ClassAuthored:
		if o.Author == "" {
			if !o.Unresolved {
				return Decision{Reason: ReasonUnnamed}
			}
			// NOBODY HAS READ THE REMARK, so nobody knows who wrote it:
			// admin is admitted on the unread row — which is what lets a
			// moderator take down a message in a room they cannot read,
			// never shown it — and anybody else reads it and decides
			// again on its author.
			if p.Can(adminGrant) {
				return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
			}
			return Decision{Reason: ReasonNotAuthor, Err: ErrUnresolved}
		}
		if p.Login != "" && p.Login == o.Author {
			return consulting(Decision{Allowed: true, Reason: ReasonAuthor}, adminGrant)
		}
		if p.Seat != "" && p.Seat == o.Author {
			return consulting(Decision{Allowed: true, Reason: ReasonAuthor}, adminGrant)
		}
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		return consulting(Decision{Reason: ReasonNotAuthor}, adminGrant)

	case ClassAdmin:
		return granted(p, adminGrant)

	case ClassDirectory:
		// THE PERSON THEMSELVES FIRST, compared on the ID and never on
		// a name. An object naming nobody — a listing — cannot reach
		// this arm, which is correct: a listing is not about anybody
		// in particular, so it falls through to admin.
		if o.Owner != "" && p.ID != uuid.Nil && p.ID.String() == o.Owner {
			return consulting(Decision{Allowed: true, Reason: ReasonSelf}, adminGrant)
		}
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		// NO GRANT rather than NOT SELF, because the permission is what
		// almost every caller here is missing and the self arm is the
		// exception — telling somebody without admin that they "are not
		// that person" sends them to the wrong fix.
		return consulting(Decision{Reason: ReasonNoGrant}, adminGrant)

	case ClassShared:
		return decideShared(ctx, p, r, o, chart)

	case ClassNamed:
		if p.Can(adminGrant) {
			return consulting(Decision{Allowed: true, Reason: ReasonGrant}, adminGrant)
		}
		for _, name := range o.Named {
			if name != "" && p.Seat == name {
				return consulting(Decision{Allowed: true, Reason: ReasonAsked}, adminGrant)
			}
		}
		// NO GRANT: admin is what a caller the document does not name is
		// missing, and the list is a person's to change, not this caller's.
		return consulting(Decision{Reason: ReasonNoGrant}, adminGrant)
	}
	// UNREACHABLE WHILE Classes AND THIS SWITCH AGREE, which a test in
	// this package asserts in both directions. It is a refusal rather
	// than a panic for the reason the unknown action above is: the safe
	// answer to "I have no rule" is no.
	return Decision{Reason: ReasonUnknownAction}
}

// decideSeatGrant is an agent seat on a row naming grant: admitted exactly
// where the chart says its role carries the grant ([Chart.SeatGranted]),
// refused [ReasonNotGranted] where it does not, and UNKNOWN where the chart
// cannot say — never a refusal, for [Chart]'s reason: a seat whose role does
// carry the grant, told on a lagging node that it does not, would go and ask
// for something it already holds.
//
// IT NAMES THE GRANT ([Decision.SeatGrant]) on every answer and NO PERMISSION
// on any: no permission a seat could hold would change it, and the remedy is
// the role's, in the company document.
func decideSeatGrant(ctx context.Context, p iam.Principal, grant SeatGrant, chart Chart) Decision {
	switch {
	case p.Seat == "":
		return Decision{Reason: ReasonNotGranted, SeatGrant: grant}
	case chart == nil:
		return Decision{Reason: ReasonNotGranted, SeatGrant: grant, Err: ErrNoChart}
	}
	held, err := chart.SeatGranted(ctx, p.Seat, grant)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotGranted, SeatGrant: grant, Err: err}
	case held:
		return Decision{Allowed: true, Reason: ReasonSeatGrant, SeatGrant: grant}
	}
	return Decision{Reason: ReasonNotGranted, SeatGrant: grant}
}

// withApp holds a RELATION class's decision to the row's app ([rule.app]).
//
// AFTER THE CLASS, so the refusal names exactly what would admit. A caller
// the relation admitted, or would only have told to RESOLVE ([ErrUnresolved]),
// who lacks the app is one app short, refused before anything is read; one the
// relation refused is told admin, which covers every app. A chart that could
// not answer cannot admit a caller the app refuses (every arm needs the app,
// admin through [iam.Expand]), so unknown would be a 503 for a sure no.
// UNCHANGED for a row naming no app, a non-relation class, and a caller
// holding the app, whose unknown stays unknown.
func withApp(p iam.Principal, r rule, d Decision) Decision {
	if r.app == "" || !slices.Contains(relationClasses, r.class) || p.Can(r.app) {
		return d
	}
	// Admitted, told to resolve, or a chart that could not answer: none of
	// them can be an admission for a caller without the app.
	if d.Allowed || d.Err != nil {
		return consulting(Decision{Reason: ReasonNoGrant}, r.app)
	}
	return d
}

// granted is the permission check, with the two reasons it produces.
//
// An EMPTY permission names nothing in [Decision.Grants], because there is no
// permission that would have admitted anybody: it is a gate somebody forgot
// to fill in, and a refusal naming "" as the remedy would send a reader to
// ask for a permission that does not exist.
func granted(p iam.Principal, g iam.Grant) Decision {
	if g == "" {
		return Decision{Reason: ReasonNoGrant}
	}
	if p.Can(g) {
		return consulting(Decision{Allowed: true, Reason: ReasonGrant}, g)
	}
	return consulting(Decision{Reason: ReasonNoGrant}, g)
}

// consulting records which permissions the rule that decided would have
// admitted the principal on — see [Decision.Grants].
//
// ONE HELPER RATHER THAN A FIELD SET AT EACH RETURN, so an arm reads as the
// rule it is and the grant list is stated once per arm rather than once per
// outcome. The slice is always fresh: a caller appending to one decision's
// grants must not be editing another's.
func consulting(d Decision, grants ...iam.Grant) Decision {
	d.Grants = append([]iam.Grant(nil), grants...)
	return d
}

// leadsUnit asks the chart whether the actor leads one unit.
//
// THE SAME THREE-VALUED SHAPE [leadsProject] has, and written beside it
// rather than folded into it with a flag: the two ask different questions of
// the chart, and a parameter choosing between them is a call site that can
// pass the wrong one.
func leadsUnit(ctx context.Context, chart Chart, actor, unit string) Decision {
	if actor == "" {
		return Decision{Reason: ReasonNotLead}
	}
	if chart == nil {
		return Decision{Reason: ReasonNotLead, Err: ErrNoChart}
	}
	leads, err := chart.LeadsUnit(ctx, actor, unit)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotLead, Err: err}
	case leads:
		return Decision{Allowed: true, Reason: ReasonLead}
	}
	return Decision{Reason: ReasonNotLead}
}

// leads asks the chart, and turns a chart that could not answer into UNKNOWN.
//
// refusal is the reason a `false` carries, which differs by class: not leading
// somebody's priorities is "not yours and you do not lead them", where the
// container classes have only the one relation to report.
func leads(ctx context.Context, chart Chart, actor, subject string, refusal Reason) Decision {
	if actor == "" {
		return Decision{Reason: refusal}
	}
	if chart == nil {
		return Decision{Reason: ReasonNotLead, Err: ErrNoChart}
	}
	ok, err := chart.Leads(ctx, actor, subject)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotLead, Err: err}
	case ok:
		return Decision{Allowed: true, Reason: ReasonLead}
	}
	return Decision{Reason: refusal}
}

// leadsSomebody is [leads] for an owner nobody has resolved yet: a caller who
// leads nobody is refused EXACTLY as [leads] refuses them on a seat they do
// not lead — the same reason, and the same grants once the class adds them —
// so the refusal cannot say whether the name was ever looked up; a caller who
// leads somebody is told to resolve the name and ask again ([ErrUnresolved]);
// and a chart that cannot say is unknown, as it is everywhere.
func leadsSomebody(ctx context.Context, chart Chart, actor string) Decision {
	if actor == "" {
		return Decision{Reason: ReasonNotSelf}
	}
	if chart == nil {
		return Decision{Reason: ReasonNotLead, Err: ErrNoChart}
	}
	ok, err := chart.LeadsAnyone(ctx, actor)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotLead, Err: err}
	case ok:
		return Decision{Reason: ReasonNotLead, Err: ErrUnresolved}
	}
	return Decision{Reason: ReasonNotSelf}
}

// leadsContainer is [leads] over a page container key.
func leadsContainer(ctx context.Context, chart Chart, actor, container string) Decision {
	if actor == "" {
		return Decision{Reason: ReasonNotLead}
	}
	if chart == nil {
		return Decision{Reason: ReasonNotLead, Err: ErrNoChart}
	}
	ok, err := chart.LeadsContainer(ctx, actor, container)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotLead, Err: err}
	case ok:
		return Decision{Allowed: true, Reason: ReasonLead}
	}
	return Decision{Reason: ReasonNotLead}
}

// leadsProject is [leads] over a project key.
func leadsProject(ctx context.Context, chart Chart, actor, project string) Decision {
	if actor == "" {
		return Decision{Reason: ReasonNotLead}
	}
	if chart == nil {
		return Decision{Reason: ReasonNotLead, Err: ErrNoChart}
	}
	ok, err := chart.LeadsProject(ctx, actor, project)
	switch {
	case err != nil:
		return Decision{Reason: ReasonNotLead, Err: err}
	case ok:
		return Decision{Allowed: true, Reason: ReasonLead}
	}
	return Decision{Reason: ReasonNotLead}
}

// leadsByKind asks the chart about the container a task, a project, a page, a
// page container or a unit's chat room is filed in, by the relation its KIND
// names.
//
// THE KIND PICKS THE RELATION, for [Chart.LeadsContainer]'s reason: a page
// container, a tracker project and a unit are three key classes, and one
// relation asked with another's key matches only a company that spelled them
// the same — a unit's room asked as a project refused its unit's lead
// everywhere a project was not spelt like the unit.
func leadsByKind(ctx context.Context, chart Chart, actor string, o Object) Decision {
	switch o.Kind {
	case KindContainer, KindPage:
		return leadsContainer(ctx, chart, actor, o.Container)
	case KindChannel:
		return leadsUnit(ctx, chart, actor, o.Container)
	}
	return leadsProject(ctx, chart, actor, o.Container)
}

// seated reports whether p acts AS A SEAT — the one question [rule.seated]
// asks.
//
// [iam.ActorFor]'s ANSWER, never a field read here: a principal is seated
// exactly when the one attribution function names it by a seat — an agent by
// its own, a person by the human seat the identity directory binds them to —
// so the bar refuses exactly the principals whose writes would be attributed
// to a credential rather than a seat, and nobody else.
func seated(p iam.Principal) bool {
	switch iam.ActorFor(p).Kind {
	case iam.ActorAgent, iam.ActorHuman:
		return true
	}
	return false
}

// actorOf is the handle the CHART knows this principal by.
//
// THE SEAT, FALLING BACK TO THE LOGIN. A chart holds seats: a person — every
// person holds one — or a token bound to one is asked about by that seat's
// handle, and a principal bound to none (a token, or a service account) is
// asked about by their login, which the chart will not find — answering false, correctly, because
// they lead nobody in it.
func actorOf(p iam.Principal) string {
	if p.Seat != "" {
		return p.Seat
	}
	return p.Login
}
