package executordomain

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// THE WRITE PATH OF A SEAT'S HARNESS FILES (package doc, "A seat's harness
// files"): snapshot the set, decide the change from it — the merge, the index
// rule, the bounds — keep each content past the record's room in an object,
// then publish under the harness's subject with a decide that holds the
// snapshot to the one the plan was made from. A lost race, or any write the
// snapshot did not see, makes the decide ask for a new plan, so each of a
// seat's concurrent runs applies its own diff onto what the other kept.

// HarnessObjects is what a write of a seat's harness files keeps a file's
// content in where its record has no room for it inline, reads a kept one back
// from, and asks whether it holds an object: the engine's [SessionStore], held by the writer
// ([WriterDeps.Objects]) so a write crosses the estate router as plain data.
type HarnessObjects interface {
	PutHarnessFile(ctx context.Context, handle, harness, path, content string) (executorkeep.SealedObject, error)
	OpenHarnessFile(ctx context.Context, f HarnessFile) (string, error)
	HoldsHarnessObject(ctx context.Context, key objstore.Key) (bool, error)

	// HarnessFileSealed is the content key a text of size bytes is sealed under
	// now, and how many bytes it is then: what a record names it by is counted
	// before anything is uploaded.
	HarnessFileSealed(size int64) (contentKey string, sealed int64)
}

// HarnessTurn is one turn's capture of a seat's harness files: what the turn
// had read, each file it changed against what its box was given, and what the
// capture already left out before it reached the writer (a file past a bound
// as it was read, or one at a path the launch delivered).
//
// THE ROUTED REQUEST, NEVER A RECORD: the record its apply publishes is
// [HarnessFiles], which a changed shape here leaves as it is. A data node of
// an older build refuses a turn carrying a field it does not declare
// (internal/estate's wire rule), and the capture waits for one that takes it
// ([executorkeep.LeftPending]).
type HarnessTurn struct {
	Handle     string
	Harness    string
	Provenance executorkeep.TurnProvenance
	Files      []executorkeep.FileChange
	LeftOut    executorkeep.LeftOuts

	// Beside is what else the turn's box was given of each skill Files changes,
	// by path and digest ([executorkeep.SkillFilesBeside]): with it a skill is
	// judged whole ([harnessPlanner.splitSkills]). NIL AND EMPTY DIFFER: empty
	// says the box was given nothing else of them, nil, which the wire leaves
	// off, is an older build's, whose files are judged one by one. For the
	// decision alone: no record carries it.
	Beside map[string]string

	// Together is each store other files of the turn's memory mean nothing
	// without: where the set would not hold it as the turn left it, whatever kept
	// it out, no change of those files is kept either ([harnessPlanner.together]),
	// and, as for any loss, no file the turn removed goes, another store's too.
	// Where it would, one of those files may still be left out for its own reason.
	// Like Beside, no record carries it: the writer decides, and an older one
	// refuses the field.
	Together []executorkeep.Together

	// Unless is the operation whose landing this apply yields to: that of the
	// same job's final take, for a read that could keep nothing. Where it has
	// landed this one publishes nothing ([HarnessResult.Yielded]). "" yields to
	// none, and like Beside no record carries it.
	Unless string

	// SetAt is the log position the turn's launch read the set as of, packed, 0 where it
	// is not known: a person's delete past it is one the run does not know of.
	SetAt int64

	// Open is the path of each text kept beside the set that the turn's launch handed
	// it: with its files' bases, which notes it had when a person deleted one.
	Open []string

	// Job is the job the capture is of, for one that saves while it runs
	// ([HarnessJob]); nil for one that is taken once, at its end. Like Unless, no
	// record carries it as asked.
	Job *HarnessJob

	// FiledAt is when a capture that waited was filed to wait, BY THE BROKER'S
	// CLOCK as every record it is judged against is, zero for one applied as it is
	// taken. Late, it lands as if it had landed then: an entry another turn or a
	// person changed or deleted after it stands as stored and its file is named,
	// and one changed before it, or by a capture filed before it, is judged in
	// order ([executorkeep.MergeStanding]). A late turn whose job started before
	// its seat was last removed is refused ([ErrSeatRemoved]).
	FiledAt time.Time
}

// HarnessResult is what a write of a seat's harness files answers: the
// publish's result, what it left out, and whether the set holds what it
// wrote now.
type HarnessResult struct {
	statelog.Result

	// LeftOut is what an apply did not keep, as its record names it.
	LeftOut executorkeep.LeftOuts

	// RecordsKept is each file of the set still holding the record of a skill
	// the change deleted, which it could not read, key or tell no other skill
	// shares ([executorkeep.SkillRecords]); the skill went all the same.
	RecordsKept []string

	// Recorded is true when the set was read back holding every file the
	// record wrote and none it removed. False on an applied result means the
	// apply refused it (the seat's removal landed first), a later record
	// changed one of its files since, or it had landed already and could not
	// be planned again.
	Recorded bool

	// Yielded is that the turn's Unless had landed: nothing of this apply is on
	// the log, and LeftOut is what that operation left out.
	Yielded bool

	// Standing is each file a running job's save changed that stands as stored.
	Standing []HarnessStanding
}

// harnessRounds is how many plans a write makes before [ErrConflict]: a
// round is lost only to another write of the set landing, so four outlast three:
// two other runs of the seat ending at that moment, and a person's delete. Where
// more end at once, a run's last capture that loses every round waits for the
// next launch or sweep to apply it (internal/engine's harnessPending).
const harnessRounds = 4

// errHarnessReplan is a decide's answer to a snapshot that is not the one its
// plan was made from.
var errHarnessReplan = errors.New("executordomain: the harness's files changed since the plan was made")

// errHarnessYields is a decide's answer where the operation its apply yields to
// has landed ([HarnessTurn.Unless]): nothing is published.
var errHarnessYields = errors.New("executordomain: the operation this apply yields to has landed")

// opLandedStatement is whether this node's operation ledger holds an operation.
const opLandedStatement = `SELECT 1 FROM executor_ops WHERE op_id = ?`

// ApplyHarnessTurn applies one turn's capture of a seat's harness files onto
// what the set keeps now ([executorkeep.Merge]), entry by entry where a file's
// format has entries, and drops each index entry that names a file the change
// removed or left out ([executorkeep.Index]'s Refers). Past a bound it keeps
// what fits, in path order, and names the rest on its record
// ([HarnessResult.LeftOut]). An apply that keeps nothing is recorded all the
// same: its operation must be held, or the same apply asked again would write
// over what a person deleted since. One already landed answers what it left
// out then. Refused [ErrUnknownFormat] for a format or kind of a newer build,
// [ErrObjectNotHeld] where its record would name a database this node's object
// store does not hold, [ErrUploadStale] where it would name an object too old to
// name, and [ErrSeatRemoved] for a late one of a seat removed since.
func (w *Writer) ApplyHarnessTurn(ctx context.Context, c Call, t HarnessTurn) (HarnessResult, error) {
	if err := w.checkTurn(t); err != nil {
		return HarnessResult{}, err
	}
	turn := t.Provenance
	res, err := w.writeHarness(ctx, c, t.Handle, t.Harness, harnessWrite{op: OpHarnessApply, turn: &turn,
		unless: t.Unless, launch: t.launch(), filedAt: t.FiledAt, uploads: capturedObjects(t),
		plan: func(p *harnessPlanner) error { return p.applyTurn(t) }})
	switch {
	case errors.Is(err, errHarnessYields):
		return w.yielded(ctx, c, t)
	case err != nil || !res.Collapsed:
		return res, err
	case res.Outcome == statelog.OutcomePending:
		// THIS NODE'S ROWS DO NOT HOLD THE FIRST COPY YET, so what it left out
		// is not theirs to answer.
		res.LeftOut = t.LeftOut
		return res, nil
	case res.Outcome != statelog.OutcomeApplied:
		return res, nil
	}
	// ITS OWN COPY LANDED FIRST, and the operation it yields to may have since:
	// a held copy is answered before any decision asks.
	lands, err := w.lands(ctx, t.Unless)
	switch {
	case err != nil:
		return HarnessResult{}, err
	case lands:
		return w.yielded(ctx, c, t)
	}
	res.LeftOut = w.landedLeftOut(ctx, c, t)
	return res, nil
}

// lands reports whether this node's operation ledger holds opID.
func (w *Writer) lands(ctx context.Context, opID string) (landed bool, err error) {
	if opID == "" {
		return false, nil
	}
	err = w.db.Read(ctx, func(tx *sql.Tx) error {
		landed, err = opLanded(ctx, tx, opID)
		return err
	})
	return landed, err
}

// opLanded is [Writer.lands] in tx. By the id alone: a derived one names its
// seat, harness and job, so no other subject's write holds it.
func opLanded(ctx context.Context, tx *sql.Tx, opID string) (bool, error) {
	var one int
	switch err := tx.QueryRowContext(ctx, opLandedStatement, opID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read whether operation %q landed: %w", opID, err)
	}
	return true, nil
}

// yielded is t's answer where the operation it yields to had landed: what that
// one left out, none where it left nothing or the set keeps its row no more.
func (w *Writer) yielded(ctx context.Context, c Call, t HarnessTurn) (HarnessResult, error) {
	left, _, err := w.takeLeftOut(ctx, t.Handle, t.Harness, t.Unless)
	if err != nil {
		return HarnessResult{}, err
	}
	return HarnessResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied, OpID: c.OpID}, LeftOut: left,
		Yielded: true}, nil
}

// landedLeftOut is what t's apply left out where an earlier copy of it had
// landed: this call's own plan was made on another set and landed nothing. It
// is READ AFTER THE PUBLISH, since the copy may have landed after the plan's
// snapshot: what the set keeps of the operation, or, where it keeps nothing of
// it or cannot be read, what the capture named.
func (w *Writer) landedLeftOut(ctx context.Context, c Call, t HarnessTurn) executorkeep.LeftOuts {
	left, kept, err := w.takeLeftOut(ctx, t.Handle, t.Harness, c.OpID)
	if err != nil {
		log.WarnContext(ctx, "executor_harness_left_out_unread", "handle", t.Handle, "harness", t.Harness,
			"turn", t.Provenance.Turn, "error", err.Error(),
			"detail", "the turn's files had landed already; what that apply left out could not be read, so "+
				"only what the capture named is answered")
	}
	if err != nil || !kept {
		return t.LeftOut
	}
	return left
}

// takeLeftOut is what the take applied under opID left out, and whether the set
// keeps a row of it.
func (w *Writer) takeLeftOut(ctx context.Context, handle, harness, opID string) (left executorkeep.LeftOuts,
	kept bool, err error) {

	err = w.db.Read(ctx, func(tx *sql.Tx) error {
		take, scanErr := scanLeftOut(tx.QueryRowContext(ctx, harnessLeftOutStatement, handle, harness, opID),
			handle, harness)
		if errors.Is(scanErr, sql.ErrNoRows) {
			left, kept = executorkeep.LeftOuts{}, false
			return nil
		}
		left, kept = take.LeftOuts, scanErr == nil
		return scanErr
	})
	if err != nil {
		return executorkeep.LeftOuts{}, false, fmt.Errorf("executordomain: read what operation %q left out of "+
			"%s's %s files: %w", opID, handle, harness, err)
	}
	return left, kept, nil
}

// harnessPlans is what a change to a set is planned by, on whichever copy of the
// set: the log's own rows ([Writer.writeHarness]) or one in memory
// ([HarnessOverlay]).
type harnessPlans struct {
	now     func() time.Time
	formats executorkeep.Formats
}

// checkTurn refuses a capture no take makes, or one of a newer build.
func (w harnessPlans) checkTurn(t HarnessTurn) error {
	// FIRST: a newer build's file may break any check below that this build makes.
	if err := w.checkKnown(t); err != nil {
		return err
	}
	if err := t.Provenance.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !t.LeftOut.Within() {
		return invalid("the capture's left-out files are past their bounds: at most %d "+
			"named, the rest counted", executorkeep.LeftOutNamedMax)
	}
	if err := checkBeside(t); err != nil {
		return err
	}
	if n := len(t.Together); n > executorkeep.TogetherMax {
		return invalid("the capture is kept with %d stores, past the %d a harness may name", n,
			executorkeep.TogetherMax)
	}
	for _, at := range t.Together {
		if !at.Valid() {
			return invalid("the capture keeps the store %q, of digest %q, together with %s: that is no store with "+
				"files of its own", at.Path, at.Digest, words.And(at.With))
		}
	}
	for _, f := range t.Files {
		if err := checkChange(f); err != nil {
			return err
		}
	}
	return nil
}

