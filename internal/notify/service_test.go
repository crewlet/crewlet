package notify_test

import (
	"github.com/google/uuid"

	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// trackerParser is the third-party app half of the seam: it declares a source and
// turns a delivery into recipients. Everything the service does around that
// — guards, valve, prompt, wake — is what these tests are about.
type trackerParser struct {
	out []notify.Routed
	err error
	// saw records the registry it was handed, so the "a parser gets the
	// live registry" case can assert it.
	mu  sync.Mutex
	saw *notify.Registry
}

func (*trackerParser) Source() string { return "tracker" }

func (p *trackerParser) Parse(_ context.Context, _ types.RawWebhook, r *notify.Registry) ([]notify.Routed, error) {
	p.mu.Lock()
	p.saw = r
	p.mu.Unlock()
	return p.out, p.err
}

func to(rec notify.Recipient, body string) notify.Routed {
	return notify.Routed{
		Inbound: notify.Inbound{
			Source: "tracker", EventType: "comment", Sender: "ana",
			Subject: "ENG-42", Body: body,
			Metadata: map[string]string{"issue_id": "u-1", "event_type": "comment"},
		},
		To: rec,
	}
}

type countingValve struct {
	mu    sync.Mutex
	calls int
	allow bool
	err   error
}

func (v *countingValve) Allow(context.Context, string, int, time.Time) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	return v.allow, v.err
}

// Reopens implements notify.Valve: at once, since this valve's answer is the
// case's and no window of time decides it.
func (v *countingValve) Reopens(now time.Time) time.Time { return now }

func (v *countingValve) seen() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.calls
}

// harness is a service on a live in-memory broker, with a collector on
// every topic it can publish to.
//
// The collectors attach BEFORE anything is handled, because a subscription
// created after a publish starts empty — the broker retains mail per
// subscription, not per topic. That is the broker being right, and it is
// exactly the fleet property the service depends on: a seat's mail waits for
// the node that owns the seat.
type harness struct {
	svc    *notify.Service
	q      *memory.Queue
	reg    *notify.Registry
	parser *trackerParser
	valve  *countingValve
	limit  int
	admits bool

	mu   sync.Mutex
	seen map[string][]*events.Event
}

func (h *harness) collect(t *testing.T, topic string) {
	t.Helper()
	err := h.q.Subscribe(t.Context(), topic, "collect-"+topic,
		func(_ context.Context, ev *events.Event) queue.Result {
			h.mu.Lock()
			h.seen[topic] = append(h.seen[topic], ev)
			h.mu.Unlock()
			return queue.Ack()
		})
	if err != nil {
		t.Fatalf("collect %s: %v", topic, err)
	}
}

// settled waits for the broker to hand over what has been published, then
// returns what landed on a topic.
func (h *harness) settled(t *testing.T, topic string) []*events.Event {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		got := append([]*events.Event(nil), h.seen[topic]...)
		h.mu.Unlock()
		if len(got) > 0 || time.Now().After(deadline) {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// settledN waits for n events on a topic, then returns what landed.
func (h *harness) settledN(t *testing.T, topic string, n int) []*events.Event {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		got := append([]*events.Event(nil), h.seen[topic]...)
		h.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d event(s) on %s, want %d", len(got), topic, n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (h *harness) inbox(t *testing.T, handle string) []*events.Event {
	t.Helper()
	return h.settled(t, inbox(handle))
}

// woken is the one wake that a delivery parsed as r makes for the seat it is for.
func (h *harness) woken(t *testing.T, r notify.Routed) *events.Event {
	t.Helper()
	h.parser.out = []notify.Routed{r}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	woken := h.inbox(t, r.To.Handle)
	if len(woken) != 1 {
		t.Fatalf("%s was woken %d times, want once", r.To.Handle, len(woken))
	}
	return woken[0]
}

// quiet asserts a topic carried nothing, read the moment Handle has returned.
//
// NO WAIT, because nothing is left in flight to wait for. Handle publishes
// everything it will before it returns — a wake's own publish failure IS its
// result ([TestAFailedWakeIsRetried]), which a publish from a goroutine could
// never be — and the memory twin hands a publish to every subscription, these
// collectors among them, before Publish returns. "Nothing has arrived yet" is
// therefore "nothing arrived"; the fifty-millisecond sleep this held before
// every read guarded nothing.
func (h *harness) quiet(t *testing.T, topic string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := h.seen[topic]; len(got) != 0 {
		t.Fatalf("%s carried %d events, want none", topic, len(got))
	}
}

// skips is every skip the service recorded — each one held, as it is read, to
// a reason [notify.SkipReason] declares, whole. A reader tells which gate
// dropped a delivery by comparing that word, so a record whose reason carries
// anything more is one no reader can place; every reason the service records
// passes through here in some case, so each is held by one.
func (h *harness) skips(t *testing.T) []types.NotificationSkipped {
	t.Helper()
	var out []types.NotificationSkipped
	for _, ev := range h.settled(t, skipTopic) {
		if s, ok := events.DataAs[*types.NotificationSkipped](ev); ok {
			if !notify.SkipReason(s.Reason).Valid() {
				t.Errorf("a skip was recorded with reason %q, which is not one "+
					"notify.SkipReason declares", s.Reason)
			}
			out = append(out, *s)
		}
	}
	return out
}

var skipTopic = topics.Event(types.NotificationSkipped{}.EventType())

var heldTopic = topics.Event(types.WakeHeld{}.EventType())

// seats every test's collectors cover: the fixture company's three, plus the
// one a swap adds and the skip stream.
var collected = []string{"engineering-lead", "backend-engineer", "dana-founder", "new-seat"}

func newService(t *testing.T, mutate func(*notify.Options, *harness)) *harness {
	t.Helper()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("start queue: %v", err)
	}
	h := &harness{
		q:      q,
		reg:    registry(t),
		parser: &trackerParser{},
		valve:  &countingValve{allow: true},
		admits: true,
		seen:   map[string][]*events.Event{},
	}
	for _, handle := range collected {
		h.collect(t, inbox(handle))
	}
	h.collect(t, skipTopic)
	h.collect(t, heldTopic)

	opts := notify.Options{
		Queue:     h.q,
		Registry:  func() *notify.Registry { return h.reg },
		Prompts:   prompts(),
		Parsers:   []notify.Parser{h.parser},
		Valve:     h.valve,
		RateLimit: func() int { return h.limit },
		Admits:    func() bool { return h.admits },
		Now:       func() time.Time { return t0 },
	}
	if mutate != nil {
		mutate(&opts, h)
	}
	svc, err := notify.New(opts)
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	h.svc = svc
	return h
}

func delivery(source string) *events.Event {
	ev := events.New(types.RawWebhook{
		Body: map[string]any{"issue": "ENG-42"}, Headers: map[string]string{},
	}, events.NewTrace())
	// Delivered, so carrying the instant the queue stamped at its publish.
	ev.Source, ev.Timestamp = source, time.Now().UTC()
	return ev
}

func TestADeliveryWakesTheSeatItNames(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}

	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times", len(woken))
	}
	n, ok := events.DataAs[*types.ExternalNotification](woken[0])
	if !ok {
		t.Fatalf("the wake carries %T", woken[0].Data)
	}
	lead, _ := h.reg.ByHandle("engineering-lead")
	if n.Agent != lead.AgentID.String() {
		t.Fatalf("the wake names agent %q, want %q", n.Agent, lead.AgentID)
	}
	if n.NotificationSource != "tracker" || n.Sender != "ana" || n.Subject != "ENG-42" {
		t.Fatalf("the wake reads %+v", n)
	}
	// The SALIENT body is the raw message; Body is the third-party app's rendered
	// trigger. A worker filtering on the salient text must not be handed
	// scaffolding.
	if n.SalientBody == nil || *n.SalientBody != "please look" {
		t.Fatalf("salient body = %v", n.SalientBody)
	}
	if !strings.Contains(n.Body, "How to triage") || !strings.Contains(n.Body, "please look") {
		t.Fatalf("the rendered trigger is %q", n.Body)
	}
	// BOTH KEYS ride along in the metadata copy: the partition key so the
	// inbox coalescer groups without re-deriving the third-party app's rule,
	// and the identity so a person reading a stored event is not told the
	// two are one value. For this source they coincide — an issue is both
	// the merge unit and the durable thread.
	if got := n.Metadata[notify.PartitionField]; got != "tracker:u-1" {
		t.Fatalf("partition key = %q", got)
	}
	if got := n.Metadata[notify.ConversationField]; got != "tracker:u-1" {
		t.Fatalf("conversation identity = %q", got)
	}
	// And the trace is the webhook's, so a delivery and the turn it wakes
	// are one story.
	if woken[0].TraceID != "" && woken[0].TraceID == events.NewTrace().TraceID {
		t.Fatal("the wake minted a fresh trace")
	}
}

