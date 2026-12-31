// Package events defines the engine's event envelope and the registry that
// reconstructs typed events off the wire.
//
// Every inter-component message in Crewlet is an Event. The envelope carries
// identity (id, type, timestamp, source), trace context captured where the
// event is created, the turn engine's delegation bookkeeping, and the node that
// first published it — which the queue stamps, not the publisher, as it mints
// the timestamp of an event that names none on the publishing node's fleet
// time (ADR-0203, "An event's instant"). Typed
// per-event fields live in a Payload value registered under the event's type
// string.
//
// Two properties are load-bearing and must survive any change here, and
// together they are ADR-0006 — a contract between PEERS rather than between a
// build and a file, which is why neither is optional at any version:
//
//   - Additive-only evolution. New fields get defaults; nothing is removed or
//     repurposed. A fleet mid-upgrade has both versions on the wire.
//   - Unknown types never fail. An event whose type this build does not know
//     decodes into the envelope with its unknown fields preserved in Extra,
//     and re-encodes losslessly. A rolling upgrade publishes types the older
//     half has never heard of; dropping or erroring on those would make every
//     upgrade an outage.
//
// LOSSLESS MEANS THE BYTES. Every merge here is over
// map[string]json.RawMessage, never map[string]any: decoding a JSON number
// into `any` yields a float64, so a 19-digit id or any integer past 2^53 is
// silently rewritten. That applied to KNOWN payloads too, since the envelope
// and the typed body were both remapped through `any` on every publish — so
// the codec quietly corrupted the traffic it existed to carry unchanged.
package events

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Payload is the typed body of an event. Implementations are plain structs
// with JSON tags; their fields are marshalled flat alongside the envelope,
// so an event is one JSON object rather than a nested envelope/body pair.
type Payload interface {
	// EventType returns the wire type string this payload is registered
	// under, e.g. "task_assigned".
	EventType() string
}

// PayloadPtr constrains a type parameter to *T where *T is a Payload.
//
// It makes ONE fact unconditional: Event.Data always holds the POINTER form of
// a payload. Decoding yields a pointer, so a value from construction would give
// the same event a different Go type before and after crossing a wire, and
// DataAs[*T] would work on one node and fail on another.
//
// New and Register take payloads through this constraint, so the rule is a
// compile error. A caller writes the value form (events.New(TaskAssigned{...}))
// and inference does the rest.
type PayloadPtr[T any] interface {
	*T
	Payload
}

// Event is the envelope every message on the queue carries.
type Event struct {
	ID   uuid.UUID `json:"id"`
	Type string    `json:"type"`
	// Timestamp is when the event happened. The queue mints a zero one at
	// publish on the publishing node's fleet time (queue.Options.Stamp,
	// ADR-0203's "An event's instant"); a producer that sets one keeps it.
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`

	// Payload is the free-form bag. Typed fields belong in Data; this
	// stays for genuinely unstructured extras.
	Payload map[string]any `json:"payload,omitempty"`

	// Trace context, captured at construction from the active span.
	TraceID      string `json:"trace_id"`
	SpanID       string `json:"span_id"`
	ParentSpanID string `json:"parent_span_id"`

	// Turn-engine bookkeeping. Populated on outbound events by the turn
	// engine and forwarded wherever one turn wakes another (a notification,
	// a meet), so an agent woken by a colleague inherits the correct depth
	// and chain.
	DelegationDepth int      `json:"delegation_depth"`
	ParentTurnID    string   `json:"parent_turn_id"`
	DelegationChain []string `json:"delegation_chain,omitempty"`

	// Node is the node that first published this event — its ORIGIN.
	//
	// Stamped by the queue, never by a publisher: every backend fills it in
	// Publish from the node its client was built for (queue.WithNode), before
	// any publish listener runs, and ONLY WHEN IT IS EMPTY, so a re-published
	// event (a parked delivery handed back, a dead letter) keeps its origin.
	//
	// It is WHERE THE WORK RAN, hence on the envelope and a column of every
	// stored row (node/0054): which store answered no longer says, since a data
	// node's log also holds events kept for a node without the `data` role
	// (ADR-0025). Empty only from a queue client built with no node, which only
	// a test harness builds.
	Node string `json:"node,omitempty"`

	// Emails is what the turn that the event is about held of its agent's emails as this was
	// published, "" for none and for an event about no turn. SAID BY WHOEVER PUBLISHES IT, on
	// the envelope so that no payload has to have a place for it: an event is kept longer than
	// a turn's row can be, and whoever may not read that agent's emails is shown it without its
	// words (internal/api/queries).
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`

	// Data is the typed body, non-nil when Type is registered in this
	// build. Marshalled flat into the same JSON object as the envelope.
	Data Payload `json:"-"`

	// Extra holds fields that belong to neither the envelope nor a known
	// Data type — which is what an event from a newer build looks like.
	// Preserved verbatim so a round trip through an older node is lossless.
	//
	// RAW JSON, not `any`. Decoding into `any` turns every JSON number into
	// a float64, so a 19-digit id came back off by a hundred and any integer
	// past 2^53 came back wrong — on the one path whose entire job is to
	// change nothing. Holding the bytes is what makes "preserved verbatim"
	// true rather than aspirational.
	Extra map[string]json.RawMessage `json:"-"`
}

