package doclet

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// versionedFields is every field a pages record has gained since the base
// format, which is every one this build reads: a record names the ones it
// carries ([Encode]), and one naming a field missing here is RETAINED, not
// skipped (the deferral contract in [statelog]).
//
// A new field on a record, payload or document is a row here and a statelogtest
// candidate carrying it ([statelog.VersionedField]). Unreleased is no
// exemption: two builds of one rolling upgrade still disagree about the field.
var versionedFields = statelog.RecordFields{
	{Name: "MutationRecord.ActorApps", Path: []string{"actor_apps"}},
	{Name: "Notify.Asks", Path: []string{"notify", "asks"}},
	{Name: "Notify.Awaiting", Path: []string{"notify", "awaiting"}},
	{Name: "CommentPatch.Asks", Path: []string{"mutation", "comment", "asks"}},
	{Name: "CommentPatch.Closes", Path: []string{"mutation", "comment", "closes"}},
	{Name: "MutationRecord.WorkingFor", Path: []string{"working_for"}},
	{Name: "WorkingFor.Grants", Path: []string{"working_for", "grants"}},
	{Name: "WorkingFor.WordsOf", Path: []string{"working_for", "words_of"}},
	{Name: "Page.TitleFromOutside", Path: []string{"mutation", "title_from_outside"}},
	{Name: "Notify.TitleFromOutside", Path: []string{"notify", "title_from_outside"}},
	statelog.GatesField(string(OpGeneration)),
	statelog.RowsField(string(OpGeneration)),
}

// OpKind is what a record does.
type OpKind string

const (
	// OpCreate makes a page. Its subject is the TITLE, not the page: the
	// address is what two writers contend for.
	OpCreate OpKind = "create"

	// OpPatch changes a page head — its body, its labels, its watchers, a
	// comment on it — or a container's settings.
	OpPatch OpKind = "patch"

	// OpRename moves a page to a new address. Its subject is the NEW
	// title, create-only, and its scope names the old one too.
	OpRename OpKind = "rename"

	// OpRetitle changes a page's DISPLAYED title while its ADDRESS stays
	// where it is — a capitalisation or a spacing change, which
	// [NormalizeTitle] folds away.
	//
	// ITS SUBJECT IS THE PAGE, not the title, and that is the whole reason
	// it is a second op rather than a rename with a narrower payload: the
	// address it would arbitrate on is the one this page already holds, so
	// a create-only append there loses to its own claim, and the only row
	// it writes is the head. The dispatch is on (kind, op) together, so
	// (page, retitle) and (title, rename) can never be confused for one
	// another by an applier or by an operator reading the log.
	OpRetitle OpKind = "retitle"

	// OpTombstone trashes a page: it moves the head's status and stamps
	// when, and it removes no row — which is what makes it reversible and
	// what keeps the title claim held, so nobody takes the name of a page
	// somebody may put back.
	OpTombstone OpKind = "tombstone"

	// OpRestore takes a trashed page back, clearing the stamp OpTombstone
	// set. The pair is TWO OPS rather than one carrying a direction,
	// because the op is both what the applier dispatches on and what an
	// operator reads in the log — one op would leave the effect and the
	// audit line to be reconstructed from a field inside the payload.
	OpRestore OpKind = "restore"

	// OpPurge removes a page permanently, and INSTALLS A GATE by its op
	// rather than by its kind: its subject is an ordinary page.
	OpPurge OpKind = "purge"

	// OpEviction is a node's eviction from this log, or its readmission.
	OpEviction OpKind = "eviction"

	// OpGeneration is a reanchor's record.
	OpGeneration OpKind = "generation"

	// OpBarrier is the read index's payload-free append.
	OpBarrier OpKind = "barrier"

	// OpTrimmed is the trim's payload-free record that removes the anchors
	// below a floor (ADR-0080).
	OpTrimmed OpKind = "trimmed"
)

// OpKinds are the eleven, in the order they are documented.
var OpKinds = []OpKind{
	OpCreate, OpPatch, OpRename, OpRetitle, OpTombstone, OpRestore, OpPurge,
	OpEviction, OpGeneration, OpBarrier, OpTrimmed,
}