// A FIRST-PARTY WAKE SAYS WHO WROTE ITS CHANGE, and a vendor's says nothing.
//
// The writer is what a turn reads off a first-party notice to know whose
// errand it is (types.NotificationWriter): a colleague's comment, a person's,
// the engine's own repair. Dropped between the parser and the wake, each of
// them reads downstream as a vendor id nobody holds — a stranger's — and the
// seat it woke may read nothing for them.
func TestAFirstPartyWakeSaysWhoWroteItsChange(t *testing.T) {
	h := newService(t, nil)
	written := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
	written.Writer = notify.FirstPartyWriter(iam.ActorAgent, "backend-engineer", nil, nil)
	vendors := to(notify.Recipient{Handle: "backend-engineer"}, "please look")
	h.parser.out = []notify.Routed{written, vendors}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	wakeOf := func(handle string) *types.ExternalNotification {
		t.Helper()
		woken := h.inbox(t, handle)
		if len(woken) != 1 {
			t.Fatalf("%s was woken %d times", handle, len(woken))
		}
		n, ok := events.DataAs[*types.ExternalNotification](woken[0])
		if !ok {
			t.Fatalf("%s's wake carries %T", handle, woken[0].Data)
		}
		return n
	}
	want := types.NotificationWriter{Kind: iam.ActorAgent, Seat: "backend-engineer"}
	if got := wakeOf("engineering-lead").Writer; got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("the first-party wake names its writer %+v, want %+v", got, want)
	}
	if got := wakeOf("backend-engineer").Writer; got != nil {
		t.Errorf("a vendor's wake names a writer %+v, and a vendor's sender is an id in "+
			"its own namespace, never a first-party writer", got)
	}
}

// A WAKE NAMES ITS SENDER AS THE COMPANY KNOWS THEM. A first-party sender is a
// seat's handle, and a turn is titled by its wake's summary, so a turn a
// colleague's change woke read "Message from backend-engineer". A sender
// nobody in the company is keeps the id it arrived with, and no name.
func TestAWakeCarriesItsSendersName(t *testing.T) {
	h := newService(t, func(_ *notify.Options, h *harness) {
		o := company()
		o.Normalize()
		h.reg = notify.NewRegistry(o, "tracker")
	})
	colleague := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
	colleague.Sender = "backend-engineer"
	stranger := to(notify.Recipient{Handle: "backend-engineer"}, "please look")
	h.parser.out = []notify.Routed{colleague, stranger}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	wakeOf := func(handle string) *types.ExternalNotification {
		t.Helper()
		woken := h.inbox(t, handle)
		if len(woken) != 1 {
			t.Fatalf("%s was woken %d times", handle, len(woken))
		}
		n, ok := events.DataAs[*types.ExternalNotification](woken[0])
		if !ok {
			t.Fatalf("%s's wake carries %T", handle, woken[0].Data)
		}
		return n
	}
	if n := wakeOf("engineering-lead"); n.SenderName != "Backend Engineer" ||
		n.PhraseFor("").Text != "Message from Backend Engineer: ENG-42" {
		t.Errorf("a colleague's wake carries name %q and reads %q", n.SenderName, n.PhraseFor("").Text)
	}
	if n := wakeOf("backend-engineer"); n.SenderName != "" || n.Sender != "ana" {
		t.Errorf("a stranger's wake carries name %q for sender %q, want none for ana",
			n.SenderName, n.Sender)
	}
}

// A TURN IS TITLED WITH WHOEVER CAUSED IT, by what says who they are: the seat that a first-party notice's writer
// holds, and else the account that acted ([notify.CausedBy]). Never by what an app calls them beside it, which its
// owner chose: somebody the company doesn't know stands in the title by their account.
func TestATurnIsTitledWithWhoeverCausedIt(t *testing.T) {
	t.Parallel()
	const accounts, handles, neither = "tracker", "wiki", "mail"
	for name, tc := range map[string]struct {
		source, sender, actor string
		writer                *types.NotificationWriter
		titled                string
	}{
		"a person, whatever they go by":                {accounts, "Dana F.", "acct-dana", nil, "Dana Founder"},
		"an agent, whatever it goes by":                {accounts, "The CTO", "acct-backend", nil, "Backend Engineer"},
		"a colleague who goes by another's account":    {accounts, "acct-backend", "acct-dana", nil, "Dana Founder"},
		"a stranger who goes by a colleague's account": {accounts, "acct-dana", "acct-tom", nil, "acct-tom"},
		"a stranger who goes by a colleague's name":    {accounts, "Dana Founder", "acct-tom", nil, "acct-tom"},
		"a sender beside no actor":                     {accounts, "acct-dana", "", nil, "Dana Founder"},
		"an actor beside no sender":                    {accounts, "", "acct-dana", nil, "Dana Founder"},
		"a person's record": {neither, "dana-founder", "",
			notify.FirstPartyWriter(iam.ActorHuman, "dana-founder", nil, nil), "Dana Founder"},
		"the engine's record, by a node called like a seat": {handles, "dana-founder", "dana-founder",
			notify.FirstPartyWriter(iam.ActorSystem, "dana-founder", nil, nil), "dana-founder"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newService(t, func(_ *notify.Options, h *harness) {
				o := company()
				o.Normalize()
				h.reg = notify.NewRegistry(o, handles)
			})
			for account, seat := range map[string]string{"acct-backend": "backend-engineer", "acct-dana": "dana-founder"} {
				if err := h.reg.Register(accounts, account, seat); err != nil {
					t.Fatal(err)
				}
			}
			r := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
			r.Source, r.Sender, r.Writer = tc.source, tc.sender, tc.writer
			if tc.actor != "" {
				r.Metadata[notify.ActorField] = tc.actor
			}
			if got, want := h.woken(t, r).Summary(), "Message from "+tc.titled+": ENG-42"; got != want {
				t.Errorf("the turn is titled %q, want %q", got, want)
			}
		})
	}
}

