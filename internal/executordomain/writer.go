package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// THE EXECUTOR WRITE PATH: one record per begin, capture, end or delete,
// published to the subject of the conversation (or the seat) it contends for,
// decided inside one snapshot of this node's own rows. Every write is the
// engine's own record of what its runs did, under an operation id DERIVED PER
// EXECUTION ([BeginOpID], [CaptureOpID], [EndOpID], [SeatDeleteOpID], the
// trash reaper's slot), never from the work key, which would answer a re-run's
// capture from the ledger as the first run's. Each is minted at an instant the
// ledger still vouches for (statelog.MintAt): one past statelog.MintHorizon is
// `unknown` on every node for good, never published. A write answers its whole
// [statelog.Result], never a bare position, which cannot tell `applied` and
// `pending` from `unknown`; a capture or begin reads its row back, since the
// apply may refuse what the decide allowed.

// Call is one write's caller: who is writing and under which operation.
type Call struct {
	// By is the author as iam.ActorFor records a principal: the engine, as
	// `system`, for the record of its own runs; the person, for a change a
	// person asked of a seat's state, which the engine writes for them
	// through a port (ADR-0073's amendment).
	By iam.Actor

	// OpID is the operation the record is published under, held to the
	// state log's grammar (statelog.CheckCallerOpID).
	OpID string
}

// validate refuses a call the records could not name.
func (c Call) validate() error {
	switch {
	case strings.TrimSpace(c.By.Name) == "":
		return invalid("the call names no actor: every record names who wrote it")
	case !c.By.Kind.Valid():
		return invalid("actor kind %q is not one of %s", c.By.Kind, words.Or(iam.ActorKinds))
	}
	if err := statelog.CheckCallerOpID(c.OpID); err != nil {
		return fmt.Errorf("%w: the operation id %w", ErrInvalid, err)
	}
	return nil
}

// CaptureOpID is the operation a capture is published under: the seat, the
// turn, the launch and the capture's ordinal within it, so a capture's retries
// share one and the launch's next capture gets another.
//
// minted is the turn's mint instant, as for every id a turn derives
// (statelog.MintAt: its work's start, or its rebase recorded in coord.Rebases).
// NEVER THE LAUNCH'S START: a launch parked on a person's answer can capture a
// month later, past statelog.MintHorizon, where the id is `unknown` and never
// published.
func CaptureOpID(minted time.Time, handle, turn, launch string, captureSeq int64) string {
	return statelog.DeriveOpID(minted, "executor-capture", "crewlet.executor",
		handle, turn, launch, fmt.Sprint(captureSeq))
}

// BeginOpID is the operation a turn's begin is published under: the seat and
// the turn, minted as for [CaptureOpID]. A turn begins once, however often its
// first launch asks.
func BeginOpID(minted time.Time, handle, turn string) string {
	return statelog.DeriveOpID(minted, "executor-begin", "crewlet.executor", handle, turn)
}

// EndOpID is the operation a turn's end is published under: the seat and the
// turn, minted as for [CaptureOpID]. A turn ends once, however many paths try
// to say so.
func EndOpID(minted time.Time, handle, turn string) string {
	return statelog.DeriveOpID(minted, "executor-end", "crewlet.executor", handle, turn)
}

// SeatDeleteOpID is the operation a removed seat's rows are deleted under: the
// seat, at the instant the retirement removing it was marked.
//
// NEVER THE INSTANT THE ABSENCE WAS FIRST SEEN: a retirement can run a month
// late (a node still holding the seat, runs not yet endable, no duty holder),
// past statelog.MintHorizon, where the id is `unknown` and the retirement fails
// on every tick. Each attempt is marked anew, so a retried retirement publishes
// again under a new operation, which applies idempotently ([SeatDelete]); one
// attempt's own retries share one.
func SeatDeleteOpID(retiring time.Time, handle string) string {
	return statelog.DeriveOpID(retiring, "executor-seat-delete", "crewlet.executor",
		handle, retiring.UTC().Format(time.RFC3339Nano))
}

// WriterDeps is what a writer is built from.
type WriterDeps struct {
	// Publisher is the domain's write authority, and DB the replicated
	// estate its decisions read.
	Publisher *statelog.Publisher
	DB        store.ReplicatedReader

	// Now is the clock a capture's object age is judged on and a record's
	// authored instant is read off; nil is the wall clock in UTC. No row
	// stores it.
	Now func() time.Time

	// Formats is every format a seat's harness file may be kept in, by name
	// ([executorkeep.Format]); nil is [executorkeep.BuiltinFormats].
	Formats executorkeep.Formats

	// Objects keeps a harness file past its record's room, and reads one
	// back for a merge. Nil is a node running no object store, whose harness
	// writes are refused ([ErrNoObjects]); every other write is not.
	Objects HarnessObjects
}

// Writer is the executor write path.
type Writer struct {
	publisher *statelog.Publisher
	db        store.ReplicatedReader
	objects   HarnessObjects
	harnessPlans
}

// NewWriter builds the write path.
func NewWriter(deps WriterDeps) (*Writer, error) {
	switch {
	case deps.Publisher == nil:
		return nil, errors.New("executordomain: a write authority is required: every " +
			"write is a record on the executor log")
	case deps.DB.IsZero():
		return nil, errors.New("executordomain: the replicated estate is required: " +
			"a write decides from this node's own applied rows")
	}
	w := &Writer{publisher: deps.Publisher, db: deps.DB, objects: deps.Objects,
		harnessPlans: harnessPlans{now: deps.Now, formats: deps.Formats}}
	if w.formats == nil {
		w.formats = executorkeep.BuiltinFormats()
	}
	for name, f := range w.formats {
		if f == nil || f.Name() != name || name == "" || len(name) > executorkeep.FormatNameMaxBytes {
			return nil, fmt.Errorf("executordomain: harness file format %q must be keyed by its own "+
				"name, at most %d bytes", name, executorkeep.FormatNameMaxBytes)
		}
	}
	if w.now == nil {
		w.now = func() time.Time { return time.Now().UTC() }
	}
	return w, nil
}

