package search

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// The VECTOR RECORD, and why this domain is shaped nothing like the tracker's.
//
// A compacted, unarbitrated, derived [statelog] domain, DECLARED as such:
//
//   - THE STREAM IS A KEYED TABLE, one message per subject: a write removes an
//     interior sequence and replay steps over it. A gap is coverage, not a fault.
//   - NOTHING ARBITRATES: the fleet's embedding duty is the one writer, so there
//     is no expectation or anchor row; the applier's version guard is the control.
//   - NO OPERATION LEDGER; NOTHING CLAIMS IDENTITY: nodes hold different coverage.
//
// An embedding is a record because it costs a provider call per source and a
// node cannot recompute it: published once, applied N times, the fleet pays once.

// Source is where an embedded document came from.
//
// A NAMED STRING TYPE with a Valid method, so an unknown value off the wire is
// a value rather than a panic — and one that arrives from a newer build is a
// record this build defers rather than one it mis-files.
type Source string

const (
	// SourcePage is a knowledge-base page.
	SourcePage Source = "page"

	// SourceTask is a work item in Worklet.
	SourceTask Source = "task"
)

// Sources is every source this build embeds, for the enum's own validation and
// for the tests that walk them all.
var Sources = []Source{SourcePage, SourceTask}

// Valid reports whether a source off the wire is one this build knows.
func (s Source) Valid() bool { return slices.Contains(Sources, s) }

// Op is what a vector record does.
type Op string

const (
	// OpEmbed writes the vector for a source, replacing whatever was
	// there.
	OpEmbed Op = "embed"

	// OpForget removes it, because the source is gone.
	//
	// A RECORD RATHER THAN AN ABSENCE, and on a compacted stream that is
	// the only shape available: a subject with no message is a subject
	// nothing was ever published on, so a node replaying from the
	// beginning would never learn that a vector was withdrawn. The
	// tombstone leaves with the stream's own age bound, by which time
	// the embed it supersedes has left too.
	OpForget Op = "forget"
)

const (
	// OpCentroids installs the corpus's semantic index — or retires it —
	// on the subject [IndexCentroids]. See [IndexRecord].
	OpCentroids Op = "centroids"

	// OpReassign re-files one batch of the rollout of the index
	// [ReassignRecord.Name] names.
	OpReassign Op = "reassign"

	// OpMeasure records a later measurement of the installed index, and the
	// probe count it chose. See [MeasureRecord].
	OpMeasure Op = "measure"
)

// Ops is every operation this build writes.
var Ops = []Op{OpEmbed, OpForget, OpCentroids, OpReassign, OpMeasure}

// Valid reports whether an operation off the wire is one this build knows.
func (o Op) Valid() bool { return slices.Contains(Ops, o) }

// versionedFields is the vector domain's field table: every operation, subject
// kind and field beside the base format, which a record carrying it names
// ([statelog.RecordFields]). Every member of [Ops], [Sources] and [IndexSource]
// is in the base format.
//
// A NEW OPERATION OR KIND TAKES A ROW naming its VALUE
// ([statelog.VersionedField.Equals]): a key-only row would be named by every
// record. A test holds the table to every member beside the base ones, so a kind
// added without a row fails there, not as a record older builds refuse as a
// writer fault (they must defer it).
var versionedFields = statelog.RecordFields{
	{Name: "ReassignRecord.Name", Path: []string{"reassign", "name"}},
	{Name: "MeasureRecord.Name", Path: []string{"measure", "name"}},
}

// indexOp reports an operation about the index rather than about a document.
func (o Op) indexOp() bool {
	return o == OpCentroids || o == OpReassign || o == OpMeasure
}

// Subject is the object a vector record is about: one source document.
//
// ONE SUBJECT PER SOURCE, which is what makes the compaction do the right
// thing — the stream keeps the newest vector for each document and nothing
// else, which is exactly the state the table holds.
type Subject struct {
	Source Source `json:"source"`
	ID     string `json:"id"`
}

// Validate refuses a subject that cannot address a row THIS BUILD writes.
//
// The SECOND PASS's check, never the envelope's: a kind is a fact about which
// build wrote the record, and the envelope is the half every build must read —
// see [Subject.wellFormed].
func (s Subject) Validate() error {
	if err := s.wellFormed(); err != nil {
		return err
	}
	if !s.Source.Valid() && s.Source != IndexSource {
		return fmt.Errorf("search: %q is not a source this build embeds", s.Source)
	}
	return nil
}

