package doclet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/routing"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Routing reasons, strongest claim first — which is the order [Parser.Parse]
// offers them in, and so their precedence (internal/routing: the first reason
// that names a handle is the one it hears under).
const (
	// ViaMention: named in a comment or an edit. A directed ask, and the
	// only reason a mute does not suppress.
	ViaMention = "mention"

	// ViaThread: an agent that asked something in the thread a reply is in,
	// woken by any reply there by somebody else (ADR-0113).
	ViaThread = "thread"

	// ViaWatcher: following the page.
	ViaWatcher = "watcher"

	// ViaLeadFallback: nobody here was named, so the lead of the unit that
	// owns the container gets it.
	//
	// IT FIRES FOR FEWER THINGS THAN THE TRACKER'S. An unassigned work item
	// is work nobody owns and must reach somebody; an unwatched page is
	// ordinarily just a page. So the fallback here is for a page CREATED,
	// TRASHED or changing STATUS in a team's container ([LeadWorthy]) — the
	// changes a lead has a reason to know about — and not for every save.
	ViaLeadFallback = "container_lead_fallback"
)

// RoutedViaField carries the reason on a notification.
const RoutedViaField = "routed_via"

// The metadata keys the prompt reads back.
//
// EVERY ONE HAS A PRODUCER AND A READER. The set used to carry three more — a
// status, a comment id and a head revision — each read by nothing, and each
// written from a shape this domain stopped putting on the wire when it moved
// onto its log. A key nobody sets and nobody reads is indistinguishable from
// one whose producer broke, which is exactly what had happened to all three.
const (
	MetaPageID     = "page_id"
	MetaContainer  = "container"
	MetaTitle      = "title"
	MetaVersion    = "version"
	MetaChangeID   = "change_id"
	MetaChangeKind = "change_kind"
)

// Leads maps a container key to the handle that owns it.
type Leads map[string]string

// Parser turns a page change into the notifications it implies.
type Parser struct {
	leads   Leads
	baseURL string
}

// ParserOptions configure a parser.
type ParserOptions struct {
	Leads   Leads
	BaseURL string
}

// NewParser builds the knowledge base's inbound parser.
func NewParser(opts ParserOptions) *Parser {
	leads := make(Leads, len(opts.Leads))
	for container, handle := range opts.Leads {
		leads[ContainerKey(container)] = handle
	}
	return &Parser{leads: leads, baseURL: strings.TrimRight(opts.BaseURL, "/")}
}

// Source is the integration name.
func (p *Parser) Source() string { return Source }

// Parse reports which seats a page change concerns.
//
// IT READS THE RECORD THE FEED DELIVERS, which is a [MutationRecord] — the
// same shape [Translator.Translate] encodes and the same one the tracker's own
// parser reads. It used to decode the body as a [Change], the shape the
// coordination family this domain replaced put on the wire; the two share a
// version field and almost no key, so every delivery decoded cleanly into a
// change with no page id, and every page notification in the company was
// silently dropped one line later.
func (p *Parser) Parse(ctx context.Context, w types.RawWebhook, reg *notify.Registry) ([]notify.Routed, error) {
	record, err := recordFromBody(w.Body)
	if err != nil {
		return nil, err
	}
	if record.Notify == nil {
		// A RECORD NOBODY ANNOUNCED reaching the parser at all means the
		// feed's own decision was bypassed — a replayed body, a test, a
		// second producer. Answering "nobody" rather than erroring keeps
		// the two layers independent: the feed decides what to relay and
		// this decides who it is for.
		return nil, nil
	}
	if record.Notify.PageID == "" {
		log.DebugContext(ctx, "pages_change_names_no_page", "change", record.OpID)
		return nil, nil
	}
	base := p.inbound(record)
	actor := record.Actor

	container := record.Notify.Container
	offered := offersLead(record.Notify)
	lead := ""
	if offered {
		lead = p.leads[ContainerKey(container)]
	}
	candidates := pageCandidates(record.Notify, lead)

	// THE LEAD IS CHECKED AGAINST THE ROSTER LIKE EVERY OTHER RECIPIENT. The
	// lead map is built from one epoch's org and this parser outlives that
	// epoch, so a lead whose seat was removed or whose handle was changed is
	// a handle the company no longer employs — and routing to one produces a
	// delivery that resolves to nobody at the far end of the notification
	// service, reported there as an undeliverable recipient rather than here,
	// where the container that reached nobody is named. A mention or a
	// watcher who left is dropped for the same reason.
	//
	// AND NO REASON HERE WAKES THE ACTOR (a nil wakesActor): a lead writing
	// in their own container, like anybody saving a page they watch, has
	// nothing to learn from the change they just made.
	refused := 0
	heard := routing.Heard(candidates, employs(reg, &refused), actor, nil)
	routed := routing.Waking(heard)
	if agentReference(record) {
		routed = peopleAndAskers(routed, reg, record.Notify.Awaiting)
	}
	held := routing.Held(heard, routed)
	if refused > 0 {
		log.Debug("pages_unknown_recipients_dropped", "count", refused,
			"page", base.Metadata[MetaTitle])
	}
	if len(routed) == 0 && len(held) == 0 {
		if offered {
			// A CHANGE ITS LEAD HAD A REASON TO KNOW ABOUT reached nobody:
			// the container has no lead (an empty `lead`), or its lead is
			// the actor, or is no longer a seat (counted above).
			log.Debug("pages_change_reaches_nobody", "container", container,
				"lead", lead, "actor", actor, "page", base.Metadata[MetaTitle])
		}
		return nil, nil
	}

	// No WakeAt: every wake takes its delivery's, the log's broker instant
	// ([notify.Routed.WakeAt]).
	out := make([]notify.Routed, 0, len(routed)+len(held))
	for _, c := range held {
		// TOLD AND NOT WOKEN: the held wake's record, never a delivery.
		out = append(out, notify.Routed{Inbound: notify.Inbound{Source: base.Source},
			To: notify.Recipient{Handle: c.Handle}, Held: true,
			WakeID: changefeed.WakeID(base.Metadata[MetaChangeID], c.Handle)})
	}
	for _, c := range routed {
		out = append(out, notify.Routed{
			Inbound: withVia(base, c.Reason),
			To:      notify.Recipient{Handle: c.Handle},
			// DERIVED, so a redelivery is recognisable as one. The feed's
			// claim is the first dedupe layer and it FAILS OPEN — a
			// coordination store that cannot be reached must not stop
			// notifications — so this is what catches what slips through.
			// See [changefeed.WakeID].
			WakeID: changefeed.WakeID(base.Metadata[MetaChangeID], c.Handle),
		})
	}
	return out, nil
}