// checkKnown refuses [ErrUnknownFormat] a capture naming a file's kind or
// format, or an author's kind, this build does not know. One of no file is not
// judged: nothing of it is lost by a refusal for good, so nothing waits for it.
func (w harnessPlans) checkKnown(t HarnessTurn) error {
	for _, f := range t.Files {
		if !f.Kind.Valid() {
			return fmt.Errorf("%w: file %q is of kind %q, not one of %s", ErrUnknownFormat, f.Path, f.Kind,
				words.Or(executorkeep.FileKinds))
		}
		if _, ok := w.formats[f.Format]; !ok {
			return fmt.Errorf("%w: file %q is of format %q", ErrUnknownFormat, f.Path, f.Format)
		}
	}
	if len(t.Files) == 0 {
		return nil
	}
	for _, a := range t.Provenance.Authors {
		if a.Kind != "" && !a.Kind.Valid() {
			return fmt.Errorf("%w: the turn's author is of kind %q, not one of %s", ErrUnknownFormat, a.Kind,
				words.Or(iam.ActorKinds))
		}
	}
	return nil
}

// checkBeside refuses files beside a capture's changes that no capture names:
// more than a set holds, one at no path or with no digest, and one of no skill
// the capture changes or that its changes name too.
func checkBeside(t HarnessTurn) error {
	if len(t.Beside) > executorkeep.HarnessSetMaxFiles {
		return invalid("the capture names %d files beside its changes, past the %d a set holds", len(t.Beside),
			executorkeep.HarnessSetMaxFiles)
	}
	beside := executorkeep.SkillFilesBeside(t.Beside, t.Files)
	for path, digest := range t.Beside {
		if _, ok := beside[path]; !ok || !executorkeep.ValidHarnessPath(path) {
			return invalid("file %q beside the capture's changes is at no path or in no skill they change, or is "+
				"one of them", path)
		}
		if !(executorkeep.FileBase{Digest: digest}).Within() {
			return invalid("file %q beside the capture's changes names digest %q, which is none", path, digest)
		}
	}
	return nil
}

// checkChange refuses a file's change no capture makes: a base that names no
// digest or keys a merge cannot tell apart, content inline and in an object
// at once, or a digest or size its inline content does not have.
func checkChange(f executorkeep.FileChange) error {
	switch {
	case f.Base != nil && !f.Base.Within():
		return invalid("file %q names a base past its bounds: a digest, and at most %d entries each keyed "+
			"once", f.Path, executorkeep.HarnessSetMaxEntries)
	case f.Captured != nil && f.Object != nil:
		return invalid("file %q is carried inline and in an object: a change carries one", f.Path)
	case f.Removed() && (f.Digest != "" || f.Size != 0 || f.Executable):
		return invalid("file %q is removed and names digest %q, size %d or an executable bit: a removal names "+
			"none", f.Path, f.Digest, f.Size)
	case f.Captured != nil && (f.Digest != executorkeep.FileDigest(*f.Captured) ||
		f.Size != int64(len(*f.Captured))):
		return invalid("file %q's inline content is not the digest and size it names", f.Path)
	case f.Binary && (f.Captured != nil || f.Format != executorkeep.WholeFile.Name()):
		return invalid("file %q is a store, which a capture carries in its object and keeps whole", f.Path)
	case f.Binary && f.Object != nil && (f.Size < 0 || f.Size > executorkeep.HarnessStoresMaxBytes):
		return invalid("store %q's object holds %d bytes, past the %d a set's stores may hold", f.Path, f.Size,
			executorkeep.HarnessStoresMaxBytes)
	case !f.Binary && f.Object != nil && (f.Size < 0 || f.Size > executorkeep.HarnessFileMaxBytes):
		return invalid("file %q's object holds %d bytes, past the %d a harness file may hold", f.Path, f.Size,
			executorkeep.HarnessFileMaxBytes)
	}
	return nil
}

// capturedObjects is what a turn's capture sealed, by the key the writer keeps
// uploads under ([harnessPlans.packHarness]): a merge that keeps the turn's file as
// it left it names that object rather than seal it again.
func capturedObjects(t HarnessTurn) harnessUploads {
	out := harnessUploads{sealed: map[string]executorkeep.SealedObject{}}
	for _, f := range t.Files {
		if f.Object == nil {
			continue
		}
		out.sealed[uploadKey(f.Path, f.Digest)] = *f.Object
		if !f.Binary {
			out.text += f.Object.Object.Size
		}
	}
	return out
}

// uploadKey is a file's content's key among a write's uploads.
func uploadKey(path, digest string) string { return path + "\x00" + digest }

// HarnessRemoveOpID is the operation a person's delete of a seat's harness
// file, or of one entry of it, is published under: the request that asked it
// (ask, its transport's key), who asked and what it names, minted at the
// request's own instant, so the request sent again is the same operation and
// any other delete another.
func HarnessRemoveOpID(asked time.Time, ask string, by iam.Actor, handle, harness, path, entry string) string {
	return statelog.DeriveOpID(asked, "executor-harness-remove", "crewlet.executor", ask,
		string(by.Kind), by.Name, by.OperatorID, handle, harness, path, entry)
}

// RemoveHarnessFile removes one of a seat's harness files, and every entry of
// the set's indexes that names it; and, in the one record, every file at or under
// with: those that mean nothing without it. A file the set does not hold is
// [ErrNotFound].
func (w *Writer) RemoveHarnessFile(ctx context.Context, c Call,
	handle, harness, path string, with []string) (HarnessResult, error) {

	return w.writeHarness(ctx, c, handle, harness, harnessWrite{op: OpHarnessRemove,
		plan: func(p *harnessPlanner) error { return p.removeFile(path, with) }})
}

// RemoveHarnessEntry removes one entry of a seat's harness file, as the
// file's format keys it; a file left with no entry goes, and with it every
// index entry naming it. A file or an entry the set does not hold is
// [ErrNotFound].
func (w *Writer) RemoveHarnessEntry(ctx context.Context, c Call,
	handle, harness, path, key string) (HarnessResult, error) {

	return w.writeHarness(ctx, c, handle, harness, harnessWrite{op: OpHarnessRemoveEntry,
		plan: func(p *harnessPlanner) error { return p.removeEntry(path, key) }})
}

// harnessWrite is one write of a set: what it does and how it plans that from a
// snapshot, and of an apply its turn, the operation it yields to
// ([HarnessTurn.Unless]), when a late one was filed ([HarnessTurn.FiledAt]) and
// what its capture uploaded.
type harnessWrite struct {
	op      OpKind
	plan    func(*harnessPlanner) error
	turn    *executorkeep.TurnProvenance
	unless  string
	launch  string // the job's whose saved copies the plan is judged against, "" for none
	filedAt time.Time
	uploads harnessUploads
}

// harnessUploads is what one write of a set has uploaded: each object by
// [uploadKey], its capture's among them, and the sealed bytes of all but the
// stores, which the capture alone seals.
type harnessUploads struct {
	sealed map[string]executorkeep.SealedObject
	text   int64
}

// room refuses [ErrConflict] n objects more, of size sealed bytes, where the
// write would pass what its window holds ([HarnessWriteMaxObjects]). THE FIRST
// PLAN ALWAYS FITS, one set beside its capture's: only a write that others kept
// landing before, each time with much of the set to merge and seal again, gets
// here, and its capture waits whole as after [harnessRounds] plans.
func (u *harnessUploads) room(ctx context.Context, handle, harness string, n int, size int64) error {
	if n == 0 || len(u.sealed)+n <= HarnessWriteMaxObjects && u.text+size <= harnessWriteTextMaxBytes {
		return nil
	}
	log.WarnContext(ctx, "executor_harness_uploads_spent", "handle", handle, "harness", harness,
		"objects", len(u.sealed), "bytes", u.text, "more_objects", n, "more_bytes", size)
	return fmt.Errorf("%w: %s's %s files, with %d objects uploaded over its plans, %d bytes of text, and %d more "+
		"to upload, %d bytes: one write uploads at most %d objects and %d bytes, so that its record lands while it "+
		"may still name the first; write again from a fresh read of the set", ErrConflict, handle, harness,
		len(u.sealed), u.text, n, size, HarnessWriteMaxObjects, harnessWriteTextMaxBytes)
}

// writeHarness is every harness write: plan from a snapshot, keep what the
// record has no room for in objects, publish under a decide holding the
// snapshot to the plan's, and plan again on a lost race. One whose operation to
// yield to has landed is answered [errHarnessYields].
func (w *Writer) writeHarness(ctx context.Context, c Call, handle, harness string, write harnessWrite) (
	HarnessResult, error) {

	op, turn, unless := write.op, write.turn, write.unless
	if err := c.validate(); err != nil {
		return HarnessResult{}, err
	}
	if err := checkHarness(handle, harness); err != nil {
		return HarnessResult{}, err
	}
	if len(c.By.Name) > executorkeep.ActorMaxBytes {
		return HarnessResult{}, invalid("the actor %q is past the %d bytes a harness file's row names its "+
			"writer in", c.By.Name, executorkeep.ActorMaxBytes)
	}
	objects := w.objects
	if objects == nil {
		return HarnessResult{}, ErrNoObjects
	}
	subject, scope := HarnessSubject(handle, harness), harnessScope(handle)
	uploaded := &harnessUploads{sealed: map[string]executorkeep.SealedObject{}, text: write.uploads.text}
	maps.Copy(uploaded.sealed, write.uploads.sealed)
	turnID := ""
	if turn != nil {
		turnID = turn.Turn
	}
	held := map[objstore.Key]bool{}
	for range harnessRounds {
		opening, reached := w.db.Opening(), w.publisher.Reached()
		snap, err := w.harnessSnapshot(ctx, handle, harness, turnID, write.launch)
		if err != nil {
			return HarnessResult{}, err
		}
		if !write.filedAt.IsZero() && !jobSince(snap.removedAt, c.OpID, unless) {
			return HarnessResult{}, fmt.Errorf("%w: %s's %s files, removed at %s", ErrSeatRemoved, handle, harness,
				snap.removedAt.Format(time.RFC3339))
		}
		if turn != nil {
			// WHAT THE TURN READ IS NEVER UNSAID: a take that read nothing, or a
			// second job's that used no web tool, knows less than the first's.
			said := *turn
			said.Outside, said.Web = said.Outside || snap.basis.outside, said.Web || snap.basis.web
			turn = &said
		}
		planner, record, err := w.planHarness(ctx, c, harnessPlanner{ctx: ctx, objects: objects, formats: w.formats,
			snap: snap, turn: turn, op: op, filedAt: write.filedAt}, write.plan, uploaded)
		if err != nil {
			return w.landedUnplanned(ctx, c, op, subject, scope, unless, err)
		}
		out := HarnessResult{LeftOut: record.LeftOut, RecordsKept: planner.recordsKept, Standing: planner.answers}
		// A SAVE THAT CHANGES NOTHING PUTS NOTHING ON THE LOG: one asked again for a
		// text its answer lost, or a file as its job saved it last.
		if (op != OpHarnessApply || record.savesNothing()) &&
			len(record.Put)+len(record.Remove)+len(record.UnmergedGone) == 0 {
			// Its answer is what stands: never as of before the job's own last save.
			var covered bool
			switch covered, err = w.publisher.Covers(ctx, subject.framework(), c.OpID, reached); {
			case err != nil:
				return HarnessResult{}, err
			case !covered, w.db.Opening() != opening:
				continue // or these rows may be a snapshot's, which end before what was reached
			}
			out.Result, out.Recorded = statelog.Result{Outcome: statelog.OutcomeApplied, OpID: c.OpID}, true
			return out, nil
		}
		// BEFORE THE DECISION, which holds the write authority and asks no store.
		if err = storesHeld(ctx, objects, record, write.uploads.sealed, held); err != nil {
			return w.landedUnplanned(ctx, c, op, subject, scope, unless, err)
		}
		// THE APPLY'S OWN TEST, here: a record it would refuse lands as a
		// no-op every node agrees on, so a plan that fails it is this
		// writer's fault and is said, never published.
		if err = harnessWellFormed(op, record); err != nil {
			return HarnessResult{}, err
		}
		res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
			func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
				// DECIDED HERE, WHERE NOTHING RACES IT: landing between this and
				// the append, the other operation loses this one its subject,
				// and it decides again. Landing after it, the other replaces
				// what this one named, which is the right word last.
				if unless != "" {
					landed, landedErr := opLanded(ctx, tx, unless)
					if landedErr != nil {
						return statelog.Decision{}, landedErr
					}
					if landed {
						return statelog.Decision{}, errHarnessYields
					}
				}
				now, decideErr := readHarnessBasis(ctx, tx, handle, harness, turnID, write.launch)
				if decideErr != nil {
					return statelog.Decision{}, decideErr
				}
				if !now.equal(snap.basis) {
					return statelog.Decision{}, errHarnessReplan
				}
				at := w.now()
				if staleErr := freshUploads(record, uploaded.sealed, at); staleErr != nil {
					return statelog.Decision{}, staleErr
				}
				return decision(stamp, c.By, subject, op, scope, c.OpID, record, at)
			}))
		if errors.Is(err, errHarnessReplan) || errors.Is(err, ErrConflict) {
			continue
		}
		out.Result = res
		if err != nil || res.Outcome != statelog.OutcomeApplied {
			return out, err
		}
		out.Recorded, err = w.harnessRecorded(ctx, record)
		return out, err
	}
	return HarnessResult{}, fmt.Errorf("%w: %s's %s files, over %d plans: another run or a person "+
		"kept writing them; write again once they settle, from a fresh read of the set", ErrConflict,
		handle, harness, harnessRounds)
}