// wellFormed refuses a subject that cannot be a subject on the wire at all, and
// nothing else.
//
// The envelope is the half EVERY build reads ([statelog.Domain]'s deferral
// contract); failing it STOPS the applier, as there is nothing to file the
// record under. Asking whether the kind is one THIS build knows would stop
// every older node on each kind a newer build adds, where [Source] promises
// DEFERRAL. So it checks only a kind and id that are tokens (not empty, not a
// wildcard); the second pass ([Decode]) refuses the rest.
func (s Subject) wellFormed() error {
	if !isToken(string(s.Source)) {
		return fmt.Errorf("search: %q is not a subject kind — it is a subject "+
			"token on the wire, so it can be neither empty nor a wildcard",
			s.Source)
	}
	if !isToken(s.ID) {
		return fmt.Errorf("search: %q is not a source id — it is a subject "+
			"token on the wire, so it can be neither empty nor a wildcard",
			s.ID)
	}
	return nil
}

// isToken reports whether s can be written into a subject: not empty, and
// neither whitespace nor a wildcard anywhere in it.
func isToken(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsAny(s, " \t\n*>")
}

// String renders a subject for a log line and for the wire.
func (s Subject) String() string { return string(s.Source) + "." + s.ID }

// ScopePath is the one path a vector record's apply touches.
//
// DERIVED FROM THE CONTAINER AND THE SUBJECT, and carried on the wire rather
// than recomputed by a reader: a build that cannot decode the payload still
// has to know what this record makes stale, and a scope a reader derives is a
// scope that narrows the moment a newer build widens one.
//
// The alphabet is three levels — the domain, the container, the document — so
// a read scoped to one container is covered by the framework's own containment
// walk with no vector-shaped rule inside it.
func ScopePath(container string, subject Subject) string {
	container = strings.TrimSpace(container)
	if container == "" {
		container = UnfiledContainer
	}
	return strings.Join([]string{ScopeRoot, container, subject.String()},
		statelog.ScopeSeparator)
}

const (
	// ScopeRoot is the domain's own level, so a scope naming it covers
	// every document in the company.
	ScopeRoot = "v"

	// UnfiledContainer is the container a source with none is filed under.
	//
	// A CONCRETE LEVEL rather than an empty one: an empty segment would
	// collapse `v//<doc>` to a path whose parent is the domain root, so a
	// read scoped to one container would be blocked by a deferral on a
	// document filed nowhere near it.
	UnfiledContainer = "_"
)

// RecordEnvelope is the half EVERY build can read, for ever.
//
// Its EIGHT keys are reserved at the top level of the format for its life: a
// later build may add fields beside them and may never repurpose one. Every
// branch that makes an un-decodable record survivable turns on one of them.
type RecordEnvelope struct {
	// Needs names the versioned fields the record carries, stated by the
	// encoder; none for the base format.
	Needs []string `json:"needs,omitempty"`

	// OpID is the publisher's own idempotency key and the Nats-Msg-Id.
	//
	// Carried although this domain keeps NO operation ledger: the broker's
	// duplicate window still collapses a retry, which saves the round trip
	// on the one path that retries constantly — a duty re-running a batch
	// it could not confirm.
	OpID string `json:"op_id,omitempty"`

	// Subject is the source document this record is about.
	Subject Subject `json:"subject"`

	// Op is what the record does.
	Op Op `json:"op"`

	// CreatedAt is the writer's own clock. Reported, never ordered on.
	CreatedAt time.Time `json:"created_at,omitzero"`

	// Gen is the generation the writer published in, so a record from a
	// previous one is comparable and safely stale.
	Gen uint32 `json:"gen,omitempty"`

	// Writer is the publishing node.
	Writer string `json:"writer,omitempty"`

	// Scope is every object this record's apply may write — one path, and
	// carried rather than derived so a newer build's wider scope is
	// readable by this one.
	Scope statelog.ScopeSet `json:"scope"`
}