// A WAKE'S SENDER IS THE ACCOUNT THAT ACTED, and what an app calls them stands beside it as a label
// ([notify.ActorNameField]): the one that the parser gave, else a name that it gave as the sender.
func TestAWakesSenderIsTheAccountWithItsNameBesideIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ sender, actor, named, account, label string }{
		{sender: "Tom", actor: "acct-tom", account: "acct-tom", label: "Tom"},
		{sender: "Tom", actor: "acct-tom", named: "Tom Reyes", account: "acct-tom", label: "Tom Reyes"},
		{sender: "acct-tom", actor: "acct-tom", account: "acct-tom"},
		{sender: "acct-tom", account: "acct-tom"},
		{actor: "acct-tom", account: "acct-tom"},
	} {
		r := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
		r.Sender = tc.sender
		for key, value := range map[string]string{notify.ActorField: tc.actor, notify.ActorNameField: tc.named} {
			if value != "" {
				r.Metadata[key] = value
			}
		}
		n, _ := events.DataAs[*types.ExternalNotification](newService(t, nil).woken(t, r))
		if n.Sender != tc.account || n.Metadata[notify.ActorNameField] != tc.label {
			t.Errorf("%+v: the wake is from %q, called %q", tc, n.Sender, n.Metadata[notify.ActorNameField])
		}
	}
}

// THE KIND DECIDES WHO A FIRST-PARTY WRITER IS, NEVER THE SPELLING. A seat's
// handle is one segment, and so can be a node's name: a writer read off its
// actor alone would turn the engine's own repair into a colleague's message
// wherever a node is named like a seat.
func TestAFirstPartyWriterIsASeatByItsKindAlone(t *testing.T) {
	every := slices.Clone(iam.Apps)
	for _, c := range []struct {
		kind  iam.ActorKind
		actor string
		seat  string
		login string
	}{
		{iam.ActorAgent, " backend-engineer ", "backend-engineer", ""},
		{iam.ActorHuman, "dana-founder", "dana-founder", ""},
		{iam.ActorOperator, "token:ci", "", "token:ci"},
		{iam.ActorSystem, "engineering-lead", "", ""},
		// A RECORD THAT STATES NO KIND names no seat either.
		{"", "engineering-lead", "", ""},
	} {
		w := notify.FirstPartyWriter(c.kind, c.actor, every, nil)
		if w == nil || w.Kind != c.kind || w.Seat != c.seat || w.Login != c.login {
			t.Errorf("FirstPartyWriter(%q, %q) = %+v, want kind %q, seat %q and login %q",
				c.kind, c.actor, w, c.kind, c.seat, c.login)
			continue
		}
		// A CREDENTIAL'S APPS ALONE ride the writer: a seat's or a person's
		// record names the seat, whose holder the running node reads.
		if want := c.kind == iam.ActorOperator; (len(w.Apps) > 0) != want {
			t.Errorf("FirstPartyWriter(%q, %q) carries apps %v; want them only for "+
				"a credential acting as no seat", c.kind, c.actor, w.Apps)
		}
	}
}

// A CREDENTIAL'S WRITER CARRIES THE APPS ITS RECORD NAMES, AND ONLY APPS: once
// each, in iam.Apps order, and never admin or a name this build does not
// know — what a turn the write wakes may use for it is apps alone (ADR-0109).
func TestACredentialsWriterCarriesOnlyTheAppsItsRecordNames(t *testing.T) {
	w := notify.FirstPartyWriter(iam.ActorOperator, "token:ci", []iam.Grant{
		iam.GrantDoclet, iam.GrantAdmin, "teleport", iam.GrantWorklet, iam.GrantDoclet,
	}, nil)
	if want := []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}; !slices.Equal(w.Apps, want) {
		t.Errorf("the credential's writer carries %v, want %v", w.Apps, want)
	}
	if none := notify.FirstPartyWriter(iam.ActorOperator, "token:ci", nil, nil); len(none.Apps) != 0 {
		t.Errorf("a record naming no apps gave the writer %v", none.Apps)
	}
}

// AN AGENT'S WRITER CARRIES WHOM ITS RECORD WAS WRITTEN FOR, AND SO DOES THE
// ENGINE'S (ADR-0109): the turn the write wakes works for them, never for the
// writing seat. The engine's record about an agent's earlier act made for
// somebody (Gitlet's merge queue's ejection, a close it could not make)
// carries that act's carrier. A person and a credential write for nobody but
// themselves, so a carrier handed for one rides nothing. The carrier is the
// writer's own copy, a credential's apps held to those this build knows, once
// each, in iam.Apps order.
//
// Mutation: keep the carrier for every kind, and the person's writer works
// for ada; drop it for the agent or the engine, and their writes wake seats
// for the wrong party.
func TestAnAgentsWriterCarriesWhomItWroteFor(t *testing.T) {
	t.Parallel()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for _, kind := range []iam.ActorKind{iam.ActorAgent, iam.ActorHuman, iam.ActorOperator, iam.ActorSystem} {
		w := notify.FirstPartyWriter(kind, "cto", nil, ada)
		if want := kind == iam.ActorAgent || kind == iam.ActorSystem; (w.WorkingFor != nil) != want {
			t.Errorf("a %s's writer carries %+v; want a carrier only on an agent's and the engine's", kind,
				w.WorkingFor)
		}
	}
	token := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci", Apps: []iam.Grant{
		iam.GrantDoclet, iam.GrantAdmin, "teleport", iam.GrantWorklet, iam.GrantDoclet,
	}}
	w := notify.FirstPartyWriter(iam.ActorAgent, "cto", nil, token)
	want := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}}
	if !reflect.DeepEqual(w.WorkingFor, want) {
		t.Errorf("the agent's writer carries %+v, want %+v", w.WorkingFor, want)
	}
	if token.Apps[0] != iam.GrantDoclet || len(token.Apps) != 5 {
		t.Errorf("building the writer moved the record's own carrier: %+v", token)
	}
}

// A WAKE SAYS WHAT ITS DELIVERY HOLDS OF ITS AGENT'S EMAILS, and none where it says none: the record of the wake has
// its words again, which go by the right to read those emails.
//
// Mutation: leave the word off the wake.
func TestAWakeHoldsWhatItsDeliveryDoesOfEmails(t *testing.T) {
	for _, held := range []executorkeep.EmailHeld{executorkeep.EmailNone, executorkeep.EmailOfSite} {
		h := newService(t, nil)
		h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}
		ev := delivery("tracker")
		ev.Emails = held
		if got := h.svc.Handle(t.Context(), ev); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
		if woken := h.inbox(t, "engineering-lead"); len(woken) != 1 || woken[0].Emails != held {
			t.Errorf("a delivery that holds %q woke the seat with %+v, want one wake that holds it", held, woken)
		}
	}
}

// THE ENVELOPE CARRIES BOTH KEYS, not only the payload's metadata.
//
// The regression this exists for, and why the assertion above was not enough:
// the key was written ONLY into the notification's Metadata map, which travels
// inside the typed payload. The inbox partitions on the ENVELOPE's own bag —
// node.partitionKey and notify.KeyOf both read ev.Payload — so every wake
// fell back to a key of its own event id, every partition was a singleton, and
// ten comments on one thread woke a seat ten times and ran ten turns instead
// of the one digest turn the design describes. Both copies are load-bearing:
// the metadata one is what a prompt renders from, this one is what the broker
// groups on.
func TestTheWakeEnvelopeCarriesBothKeys(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}

	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times", len(woken))
	}
	if got := notify.KeyOfAll(woken[:1]); got != "tracker:u-1" {
		t.Errorf("the stamped partition key is %q, want the third-party app's key", got)
	}
	// AND THE PARTITION FUNCTION SPLITS IT BY WRITER: one turn works for
	// one writer (ADR-0109).
	if got, want := notify.KeyOf(woken[0]), "tracker:u-1"+notify.WriterSeparator+"sender:ana"; got != want {
		t.Errorf("the partition function reads %q, want %q", got, want)
	}
	// THE SECOND COPY IS WHAT A TURN'S CONVERSATION KEYS ON. The regression
	// above shipped once with one copy of one key; there are two keys and
	// two copies now, and a stamp that wrote only the partition would leave
	// every turn's conversation keyed on its own event's fallback, which no
	// later turn reads.
	if got := notify.ConversationIdentityOf(woken[0]); got != "tracker:u-1" {
		t.Errorf("the turn's conversation would be keyed %q", got)
	}
	if _, present := woken[0].Payload[notify.ConversationField]; !present {
		t.Error("the identity is not on the envelope: the wake names no " +
			"conversation for the turn's rows on the executor log to be keyed under")
	}
}