// decision encodes one record inside the snapshot's own transaction, stamped
// with the framework's writer and generation.
func decision(stamp statelog.Stamp, by iam.Actor, subject Subject, op OpKind,
	scope ScopeSet, opID string, payload any, at time.Time) (statelog.Decision, error) {

	if err := subject.writable(); err != nil {
		return statelog.Decision{}, err
	}
	if err := scope.Validate(); err != nil {
		return statelog.Decision{}, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return statelog.Decision{}, fmt.Errorf("executordomain: encode the %s payload "+
			"for %s: %w", op, subject, err)
	}
	encoded, err := Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			OpID: opID, Subject: subject, Op: op, CreatedAt: at,
			Gen: stamp.Gen, Writer: stamp.Writer, Scope: scope,
		},
		Mutation: body, Actor: by.Name, ActorKind: by.Kind, OperatorID: by.OperatorID,
	})
	if err != nil {
		return statelog.Decision{}, err
	}
	return statelog.Decision{Payload: encoded}, nil
}

// publish appends one write, translating the framework's answer to exhausted
// rounds into this package's.
func publish(ctx context.Context, publisher *statelog.Publisher,
	req statelog.Request) (statelog.Result, error) {

	res, err := publisher.Publish(ctx, req)
	if errors.Is(err, statelog.ErrConflict) {
		return res, fmt.Errorf("%w: %s: %w", ErrConflict, req.Subject, err)
	}
	return res, err
}

// request is one write's framework request on subject, its scope resolved.
func request(subject Subject, scope ScopeSet, opID string,
	decide func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error)) statelog.Request {

	return statelog.Request{
		Subject: subject.framework(), Scope: scope.Resolve(subject), OpID: opID,
		Pattern: statelog.PatternArbitrated, Decide: decide,
	}
}

// ---- capture ------------------------------------------------------------ //

// NewCapture is one capture of a live turn's session: its object already
// uploaded and sealed ([SessionStore.Put]), and everything the next launch
// needs to restore it.
type NewCapture struct {
	Handle          string
	Turn            string
	ConversationKey string
	WorkKey         string

	Harness        string
	HarnessVersion string
	SessionID      string

	// Entry is the providers.llm entry the session ran under ([Capture.Entry]),
	// "" where its launch recorded none.
	Entry string

	// Object is the sealed object, ContentKey the keyring key that sealed
	// it, and ArchiveFormat the layout of the archive inside.
	Object        objstore.Object
	ContentKey    string
	ArchiveFormat int

	// Media is every media object the session's frames name ([Capture.Media]):
	// none for a session kept whole. ArchiveBytes is the archive they restore
	// to, every member at each frame naming it ([Capture.ArchiveBytes]): set
	// exactly where Media is.
	Media        []NewMedia
	ArchiveBytes int64

	// PlainBytes is the plaintext the archive expands to ([Capture.PlainBytes]),
	// zero where its take stated none.
	PlainBytes int64

	LaunchSeq  int64
	CaptureSeq int64

	Home      string
	Workspace string

	// ContextTokens is the session's last request's whole input, as its
	// transcript recorded it, and Interrupted that its harness was cut off:
	// read off the row by a launch continuing the session after its turn
	// ended ([Capture.ContextTokens], [Capture.Interrupted]).
	ContextTokens int64
	Interrupted   bool

	// Trimmed says the session was cut to what its harness's resume loads
	// ([Capture.Trimmed]).
	Trimmed bool

	// ShedPlans is the plan files the session's pack shed to fit the bound
	// ([Capture.ShedPlans]), nil for none.
	ShedPlans *executorkeep.ShedPlans

	// ReadThrough is the position the turn's first launch read the
	// conversation's head at, zero where it read none, and Absorbs the
	// turns that read handed out in full ([Head.Absorbs]): both from the one
	// [Head] answer the launch began from.
	ReadThrough statelog.Position
	Absorbs     []string

	// Emails is what the turn holds of its agent's emails ([Capture.Emails]).
	Emails executorkeep.EmailHeld

	// SeatBudget is the company's `max_bytes_per_seat` as the fleet's
	// revision states it.
	SeatBudget int64
}

// NewMedia is one media object a capture names ([CaptureMedia]): uploaded for
// it, or Carried, named already by the turn's row or the base that row holds.
type NewMedia struct {
	executorkeep.MediaObject
	Carried bool
}