// VectorRecord is one committed vector mutation.
type VectorRecord struct {
	RecordEnvelope

	// Container is where the source is filed, denormalised onto the row
	// because every scoped search filters on it and the source table lives
	// in the other estate.
	Container string `json:"container,omitempty"`

	// Model and Dim are the embedding space. BOTH, because a model change
	// at the SAME width leaves two incompatible spaces in one candidate
	// pool with nothing able to exclude either half.
	Model string `json:"model,omitempty"`
	Dim   int    `json:"dim,omitempty"`

	// SourceRev is the source version this vector was computed from, so
	// the duty knows a row is stale without re-embedding it.
	SourceRev uint64 `json:"source_rev,omitempty"`

	// TextSHA is the digest of the exact text that was embedded — the bytes
	// the provider received. A source rewritten into the same words — a
	// re-file, a label, a parent move — is what this stops the duty paying
	// for: its stored vector is republished rather than computed again
	// ([Embedder.restamp]).
	TextSHA string `json:"text_sha,omitempty"`

	// Title is the source's title as it stood when this vector was
	// computed or restamped — the first thing its text embeds — which is
	// how the duty notices a page renamed or retitled without a save
	// ([PageCorpus]): nothing else a page carries moves when only its title
	// does, short of the log version every comment moves too.
	Title string `json:"title,omitempty"`

	// Embedding is the vector as PACKED LITTLE-ENDIAN FLOAT32, which is
	// byte-for-byte what the column holds and what `vector1bit(?)`
	// consumes.
	//
	// NOT A JSON ARRAY OF NUMBERS. The packed form is 12 KiB at 3 072
	// dimensions and base64 makes it 16 KiB; a decimal array of the same
	// vector is around 30 KiB and has to be re-parsed and re-packed by
	// every node that applies it, to a value that must be bit-identical on
	// all of them.
	Embedding []byte `json:"embedding,omitempty"`

	// Index is what an [OpCentroids] record carries, with Model and Dim
	// above naming the embedding space the index was trained in.
	Index *IndexRecord `json:"index,omitempty"`

	// Reassign is what an [OpReassign] record carries.
	Reassign *ReassignRecord `json:"reassign,omitempty"`

	// Measure is what an [OpMeasure] record carries.
	Measure *MeasureRecord `json:"measure,omitempty"`

	// Extra carries fields a newer build wrote, so a record round-trips
	// losslessly through a node that cannot interpret them.
	Extra map[string]json.RawMessage `json:"-"`
}

// knownKeys are the top-level keys this build writes, so Extra holds exactly
// what it does not.
//
// LISTED RATHER THAN REFLECTED, because the list is the format's own reserved
// set: a key added to the struct and not here would be carried in Extra as
// well as in its field, and re-encoded twice.
var knownKeys = []string{
	"needs", "op_id", "subject", "op", "created_at", "gen", "writer", "scope",
	"container", "model", "dim", "source_rev", "text_sha", "title", "embedding",
	"index", "reassign", "measure",
}

// DecodeEnvelope is the FIRST pass, and it never fails on a field this
// build does not read.
func DecodeEnvelope(payload []byte) (RecordEnvelope, error) {
	var env RecordEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return RecordEnvelope{}, fmt.Errorf("search: decode the vector record "+
			"envelope: %w", err)
	}
	// WELL-FORMED, NOT KNOWN: see [Subject.wellFormed] for why a kind this
	// build has never heard of is an envelope rather than a stop.
	if err := env.Subject.wellFormed(); err != nil {
		return RecordEnvelope{}, err
	}
	if env.Scope.Empty() {
		return RecordEnvelope{}, fmt.Errorf("search: the vector record on %s "+
			"declares no scope — an empty scope says the record makes nothing "+
			"stale, which is the one claim a record a build cannot read may "+
			"not make", env.Subject)
	}
	return env, nil
}

// Decode is the SECOND pass, and refuses a record needing a field this build
// does not read ([statelog.UnreadError]).
//
// It returns the envelope alongside the error whenever the envelope itself
// decoded, because that is precisely the case the applier retains.
func Decode(payload []byte) (VectorRecord, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return VectorRecord{}, err
	}
	if unread := versionedFields.Unread(env.Needs); len(unread) > 0 {
		return VectorRecord{RecordEnvelope: env}, &statelog.UnreadError{
			Domain: "search", Subject: env.Subject.String(), Fields: unread,
		}
	}
	// A KIND THIS BUILD DOES NOT WRITE, IN A RECORD NAMING NO FIELD FOR IT, is a
	// writer fault rather than a newer build: a build that adds a kind names its
	// row in [versionedFields], which is the branch above.
	if err := env.Subject.Validate(); err != nil {
		return VectorRecord{RecordEnvelope: env}, fmt.Errorf("search: the "+
			"record names a subject this build does not write, and no field for it "+
			"this build does not read: %w", err)
	}
	var rec VectorRecord
	if err := json.Unmarshal(payload, &rec); err != nil {
		return VectorRecord{RecordEnvelope: env}, fmt.Errorf("search: decode "+
			"the vector record on %s: %w", env.Subject, err)
	}
	if err := rec.validate(); err != nil {
		return VectorRecord{RecordEnvelope: env}, err
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(payload, &extra); err == nil {
		for _, known := range knownKeys {
			delete(extra, known)
		}
		if len(extra) > 0 {
			rec.Extra = extra
		}
	}
	return rec, nil
}