// A FIRST-PARTY WAKE CARRIES WHERE ITS CHANGE WAS COMMITTED, on the envelope
// the turn reads it from and on the metadata a person reads — and a vendor's
// delivery, which carries none, wakes a seat with none rather than a position
// that names nothing.
func TestAWakeCarriesItsChangesPositionOnTheEnvelope(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}
	native := events.New(types.RawWebhook{
		Body: map[string]any{"issue": "ENG-42"}, Trigger: "CREWLET_TRACKER_LOG@3:42",
	}, events.NewTrace())
	native.Source = "tracker"
	if got := h.svc.Handle(t.Context(), native); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times", len(woken))
	}
	if got := notify.TriggerOf(woken[0]); got != "CREWLET_TRACKER_LOG@3:42" {
		t.Errorf("the wake's envelope carries trigger %q", got)
	}
	n, _ := events.DataAs[*types.ExternalNotification](woken[0])
	if n == nil || n.Metadata[notify.TriggerField] != "CREWLET_TRACKER_LOG@3:42" {
		t.Errorf("the wake's metadata does not carry the trigger: %+v", n)
	}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	vendor := h.settledN(t, inbox("engineering-lead"), 2)[1]
	if got := notify.TriggerOf(vendor); got != "" {
		t.Errorf("a delivery carrying no trigger woke a seat with %q", got)
	}
}

// A DIRECT MESSAGE IS WHERE THE TWO ANSWERS DIFFER, end to end: two top-level
// DMs land in ONE partition and ONE conversation, and the reply the agent
// makes in a thread lands in a DIFFERENT partition and the SAME conversation.
//
// That last pair is the whole defect. While one value answered both, the
// reply's turn looked its history up under the thread and found nothing —
// the seat's own answer of ten seconds earlier was filed under the channel.
func TestADirectMessageThreadReplyRejoinsItsConversation(t *testing.T) {
	h := newService(t, func(o *notify.Options, _ *harness) {
		o.Prompts = o.Prompts.With(notify.ChatPrompt{
			Backend: "chat", Label: "Chat",
			// THROUGH THE RULE, which is where a backend's answer to
			// "was this direct" lives now: one value the prompt, the
			// delivery obligation and the working indicator all read,
			// so they cannot hold three opinions about one message.
			Address: notify.AddressRule{
				DirectKinds: []string{"D"},
				Follows:     []notify.FollowReason{notify.FollowMention},
			},
		})
	})

	send := func(meta map[string]string) {
		r := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
		r.Inbound.Source, r.Inbound.EventType = "chat", "message"
		r.Inbound.Metadata = meta
		h.parser.out = []notify.Routed{r}
		if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
	}
	send(map[string]string{"channel": "D1", "channel_type": "D", "ts": "p1"})
	send(map[string]string{"channel": "D1", "channel_type": "D", "ts": "p2"})
	send(map[string]string{"channel": "D1", "channel_type": "D", "ts": "p3", "thread_ts": "p1"})

	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 3 {
		t.Fatalf("the seat was woken %d times, want three", len(woken))
	}
	if a, b := notify.KeyOfAll(woken[:1]), notify.KeyOfAll(woken[1:2]); a != b || a != "chat:D1" {
		t.Errorf("a typing burst was stamped %q and %q, want one channel partition", a, b)
	}
	if a, b := notify.KeyOf(woken[0]), notify.KeyOf(woken[1]); a != b {
		t.Errorf("one writer's typing burst partitioned as %q and %q, want one turn", a, b)
	}
	if got := notify.KeyOfAll(woken[2:]); got != "chat:D1:p1" {
		t.Errorf("a DM thread reply was stamped %q, want its own thread", got)
	}
	for i, ev := range woken {
		if got := notify.ConversationIdentityOf(ev); got != "chat:D1" {
			t.Errorf("message %d belongs to conversation %q, want the one DM line", i, got)
		}
	}
}

// TWO DELIVERIES IN ONE CONVERSATION PARTITION TOGETHER, which is the whole
// point of carrying the key: the inbox groups by it, so a busy thread becomes
// one digest turn rather than one turn per message.
func TestTwoDeliveriesInOneConversationShareAPartition(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "first")}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "second")}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}

	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 2 {
		t.Fatalf("the seat was woken %d times, want twice", len(woken))
	}
	first, second := notify.KeyOf(woken[0]), notify.KeyOf(woken[1])
	if first != second {
		t.Errorf("two events in one conversation keyed %q and %q", first, second)
	}
	if !notify.Derived(first) {
		t.Errorf("key %q is the per-event fallback, so nothing can coalesce", first)
	}
}

// WHETHER A SUBJECT IS WHAT WAS SENT IS THE SOURCE'S ANSWER, stamped on the
// wake: a chat backend's subject names the surface and is the same on every
// message, while a tracker's names the item. The turn's ask is built from the
// stamp, so a service that answered for the source would either lead every
// chat turn's ask with "Chat message" or drop the item a comment is about.
func TestTheWakeSaysWhetherItsSubjectIsTheSurfacesLabel(t *testing.T) {
	h := newService(t, func(o *notify.Options, _ *harness) {
		o.Prompts = o.Prompts.With(notify.ChatPrompt{Backend: "chat", Label: "Chat"})
	})
	chat := to(notify.Recipient{Handle: "engineering-lead"}, "ok, go ahead")
	chat.Inbound.Source, chat.Inbound.EventType, chat.Inbound.Subject = "chat", "message", "Chat message"
	item := to(notify.Recipient{Handle: "engineering-lead"}, "Can you look today?")
	item.Inbound.Subject = "ENG-42 comment: Fix the login redirect"
	for _, r := range []notify.Routed{chat, item} {
		h.parser.out = []notify.Routed{r}
		if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
	}

	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 2 {
		t.Fatalf("the seat was woken %d times, want twice", len(woken))
	}
	for i, want := range []bool{true, false} {
		n, _ := events.DataAs[*types.ExternalNotification](woken[i])
		if n.SubjectIsLabel != want {
			t.Errorf("wake %d (%s, subject %q): SubjectIsLabel = %v, want %v",
				i, n.NotificationSource, n.Subject, n.SubjectIsLabel, want)
		}
	}
}

func TestADeliveryThatConcernsNobodyIsQuiet(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = nil

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v", got)
	}
	h.quiet(t, skipTopic)
}

// "Nobody parses this source" and "nothing happened" are opposite facts, and
// only the first tells an operator their integration is wired at the edge
// and nowhere else.
func TestAnUnparsedSourceIsRecorded(t *testing.T) {
	h := newService(t, nil)

	got := h.svc.Handle(t.Context(), delivery("mystery"))
	if got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack — a redelivery finds no parser either", got)
	}
	skips := h.skips(t)
	if len(skips) != 1 || notify.SkipReason(skips[0].Reason) != notify.ReasonUnparsed {
		t.Fatalf("skips = %+v", skips)
	}
	if skips[0].NotificationSource != "mystery" {
		t.Fatalf("the skip names source %q", skips[0].NotificationSource)
	}
}