// validate refuses a capture the record could not carry, naming the field.
func (n NewCapture) validate() error {
	if err := checkTurn(n.Handle, n.Turn, n.ConversationKey, n.WorkKey); err != nil {
		return err
	}
	for _, f := range []struct {
		field, value string
		max          int
	}{
		{"the harness", n.Harness, executorkeep.HarnessMaxBytes},
		{"the harness's version", n.HarnessVersion, executorkeep.HarnessVersionMaxBytes},
		{"the entry", n.Entry, executorkeep.EntryMaxBytes},
		{"the session id", n.SessionID, executorkeep.SessionIDMaxBytes},
		{"the content key", n.ContentKey, ContentKeyMaxBytes},
		{"the home path", n.Home, executorkeep.PathMaxBytes},
		{"the workspace path", n.Workspace, executorkeep.PathMaxBytes},
	} {
		if err := checkText(f.field, f.value, f.max); err != nil {
			return err
		}
	}
	switch {
	case strings.TrimSpace(n.Harness) == "":
		return invalid("the capture names no harness")
	case strings.TrimSpace(n.SessionID) == "":
		return invalid("the capture names no session id: a session nobody can name " +
			"is one no launch can resume")
	case n.ContentKey == "":
		return invalid("the capture names no content key: a rotation could not count it")
	case n.ArchiveFormat <= 0:
		return invalid("the capture names no archive format: a restorer checks it " +
			"before it unpacks anything")
	case n.LaunchSeq <= 0 || n.CaptureSeq <= 0:
		return invalid("the capture's ordinals are (%d, %d) and both start at 1",
			n.LaunchSeq, n.CaptureSeq)
	case n.SeatBudget <= 0:
		return invalid("the capture carries no seat budget")
	case n.ContextTokens < 0:
		return invalid("the capture's context is %d tokens, and a request carries none or more",
			n.ContextTokens)
	case n.ReadThrough.Seq > 0 && n.ReadThrough.Stream != Domain{}.Stream().Name:
		return invalid("the head was read on %q, which is not this log", n.ReadThrough.Stream)
	}
	var readThrough int64
	if n.ReadThrough.Seq > 0 {
		readThrough = n.ReadThrough.Packed()
	}
	if _, ok := absorbsOf(n.Absorbs, n.Turn, readThrough); !ok {
		return invalid("the capture's absorbed turns %s are not what a head read hands "+
			"out: at most %d canonical turn ids, none twice and never the turn's own, "+
			"beside the position they were read at", words.AndMore(n.Absorbs, MaxAbsorbs), MaxAbsorbs)
	}
	if err := n.Object.Validate(); err != nil {
		return fmt.Errorf("%w: the capture's object: %w", ErrInvalid, err)
	}
	if n.Object.Size > executorkeep.SealedMaxBytes {
		return invalid("the capture's object is %d bytes and a sealed session is at "+
			"most %d", n.Object.Size, executorkeep.SealedMaxBytes)
	}
	if !plainSized(n.PlainBytes) {
		return invalid("the capture's archive expands to %d bytes, outside the 0 to %d a take "+
			"states", n.PlainBytes, executorkeep.SessionPlainMaxBytes)
	}
	if !shedWellFormed(n.ShedPlans) {
		return invalid("the capture's shed plan files are not what a pack names: 1 to %d files, each a "+
			"relative path of at most %d bytes of letters, digits, '.', '_', '-' and '/', with its size, and "+
			"a count of the rest only beside a full list", executorkeep.ShedPlansMaxNamed,
			executorkeep.ShedPathMaxBytes)
	}
	return checkMedia(n.Object, n.Media, n.ArchiveBytes)
}

// checkMedia refuses a capture's media set the record could not carry: past
// [executorkeep.MediaMaxCount], a digest or an object named twice (one object
// per distinct member, and never the session's own), one no reader parses, the
// session and its media together past [executorkeep.KeptSealedMaxBytes], or an
// archive size [archiveSized] refuses beside them.
func checkMedia(session objstore.Object, media []NewMedia, archiveBytes int64) error {
	if !archiveSized(len(media), archiveBytes) {
		return invalid("the capture names %d media and an archive of %d bytes: one naming media restores to "+
			"1 to %d bytes, and one naming none is its object's own archive and states none", len(media),
			archiveBytes, executorkeep.ArchiveMaxBytes)
	}
	if len(media) > executorkeep.MediaMaxCount {
		return invalid("the capture names %d media objects and the maximum is %d",
			len(media), executorkeep.MediaMaxCount)
	}
	total := session.Size
	digests := make(map[string]bool, len(media))
	keys := map[objstore.Key]bool{session.Key: true}
	for _, m := range media {
		switch {
		case !executorkeep.ValidMediaDigest(m.Digest):
			return invalid("the media digest %q is not a SHA-256 in lowercase hex", m.Digest)
		case digests[m.Digest]:
			return invalid("the capture names media %s twice, and a member is stored once", m.Digest)
		case keys[m.Object.Key]:
			return invalid("the capture names object %s twice, and each member has its own", m.Object.Key)
		case m.ContentKey == "":
			return invalid("media %s names no content key: a rotation could not count it", m.Digest)
		case m.Object.Size <= 0 || m.Object.Size > executorkeep.KeptSealedMaxBytes:
			return invalid("media %s is %d bytes, and a sealed member is at least one and at most %d",
				m.Digest, m.Object.Size, executorkeep.KeptSealedMaxBytes)
		}
		if err := checkText("a media object's content key", m.ContentKey, ContentKeyMaxBytes); err != nil {
			return err
		}
		if err := m.Object.Validate(); err != nil {
			return fmt.Errorf("%w: media %s's object: %w", ErrInvalid, m.Digest, err)
		}
		digests[m.Digest], keys[m.Object.Key] = true, true
		total += m.Object.Size
	}
	if total > executorkeep.KeptSealedMaxBytes {
		return invalid("the capture's session and media are %d bytes and a capture keeps at most %d",
			total, executorkeep.KeptSealedMaxBytes)
	}
	return nil
}