// envelopeKeys are the JSON keys owned by the envelope itself. Anything else
// in an incoming object belongs to Data (if the type is known) or Extra.
var envelopeKeys = map[string]struct{}{
	"id": {}, "type": {}, "timestamp": {}, "source": {}, "payload": {},
	"trace_id": {}, "span_id": {}, "parent_span_id": {},
	"delegation_depth": {}, "parent_turn_id": {}, "delegation_chain": {},
	"node": {}, "emails": {},
}

// New builds an event of the given type carrying data, stamping a fresh id
// and the caller-supplied trace context; its Timestamp is left ZERO for the
// queue to mint ([Event.Timestamp]).
//
// The payload is written as a value and stored as a pointer to a copy of it,
// which is what makes Data's Go type the same here as it is after a decode
// (see PayloadPtr). The copy also means a caller that keeps mutating its
// struct after publishing does not mutate the published event.
//
// Trace context is passed rather than read from an ambient span: nothing in
// this engine travels ambiently, and the callers that create events already
// hold the context that knows the span.
func New[T any, P PayloadPtr[T]](data T, tc TraceContext) *Event {
	p := P(&data)
	return &Event{
		ID:           uuid.New(),
		Type:         p.EventType(),
		TraceID:      tc.TraceID,
		SpanID:       tc.SpanID,
		ParentSpanID: tc.ParentSpanID,
		Data:         p,
	}
}

// NewFrom builds an event from a payload the caller holds as an INTERFACE —
// a table-driven test, or a relay that forwards whatever it was handed
// without knowing the concrete type.
//
// Prefer New. Generic inference cannot reach through an interface value, so
// this is the one construction path that upholds the pointer invariant at run
// time instead of at compile time: a value payload is boxed into a pointer to
// a copy of it, so Data's Go type is the same as it would be after a decode
// either way. Returns nil for a nil payload, since an event with no body is
// not something a caller can do anything with. Its Timestamp is left zero, as
// [New]'s is.
func NewFrom(data Payload, tc TraceContext) *Event {
	if data == nil {
		return nil
	}
	return &Event{
		ID:           uuid.New(),
		Type:         data.EventType(),
		TraceID:      tc.TraceID,
		SpanID:       tc.SpanID,
		ParentSpanID: tc.ParentSpanID,
		Data:         asPointer(data),
	}
}

// asPointer returns the pointer form of a payload, boxing a value into a copy
// of itself. Already-pointer payloads pass through untouched.
func asPointer(data Payload) Payload {
	rv := reflect.ValueOf(data)
	if rv.Kind() == reflect.Pointer {
		return data
	}
	box := reflect.New(rv.Type())
	box.Elem().Set(rv)
	if out, ok := box.Interface().(Payload); ok {
		return out
	}
	// Unreachable for any payload whose methods have value receivers, which
	// is every payload in the engine. Returning the value rather than
	// panicking keeps a hypothetical pointer-receiver payload usable.
	return data
}

