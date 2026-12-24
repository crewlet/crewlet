package executordomain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/store"
)

// HarnessOverlay is one harness's set of a seat, in memory, as the log will hold it
// once captures that wait are applied: what a launch hands its box while they do.
// EACH IS PLANNED BY THE WRITER'S OWN PLANNER and lands by the apply's own rules,
// held to the set's bounds, so what is laid is what a drain stores
// (TestTheOverlayIsWhatTheDrainStores). Nothing is written, uploaded or published.
type HarnessOverlay struct {
	harnessPlans
	objects HarnessObjects
	snap    harnessSnap
	at      time.Time // when the last landed
}

// ErrHarnessMoved is a set and its instants that show two states of it: it was
// written between the reads, and both are to be read again.
var ErrHarnessMoved = errors.New("executordomain: the set was changed between its read and its instants'")

// NewHarnessOverlay is an overlay of set with nothing laid yet, judged by instants,
// its files opened from objects, at now.
func NewHarnessOverlay(set HarnessSet, instants HarnessInstants, objects HarnessObjects,
	now time.Time) (*HarnessOverlay, error) {

	snap := harnessSnap{set: set, removedAt: instants.SeatRemovedAt, basis: harnessBasis{
		turns: encodedInstants(instants.Turns), lost: encodedInstants(instants.Lost),
		deletes: make(map[string]harnessDelete, len(instants.Deletes))}}
	for path, at := range instants.Deletes {
		snap.basis.deletes[path] = harnessDelete{file: at}
	}
	if set.Version != instants.Version {
		return nil, ErrHarnessMoved
	}
	// LATER THAN EVERYTHING STORED, which the broker dated: the bounds let go of what
	// was written first, and by a clock behind its own a laid file would be that.
	at := now
	for _, f := range set.Files {
		if f.WrittenAt.After(at) {
			at = f.WrittenAt
		}
		snap.basis.versions = append(snap.basis.versions, harnessFileVersion{path: f.Path,
			asOf: store.EncodeTime(instants.Files[f.Path])})
	}
	return &HarnessOverlay{harnessPlans: harnessPlans{now: func() time.Time { return now },
		formats: executorkeep.BuiltinFormats()}, objects: objects, snap: snap, at: at}, nil
}

// Set is the set with what was laid. A file whose content an object of the log's
// holds is opened as any stored one, and one a write would seal is inline.
func (o *HarnessOverlay) Set() HarnessSet { return o.snap.set }

// Lay lays t, a capture that waits under c's operation, as [Writer.ApplyHarnessTurn]
// would apply it now, and answers what it left out. AN ERROR LAYS NOTHING OF IT: one
// the writer would refuse, or one whose objects do not answer. Captures are laid in
// the order they were taken; one whose files rest on another's that was not laid is
// judged as the writer would judge it with that one dropped.
func (o *HarnessOverlay) Lay(ctx context.Context, c Call, t HarnessTurn) (executorkeep.LeftOuts, error) {
	var none executorkeep.LeftOuts
	if t.Handle != o.snap.set.Handle || t.Harness != o.snap.set.Harness {
		return none, invalid("a capture of %s's %s files is laid over %s's %s", t.Handle, t.Harness,
			o.snap.set.Handle, o.snap.set.Harness)
	}
	if err := o.checkTurn(t); err != nil {
		return none, err
	}
	if !t.FiledAt.IsZero() && !jobSince(o.snap.removedAt, c.OpID, t.Unless) {
		return none, fmt.Errorf("%w: %s's %s files", ErrSeatRemoved, t.Handle, t.Harness)
	}
	// AND THAN ITS OWN FILING, as each landing is on the log.
	at := o.at.Add(time.Millisecond)
	if !t.FiledAt.Before(at) {
		at = t.FiledAt.Add(time.Millisecond)
	}
	sealed := capturedObjects(t)
	kept := &overlayObjects{HarnessObjects: o.objects, at: at, contents: map[string]string{}}
	turn := t.Provenance
	_, record, err := o.planHarness(ctx, c, harnessPlanner{ctx: ctx, objects: kept, formats: o.formats, snap: o.snap,
		turn: &turn, op: OpHarnessApply, filedAt: t.FiledAt},
		func(p *harnessPlanner) error { return p.applyTurn(t) },
		&harnessUploads{sealed: maps.Clone(sealed.sealed), text: sealed.text})
	if err != nil {
		return none, err
	}
	if err = storesHeld(ctx, o.objects, record, sealed.sealed, map[objstore.Key]bool{}); err != nil {
		return none, err
	}
	if err = harnessWellFormed(OpHarnessApply, record); err != nil {
		return none, err
	}
	after, err := o.snap.after(record, kept.contents, c.By.Name, at)
	if err != nil {
		return none, err
	}
	o.snap, o.at = after, at
	return record.LeftOut, nil
}

