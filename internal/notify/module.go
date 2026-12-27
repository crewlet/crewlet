package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

// The one parser and the one prompt of every module. Neither names an app:
// what a built-in integration writes out in a package of its own, the module's
// file says (internal/module), and internal/module/deliver has read.

// ModuleFollows is where a connection's conversations are remembered: the
// records chat's threads are kept in ([FollowStore]), with the connection as
// the backend, and the one read a module needs beside them. A chat message
// asks for one seat whether it follows; a module's event reaches the company
// once and asks who does.
type ModuleFollows interface {
	FollowStore
	Followers(ctx context.Context, backend, channel, thread string) (map[string]string, error)
}

// moduleChannel stands where a chat backend names a channel. What a module's
// event is about is a conversation by itself, and a key has no empty segment.
const moduleChannel = "about"

// maxModuleThread is the longest conversation id kept as it is. It is a
// stranger's words and becomes a key, whose escaping triples a byte.
const maxModuleThread = 200

// moduleThread is the thread a conversation's follows are kept under.
func moduleThread(about string) string {
	if len(about) <= maxModuleThread {
		return about
	}
	sum := sha256.Sum256([]byte(about))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// The most wakes a day that one agent gets from events that name nobody who
// acted.
//
// SUCH AN EVENT CAN BE THE AGENT'S OWN DOING, and nothing can tell: an agent
// that changes a page, is woken because the page changed, and changes it again
// would go on for ever, a turn each time. [Service]'s rate limit is per minute
// and a turn takes minutes, so it never sees this.
//
// Counted by what the event is about, which is where a loop turns, and high
// enough that a person's busy day on one thing passes. The second number is
// for a vendor that gives every event another subject, where the first counts
// to one each time. Both are judgment: no module's traffic has been measured.
const (
	ModuleWakesPerSubject    = 20
	ModuleWakesPerConnection = 200
)

// ModuleDeliveryWindow is how late a module's vendor may deliver
// ([Sequenced.Late]): the whole of the retry schedule the Standard Webhooks
// specification gives as its example, 75 hours and 35 minutes. A definition
// does not say how long its vendor retries.
const ModuleDeliveryWindow = 76 * time.Hour

// ModuleOptions is one connection of the company, as its parser needs it.
type ModuleOptions struct {
	// Connection is the name it has under `integrations:`, which is the
	// source of its deliveries and the namespace of its accounts.
	Connection string
	Definition *module.Definition

	// Value is what stands in one place of the definition, an agent's own or the
	// company's (`company.triage`), false for one nobody filled in. An error is a
	// store that could not say.
	Value func(ctx context.Context, agent, place string) (string, bool, error)

	Follows ModuleFollows

	// Counter counts across the fleet, since a loop's turns run on any node.
	Counter coord.Counter

	// Org is the company, whose units have the projects and the page spaces that an
	// event names.
	Org *org.Organization

	// Now is the clock, time.Now where it is nil.
	Now func() time.Time
}

// NewModule is the parser and the prompt of one connection.
func NewModule(o ModuleOptions) (Parser, Prompt, error) {
	switch {
	case o.Connection == "":
		return nil, nil, errors.New("notify: a module's parser needs the name of its connection")
	case o.Definition == nil || o.Definition.Webhook == nil:
		return nil, nil, fmt.Errorf("notify: the module of %q has no webhook, so nothing of it is parsed", o.Connection)
	case o.Value == nil, o.Follows == nil, o.Counter == nil, o.Org == nil:
		return nil, nil, fmt.Errorf("notify: the parser of %q needs its settings, its follows, its counter and the "+
			"company", o.Connection)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	p := &moduleParser{ModuleOptions: o}
	if names(o.Definition.Webhook, func(a module.Audience) bool { return !a.Project.IsZero() }) {
		p.projects = p.leads("project", org.ProjectScope)
	}
	if names(o.Definition.Webhook, func(a module.Audience) bool { return !a.Space.IsZero() }) {
		p.spaces = p.leads("space", org.SpaceScope)
	}
	return p, modulePrompt{source: o.Connection, events: o.Definition.Webhook.Events}, nil
}

type moduleParser struct {
	ModuleOptions

	// projects and spaces are who has each in the company, nil for a module whose
	// events name none.
	projects, spaces func(key string) string
}

// leads is who leads the unit, or has the seat, that a project or a page space is
// of. One that two could be meant for is nobody's: an event is no place to guess.
func (p *moduleParser) leads(what string, scope org.Scope) func(key string) string {
	leads, report := p.Org.LeadsBy(scope)
	for _, unled := range report.Unled {
		log.Warn("module_scope_has_no_lead", "source", p.Connection, what, unled.Scope, "unit", unled.Unit)
	}
	for _, conflict := range report.Ambiguous {
		delete(leads, conflict.Scope)
		log.Warn("module_scope_lead_ambiguous", "source", p.Connection, what, conflict.Scope,
			"declared_by", conflict.DeclaredBy, "candidates", conflict.Candidates,
			"detail", "an event there reaches none of them by it")
	}
	return func(key string) string { return leads[org.NormalizeScope(key)] }
}

// names reports whether an entry of any of the module's events is such a one.
func names(hook *module.Webhook, such func(module.Audience) bool) bool {
	return slices.ContainsFunc(hook.Events, func(e module.Event) bool { return slices.ContainsFunc(e.For, such) })
}

func (p *moduleParser) Source() string { return p.Connection }

// Parse reads a delivery by the module's file and names whom it wakes.
func (p *moduleParser) Parse(ctx context.Context, w types.RawWebhook, r *Registry) ([]Routed, error) {
	hook := p.Definition.Webhook
	doc, err := deliver.Kept(w).Doc(hook.Proof)
	if err != nil {
		return nil, err
	}
	reading, ok := deliver.Read(hook, w.Handle, doc)
	if !ok || len(reading.Event.For) == 0 { // One that only tells the engine something wakes nobody.
		return nil, nil
	}

	agents, told := r.AgentsOn(p.Connection)
	if !told {
		return nil, &Deferral{Reason: DeferUnreadAccounts, Err: fmt.Errorf(
			"this node has not read yet who each agent is at %s", p.Connection)}
	}
	var unread error
	value := func(agent, place string) (string, bool) {
		value, ok, err := p.Value(ctx, agent, place)
		unread = errors.Join(unread, err)
		return value, ok && err == nil
	}
	company := deliver.Company{
		Agents:      agents,
		Account:     func(id string) string { return r.account(p.Connection, id) },
		ProjectLead: p.projects,
		SpaceLead:   p.spaces,
		Setting:     func(place string) (string, bool) { return value("", place) },
	}
	if own := hook.Proof.Secret[module.AddressAgent]; hook.Has(module.AddressAgent) {
		// BY THE SECRET THAT PROVES WHAT COMES TO IT: without that the vendor has no
		// such address for the agent, or nothing that comes there is taken.
		company.HasAddress = func(handle string) bool {
			secret, held := value(handle, own)
			return held && secret != ""
		}
	}
	thread := moduleThread(reading.About)
	if thread != "" && reading.AsksFollowers() {
		company.Followers = p.followers(ctx, thread)
	}
	wakes := reading.Wakes(company)
	if unread != nil {
		// NOT TAKEN AS A VALUE NOBODY HAS: whoever should have been woken
		// would not be, or twice, and nobody would learn why.
		return nil, &Deferral{Reason: DeferUnreadSetting, Err: unread}
	}
	if thread != "" && remembers(hook) {
		p.remember(ctx, thread, reading, company, wakes)
	}

	out := make([]Routed, 0, len(wakes))
	for _, wake := range wakes {
		if wake.Because == "" && slices.ContainsFunc(company.Followers,
			func(f deliver.Follower) bool { return f.Handle == wake.Handle }) {
			// The one reason the engine knows better than the file does.
			wake.Because = "You are in this conversation"
		}
		routed := Routed{Inbound: p.inbound(reading, wake), To: Recipient{Handle: wake.Handle}}
		if reading.By == "" && !p.allow(ctx, wake.Handle, thread) {
			routed.Refused = ReasonNobodyActed
		}
		out = append(out, routed)
	}
	return Sequence(out, Sequenced{At: reading.At, Late: ModuleDeliveryWindow}), nil
}

// followers are the agents in a conversation already.
//
// AN UNREADABLE STORE IS NOBODY, as in chat ([ThreadTracker]): a missed reply
// is quiet and the next one arrives, while waking everybody is a burst of
// turns nothing takes back. Whom the event names is woken either way.
func (p *moduleParser) followers(ctx context.Context, thread string) []deliver.Follower {
	held, err := p.Follows.Followers(ctx, p.Connection, moduleChannel, thread)
	if err != nil {
		log.WarnContext(ctx, "module_followers_unread", "source", p.Connection, "error", err,
			"detail", "the agents already in this conversation are not woken by this event")
		return nil
	}
	out := make([]deliver.Follower, 0, len(held))
	for handle, reason := range held {
		out = append(out, deliver.Follower{Handle: handle, Awaited: FollowReason(reason).Addresses()})
	}
	// One order on every node, whatever order the store answered in.
	slices.SortFunc(out, func(a, b deliver.Follower) int { return strings.Compare(a.Handle, b.Handle) })
	return out
}

// remembers reports whether any of the module's events wakes those who are in
// a conversation. For one with none, no record would ever be read.
func remembers(hook *module.Webhook) bool {
	return names(hook, func(a module.Audience) bool { return a.Followers })
}

// remember keeps who is in the conversation from here on: the agent that
// acted, and each one an entry named.
//
// NAMED AND AWAITED IS THE STRONGER REASON ([keep]), and it alone makes a later
// message one that waits for the agent. The one that acted has only spoken,
// also where it named itself: nobody waits for it on its own account.
func (p *moduleParser) remember(ctx context.Context, thread string, reading deliver.Reading,
	company deliver.Company, wakes []deliver.Wake) {

	follow := func(handle string, reason FollowReason) {
		_, err := p.Follows.Follow(ctx, p.Connection, handle, moduleChannel, thread, p.Now(),
			func(held string, following bool) string {
				return string(keep(FollowReason(held), following, reason))
			})
		if err != nil {
			log.WarnContext(ctx, "module_follow_unrecorded", "source", p.Connection, "handle", handle, "error", err,
				"detail", "later events of this conversation may not reach this agent")
		}
	}
	actor, acted := reading.Actor(company)
	if acted {
		follow(actor, FollowParticipated)
	}
	for _, wake := range wakes {
		switch {
		case !wake.Joins || wake.Handle == actor:
		case wake.Waits:
			follow(wake.Handle, FollowMention)
		default:
			follow(wake.Handle, FollowCollective)
		}
	}
}

// allow reports whether one more event that names nobody who acted may wake
// the agent today. A counter that cannot be read lets it through, as the
// service's own does ([Valve]).
func (p *moduleParser) allow(ctx context.Context, handle, thread string) bool {
	under := func(bucket string, limit int) bool {
		ok, err := p.Counter.Allow(ctx, bucket, limit, coord.MaxCounterWindow, p.Now())
		if err != nil {
			log.WarnContext(ctx, "module_cap_unavailable", "source", p.Connection, "handle", handle, "error", err)
			return true
		}
		return ok
	}
	bucket := "module|" + p.Connection + "|" + handle
	// The subject first: what it refuses must not use up the connection's.
	return (thread == "" || under(bucket+"|"+thread, ModuleWakesPerSubject)) &&
		under(bucket, ModuleWakesPerConnection)
}

// The metadata one agent's copy carries, for the prompt to read back.
const (
	moduleBecauseField = "module_because"
	moduleWaitsField   = "module_waits"
	moduleTellsField   = "module_tells_author"
	moduleDoField      = "module_do"
	moduleTitleField   = "module_title"
	moduleLinkField    = "module_link"
	moduleAboutField   = "module_about"
	moduleAnswerField  = "module_answer"

	moduleWorkIDField      = "module_work_id"
	moduleWorkKeyField     = "module_work_key"
	moduleWorkProjectField = "module_work_project"
)

// ModuleWorkItem is the item a module's event is about, by the metadata of its wake,
// and false where it names none. It asks nothing of the company, since the
// connection the event came by may be gone from it.
func ModuleWorkItem(source string, metadata map[string]string) (types.WorkItem, bool) {
	id := metadata[moduleWorkIDField]
	return types.WorkItem{Backend: types.WorkBackend(source), ID: id,
		Key: metadata[moduleWorkKeyField], Project: metadata[moduleWorkProjectField]}, id != ""
}

// workItem is the item an event is about as the engine's records hold one, and zero
// where they can't hold its id.
//
// EACH WORD IS TAKEN AS IT IS OR NOT AT ALL: an id cut short is another item's, and so
// is a key, which names the branch a seat works on.
func (p *moduleParser) workItem(w deliver.WorkItem) types.WorkItem {
	item := types.WorkItem{Backend: types.WorkBackend(p.Connection), ID: w.ID, Project: itemWord(w.Project)}
	if itemWord(w.ID) != w.ID || !executorkeep.WorkItemWithin(item.Ref()) {
		return types.WorkItem{}
	}
	if key := itemWord(w.Key); key != "" {
		item.Key = itemWord(p.Connection + "/" + key)
	}
	return item
}

// itemWord is s on one line, and nothing where it is past what an item's words take
// ([types.MaxAppItemBytes]).
func itemWord(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if written, err := json.Marshal(s); err != nil || len(written)-len(`""`) > types.MaxAppItemBytes {
		return ""
	}
	return s
}

// inbound is one agent's copy of the event.
func (p *moduleParser) inbound(r deliver.Reading, wake deliver.Wake) Inbound {
	title := oneLine(r.Title, maxModuleTitle)
	item := p.workItem(r.Work)
	meta := map[string]string{
		moduleBecauseField: wake.Because,
		moduleWaitsField:   strconv.FormatBool(wake.Waits),
		moduleTellsField:   strconv.FormatBool(r.Event.TellAuthor),
		moduleDoField:      r.Event.Do,
		moduleTitleField:   title,
		moduleLinkField:    oneLine(r.Link, types.MaxFactRunes),
		moduleAboutField:   r.About,
		moduleAnswerField:  p.answer(r.Answer),
		ActorField:         r.By,
		BodyAuthorField:    r.Writer,

		moduleWorkIDField:      item.ID,
		moduleWorkKeyField:     item.Key,
		moduleWorkProjectField: item.Project,
	}
	for name, value := range meta {
		if value == "" {
			delete(meta, name)
		}
	}
	facts := make([]types.NotificationFact, 0, len(r.Facts))
	for _, f := range r.Facts {
		facts = append(facts, types.NotificationFact{Label: f.Name, Value: oneLine(f.Value, types.MaxFactRunes)})
	}
	subject := title
	if subject == "" {
		subject = r.Event.Did
	}
	return Inbound{
		Source: p.Connection,
		// What happened, in the module's words: it is how a digest and the
		// feed name the event, and how [modulePrompt.DigestBody] finds it.
		EventType: r.Event.Did,
		Sender:    r.By,
		Subject:   subject,
		Body:      r.Text,
		Metadata:  meta,
		Happened:  Happening(r.Event.Did, facts...),
	}
}

// answer says which of the module's tools answers, and with what. By the name
// the module gives the tool: what an agent's own catalogue calls it is not
// this package's to know.
func (p *moduleParser) answer(a *deliver.Answer) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Answer with the `%s` tool of %s", a.With, p.Connection)
	for i, arg := range a.Args {
		b.WriteString([]string{", with ", ", "}[min(i, 1)])
		fmt.Fprintf(&b, "%s = %s", arg.Name, strconv.Quote(oneLine(arg.Value, types.MaxFactRunes)))
	}
	return b.String() + "."
}

// maxModuleTitle keeps a title to a line: past it, it is a text somebody put
// where a title belongs, and it stands outside every fence.
const maxModuleTitle = 200

// oneLine is s as a line of the prompt's own, so that a stranger's title or
// value can't begin another.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit-1]) + "…"
	}
	return s
}