// TraceContext is the W3C trace linkage stamped onto an event at creation.
type TraceContext struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
}

// The optional interfaces below let a payload contribute to the envelope's
// derived fields. They are deliberately narrow: a payload states the ONE fact
// it knows and the envelope owns the resolution order, so "who was the actor"
// has a single definition instead of one per event type.
//
// Handing a payload the whole *Event was the alternative. It would let sixty
// payloads each re-derive the chain, and the moment two of them disagree the
// same turn reads differently on two surfaces.
type (
	// Summarizer provides a summary needing nothing but the payload.
	Summarizer interface{ Summary() string }

	// Briefer provides the ASK a wake carries — everything the seat woken
	// by this event has to act on.
	//
	// Deliberately NOT Summarizer, and the split is the whole point. A
	// summary is one line for a dashboard row and is free to drop the body
	// under it; a brief is the body. Reading a summary where a brief was
	// meant hands a model "Message from alice: deploy" and silently drops
	// the message — which is what this engine did for every trigger type
	// until the wake payloads started stating their ask here.
	//
	// Only a type that WAKES A SEAT needs to implement it; see
	// [github.com/crewlet/crewlet/internal/agent/inbox.LedgeredTypes].
	Briefer interface{ Brief() string }

	// ActorSummarizer provides a summary that leads with the actor. The
	// RESOLVED actor is passed in, so a payload never has to know how the
	// chain reaches it.
	ActorSummarizer interface{ SummaryFor(actor string) string }

	// Phraser provides the actor-led summary together with what it names
	// (package named): a payload whose line names an object a person can
	// open implements this INSTEAD of SummaryFor or Summary, so the line
	// and its references come from one sentence and cannot drift.
	Phraser interface{ PhraseFor(actor string) named.Line }

	// Actorer names the actor outright, overriding the chain — for events
	// whose actor is neither the role nor the publisher, such as an
	// inbound notification's human sender.
	Actorer interface{ Actor() string }

	// Roler contributes the payload's role, the chain's first link.
	Roler interface{ Role() string }

	// AgentIdentified contributes an agent id, the chain's last resort
	// before falling back to the engine itself.
	AgentIdentified interface{ AgentID() string }
)

// Summary is the human-readable "who did what" line the dashboard shows in
// its trace view.
func (e *Event) Summary() string {
	if p, ok := e.Data.(Phraser); ok {
		if out := p.PhraseFor(e.Actor()).Text; out != "" {
			return out
		}
	}
	if s, ok := e.Data.(ActorSummarizer); ok {
		if out := s.SummaryFor(e.Actor()); out != "" {
			return out
		}
	}
	if s, ok := e.Data.(Summarizer); ok {
		if out := s.Summary(); out != "" {
			return out
		}
	}
	return Title(e.Type)
}

// Title is an event type as a row says it that has nothing else to say, and nothing of what
// any one event of the type holds: "Agent Turn Completed".
func Title(eventType string) string { return titleWords(strings.ReplaceAll(eventType, "_", " ")) }

// References is what [Event.Summary] names, in the order it names them: nil
// for a payload that names nothing a person can open.
func (e *Event) References() []named.Ref {
	if p, ok := e.Data.(Phraser); ok {
		return p.PhraseFor(e.Actor()).Refs
	}
	return nil
}

// titleWords upper-cases the first letter of each space-separated word.
// Event type strings are ASCII snake_case by construction, so this needs
// none of the locale machinery a general title-caser would carry.
func titleWords(s string) string {
	parts := strings.Split(s, " ")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, " ")
}

// Actor names who performed the event.
//
// The chain, in order: an explicit override, the payload's role, the
// envelope's source, an agent id, then the engine itself. Each link is what
// some family of events actually knows about itself, and resolving them in
// one place is what keeps a seat's activity attributable across every surface
// that renders it.
func (e *Event) Actor() string {
	if a, ok := e.Data.(Actorer); ok {
		if out := a.Actor(); out != "" {
			return out
		}
	}
	if r, ok := e.Data.(Roler); ok {
		if out := r.Role(); out != "" {
			return out
		}
	}
	if e.Source != "" {
		return e.Source
	}
	if a, ok := e.Data.(AgentIdentified); ok {
		if out := a.AgentID(); out != "" {
			return out
		}
	}
	return "system"
}