// jobSince reports whether the job a late apply is of started after its seat
// was removed at removedAt, zero for never. The instant is its operation's, the
// job's launch, or the earlier of that and the one it yields to: past the
// ledger's horizon an operation is minted afresh, and still names the job's own.
func jobSince(removedAt time.Time, opID, unless string) bool {
	if removedAt.IsZero() {
		return true
	}
	started, ok := statelog.OpMintedAt(opID)
	if final, named := statelog.OpMintedAt(unless); named && final.Before(started) {
		started = final
	}
	return ok && started.After(removedAt)
}

// storesHeld refuses [ErrObjectNotHeld] a record naming a store's object its
// capture sealed that objects does not hold: a capture may have waited while the
// fleet moved to another object store, and the row it replaces names one that
// opens. A store alone: a text file's object is read back for its merge, or was
// put by this write. held is what an earlier round's plan was told.
func storesHeld(ctx context.Context, objects HarnessObjects, record HarnessFiles,
	sealed map[string]executorkeep.SealedObject, held map[objstore.Key]bool) error {
	for _, put := range record.Put {
		from, brought := sealed[uploadKey(put.Path, put.Digest)]
		key := from.Object.Key
		if !put.Binary || !brought || put.Object != key.String() || held[key] {
			continue
		}
		holds, err := objects.HoldsHarnessObject(ctx, key)
		switch {
		case err != nil:
			return fmt.Errorf("executordomain: ask whether the object store holds %s's %s file %q: %w",
				record.Handle, record.Harness, put.Path, err)
		case !holds:
			return fmt.Errorf("%w: %s's %s file %q, object %s", ErrObjectNotHeld, record.Handle, record.Harness,
				put.Path, key)
		}
		held[key] = true
	}
	return nil
}

// freshUploads refuses [ErrUploadStale] a record naming an object this write
// brings, its capture's or its own, minted longer than [objstore.RecordWithin]
// before at (ADR-0027). One a row of the set names already is not judged: the
// row keeps it.
func freshUploads(record HarnessFiles, uploaded map[string]executorkeep.SealedObject, at time.Time) error {
	for _, put := range record.Put {
		sealed, brought := uploaded[uploadKey(put.Path, put.Digest)]
		if !brought || put.Object != sealed.Object.Key.String() {
			continue
		}
		if age := at.Sub(sealed.Object.Key.Minted()); age > objstore.RecordWithin {
			return fmt.Errorf("%w: %s's %s file %q names object %s, minted %s ago, and a record names an upload "+
				"at most %s after it", ErrUploadStale, record.Handle, record.Harness, put.Path, put.Object,
				age.Truncate(time.Second), objstore.RecordWithin)
		}
	}
	return nil
}

// planHarness is a write's plan over the snapshot from holds, and the record it
// comes to, packed.
func (w harnessPlans) planHarness(ctx context.Context, c Call, from harnessPlanner, edit func(*harnessPlanner) error,
	uploaded *harnessUploads) (*harnessPlanner, HarnessFiles, error) {
	// A CROWDED CHANGE IS PLANNED AGAIN WITHOUT IT, from the snapshot,
	// so nothing the plan did for it stays: a file it evicted or an
	// index entry it unlinked. Each round marks a file no earlier one
	// did ([harnessPlanner.noRoom]), or one whose stored copy, unlinked,
	// was crowded too and is then left as stored (storedStays): a round
	// marking nothing new is refused, so the rounds end by construction.
	// A CHANGE LEFT OUT PLANS THE REST AGAIN TOO, for what it holds of the
	// turn ([turnLosses]), which only grows.
	noRoom, storedStays := map[string]bool{}, map[string]bool{}
	losses := &turnLosses{files: map[string]executorkeep.LeftOut{}, full: map[string]bool{}}
	for {
		losses.grew = false
		planner := from
		planner.contents, planner.noRoom, planner.storedStays = map[string]string{}, noRoom, storedStays
		planner.losses = losses
		if err := planner.pinStayed(); err != nil {
			return nil, HarnessFiles{}, err
		}
		if err := edit(&planner); err != nil {
			return nil, HarnessFiles{}, err
		}
		if losses.grew {
			continue
		}
		if err := planner.finish(); err != nil {
			return nil, HarnessFiles{}, err
		}
		record, crowded, err := w.packHarness(ctx, c, from.objects, &planner, uploaded)
		if err != nil {
			return nil, HarnessFiles{}, err
		}
		if losses.grew {
			continue
		}
		if crowded == "" {
			return &planner, record, nil
		}
		marks := len(noRoom) + len(storedStays)
		if noRoom[crowded] {
			storedStays[crowded] = true
		}
		noRoom[crowded] = true
		lost := planner.changes[crowded]
		losses.holds = losses.holds || lost.Left(planner.leftFor(lost, executorkeep.LeftNoRoom), 0).Holds()
		if len(noRoom)+len(storedStays) == marks {
			return nil, HarnessFiles{}, fmt.Errorf("executordomain: planning %s's %s files: %q crowds the "+
				"record again with nothing newly left out, so planning again would loop", from.snap.set.Handle,
				from.snap.set.Harness, crowded)
		}
	}
}

// landedUnplanned is a write whose plan failed with planErr, or named an object
// its store does not hold ([storesHeld]): that error, unless
// it is an apply whose earlier copy had landed, answered as one that collapsed,
// since a caller told of the failure would name files the set keeps. The
// publisher reads the ledger before it asks for a decision
// ([statelog.SnapshotRows.Snapshot]), so a held operation answers and any other
// meets the plan's error. Only here: a plan that succeeds asks nothing. One that
// yields to an operation that landed needs no plan either ([errHarnessYields]).
func (w *Writer) landedUnplanned(ctx context.Context, c Call, op OpKind, subject Subject, scope ScopeSet,
	unless string, planErr error) (HarnessResult, error) {
	if op != OpHarnessApply {
		return HarnessResult{}, planErr
	}
	switch lands, err := w.lands(ctx, unless); {
	case err != nil:
		return HarnessResult{}, errors.Join(planErr, err)
	case lands:
		return HarnessResult{}, errHarnessYields
	}
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(*sql.Tx, statelog.Stamp) (statelog.Decision, error) { return statelog.Decision{}, planErr }))
	if err != nil || !res.Collapsed ||
		(res.Outcome != statelog.OutcomeApplied && res.Outcome != statelog.OutcomePending) {
		return HarnessResult{}, planErr
	}
	return HarnessResult{Result: res}, nil
}

// harnessSnap is one snapshot of a set: its rows, the basis a plan made from
// them is held to, and when the seat was last removed, zero for never, which
// moves with the basis' own removal.
type harnessSnap struct {
	set       HarnessSet
	unmerged  []unmergedRow // contents left out
	saved     map[string]savedRow
	basis     harnessBasis
	removedAt time.Time
}

// harnessBasis is what a plan is a function of: every file's version, the seat's
// removal, and what each was last changed as of. Equal bases are equal sets, so
// one plan stands for both.
type harnessBasis struct {
	removal  int64
	versions []harnessFileVersion

	// turns is the instant each turn the entries name is as of, and lost that of
	// each file the set lost, by path ([harnessPlanner.since]).
	turns, lost map[string]int64

	// deletes is where a person last deleted each file, or an entry of it.
	deletes map[string]harnessDelete

	// unmerged is the position each text no run has merged was kept at.
	unmerged map[HarnessUnmergedText]int64

	// saved is the position each file its job saved was saved at, by path.
	saved map[string]int64

	// outside and web are what the set's row of the writing turn says it read.
	outside, web bool
}

// harnessFileVersion is one file's path, the position that last wrote it, and the
// instant it was last changed as of: a late record's filing, or the record's own.
type harnessFileVersion struct {
	path    string
	version int64
	asOf    int64
}

// readHarnessVersion is the version of one file, and whether the set holds it.
func readHarnessVersion(ctx context.Context, tx *sql.Tx, handle, harness, path string) (harnessFileVersion, bool,
	error) {

	var v harnessFileVersion
	err := tx.QueryRowContext(ctx, harnessFileVersionStatement, handle, harness, path).Scan(&v.path, &v.version, &v.asOf)
	if errors.Is(err, sql.ErrNoRows) {
		return harnessFileVersion{}, false, nil
	}
	return v, err == nil, err
}

func (b harnessBasis) equal(o harnessBasis) bool {
	return b.removal == o.removal && b.outside == o.outside && b.web == o.web &&
		slices.Equal(b.versions, o.versions) && maps.Equal(b.turns, o.turns) && maps.Equal(b.lost, o.lost) &&
		maps.Equal(b.deletes, o.deletes) &&
		maps.Equal(b.unmerged, o.unmerged) && maps.Equal(b.saved, o.saved)
}

// harnessSnapshot reads a set, what launch's job saved of it, and its basis for
// turn's write ("" for none's) in one transaction of this node's rows.
func (w *Writer) harnessSnapshot(ctx context.Context, handle, harness, turn, launch string) (harnessSnap, error) {
	var snap harnessSnap
	err := w.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		if snap.set, err = readHarnessSet(ctx, tx, handle, harness, harnessSetStatement); err != nil {
			return err
		}
		if snap.unmerged, err = readHarnessUnmerged(ctx, tx, handle, harness); err != nil {
			return err
		}
		if snap.saved, err = readHarnessSaved(ctx, tx, handle, harness, launch); err != nil {
			return err
		}
		if snap.removedAt, err = readRemovedAt(ctx, tx, handle); err != nil {
			return err
		}
		snap.basis, err = readHarnessBasis(ctx, tx, handle, harness, turn, launch)
		return err
	})
	if err != nil {
		return harnessSnap{}, fmt.Errorf("executordomain: read %s's %s files: %w", handle, harness, err)
	}
	return snap, nil
}

// readRemovedAt is the broker instant handle's rows were last removed at, zero
// for a seat never removed.
func readRemovedAt(ctx context.Context, tx *sql.Tx, handle string) (time.Time, error) {
	var at int64
	switch err := tx.QueryRowContext(ctx, removalAtStatement, handle).Scan(&at); {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("executordomain: read seat %s's removal: %w", handle, err)
	}
	return store.DecodeTime(at), nil
}