// overlayObjects is an overlay's object store: it keeps what a plan would seal in
// memory, by the key it names it under, and reads the rest from the log's own.
type overlayObjects struct {
	HarnessObjects
	at       time.Time
	contents map[string]string
}

// PutHarnessFile keeps content and names it as its upload would be.
func (o *overlayObjects) PutHarnessFile(_ context.Context, _, _, _, content string) (executorkeep.SealedObject, error) {
	key := objstore.KeyAt(o.at)
	o.contents[key.String()] = content
	contentKey, sealed := o.HarnessFileSealed(int64(len(content)))
	return executorkeep.SealedObject{ContentKey: contentKey, Object: objstore.Object{Key: key,
		Hash: objstore.HashOf([]byte(content)), Size: sealed}}, nil
}

// after is s once record has landed at the instant at, as [applyHarness] writes it,
// each file one of contents holds inline. An entry names its turn and not what that
// turn had read, and the texts no run has merged are not followed: a launch restores
// none.
func (s harnessSnap) after(record HarnessFiles, contents map[string]string, by string, at time.Time) (harnessSnap,
	error) {

	landed := store.EncodeTime(at)
	change := landed
	if !record.AsOf.IsZero() {
		change = store.EncodeTime(record.AsOf)
	}
	files, versions := map[string]HarnessFile{}, map[string]harnessFileVersion{}
	for _, f := range s.set.Files {
		files[f.Path] = f
	}
	for _, v := range s.basis.versions {
		versions[v.path] = v
	}
	lost, turns := maps.Clone(s.basis.lost), maps.Clone(s.basis.turns)
	for _, path := range record.Remove {
		if v, held := versions[path]; held {
			lost[path] = max(lost[path], v.asOf, change)
			delete(files, path)
			delete(versions, path)
		}
	}
	if len(record.Remove) > 0 {
		for _, path := range removalsPast(lost, landed) {
			delete(lost, path)
		}
	}
	for _, put := range record.Put {
		was, held := versions[put.Path]
		if !held { // as [harnessApply.madeAgain] dates it
			if of, known := lost[put.Path]; known {
				was.asOf = of
				delete(lost, put.Path)
			} else if !record.AsOf.IsZero() {
				was.asOf = landed
			}
		}
		f := HarnessFile{Handle: record.Handle, Harness: record.Harness, Path: put.Path, Kind: put.Kind,
			Format: put.Format, Digest: put.Digest, Size: put.Size, KeptBytes: put.keptBytes(),
			Executable: put.Executable, Unloaded: put.Unloaded, Binary: put.Binary, Inline: put.Inline(),
			Content: put.Content, WrittenBy: by, WrittenAt: at}
		if content, ours := contents[put.Object]; ours {
			f.Inline, f.Content = true, content
		} else if !put.Inline() {
			object, err := parsedObject(put.Object, put.ObjectHash, put.ObjectSize)
			if err != nil {
				return harnessSnap{}, fmt.Errorf("executordomain: %s's %s file %q names %w", record.Handle,
					record.Harness, put.Path, err)
			}
			f.Object, f.ContentKey = object, put.ContentKey
		}
		for _, group := range put.Entries {
			for _, key := range group.Keys {
				f.Entries = append(f.Entries, HarnessEntry{Key: key, Turn: group.Turn})
			}
		}
		slices.SortFunc(f.Entries, func(a, b HarnessEntry) int { return cmp.Compare(a.Key, b.Key) })
		files[put.Path] = f
		versions[put.Path] = harnessFileVersion{path: put.Path, asOf: max(was.asOf, change)}
	}
	if record.Turn != nil {
		turns[record.Turn.Turn] = max(turns[record.Turn.Turn], change)
	}
	out := harnessSnap{set: s.set, removedAt: s.removedAt, basis: harnessBasis{removal: s.basis.removal, lost: lost,
		deletes: s.basis.deletes, turns: map[string]int64{}}}
	out.set.Files, out.set.Version = nil, "" // of no version the log holds
	for _, path := range slices.Sorted(maps.Keys(files)) {
		f := files[path]
		out.set.Files, out.basis.versions = append(out.set.Files, f), append(out.basis.versions, versions[path])
		// A TURN NO ENTRY NAMES keeps no row ([harnessApply.forget]).
		for _, e := range f.Entries {
			if of, known := turns[e.Turn]; known {
				out.basis.turns[e.Turn] = of
			}
		}
	}
	return out, nil
}

func encodedInstants(in map[string]time.Time) map[string]int64 {
	out := make(map[string]int64, len(in))
	for key, at := range in {
		out[key] = store.EncodeTime(at)
	}
	return out
}

func decodedInstants(in map[string]int64) map[string]time.Time {
	out := make(map[string]time.Time, len(in))
	for key, at := range in {
		out[key] = store.DecodeTime(at)
	}
	return out
}