// captureMedia is a capture's media set as its record carries it.
func captureMedia(media []NewMedia) []CaptureMedia {
	out := make([]CaptureMedia, 0, len(media))
	for _, m := range media {
		out = append(out, CaptureMedia{Digest: m.Digest, Object: m.Object.Key.String(),
			ObjectHash: string(m.Object.Hash), ObjectSize: m.Object.Size, ContentKey: m.ContentKey,
			Carried: m.Carried})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ContentKeyMaxBytes is the longest content key a capture names: a keyring
// key id a sealed stream's header can carry. Exported for records elsewhere
// that carry a row's content key and bound it by this (internal/sandbox's
// ConversationBaseMaxBytes).
const ContentKeyMaxBytes = 255

// checkTurn refuses the identity every record about a turn carries: a seat's
// handle, a turn id in its one canonical spelling ([canonicalTurn]), and keys
// within their bounds.
func checkTurn(handle, turn, conversationKey, workKey string) error {
	switch {
	case !iam.ValidSeatHandle(handle):
		return invalid("%q is not a seat's handle", handle)
	case len(turn) > executorkeep.TurnIDMaxBytes:
		return invalid("the turn id is %d bytes and the maximum is %d", len(turn), executorkeep.TurnIDMaxBytes)
	case !canonicalTurn(turn):
		return invalid("the turn id %q is not a run id in its canonical spelling: "+
			"a UUID, lowercase and dashed, as the engine mints one", turn)
	}
	if err := checkText("the conversation key", conversationKey, ConversationKeyMaxBytes); err != nil {
		return err
	}
	return checkText("the work key", workKey, WorkKeyMaxBytes)
}

// CaptureResult is what a capture answers: the publish's result, and whether
// the turn's row names this capture's object now.
type CaptureResult struct {
	statelog.Result

	// Recorded is true when the row was read back naming this capture's
	// object. False on an applied result means the apply refused it (an
	// end, a newer capture or the seat's removal landed first, or another
	// conversation's capture or another turn's held base took the budget),
	// and on a pending or unknown one that this node has not seen it apply.
	Recorded bool
}

// captureReadBackStatement is the object one turn's row names.
const captureReadBackStatement = `
	SELECT object FROM executor_sessions INDEXED BY ` + sessionKey + ` WHERE agent_handle = ? AND turn_id = ?`

// Capture records a new object for a live turn's session.
//
// Refused at the decide: an object or fresh media minted longer than
// objstore.RecordWithin ago by this node's clock ([ErrUploadStale]), a turn
// that has ended or been removed ([ErrTurnEnded]), ordinals not newer than the
// row's ([ErrStaleCapture]), another conversation or unit of work than the
// turn's ([ErrInvalid]), a carried media object no longer named
// ([ErrCarryGone]), and a capture the seat's budget cannot hold with every
// ended session no other live turn holds as its base released
// ([ErrOverBudget]). The apply repeats every guard but the age, and an applied
// capture is read back ([CaptureResult.Recorded]).
func (w *Writer) Capture(ctx context.Context, c Call, n NewCapture) (CaptureResult, error) {
	if err := c.validate(); err != nil {
		return CaptureResult{}, err
	}
	if err := n.validate(); err != nil {
		return CaptureResult{}, err
	}
	p := Capture{
		Handle: n.Handle, Turn: n.Turn,
		ConversationKey: n.ConversationKey, WorkKey: n.WorkKey,
		Harness: n.Harness, HarnessVersion: n.HarnessVersion, Entry: n.Entry, SessionID: n.SessionID,
		Object: n.Object.Key.String(), ObjectHash: string(n.Object.Hash),
		ObjectSize: n.Object.Size, ContentKey: n.ContentKey, ArchiveFormat: n.ArchiveFormat,
		Media: captureMedia(n.Media), ArchiveBytes: n.ArchiveBytes, PlainBytes: n.PlainBytes,
		LaunchSeq: n.LaunchSeq, CaptureSeq: n.CaptureSeq,
		Home: n.Home, Workspace: n.Workspace, SeatBudget: n.SeatBudget,
		ContextTokens: n.ContextTokens, Interrupted: n.Interrupted, Trimmed: n.Trimmed,
		ShedPlans: n.ShedPlans, Absorbs: n.Absorbs, Emails: holding(n.ConversationKey, n.Emails),
	}
	if n.ReadThrough.Seq > 0 {
		p.ReadThrough = n.ReadThrough.Packed()
	}
	subject := ConversationSubject(n.Handle, n.ConversationKey, n.Turn)
	// THE SEAT, NOT THE CONVERSATION: a capture past the budget releases the
	// seat's oldest ended sessions, which may be any conversation's.
	scope := seatScope(n.Handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			// THE DECIDE'S OWN CLOCK, read here rather than before the
			// publish: a capture retried after its object aged past the
			// bound is judged at the instant it is decided again.
			at := w.now()
			removal, decideErr := decideCapture(ctx, tx, n, at)
			if decideErr != nil {
				return statelog.Decision{}, decideErr
			}
			// THE REMOVAL THIS SNAPSHOT SAW, carried so a capture decided
			// before one it did not see writes nothing landing after it.
			decided := p
			decided.SeenRemoval = removal
			return decision(stamp, c.By, subject, OpCapture, scope, c.OpID, decided, at)
		}))
	out := CaptureResult{Result: res}
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return out, err
	}
	// READ BACK: the apply decides the guards and the budget again in log
	// order, and only the row says whether this capture is the one it names.
	err = w.db.Read(ctx, func(tx *sql.Tx) error {
		var object sql.NullString
		scanErr := tx.QueryRowContext(ctx, captureReadBackStatement, n.Handle, n.Turn).Scan(&object)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		out.Recorded = scanErr == nil && object.Valid && object.String == p.Object
		return scanErr
	})
	return out, err
}

// turnEnded is [ErrTurnEnded] for a turn that has ended or whose seat was
// removed, and nil for one that has not: what every decide about a turn
// refuses a closed one by.
//
// THE TOMBSTONE ALONE DECIDES IT, never the row's end: every ended row has one
// ([applyEnd] writes it, only [removeTurn] removes it, with the row), and a
// turn whose row was absorbed or removed with its seat has the tombstone
// alone, which a test of the row would pass as a turn with no row yet.
func turnEnded(ctx context.Context, tx *sql.Tx, handle, turn string) error {
	_, tombed, err := readTomb(ctx, tx, handle, turn)
	switch {
	case err != nil:
		return err
	case tombed:
		return fmt.Errorf("%w: %s's turn %s", ErrTurnEnded, handle, turn)
	}
	return nil
}