// readHarnessBasis is a set's basis for a write of turn, of launch's job, in tx.
func readHarnessBasis(ctx context.Context, tx *sql.Tx, handle, harness, turn, launch string) (harnessBasis, error) {
	removal, err := readRemoval(ctx, tx, handle)
	if err != nil {
		return harnessBasis{}, err
	}
	b := harnessBasis{removal: removal}
	if turn != "" {
		switch said, turnErr := scanHarnessTurn(tx.QueryRowContext(ctx, harnessTurnStatement, handle, harness,
			turn)); {
		case turnErr == nil:
			b.outside, b.web = said.Outside, said.Web
		case !errors.Is(turnErr, sql.ErrNoRows):
			return harnessBasis{}, turnErr
		}
	}
	rows, err := tx.QueryContext(ctx, harnessVersionsStatement, handle, harness)
	if err != nil {
		return harnessBasis{}, err
	}
	for rows.Next() {
		var v harnessFileVersion
		if err = rows.Scan(&v.path, &v.version, &v.asOf); err != nil {
			_ = rows.Close()
			return harnessBasis{}, err
		}
		b.versions = append(b.versions, v)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return harnessBasis{}, err
	}
	texts, err := readHarnessUnmerged(ctx, tx, handle, harness)
	if err != nil {
		return harnessBasis{}, err
	}
	b.unmerged = make(map[HarnessUnmergedText]int64, len(texts))
	for _, u := range texts {
		b.unmerged[u.key()] = u.version
	}
	saved, err := readHarnessSaved(ctx, tx, handle, harness, launch)
	if err != nil {
		return harnessBasis{}, err
	}
	b.saved = make(map[string]int64, len(saved))
	for path, row := range saved {
		b.saved[path] = row.version
	}
	if b.turns, err = readHarnessInstants(ctx, tx, harnessTurnsAsOfStatement, handle, harness); err != nil {
		return harnessBasis{}, err
	}
	if b.lost, err = readHarnessInstants(ctx, tx, harnessRemovalsStatement, handle, harness); err != nil {
		return harnessBasis{}, err
	}
	b.deletes, err = readHarnessDeletes(ctx, tx, handle, harness)
	return b, err
}

// readHarnessInstants is what statement answers of a set, an instant by its key:
// each turn's ([harnessTurnsAsOfStatement]), or each file's the set lost and still
// keeps one for ([harnessRemovalsStatement]).
func readHarnessInstants(ctx context.Context, tx *sql.Tx, statement, handle, harness string) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, statement, handle, harness)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var at int64
		if err = rows.Scan(&key, &at); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[key] = at
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// harnessRecorded reports whether the set holds every file record wrote, at
// its digest and executable bit, and none it removed, and every unmerged text it
// kept, and none it dropped. Not its unloaded bit,
// which follows from its path alone, as each runner's row declares it.
func (w *Writer) harnessRecorded(ctx context.Context, record HarnessFiles) (bool, error) {
	recorded := true
	err := w.db.Read(ctx, func(tx *sql.Tx) error {
		recorded = true
		for _, put := range record.Put {
			f, err := scanHarnessFile(tx.QueryRowContext(ctx, harnessFileStatement, record.Handle, record.Harness,
				put.Path), record.Handle, record.Harness)
			if errors.Is(err, sql.ErrNoRows) || (err == nil &&
				(f.Digest != put.Digest || f.Executable != put.Executable)) {
				recorded = false
				return nil
			}
			if err != nil {
				return err
			}
		}
		for _, path := range record.Remove {
			_, held, err := readHarnessVersion(ctx, tx, record.Handle, record.Harness, path)
			if err != nil {
				return err
			}
			if held {
				recorded = false
				return nil
			}
		}
		texts, err := readHarnessUnmerged(ctx, tx, record.Handle, record.Harness)
		held := map[HarnessUnmergedText]bool{}
		for _, u := range texts {
			held[u.key()] = true
		}
		recorded = !slices.ContainsFunc(record.UnmergedGone, func(k HarnessUnmergedText) bool { return held[k] }) &&
			!slices.ContainsFunc(record.Unmerged, func(u HarnessUnmerged) bool { return !held[u.key()] })
		return err
	})
	return recorded, err
}

// packHarness is the plan as one record within [MaxRecordBytes]: each file's
// content inline up to [HarnessInlineMaxBytes], then, while the record encodes
// past the bound, the largest inline content moved into an object; and where
// every content is in one and it is still past, the largest change left out
// ([executorkeep.LeftNoRoom]), or the write refused when it is no apply.
//
// SIZED BEFORE ANYTHING IS UPLOADED, so a plan uploads what its record names and
// no more: one planned again without a crowded change has other index texts.
//
// CROWDED NAMES THAT CHANGE, not an error: the caller plans the change again
// without it ([harnessPlanner.noRoom]), so it never leaves the writer. So it does
// where p's losses grew ([harnessPlanner.standsFull]).
func (w harnessPlans) packHarness(ctx context.Context, c Call, objects HarnessObjects, p *harnessPlanner,
	uploaded *harnessUploads) (record HarnessFiles, crowded string, err error) {

	record = HarnessFiles{Handle: p.snap.set.Handle, Harness: p.snap.set.Harness,
		Turn: p.turn, Remove: p.removes, AsOf: p.filedAt,
		Unmerged: slices.Clone(p.unmerged), UnmergedAgain: p.unmergedAgain,
		ByPerson:    p.op != OpHarnessApply && len(p.removes) > 0,
		SeenRemoval: p.snap.basis.removal}
	names := func(put *HarnessPut, sealed executorkeep.SealedObject) {
		put.Content, put.Object, put.ObjectHash = "", sealed.Object.Key.String(), string(sealed.Object.Hash)
		put.ObjectSize, put.ContentKey = sealed.Object.Size, sealed.ContentKey
	}
	// toUpload is each content the record names in an object not uploaded yet, by
	// its put's index: named meanwhile by a key and a hash as long as its own.
	toUpload := map[int]string{}
	putObject := func(i int) {
		put := &record.Put[i]
		sealed, ok := uploaded.sealed[uploadKey(put.Path, put.Digest)]
		if !ok {
			toUpload[i] = put.Content
			sealed.Object = objstore.Object{Key: objstore.KeyAt(w.now()), Hash: objstore.Hash(put.Digest)}
			sealed.ContentKey, sealed.Object.Size = objects.HarnessFileSealed(put.Size)
		}
		names(put, sealed)
	}
	for _, planned := range p.puts {
		if st := planned.store; st != nil {
			record.Put = append(record.Put, HarnessPut{Path: planned.path, Kind: planned.kind,
				Format: planned.format, Digest: st.digest, Size: st.size, Executable: planned.executable,
				Unloaded: planned.unloaded, Binary: true, Object: st.object.Object.Key.String(),
				ObjectHash: string(st.object.Object.Hash), ObjectSize: st.object.Object.Size,
				ContentKey: st.object.ContentKey, Entries: planned.entries})
			continue
		}
		record.Put = append(record.Put, HarnessPut{Path: planned.path, Kind: planned.kind, Format: planned.format,
			Digest: executorkeep.FileDigest(planned.content), Size: int64(len(planned.content)),
			Executable: planned.executable, Unloaded: planned.unloaded, Content: planned.content,
			Entries: planned.entries})
		if encodedLen(planned.content) > HarnessInlineMaxBytes {
			putObject(len(record.Put) - 1)
		}
	}
	record.Wide = record.isWide()
	for {
		record.UnmergedGone, record.UnmergedYielded, record.LeftOut = p.roomForUnmerged(record.Unmerged)
		record.Saved = p.savedWith(record.Unmerged)
		var size int
		if size, err = w.harnessRecordSize(c, p.op, record); err != nil {
			return HarnessFiles{}, "", err
		}
		if size <= MaxRecordBytes {
			record.Unmerged = append(record.Unmerged, p.spare(record, size)...)
			break
		}
		// EACH MOVE IS SIZED BY ITS OWN PUT, and the whole record encoded again only
		// once they should do: encoded for every file of a full set, and again in
		// every plan, one write took minutes.
		moved := false
		for i := largestInline(record.Put); i >= 0 && size > MaxRecordBytes; i = largestInline(record.Put) {
			size -= putSize(record.Put[i])
			putObject(i)
			size, moved = size+putSize(record.Put[i]), true
		}
		if moved {
			continue
		}
		// BEFORE A CHANGE THAT CAN LAND IS LEFT OUT for one that could not.
		if n := len(record.Unmerged); n > 0 {
			at := p.leastUnmerged(record.Unmerged)
			if u := record.Unmerged[at]; p.replaces(u.key()) {
				p.standsFull(u.Path)
				return HarnessFiles{}, "", nil
			}
			record.Unmerged = slices.Delete(record.Unmerged, at, at+1)
			continue
		}
		if p.op != OpHarnessApply || len(record.Put) == 0 {
			return HarnessFiles{}, "", invalid("the change to %s's %s files is %d bytes as one record with "+
				"every content in an object, past the log's %d", record.Handle, record.Harness, size,
				MaxRecordBytes)
		}
		return HarnessFiles{}, record.Put[largestPut(record.Put)].Path, nil
	}
	var text int64
	for i := range toUpload {
		text += record.Put[i].ObjectSize
	}
	if err = uploaded.room(ctx, record.Handle, record.Harness, len(toUpload), text); err != nil {
		return HarnessFiles{}, "", err
	}
	for _, i := range slices.Sorted(maps.Keys(toUpload)) {
		put := &record.Put[i]
		sealed, putErr := objects.PutHarnessFile(ctx, record.Handle, record.Harness, put.Path, toUpload[i])
		if putErr != nil {
			return HarnessFiles{}, "", putErr
		}
		uploaded.sealed[uploadKey(put.Path, put.Digest)] = sealed
		uploaded.text += sealed.Object.Size
		names(put, sealed)
	}
	return record, "", nil
}

// largestPut is the put whose path and entries take most of a record.
func largestPut(puts []HarnessPut) int {
	at, most := 0, -1
	for i, p := range puts {
		if n := len(p.Path) + entriesSize(p.Entries); n > most {
			at, most = i, n
		}
	}
	return at
}

// harnessRecordSize is what record encodes to as the log would take it, under
// the longest writer and generation a stamp names.
func (w harnessPlans) harnessRecordSize(c Call, op OpKind, record HarnessFiles) (int, error) {
	stamp := statelog.Stamp{Writer: strings.Repeat("n", 128), Gen: math.MaxUint32}
	decided, err := decision(stamp, c.By, HarnessSubject(record.Handle, record.Harness), op,
		harnessScope(record.Handle), c.OpID, record, w.now())
	if err != nil {
		return 0, err
	}
	return len(decided.Payload), nil
}

// putSize is what put takes of its record, encoded.
func putSize(put HarnessPut) int {
	raw, _ := json.Marshal(put) // strings and numbers cannot fail to encode
	return len(raw)
}

// largestInline is the put with the most content inline, -1 where none is.
func largestInline(puts []HarnessPut) int {
	at, most := -1, -1
	for i, put := range puts {
		if put.Inline() && len(put.Content) > most {
			at, most = i, len(put.Content)
		}
	}
	return at
}

// entriesSize is about what a put's entries take of its record.
func entriesSize(groups []HarnessEntries) int {
	n := 0
	for _, g := range groups {
		n += len(g.Turn) + 16
		for _, k := range g.Keys {
			n += len(k) + 3
		}
	}
	return n
}