// employs narrows the party registry to the one question routing asks —
// whether the company still employs a handle — and counts the handles it
// refuses, for the debug line a dropped recipient leaves.
//
// A NIL REGISTRY admits everybody, which is the honest answer for a deployment
// with no organization loaded yet.
func employs(reg *notify.Registry, refused *int) func(string) bool {
	if reg == nil {
		return nil
	}
	return func(handle string) bool {
		if _, ok := reg.ByHandle(handle); ok {
			return true
		}
		*refused++
		return false
	}
}

// agentReference reports an agent's comment that states it asks nothing: it
// wakes only the agents that asked in its thread, while the people it reaches
// are told as before (ADR-0113). An unstated one routes as it always did.
func agentReference(record MutationRecord) bool {
	return referenceOnly(record.ActorKind, record.Notify)
}

// referenceOnly is [agentReference] over what a writer's decide holds: an
// agent's comment or edit that states it asks nothing.
func referenceOnly(kind AuthorKind, n *Notify) bool {
	return kind == AuthorAgent && n != nil && n.Asks != nil && !*n.Asks &&
		(n.Kind == ChangeComment || n.Kind == ChangeCommentEdited)
}

// pageCandidates are a change's candidates in precedence order, from its Notify
// alone, with lead the container's lead its chart names, or none.
//
// THE TRACKER'S RULE AT ITS SMALLEST (internal/routing): a mention outranks a
// watch, so a watcher who is also named hears it once, as named. THE RECIPIENTS
// ARE THE WATCHERS MINUS THE MUTED, subtracted once at write time, so a handle
// that unwatched is not woken by a set that still remembers them. ONE BUILDER
// for the parser and for the store's decide, which asks it whether an agent
// other than the actor may wake ([mayWakeAnAgent]) with no lead, which only the
// parser's chart can name.
func pageCandidates(n *Notify, lead string) []routing.Candidate[string] {
	var b routing.Builder[string]
	b.AddAll(n.Mentions, ViaMention, true)
	b.AddAll(n.Awaiting, ViaThread, false)
	b.AddAll(n.Recipients, ViaWatcher, false)
	if offersLead(n) {
		b.Fallback(ViaLeadFallback, lead)
	}
	return b.Candidates()
}

// offersLead reports a change that falls back on its container's lead. AN
// ORDINARY SAVE NOBODY FOLLOWS falls back on nobody: a wiki fills up with
// pages nobody watches, and waking a lead for every one of them is how a lead
// learns to ignore the knowledge base entirely, so only a change [LeadWorthy]
// names offers the lead, and Route keeps that copy only when nobody named
// survived.
func offersLead(n *Notify) bool { return n.Container != "" && LeadWorthy(n.Kind) }