// decideCapture is the capture's decide over one snapshot of the turn and its
// seat: every refusal [Writer.Capture] names. It answers the seat's removal the
// snapshot holds, which the record carries ([Capture.SeenRemoval]).
//
// NOTHING IS REFUSED FOR BEING MINTED IN THE FUTURE: a key a fast clock minted
// protects itself, since the collector deletes nothing minted inside its grace.
func decideCapture(ctx context.Context, tx *sql.Tx, n NewCapture, at time.Time) (int64, error) {
	uploaded := []objstore.Key{n.Object.Key}
	for _, m := range n.Media {
		if !m.Carried {
			uploaded = append(uploaded, m.Object.Key)
		}
	}
	for _, key := range uploaded {
		if age := at.Sub(key.Minted()); age > objstore.RecordWithin {
			return 0, fmt.Errorf("%w: object %s was minted %s ago and a capture names an "+
				"upload at most %s after it", ErrUploadStale, key,
				age.Truncate(time.Second), objstore.RecordWithin)
		}
	}
	removal, err := readRemoval(ctx, tx, n.Handle)
	if err != nil {
		return 0, err
	}
	if err = turnEnded(ctx, tx, n.Handle, n.Turn); err != nil {
		return 0, err
	}
	row, found, err := readSession(ctx, tx, n.Handle, n.Turn)
	if err != nil {
		return 0, err
	}
	if found {
		switch {
		case row.conversationKey != n.ConversationKey:
			return 0, invalid("turn %s belongs to another conversation than the capture names",
				n.Turn)
		case !sameWork(row.workKey, n.WorkKey):
			return 0, invalid("turn %s was dispatched for work %q and the capture names %q",
				n.Turn, row.workKey, n.WorkKey)
		case !newer(n.LaunchSeq, n.CaptureSeq, row.launchSeq, row.captureSeq):
			return 0, fmt.Errorf("%w: turn %s holds (%d, %d) and this capture is (%d, %d)",
				ErrStaleCapture, n.Turn, row.launchSeq, row.captureSeq, n.LaunchSeq, n.CaptureSeq)
		}
	}
	media := captureMedia(n.Media)
	gone, err := carryGone(ctx, tx, n.Handle, n.Turn, row, found, media)
	if err != nil {
		return 0, err
	}
	if gone != "" {
		return 0, fmt.Errorf("%w: media %s of %s's turn %s", ErrCarryGone, gone, n.Handle, n.Turn)
	}
	_, fits, err := seatPlan(ctx, tx, n.Handle, n.Turn, n.Object.Size, media, n.SeatBudget)
	if err != nil {
		return 0, err
	}
	if !fits {
		return 0, fmt.Errorf("%w: %s's live turns, and the bases their first reads hold, take more "+
			"than %d bytes beside this %d-byte capture and its media", ErrOverBudget, n.Handle,
			n.SeatBudget, n.Object.Size)
	}
	return removal, nil
}

// ---- begin -------------------------------------------------------------- //

// NewBegin is a turn's first read of its conversation, and the base that read
// froze: what the turn's first launch publishes once its run is recorded.
type NewBegin struct {
	Handle          string
	Turn            string
	ConversationKey string
	WorkKey         string

	// ReadThrough is the position the head was read at ([Head.Position]) and
	// Absorbs the turns the read handed out that the turn was told of: what
	// the turn's end absorbs once it has landed a capture.
	ReadThrough statelog.Position
	Absorbs     []string

	// BaseTurn is the head the read named, and BaseObject the session its row
	// named then: what the turn's launches continue while it keeps no
	// session of its own. Both zero where the read named no head.
	BaseTurn   string
	BaseObject objstore.Object

	// Emails is what the turn holds of its agent's emails as it begins ([Begin.Emails]).
	Emails executorkeep.EmailHeld
}

// validate refuses a begin the record could not carry, naming the field.
func (n NewBegin) validate() error {
	if err := checkTurn(n.Handle, n.Turn, n.ConversationKey, n.WorkKey); err != nil {
		return err
	}
	switch {
	case n.ConversationKey == "":
		return invalid("the begin names no conversation: a turn with none read no head, " +
			"and continues no session")
	case n.ReadThrough.Seq == 0:
		return invalid("the begin names no read: it records where the turn's first launch " +
			"read its conversation")
	case n.ReadThrough.Stream != Domain{}.Stream().Name:
		return invalid("the head was read on %q, which is not this log", n.ReadThrough.Stream)
	}
	if _, ok := absorbsOf(n.Absorbs, n.Turn, n.ReadThrough.Packed()); !ok {
		return invalid("the begin's absorbed turns %s are not what a head read hands out: at "+
			"most %d canonical turn ids, none twice and never the turn's own",
			words.AndMore(n.Absorbs, MaxAbsorbs), MaxAbsorbs)
	}
	if n.BaseTurn == "" {
		if !n.BaseObject.Key.IsZero() || n.BaseObject.Hash != "" {
			return invalid("the begin names a base session and no base turn")
		}
		return nil
	}
	// THE BASE IS ONE OF THE TURNS THE READ HANDED OUT, which absorbsOf has
	// just held to canonical ids other than this turn's, so the base needs
	// no test of its spelling or of being the turn itself.
	if !slices.Contains(n.Absorbs, n.BaseTurn) {
		return invalid("the base turn %q is not among the turns the read handed out, and a "+
			"read's head always is", n.BaseTurn)
	}
	if err := n.BaseObject.Validate(); err != nil {
		return fmt.Errorf("%w: the base's object: %w", ErrInvalid, err)
	}
	return nil
}

// BeginResult is what a begin answers: the publish's result, and whether the
// turn's row holds the base the begin named now.
type BeginResult struct {
	statelog.Result

	// Held is true when the turn's row was read back holding the base: live,
	// no capture of its own landed, naming the base. Why says, where it is
	// false, what kept it from holding — no base named, a base that moved
	// before the begin landed, a turn already ended or captured, or an
	// outcome this node has not seen applied yet.
	Held bool
	Why  string
}