// harnessPlanner decides one change to a set from one snapshot: the files it
// writes, the paths it removes, and what it leaves out.
type harnessPlanner struct {
	ctx     context.Context
	objects HarnessObjects
	formats executorkeep.Formats
	snap    harnessSnap
	turn    *executorkeep.TurnProvenance
	op      OpKind
	filedAt time.Time // a late capture's ([HarnessTurn.FiledAt])

	// contents is each stored file's content read so far, by path.
	contents map[string]string

	puts    []plannedPut
	removes []string
	leftOut executorkeep.LeftOuts

	// recordsKept is each file still holding a deleted skill's record that the
	// change could not read, key or judge ([harnessPlanner.forgetSkill]).
	recordsKept []string

	// gone is every path the change removed or left out with none stored:
	// what the index rule unlinks.
	gone map[string]bool

	// noRoom is every path an earlier plan of the change could not fit in one
	// record ([executorkeep.LeftNoRoom]): this plan never writes the change's
	// copy, so it takes no room of the set's ([harnessPlanner.write]), and
	// saidNoRoom is each of them it has named. Its stored copy is still
	// unlinked of what the change removed ([harnessPlanner.finish]), unless
	// that copy was crowded too (storedStays); unlinking marks it in
	// fromStored, the one write of a noRoom path.
	noRoom, saidNoRoom, storedStays, fromStored map[string]bool

	// pins is every file an entry of a storedStays index names: its eviction,
	// or its going once unlinking empties it, is kept out of the plan too,
	// named [executorkeep.LeftNoRoom], so that index, left as stored, names no
	// file the set no longer keeps. A turn's removals are all held by then
	// ([turnLosses]), and a person's delete never crowds a record.
	pins map[string]bool

	// losses is what earlier plans of the turn's change left out of it, and
	// standing every file of this one that stands as stored for it: an index's
	// line naming one stands too ([harnessPlanner.stands]).
	losses   *turnLosses
	standing map[string]bool

	// changes is each file of the turn's, by path, and archived each SKILL.md the
	// turn removed that stands: its skill's record stands with it.
	changes  map[string]executorkeep.FileChange
	archived map[string]bool

	// kept is [HarnessTurn.Together].
	kept []executorkeep.Together

	// unmerged is each text of the turn's to keep beside the set, unkept each that
	// has no room there, unmergedAgain each the set keeps already, unmergedGone each
	// kept one that goes whatever the record carries, unmergedLanded each the job says it
	// merged, which stays where a text of the turn's is kept nowhere (nowhere, for a
	// person's delete), and unmergedStay the rest, oldest first
	// ([harnessPlanner.roomForUnmerged]). drafts is each older text of the job's that one
	// of its texts here replaces, by path, but where one is kept nowhere, of this capture
	// or of another (waits: [HarnessJob.Waits]). lostText is each file merged
	// by entry of which a text the turn wrote is not kept ([harnessPlanner.overtaken]).
	unmerged, unkept             []HarnessUnmerged
	unmergedAgain, unmergedGone  []HarnessUnmergedText
	unmergedStay, unmergedLanded []unmergedRow
	nowhere, waits               bool
	drafts                       map[string]unmergedRow
	lostText                     map[string]bool

	// saved is what the record says of its job's copies, and replaced each stored
	// text the job's agent wrote over having seen it, not said to be merged; mergedOver
	// is each note's said to be, kept beside the set only while a note is kept nowhere
	// ([harnessPlanner.spare]).
	saved                *HarnessSaved
	replaced, mergedOver []HarnessUnmerged

	// known is the position up to which the turn knows of a person's deletes at each
	// of its paths, and deletes the one that holds each change of it back
	// ([harnessPlanner.deletesHeld]).
	known, deletes map[string]int64

	// untold is where a person deleted each file its run had and does not know of
	// ([harnessPlanner.had]).
	untold map[string]int64

	// linesKept is each line of an index its job's copy lost and the set keeps, by the
	// index's path ([harnessPlanner.withoutLostLines]).
	linesKept map[string][]executorkeep.EntryDigest

	// answers is each file that stands as stored for a running job's save.
	answers []HarnessStanding
}

// turnLosses is what plans of one turn's change, from one snapshot, could not
// keep of it: each file, named the same by every later plan, and whether one
// holds the turn's removals ([executorkeep.LeftOutReason.HoldsRemovals]), whose
// text may stand in that file alone. IT ONLY GROWS, by a file of the turn's at
// a time, so the plans end: two for most losses, one more for a file the
// removals held then leave no room for.
type turnLosses struct {
	files map[string]executorkeep.LeftOut
	holds bool
	grew  bool

	// full is each file among them that stands since the text the turn's was to
	// replace has no room beside the set ([harnessPlanner.keepUnmerged]).
	full map[string]bool
}

// lose leaves f, a change of the turn's, out for why, for this plan and every
// later one; a state file for being one, which holds nothing.
func (p *harnessPlanner) lose(f executorkeep.FileChange, why executorkeep.LeftOutReason, size int64) {
	p.loseFor(f, p.leftFor(f, why), size)
}

// leftFor is why f, not kept for why, is named ([executorkeep.FileChange.LeftFor]).
func (p *harnessPlanner) leftFor(f executorkeep.FileChange, why executorkeep.LeftOutReason) executorkeep.LeftOutReason {
	return f.LeftFor(why, executorkeep.WrittenAgain(p.kept, f.Path))
}

// loseFor is lose for a reason that is not f's own.
func (p *harnessPlanner) loseFor(f executorkeep.FileChange, why executorkeep.LeftOutReason, size int64) {
	if f.StateFile {
		why, size = executorkeep.LeftStateFile, 0
	}
	p.leaveSized(f.Path, why, size)
	if _, known := p.losses.files[f.Path]; known {
		return
	}
	p.losses.files[f.Path] = f.Left(why, size)
	p.losses.holds = p.losses.holds || !f.Removed() && f.Left(why, size).Holds()
	p.losses.grew = true
}

// held names f, a file the turn removed, kept as stored where the turn's
// removals are held, and reports whether it is.
func (p *harnessPlanner) held(f executorkeep.FileChange) bool {
	if !p.losses.holds || !f.Removed() || f.Base == nil {
		return false
	}
	if p.stored(f.Path) != nil {
		p.leave(f.Path, executorkeep.LeftRemovalHeld)
	}
	return true
}

// stand fills standing, as this plan starts: every change of t's the take or
// an earlier plan left out, and every removal held.
func (p *harnessPlanner) stand(t HarnessTurn) {
	p.losses.holds = p.losses.holds || t.LeftOut.HoldRemovals()
	p.standing = maps.Clone(p.noRoom)
	p.changes, p.archived, p.kept = map[string]executorkeep.FileChange{}, map[string]bool{}, t.Together
	p.lostText = map[string]bool{}
	for _, f := range t.LeftOut.Files {
		p.standing[f.Path] = true
	}
	for lost := range p.losses.files {
		p.standing[lost] = true
	}
	for _, f := range t.Files {
		p.changes[f.Path] = f
		if !f.Removed() {
			continue
		}
		p.standing[f.Path] = p.standing[f.Path] || p.losses.holds
		p.archived[f.Path] = p.standing[f.Path] && path.Base(f.Path) == executorkeep.SkillFile
	}
}

// stands is [executorkeep.Stands] for the file at path in format f: an index's
// line stands with the file it names, and is not added where that one is gone
// ([harnessPlanner.noteGone]), a removed record of a skill with that skill, any change to
// the record of one the turn removed that stands (it would call a live skill
// archived), and every entry removed where the turn's removals are held, which sets
// held.
func (p *harnessPlanner) stands(path string, f executorkeep.Format, held *bool) executorkeep.Stands {
	return func(e executorkeep.Entry, removed bool) bool {
		if index, ok := f.(executorkeep.Index); ok {
			if target, names := index.Refers(path, e); names && (p.standing[target] || !removed && p.noteGone(path, target)) {
				return true
			}
		}
		if records, ok := f.(executorkeep.SkillRecords); ok &&
			(removed && p.skillStands(records, e.Key, p.standing) || p.skillStands(records, e.Key, p.archived)) {
			return true
		}
		*held = *held || removed && p.losses.holds
		return removed && p.losses.holds
	}
}

// noteGone reports whether a person deleted the note the index at path names, unknown to the
// turn, which writes no other there: its line alone would name none until the note is
// written again, which brings the line ([harnessPlanner.linesAgain]).
func (p *harnessPlanner) noteGone(path, note string) bool {
	_, writes := p.changes[note]
	return !writes && p.stored(note) == nil && p.snap.basis.deletes[note].file > p.known[path]
}

// skillStands reports whether a skill records keys by name holds a file of
// standing, which stand as stored; one whose name cannot be read may be it.
func (p *harnessPlanner) skillStands(records executorkeep.SkillRecords, name string, standing map[string]bool) bool {
	for file, stands := range standing {
		if !stands {
			continue
		}
		dir, ok := executorkeep.SkillDir(file, func(q string) bool { return p.storedSkill(q) != nil })
		if !ok {
			continue
		}
		if n, known := p.skillName(records, p.storedSkill(dir+"/"+executorkeep.SkillFile)); !known || n == name {
			return true
		}
	}
	return false
}

// splitSkills is every file of t's in a skill another turn or a person changed
// since t's box was given it: a file of it is stored otherwise than the turn was
// given it and left it, or was added. A SKILL IS ONE ENTRY
// ([executorkeep.SkillFile]), so the whole of it stands as stored: one run's
// SKILL.md beside another's script is a skill neither wrote. None where t does
// not say what else its box was given of the skills ([HarnessTurn.Beside] nil).
func (p *harnessPlanner) splitSkills(t HarnessTurn) map[string]bool {
	if t.Beside == nil {
		return nil
	}
	given, left := maps.Clone(t.Beside), maps.Clone(t.Beside)
	for _, f := range t.Files {
		if f.Kind != executorkeep.FileSkill {
			continue
		}
		given[f.Path], left[f.Path] = "", f.Digest
		if f.Base != nil {
			given[f.Path] = f.Base.Digest
		}
	}
	dirOf := func(path string) (string, bool) {
		return executorkeep.SkillDir(path, func(q string) bool {
			_, known := given[q]
			return known || p.storedSkill(q) != nil
		})
	}
	split := map[string]bool{}
	met := func(path, stored string) {
		if stored != given[path] && stored != left[path] {
			if dir, ok := dirOf(path); ok {
				split[dir] = true
			}
		}
	}
	for path := range given {
		if p.stored(path) == nil {
			met(path, "")
		}
	}
	for _, f := range p.snap.set.Files {
		if f.Kind == executorkeep.FileSkill {
			met(f.Path, f.Digest)
		}
	}
	out := map[string]bool{}
	for _, f := range t.Files {
		if dir, ok := dirOf(f.Path); ok && f.Kind == executorkeep.FileSkill && split[dir] {
			out[f.Path] = true
		}
	}
	return out
}

// together leaves out every change of t's to files that mean nothing without a
// store the set, this plan applied, would not hold as the turn left it
// ([HarnessTurn.Together]): it was changed or deleted meanwhile, by a turn or a
// person, or had no room, or its take left it out. JUDGED BY WHAT THE SET WOULD
// HOLD, never by one cause at a time, so a store the turn left alone and another
// changed counts too; and by its take's word, which names the digest it was given
// where it left the store out. Each is named for its store's own reason, one said
// to be written again from it too, which holds the turn's removals where that
// reason does; files of another store, and of none, are kept as they would be.
func (p *harnessPlanner) together(t HarnessTurn) {
	for _, at := range t.Together {
		taken := slices.IndexFunc(t.LeftOut.Files, func(f executorkeep.LeftOut) bool { return f.Path == at.Path })
		if taken < 0 && p.digestAfter(at.Path) == at.Digest {
			continue
		}
		why := executorkeep.LeftChangedMeanwhile
		lost, known := p.losses.files[at.Path]
		f, changed := p.changes[at.Path]
		switch {
		case known:
			why = lost.Why
		case p.noRoom[at.Path]:
			why = executorkeep.LeftNoRoom
		case taken >= 0:
			why = t.LeftOut.Files[taken].Why
		case changed && f.Removed() && p.losses.holds && p.stored(at.Path) != nil:
			why = executorkeep.LeftRemovalHeld
		}
		why = why.ForWith()
		for _, f := range t.Files {
			if _, known := p.losses.files[f.Path]; !known && at.Holds(f.Path) {
				p.loseWith(f, why)
			}
		}
		for i, f := range p.leftOut.Files {
			if f.Why == executorkeep.LeftRebuilt && at.Holds(f.Path) {
				p.leftOut.Files[i].Why = why
				if p.leftOut.Files[i].Holds() && !p.losses.holds {
					p.losses.holds, p.losses.grew = true, true
				}
			}
		}
	}
}

// digestAfter is the digest the set holds at path once this plan is applied, ""
// for no file there.
func (p *harnessPlanner) digestAfter(path string) string {
	for _, put := range p.puts {
		switch {
		case put.path == path && put.store != nil:
			return put.store.digest
		case put.path == path:
			return executorkeep.FileDigest(put.content)
		}
	}
	if slices.Contains(p.removes, path) {
		return ""
	}
	return p.digestNow(path)
}

// digestNow is the digest of the file at path before the plan, "" for none.
func (p *harnessPlanner) digestNow(path string) string {
	if f := p.stored(path); f != nil {
		return f.Digest
	}
	return ""
}