// Valid reports whether an op off the wire is one this build knows.
func (o OpKind) Valid() bool { return slices.Contains(OpKinds, o) }

// RecordEnvelope decodes WHATEVER THE RECORD NEEDS, before that is asked.
//
// Its EIGHT keys are RESERVED at the top level of the format for its life: a
// later build may add fields beside them and may never repurpose one. It is
// the same split the event envelope makes between a known header and an opaque
// body, for the same reason — a rolling upgrade puts a record this build
// cannot read on the wire, and dropping it would make every upgrade an outage.
type RecordEnvelope struct {
	// Needs names the versioned fields the record carries, stated by the
	// encoder; none for the base format.
	Needs []string `json:"needs,omitempty"`

	// OpID is an operation id in the state log's grammar
	// ([statelog.NewOpID]) — a uuid7 carrying the instant it was minted,
	// and an optional name after it: the idempotency key, the Nats-Msg-Id,
	// and the ops table's key. EMPTY on a barrier, deliberately — an op id is what
	// invites a message id, and a duplicate ack is served out of the
	// dedupe window with no quorum round trip at all, which is the one
	// thing a read barrier must never be.
	OpID string `json:"op_id,omitempty"`

	// Subject is the object this record mutates, and the unit the broker
	// arbitrates it on.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op OpKind `json:"op"`

	// CreatedAt is THE AUTHORED INSTANT, the writer's own clock. It rides
	// the record so an operator reading the log can see when a write was
	// decided, and it is NEVER ORDERED ON and never written to a row: every
	// instant this domain stores is the broker's, which is what makes one
	// node's copy of a page byte-identical to another's. Empty on a
	// barrier, because nothing renders one.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation. It is what makes an object's version a pure
	// function of the record — (Gen << 40) | the broker's own sequence —
	// so the applier needs no table lookup, no config read and no clock.
	// Present on a barrier too, because a barrier from a previous
	// generation must be refusable.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node's id, read by the eviction gate —
	// which runs before any kind rule, on a node that may not be able to
	// decode the payload at all. Empty on a barrier, which writes no rows
	// for a gate to drop.
	Writer string `json:"writer,omitempty"`

	// Scope is the complete set of objects this record's apply may write.
	Scope ScopeSet `json:"scope"`
}

// InstallsGate reports whether this record installs an apply gate.
//
// ANSWERED FROM THE ENVELOPE ALONE, because it must be answerable by a node
// that cannot decode the payload: it is what turns a record it cannot read into
// a STOP rather than a deferral.
//
// TWO CONDITIONS, NOT ONE. An eviction is a gate by its KIND; a purge is a
// gate by its OP, on an ordinary page subject. Reading only the kind would let
// a purge this build cannot decode be deferred — and a deferred purge is a
// node that goes on serving a page every other node has removed, with no
// inverse that repairs it.
func (e RecordEnvelope) InstallsGate() bool {
	return e.Subject.Kind.InstallsGate() || e.Op == OpPurge
}

// readByEveryBuild reports a record every build there will ever be must read:
// a gate ([RecordEnvelope.InstallsGate]), the read index's barrier, the trim's
// trimmed record, and a reanchor's generation.
//
// None may carry a versioned field, and [Encode] refuses one that does, because
// of what an older node does with a record it cannot read. A deferred gate
// leaves its gate table empty while the node applies every record the gate
// should drop, with no inverse to repair it; a retained barrier is one more
// deferral row for every linearizable read; a retained trimmed record keeps
// every anchor it names; a retained generation is a transition never made.
func (e RecordEnvelope) readByEveryBuild() bool {
	return e.InstallsGate() || e.Op == OpBarrier || e.Op == OpTrimmed || e.Op == OpGeneration
}