// Clone returns a deep-enough copy for requeue: identity, timestamp and trace
// are preserved verbatim, which the completion ledger's idempotency and the
// oldest-first batch ordering both depend on.
func (e *Event) Clone() *Event {
	out := *e
	if e.Payload != nil {
		out.Payload = maps.Clone(e.Payload)
	}
	if e.Extra != nil {
		out.Extra = maps.Clone(e.Extra)
	}
	out.DelegationChain = slices.Clone(e.DelegationChain)
	return &out
}

// envelope mirrors Event's JSON-visible envelope fields without the custom
// marshalling, so MarshalJSON can encode it without recursing.
type envelope struct {
	ID              uuid.UUID      `json:"id"`
	Type            string         `json:"type"`
	Timestamp       time.Time      `json:"timestamp"`
	Source          string         `json:"source"`
	Payload         map[string]any `json:"payload,omitempty"`
	TraceID         string         `json:"trace_id"`
	SpanID          string         `json:"span_id"`
	ParentSpanID    string         `json:"parent_span_id"`
	DelegationDepth int            `json:"delegation_depth"`
	ParentTurnID    string         `json:"parent_turn_id"`
	DelegationChain []string       `json:"delegation_chain,omitempty"`
	Node            string         `json:"node,omitempty"`

	Emails executorkeep.EmailHeld `json:"emails,omitempty"`
}

// MarshalJSON emits the envelope and the typed body as ONE flat object.
//
// Flat rather than nested because the whole system — dashboards, the event
// store's promoted filter columns, an operator reading a log — treats an
// event's own fields as first-class, and a nested body would push every one
// of them behind an extra hop.
func (e *Event) MarshalJSON() ([]byte, error) {
	env := envelope{
		ID: e.ID, Type: e.Type, Timestamp: e.Timestamp, Source: e.Source,
		Payload: e.Payload, TraceID: e.TraceID, SpanID: e.SpanID,
		ParentSpanID: e.ParentSpanID, DelegationDepth: e.DelegationDepth,
		ParentTurnID: e.ParentTurnID, DelegationChain: e.DelegationChain,
		Node: e.Node, Emails: e.Emails,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal event envelope: %w", err)
	}
	// RawMessage THROUGHOUT. The merge has to happen in one flat object, so
	// something must hold each field between marshal and marshal — and
	// `any` was silently re-typing every number on the way through, for
	// KNOWN payloads as much as unknown ones, since the envelope and the
	// typed body both went round this same loop on every publish.
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &merged); err != nil {
		return nil, fmt.Errorf("remap event envelope: %w", err)
	}
	// Unknown-type fields first, so a known Data field always wins over a
	// stale copy of itself that rode in as Extra.
	for k, v := range e.Extra {
		if _, reserved := envelopeKeys[k]; !reserved {
			merged[k] = v
		}
	}
	if e.Data != nil {
		body, err := json.Marshal(e.Data)
		if err != nil {
			return nil, fmt.Errorf("marshal event data (%s): %w", e.Type, err)
		}
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, fmt.Errorf("remap event data (%s): %w", e.Type, err)
		}
		for k, v := range fields {
			if _, reserved := envelopeKeys[k]; !reserved {
				merged[k] = v
			}
		}
	}
	return json.Marshal(merged)
}