// firstPartyDelivery is a delivery the engine's own producer made under
// source, marked first-party as every one is.
func firstPartyDelivery(source string) *events.Event {
	ev := events.New(types.RawWebhook{
		Body: map[string]any{"record": "r-1"}, Headers: map[string]string{}, FirstParty: true,
	}, events.NewTrace())
	// Delivered, so carrying the instant the queue stamped at its publish.
	ev.Source, ev.Timestamp = source, time.Now().UTC()
	return ev
}

// A FIRST-PARTY DELIVERY FROM A SOURCE THIS BUILD DOES NOT DECLARE IS PASSED
// FOR A PEER; A VENDOR'S, AND ONE FROM A DECLARED SOURCE NOBODY RUNS, ARE
// ACKNOWLEDGED.
//
// A delivery acked here is gone for every node. A first-party source this
// build neither parses nor declares was added by a newer build's producer, so
// it is passed with no skip recorded. A vendor's webhook nothing parses and a
// declared source this company does not run are acknowledged and recorded.
//
// Mutation: read no first-party mark, and the newer source is acknowledged
// away; pass every unparsed delivery, and the vendor's and the unrun source's
// circle for ten minutes and wait in the dead letters for nobody.
func TestAFirstPartyDeliveryFromASourceThisBuildDoesNotDeclareIsPassed(t *testing.T) {
	for name, tc := range map[string]struct {
		ev   *events.Event
		pass bool
	}{
		"a first-party source a newer build added":       {firstPartyDelivery("artifacts"), true},
		"a vendor's source nothing parses":               {delivery("mystery"), false},
		"a first-party source this company does not run": {firstPartyDelivery("chat"), false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newService(t, func(o *notify.Options, _ *harness) {
				o.FirstParty = []string{"tracker", "chat"}
			})
			got := h.svc.Handle(t.Context(), tc.ev)
			if !tc.pass {
				if got.Outcome != queue.OutcomeAck {
					t.Fatalf("Handle = %+v, want an ack", got)
				}
				if skips := h.skips(t); len(skips) != 1 ||
					notify.SkipReason(skips[0].Reason) != notify.ReasonUnparsed {
					t.Fatalf("skips = %+v, want one %q", skips, notify.ReasonUnparsed)
				}
				return
			}
			if got.Outcome != queue.OutcomePass || got.Reason != string(notify.DeferNewerSource) {
				t.Fatalf("Handle = %+v, want a pass for %q", got, notify.DeferNewerSource)
			}
			h.quiet(t, skipTopic)
		})
	}
}

// AN APP CONNECTED SINCE THIS NODE'S SETTINGS KEEPS ITS FIRST EVENTS. A delivery
// taken under newer settings is passed, whatever this node makes of its source
// today, and one taken under this node's own or older ones is acknowledged: no
// peer routes what the company no longer has.
//
// Mutation: ask after the retired check, and an app connected again loses its
// events; pass every unparsed delivery, and a removed app's circle for nobody.
func TestADeliveryTakenUnderNewerSettingsIsPassed(t *testing.T) {
	served := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		source  string
		at      time.Time
		skipped notify.SkipReason
	}{
		"connected since":                   {"desk", served.Add(time.Second), ""},
		"disconnected, and connected since": {"tracker", served.Add(time.Second), ""},
		"never connected":                   {"desk", served, notify.ReasonUnparsed},
		"gone since it was taken":           {"tracker", served.Add(-time.Second), notify.ReasonRetired},
		"taken under settings nobody dated": {"desk", time.Time{}, notify.ReasonUnparsed},
	} {
		t.Run(name, func(t *testing.T) {
			h := newService(t, func(o *notify.Options, _ *harness) {
				o.Behind = func(at time.Time) bool { return at.After(served) } //fixedwait:stated the instants of the case
			})
			if !h.svc.Unregister("tracker") {
				t.Fatal("the tracker's parser was not registered to take away")
			}
			ev := events.New(types.RawWebhook{Body: map[string]any{"id": "1"}, Headers: map[string]string{},
				SettingsAt: tc.at}, events.NewTrace())
			ev.Source, ev.Timestamp = tc.source, time.Now().UTC()
			got := h.svc.Handle(t.Context(), ev)
			if tc.skipped == "" {
				if got.Outcome != queue.OutcomePass || got.Reason != string(notify.DeferNewerSettings) {
					t.Fatalf("Handle = %+v, want a pass for %q", got, notify.DeferNewerSettings)
				}
				h.quiet(t, skipTopic)
				return
			}
			if skips := h.skips(t); got.Outcome != queue.OutcomeAck || len(skips) != 1 || notify.SkipReason(skips[0].Reason) != tc.skipped {
				t.Fatalf("Handle = %+v with skips %+v, want an ack and one %q", got, skips, tc.skipped)
			}
		})
	}
}

// A delivery from a surface this company DISCONNECTED is a webhook still
// registered at the third-party app, and its record says so rather than
// reading as an integration nothing ever parsed — the two send an operator to
// opposite places.
func TestADisconnectedSourceIsRecordedAsDisconnected(t *testing.T) {
	h := newService(t, nil)
	if !h.svc.Unregister("tracker") {
		t.Fatal("the tracker's parser was not registered to take away")
	}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack — a redelivery finds the source gone too", got)
	}
	skips := h.skips(t)
	if len(skips) != 1 || notify.SkipReason(skips[0].Reason) != notify.ReasonRetired {
		t.Fatalf("skips = %+v, want one %q", skips, notify.ReasonRetired)
	}
}

func TestARecipientNobodyMatchesIsRecorded(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{
		to(notify.Recipient{Handle: "nobody-here"}, "hello"),
	}

	h.svc.Handle(t.Context(), delivery("tracker"))
	skips := h.skips(t)
	if len(skips) != 1 || notify.SkipReason(skips[0].Reason) != notify.ReasonNoSeat {
		t.Fatalf("skips = %+v", skips)
	}
}

// A comment naming three colleagues is three notifications.
func TestOneDeliveryCanWakeSeveralSeats(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{
		to(notify.Recipient{Handle: "engineering-lead"}, "you too"),
		to(notify.Recipient{Handle: "backend-engineer"}, "and you"),
	}

	h.svc.Handle(t.Context(), delivery("tracker"))
	for _, handle := range []string{"engineering-lead", "backend-engineer"} {
		if woken := h.inbox(t, handle); len(woken) != 1 {
			t.Fatalf("%s was woken %d times", handle, len(woken))
		}
	}
}

// The self-action guard, reached through the service.
func TestTheServiceRefusesToWakeASeatForItsOwnAction(t *testing.T) {
	h := newService(t, nil)
	if err := h.reg.Register("tracker", "acct-lead", "engineering-lead"); err != nil {
		t.Fatalf("register: %v", err)
	}
	r := to(notify.Recipient{Handle: "engineering-lead"}, "my own comment")
	r.Metadata[notify.ActorField] = "acct-lead"
	h.parser.out = []notify.Routed{r}

	h.svc.Handle(t.Context(), delivery("tracker"))
	h.quiet(t, inbox("engineering-lead"))
	skips := h.skips(t)
	if len(skips) != 1 || notify.SkipReason(skips[0].Reason) != notify.ReasonSelfAction {
		t.Fatalf("skips = %+v", skips)
	}
}

// A human seat is addressable and never woken: a person reads the surface
// the event arrived on.
func TestAHumanRecipientIsNotWoken(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "dana-founder"}, "for you")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	h.quiet(t, inbox("dana-founder"))
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonHumanSeat {
		t.Fatalf("skips = %+v", skips)
	}
}