// loseWith names f, left out for why with what it is one with (its skill, its
// store), where what is stored is not what the turn left already.
func (p *harnessPlanner) loseWith(f executorkeep.FileChange, why executorkeep.LeftOutReason) {
	was, size := p.stored(f.Path), f.Size
	switch {
	case f.Removed() && was == nil,
		!f.Removed() && was != nil && was.Digest == f.Digest && was.Executable == f.Executable:
		return
	case f.Removed():
		size = was.Size
	}
	p.loseFor(f, why, size)
}

// plannedPut is one file the plan writes whole.
type plannedPut struct {
	path       string
	kind       executorkeep.FileKind
	format     string
	executable bool
	unloaded   bool
	content    string
	entries    []HarnessEntries

	// store is a store's object, digest and size, its content never read
	// ([harnessPlanner.applyStore]); nil for a text file.
	store *plannedStore
}

// plannedStore is a store a plan writes: the object holding it.
type plannedStore struct {
	digest string
	size   int64
	object executorkeep.SealedObject
}

// cost is what the put costs its set's bound: its content as a record keeps
// it, or a store's size, which [executorkeep.HarnessStoresMaxBytes] bounds.
func (put plannedPut) cost() int64 {
	if put.store != nil {
		return put.store.size
	}
	return executorkeep.KeptBytes(int64(len(put.content)), encodedLen(put.content),
		encodedLen(put.content) <= HarnessInlineMaxBytes)
}

// pinStayed fills pins from each storedStays index's stored copy.
func (p *harnessPlanner) pinStayed() error {
	p.pins = map[string]bool{}
	for path := range p.storedStays {
		f := p.stored(path)
		if f == nil {
			continue
		}
		index, ok := p.format(f.Format).(executorkeep.Index)
		if !ok {
			continue
		}
		content, err := p.content(f)
		if err != nil {
			return err
		}
		_, err = executorkeep.Unlink(index, path, *content, func(target string) bool {
			p.pins[target] = true
			return false
		})
		if err != nil && !errors.Is(err, executorkeep.ErrUnsplit) {
			return err
		}
	}
	return nil
}

// sayNoRoom names path, whose change had no room in the record, once.
func (p *harnessPlanner) sayNoRoom(path string) {
	if p.saidNoRoom[path] {
		return
	}
	if p.saidNoRoom == nil {
		p.saidNoRoom = map[string]bool{}
	}
	p.saidNoRoom[path] = true
	p.leave(path, p.leftFor(p.changes[path], executorkeep.LeftNoRoom))
}

// keep names a stored file pins keeps no_room in place of its removal,
// dropping any plan of it, and reports whether it did.
func (p *harnessPlanner) keep(path string) bool {
	if !p.pins[path] || p.stored(path) == nil {
		return false
	}
	p.puts = slices.DeleteFunc(p.puts, func(put plannedPut) bool { return put.path == path })
	p.leave(path, executorkeep.LeftNoRoom)
	return true
}

// stored is the file the snapshot holds at path, nil where none.
func (p *harnessPlanner) stored(path string) *HarnessFile {
	for i := range p.snap.set.Files {
		if p.snap.set.Files[i].Path == path {
			return &p.snap.set.Files[i]
		}
	}
	return nil
}

// content is a stored file's content, read from its object where the row
// does not hold it.
func (p *harnessPlanner) content(f *HarnessFile) (*string, error) {
	if f == nil {
		return nil, nil
	}
	if f.Inline {
		return &f.Content, nil
	}
	if c, ok := p.contents[f.Path]; ok {
		return &c, nil
	}
	c, err := p.objects.OpenHarnessFile(p.ctx, *f)
	if err != nil {
		return nil, fmt.Errorf("executordomain: read %s's %s file %q to merge onto: %w", f.Handle, f.Harness,
			f.Path, err)
	}
	p.contents[f.Path] = c
	return &c, nil
}

// format is the format named, the whole file where this build keeps none of
// that name.
func (p *harnessPlanner) format(name string) executorkeep.Format {
	if f, ok := p.formats[name]; ok {
		return f
	}
	return executorkeep.WholeFile
}

// leave names a file the change does not keep, and marks it gone where the
// set holds none, so no index entry names it.
func (p *harnessPlanner) leave(path string, why executorkeep.LeftOutReason) {
	p.leaveSized(path, why, 0)
}

// leaveSized is leave of a file of size bytes, 0 for one not sized
// ([executorkeep.LeftOut.Size]).
func (p *harnessPlanner) leaveSized(path string, why executorkeep.LeftOutReason, size int64) {
	kind, was := p.changes[path].Kind, p.stored(path)
	if kind == "" && was != nil {
		kind = was.Kind
	}
	p.leftOut.Name(executorkeep.FileChange{Path: path, Kind: kind}.Left(why, size))
	if was == nil {
		p.goneMark(path)
	}
}

func (p *harnessPlanner) goneMark(path string) {
	if p.gone == nil {
		p.gone = map[string]bool{}
	}
	p.gone[path] = true
}

// write plans file, its path, kind, format and executable bit, as merged,
// replacing any plan of it already made: each entry the merge wrote is wroteBy's, every other keeps the turn the plan or,
// failing it, the stored row names. A merge leaving no entry removes the file.
func (p *harnessPlanner) write(file plannedPut, m executorkeep.Merged, wroteBy string) {
	path := file.path
	turns := map[string]string{}
	at := slices.IndexFunc(p.puts, func(put plannedPut) bool { return put.path == path })
	switch f := p.stored(path); {
	case at >= 0:
		for _, g := range p.puts[at].entries {
			for _, k := range g.Keys {
				turns[k] = g.Turn
			}
		}
	case f != nil:
		for _, e := range f.Entries {
			turns[e.Key] = e.Turn
		}
	}
	if m.Content != nil && p.noRoom[path] && !p.fromStored[path] {
		p.sayNoRoom(path)
		return
	}
	if m.Content == nil {
		if p.keep(path) {
			return
		}
		if at >= 0 {
			p.puts = slices.Delete(p.puts, at, at+1)
		}
		if p.stored(path) != nil {
			p.removes = append(p.removes, path)
		}
		p.goneMark(path)
		return
	}
	byTurn := map[string][]string{}
	for _, e := range m.Entries {
		turn := turns[e.Key]
		if e.Wrote {
			turn = wroteBy
		}
		byTurn[turn] = append(byTurn[turn], e.Key)
	}
	entries := make([]HarnessEntries, 0, len(byTurn))
	for _, turn := range slices.Sorted(maps.Keys(byTurn)) {
		entries = append(entries, HarnessEntries{Turn: turn, Keys: slices.Sorted(slices.Values(byTurn[turn]))})
	}
	file.content, file.entries = *m.Content, entries
	if at >= 0 {
		p.puts[at] = file
		return
	}
	p.puts = append(p.puts, file)
}

// changedMeanwhile leaves f, a file kept whole, out and named where another
// turn or a person changed or deleted it since f's turn was given it, was being
// what is stored now ([executorkeep.ChangedMeanwhile]). WHAT WAS APPLIED FIRST
// STANDS: the turn behind it is over, so its loss would be named on no run. The
// size is the change's own, or the standing copy's for a removal.
func (p *harnessPlanner) changedMeanwhile(f executorkeep.FileChange, was *HarnessFile) bool {
	stored, base, size := "", "", f.Size
	if was != nil {
		stored = was.Digest
		if f.Removed() {
			size = was.Size
		}
	}
	if f.Base != nil {
		base = f.Base.Digest
	}
	if !executorkeep.ChangedMeanwhile(stored, base, f.Digest) {
		return false
	}
	p.lose(f, executorkeep.LeftChangedMeanwhile, size)
	return true
}

// merge is [executorkeep.MergeStanding] of f in its format, and in the whole
// file where that format cannot split a copy, which
// [harnessPlanner.changedMeanwhile] then judges as one. A file an entry's
// removal is held in is named, and so is one where part of a late turn's change
// was overtaken ([executorkeep.Merged.Overtaken]).
func (p *harnessPlanner) merge(f executorkeep.FileChange, stored, captured *string) (executorkeep.Merged,
	string, error) {

	format, base, held := f.Format, f.Base, false
	m, err := executorkeep.MergeStanding(p.format(format), stored, base, captured,
		p.stands(f.Path, p.format(format), &held), p.since(f.Path))
	if held && !p.noRoom[f.Path] {
		p.leave(f.Path, executorkeep.LeftRemovalHeld)
	}
	if errors.Is(err, executorkeep.ErrUnsplit) {
		var whole *executorkeep.FileBase
		if base != nil {
			b := base.Whole()
			whole = &b
		}
		m, err = executorkeep.MergeOn(executorkeep.WholeFile, stored, whole, captured)
		format = executorkeep.WholeFile.Name()
	}
	if err == nil && m.Overtaken && !p.noRoom[f.Path] {
		p.overtaken(f, m)
	}
	return m, format, err
}

// since is [executorkeep.Since] for the file at path, nil where the turn is
// judged in order there: it is not late, or nobody changed the file after it
// was filed. An entry is as of the turn that wrote it, and as of the file where it
// names none or is gone, which a row does not say of an entry. A FILE GONE WITH NO
// INSTANT KEPT counts as removed since: the turn was given it, or the question
// changes nothing, and what is gone may only stay gone by a guess, never come back.
func (p *harnessPlanner) since(path string) executorkeep.Since {
	if p.filedAt.IsZero() {
		return nil
	}
	filed := store.EncodeTime(p.filedAt)
	at, kept := p.snap.basis.lost[path]
	if !kept {
		at = math.MaxInt64
	}
	f := p.stored(path)
	if f != nil {
		i := slices.IndexFunc(p.snap.basis.versions, func(v harnessFileVersion) bool { return v.path == path })
		at = p.snap.basis.versions[i].asOf
	}
	if at < filed {
		return nil
	}
	turns := map[string]string{}
	if f != nil {
		for _, e := range f.Entries {
			turns[e.Key] = e.Turn
		}
	}
	return func(key string) bool {
		wrote, known := p.snap.basis.turns[turns[key]]
		return !known || wrote >= filed
	}
}

// linedSince is every file an index's line names that was written after a late
// turn was filed, none for one in order. The turn never saw the line, so a file it
// removed that one names stands with it: a newer run keeps it. A line that says
// what the index the turn was given did is not newer, where the turn changed
// that index and so says what it was given. A turn that removed no file asks
// nothing, and reads no index out of the object store for it.
func (p *harnessPlanner) linedSince(t HarnessTurn) (map[string]bool, error) {
	out := map[string]bool{}
	if !slices.ContainsFunc(t.Files, executorkeep.FileChange.Removed) {
		return out, nil
	}
	for i := range p.snap.set.Files {
		f := &p.snap.set.Files[i]
		index, ok := p.format(f.Format).(executorkeep.Index)
		since := p.since(f.Path)
		if !ok || since == nil {
			continue
		}
		content, err := p.content(f)
		if err != nil {
			return nil, err
		}
		entries, err := index.Split(*content)
		if err != nil {
			continue // it keys no line, so nothing says which are newer
		}
		var given *executorkeep.FileBase
		if at := slices.IndexFunc(t.Files, func(c executorkeep.FileChange) bool { return c.Path == f.Path }); at >= 0 {
			given = t.Files[at].Base
		}
		for _, e := range entries {
			if target, names := index.Refers(f.Path, e); names && since(e.Key) && !given.Says(index, e) {
				out[target] = true
			}
		}
	}
	return out, nil
}

// overtaken names f, a file merged by entry of which m keeps part of the turn's
// change and another's stands for the rest, sized as a whole file changed
// meanwhile is. Where text the turn wrote is not kept, the rest is planned again
// with its removals held, as [harnessPlanner.lose] has it.
func (p *harnessPlanner) overtaken(f executorkeep.FileChange, m executorkeep.Merged) {
	why, size := p.leftFor(f, executorkeep.LeftChangedMeanwhile), f.Size
	switch was := p.stored(f.Path); {
	case f.StateFile:
		size = 0
	case f.Removed() && was != nil:
		size = was.Size
	}
	if m.Content == nil {
		p.leaveSized(f.Path, why, size)
	} else {
		p.leftOut.Name(f.Left(why, size))
	}
	if _, index := p.format(f.Format).(executorkeep.Index); m.OvertakenText && !index && !f.StateFile {
		p.lostText[f.Path] = true
	}
	if m.OvertakenText && f.Left(why, size).Holds() && !p.losses.holds {
		p.losses.holds, p.losses.grew = true, true
	}
}