// Begin records a turn's first read of its conversation and the base that read
// froze, which the turn's row then holds against every release but a
// retirement while it is live and has landed no capture ([Begin]).
//
// Refused at the decide: a turn that has ended or been removed
// ([ErrTurnEnded]), and one whose row names another conversation or unit of
// work ([ErrInvalid]). A turn whose row already holds its first read publishes
// nothing — that read stands, whichever record carried it — and answers what
// the row holds. The apply repeats every guard, decides in log order whether
// the base still stands, and the row is read back ([BeginResult.Held]).
func (w *Writer) Begin(ctx context.Context, c Call, n NewBegin) (BeginResult, error) {
	if err := c.validate(); err != nil {
		return BeginResult{}, err
	}
	if err := n.validate(); err != nil {
		return BeginResult{}, err
	}
	p := Begin{
		Handle: n.Handle, Turn: n.Turn,
		ConversationKey: n.ConversationKey, WorkKey: n.WorkKey,
		ReadThrough: n.ReadThrough.Packed(), Absorbs: n.Absorbs, BaseTurn: n.BaseTurn,
		Emails: holding(n.ConversationKey, n.Emails),
	}
	if n.BaseTurn != "" {
		p.BaseObject, p.BaseHash = n.BaseObject.Key.String(), string(n.BaseObject.Hash)
	}
	subject := ConversationSubject(n.Handle, n.ConversationKey, n.Turn)
	// THE CONVERSATION, NOT THE SEAT: a begin writes its own row and reads only
	// its conversation's. Another conversation's capture needs no arbitration
	// against it: its apply asks about the hold in log order, and its seat-wide
	// scope contains this one, so a node that defers either defers the other.
	scope := ScopeSet{Subject: true}
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			removal, begun, decideErr := decideBegin(ctx, tx, n)
			switch {
			case decideErr != nil:
				return statelog.Decision{}, decideErr
			case begun:
				// THE TURN'S FIRST READ STANDS: nothing to publish, and the
				// row, read back below, says what it holds.
				return statelog.Decision{}, nil
			}
			decided := p
			decided.SeenRemoval = removal
			return decision(stamp, c.By, subject, OpBegin, scope, c.OpID, decided, w.now())
		}))
	out := BeginResult{Result: res}
	if err != nil {
		return out, err
	}
	if res.Outcome != statelog.OutcomeApplied {
		out.Why = fmt.Sprintf("the log answered %s, and this node has not seen the begin apply",
			res.Outcome)
		return out, nil
	}
	// READ BACK: the apply decides the guards and the base again in log
	// order, and only the row says whether the base is held.
	err = w.db.Read(ctx, func(tx *sql.Tx) error {
		var readErr error
		out.Held, out.Why, readErr = beginHolds(ctx, tx, n, p)
		return readErr
	})
	return out, err
}

// decideBegin is the begin's decide over one snapshot of the turn: a turn
// already ended or removed ([turnEnded]), and one whose row names another
// conversation or unit of work, are refused; a row that already holds the
// turn's first read is begun, with nothing left to publish. It answers the
// seat's removal the snapshot holds.
func decideBegin(ctx context.Context, tx *sql.Tx, n NewBegin) (removal int64, begun bool, err error) {
	if removal, err = readRemoval(ctx, tx, n.Handle); err != nil {
		return 0, false, err
	}
	if err = turnEnded(ctx, tx, n.Handle, n.Turn); err != nil {
		return 0, false, err
	}
	row, found, err := readSession(ctx, tx, n.Handle, n.Turn)
	switch {
	case err != nil:
		return 0, false, err
	case !found:
		return removal, false, nil
	case row.conversationKey != n.ConversationKey:
		return 0, false, invalid("turn %s belongs to another conversation than the begin names", n.Turn)
	case !sameWork(row.workKey, n.WorkKey):
		return 0, false, invalid("turn %s was dispatched for work %q and the begin names %q",
			n.Turn, row.workKey, n.WorkKey)
	}
	return removal, row.readThrough > 0, nil
}

// beginHolds reads back whether the turn's row holds the base the begin named
// and, where it does not, why.
func beginHolds(ctx context.Context, tx *sql.Tx, n NewBegin, p Begin) (bool, string, error) {
	if n.BaseTurn == "" {
		return false, "the read named no base", nil
	}
	row, found, err := readSession(ctx, tx, n.Handle, n.Turn)
	switch {
	case err != nil:
		return false, "", err
	case !found:
		return false, "the log holds no row of the turn: its seat was removed before the begin " +
			"landed", nil
	case row.ended:
		return false, "the turn ended before its begin landed", nil
	case row.launchSeq > 0:
		return false, "the turn landed a capture of its own first, which its launches continue " +
			"instead", nil
	case row.baseTurn == n.BaseTurn:
		return true, "", nil
	case row.readThrough != p.ReadThrough:
		return false, "the turn's first read was recorded at another position, and it stands", nil
	}
	why, err := baseStands(ctx, tx, n.Handle, n.ConversationKey, p.ReadThrough, n.BaseTurn,
		p.BaseObject, p.BaseHash)
	if err != nil {
		return false, "", err
	}
	if why == "" {
		why = "the base did not stand when the begin applied"
	}
	return false, why, nil
}

// ---- end ---------------------------------------------------------------- //

// NewEnd is how one turn ended.
type NewEnd struct {
	Handle          string
	Turn            string
	ConversationKey string
	WorkKey         string

	// Ask is what the turn was asked; the record keeps its first
	// [AskExcerptMaxBytes] as it keeps somebody's words, redacted before it is
	// cut on a rune boundary (executorkeep.Excerpt).
	Ask string

	Ending executorkeep.Ending

	// WorkItem and WorkedFor are [End.WorkItem] and [End.WorkedFor].
	WorkItem  string
	WorkedFor *executorkeep.WorkedFor

	// Served is every other conversation the turn served, the turn's run
	// having read a wake of it ([End.Served]).
	Served []string

	// Emails is what the turn held of its agent's emails ([End.Emails]).
	Emails executorkeep.EmailHeld
}