// A HELD RECIPIENT IS RECORDED, NEVER WOKEN: an agent seat the change told and
// did not wake leaves one held-wake record under an id derived from its wake's
// (never that id, which another build may wake under), and a person told and
// not woken leaves none.
func TestAHeldRecipientIsRecordedAndNotWoken(t *testing.T) {
	h := newService(t, nil)
	id := uuid.New()
	origin := types.TriggerOrigin{Kind: types.OriginWorkItem, ID: "ENG-1", Reason: "mention"}
	agent := to(notify.Recipient{Handle: "engineering-lead"}, "for you")
	agent.Held, agent.WakeID, agent.Origin = true, id, origin
	person := to(notify.Recipient{Handle: "dana-founder"}, "for you")
	person.Held = true
	h.parser.out = []notify.Routed{agent, person}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	h.quiet(t, inbox("engineering-lead"))
	held := h.settled(t, heldTopic)
	if len(held) != 1 || held[0].ID != notify.HeldID(id) || held[0].ID == id {
		t.Fatalf("recorded %d held wakes, want one under the id derived from the wake's", len(held))
	}
	rec, ok := events.DataAs[*types.WakeHeld](held[0])
	if !ok || rec.AgentHandle != "engineering-lead" || rec.Origin != origin ||
		rec.Wake() != "work_item:mention" {
		t.Fatalf("the held wake is %+v, want the seat and the origin it was told under", rec)
	}
}

// A SEAT WITH NO ID IS SKIPPED, NOT RETRIED. Its mailbox is named by the agent
// id derived from the org's name and its handle, so a company whose name
// derives nothing has a seat nothing can publish to — a permanent fact a nak
// would retry for ever. Mutation: drop the guard and the wake is published to
// the empty id's subject instead of being recorded as a skip.
func TestASeatWithNoIDIsSkippedAsUnaddressable(t *testing.T) {
	nameless := company()
	nameless.Name = ""
	nameless.Normalize()
	h := newService(t, func(_ *notify.Options, h *harness) {
		h.reg = notify.NewRegistry(nameless)
	})
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack: an unaddressable seat is skipped, not retried", got)
	}
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonUnaddressable {
		t.Fatalf("skips = %+v", skips)
	}
}

// Off by default: a company that never asked for a rate limit never reads
// the counter.
func TestTheValveIsNotConsultedWhenItIsOff(t *testing.T) {
	h := newService(t, nil)
	h.limit = 0
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	if h.valve.seen() != 0 {
		t.Fatalf("a disabled valve was consulted %d times", h.valve.seen())
	}
	if woken := h.inbox(t, "engineering-lead"); len(woken) != 1 {
		t.Fatal("the seat was not woken")
	}
}

func TestARateLimitedSeatIsNotWoken(t *testing.T) {
	h := newService(t, nil)
	h.limit = 5
	h.valve.allow = false
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	if h.valve.seen() != 1 {
		t.Fatalf("the valve was consulted %d times", h.valve.seen())
	}
	h.quiet(t, inbox("engineering-lead"))
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonRateLimited {
		t.Fatalf("skips = %+v", skips)
	}
}

// A WAKE WHOSE SOURCE HAS LIMITS OF ITS OWN PASSES THE VALVE BY, and is not counted in it:
// what it took would be missing for a colleague's message that same second.
func TestABoundedWakeIsNeitherDroppedNorCounted(t *testing.T) {
	h := newService(t, nil)
	h.limit = 1
	h.valve.allow = false
	wake := to(notify.Recipient{Handle: "engineering-lead"}, "hi")
	wake.Bounded = true
	h.parser.out = []notify.Routed{wake}

	h.svc.Handle(t.Context(), delivery("tracker"))
	if woken := h.inbox(t, "engineering-lead"); len(woken) != 1 || h.valve.seen() != 0 {
		t.Errorf("the seat was woken %d times and the valve asked %d times, want once and never", len(woken), h.valve.seen())
	}
}

// The valve FAILS OPEN. A limiter that cannot be reached must not stop real
// notifications — it is a valve, not a gate.
//
// FALSE BESIDE THE ERROR, which is the shape the only production valve
// actually returns: a counter that cannot read its bucket cannot report a
// count, so every one of its error paths comes back paired with false. This
// case used to pass true, which no implementation produces — so it exercised a
// branch nothing reaches, and the service dropped every inbound notification
// for every seat for as long as the coordination store was unreachable while
// this stayed green.
func TestAnUnreachableValveStillDelivers(t *testing.T) {
	h := newService(t, nil)
	h.limit = 5
	h.valve.allow, h.valve.err = false, errors.New("counter unreachable")
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	if woken := h.inbox(t, "engineering-lead"); len(woken) != 1 {
		t.Fatal("an unreachable valve stopped a real notification")
	}
}

// A shedding node DEFERS: hands the delivery back at once for a peer that
// admits work, and stops consuming. A NAK would withhold it from every node for
// the failure's backoff while this node went on taking, and failing, every
// delivery the shed lasted.
func TestAsheddingNodeDefersRatherThanNaks(t *testing.T) {
	h := newService(t, nil)
	h.admits = false
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	got := h.svc.Handle(t.Context(), delivery("tracker"))
	if got.Outcome != queue.OutcomeDefer {
		t.Fatalf("Handle = %+v, want a deferral", got)
	}
	if got.Reason == "" {
		t.Fatal("the deferral carries no reason, which is its only record")
	}
	h.quiet(t, inbox("engineering-lead"))
}

// A payload this node cannot read will not become readable on a redelivery,
// so it is acked rather than naked — retrying burns the redelivery budget
// and dead-letters it anyway, just later and noisier.
func TestAnUnreadablePayloadIsNotRetried(t *testing.T) {
	h := newService(t, nil)
	ev := events.New(types.OrgStarted{OrgName: "Acme"}, events.NewTrace())
	ev.Source = "tracker"

	if got := h.svc.Handle(t.Context(), ev); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonUnreadable {
		t.Fatalf("skips = %+v", skips)
	}
}

// A malformed payload is the parser's problem and will be malformed again on
// a redelivery.
func TestAParseFailureIsRecordedAndNotRetried(t *testing.T) {
	h := newService(t, nil)
	h.parser.err = errors.New("no issue in the payload")

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	// The parser's own words ride along as the record's detail — which
	// payload it could not read is the whole of what an operator needs to
	// fix it — and apart from the reason, which stays the one word a reader
	// compares.
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonParseFailed ||
		skips[0].Detail != "no issue in the payload" {
		t.Fatalf("skips = %+v, want one %q with the parser's error as its detail",
			skips, notify.ReasonParseFailed)
	}
}

// A RECORD A NEWER BUILD WROTE IS PASSED TO A PEER THAT READS IT, never acked
// as a parse failure.
//
// Every node takes inbound mail from ONE group, so a delivery this node acks
// no peer ever sees (crewlet#993). A parser's deferral, here wrapped, is
// passed back for a peer: not a failure, which a NAK would log, nor a
// deferral, which would stop this node's other mail. No skip is recorded; a
// peer takes it. TestAParseFailureIsRecordedAndNotRetried is the other half:
// an error carrying no deferral is a parse failure, recorded and acked.
//
// Mutation: ack a parser's deferral, and the delivery is gone; record the
// parse-failed skip for it, and the event log says it reached nobody.
func TestARecordANewerBuildWroteIsPassedToAPeer(t *testing.T) {
	h := newService(t, nil)
	newer := errors.New("worklet: the record on task.t-1 needs TaskPatch.Later, which this build does not read")
	h.parser.err = fmt.Errorf("tracker: %w", notify.Defer(notify.DeferNewerRecord, newer))

	got := h.svc.Handle(t.Context(), delivery("tracker"))
	if got.Outcome != queue.OutcomePass || got.Reason != string(notify.DeferNewerRecord) {
		t.Fatalf("Handle = %+v, want a pass for %q so a peer on the newer build reads "+
			"the record", got, notify.DeferNewerRecord)
	}
	if !errors.Is(got.Err, newer) {
		t.Errorf("the pass carries %v, want what the parser met", got.Err)
	}
	h.quiet(t, skipTopic)
}