// applyTurn plans a turn's capture, file by file in path order, after what
// the capture already left out.
func (p *harnessPlanner) applyTurn(t HarnessTurn) error {
	p.deletesHeld(t)
	t, err := p.asSaved(t)
	if err != nil {
		return err
	}
	p.stand(t)
	split := p.splitSkills(t)
	p.leftOut.Join(t.LeftOut)
	for _, f := range t.LeftOut.Files {
		if p.stored(f.Path) == nil {
			p.goneMark(f.Path)
		}
	}
	files := slices.Clone(t.Files)
	slices.SortFunc(files, func(a, b executorkeep.FileChange) int { return strings.Compare(a.Path, b.Path) })
	lined, err := p.linedSince(t)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f.Path] {
			return invalid("the capture names file %q twice", f.Path)
		}
		seen[f.Path] = true
		lost, known := p.losses.files[f.Path]
		switch {
		case known:
			p.leaveSized(lost.Path, lost.Why, lost.Size)
			continue
		case !executorkeep.ValidHarnessPath(f.Path):
			p.lose(f, executorkeep.LeftBadPath, 0)
			continue
		case p.deletes[f.Path] != 0:
			p.lose(f, executorkeep.LeftChangedMeanwhile, f.Size)
			continue
		case split[f.Path]:
			p.loseWith(f, executorkeep.LeftChangedMeanwhile)
			continue
		case lined[f.Path] && f.Removed() && f.Base != nil && p.stored(f.Path) != nil:
			p.lose(f, executorkeep.LeftChangedMeanwhile, p.stored(f.Path).Size)
			continue
		case f.Binary:
			p.applyStore(t, f)
			continue
		case f.Size > executorkeep.HarnessFileMaxBytes:
			p.lose(f, executorkeep.LeftTooLarge, 0)
			continue
		}
		captured, err := p.captured(t, f)
		if err != nil {
			return err
		}
		if captured != nil && !utf8.ValidString(*captured) {
			p.lose(f, executorkeep.LeftNotText, 0)
			continue
		}
		was := p.stored(f.Path)
		whole := p.format(f.Format).Name() == executorkeep.WholeFile.Name()
		if whole && p.changedMeanwhile(f, was) || p.held(f) {
			continue
		}
		var stored *string
		if was != nil && !was.Binary { // A STORE A TEXT FILE REPLACES is never read as text
			if stored, err = p.content(was); err != nil {
				return err
			}
		}
		var wasExecutable *bool
		if was != nil {
			wasExecutable = &was.Executable
		}
		m, format, err := p.merge(f, stored, captured)
		if err != nil {
			return err
		}
		if !whole && p.format(format).Name() == executorkeep.WholeFile.Name() && p.changedMeanwhile(f, was) {
			continue
		}
		executable := executorkeep.MergeExecutable(wasExecutable, f.Base, f.Executable)
		// AN UNCHANGED FILE IS SKIPPED whatever its unloaded bit, which
		// follows from its path alone, as each runner's row declares it.
		if !m.Changed && (m.Content == nil || was == nil || was.Executable == executable) {
			if p.noRoom[f.Path] {
				p.sayNoRoom(f.Path) // its change is held entry by entry, so no write names it
			}
			continue
		}
		if m.Content != nil && len(*m.Content) > executorkeep.HarnessFileMaxBytes {
			p.lose(f, executorkeep.LeftTooLarge, 0)
			continue
		}
		p.write(plannedPut{path: f.Path, kind: f.Kind, format: format, executable: executable,
			unloaded: f.Unloaded}, m, t.Provenance.Turn)
	}
	// WHAT GOES WITH ITS STORE GOES BEFORE THE SET IS BOUNDED, planned again
	// without it, or it would cost another file its room; and is judged again
	// after, since the bound may leave a store out.
	if p.together(t); p.losses.grew {
		return nil
	}
	p.bound(files)
	if p.together(t); p.losses.grew {
		return nil
	}
	return p.keepBeside(t)
}

// keepBeside plans what the set keeps beside the files t's plan writes: the texts not
// merged yet, what its job saved, and the answer to the job.
func (p *harnessPlanner) keepBeside(t HarnessTurn) error {
	if err := p.keepUnmerged(t); err != nil {
		return err
	}
	saved, err := p.savedNow(t)
	if err != nil {
		return err
	}
	p.saved = saved
	p.answers, err = p.standingFor(t)
	return err
}

// captured is what the turn left of f: inline, or read back out of the object
// its capture sealed, held to the digest and size the change names; nil for a
// file the turn removed.
func (p *harnessPlanner) captured(t HarnessTurn, f executorkeep.FileChange) (*string, error) {
	switch {
	case f.Captured != nil:
		return f.Captured, nil
	case f.Object == nil:
		return nil, nil
	}
	c, err := p.objects.OpenHarnessFile(p.ctx, HarnessFile{Handle: t.Handle, Harness: t.Harness, Path: f.Path,
		Digest: f.Digest, Size: f.Size, Object: f.Object.Object, ContentKey: f.Object.ContentKey})
	if err != nil {
		return nil, fmt.Errorf("executordomain: read %s's %s file %q as its capture sealed it: %w", t.Handle,
			t.Harness, f.Path, err)
	}
	return &c, nil
}

// applyStore plans a store's change on digests alone, the store never read: the
// turn's copy where the turn changed it from its base or its box was given
// none, the stored one where it did not, and a removal where its box was given
// it and the turn removed it, unless it was changed or deleted meanwhile
// ([harnessPlanner.changedMeanwhile]).
func (p *harnessPlanner) applyStore(t HarnessTurn, f executorkeep.FileChange) {
	was := p.stored(f.Path)
	if p.changedMeanwhile(f, was) || p.held(f) {
		return
	}
	if f.Removed() {
		if f.Base != nil && was != nil {
			p.removes = append(p.removes, f.Path)
			p.goneMark(f.Path)
		}
		return
	}
	var wasExecutable *bool
	if was != nil {
		wasExecutable = &was.Executable
	}
	executable := executorkeep.MergeExecutable(wasExecutable, f.Base, f.Executable)
	put := plannedPut{path: f.Path, kind: f.Kind, format: f.Format, executable: executable, unloaded: f.Unloaded,
		entries: []HarnessEntries{{Turn: t.Provenance.Turn, Keys: []string{""}}},
		store:   &plannedStore{digest: f.Digest, size: f.Size, object: *f.Object}}
	switch wrote := f.Base == nil || f.Base.Digest != f.Digest; {
	case p.noRoom[f.Path]:
		p.leaveSized(f.Path, executorkeep.LeftNoRoom, f.Size)
		return
	case !wrote && (was == nil || !was.Binary || was.Executable == executable):
		return // UNCHANGED from what its box was given: the stored copy, or its removal, stands
	case !wrote:
		put.entries = nil
		for _, e := range was.Entries {
			put.entries = append(put.entries, HarnessEntries{Turn: e.Turn, Keys: []string{e.Key}})
		}
		put.store = &plannedStore{digest: was.Digest, size: was.Size,
			object: executorkeep.SealedObject{Object: was.Object, ContentKey: was.ContentKey}}
	case was != nil && was.Binary && was.Digest == f.Digest && was.Executable == executable:
		return
	}
	p.puts = append(p.puts, put)
}

// removeFile plans one file's removal, or a skill directory's: every file of that
// skill, in the one record ([executorkeep.SkillDir]; a skill nested below it is
// another, and stays), and with a file every file at or under with. A file of a skill
// alone is refused ([PartOfSkillError]). It meets no pins: a delete never
// crowds a record, so no index is left as stored ([harnessPlanner.pins]). EVERY
// UNMERGED TEXT of what goes goes too, or a run would be handed what a person
// deleted; one whose file is gone already is deleted by its path alike, a skill's by
// the skill's. No other directory names what is below it.
func (p *harnessPlanner) removeFile(path string, with []string) error {
	inSkill := func(q string) bool {
		dir, ok := executorkeep.SkillDir(q, func(at string) bool {
			return p.storedSkill(at) != nil || slices.ContainsFunc(p.snap.unmerged, func(u unmergedRow) bool {
				return u.Kind == executorkeep.FileSkill && u.Path == at
			})
		})
		return ok && dir == path
	}
	f, skill := p.stored(path), (*HarnessFile)(nil)
	if at := path + "/" + executorkeep.SkillFile; inSkill(at) {
		skill = p.storedSkill(at)
	}
	unmerged := func() bool {
		return p.dropUnmerged(func(u unmergedRow) bool {
			return u.Path == path || inSkill(u.Path) ||
				(executorkeep.Together{With: with}).Holds(u.Path)
		})
	}
	if f == nil {
		if skill == nil && unmerged() {
			// AS THE FILE'S OWN DELETE, or a run that still has it would leave its text
			// here again.
			for _, k := range p.unmergedGone {
				if !slices.Contains(p.removes, k.Path) {
					p.removes = append(p.removes, k.Path)
				}
			}
			return nil
		}
		if skill == nil {
			return fmt.Errorf("%w: %s's %s file %q", ErrNotFound, p.snap.set.Handle, p.snap.set.Harness, path)
		}
		for _, g := range p.snap.set.Files {
			if inSkill(g.Path) {
				p.removes = append(p.removes, g.Path)
				p.goneMark(g.Path)
			}
		}
		unmerged()
		p.forgetSkill(path, skill)
		return nil
	}
	if err := p.partOfSkill(f); err != nil {
		return err
	}
	unmerged()
	p.removes = append(p.removes, path)
	p.goneMark(path)
	for _, g := range p.snap.set.Files {
		if g.Path != path && (executorkeep.Together{With: with}).Holds(g.Path) {
			p.removes = append(p.removes, g.Path)
			p.goneMark(g.Path)
		}
	}
	return nil
}

// forgetSkill takes the record of the skill at dir out of every file of the set
// that records skills by name ([executorkeep.SkillRecords]) and whose harness
// loads that skill, as the harness's own delete does, unless another skill the
// set holds carries its name. The skill goes whatever its records: one the
// planner cannot read or key, or cannot tell no other skill shares, stays,
// named in recordsKept, as Hermes keeps a record whose skill is gone.
func (p *harnessPlanner) forgetSkill(dir string, skill *HarnessFile) {
	for _, f := range p.snap.set.SkillRecords(p.formats, dir) {
		records := p.format(f.Format).(executorkeep.SkillRecords)
		name, known := p.skillName(records, skill)
		if !known {
			p.recordsKept = append(p.recordsKept, f.Path)
			continue
		}
		shared, known := p.nameShared(records, dir, name)
		if !known {
			p.recordsKept = append(p.recordsKept, f.Path)
			continue
		}
		if shared {
			continue
		}
		content, err := p.content(&f)
		if err != nil {
			p.recordsKept = append(p.recordsKept, f.Path)
			continue
		}
		m, found, err := executorkeep.Without(p.format(f.Format), *content, name)
		switch {
		case err != nil:
			p.recordsKept = append(p.recordsKept, f.Path)
		case found:
			p.write(plannedPut{path: f.Path, kind: f.Kind, format: f.Format, executable: f.Executable,
				unloaded: f.Unloaded}, m, "")
		}
	}
}

// skillName is the name records keys the skill file f by, and false where f
// cannot be read.
func (p *harnessPlanner) skillName(records executorkeep.SkillRecords, f *HarnessFile) (string, bool) {
	content, err := p.content(f)
	if err != nil {
		return "", false
	}
	return records.SkillName(path.Dir(f.Path), *content), true
}

// nameShared reports whether a skill the set holds outside dir, loaded or
// not, carries name, and false for known where one cannot be read.
func (p *harnessPlanner) nameShared(records executorkeep.SkillRecords, dir, name string) (shared, known bool) {
	for i := range p.snap.set.Files {
		g := &p.snap.set.Files[i]
		if g.Kind != executorkeep.FileSkill || path.Base(g.Path) != executorkeep.SkillFile ||
			g.Path == dir+"/"+executorkeep.SkillFile {
			continue
		}
		other, ok := p.skillName(records, g)
		if !ok {
			return false, false
		}
		if other == name {
			return true, true
		}
	}
	return false, true
}