// End records how a turn ended, and tombstones it: no capture lands for it
// after this, and a second end is [ErrTurnEnded]. With no row it writes an
// ended row naming no object; with one it absorbs and dedupes the
// conversation's ended rows (see the package doc), and each other conversation
// it served reads the row from then on. An end naming no turn, or another
// conversation or unit of work than the turn's row, is [ErrInvalid]: the end is
// authoritative for the turn's work key where its captures carried none, and
// contradicts nothing they carried. IT IS NEVER REFUSED FOR ITS DETAIL: a part no
// record holds is left out ([NewEnd.fitted]) and said once the end landed.
// ITS SCOPE IS THE SEAT: its apply reads and writes
// other conversations' rows (package doc, "A turn serves every conversation
// its run read").
func (w *Writer) End(ctx context.Context, c Call, n NewEnd) (statelog.Result, error) {
	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if err := checkTurn(n.Handle, n.Turn, n.ConversationKey, n.WorkKey); err != nil {
		return statelog.Result{}, err
	}
	p, left := n.fitted()
	subject := ConversationSubject(n.Handle, n.ConversationKey, n.Turn)
	scope := seatScope(n.Handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			removal, decideErr := decideEnd(ctx, tx, n)
			if decideErr != nil {
				return statelog.Decision{}, decideErr
			}
			at := w.now()
			decided := p
			decided.SeenRemoval = removal
			decided.Ending.Summary = nameableSummary(p.Ending.Summary, at)
			return decision(stamp, c.By, subject, OpEnd, scope, c.OpID, decided, at)
		}))
	if err == nil && len(left) > 0 {
		log.WarnContext(ctx, "executor_turn_end_shortened", "agent", n.Handle, "turn_id", n.Turn, "left_out", left,
			"detail", "the turn's end is recorded without the parts named, each outside what a record of the "+
				"executor log holds")
	}
	return res, err
}

// fitted is the end's record as this build writes it, and what was left out of
// it: the applier's own rule ([End.held]) over words cut to their bounds.
func (n NewEnd) fitted() (End, []executorkeep.Left) {
	ending, left := n.Ending.Fitted()
	p, more := End{
		Handle: n.Handle, Turn: n.Turn,
		ConversationKey: n.ConversationKey, WorkKey: n.WorkKey,
		AskExcerpt: executorkeep.Excerpt(n.Ask, AskExcerptMaxBytes), Ending: ending,
		WorkItem: n.WorkItem, WorkedFor: n.WorkedFor, Served: n.Served, Emails: holding(n.ConversationKey, n.Emails),
	}.held()
	return p, append(left, more...)
}

// nameableSummary is summary where an end decided at at may name it, and nil
// where its object was minted longer than objstore.RecordWithin ago by the
// decide's own clock, as a capture's is refused ([decideCapture]): the
// collector may have deleted what no row named for so long. THE END LANDS
// WITHOUT IT rather than being refused, since a turn's end is never lost for
// what only names a summary.
func nameableSummary(summary *executorkeep.Summary, at time.Time) *executorkeep.Summary {
	if summary == nil || at.Sub(summary.Object.Key.Minted()) > objstore.RecordWithin {
		return nil
	}
	return summary
}

// decideEnd is the end's decide over one snapshot of the turn: a turn already
// ended or removed ([turnEnded]), and one whose row names another conversation
// or unit of work, are refused. It answers the seat's removal the snapshot
// holds.
func decideEnd(ctx context.Context, tx *sql.Tx, n NewEnd) (int64, error) {
	removal, err := readRemoval(ctx, tx, n.Handle)
	if err != nil {
		return 0, err
	}
	if err = turnEnded(ctx, tx, n.Handle, n.Turn); err != nil {
		return 0, err
	}
	row, found, err := readSession(ctx, tx, n.Handle, n.Turn)
	if err != nil {
		return 0, err
	}
	switch {
	case !found:
	case row.conversationKey != n.ConversationKey:
		return 0, invalid("turn %s belongs to another conversation than the end names", n.Turn)
	case !sameWork(row.workKey, n.WorkKey):
		return 0, invalid("turn %s was dispatched for work %q and the end names %q",
			n.Turn, row.workKey, n.WorkKey)
	}
	return removal, nil
}

// lostFailure is the failure [Writer.EndLost] records, told to the
// conversation's next turn. It names the turn's LAST RECORD, not its last
// capture: a turn whose begin wrote its row may have captured nothing.
const lostFailure = "no end was recorded for this turn, and no run of it was live a day " +
	"after its last record: its end was lost"

// EndLost records, as the retention duty under the operation it derived, a
// turn whose end was lost as ended `lost`: one that never ended, whose last
// record (its newest capture, or its begin if it captured nothing) was at or
// before before, and of which the duty found no live run ([LostAfter]). Its
// session is kept for the conversation's next turn; the end only lets the
// seat's budget release it, as it never releases a live turn's, and frees the
// base the turn held if it captured nothing. A turn ended or captured since the
// duty listed it is refused [ErrTurnEnded] or [ErrNotDue].
func (w *Writer) EndLost(ctx context.Context, c Call, handle, conversationKey, turn string,
	before time.Time) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	n := NewEnd{Handle: handle, Turn: turn, ConversationKey: conversationKey,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeLost, Failure: lostFailure}}
	if err := checkTurn(handle, turn, conversationKey, ""); err != nil {
		return statelog.Result{}, err
	}
	p := End{Handle: handle, Turn: turn,
		ConversationKey: conversationKey, Ending: n.Ending.Fit()}
	subject := ConversationSubject(handle, conversationKey, turn)
	scope := seatScope(handle) // an end's ([Writer.End])
	limit := store.EncodeTime(before)
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			removal, decideErr := decideEnd(ctx, tx, n)
			if decideErr != nil {
				return statelog.Decision{}, decideErr
			}
			row, found, readErr := readSession(ctx, tx, handle, turn)
			switch {
			case readErr != nil:
				return statelog.Decision{}, readErr
			case !found:
				return statelog.Decision{}, fmt.Errorf("%w: %s's turn %s", ErrNotFound,
					handle, turn)
			case row.lastAt > limit:
				return statelog.Decision{}, fmt.Errorf("%w: %s's turn %s was captured "+
					"after it was listed", ErrNotDue, handle, turn)
			}
			decided := p
			decided.SeenRemoval = removal
			return decision(stamp, c.By, subject, OpEnd, scope, c.OpID, decided, w.now())
		}))
}