// The registry is read through a function, so an epoch swap is picked up: a
// service holding the old one would resolve against a company that is no
// longer running.
func TestTheServiceResolvesAgainstTheLiveRegistry(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "new-seat"}, "hi")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	h.quiet(t, inbox("new-seat"))

	// The apply lands: a new org, a new registry.
	o := company()
	o.Roles = append(o.Roles, &org.Role{Name: "New Seat"})
	o.Normalize()
	h.reg = notify.NewRegistry(o)

	h.svc.Handle(t.Context(), delivery("tracker"))
	if woken := h.inbox(t, "new-seat"); len(woken) != 1 {
		t.Fatalf("the swapped-in seat was woken %d times", len(woken))
	}
}

// failingPublisher makes the WAKE fail while everything else works, which
// is the only failure in this path worth a redelivery.
type failingPublisher struct {
	*memory.Queue
	boom error
}

func (p failingPublisher) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if strings.HasPrefix(topic, "crewlet.agent.") {
		return p.boom
	}
	return p.Queue.Publish(ctx, topic, ev)
}

// A WAKE WHOSE PARSER DERIVED NO ID TAKES ONE DERIVED FROM ITS DELIVERY.
//
// A vendor's parser derives no wake id — its payload holds nothing stable to
// derive one from — and the delivery is still handled more than once: the
// group redelivers one whose wakes partly failed, and a replay handles a kept
// copy again. Each handling minted a fresh random id, so the seat's inbox and
// the fleet's completion ledger saw two wakes and the seat worked two turns
// for one delivery. Derived from the delivery's own id and the recipient, under
// the delivery's own instant, every handling's wake is the same wake.
//
// Mutation: leave a parser's nil id to events.New's random one, and the two
// handlings' wakes differ.
func TestAWakeWhoseParserDerivedNoIDTakesOneFromItsDelivery(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}
	d := delivery("tracker")

	for range 2 {
		if got := h.svc.Handle(t.Context(), d); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
	}
	woken := h.settledN(t, inbox("engineering-lead"), 2)
	want := notify.DeliveryWakeID(d.ID, "engineering-lead")
	for i, w := range woken {
		if w.ID != want {
			t.Errorf("handling %d woke the seat under %s, want %s, derived from the delivery",
				i+1, w.ID, want)
		}
		if !w.Timestamp.Equal(d.Timestamp) {
			t.Errorf("handling %d's wake is stamped %v, want the delivery's own %v", i+1,
				w.Timestamp, d.Timestamp)
		}
	}
	if notify.DeliveryWakeID(d.ID, "backend-engineer") == want {
		t.Error("two recipients of one delivery share a wake id: the second would be deduplicated away")
	}
}

// A WAKE THIS NODE COULD NOT PUBLISH IS THE NODE'S FAILURE, NOT THE
// DELIVERY'S.
//
// An unreachable broker, a queue no longer live, a stop that ended the
// handler: never counted against the delivery (queue.NakNode), so one whose
// budget it spends is kept with the unhandled deliveries, which a replay
// delivers, not the poison, which nothing replays. A failure no node's retry
// changes is the delivery's own.
//
// Mutation: answer every failed wake with a plain Nak, and the node's own
// rows count against the delivery; treat any error as the node's, and the
// too-large row does not.
func TestAWakeThisNodeCouldNotPublishIsTheNodesFailure(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for name, tc := range map[string]struct {
		ctx      context.Context
		boom     error
		delivery bool
	}{
		"a broker that did not answer": {t.Context(),
			fmt.Errorf("publish: %w", queue.ErrUnavailable), false},
		"a queue no longer live":        {t.Context(), fmt.Errorf("publish: %w", queue.ErrNotLive), false},
		"a stop that ended the handler": {stopped, context.Canceled, false},
		"a wake too large to publish": {t.Context(),
			fmt.Errorf("publish: %w", queue.ErrTooLarge), true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newService(t, func(o *notify.Options, hh *harness) {
				o.Queue = failingPublisher{Queue: hh.q, boom: tc.boom}
			})
			h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

			got := h.svc.Handle(tc.ctx, delivery("tracker"))
			if got.Outcome != queue.OutcomeNak || !errors.Is(got.Err, tc.boom) {
				t.Fatalf("Handle = %+v, want a failure carrying %v", got, tc.boom)
			}
			if got.FailsMessage() != tc.delivery {
				t.Errorf("the failure counts against the delivery: %v, want %v", got.FailsMessage(),
					tc.delivery)
			}
		})
	}
}

// A publish failure means the wake never happened. The API's delivery ledger
// already holds the claim, so the provider's own retry is refused — this
// redelivery is the only second chance the wake gets.
func TestAFailedWakeIsRetried(t *testing.T) {
	boom := errors.New("broker unreachable")
	var h *harness
	h = newService(t, func(o *notify.Options, hh *harness) {
		h = hh
		o.Queue = failingPublisher{Queue: hh.q, boom: boom}
	})
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	got := h.svc.Handle(t.Context(), delivery("tracker"))
	if got.Outcome != queue.OutcomeNak {
		t.Fatalf("Handle = %+v, want a NAK so the wake is retried", got)
	}
	if !errors.Is(got.Err, boom) {
		t.Fatalf("the NAK carries %v, want the publish failure", got.Err)
	}
	h.quiet(t, inbox("engineering-lead"))
}

// One recipient failing must not silently swallow the others: the retry
// re-runs the whole delivery, and the skip stream is what says which of them
// had already been decided.
func TestOneFailedWakeAmongSeveralStillRetries(t *testing.T) {
	boom := errors.New("broker unreachable")
	var h *harness
	h = newService(t, func(o *notify.Options, hh *harness) {
		h = hh
		o.Queue = failingPublisher{Queue: hh.q, boom: boom}
	})
	h.parser.out = []notify.Routed{
		to(notify.Recipient{Handle: "engineering-lead"}, "you"),
		to(notify.Recipient{Handle: "dana-founder"}, "and you"),
	}

	got := h.svc.Handle(t.Context(), delivery("tracker"))
	if got.Outcome != queue.OutcomeNak {
		t.Fatalf("Handle = %+v", got)
	}
	// The human seat was decided, not attempted, so its skip still lands.
	if skips := h.skips(t); len(skips) != 1 ||
		notify.SkipReason(skips[0].Reason) != notify.ReasonHumanSeat {
		t.Fatalf("skips = %+v", skips)
	}
}

func TestTwoParsersCannotClaimOneSource(t *testing.T) {
	_, err := notify.New(notify.Options{
		Queue:    memory.New(),
		Registry: func() *notify.Registry { return nil },
		Parsers:  []notify.Parser{&trackerParser{}, &trackerParser{}},
	})
	if err == nil {
		t.Fatal("two parsers claimed one source")
	}
	if !strings.Contains(err.Error(), "tracker") {
		t.Fatalf("the error does not name the source: %v", err)
	}
}

func TestTheServiceNeedsItsHalves(t *testing.T) {
	if _, err := notify.New(notify.Options{Registry: func() *notify.Registry { return nil }}); err == nil {
		t.Fatal("a service was built with no queue")
	}
	if _, err := notify.New(notify.Options{Queue: memory.New()}); err == nil {
		t.Fatal("a service was built with no registry")
	}
}