// modulePrompt asks an agent what the module's file says to ask.
type modulePrompt struct {
	source string
	events []module.Event
}

func (p modulePrompt) Source() string { return p.source }

// SubjectIsLabel: an event with no title is named by what happened, which is
// the same words every time.
func (p modulePrompt) SubjectIsLabel(n Inbound) bool { return n.Metadata[moduleTitleField] == "" }

func (p modulePrompt) Addressed(n Inbound) bool  { return n.Metadata[moduleWaitsField] == "true" }
func (p modulePrompt) WakesActor(n Inbound) bool { return n.Metadata[moduleTellsField] == "true" }

func (p modulePrompt) PartitionKey(metadata map[string]string, _ string) string {
	return metadata[moduleAboutField]
}

func (p modulePrompt) ConversationIdentity(metadata map[string]string, _ string) string {
	return metadata[moduleAboutField]
}

// DigestBody leaves out a text that is the thing's whole present state, which
// the latest event of the digest carries in full. A text is kept where the
// file no longer says, or says both of two events by one name.
func (p modulePrompt) DigestBody(eventType, body string) string {
	named, whole := false, true
	for _, e := range p.events {
		if e.Did == eventType {
			named, whole = true, whole && e.Whole
		}
	}
	if named && whole {
		return ""
	}
	return body
}