// storedSkill is the stored skill file at path, nil where the set holds none.
func (p *harnessPlanner) storedSkill(path string) *HarnessFile {
	if f := p.stored(path); f != nil && f.Kind == executorkeep.FileSkill {
		return f
	}
	return nil
}

// partOfSkill refuses a change to f alone where f is a file of a skill
// directory, which is one entry: deleting it alone would leave the skill broken.
func (p *harnessPlanner) partOfSkill(f *HarnessFile) error {
	if f.Kind != executorkeep.FileSkill {
		return nil
	}
	if dir, ok := executorkeep.SkillDir(f.Path, func(q string) bool { return p.storedSkill(q) != nil }); ok {
		return &PartOfSkillError{Path: f.Path, Skill: dir}
	}
	return nil
}

// removeEntry plans one entry's removal from a file.
func (p *harnessPlanner) removeEntry(path, key string) error {
	f := p.stored(path)
	if f == nil {
		return fmt.Errorf("%w: %s's %s file %q", ErrNotFound, p.snap.set.Handle, p.snap.set.Harness, path)
	}
	if err := p.partOfSkill(f); err != nil {
		return err
	}
	content, err := p.content(f)
	if err != nil {
		return err
	}
	m, found, err := executorkeep.Without(p.format(f.Format), *content, key)
	if errors.Is(err, executorkeep.ErrUnsplit) {
		m, found, err = executorkeep.Without(executorkeep.WholeFile, *content, key)
	}
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("%w: entry %q of %s's %s file %q", ErrNotFound, key, p.snap.set.Handle,
			p.snap.set.Harness, path)
	}
	p.write(plannedPut{path: path, kind: f.Kind, format: f.Format, executable: f.Executable,
		unloaded: f.Unloaded}, m, "")
	if slices.Contains(p.removes, path) { // ITS LAST: the file goes, as by its own delete
		p.dropUnmerged(func(u unmergedRow) bool { return u.Path == path })
	}
	return nil
}

// bound leaves out each planned file the set's bounds have no room for once every
// removal has freed its own ([executorkeep.LeftOverSet]), in [executorkeep.FileRank]'s
// order, each rank by path, a skill whole or not at all ([executorkeep.KeptAsOne]). A file
// with no room takes that of stored files its harness never loads, then, where nothing
// writes it again, of those a harness does ([executorkeep.WrittenAgain]), oldest first, the
// ones the turn changed last, since a consolidation may rewrite every one, and each named
// ([executorkeep.LeftEvicted]), where that makes room, as the harness's own home ages. No
// other loaded file is displaced, nor one whose removal is held. OF THE UNLOADED, one written
// since a late turn's filing goes last, and only for a file its harness loads: in order the
// late one had come first. ANY OTHER FILE THE TURN CHANGED KEEPS ITS STORED COPY'S ROOM until
// its own place, or a new file before it takes it and the change is lost for a file with no
// room itself. Turn is the turn's changes.
func (p *harnessPlanner) bound(turn []executorkeep.FileChange) {
	var set executorkeep.SetRoom
	stores := int64(0)
	removed := map[string]bool{}
	for _, path := range p.removes {
		removed[path] = true
	}
	planned := map[string]bool{}
	for _, put := range p.puts {
		planned[put.path] = true
	}
	changes, heldRemoval := map[string]executorkeep.FileChange{}, map[string]bool{}
	for _, f := range turn {
		changes[f.Path], heldRemoval[f.Path] = f, f.Removed() && p.losses.holds
	}
	// room counts f, stored, toward the set's bounds, or where by is -1 no more.
	room := func(f *HarnessFile, by int) {
		if f.Binary {
			stores += int64(by) * f.Size
		}
		set.Add(f.Kind, f.room(), by)
	}
	again := func(path string) bool { return executorkeep.WrittenAgain(p.kept, path) }
	// since reports whether a turn filed after a late one wrote f, or a person did: BY
	// ITS WRITER, never by when it landed, which for one that waited too is later.
	since := func(f *HarnessFile) bool {
		by := p.since(f.Path)
		return by != nil && (len(f.Entries) == 0 ||
			slices.ContainsFunc(f.Entries, func(e HarnessEntry) bool { return by(e.Key) }))
	}
	var evictable, newer, rewritten, changedAgain []HarnessFile
	for _, f := range p.snap.set.Files {
		if removed[f.Path] {
			continue
		}
		room(&f, 1)
		switch {
		case f.Binary, p.pins[f.Path], heldRemoval[f.Path]:
			// A STORE IS NEVER EVICTED: its harness loads it.
		case planned[f.Path] && again(f.Path) && !f.Unloaded:
			changedAgain = append(changedAgain, f)
		case planned[f.Path]:
		case f.Unloaded && since(&f):
			newer = append(newer, f)
		case f.Unloaded:
			evictable = append(evictable, f)
		case again(f.Path):
			rewritten = append(rewritten, f)
		}
	}
	oldest := func(a, b HarnessFile) int {
		return cmp.Or(a.WrittenAt.Compare(b.WrittenAt), strings.Compare(a.Path, b.Path))
	}
	slices.SortStableFunc(evictable, oldest)
	slices.SortStableFunc(newer, oldest)
	slices.SortStableFunc(rewritten, oldest)
	slices.SortStableFunc(changedAgain, oldest)
	rewritten = append(rewritten, changedAgain...)
	ranked := slices.Clone(p.puts)
	slices.SortStableFunc(ranked, func(a, b plannedPut) int {
		return executorkeep.FileRank(a.kind, a.store != nil, again(a.path), a.unloaded) -
			executorkeep.FileRank(b.kind, b.store != nil, again(b.path), b.unloaded)
	})
	// over reports whether one, kept as one, is past the set's bounds once displaced have
	// gone: a store's bytes against the stores' bound, all else against the set's.
	over := func(one []plannedPut, displaced []HarnessFile) bool {
		left := set
		for i := range displaced {
			left.Add(displaced[i].Kind, displaced[i].room(), -1)
		}
		return slices.ContainsFunc(one, func(put plannedPut) bool {
			if put.store != nil && stores+put.cost() > executorkeep.HarnessStoresMaxBytes ||
				!left.Fits(put.kind, put.room()) {
				return true
			}
			left.Add(put.kind, put.room(), 1)
			return false
		})
	}
	// counted counts the stored copies of one, or where by is -1 no more.
	counted := func(one []plannedPut, by int) {
		for _, put := range one {
			if was := p.stored(put.path); was != nil {
				room(was, by)
			}
		}
	}
	left := map[string]bool{}
	for _, one := range executorkeep.KeptAsOne(ranked, func(put plannedPut) (string, executorkeep.FileKind) {
		return put.path, put.kind
	}, func(path string) bool { return planned[path] || p.storedSkill(path) != nil }) {
		first := one[0]
		if left[first.path] {
			continue // its room went to a file ranked before it
		}
		store := first.store != nil
		counted(one, -1)
		if over(one, nil) {
			// EVICTED ONLY WHERE THAT MAKES ROOM: a file past what every one
			// it may displace frees stays out, and they all stay.
			displaced := slices.Clone(evictable)
			if !first.unloaded {
				displaced = append(displaced, newer...)
			}
			if !first.unloaded && !again(first.path) {
				displaced = append(displaced, rewritten...)
			}
			displaced = slices.DeleteFunc(displaced, func(f HarnessFile) bool { return left[f.Path] })
			at := 1
			for at < len(displaced) && over(one, displaced[:at]) {
				at++
			}
			if at <= len(displaced) && !over(one, displaced[:at]) {
				for _, f := range displaced[:at] {
					room(&f, -1)
					p.removes = append(p.removes, f.Path)
					p.goneMark(f.Path)
					p.leave(f.Path, executorkeep.LeftEvicted)
					left[f.Path] = true
				}
			}
		}
		if over(one, nil) {
			counted(one, 1)
			size := int64(0)
			if store {
				size = first.cost()
			}
			for _, put := range one {
				p.lose(changes[put.path], executorkeep.LeftOverSet, size)
				left[put.path] = true
			}
			if store {
				break // PLANNED AGAIN without it and what goes with it, whose room others have then
			}
			continue
		}
		if store {
			stores += first.cost()
		}
		for _, put := range one {
			set.Add(put.kind, put.room(), 1)
		}
	}
	p.puts = slices.DeleteFunc(p.puts, func(put plannedPut) bool { return left[put.path] })
}

// room is what f, stored, takes of its set's bounds: of its entries, the keyed.
func (f *HarnessFile) room() executorkeep.Room {
	if f.Binary {
		return executorkeep.Room{Files: 1}
	}
	of := executorkeep.Room{Files: 1, Bytes: f.KeptBytes}
	for _, e := range f.Entries {
		if e.Key != "" {
			of.Entries++
		}
	}
	return of
}

// room is what the put takes of its set's bounds: of its entries, the keyed.
func (put *plannedPut) room() executorkeep.Room {
	if put.store != nil {
		return executorkeep.Room{Files: 1}
	}
	of := executorkeep.Room{Files: 1, Bytes: put.cost()}
	for _, g := range put.entries {
		for _, k := range g.Keys {
			if k != "" {
				of.Entries++
			}
		}
	}
	return of
}

// finish applies the index rule: every file the set keeps after the change
// loses each entry that names a path the change made gone, until no file
// changes, since a file the rule empties goes too.
func (p *harnessPlanner) finish() error {
	// A PASS CHANGES A FILE ONLY FOR A PATH NEWLY GONE since the last pass
	// began: unlinking twice by the same marks changes nothing, so one that
	// does is refused rather than looped on.
	seen := -1
	for changed := len(p.gone) > 0; changed; {
		changed = false
		grew := len(p.gone) != seen
		seen = len(p.gone)
		for _, path := range p.keptPaths() {
			if p.noRoom[path] && (p.storedStays[path] || p.stored(path) == nil) {
				continue // NEVER WRITTEN: a stored copy stays as it was
			}
			index, ok := p.format(p.formatAt(path)).(executorkeep.Index)
			if !ok {
				continue // NAMES NO FILE, so it is never read to unlink one
			}
			file, err := p.planned(path)
			if err != nil {
				return err
			}
			m, err := executorkeep.Unlink(index, path, file.content,
				func(target string) bool { return p.gone[target] })
			if errors.Is(err, executorkeep.ErrUnsplit) {
				continue
			}
			if err != nil {
				return err
			}
			if m.Changed {
				if !grew {
					return fmt.Errorf("executordomain: unlinking %s's %s file %q changed it again with no file newly "+
						"gone, so another pass would loop", p.snap.set.Handle, p.snap.set.Harness, path)
				}
				if p.noRoom[path] {
					// THE STORED COPY, unlinked: the change's own is left out,
					// and an entry naming a file it removed must not stay.
					if p.fromStored == nil {
						p.fromStored = map[string]bool{}
					}
					p.fromStored[path] = true
				}
				p.write(file, m, "")
				changed = true
			}
		}
	}
	return nil
}

// keptPaths is every path the set holds after the plan, in path order.
func (p *harnessPlanner) keptPaths() []string {
	removed := map[string]bool{}
	for _, path := range p.removes {
		removed[path] = true
	}
	var out []string
	for _, f := range p.snap.set.Files {
		if !removed[f.Path] {
			out = append(out, f.Path)
		}
	}
	for _, put := range p.puts {
		if p.stored(put.path) == nil {
			out = append(out, put.path)
		}
	}
	slices.Sort(out)
	return out
}

// formatAt is the format a kept path's file has once the plan is done.
func (p *harnessPlanner) formatAt(path string) string {
	for _, put := range p.puts {
		if put.path == path {
			return put.format
		}
	}
	return p.stored(path).Format
}

// planned is a kept path's file as the plan leaves it, its entries apart.
func (p *harnessPlanner) planned(path string) (plannedPut, error) {
	for _, put := range p.puts {
		if put.path == path {
			return put, nil
		}
	}
	f := p.stored(path)
	content, err := p.content(f)
	if err != nil {
		return plannedPut{}, err
	}
	return plannedPut{path: path, kind: f.Kind, format: f.Format, executable: f.Executable,
		unloaded: f.Unloaded, content: *content}, nil
}