// mayWakeAnAgent reports whether a change by actor may wake an agent other than
// actor (ADR-0109), proved at decide time from its Notify alone
// ([Actor.recordedFor]):
//
//   - a change that offers its container's lead always may: the lead is the
//     parser's chart's to name, which the decide cannot see;
//   - an agent's comment or edit that asks nothing wakes only the people it
//     reaches and the askers its thread awaits ([Parser.Parse]), so it may
//     where the thread awaits anybody but actor;
//   - any other change may where anybody but actor is offered, since every
//     offered handle the roster still holds wakes.
func mayWakeAnAgent(n *Notify, actor Actor) bool {
	switch {
	case n == nil:
		return false
	case offersLead(n):
		return true
	case referenceOnly(actor.Kind, n):
		return slices.ContainsFunc(n.Awaiting, func(h string) bool { return h != actor.Handle })
	}
	return slices.ContainsFunc(pageCandidates(n, ""), func(c routing.Candidate[string]) bool {
		return c.Hears(actor.Handle, nil)
	})
}

// peopleAndAskers keeps the routed people and the agents that asked in the
// thread. A nil registry tells nobody apart and keeps everybody, as [employs]
// admits them.
func peopleAndAskers(routed []routing.Candidate[string], reg *notify.Registry,
	askers []string) []routing.Candidate[string] {

	if reg == nil {
		return routed
	}
	out := routed[:0:0]
	for _, c := range routed {
		party, ok := reg.ByHandle(c.Handle)
		if (ok && party.Human) || slices.Contains(askers, c.Handle) {
			out = append(out, c)
		}
	}
	return out
}

// LeadWorthy reports whether a change reaches the container's lead when
// nobody else was named.
//
// THREE KINDS, each a fact a lead has a reason to know: a page appearing in a
// team's container, one being trashed, and one changing status — published,
// or restored from the trash. A save, a label change or a move is not, and the
// lead's prompt has an opener for exactly these three.
func LeadWorthy(kind ChangeKind) bool {
	return kind == ChangeCreated || kind == ChangeRemoved || kind == ChangeStatus
}

func (p *Parser) inbound(record MutationRecord) notify.Inbound {
	n := record.Notify
	meta := map[string]string{
		notify.ActorField: record.Actor,
		MetaPageID:        n.PageID,
		MetaContainer:     n.Container,
		MetaTitle:         n.Title,
		MetaVersion:       fmt.Sprint(n.Version),
		MetaChangeID:      record.OpID,
		MetaChangeKind:    string(n.Kind),
	}
	if link := p.link(n.PageID); link != "" {
		meta["url"] = link
	}
	body := wakeBody(record)
	if body != "" {
		// WHO WROTE THE BODY, for the fence the spine puts it in
		// (ADR-0040): every word of a change's text is its author's — the
		// remark, the new page's opening line, the note they saved with —
		// and the record states their kind, which names them when the
		// roster no longer holds the handle. WHAT it is follows from the
		// kind of change alone ([Prompt.Provenance]), so it is not
		// stamped beside it.
		meta[notify.BodyAuthorField] = record.Actor
		meta[notify.BodyAuthorKindField] = string(record.ActorKind)
	}
	// THE PAGE IS NAMED by its title (package named), so a line about the
	// wake links to it.
	subject := named.Words("").Name(named.PageRef(n.PageID, n.Title))
	var declared *types.NotificationComment
	if n.Kind == ChangeComment {
		declared = notify.Commented(meta, body, "")
	}
	return notify.Inbound{
		Source:      Source,
		EventType:   string(n.Kind),
		Sender:      record.Actor,
		Comment:     declared,
		Subject:     subject.Text,
		SubjectRefs: subject.Refs,
		// THE TITLE BY WHOEVER WROTE THAT, never by who makes this change.
		SubjectFromOutside: n.TitleFromOutside,

		Body:     body,
		Metadata: meta,
		// AND WHO THE SENDER IS, by the record's own kind: a seat's handle
		// and a credential's login are spelled alike, and only the kind
		// tells a turn this wakes whether a colleague is asking
		// (notify.FirstPartyWriter); and whom an agent wrote it for, which
		// the turn this wakes works for (ADR-0109).
		Writer: notify.FirstPartyWriter(iam.ActorKind(record.ActorKind), record.Actor, record.ActorApps,
			record.WorkingFor),
	}
}

