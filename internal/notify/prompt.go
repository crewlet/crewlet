package notify

import (
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Prompt is everything the spine needs to know about ONE third-party app.
//
// Eight questions, each asked by a different part of the spine (Build,
// Provenance, SubjectIsLabel, Addressed, PartitionKey, ConversationIdentity,
// WakesActor, DigestNote), so one interface rather than eight registries that
// could drift about what a source is. Each method's doc
// names who asks and why its conservative answer is what it is.
//
// A third-party app implements it; nothing in the spine does. The generic
// fallback answers for a source with no prompt, the most conservative reading
// of each question.
type Prompt interface {
	// Source is the integration name this prompt answers for.
	Source() string

	// Build renders the notification as the ask a seat is given.
	//
	// n.Body ARRIVES FENCED: [Render], the one caller, has already put it
	// inside a fence of the wake's token labelled by [Prompt.Provenance]
	// (ADR-0040), and a blank one as it is. WHATEVER ELSE SOMEBODY CHOSE, a
	// title, a name, a link, stands outside that fence, so a prompt writes it
	// in quotes ([Inbound.Quoted], [Inbound.Titled],
	// [types.NotificationFact.Said]): bare, it reads as the engine's. What a
	// prompt fences of its own AHEAD of the body is what the conversation began
	// with, which a merged trigger tells once ([Coalesce]).
	//
	// A nil parties renders the raw ids, as a node with no org context has to.
	Build(n Inbound, parties Parties) string

	// Provenance is what the notification's body is (the surface it was read
	// from) and who wrote it: what the spine fences it as ([Render]) and what
	// the turn's ask is fenced as for a model judging for the seat.
	//
	// Asked of the source because only it knows its surfaces: a code host's
	// body is a comment on one event and a description on the next, and who
	// CAUSED the event is often not who wrote the body. Most sources answer from
	// what their parser stamped ([Stated]); a chat message answers from its
	// sender. An author nobody can name is no author, which the fence labels
	// `external`.
	Provenance(n Inbound, parties Parties) Provenance

	// SubjectIsLabel reports that the subject is the SURFACE's name for the
	// event (the same words on every event) rather than part of what was sent.
	//
	// The turn's ask leads with the subject, content on most sources. A chat
	// backend's is the room, the same on every message there: leading with it
	// would open every chat turn's ask with words that say nothing of what was
	// asked. Only the source knows which kind it writes.
	//
	// The conservative answer is FALSE: a label read as content costs a few
	// repeated words, content read as a label drops what was sent.
	SubjectIsLabel(n Inbound) bool

	// Addressed reports that somebody is waiting on THIS seat for an
	// answer: a direct message, a personal mention, an assignment.
	//
	// The turn engine's delivery check reads it: an addressed turn may not end
	// in silence, which to the asker is indistinguishable from a lost message;
	// an unaddressed one may do nothing, which makes triage cheap.
	//
	// Only the app can say which events are an ask (a tracker's routing reason,
	// a chat backend's channel type and whether the seat was named), so it is
	// not pattern-matched centrally. The conservative answer is FALSE: a seat
	// wrongly told nobody waits may stay silent, while one wrongly told somebody
	// waits must post something on every broadcast it observes.
	Addressed(n Inbound) bool

	// PartitionKey is the SOURCE-LOCAL grouping key: which other events
	// this one is handled together with.
	//
	// Local ("ENG-42", "C42:1718.003") because the caller namespaces it. Empty
	// means no key can be derived and the event is never merged.
	//
	// Two readers: the broker partitions a seat's inbox by it and the coalescer
	// merges a partition into one trigger. A parked executor matches on the
	// identity instead: a person answers on the conversation, and their reply
	// often lands in a finer partition than the question.
	PartitionKey(metadata map[string]string, subject string) string

	// ConversationIdentity is the SOURCE-LOCAL identity of the ongoing
	// conversation: what the executor log and conversation_key file this
	// event under. Namespaced like [Prompt.PartitionKey]; empty means
	// none. REQUIRED, not an optional side-interface, whose type assertion would
	// give a source that forgot it a silent default.
	//
	// THE INVARIANT EVERY IMPLEMENTATION OWES: the identity is CONSTANT ACROSS
	// EVERY EVENT IN A PARTITION, so a partition key is the identity or a finer
	// cut of it; else a coalesced turn's key would depend on which event sorted
	// first. [ChatPrompt] and Worklet's cut finer (Worklet's by the surface a
	// wake owes its reply on, so a merge never drops one of two promises).
	ConversationIdentity(metadata map[string]string, subject string) string

	// WakesActor reports whether a notification reaches the party who
	// caused it, overriding the self-action rule.
	//
	// True for the OUTCOME of the actor's own action (a failed pipeline names
	// the pusher, who has to fix it); false for what the actor already knows,
	// nearly everything. See [WakesActor] for a source with no prompt.
	//
	// HANDED THE WHOLE NOTIFICATION, never its event type alone: the native
	// tracker answers by the ROUTING REASON the parser stamped on each
	// recipient's copy. A status change that unblocked a task reaches its actor
	// as `unblocked` and no other copy, yet the type is `status` on all, so a
	// type-only answer is no for every copy.
	WakesActor(n Inbound) bool

	// DigestNote is what the ENGINE says of one earlier constituent of a merged
	// trigger beside its sender, on one line: what holds for that one alone, so
	// that the latest one's own lines can't say it, such as until when whoever
	// wrote it waits for an answer. "" for a source that has nothing of the kind.
	DigestNote(metadata map[string]string) string
}

// Inbound is one notification as the spine sees it.
//
// The third-party app's parser produces this; everything downstream reads
// it. It is deliberately flat and stringly-typed in Metadata: what a
// third-party app puts there is its own business, and the spine's only
// interest is the handful of keys the prompt itself reads back.
type Inbound struct {
	Source string

	// EventType is the third-party app's own name for what happened:
	// "issue_comment", "message", "pipeline.failed".
	EventType string

	// Sender is the external id of whoever sent it, in the source's namespace. What
	// the app calls them is a label beside it ([ActorNameField]). A colleague is
	// found by [CausedBy], never by this alone.
	Sender string

	// Writer is who wrote the record a FIRST-PARTY notice announces — set by
	// the engine's own producers alone, from the record ([FirstPartyWriter]),
	// and nil on every vendor's: a first-party Sender is a handle, a login or
	// a node's name, and only the record's actor kind says which. See
	// [types.NotificationWriter].
	Writer *types.NotificationWriter

	// SentFor is [types.ExternalNotification.SentFor], which the service finds out as it
	// delivers ([Options.WordsBetween]). A parser never sets it: its payload doesn't say.
	SentFor *types.WorkingFor

	Subject string

	// SubjectRefs is what Subject names, set by a first-party parser that
	// built the subject as a [named.Line] (package named).
	SubjectRefs []named.Ref

	// SubjectFromOutside is [types.ExternalNotification.SubjectFromOutside], set by a
	// first-party parser off the record, which its writer read it into.
	SubjectFromOutside bool

	// Body is the message as it arrived, raw. The prompt turns it into the
	// enriched trigger and is handed it fenced ([Render]); every other
	// question the spine asks of a notification is asked of it raw.
	Body string

	Metadata map[string]string

	// Origin is what this notification is about and why it reaches its
	// recipient ([types.TriggerOrigin]), SET BY A FIRST-PARTY PARSER PER
	// RECIPIENT: the reason is the recipient's own. The delivery carries it
	// onto the notification it publishes, so the turn it wakes is filed
	// under the object a person holds. Zero on every vendor edge.
	Origin types.TriggerOrigin

	// Comment declares that this is a comment or a message its actor has just
	// written, nothing else having happened ([types.ExternalNotification.Comment]):
	// SET BY THE PARSER, the one place that knows what the event was
	// ([Commented] for a source that stamps who wrote the body). A parser that
	// sets nothing has declared none.
	Comment *types.NotificationComment

	// Happened is what happened, where that is more than words somebody wrote
	// ([types.ExternalNotification.Happened]): SET BY THE PARSER PER RECIPIENT,
	// and what the source's prompt opens on. Never beside Comment.
	Happened *types.NotificationEvent

	// Beside is what the source states beside a Comment, such as its link, for the
	// turn it begins: its prompt shows it, and the notification does not keep it, as
	// a run at work is told of a comment by its item, its place and its words.
	Beside *types.NotificationEvent

	// Fence is the token a prompt fences the foreign text it weaves into the
	// trigger under ([provenance.Fence]): minted by the delivery for this
	// wake alone and recorded on the notification it publishes, so the turn
	// that reads the trigger can re-key those fences onto its own. Set by the
	// service, never by a parser.
	Fence provenance.Boundary

	// Owes names the CHAT SURFACE the woken seat promised to post on, when the
	// promise is not simply "answer where you were asked" ([Prompt.Addressed]).
	//
	// SET BY THE PARSER, PER RECIPIENT, because only it knows which copy of one
	// change carries a promise: the tracker's `answered` wake to an asker whose
	// decision said it would report the outcome in a channel, not the other
	// copies. Empty, on every vendor edge, owes nothing beyond the source.
	//
	// A FIELD, not a [Prompt] method: it is one first-party promise, and nine
	// prompts answering "" would be nine places to forget a merge must carry it.
	Owes string
}

// Quoted is value, which somebody chose, as a prompt writes it outside every fence: in
// quotes, on one line, held to [types.MaxFactRunes] characters and defused under b
// ([provenance.Quoted]). "" for nothing to show.
func Quoted(b provenance.Boundary, value string) string {
	return provenance.Quoted(b, value, types.MaxFactRunes)
}

// OneLine is value as [Quoted] writes it, without the quotes ([provenance.OneLine]): a
// name whose every character was checked, such as a handle, and one within a fence.
func OneLine(b provenance.Boundary, value string) string {
	return provenance.OneLine(b, value, types.MaxFactRunes)
}

// Quoted is [Quoted] under n's own token, in which the fence of n's body is written.
func (n Inbound) Quoted(value string) string { return Quoted(n.Fence, value) }

// Titled is n's subject as its prompt writes it, title being the one of what it is about,
// which its parser ended the subject with: what the engine wrote before it as it is, and
// the title quoted ([Inbound.Quoted]). Quoted whole where title does not end it, so that
// no title stands bare for a parser that wrote its subject otherwise.
func (n Inbound) Titled(title string) string {
	if lead, ok := strings.CutSuffix(n.Subject, title); ok && title != "" {
		return lead + n.Quoted(title)
	}
	return n.Quoted(n.Subject)
}

// FirstPartyWriter is the writer a first-party notice states
// ([Inbound.Writer]) as the record names it: the seat's handle for a seat's or
// a person's write (iam.ActorFor), the credential's login with its recorded
// apps (iam.ActorApps) for a credential acting as no seat, nothing for the
// engine's. THE KIND DECIDES, NEVER THE SPELLING: a handle can be a node's name.
//
// THE ONE PLACE A WRITER IS BUILT, so no credential's write goes without the
// apps a woken turn may use (none is worked for as a stranger), nor an agent's
// without whom it was written for (ADR-0109). Apps are kept for a credential
// alone, known ones, once each, in iam.Apps order; the carrier for an agent's
// write and the engine's word on what is somebody's: an item, an act on Gitlet,
// an outsider's email. The store refuses it elsewhere (types.WrittenFor.For).
func FirstPartyWriter(kind iam.ActorKind, actor string, apps []iam.Grant,
	workingFor *types.WorkingFor) *types.NotificationWriter {

	w := &types.NotificationWriter{Kind: kind}
	switch kind {
	case iam.ActorAgent, iam.ActorHuman:
		w.Seat = strings.TrimSpace(actor)
	case iam.ActorOperator:
		w.Login = strings.TrimSpace(actor)
		w.Apps = knownApps(apps)
	}
	if (kind == iam.ActorAgent || kind == iam.ActorSystem) && workingFor != nil {
		w.WorkingFor = workingFor.Clone()
		w.WorkingFor.Apps = knownApps(workingFor.Apps)
	}
	return w
}

// knownApps is apps as a writer carries them: only the apps this build knows,
// once each, in iam.Apps order, and nil for none.
func knownApps(apps []iam.Grant) []iam.Grant { return types.KnownGrants(iam.Apps, apps) }

// Parties resolves a third-party app's external id to a colleague in the org.
//
// An interface rather than the registry itself so a prompt can be built and
// tested without an organization, and so the prompt package never becomes a
// second place that knows how a party is resolved.
type Parties interface {
	// ByExternalID resolves a transport-scoped external id. The second
	// result is false when nobody matches, which is ordinary: most senders
	// on a shared channel are not colleagues.
	//
	// It answers for EVERY source, the engine's own included: on a
	// first-party source the id is the seat's handle, and the registry
	// answers it as one ([NewRegistry]'s handle namespaces) — so a reader
	// that asks whoever a trigger names, without knowing which sources are
	// the engine's, is answered the same colleague a first-party prompt
	// names.
	ByExternalID(transport, externalID string) (Party, bool)

	// ByHandle resolves a seat's own identity.
	//
	// FOR THE FIRST-PARTY SOURCES, whose actor IS a handle: nothing on
	// Worklet or Doclet authenticates as an account
	// somewhere else, so a prompt that already holds the handle asks by it
	// rather than through a namespace.
	//
	// A vendor parser must NOT reach for this to shortcut a lookup its
	// payload cannot support — an app's id is not a handle, and treating
	// one as the other resolves to nobody in the ordinary case and to the
	// WRONG seat in the case where a handle happens to collide.
	ByHandle(handle string) (Party, bool)
}

// Party is one addressable member of the company, human or agent.
type Party struct {
	Handle string
	Name   string

	// AgentID is the seat's derived runtime id, and the ZERO VALUE is
	// meaningful twice over: a human seat never has one, and neither does
	// a party the registry could not derive one for. Both mean "not
	// addressable as an agent", which is the only thing a caller does with
	// it — so the two need not be told apart here.
	//
	// Derived rather than looked up (a UUIDv5 over the org name and the
	// handle, ADR-0013), which is what lets one node address a seat another
	// node is running.
	AgentID uuid.UUID

	// Human marks a seat that is addressable and never spawned. It changes what
	// a prompt TELLS the agent: a human replies on the external surface,
	// asynchronously, and is never called into a meet — so a prompt that
	// rendered a person as an agent would send the seat looking for a tool that
	// will never answer.
	Human bool
}

// Label renders a party as a prompt names them.
//
// Agents render as "Role (handle)": the role is what a model recognises from
// prior conversation and the handle is what a colleague lookup takes. Humans
// carry the fact of being human, because everything the seat can do next
// depends on it.
func (p Party) Label() string {
	name, handle := strings.TrimSpace(p.Name), strings.TrimSpace(p.Handle)
	if !p.Human {
		if name != "" && handle != "" {
			return name + " (" + handle + ")"
		}
		return cmpFirst(handle, name)
	}
	if name != "" && handle != "" {
		return name + " (" + handle + ", human colleague)"
	}
	if first := cmpFirst(name, handle); first != "" {
		return first + " (human colleague)"
	}
	return ""
}

func cmpFirst(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// Prompts is the per-source registry.
//
// A VALUE built and passed, not a package-level map: a mutable global would
// make registration order matter, leak one test's app into the next, and stop
// a process running two companies with different integration sets, as an epoch
// swap does.
//
// THE ZERO VALUE IS A REGISTRY WITH NO APPS and answers every source with the
// generic fallback, which is why the fallback is not a field: a field is nil
// wherever [NewPrompts] did not build the value, and a service handed a zero
// registry (every node has one before an integration is wired) would panic on
// the first delivery. The value is copied on every inbound event.
type Prompts struct {
	bySource map[string]Prompt
}

// NewPrompts builds a registry over the given third-party apps.
//
// A later entry for the same source REPLACES an earlier one, so a caller can
// layer an override over the defaults without having to filter the list first.
func NewPrompts(prompts ...Prompt) Prompts {
	registry := Prompts{bySource: make(map[string]Prompt, len(prompts))}
	for _, p := range prompts {
		if p == nil || p.Source() == "" {
			continue
		}
		registry.bySource[p.Source()] = p
	}
	return registry
}

// With returns a registry carrying one more third-party app.
//
// A COPY, so a service handing its registry to a delivery in flight cannot
// have it change underneath: the value is read once per event and a
// registration that mutated it in place would be a data race on the one path
// that runs on every inbound message.
func (r Prompts) With(p Prompt) Prompts {
	if p == nil || p.Source() == "" {
		return r
	}
	next := Prompts{bySource: maps.Clone(r.bySource)}
	if next.bySource == nil {
		next.bySource = map[string]Prompt{}
	}
	next.bySource[p.Source()] = p
	return next
}

// For returns the prompt for a source, or the generic fallback.
//
// NEVER NIL. Every caller would otherwise need the same nil check, and the one
// that forgot it would panic on an event from a source somebody added to
// config that afternoon.
func (r Prompts) For(source string) Prompt {
	if p, ok := r.bySource[source]; ok {
		return p
	}
	return Generic{}
}

// Sources names the third-party apps with a prompt of their own, sorted.
func (r Prompts) Sources() []string { return slices.Sorted(maps.Keys(r.bySource)) }

// Partition is the FULL partition key for a notification: the source's own
// local key, namespaced.
//
// Empty when the source cannot derive one, which the caller turns into the
// per-event fallback. It is a method on the registry rather than a function
// taking a Prompt so the namespacing rule has exactly one caller per key —
// two namespacing sites is how a Jira issue "42" and a GitLab issue "42" get
// to merge into one trigger on one of them and not the other.
func (r Prompts) Partition(n Inbound) string {
	return Namespaced(n.Source, r.For(n.Source).PartitionKey(n.Metadata, n.Subject))
}

// Conversation is the FULL conversation identity for a notification, through
// the same namespacing rule for the same reason.
func (r Prompts) Conversation(n Inbound) string {
	return Namespaced(n.Source, r.For(n.Source).ConversationIdentity(n.Metadata, n.Subject))
}