// MutationRecord is one committed mutation: the envelope plus everything a
// build may read of it.
type MutationRecord struct {
	RecordEnvelope

	// Expect is the version this mutation was decided against. PROVENANCE
	// ONLY — the broker is what enforced it, and nothing reads this to
	// decide anything.
	Expect uint64 `json:"expect,omitempty"`

	// Mutation is the typed payload for (Subject.Kind, Op), left as OPAQUE
	// BYTES when the record needs a field this build does not read.
	Mutation json.RawMessage `json:"mutation,omitempty"`

	Actor      string     `json:"actor,omitempty"`
	ActorKind  AuthorKind `json:"actor_kind,omitempty"`
	OperatorID string     `json:"operator_id,omitempty"`
	TurnID     string     `json:"turn_id,omitempty"`
	Chain      []string   `json:"chain,omitempty"`

	// ActorApps are the apps the credential behind an [AuthorOperator]
	// record that wakes somebody used when the node that took the write
	// resolved it (iam.ActorApps), and absent on every other record — one
	// that wakes nobody included, a gate among them. NOT APPLIED to any
	// row: the change feed reads it, and a turn the record wakes uses no app
	// outside it (ADR-0109, notify.FirstPartyWriter). An older
	// build retains a record carrying it rather than waking a seat for a
	// credential it would read as a stranger.
	ActorApps []iam.Grant `json:"actor_apps,omitempty"`

	// WorkingFor is whom an [AuthorAgent] record that may wake an agent was
	// written for (ADR-0109): whoever the turn that wrote it worked for,
	// composed from that turn's own bound ceiling, on a record whose Notify
	// proves an agent other than the writer may wake ([Actor.recordedFor]),
	// and absent on every other record: an agent's write made for nobody
	// else, every other author's, and one no agent wakes for (a gate among
	// them). NOT APPLIED to any row:
	// the change feed reads it, and the turn the record wakes works for them
	// (notify.FirstPartyWriter), never for the writing seat, which holds every
	// app. An older build retains a record carrying it rather than
	// waking a seat for the writing agent.
	WorkingFor *types.WorkingFor `json:"working_for,omitempty"`

	// Notify is the routing snapshot, and NIL is what "wakes nobody" means.
	//
	// A nil pointer rather than a quiet flag, so the wake filter asks about
	// the record's own shape, not a boolean a writer can forget to set. A
	// quiet commit is a full record, arbitrated and written to history like
	// a loud one.
	//
	// A COMMENT DOES NOT SUBSCRIBE ITS COMMENTER, unlike the tracker's
	// participants rule: a page a hundred people remarked on would otherwise
	// wake a hundred seats when somebody fixes a heading.
	Notify *Notify `json:"notify,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// What is NOT in the envelope, deliberately: the BROKER'S instant.
//
// The effective instant every duration is measured against derives from the
// broker's own store timestamp, which the replication loop stamps onto the
// record before calling the applier. A writer must not be able to author it,
// and a field a writer could set is a field a writer could lie about — so it
// reaches the applier as an argument rather than as a key in the format.
// Stated here so nobody "completes" the envelope by adding it.

// Notify is the routing snapshot a wake is derived from, copied at write time
// so the node that wins a feed message routes without reading anything.
//
// EVERYTHING A NOTIFICATION IS BUILT FROM IS HERE, and that is the contract
// rather than a convenience: the feed relays the RECORD, and the node that
// wins that message may be one whose applier has not reached the change — so a
// parser that read a page row instead would route from a stale head, or block
// the feed until it had caught up.
type Notify struct {
	// Kind is what happened, in the vocabulary a card renders.
	Kind ChangeKind `json:"kind"`

	// PageID is the page the change is about.
	//
	// ON THE NOTIFICATION rather than taken from the subject, because half
	// the records that wake somebody do not have it there: a create and an
	// address-moving rename arbitrate on the TITLE, and their page id is
	// inside a payload whose shape a parser would otherwise have to decode
	// per op. A wake with no page id reaches nobody at all — there is
	// nothing for a recipient to open.
	PageID string `json:"page_id,omitempty"`

	// Version is the page's own edit number at the moment of the change,
	// which is what a rendered wake says about it ("version 7") and what
	// its reader passes to `save_page` as `base_version`.
	Version int `json:"version,omitempty"`

	// Recipients is the watcher set MINUS the muted, computed once at
	// write time so the feed never has to subtract and can never forget
	// to.
	Recipients []string `json:"recipients,omitempty"`

	// Mentions are the handles a body named, which are woken whether or
	// not they watch.
	Mentions []string `json:"mentions,omitempty"`

	// Asks is an agent's statement, on every comment it writes, of whether
	// the comment asks; false wakes no agent but Awaiting (ADR-0113). Nil
	// on a person's and an older build's, which route as they always did.
	Asks *bool `json:"asks,omitempty"`

	// Awaiting are the agents that asked something in a reply's thread,
	// woken by any reply there by somebody else (ADR-0113).
	Awaiting []string `json:"awaiting,omitempty"`

	// Excerpt is at most [MaxExcerpt] bytes of what a card should show.
	Excerpt string `json:"excerpt,omitempty"`

	// Container and Title are the page's address at the moment of the
	// change, so a wake reads without a lookup.
	Container string `json:"container,omitempty"`
	Title     string `json:"title,omitempty"`

	// TitleFromOutside is [Page.TitleFromOutside] of that title
	// ([types.ExternalNotification.SubjectFromOutside]).
	TitleFromOutside bool `json:"title_from_outside,omitempty"`
}

// DecodeEnvelope is the FIRST pass, and it never fails on what a record needs.
//
// Every branch that makes an un-decodable record survivable turns on something
// here: the subject it is filed under, the scope a writer probes for, the kind
// a gate reads, and the needs that decide whether there is a second pass at
// all.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("doclet: decode the record "+
			"envelope: %w", err)
	}
	if err := env.Subject.Validate(); err != nil {
		return RecordEnvelope{}, err
	}
	return env, nil
}

// Decode is the SECOND pass, and it refuses a record needing a field this build
// does not read ([statelog.UnreadError]).
//
// It returns the envelope alongside the error whenever the envelope itself
// decoded, because that is precisely the case the applier retains: the caller
// needs the subject, the scope and the kind of a record it cannot read.
func Decode(payload []byte) (MutationRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return MutationRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return MutationRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "doclet", Subject: env.Subject.String(), Fields: unread,
		}
	}
	var rec MutationRecord
	extra, err := jsoncarry.Decode(payload, &rec, recordFields)
	if err != nil {
		return MutationRecord{RecordEnvelope: env}, fmt.Errorf("doclet: decode "+
			"the record on %s: %w", env.Subject, err)
	}
	rec.Extra = extra
	return rec, nil
}

// Encode renders a record, carrying back whatever a newer build wrote, and
// states the versioned fields it needs ([statelog.RecordFields.Stamp]).
//
// LOSSLESS: a node republishing a half-understood record (the reanchor path)
// must not strip the half it did not read. It shares [jsoncarry.Encode] with
// every document shape, not a second merge: a carried field LOSES to a known
// one, and two copies of that rule let a stale one win.
//
// A WRITER LEAVES Needs UNSET; one already stated is kept, as a relay keeps its
// writer's. A [RecordEnvelope.readByEveryBuild] record is refused any versioned
// field.
func Encode(rec MutationRecord) ([]byte, error) { return encodeWith(rec, versionedFields) }

// encodeWith is [Encode] under a named field table — the seam the stamping
// rule is tested through, since a stand-in table can name a field on any op
// while the production table names only the fields records actually gained.
func encodeWith(rec MutationRecord, fields statelog.RecordFields) ([]byte, error) {
	data, err := jsoncarry.Encode(rec, rec.Extra)
	if err != nil {
		return nil, fmt.Errorf("doclet: encode the record on %s: %w", rec.Subject, err)
	}
	needs, err := fields.Stamp(string(rec.Op), data, rec.Needs, rec.readByEveryBuild())
	if err != nil {
		return nil, fmt.Errorf("doclet: stamp the record on %s: %w", rec.Subject, err)
	}
	if slices.Equal(needs, rec.Needs) {
		return data, nil
	}
	rec.Needs = needs
	if data, err = jsoncarry.Encode(rec, rec.Extra); err != nil {
		return nil, fmt.Errorf("doclet: encode the record on %s: %w", rec.Subject, err)
	}
	return data, nil
}

// recordFields is every top-level name this build writes.
//
// READ OFF THE STRUCT'S OWN TAGS ([jsoncarry.Names]) rather than typed again:
// a name missing here is decoded into the struct AND carried as unknown — so
// the next encode writes the stale carried copy back over what the caller set
// — and a list kept by hand beside a zero value's marshalling is what missed
// the omitempty ones, which a zero value does not marshal.
var recordFields = jsoncarry.Names(MutationRecord{})