// UnmarshalJSON reconstructs an event, decoding the typed body when this
// build knows the type and preserving unknown fields in Extra when it does
// not. It never fails on an unknown type — see the package doc.
func (e *Event) UnmarshalJSON(data []byte) error {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("unmarshal event envelope: %w", err)
	}
	e.ID, e.Type, e.Timestamp, e.Source = env.ID, env.Type, env.Timestamp, env.Source
	e.Payload, e.TraceID, e.SpanID = env.Payload, env.TraceID, env.SpanID
	e.ParentSpanID, e.DelegationDepth = env.ParentSpanID, env.DelegationDepth
	e.ParentTurnID, e.DelegationChain = env.ParentTurnID, env.DelegationChain
	e.Node, e.Emails = env.Node, env.Emails

	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &all); err != nil {
		return fmt.Errorf("scan event fields: %w", err)
	}

	if proto, ok := lookup(env.Type); ok {
		body := proto()
		if err := json.Unmarshal(data, body); err != nil {
			// A malformed body must not lose the event: fall through to
			// the envelope-plus-Extra representation, which is exactly
			// how an unknown type is carried.
			e.Data = nil
		} else {
			e.Data = body
		}
	}

	// GATED ON e.Data, not on registration. A registered type whose body
	// failed to decode leaves Data nil on purpose — the fall-through above
	// — and every wire key must then still reach Extra, or the event is
	// silently gutted rather than carried.
	//
	// The field set comes from the REGISTRY, derived once at Register from
	// the struct's own json tags, rather than from re-marshalling the body
	// that was just decoded. Which keys a payload owns is a compile-time
	// property of its type; learning it by re-encoding meant serialising
	// every event's whole body a second time on every decode — tens of
	// kilobytes of prompt text, per event, to compute a constant.
	var known map[string]struct{}
	if e.Data != nil {
		known = fieldsOf(env.Type)
	}
	for k, v := range all {
		if _, reserved := envelopeKeys[k]; reserved {
			continue
		}
		if _, isKnown := known[k]; isKnown {
			continue
		}
		if e.Extra == nil {
			e.Extra = map[string]json.RawMessage{}
		}
		// The BYTES, verbatim. Decoding into `any` here is what turned a
		// 19-digit id into a float64 and re-published it wrong.
		e.Extra[k] = slices.Clone(v)
	}
	return nil
}

// --- registry -------------------------------------------------------------

// entry is what the registry knows about one wire type: how to build its
// body, and which JSON keys that body owns.
//
// The field set is derived ONCE, at registration, because it is a property of
// the Go type rather than of any event. Computing it per decode meant
// re-marshalling a body that had just been decoded, only to read its keys.
type entry struct {
	make   func() Payload
	fields map[string]struct{}
}

var (
	registryMu sync.RWMutex
	registry   = map[string]entry{}
)