// wakeBody is what a woken seat reads of a change: a comment WHOLE, from the
// record that carries it, where the card's excerpt was cut from it.
//
// The card excerpt is a preview for a list of notices, whitespace collapsed
// and cut at [MaxExcerpt]; the wake prompt is the one message a seat ACTS on,
// and a remark cut at six hundred bytes there reads as the whole of what
// somebody wrote. RECOGNISED BY DERIVATION, never guessed: the comment is
// used exactly when the record's excerpt is what [excerpt] makes of it.
//
// A NEW PAGE'S wake keeps its excerpt — the page's first line — because the
// page is not a message: it can run to half a megabyte, and the wake is a
// pointer to it that its recipient opens with the knowledge-base tools.
func wakeBody(record MutationRecord) string {
	n := record.Notify
	if n == nil || n.Excerpt == "" {
		return ""
	}
	var patch PagePatch
	if json.Unmarshal(record.Mutation, &patch) != nil || patch.Comment == nil || patch.Comment.Body == nil {
		return n.Excerpt
	}
	if body := *patch.Comment.Body; excerpt(body) == n.Excerpt {
		return strings.TrimSpace(body)
	}
	return n.Excerpt
}

// excerptSource is what a change's excerpt is, by the kind of change that
// carried it — which on this surface decides it, since only a comment's change
// carries a remark: a remark on a comment, the page's opening line on a create,
// and the author's note about the change on every other kind (a save's
// message).
func excerptSource(kind ChangeKind) provenance.Source {
	switch kind {
	case ChangeComment, ChangeCommentEdited:
		return provenance.SourcePageComment
	case ChangeCreated:
		return provenance.SourcePageBody
	}
	return provenance.SourceChangeNote
}

// link is where the person a change woke opens the page: the DASHBOARD's
// address of it ([AddressPrefix]), on the dashboard's base.
//
// Never the REST route /doclet/pages/<id>, which it used to be: that answers JSON to a
// browser, and behind the guard when anonymous reads are off, so a seat that
// forwarded the link — as the shipped tool skill teaches it to forward links —
// handed a person an endpoint rather than a page. And never a base of the
// parser's own choosing: the dashboard address is the one the backlinks read
// ([Links]) and the one the dashboard's router resolves, so the three agree by
// construction.
func (p *Parser) link(pageID string) string {
	if p.baseURL == "" || pageID == "" {
		return ""
	}
	return p.baseURL + "/" + AddressPrefix + pageID
}

func withVia(base notify.Inbound, via string) notify.Inbound {
	meta := make(map[string]string, len(base.Metadata)+1)
	for k, v := range base.Metadata {
		meta[k] = v
	}
	meta[RoutedViaField] = via
	base.Metadata = meta
	if base.Comment == nil && via != ViaMention {
		// Never a mention outside a new comment: an ask of its own, which a
		// turn takes up.
		base.Happened = notify.Happening(happened(via, ChangeKind(base.EventType)),
			types.NotificationFact{Label: "Page", Value: base.Subject},
			types.NotificationFact{Label: "What happened", Value: changeLead(meta, "")},
			types.NotificationFact{Label: "Link", Value: meta["url"]})
	}
	return base
}

// recordFromBody recovers the record the feed relayed.
//
// THROUGH THE DOMAIN'S OWN DECODER, so a record a newer build wrote keeps every
// field it carried, unknown ones included, through a later re-encode.
//
// A RECORD NEEDING A FIELD THIS BUILD DOES NOT READ IS DEFERRED to a peer that
// reads it ([notify.Defer]), never refused: the notify service acks what a parser
// refuses on the ONE group every node takes inbound mail from, so the wake was
// lost to the whole fleet when an older node won its delivery during a roll
// (crewlet#993). This is the feed's own unread-record arm ([Translator]).
func recordFromBody(body map[string]any) (MutationRecord, error) {
	if len(body) == 0 {
		return MutationRecord{}, fmt.Errorf("doclet: the delivery carries no record")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return MutationRecord{}, fmt.Errorf("doclet: read the delivery: %w", err)
	}
	record, err := Decode(data)
	var unread *statelog.UnreadError
	if errors.As(err, &unread) {
		return MutationRecord{}, notify.Defer(notify.DeferNewerRecord, err)
	}
	return record, err
}

// AddressedKinds are the routing reasons that mean somebody is waiting.
//
// ONE, and that is the difference from the tracker: a page has no assignee,
// so the only thing that constitutes an ask here is somebody naming you.
// Marking a watcher copy addressed would oblige a seat to answer every save
// on every page it follows.
func AddressedKinds() []string { return []string{ViaMention} }

// Addressed reports whether this notification is an ask.
func Addressed(meta map[string]string) bool {
	return slices.Contains(AddressedKinds(), meta[RoutedViaField])
}