// ---- delete ------------------------------------------------------------- //

// DeleteExpired removes one turn's row and tombstone whose last instant is at
// or before cutoff, as the retention duty, under the operation the duty
// derived. It is decided again in the conversation's snapshot and once more at
// the apply, so a turn captured since it was listed, or held since as a live
// turn's base ([held]), is refused [ErrNotDue] or left in place. Its scope is
// the seat: the turn goes from every conversation it served too.
func (w *Writer) DeleteExpired(ctx context.Context, c Call, handle, conversationKey,
	turn string, cutoff time.Time) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if err := checkTurn(handle, turn, conversationKey, ""); err != nil {
		return statelog.Result{}, err
	}
	p := Delete{Handle: handle, Turn: turn,
		ConversationKey: conversationKey, Cutoff: cutoff.UTC()}
	subject := ConversationSubject(handle, conversationKey, turn)
	scope := seatScope(handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			due, dueErr := expiredIn(ctx, tx, handle, conversationKey, turn,
				store.EncodeTime(cutoff))
			if dueErr != nil {
				return statelog.Decision{}, dueErr
			}
			if !due {
				return statelog.Decision{}, fmt.Errorf("%w: %s's turn %s", ErrNotDue, handle, turn)
			}
			return decision(stamp, c.By, subject, OpDelete, scope, c.OpID, p, w.now())
		}))
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return res, err
	}
	// THE APPLY MAY HAVE REFUSED IT: a capture landed between the decide and
	// the apply keeps the turn, and only the rows say the delete landed.
	var left bool
	err = w.db.Read(ctx, func(tx *sql.Tx) error {
		_, found, readErr := readSession(ctx, tx, handle, turn)
		if readErr != nil || found {
			left = found
			return readErr
		}
		_, left, readErr = readTomb(ctx, tx, handle, turn)
		return readErr
	})
	if err != nil {
		return res, err
	}
	if left {
		return res, fmt.Errorf("%w: %s's turn %s was captured, or held as a live turn's base, "+
			"after it was listed", ErrNotDue, handle, turn)
	}
	return res, nil
}

// ExpireRemoval forgets a removed seat's record of its removal once that
// removal is at or before cutoff, as the retention duty, under the operation
// the duty derived: by then no capture or end decided before the removal can
// still land. One younger than [statelog.MintHorizon] is kept whatever the
// cutoff, refused [ErrNotDue] as one made since the duty listed it is: a late
// harness apply waits up to that long, and the record is what tells a new seat
// of the handle from the one it was captured for ([ErrSeatRemoved]).
func (w *Writer) ExpireRemoval(ctx context.Context, c Call, handle string,
	cutoff time.Time) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if !iam.ValidSeatHandle(handle) {
		return statelog.Result{}, invalid("%q is not a seat's handle", handle)
	}
	p := Delete{Handle: handle, Cutoff: cutoff.UTC()}
	subject := SeatSubject(handle)
	scope := ScopeSet{Subject: true}
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			var at int64
			scanErr := tx.QueryRowContext(ctx, removalAtStatement, handle).Scan(&at)
			switch {
			case errors.Is(scanErr, sql.ErrNoRows):
				return statelog.Decision{}, fmt.Errorf("%w: seat %s holds no removal", ErrNotDue,
					handle)
			case scanErr != nil:
				return statelog.Decision{}, fmt.Errorf("executordomain: read seat %s's "+
					"removal: %w", handle, scanErr)
			}
			now := w.now()
			removed := store.DecodeTime(at)
			if removed.After(cutoff) || removed.After(now.Add(-statelog.MintHorizon)) {
				return statelog.Decision{}, fmt.Errorf("%w: seat %s was removed at %s", ErrNotDue, handle,
					removed.Format(time.RFC3339))
			}
			return decision(stamp, c.By, subject, OpDelete, scope, c.OpID, p, now)
		}))
}

// removalAtStatement is the broker instant a seat's rows were last removed at.
const removalAtStatement = `
	SELECT at FROM executor_seat_removals WHERE agent_handle = ?`

// DeleteSeat removes every row a seat the company removed holds, as the
// mailbox retirement, under [SeatDeleteOpID], and records where it did.
//
// ALWAYS PUBLISHED, whatever this node's copy holds: applied in log order on
// every node, it removes every row an earlier record wrote, applied here yet
// or not, and its position refuses a capture or end decided before it that
// lands after ([Capture.SeenRemoval]). Decided from a copy behind the log, it
// would answer "nothing to remove" and end the retirement with sessions left.
// Its apply is idempotent, so a second removal costs one record.
func (w *Writer) DeleteSeat(ctx context.Context, c Call, handle string) (statelog.Result, error) {
	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if !iam.ValidSeatHandle(handle) {
		return statelog.Result{}, invalid("%q is not a seat's handle", handle)
	}
	subject := SeatSubject(handle)
	scope := ScopeSet{Subject: true}
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return decision(stamp, c.By, subject, OpSeatDelete, scope, c.OpID,
				SeatDelete{Handle: handle}, w.now())
		}))
}