// jsonFieldsOf is the set of JSON object keys a payload type marshals to.
//
// Read off the struct tags rather than off an encoded instance, so it is
// complete: an instance with a zero value in an `omitempty` field encodes
// without that key, and a field set learned that way would send the key to
// Extra on every event that happened to leave it empty.
func jsonFieldsOf(t reflect.Type) map[string]struct{} {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fields := map[string]struct{}{}
	if t.Kind() != reflect.Struct {
		return fields
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		// An EMBEDDED struct with no name of its own is flattened into
		// the parent object, so its keys are the parent's too.
		if name == "" && f.Anonymous {
			maps.Copy(fields, jsonFieldsOf(f.Type))
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = struct{}{}
	}
	return fields
}

// fieldsOf is the key set a registered type owns, or nil for an unknown one.
func fieldsOf(t string) map[string]struct{} {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return registry[t].fields
}

// Register associates a wire type string with a constructor for its payload:
// events.Register[TaskAssigned]().
//
// Registration is explicit, with no reflection scan, so the set of types this
// build understands is greppable and a typo is an unknown type.
//
// The type parameter is the VALUE type and the constructor hands back the
// pointer, as in New (PayloadPtr): Register[*TaskAssigned]() would build an
// unusable **TaskAssigned, and fails to compile instead of at decode time.
//
// Panics on a duplicate type string, which would decode events into the wrong
// struct.
func Register[T any, P PayloadPtr[T]]() {
	var zero T
	t := P(&zero).EventType()
	if t == "" {
		panic("events.Register: empty event type")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[t]; dup {
		panic("events.Register: duplicate event type " + t)
	}
	registry[t] = entry{
		make:   func() Payload { return P(new(T)) },
		fields: jsonFieldsOf(reflect.TypeFor[T]()),
	}
}

func lookup(t string) (func() Payload, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	e, ok := registry[t]
	if !ok {
		return nil, false
	}
	return e.make, true
}

// RegisteredTypes returns every event type this build knows, sorted. Used by
// diagnostics and by the test that asserts the registry matches the declared
// event set.
func RegisteredTypes() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return slices.Sorted(maps.Keys(registry))
}

// PayloadFor returns a zero payload of the named type, reporting whether this
// build knows it.
//
// For asking what a type IS rather than what an event holds: which optional
// interfaces it implements, what its zero rendering looks like. A guard that
// every turn-running type can state its ask ([Briefer]) needs exactly this, and
// building it from a hand-kept list of concrete types instead would prove only
// that the list agrees with itself — the failure mode a new wake type
// introduces is being absent from that list, not present and wrong.
func PayloadFor(t string) (Payload, bool) {
	make, ok := lookup(t)
	if !ok {
		return nil, false
	}
	return make(), true
}

// DataAs decodes an event's typed body into *T, reporting whether the event
// actually carries that type. It is the one way callers should reach typed
// fields, so an unknown or mismatched type is a boolean rather than a panic.
func DataAs[T Payload](e *Event) (T, bool) {
	var zero T
	if e == nil || e.Data == nil {
		return zero, false
	}
	v, ok := e.Data.(T)
	if !ok {
		return zero, false
	}
	return v, true
}

// NewTrace mints a fresh trace context.
//
// One definition, in the package that owns the field: two generators disagree
// about a length or case and mint ids a tracer drops. SHAPED, not merely random:
// a 32-hex trace id and 16-hex span id are what a tracer accepts. crypto/rand
// cannot fail on a supported platform (it panics), so there is no error.
//
// One caller: [github.com/crewlet/crewlet/internal/tracing.TraceOf], which falls
// back to this when there is no span. Do not add a second: a root minted outside
// it is an event that has left its turn's trace.
func NewTrace() TraceContext {
	var buf [24]byte
	_, _ = rand.Read(buf[:])
	return TraceContext{
		TraceID: hex.EncodeToString(buf[:16]),
		SpanID:  hex.EncodeToString(buf[16:]),
	}
}

// MaxDiagnosticBytes bounds ONE free-text diagnostic field on an event.
//
// A delivery guarantee for a field whose length is set outside the engine, an
// error string (payloads keep their own shares: internal/agent/runner's
// recordbytes.go). An exhausted provider chain can carry every attempt's body,
// and a decode failure the whole undecodable document.
//
// An event over the queue's
// [github.com/crewlet/crewlet/internal/queue.MaxPayloadBytes] (8 MiB) is
// REFUSED and telemetry publishers just log it, so an unbounded error does not
// arrive shortened, it does not arrive. 64 KiB is two orders past any message
// written to be read and two below the ceiling.
const MaxDiagnosticBytes = 64 << 10

// Diagnostic is a free-text diagnostic as an event holds it: REDACTED, then
// held to [MaxDiagnosticBytes] with the cut marked. Every diagnostic field is
// somebody else's words (an error a provider or a box wrote, a document a
// decode quoted), so each is redacted here, once, and before the cut: a
// credential a cut ran across leaves a head no rule knows ([redact.Prefix]).
//
// The HEAD is kept. A wrapped Go error reads outermost-first, so the head
// names the operation that failed; and in the pathological case this bound
// exists for, a decode failure quoting a document, the head is the message
// and the tail is the document. Never through a rune, which a JSON encoder
// replaces with U+FFFD, nor through a marker the redaction wrote, which read
// in part is the text's own words ([redact.MarkersAround]).
func Diagnostic(text string) string {
	shown, whole := redact.Prefix(text, MaxDiagnosticBytes+redact.LongestMarker())
	if whole <= MaxDiagnosticBytes {
		return shown
	}
	cut := len(textcut.Bytes(shown, MaxDiagnosticBytes))
	if begin, _, inside := redact.MarkersAround(shown, cut); inside {
		cut = begin
	}
	// The marker is this package's own: it names the bound and why the
	// event needed it, rather than [textcut.Ellipsis]'s bare "…".
	return shown[:cut] + "\n…[diagnostic truncated at 64 KiB so the event could be published]"
}