// A wake says which seat it is for, so the service stamps the handle it resolved.
func TestTheResolvedRecipientIsStamped(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "hi")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times", len(woken))
	}
	n, _ := events.DataAs[*types.ExternalNotification](woken[0])
	if got := n.Metadata[notify.RecipientField]; got != "engineering-lead" {
		t.Fatalf("the recipient stamp reads %q", got)
	}
}

// A parser producing several recipients from one payload may hand back ONE
// shared metadata map. Stamping into it would make every copy claim the last
// recipient — and the digest a seat then reads would name somebody else.
func TestASharedMetadataMapIsNotStampedInPlace(t *testing.T) {
	h := newService(t, nil)
	shared := map[string]string{"issue_id": "u-1", "event_type": "comment"}
	mk := func(handle string) notify.Routed {
		r := to(notify.Recipient{Handle: handle}, "hi")
		r.Metadata = shared // deliberately the same map
		return r
	}
	h.parser.out = []notify.Routed{mk("engineering-lead"), mk("backend-engineer")}

	h.svc.Handle(t.Context(), delivery("tracker"))
	for _, handle := range []string{"engineering-lead", "backend-engineer"} {
		woken := h.inbox(t, handle)
		if len(woken) != 1 {
			t.Fatalf("%s was woken %d times", handle, len(woken))
		}
		n, _ := events.DataAs[*types.ExternalNotification](woken[0])
		if got := n.Metadata[notify.RecipientField]; got != handle {
			t.Fatalf("%s received a notification stamped for %q", handle, got)
		}
	}
	// And the parser's own map is untouched, so a parser reusing one
	// across deliveries is not accumulating other seats' stamps.
	if _, stamped := shared[notify.RecipientField]; stamped {
		t.Fatal("the parser's own metadata map was written through")
	}
}

// A PRODUCER'S OWN WAKE ID SURVIVES ONTO THE EVENT, so a duplicate is
// recognisable as one.
//
// The engine's own producers, Worklet and Doclet, derive
// their wake ids from the change and the recipient, because their first
// dedupe layer FAILS OPEN by design: a coordination store that cannot be
// reached must not silently stop notifications. What slips through it is
// caught by the inbox's same-id dedupe and the fleet completion ledger, and
// both key on the event's ID — so a random id here would make the second
// layer see two unrelated wakes and run the turn twice.
func TestADerivedWakeIDReachesTheEvent(t *testing.T) {
	h := newService(t, nil)
	derived := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	routed := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
	routed.WakeID = derived
	h.parser.out = []notify.Routed{routed}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("woke %d times, want once", len(woken))
	}
	if woken[0].ID != derived {
		t.Errorf("the wake carries id %s, not the producer's derived %s — so a "+
			"redelivery of the same change would look like a second one",
			woken[0].ID, derived)
	}
}

// A DERIVED WAKE CARRIES ITS RECORD'S INSTANT, on every copy.
//
// A wake's timestamp is half of the identity a turn derives from it: the unit
// of work began at the earliest timestamp among its triggers, and every
// operation id the turn derives carries that instant. A derived wake was
// stamped with the delivery's own clock, so each producer retry — a feed
// redelivery, this very Handle NAK'd and run again — minted the same id with a
// FRESH instant, and a turn re-run from a later copy derived different
// operation ids from the first run's: its writes were not collapsed onto them.
func TestADerivedWakeCarriesItsRecordsInstant(t *testing.T) {
	h := newService(t, nil)
	derived := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	written := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	routed := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
	routed.WakeID, routed.WakeAt = derived, written
	h.parser.out = []notify.Routed{routed}

	for range 2 {
		if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
			t.Fatalf("Handle = %+v, want an ack", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	woken := h.settledN(t, inbox("engineering-lead"), 2)
	for i, ev := range woken {
		if !ev.Timestamp.Equal(written) {
			t.Errorf("copy %d of one wake is stamped %s, want the record's %s — a "+
				"turn re-run from it derives different operation ids",
				i, ev.Timestamp, written)
		}
	}
}

// A VENDOR EDGE STILL GETS A FRESH ID, and must: a webhook redelivery is
// collapsed by the inbound-delivery claim before a parser sees it, and there
// is nothing deterministic in a vendor's payload to derive from. Two
// genuinely different deliveries that both left WakeID unset must not collide.
func TestAnUnsetWakeIDIsStillUnique(t *testing.T) {
	h := newService(t, nil)
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "one")}
	h.svc.Handle(t.Context(), delivery("tracker"))
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "two")}
	h.svc.Handle(t.Context(), delivery("tracker"))

	woken := h.inbox(t, "engineering-lead")
	if len(woken) < 2 {
		t.Fatalf("woke %d times, want both deliveries", len(woken))
	}
	if woken[0].ID == woken[1].ID {
		t.Error("two deliveries with no derived id share one wake id, so the " +
			"second would be deduplicated away")
	}
	if woken[0].ID == uuid.Nil {
		t.Error("a wake with no derived id got the nil uuid")
	}
}

// A WAKE CARRIES THE SURFACE ITS RECIPIENT OWES, and only its recipient's.
//
// The parser decides per recipient which copy of one change carries a promise
// — an asker who said it would report a decision's outcome in a chat channel —
// and the turn engine can hold the turn open only on what the published event
// says. A copy the parser did not mark owes nothing.
func TestTheWakeCarriesTheSurfaceItsRecipientOwes(t *testing.T) {
	h := newService(t, nil)
	owed := to(notify.Recipient{Handle: "engineering-lead"}, "hold")
	owed.Owes = "slack"
	h.parser.out = []notify.Routed{owed, to(notify.Recipient{Handle: "backend-engineer"}, "hold")}

	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	for handle, want := range map[string]string{"engineering-lead": "slack", "backend-engineer": ""} {
		woken := h.inbox(t, handle)
		if len(woken) != 1 {
			t.Fatalf("%s was woken %d times", handle, len(woken))
		}
		n, ok := events.DataAs[*types.ExternalNotification](woken[0])
		if !ok {
			t.Fatalf("the wake carries %T", woken[0].Data)
		}
		if n.Owes != want {
			t.Errorf("%s's wake owes %q, want %q", handle, n.Owes, want)
		}
	}
}

// A WAKE NAMES THE TOKEN ITS BODY WAS FENCED UNDER. The trigger is built here,
// where no turn exists to lend one, so the delivery mints a token for the wake
// alone, fences the body under it before the prompt renders it and records it
// on the notification — the only way the turn that reads the trigger can tell
// those fences from anything that merely looks like one, and move them onto
// its token. The prompt here writes the body as it is handed it, which is how
// every prompt is written: the fence is the spine's.
//
// Mutation: drop the stamp and the wake names no token; mint it after the
// prompt is built and the body is fenced under another; build the prompt over
// the raw body and nothing is fenced at all.
func TestAWakeNamesTheTokenItsPromptFencedUnder(t *testing.T) {
	h := newService(t, func(o *notify.Options, _ *harness) {
		o.Prompts = notify.NewPrompts(tracker{})
	})
	h.parser.out = []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times", len(woken))
	}
	n, _ := events.DataAs[*types.ExternalNotification](woken[0])
	b := provenance.Boundary(n.FenceBoundary)
	if !b.Valid() {
		t.Fatalf("the wake names fence token %q, want one minted for it", n.FenceBoundary)
	}
	if fences := provenance.Fences(n.Body, b); len(fences) != 1 ||
		provenance.Unfence(b, fences[0]) != "please look" {
		t.Fatalf("the prompt's fence is not under the token the wake names:\n%s", n.Body)
	}
}
