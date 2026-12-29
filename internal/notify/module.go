package notify

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
)

// The one parser and the one prompt of every module. Neither names an app:
// what a built-in integration writes out in a package of its own, the module's
// file says (internal/module), and internal/module/deliver has read.

// ModuleFollows is where a connection's conversations are remembered, with the
// connection as the backend.
//
// Durable and the fleet's, because no app says which conversations a seat is in:
// this IS that state, and in memory every restart would make every seat deaf to
// its own. The seat is named by its immutable handle (ADR-0013).
type ModuleFollows interface {
	// Follow writes the reason choose answers, run against the record the write
	// lands on, so no choice is made over a reason another node wrote a moment
	// before: the STRONGER of two parsed at once stays ([keep]), and the store
	// ranks nothing. Every call writes, an unchanged reason included: the write is
	// the follow's activity stamp. A follow ends at until, or where that is zero
	// when the conversation has been quiet for the store's own while.
	Follow(ctx context.Context, backend, seat, channel, thread string, at, until time.Time,
		choose func(held string, following bool) string) (string, error)

	// Followers asks who follows, and not whether one seat does, since a module's
	// event reaches the company once.
	Followers(ctx context.Context, backend, channel, thread string, at time.Time) (map[string]string, error)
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

// ModuleDeliveryWindow is how late a module's vendor may deliver by itself: the
// whole of the retry schedule the Standard Webhooks specification gives as its
// example, 75 hours and 35 minutes. A definition does not say how long its
// vendor retries.
const ModuleDeliveryWindow = 76 * time.Hour

// moduleLate is how late one of hook's deliveries may come ([Sequenced.Late]):
// by the vendor's own retries, or as far back as it sends one again that it is
// asked for ([module.Missed.Horizon]), whichever is longer.
func moduleLate(hook *module.Webhook) time.Duration {
	if hook.Missed == nil {
		return ModuleDeliveryWindow
	}
	return max(ModuleDeliveryWindow, hook.Missed.Horizon)
}

// ModuleOptions is one connection of the company, as its parser needs it.
type ModuleOptions struct {
	// Connection is the name it has under `integrations:`, which is the
	// source of its deliveries and the namespace of its accounts.
	Connection string
	Definition *module.Definition

	// Setting is a value of the company's (`company.triage`), false for one
	// nobody filled in. An error is a store that could not say.
	Setting func(ctx context.Context, place string) (string, bool, error)

	// Fetch has the module's program look up what event, by its place in the file, leaves
	// out of the delivery d. refused is why the vendor won't tell, and an error that nobody
	// can say now. Nil for a module none of whose events asks for it.
	Fetch func(ctx context.Context, event int, d deliver.Delivery) (fetched any, refused string, err error)

	Follows ModuleFollows

	// Counter counts across the fleet, since a loop's turns run on any node, and
	// Claims is the fleet's too, since so does what handles an event's copies.
	Counter coord.Counter
	Claims  coord.Claims

	// Org is the company, whose units have the projects and the page spaces that an
	// event names.
	Org *org.Organization

	// Skills is the key of the space that the company's tool skills are in, where this is
	// its wiki: NO PAGE THERE WAKES ANYBODY, since it is written for the engine. Empty for
	// none.
	Skills string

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
	case o.Setting == nil, o.Follows == nil, o.Counter == nil, o.Claims == nil, o.Org == nil:
		return nil, nil, fmt.Errorf("notify: the parser of %q needs its settings, its follows, its counter, its claims "+
			"and the company", o.Connection)
	case o.Fetch == nil && o.Definition.Webhook.Fetches():
		return nil, nil, fmt.Errorf("notify: the parser of %q needs to ask its module's program what an event leaves out", o.Connection)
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

	fetching fetching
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
	delivery := deliver.Kept(w)
	doc, err := delivery.Doc(hook.Proof)
	if err != nil {
		return nil, err
	}
	event, ok := deliver.Find(hook, doc)
	if !ok || len(hook.Events[event].For) == 0 { // One that only tells the engine something wakes nobody.
		return nil, nil
	}

	agents, told := r.AgentsOn(p.Connection)
	if !told {
		return nil, &Deferral{Reason: DeferUnreadAccounts, Err: fmt.Errorf(
			"this node has not read yet who each agent is at %s", p.Connection)}
	}
	if hook.Events[event].Fetch != "" {
		if doc.Fetched, err = p.fetch(ctx, event, delivery); err != nil {
			return nil, err
		}
	}
	reading, _ := deliver.Read(hook, doc)
	if reading.In(p.Skills) {
		return nil, nil
	}
	var unread error
	company := deliver.Company{
		Agents:      agents,
		People:      r.PeopleOn(p.Connection),
		Account:     func(id string) string { return r.AccountID(p.Connection, id) },
		ProjectLead: p.projects,
		SpaceLead:   p.spaces,
		Addressee:   w.Handle,
		Setting: func(place string) (string, bool) {
			value, ok, err := p.Setting(ctx, place)
			unread = errors.Join(unread, err)
			return value, ok && err == nil
		},
	}
	thread := moduleThread(reading.About)
	if thread != "" && reading.AsksFollowers() {
		company.Followers = p.followers(ctx, thread)
	}
	wakes := reading.Wakes(company)
	if unread != nil {
		// NOT TAKEN AS A SETTING NOBODY FILLED IN: whoever should have been
		// woken would not be, and nobody would learn why.
		return nil, &Deferral{Reason: DeferUnreadSetting, Err: unread}
	}
	if thread != "" && hook.WakesFollowers() {
		p.remember(ctx, thread, reading, company, wakes)
	}

	out := make([]Routed, 0, len(wakes))
	for _, wake := range wakes {
		id := moduleWakeID(p.Connection, reading.ID, wake.Handle)
		if p.elsewhere(ctx, id, w.Handle) {
			continue
		}
		if wake.Because == "" && slices.ContainsFunc(company.Followers,
			func(f deliver.Follower) bool { return f.Handle == wake.Handle }) {
			// The one reason the engine knows better than the file does.
			wake.Because = "You are in this conversation"
		}
		routed := Routed{Inbound: p.inbound(reading, wake), To: Recipient{Handle: wake.Handle}, WakeID: id}
		if reading.By == "" && !p.allow(ctx, wake.Handle, thread) {
			routed.Refused = ReasonNobodyActed
		}
		out = append(out, routed)
	}
	return Sequence(out, Sequenced{At: reading.At, Late: moduleLate(hook)}), nil
}

// fetchRest is how many times as long as a question took that came to nothing the program
// is left alone after it.
//
// A NODE ROUTES ONE DELIVERY AT A TIME, whatever app it is of, so a vendor that hangs would
// hold up the others' events with each question that waits for it. This leaves it a tenth of
// the time at most, and a question that fails at once costs next to nothing.
const fetchRest = 9

// fetchPatience is how long nothing but failures makes the program one that has no answer:
// about as long as a delivery is tried. Events are then routed by what they say themselves
// between its questions, or an app that is away for a day would hold up a day's.
const fetchPatience = 10 * time.Minute

// fetchGap is how long after a rest a failure is still the same outage. A delivery that
// waited comes back at once, and one that was passed within thirty seconds.
const fetchGap = time.Minute

// fetching is how the program did when it was last asked what an event leaves out.
type fetching struct {
	mu sync.Mutex

	// rests is until when it is asked nothing more ([fetchRest]), and failing since when
	// every question came to nothing, zero where the last did not.
	rests, failing time.Time

	// without is since when events are routed without their words, as a person was told
	// ([fetching.goesOn]), and zero while they wait for them.
	without time.Time
}

// goesOn notes that nothing waits for the program any more, and reports since when it had no
// answer and whether this is the first event that is routed so.
func (f *fetching) goesOn() (since time.Time, first bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if first = f.without.IsZero(); first {
		f.without = f.failing
	}
	return f.without, first
}

// away reports, at now, until when the program is left alone, zero where it may be asked, and
// whether it has had no answer for so long that nothing waits for one ([fetchPatience]).
func (f *fetching) away(now time.Time) (until time.Time, long bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if now.Before(f.rests) {
		until = f.rests
	}
	return until, !f.failing.IsZero() && now.Sub(f.failing) >= fetchPatience
}

// asked notes a question from began to now, and whether it came to nothing. since is when the
// program went without an answer, where this one ends a time that a person was told of.
func (f *fetching) asked(began, now time.Time, failed bool) (since time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !failed {
		since = f.without
		f.rests, f.failing, f.without = time.Time{}, time.Time{}, time.Time{}
		return since
	}
	if f.failing.IsZero() || began.Sub(f.rests) > fetchGap {
		f.failing = began
	}
	f.rests = now.Add(fetchRest * now.Sub(began))
	return time.Time{}
}

// fetch is what the program looks up for the event, and nil where the event is to be routed by
// what the delivery itself says: the vendor won't tell, or could not by the last try, or for
// long. Until then one that nobody can say now is a [Deferral].
//
// ONLY A QUESTION SPENDS A TRY. A delivery that comes while the program is left alone waits
// for the end of that ([Deferral.Until]), or a vendor that is away for some minutes would use
// up the tries of events that it was never asked about.
func (p *moduleParser) fetch(ctx context.Context, event int, d deliver.Delivery) (any, error) {
	without := func(key string, why any, detail string) (any, error) {
		log.WarnContext(ctx, "module_event_unfetched", "source", p.Connection, "event", p.Definition.Webhook.Events[event].Did,
			key, why, "detail", detail+", and the event is routed by what the delivery itself says")
		return nil, nil
	}
	goesOn := func(key string, why any) (any, error) {
		since, first := p.fetching.goesOn()
		if first {
			log.WarnContext(ctx, "module_fetch_down", "source", p.Connection, "since", since,
				"detail", "the module's program could not look up what its events leave out for "+fetchPatience.String()+
					", so they are routed without it from now on, and may wake fewer agents than they should")
		}
		return without(key, why, "the program has had no answer for minutes")
	}
	began := p.Now()
	if until, long := p.fetching.away(began); !until.IsZero() {
		if long {
			return goesOn("until", until)
		}
		return nil, &Deferral{Reason: DeferUnfetched, Until: until, Err: fmt.Errorf(
			"the program of %s is left alone for a while after a question that came to nothing", p.Connection)}
	}
	fetched, refused, err := p.Fetch(ctx, event, d)
	if ctx.Err() == nil { // A stop of this node says nothing about the vendor.
		if since := p.fetching.asked(began, p.Now(), err != nil); !since.IsZero() {
			log.InfoContext(ctx, "module_fetch_restored", "source", p.Connection, "since", since,
				"detail", "the module's program looks up again what its events leave out")
		}
	}
	switch {
	case err == nil && refused != "":
		return without("refused", refused, "the app won't tell")
	case err == nil:
		return fetched, nil
	}
	if ctx.Err() == nil {
		if _, long := p.fetching.away(p.Now()); long {
			return goesOn("error", err)
		}
		if left, known := queue.DeliveriesLeft(ctx); known && left <= 0 {
			return without("error", err, "it was tried for the last time")
		}
	}
	return nil, &Deferral{Reason: DeferUnfetched, Err: fmt.Errorf("%s: what the event leaves out was not looked up: %w", p.Connection, err)}
}

// moduleWakeID is the id of the wake that an event, by the app's own id for it, is to one
// agent: the same whichever address the event came to, whenever the app sends it again and
// on every node. Nil, which takes the delivery's ([DeliveryWakeID]), where the message has
// no id.
func moduleWakeID(connection, event, handle string) uuid.UUID {
	if event == "" {
		return uuid.Nil
	}
	// The app's words LAST, so that no id of one agent's reads as another's.
	return uuid.NewSHA1(moduleWakeNamespace, []byte(connection+"\x00"+handle+"\x00"+event))
}

// moduleWakeNamespace scopes the ids [moduleWakeID] makes, fixed as
// [deliveryWakeNamespace] is.
var moduleWakeNamespace = uuid.MustParse("5d0f7a3e-9c41-5b8e-b1d6-2e7a4c90f318")

// elsewhere reports whether a copy of the event that came to the other address has this
// agent already: its own and the company's both name it, and either may come first.
//
// ONE ID IS ONE WAKE to the seat's inbox and the completion ledger, but they come after
// what counts an agent's wakes ([moduleParser.allow], the seat's rate limit). What gets by
// here is theirs to catch: a copy that is late or handled again, or one that comes while
// the store is away.
//
// TWO CLAIMS, since a delivery whose wake was not published is handled again: the claim of
// its own address tells it that the one on the wake is its own. The wake's ends first, or
// a delivery handled again between their ends would be let go of as another's copy.
func (p *moduleParser) elsewhere(ctx context.Context, wake uuid.UUID, address string) bool {
	if wake == uuid.Nil || len(p.Definition.Webhook.Addresses) < 2 {
		return false
	}
	key := "module-wake|" + wake.String()
	fresh, err := p.Claims.Claim(ctx, key+"|"+address, coord.MaxClaimTTL)
	if err == nil {
		var first bool
		if first, err = p.Claims.Claim(ctx, key, coord.ClaimTTL); err == nil {
			return fresh && !first
		}
	}
	log.WarnContext(ctx, "module_copy_unclaimed", "source", p.Connection, "error", err,
		"detail", "the event is handled at both addresses, and counts twice for an agent it reaches at both")
	return false
}

// followers are the agents in a conversation already.
//
// AN UNREADABLE STORE IS NOBODY: a missed reply is quiet and the next one
// arrives, while waking everybody is a burst of
// turns nothing takes back. Whom the event names is woken either way.
func (p *moduleParser) followers(ctx context.Context, thread string) []deliver.Follower {
	held, err := p.Follows.Followers(ctx, p.Connection, moduleChannel, thread, p.Now())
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

// remember keeps who is in the conversation from here on: the agent that
// acted, for as long as the event says ([module.Event.Follows]), and each one
// an entry named.
//
// NAMED AND AWAITED IS THE STRONGER REASON ([keep]), and it alone makes a later
// message one that waits for the agent. The one that acted has only spoken,
// also where it named itself: nobody waits for it on its own account.
func (p *moduleParser) remember(ctx context.Context, thread string, reading deliver.Reading,
	company deliver.Company, wakes []deliver.Wake) {

	now := p.Now()
	follow := func(handle string, reason FollowReason, until time.Time) {
		_, err := p.Follows.Follow(ctx, p.Connection, handle, moduleChannel, thread, now, until,
			func(held string, following bool) string {
				return string(keep(FollowReason(held), following, reason))
			})
		if err != nil {
			log.WarnContext(ctx, "module_follow_unrecorded", "source", p.Connection, "handle", handle, "error", err,
				"detail", "later events of this conversation may not reach this agent")
		}
	}
	actor, acted := reading.Actor(company)
	if span := reading.Event.Follows; acted && span > 0 {
		follow(actor, FollowParticipated, now.Add(span))
	}
	for _, wake := range wakes {
		switch {
		case !wake.Joins || wake.Handle == actor:
		case wake.Waits:
			follow(wake.Handle, FollowMention, time.Time{})
		default:
			follow(wake.Handle, FollowCollective, time.Time{})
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

// ModuleAddress is the [AddressRule] of every module: whether somebody waits for the agent
// is said on each event's own entry in the file, and not read off how it reached them.
func ModuleAddress() AddressRule { return AddressRule{WaitsField: moduleWaitsField} }

// The metadata one agent's copy carries, for the prompt to read back.
const (
	moduleBecauseField = "module_because"
	moduleWaitsField   = "module_waits"
	moduleTellsField   = "module_tells_author"
	moduleDoField      = "module_do"
	moduleTitleField   = "module_title"
	moduleAboutField   = "module_about"
	moduleBatchField   = "module_batch"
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
	author := r.Writer
	if r.Event.Whole && author != r.By {
		// THE THING'S WHOLE TEXT AGAIN, whose writer began it: whoever has changed it
		// since is not named, and may be the one who acts here.
		author = ""
	}
	meta := map[string]string{
		moduleBecauseField: wake.Because,
		moduleWaitsField:   strconv.FormatBool(wake.Waits),
		moduleTellsField:   strconv.FormatBool(r.Event.TellAuthor),
		moduleDoField:      r.Event.Do,
		moduleTitleField:   title,
		moduleAboutField:   r.About,
		moduleAnswerField:  p.answer(r.Answer),
		ActorField:         r.By,
		ActorNameField:     oneLine(r.ByName, maxModuleName),
		BodyAuthorField:    author,

		moduleWorkIDField:      item.ID,
		moduleWorkKeyField:     item.Key,
		moduleWorkProjectField: item.Project,
	}
	if at := r.Chat; at != nil {
		// A MESSAGE IN A CHAT is found again by what every chat's is: the
		// indicator, the thread that was read back, the conversation a reply belongs to.
		meta[TransportField], meta[ChannelField], meta[MessageIDField] = p.Connection, at.Channel, at.Message
		meta[ThreadField], meta[ThreadAnchorField], meta[moduleBatchField] = at.Thread, at.Anchor(), at.Batch()
		meta[BodySourceField] = string(provenance.SourceChatThread)
		if at.Direct {
			meta[ChannelKindField] = string(types.ChannelDM)
		}
	}
	for name, value := range meta {
		if value == "" {
			delete(meta, name)
		}
	}
	subject := title
	if subject == "" {
		subject = r.Event.Did
	}
	in := Inbound{
		Source: p.Connection,
		// What happened, in the module's words: it is how a digest and the
		// feed name the event, and how [modulePrompt.DigestBody] finds it.
		EventType: r.Event.Did,
		Sender:    r.By,
		Subject:   subject,
		Body:      r.Text,
		Metadata:  meta,
	}
	place := ""
	switch at := r.Comment; {
	case at != nil:
		// ITS MIDDLE LEFT OUT where it is long, since a file's line stands at its end.
		on := provenance.Shortened(strings.Join(strings.Fields(at.Part), " "), provenance.MaxPlaceRunes)
		if in.Comment = Commented(meta, r.Text, on); in.Comment != nil {
			in.Comment.Unplaced = at.Unnamed
		} else {
			// TOLD AS AN EVENT, by somebody else's hand or with no words of its own, it
			// has no comment to hold its place.
			place = placed(on, at.Unnamed)
		}
	case r.Chat != nil && !r.Event.Whole:
		in.Comment = Commented(meta, r.Text, "")
	}
	if in.Comment != nil {
		meta[BodySaidField] = "true"
	}
	// WHAT IT IS ABOUT IS STATED WITH THE REST, and first: a run at work is told of an
	// event by what it states alone, and one that says "An issue was closed" and not which
	// is no use to it.
	facts := []types.NotificationFact{{Label: "Title", Value: title}, {Label: "Link", Value: oneLine(r.Link, types.MaxFactRunes)},
		{Label: writtenOnLabel, Value: place}}
	facts = slices.DeleteFunc(facts, func(f types.NotificationFact) bool { return f.Value == "" })
	for _, f := range r.Facts {
		facts = append(facts, types.NotificationFact{Label: f.Name, Value: oneLine(f.Value, types.MaxFactRunes)})
	}
	if stated := HappeningAt(r.Commit, r.Event.Did, facts...); in.Comment == nil {
		in.Happened = stated
	} else {
		in.Beside = stated
	}
	return in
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

// maxModuleName keeps the name and the account of who acted to a line, as a run at work is
// shown them (steer.MaxNameRunes).
const maxModuleName = 128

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

func (p modulePrompt) Addressed(n Inbound) bool  { return ModuleAddress().Addressed(n.Metadata) }
func (p modulePrompt) WakesActor(n Inbound) bool { return n.Metadata[moduleTellsField] == "true" }

func (p modulePrompt) PartitionKey(metadata map[string]string, _ string) string {
	return cmp.Or(metadata[moduleBatchField], metadata[moduleAboutField])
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

// DigestNote implements [Prompt]: nothing, its lead says all there is.
func (modulePrompt) DigestNote(map[string]string) string { return "" }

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
	line("By", actedBy(n, parties))
	// What the app's tools name a chat's message by, for one that reacts to it.
	line("Message ID", oneLine(meta[MessageIDField], types.MaxFactRunes))
	stated := n.Happened
	if stated == nil {
		stated = n.Beside
	}
	if stated != nil {
		for _, f := range stated.Facts {
			line(f.Label, f.Value)
		}
		if stated.Left > 0 {
			line("Not shown", strconv.Itoa(stated.Left)+" more, too long to state here")
		}
	}
	if n.Comment != nil {
		line(writtenOnLabel, placed(provenance.Place(n.Fence, n.Comment.On), n.Comment.Unplaced))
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

// actedBy is who caused n, as its agent is told: a colleague by the chart's label, and anybody
// else by what the app calls them. Empty where it names no account.
//
// A STRANGER IS TOLD AS ONE, WHATEVER THEY GO BY, since a name is its owner's own choice: it
// stands in quotes, as their account does, and what the engine says of them beside it.
func actedBy(n Inbound, parties Parties) string {
	shown := func(s string) string { return provenance.Quoted(n.Fence, s, maxModuleName) }
	account, name := shown(n.Metadata[ActorField]), shown(n.Metadata[ActorNameField])
	if parties == nil || account == "" {
		return ""
	}
	if party, ok := parties.ByExternalID(n.Source, n.Metadata[ActorField]); ok {
		return party.Label()
	}
	if name != "" && name != account {
		account = name + " (account " + account + ")"
	}
	return account + ", somebody the company doesn't know"
}

// writtenOnLabel is what a comment's place stands under.
const writtenOnLabel = "Written on"

// placed is on, the part of its thing that a comment is on, with what its source leaves
// unsaid of it. Empty for one on the whole.
func placed(on string, unnamed bool) string {
	switch {
	case !unnamed:
		return on
	case on == "":
		return "one part of it, which the event doesn't name. Its thread shows which"
	}
	return on + ", on one part of that, which the event doesn't name. Its thread shows which"
}

// sentence is a definition's words with their full stop, which the format
// leaves to its author.
func sentence(s string) string {
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".!?") {
		return s
	}
	return s + "."
}