func (p modulePrompt) Provenance(n Inbound, parties Parties) Provenance {
	return Stated(n, parties, provenance.SourceNotification)
}

func (p modulePrompt) Build(n Inbound, parties Parties) string {
	meta := n.Metadata
	var b strings.Builder
	b.WriteString(sentence(n.EventType) + "\n")
	line := func(label, value string) {
		if value != "" {
			b.WriteString("\n**" + label + ":** " + value)
		}
	}
	line("App", p.source)
	line("Why you", sentence(meta[moduleBecauseField]))
	if parties != nil {
		if party, ok := parties.ByExternalID(n.Source, meta[ActorField]); ok {
			line("By", party.Label())
		}
	}
	line("Title", meta[moduleTitleField])
	line("Link", meta[moduleLinkField])
	if n.Happened != nil {
		for _, f := range n.Happened.Facts {
			line(f.Label, f.Value)
		}
	}
	if strings.TrimSpace(n.Body) != "" {
		b.WriteString("\n\n" + n.Body)
	}
	b.WriteString("\n")
	for _, ask := range []string{sentence(meta[moduleDoField]), meta[moduleAnswerField]} {
		if ask != "" {
			b.WriteString("\n" + ask)
		}
	}
	if !p.Addressed(n) {
		b.WriteString("\nNobody waits for an answer from you here. If there is nothing for you to do, leave it.")
	}
	return b.String()
}

// sentence is a definition's words with their full stop, which the format
// leaves to its author.
func sentence(s string) string {
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".!?") {
		return s
	}
	return s + "."
}