// Encode writes a record, carrying back whatever a newer build wrote, and states
// the versioned fields it needs ([statelog.RecordFields.Stamp]) from the bytes it
// is about to publish, so what it states cannot drift from what it carries. A
// writer leaves Needs unset; one already stated is kept, as a relay keeps its
// writer's.
func (r VectorRecord) Encode() ([]byte, error) {
	if err := r.Subject.Validate(); err != nil {
		return nil, err
	}
	if !r.Op.Valid() {
		return nil, fmt.Errorf("search: op %q is not one this build writes", r.Op)
	}
	if r.Scope.Empty() {
		r.Scope = statelog.ScopeSet{Paths: []string{r.scopePath()}}
	}
	if len(versionedFields.Unread(r.Needs)) == 0 {
		// A RECORD THIS BUILD READS WHOLE IS HELD TO WHAT THIS BUILD WOULD
		// APPLY; one needing a field it does not read is a newer build's,
		// relayed or fabricated by a test, and this build has no rule for it.
		if err := r.validate(); err != nil {
			return nil, err
		}
	}
	body, err := r.marshal()
	if err != nil {
		return nil, err
	}
	// NO RECORD OF THIS DOMAIN is one every build must read: it has no gate.
	needs, err := versionedFields.Stamp(string(r.Op), body, r.Needs, false)
	if err != nil {
		return nil, fmt.Errorf("search: stamp the vector record on %s: %w", r.Subject, err)
	}
	if slices.Equal(needs, r.Needs) {
		return body, nil
	}
	r.Needs = needs
	return r.marshal()
}

// marshal renders the record with whatever a newer build wrote carried back.
func (r VectorRecord) marshal() ([]byte, error) {
	body, err := json.Marshal(r)
	if err != nil || len(r.Extra) == 0 {
		return body, err
	}
	// A RECORD FROM A NEWER BUILD RE-ENCODES WITH ITS UNKNOWN FIELDS, so a
	// relayed record loses nothing its writer wrote. The map path is taken
	// only when there is something to add, so a record this build wrote is
	// the struct's own bytes.
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(body, &merged); err != nil {
		return nil, fmt.Errorf("search: re-encode a vector record carrying %d "+
			"field(s) this build does not know: %w", len(r.Extra), err)
	}
	for key, value := range r.Extra {
		if _, taken := merged[key]; !taken {
			merged[key] = value
		}
	}
	return json.Marshal(merged)
}

// validate refuses a record this build would not apply, by its operation.
//
// ONE RULE FOR BOTH DIRECTIONS: [VectorRecord.Encode] refuses to write what
// [Decode] would refuse to read, so a record this build publishes is one every
// peer reading its fields applies.
func (r VectorRecord) validate() error {
	if r.Op.indexOp() != (r.Subject.Source == IndexSource) {
		return fmt.Errorf("search: op %s on subject %s — a document's op on the "+
			"index's subject, or the reverse, files a row under the wrong key",
			r.Op, r.Subject)
	}
	switch r.Op {
	case OpEmbed:
		if len(r.Embedding) == 0 || r.Model == "" || r.Dim <= 0 {
			return fmt.Errorf("search: an embed record for %s carries no "+
				"vector, model or width — all three are the candidate pool's "+
				"own predicate, and a row missing any of them can never be "+
				"scanned or excluded", r.Subject)
		}
		if want := 4 * r.Dim; len(r.Embedding) != want {
			return fmt.Errorf("search: the embed record for %s says %d "+
				"dimensions and carries %d bytes, not %d — vector_distance_cos "+
				"over mismatched lengths is undefined and fails the whole "+
				"statement", r.Subject, r.Dim, len(r.Embedding), want)
		}
	case OpCentroids:
		if r.Subject != IndexCentroids {
			return fmt.Errorf("search: a centroids record on %s — the index has "+
				"one subject, %s, so the compaction keeps exactly the current one",
				r.Subject, IndexCentroids)
		}
		if r.Index == nil {
			return fmt.Errorf("search: a centroids record carries no index")
		}
		return r.Index.validate(r.Model, r.Dim)
	case OpReassign:
		if r.Reassign == nil {
			return fmt.Errorf("search: a reassign record on %s carries no batch",
				r.Subject)
		}
		return r.Reassign.validate(r.Subject)
	case OpMeasure:
		if r.Measure == nil {
			return fmt.Errorf("search: a measure record on %s carries no "+
				"measurement", r.Subject)
		}
		return r.Measure.validate(r.Subject)
	}
	return nil
}

// scopePath is the one path a record's apply touches, by its kind.
func (r VectorRecord) scopePath() string {
	if r.Subject.Source == IndexSource {
		return IndexScopePath(r.Subject)
	}
	return ScopePath(r.Container, r.Subject)
}
