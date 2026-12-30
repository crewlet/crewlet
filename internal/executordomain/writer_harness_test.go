package executordomain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// memoryIndex is a format of one entry per line, keyed by the path the line
// names: an index of memory files, as a harness keeps one.
type memoryIndex struct{}

func (memoryIndex) Name() string { return "memory_index" }

func (memoryIndex) Split(content string) ([]executorkeep.Entry, error) {
	var out []executorkeep.Entry
	for line := range strings.SplitSeq(content, "\n") {
		if line == "" {
			continue
		}
		path, _, _ := strings.Cut(strings.TrimPrefix(line, "- "), " ")
		out = append(out, executorkeep.Entry{Key: path, Text: line})
	}
	return out, nil
}

func (memoryIndex) Join(entries []executorkeep.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

func (memoryIndex) Refers(_ string, e executorkeep.Entry) (string, bool) { return e.Key, true }

// harnessWriter is node n's writer, keeping a memory index as entries.
func harnessWriter(t *testing.T, n *writeNode, objects executordomain.HarnessObjects) *executordomain.Writer {
	t.Helper()
	return harnessWriterWith(t, n, objects, nil)
}

// harnessWriterWith is [harnessWriter] with each of override's formats in
// place of the builtin of its name: a build reading a format otherwise.
func harnessWriterWith(t *testing.T, n *writeNode, objects executordomain.HarnessObjects,
	override executorkeep.Formats) *executordomain.Writer {
	t.Helper()
	formats := executorkeep.BuiltinFormats()
	formats[memoryIndex{}.Name()] = memoryIndex{}
	maps.Copy(formats, override)
	w, err := executordomain.NewWriter(executordomain.WriterDeps{Publisher: n.pub, DB: n.db.Reader(),
		Now: func() time.Time { return writerClock }, Formats: formats, Objects: objects})
	if err != nil {
		t.Fatalf("build the harness writer: %v", err)
	}
	return w
}

// some is a copy that exists.
func some(s string) *string { return &s }

// memory is a memory file's change, kept whole.
func memory(path string, base, captured *string) executorkeep.FileChange {
	return change(path, executorkeep.WholeFile, base, captured)
}

// index is the memory index's change, kept by entry.
func index(base, captured *string) executorkeep.FileChange {
	return change("MEMORY.md", memoryIndex{}, base, captured)
}

// change is a memory file's change in format f, as a capture carries it: its
// base by digests and its content inline.
func change(path string, f executorkeep.Format, base, captured *string) executorkeep.FileChange {
	c := executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: f.Name(), Captured: captured}
	if base != nil {
		b := executorkeep.BaseOf(f, *base)
		c.Base = &b
	}
	if captured != nil {
		c.Digest, c.Size = executorkeep.FileDigest(*captured), int64(len(*captured))
	}
	return c
}

// turnOf is one turn's capture of ana's Claude Code files.
func turnOf(turn string, files ...executorkeep.FileChange) executordomain.HarnessTurn {
	return executordomain.HarnessTurn{Handle: "ana", Harness: "claude-code",
		Provenance: executorkeep.TurnProvenance{Turn: turn}, Files: files}
}

// applyTurn applies a turn on n and fails the test unless it is recorded.
func applyTurn(t *testing.T, w *executordomain.Writer, ht executordomain.HarnessTurn) executordomain.HarnessResult {

	t.Helper()
	res, err := w.ApplyHarnessTurn(t.Context(), engineCall(), ht)
	if err != nil || res.Outcome != statelog.OutcomeApplied || !res.Recorded {
		t.Fatalf("turn %s's apply answered (%+v, %v)", ht.Provenance.Turn, res, err)
	}
	return res
}

// harnessSet is ana's Claude Code files as n reads them.
func harnessSet(t *testing.T, n *writeNode) executordomain.HarnessSet {
	t.Helper()
	read, err := n.reader().HarnessSet(t.Context(), "ana", "claude-code", statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read ana's harness files: %v", err)
	}
	return read.Set
}

// leftOuts is what each take of ana's Claude Code set left out, the newest
// first, less one that left nothing out.
func leftOuts(t *testing.T, n *writeNode) []executordomain.HarnessLeftOut {
	t.Helper()
	return slices.DeleteFunc(listedTakes(t, n), func(l executordomain.HarnessLeftOut) bool { return l.Empty() })
}

// listedTakes is each take of ana's Claude Code set that its rows hold, the
// newest first, as a person's view of her memory reads it on n.
func listedTakes(t *testing.T, n *writeNode) []executordomain.HarnessLeftOut {
	t.Helper()
	page, err := n.reader().HarnessSets(t.Context(), "ana", "", statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("list ana's harness sets: %v", err)
	}
	for _, set := range page.Sets {
		if set.Harness == "claude-code" {
			if set.LeftOuts == nil {
				t.Fatal("the listing answers a set's left-outs as not known")
			}
			return set.LeftOuts
		}
	}
	return nil
}

// oneLeftOut is the one take n's set names left out, failing t for any other
// count.
func oneLeftOut(t *testing.T, n *writeNode) executordomain.HarnessLeftOut {
	t.Helper()
	takes := leftOuts(t, n)
	if len(takes) != 1 {
		t.Fatalf("the set names what %d takes left out, %+v; want one's", len(takes), takes)
	}
	return takes[0]
}

// fileIn is the file at path in set, and whether it holds one.
func fileIn(set executordomain.HarnessSet, path string) (executordomain.HarnessFile, bool) {
	i := slices.IndexFunc(set.Files, func(f executordomain.HarnessFile) bool { return f.Path == path })
	if i < 0 {
		return executordomain.HarnessFile{}, false
	}
	return set.Files[i], true
}

// TWO RUNS' APPLIES ON ONE FILE BOTH LAND: each decides from the set as it
// stands when it lands, so the second, planned on a node that had not applied
// the first, plans again and merges its own diff onto what the first kept,
// each entry naming the turn that wrote it. Mutation: publish the first plan
// whatever the decide's snapshot holds, and the first run's entry is lost.
func TestTwoRunsAppliesOnOneFileBothLand(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	seed := "- memory/a.md about a\n"
	first, second, third := newTurnID(), newTurnID(), newTurnID()
	applyTurn(t, harnessWriter(t, a, objects), turnOf(first, index(nil, some(seed))))
	applyTurn(t, harnessWriter(t, a, objects), turnOf(second, index(some(seed), some(seed+"- memory/x.md about x\n"))))
	// B HAS APPLIED NEITHER when its run's capture is planned.
	applyTurn(t, harnessWriter(t, b, objects), turnOf(third, index(some(seed), some(seed+"- memory/y.md about y\n"))))

	f, ok := fileIn(harnessSet(t, b), "MEMORY.md")
	if want := seed + "- memory/x.md about x\n- memory/y.md about y\n"; !ok || f.Content != want {
		t.Fatalf("after both runs the index is %q; want %q", f.Content, want)
	}
	wrote := map[string]string{}
	for _, e := range f.Entries {
		if e.Provenance == nil || e.Provenance.Turn != e.Turn {
			t.Errorf("entry %q names turn %q with provenance %+v", e.Key, e.Turn, e.Provenance)
		}
		wrote[e.Key] = e.Turn
	}
	if want := map[string]string{"memory/a.md": first, "memory/x.md": second, "memory/y.md": third}; !mapsEqual(wrote, want) {
		t.Errorf("the entries were written by %v; want %v", wrote, want)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A PERSON'S DELETE BETWEEN A TURN'S RESTORE AND ITS CAPTURE STICKS: removing a
// file also drops the index entry naming it, a turn that still holds both as it
// was given them changes nothing, and one that rewrote the file is told its
// change was left out. Mutation: write every captured file rather than the
// turn's diff, and the delete is undone.
func TestADeleteDuringATurnSticks(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	idx := "- memory/a.md about a\n- memory/b.md about b\n"
	given := []executorkeep.FileChange{index(nil, some(idx)), memory("memory/a.md", nil, some("A")),
		memory("memory/b.md", nil, some("B"))}
	applyTurn(t, w, turnOf(newTurnID(), given...))

	removed, err := w.RemoveHarnessFile(t.Context(), engineCall(), "ana", "claude-code", "memory/b.md", nil)
	if err != nil || !removed.Recorded {
		t.Fatalf("the person's delete answered (%+v, %v)", removed, err)
	}
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Content != "- memory/a.md about a\n" {
		t.Fatalf("the delete left the index %q, still naming the file it removed", f.Content)
	}
	untouched := applyTurn(t, w, turnOf(newTurnID(), index(some(idx), some(idx)),
		memory("memory/b.md", some("B"), some("B"))))
	set := harnessSet(t, n)
	if _, ok := fileIn(set, "memory/b.md"); ok || !untouched.LeftOut.Empty() {
		t.Errorf("a turn that did not touch the deleted file brought it back, or was told it left out %+v",
			untouched.LeftOut)
	}
	if f, _ := fileIn(set, "MEMORY.md"); f.Content != "- memory/a.md about a\n" {
		t.Errorf("a turn that did not touch the index's deleted entry brought it back: %q", f.Content)
	}

	const again = "B, learned again"
	rewrote := applyTurn(t, w, turnOf(newTurnID(), memory("memory/b.md", some("B"), some(again))))
	if f, ok := fileIn(harnessSet(t, n), "memory/b.md"); ok {
		t.Errorf("a turn that rewrote the deleted file brought it back: %+v", f)
	}
	if want := []executorkeep.LeftOut{{Path: "memory/b.md", Why: executorkeep.LeftChangedMeanwhile,
		Size: int64(len(again))}}; !slices.Equal(rewrote.LeftOut.Files, want) {
		t.Errorf("a turn that rewrote the deleted file was told %+v was left out, want %+v", rewrote.LeftOut.Files, want)
	}
}

// A FILE PAST THE RECORD'S INLINE ROOM IS ONE SEALED OBJECT ITS ROW NAMES, and
// the record that wrote it names it to the object store's collector through
// the table internal/objstore/references declares; a small file stays on its
// row. Mutation: keep every content inline, and the record is refused past
// the log's bound; answer no reference for it, and the collector deletes it.
func TestAFilePastTheInlineRoomIsAnObjectItsRowNames(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	big := strings.Repeat("m", executordomain.HarnessInlineMaxBytes+1)
	applyTurn(t, harnessWriter(t, n, objects), turnOf(newTurnID(), memory("memory/big.md", nil, some(big)),
		memory("memory/small.md", nil, some("small"))))

	set := harnessSet(t, n)
	f, ok := fileIn(set, "memory/big.md")
	if !ok || f.Inline || f.Content != "" || f.Object.Key == (objstore.Key{}) || f.KeptBytes != int64(len(big)) {
		t.Fatalf("the large file's row is %+v; want it naming an object, its content off the row", f)
	}
	got, err := objects.OpenHarnessFile(t.Context(), f)
	if err != nil || got != big {
		t.Errorf("the object opened as %d bytes (%v); want the %d written", len(got), err, len(big))
	}
	if small, _ := fileIn(set, "memory/small.md"); !small.Inline || small.Content != "small" {
		t.Errorf("the small file's row is %+v; want its content on the row", small)
	}

	if executordomain.HarnessFileReferences.Table != "executor_harness_files" ||
		executordomain.HarnessFileReferences.Standing != objstore.Required {
		t.Errorf("the declaration is %s, %s", executordomain.HarnessFileReferences.Table,
			executordomain.HarnessFileReferences.Standing)
	}
	refs, err := executordomain.HarnessFileReferences.Records(lastRecord(t, n))
	if err != nil || len(refs) != 1 || refs[0].Object.Key != f.Object.Key || !refs[0].Names {
		t.Errorf("the record's references are %+v (%v); want the one object its row names", refs, err)
	}
}

// lastRecord is the newest record body on n's log.
func lastRecord(t *testing.T, n *writeNode) []byte {
	t.Helper()
	last, err := n.log.End(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	_, payload, _, ok, err := n.log.At(t.Context(), last)
	if err != nil || !ok {
		t.Fatalf("read record %d: %v (held %v)", last, err, ok)
	}
	body, verdict := n.verifier.Open(payload)
	if verdict != recordseal.Verified {
		t.Fatalf("record %d did not verify: %s", last, verdict)
	}
	return body
}

// PAST A BOUND, AN APPLY KEEPS WHAT FITS AND NAMES WHAT IT LEFT OUT, and no
// index entry names a file it left out: a file past its own bound, one that is
// not text, one whose path is no path, and, in path order, the file the set's
// bytes had no room left for. Mutation: drop a file past the set's bound
// silently, or keep the index entry naming it, and this goes red.
func TestPastABoundWhatAnApplyLeftOutIsNamed(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	part := strings.Repeat("p", 900<<10)
	idx := "- memory/big1.md one\n- memory/big2.md two\n- memory/big3.md three\n- memory/huge.md huge\n"
	turn := newTurnID()
	res := applyTurn(t, harnessWriter(t, n, objects), turnOf(turn, index(nil, some(idx)),
		memory("memory/big1.md", nil, some(part)), memory("memory/big2.md", nil, some(part)),
		memory("memory/big3.md", nil, some(part)),
		memory("memory/huge.md", nil, some(strings.Repeat("h", executorkeep.HarnessFileMaxBytes+1))),
		memory("memory/bin.md", nil, some("\xff\xfe")), memory("../escape.md", nil, some("out"))))

	want := []executorkeep.LeftOut{{Path: "../escape.md", Why: executorkeep.LeftBadPath},
		{Path: "memory/bin.md", Why: executorkeep.LeftNotText},
		{Path: "memory/huge.md", Why: executorkeep.LeftTooLarge},
		{Path: "memory/big3.md", Why: executorkeep.LeftOverSet}}
	sameLeftOut := func(got []executorkeep.LeftOut) bool {
		return len(got) == len(want) && !slices.ContainsFunc(want, func(w executorkeep.LeftOut) bool {
			return !slices.Contains(got, w)
		})
	}
	if !sameLeftOut(res.LeftOut.Files) || res.LeftOut.More != 0 {
		t.Errorf("the apply answered left out %+v; want %+v", res.LeftOut, want)
	}
	set := harnessSet(t, n)
	if left := oneLeftOut(t, n); left.Turn != turn || !sameLeftOut(left.Files) {
		t.Errorf("the set's left-out row is %+v; want %+v of turn %s", left, want, turn)
	}
	var kept []string
	for _, f := range set.Files {
		kept = append(kept, f.Path)
	}
	if !slices.Equal(kept, []string{"MEMORY.md", "memory/big1.md", "memory/big2.md"}) {
		t.Errorf("the set keeps %q", kept)
	}
	if set.Bytes() > executorkeep.HarnessSetMaxBytes {
		t.Errorf("the set keeps %d bytes, past its bound %d", set.Bytes(), executorkeep.HarnessSetMaxBytes)
	}
	if f, _ := fileIn(set, "MEMORY.md"); f.Content != "- memory/big1.md one\n- memory/big2.md two\n" {
		t.Errorf("the index is %q, naming a file the apply left out", f.Content)
	}
}

// A PERSON'S EDIT OF ONE ENTRY TAKES THAT ENTRY ALONE, and a file or entry the
// set does not hold is ErrNotFound rather than a write of nothing. Mutation:
// remove the whole file for an entry's delete, and the other entry is gone.
func TestAnEntrysDeleteTakesThatEntryAlone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some("- memory/a.md a\n- memory/b.md b\n"))))

	res, err := w.RemoveHarnessEntry(t.Context(), engineCall(), "ana", "claude-code", "MEMORY.md", "memory/a.md")
	if err != nil || !res.Recorded {
		t.Fatalf("the entry's delete answered (%+v, %v)", res, err)
	}
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Content != "- memory/b.md b\n" {
		t.Errorf("after the entry's delete the index is %q", f.Content)
	}
	if _, err = w.RemoveHarnessEntry(t.Context(), engineCall(), "ana", "claude-code", "MEMORY.md",
		"memory/a.md"); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("deleting an entry the file lacks answered %v; want ErrNotFound", err)
	}
	if _, err = w.RemoveHarnessFile(t.Context(), engineCall(), "ana", "claude-code",
		"memory/none.md", nil); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("deleting a file the set lacks answered %v; want ErrNotFound", err)
	}
}

// A SEAT'S REMOVAL TAKES ITS HARNESS FILES WITH IT, and a seat holding only
// harness files is one a retirement can find. Mutation: leave the harness
// tables out of the seat's removal, and its files outlive it.
func TestASeatsRemovalTakesItsHarnessFiles(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	leaves := turnOf(newTurnID(), memory("memory/a.md", nil, some("A")))
	leaves.LeftOut.Add("memory/z.bin", executorkeep.LeftNotText)
	applyTurn(t, harnessWriter(t, n, objects), leaves)
	handles, err := n.reader().Handles(t.Context(), statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || !slices.Equal(handles, []string{"ana"}) {
		t.Fatalf("the seats holding rows are %q (%v); want the seat holding only harness files", handles, err)
	}
	if _, err = n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatalf("remove the seat: %v", err)
	}
	if set := harnessSet(t, n); len(set.Files) != 0 {
		t.Errorf("the removed seat still keeps %d harness files", len(set.Files))
	}
	if takes := leftOuts(t, n); len(takes) != 0 {
		t.Errorf("the removed seat still names %+v left out", takes)
	}
}

// A FILE THE CAPTURE SEALED IS KEPT IN THAT OBJECT, and what the capture left
// out before the writer is named beside what the writer left out: a turn's
// request carries an object reference, never the bytes past its room, and a
// merge that keeps the file as the turn left it names the object rather than
// seal it again. Mutation: seal every planned content anew, and the row names
// another object; drop the turn's left-out files, and the set never names
// them.
func TestACapturesSealedFileIsKeptInItsObject(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	big := strings.Repeat("m", executordomain.HarnessInlineMaxBytes+1)
	sealed, err := objects.PutHarnessFile(t.Context(), "ana", "claude-code", "memory/big.md", big)
	if err != nil {
		t.Fatalf("seal the captured file: %v", err)
	}
	f := memory("memory/big.md", nil, nil)
	f.Object, f.Digest, f.Size = &sealed, executorkeep.FileDigest(big), int64(len(big))
	ht := turnOf(newTurnID(), f)
	ht.LeftOut.Add("skills/deploy/SKILL.md", executorkeep.LeftDelivered)
	res := applyTurn(t, harnessWriter(t, n, objects), ht)

	set := harnessSet(t, n)
	row, ok := fileIn(set, "memory/big.md")
	if !ok || row.Inline || row.Object.Key != sealed.Object.Key {
		t.Fatalf("the sealed file's row is %+v; want it naming the capture's object %s", row, sealed.Object.Key)
	}
	want := []executorkeep.LeftOut{{Path: "skills/deploy/SKILL.md", Why: executorkeep.LeftDelivered}}
	if left := oneLeftOut(t, n); !slices.Equal(res.LeftOut.Files, want) || !slices.Equal(left.Files, want) {
		t.Errorf("the apply named left out %+v and the set %+v; want %+v", res.LeftOut, left, want)
	}
}

// AN APPLY THAT CHANGES NO FILE STILL RECORDS WHAT IT LEFT OUT: a take a
// still-running harness or a rewritten launch record keeps from merging names
// its files on the log beside the set, keeping every file as it stood. THE
// SEAT'S NEXT APPLY LEAVES THAT ROW, whether it leaves nothing out itself or
// names files of its own: no other word of the take is left once its run is
// gone.
//
// Mutations, each red: publish nothing for an apply with no file; drop another
// turn's row in an apply that left nothing out, or in one that did.
func TestAnApplyOfNoFileRecordsWhatItLeftOut(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("kept"))))
	ht := turnOf(newTurnID())
	ht.LeftOut.Add("memory/a.md", executorkeep.LeftStillRunning)
	applyTurn(t, w, ht)
	set := harnessSet(t, n)
	want := []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftStillRunning}}
	if f, ok := fileIn(set, "memory/a.md"); !ok || f.Content != "kept" {
		t.Errorf("the file reads %+v after an apply of no file; want it as kept", f)
	}
	if left := oneLeftOut(t, n); left.Turn != ht.Provenance.Turn || !slices.Equal(left.Files, want) {
		t.Fatalf("the set's left-out row is %+v; want %+v of turn %s", left, want, ht.Provenance.Turn)
	}
	applyTurn(t, w, turnOf(newTurnID()))
	if left := oneLeftOut(t, n); left.Turn != ht.Provenance.Turn || !slices.Equal(left.Files, want) {
		t.Errorf("after a clean apply the set names %+v; want the earlier take's", left)
	}
	next := turnOf(newTurnID())
	next.LeftOut.Add("memory/b.bin", executorkeep.LeftNotText)
	applyTurn(t, w, next)
	if takes := leftOuts(t, n); len(takes) != 2 || !slices.Equal(takes[0].Files, next.LeftOut.Files) ||
		takes[1].Turn != ht.Provenance.Turn || !slices.Equal(takes[1].Files, want) {
		t.Errorf("after a take leaving another file out the set names %+v; want its own, then the earlier", takes)
	}
}

// newerIndex is [memoryIndex] as a newer build's format, which this one lacks.
type newerIndex struct{ memoryIndex }

func (newerIndex) Name() string { return "newer_entries" }

// A CAPTURE OF A NEWER BUILD'S FORMAT OR KIND IS REFUSED AS UNKNOWN HERE, NOT FOR
// GOOD: a file's format or kind, or its author's kind, that this build does not
// know answers ErrUnknownFormat and never ErrInvalid, writes nothing, and the
// same operation asked of a node that knows the format lands. A capture of no
// file has nothing to wait for, so its unknown author is ErrInvalid.
//
// Mutations, each red: answer ErrInvalid for any of the three; judge the author
// after its provenance is validated; judge an author where no file is named.
func TestACaptureOfANewerBuildIsNotRefusedForGood(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	newer := executorkeep.Formats{newerIndex{}.Name(): newerIndex{}}
	format := memory("memory/a.md", nil, some("A"))
	format.Format = newerIndex{}.Name()
	kind := memory("memory/a.md", nil, some("A"))
	kind.Kind = "newer_kind"
	author := turnOf(newTurnID(), memory("memory/a.md", nil, some("A")))
	author.Provenance.Authors = []executorkeep.EntryAuthor{{Kind: "newer_author"}}
	call, held := engineCall(), turnOf(newTurnID(), format)
	for name, ht := range map[string]executordomain.HarnessTurn{"a format": held,
		"a kind": turnOf(newTurnID(), kind), "an author's kind": author} {
		if res, err := w.ApplyHarnessTurn(t.Context(), call, ht); !errors.Is(err, executordomain.ErrUnknownFormat) ||
			errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("%s of a newer build answered (%+v, %v); want ErrUnknownFormat alone", name, res, err)
		}
	}
	if files := harnessSet(t, n).Files; len(files) != 0 {
		t.Fatalf("the refused captures wrote %+v; want nothing", files)
	}
	res, err := harnessWriterWith(t, n, objects, newer).ApplyHarnessTurn(t.Context(), call, held)
	if _, ok := fileIn(harnessSet(t, n), "memory/a.md"); err != nil || !ok {
		t.Errorf("a node that knows the format answered (%+v, %v), kept %v; want it applied", res, err, ok)
	}
	author.Files = nil
	if _, err = w.ApplyHarnessTurn(t.Context(), engineCall(), author); !errors.Is(err, executordomain.ErrInvalid) {
		t.Errorf("a capture of no file by an unknown author answered %v; want ErrInvalid", err)
	}
}

// A CHANGE NO CAPTURE MAKES IS REFUSED, NEVER GUESSED AT: content inline and
// in an object at once, inline content its digest does not name, and a base
// keying one entry twice. Mutation: drop a check, and that change applies.
func TestAChangeNoCaptureMakesIsRefused(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	both := memory("memory/a.md", nil, some("A"))
	both.Object = &executorkeep.SealedObject{}
	lying := memory("memory/a.md", nil, some("A"))
	lying.Digest = executorkeep.FileDigest("B")
	twice := memory("memory/a.md", some("A"), some("B"))
	twice.Base.Entries = append(twice.Base.Entries, twice.Base.Entries[0])
	gone := memory("memory/a.md", some("A"), nil)
	gone.Executable = true
	for name, f := range map[string]executorkeep.FileChange{"inline and sealed": both, "a lying digest": lying,
		"a base keyed twice": twice, "an executable removal": gone} {
		if _, err := w.ApplyHarnessTurn(t.Context(), engineCall(), turnOf(newTurnID(), f)); !errors.Is(err,
			executordomain.ErrInvalid) {
			t.Errorf("%s: the apply answered %v; want ErrInvalid", name, err)
		}
	}
}

// personDelete is a person's delete as the engine's port publishes it: the
// person as the call's actor, under the request's own operation.
func personDelete(path, entry string) executordomain.Call {
	by := iam.Actor{Name: "jane", Kind: iam.ActorHuman, OperatorID: "session:jane-1"}
	return executordomain.Call{By: by, OpID: executordomain.HarnessRemoveOpID(time.Now(), newTurnID(), by,
		"ana", "claude-code", path, entry)}
}

// A PERSON DELETES A FILE AND ITS INDEX LINES GO: every entry of another file
// whose format refers to the path deleted goes with it, and the rest stay.
// Mutation: skip the index rule on a person's delete, and the index still
// names the file.
func TestAPersonDeletesAFileAndItsIndexLinesGo(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some("- memory/a.md about a\n- memory/b.md about b\n")),
		memory("memory/a.md", nil, some("A")), memory("memory/b.md", nil, some("B"))))

	res, err := w.RemoveHarnessFile(t.Context(), personDelete("memory/b.md", ""), "ana", "claude-code",
		"memory/b.md", nil)
	if err != nil || res.Outcome != statelog.OutcomeApplied || !res.Recorded {
		t.Fatalf("the person's delete answered (%+v, %v)", res, err)
	}
	set := harnessSet(t, n)
	if _, ok := fileIn(set, "memory/b.md"); ok {
		t.Error("the file deleted is still kept")
	}
	if f, _ := fileIn(set, "MEMORY.md"); f.Content != "- memory/a.md about a\n" {
		t.Errorf("the index is %q after the delete, want only the line naming what is kept", f.Content)
	}
	if _, ok := fileIn(set, "memory/a.md"); !ok {
		t.Error("a file the delete did not name went with it")
	}
}

// A PERSON'S DELETE OF A CLAUDE CODE MEMORY TAKES ITS MEMORY.md LINE: the
// delete goes through the writer's registered formats, so Claude Code's own
// index drops the line naming the topic file deleted, and keeps the rest.
// Mutation: plan a person's delete with no format, or the whole file's, and
// the index still points at a file that is gone.
func TestAPersonsDeleteOfAClaudeMemoryTakesItsIndexLine(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(),
		change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some("- [A](a.md) - about a\n- [B](b.md) - about b\n")),
		memory("a.md", nil, some("A")), memory("b.md", nil, some("B"))))

	if _, err := w.RemoveHarnessFile(t.Context(), personDelete("b.md", ""), "ana", "claude-code",
		"b.md", nil); err != nil {
		t.Fatalf("the person's delete: %v", err)
	}
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Content != "- [A](a.md) - about a\n" {
		t.Errorf("MEMORY.md is %q after b.md's delete, want only a.md's line", f.Content)
	}
}

// A PERSON DELETES ONE ENTRY, AND AN EMPTIED FILE GOES: deleting a file's last
// entry removes the file, and with it every index line naming it. Mutation:
// keep a file with no entry, and an empty index stays behind.
func TestAPersonDeletesOneEntryAndAnEmptiedFileGoes(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some("- memory/a.md a\n"))))

	res, err := w.RemoveHarnessEntry(t.Context(), personDelete("MEMORY.md", "memory/a.md"), "ana",
		"claude-code", "MEMORY.md", "memory/a.md")
	if err != nil || !res.Recorded {
		t.Fatalf("the entry's delete answered (%+v, %v)", res, err)
	}
	if f, ok := fileIn(harnessSet(t, n), "MEMORY.md"); ok {
		t.Errorf("the index emptied of its last entry is still kept as %q", f.Content)
	}
}

// THE DELETE RECORD NAMES THE PERSON, not `system`: the record's actor and
// every row it rewrote carry who asked (ADR-0073's amendment). Mutation:
// publish it under the engine's own actor, and both name `system`.
func TestTheDeleteRecordNamesThePerson(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some("- memory/a.md a\n- memory/b.md b\n")),
		memory("memory/b.md", nil, some("B"))))

	if _, err := w.RemoveHarnessFile(t.Context(), personDelete("memory/b.md", ""), "ana", "claude-code",
		"memory/b.md", nil); err != nil {
		t.Fatal(err)
	}
	record, err := executordomain.Decode(lastRecord(t, n))
	if err != nil {
		t.Fatal(err)
	}
	if record.Actor != "jane" || record.ActorKind != iam.ActorHuman {
		t.Errorf("the delete's record names %s (%s), want the person, jane", record.Actor, record.ActorKind)
	}
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.WrittenBy != "jane" {
		t.Errorf("the index the delete rewrote names %q its writer, want the person, jane", f.WrittenBy)
	}
}

// skill is a skill file's change, kept whole.
func skill(path, content string) executorkeep.FileChange {
	c := change(path, executorkeep.WholeFile, nil, some(content))
	c.Kind = executorkeep.FileSkill
	return c
}

// A FILE'S EXECUTABLE BIT IS KEPT WITH IT AND READ ON EVERY NODE, merged as its
// content is: a script's bit is what another node reads; a run's new content
// keeps it; a run that changed only the bit is a change; a run whose box was
// given the bit as it left it does not undo another's; and an executable index
// keeps it through a rewrite the index rule makes.
//
// Mutations, each red: leave the bit off the record, the row's write or its
// read; write nothing where the content is unchanged; take every capture's bit
// over what is stored; drop the bit in the index rule's rewrite.
func TestAFilesExecutableBitIsKeptOnEveryNode(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, a, objects)
	const path = "skills/deploy/run.sh"
	script := func(base, captured *string, was, is bool) executorkeep.FileChange {
		c := change(path, executorkeep.WholeFile, base, captured)
		c.Kind, c.Executable = executorkeep.FileSkill, is
		if c.Base != nil {
			c.Base.Executable = was
		}
		return c
	}
	holds := func(when, at, content string, executable bool) {
		t.Helper()
		b.drain()
		f, ok := fileIn(harnessSet(t, b), at)
		if !ok || f.Content != content || f.Executable != executable {
			t.Errorf("%s, another node reads %s as (%q, executable %v, held %v); want (%q, %v)", when, at,
				f.Content, f.Executable, ok, content, executable)
		}
	}
	applyTurn(t, w, turnOf(newTurnID(), script(nil, some("one"), false, true)))
	holds("a run wrote a script", path, "one", true)
	applyTurn(t, w, turnOf(newTurnID(), script(some("one"), some("two"), true, true)))
	holds("a run edited it", path, "two", true)
	applyTurn(t, w, turnOf(newTurnID(), script(some("two"), some("two"), true, false)))
	holds("a run cleared its bit alone", path, "two", false)
	// A RUN GIVEN THE SCRIPT BEFORE THAT and leaving its bit as given changes
	// the content alone.
	applyTurn(t, w, turnOf(newTurnID(), script(some("two"), some("three"), true, true)))
	holds("a concurrent run edited it", path, "three", false)
	applyTurn(t, w, turnOf(newTurnID(), script(some("three"), some("three"), false, true)))
	holds("a run set its bit alone", path, "three", true)

	both := "- memory/a.md about a\n- memory/b.md about b\n"
	list := index(nil, some(both))
	list.Executable = true
	applyTurn(t, w, turnOf(newTurnID(), list, memory("memory/a.md", nil, some("A")), memory("memory/b.md", nil, some("B"))))
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", some("A"), nil)))
	holds("the index rule rewrote it", "MEMORY.md", "- memory/b.md about b\n", true)
}

// lastHarnessRecord is the newest record on n's log, decoded.
func lastHarnessRecord(t *testing.T, n *writeNode) (executordomain.RecordEnvelope, executordomain.HarnessFiles) {
	t.Helper()
	last, err := n.log.End(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, payload, _, _, err := n.log.At(t.Context(), last)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := n.verifier.Open(payload)
	rec, err := executordomain.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	var files executordomain.HarnessFiles
	if err := json.Unmarshal(rec.Mutation, &files); err != nil {
		t.Fatal(err)
	}
	return rec.RecordEnvelope, files
}

// A SKILL IS DELETED WHOLE, IN ONE RECORD: deleting a skill's directory
// removes every file under it as one remove, a sibling skill and a file of no
// skill staying; a file of the skill, its SKILL.md included, is refused alone
// ([executordomain.PartOfSkillError]) as a delete and as an entry's delete, and
// the set is unchanged.
//
// Mutations, each red: remove the directory's SKILL.md alone; let a file of
// the skill through; publish a record a file.
func TestASkillIsDeletedWholeInOneRecord(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), skill("skills/deploy/SKILL.md", "deploy"),
		skill("skills/deploy/scripts/go.sh", "go"), skill("skills/deploy/ref/notes.md", "notes"),
		skill("skills/review/SKILL.md", "review"), memory("memory/a.md", nil, some("A"))))
	before := harnessSet(t, n)

	for _, part := range []string{"skills/deploy/scripts/go.sh", "skills/deploy/SKILL.md"} {
		_, err := w.RemoveHarnessFile(t.Context(), personDelete(part, ""), "ana", "claude-code", part, nil)
		var refused *executordomain.PartOfSkillError
		if !errors.As(err, &refused) || refused.Skill != "skills/deploy" || refused.Path != part ||
			!errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("deleting %s alone answered %v; want PartOfSkillError naming skills/deploy", part, err)
		}
		_, err = w.RemoveHarnessEntry(t.Context(), personDelete(part, "x"), "ana", "claude-code", part, "x")
		if !errors.As(err, &refused) {
			t.Errorf("deleting an entry of %s answered %v; want PartOfSkillError", part, err)
		}
	}
	if after := harnessSet(t, n); len(after.Files) != len(before.Files) {
		t.Fatalf("a refused delete changed the set: %d files, want %d", len(after.Files), len(before.Files))
	}

	res, err := w.RemoveHarnessFile(t.Context(), personDelete("skills/deploy", ""), "ana", "claude-code",
		"skills/deploy", nil)
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("the skill's delete answered (%+v, %v)", res, err)
	}
	env, files := lastHarnessRecord(t, n)
	slices.Sort(files.Remove)
	if env.Op != executordomain.OpHarnessRemove || !slices.Equal(files.Remove, []string{
		"skills/deploy/SKILL.md", "skills/deploy/ref/notes.md", "skills/deploy/scripts/go.sh"}) {
		t.Errorf("the skill's delete recorded %s removing %q; want one remove of its three files", env.Op,
			files.Remove)
	}
	var kept []string
	for _, f := range harnessSet(t, n).Files {
		kept = append(kept, f.Path)
	}
	slices.Sort(kept)
	if !slices.Equal(kept, []string{"memory/a.md", "skills/review/SKILL.md"}) {
		t.Errorf("after the skill's delete the set holds %q; want the other skill and the memory", kept)
	}
	if _, err := w.RemoveHarnessFile(t.Context(), personDelete("skills/review/x", ""), "ana", "claude-code",
		"skills/review/x", nil); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("deleting a path that is neither a file nor a skill answered %v; want ErrNotFound", err)
	}
}

// A SKILL'S DELETE TAKES NO OTHER SKILL, stored or with only texts not merged: not one
// nested below it, nor every skill of the seat where a run wrote a SKILL.md straight
// into the folder they stand in. The folder is not found; that file goes by itself.
//
// Mutations, each red: take every file below the path; take every text below it; let the
// folder be a skill.
func TestASkillsDeleteTakesNoOtherSkill(t *testing.T) {
	t.Parallel()
	const stray, md, script, nested = "skills/SKILL.md", "skills/ops/SKILL.md", "skills/ops/run.sh",
		"skills/ops/release/SKILL.md"
	paths := []string{stray, md, nested, script}
	for name, stands := range map[string]bool{"stored": true, "only as texts": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			var first, lost, gone []executorkeep.FileChange
			for _, p := range paths {
				first = append(first, skillFile(p, nil, some("stands")))
				lost = append(lost, skillFile(p, some("never given"), some("lost")))
				gone = append(gone, skillFile(p, some("stands"), nil))
			}
			applyTurn(t, w, turnOf(newTurnID(), first...))
			applyTurn(t, w, turnOf(newTurnID(), lost...))
			if !stands {
				applyTurn(t, w, turnOf(newTurnID(), gone...))
			}
			holds := func(what string, want ...string) {
				t.Helper()
				var files []string
				for _, f := range harnessSet(t, n).Files {
					files = append(files, f.Path)
				}
				slices.Sort(files)
				texts := slices.Sorted(maps.Keys(unmergedTexts(t, n)))
				if stands && !slices.Equal(files, want) || !stands && len(files) != 0 || !slices.Equal(texts, want) {
					t.Errorf("%s: the set holds %q and the texts of %q; want both of %q", what, files, texts, want)
				}
			}
			holds("the premise", slices.Sorted(slices.Values(paths))...)
			if _, err := w.RemoveHarnessFile(t.Context(), personDelete("skills", ""), "ana", "claude-code", "skills",
				nil); !errors.Is(err, executordomain.ErrNotFound) {
				t.Errorf("a delete of the folder the skills stand in: %v; want not found", err)
			}
			holds("after the folder's", slices.Sorted(slices.Values(paths))...)
			deletes(t, w, "skills/ops")
			holds("after the outer skill's", stray, nested)
			deletes(t, w, stray)
			holds("after the stray file's own", nested)
		})
	}
}

// A PERSON'S DELETE OF A SKILL FORGETS ITS RECORD, as the harness's own delete
// does: Hermes's .usage.json loses the member named as Hermes names the skill
// (its frontmatter's name, not its directory), and keeps every other skill's.
// Mutation: delete the skill's files alone, and its record stays.
func TestAPersonsDeleteOfASkillForgetsItsRecord(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	usage := "{\n  \"deploy-notes\": {\n    \"created_by\": \"agent\"\n  },\n  \"review\": {\n    \"use_count\": 2\n  }\n}"
	record := change("skills/.usage.json", executorkeep.HermesSkillUsage, nil, some(usage))
	record.Kind = executorkeep.FileSkill
	applyTurn(t, w, turnOf(newTurnID(), skill("skills/deploy/SKILL.md", "---\nname: deploy-notes\n---\n"),
		skill("skills/review/SKILL.md", "---\nname: review\n---\n"), record))

	if _, err := w.RemoveHarnessFile(t.Context(), personDelete("skills/deploy", ""), "ana", "claude-code",
		"skills/deploy", nil); err != nil {
		t.Fatal(err)
	}
	f, ok := fileIn(harnessSet(t, n), "skills/.usage.json")
	if want := "{\n  \"review\": {\n    \"use_count\": 2\n  }\n}"; !ok || f.Content != want {
		t.Errorf("after the skill's delete its record file holds %q (%v); want %q", f.Content, ok, want)
	}
}

// THE FILES A HARNESS LOADS TAKE THE SET'S ROOM BEFORE THOSE IT ONLY KEEPS: an
// archived skill, which sorts first by path, is left out past the bound so the
// live skills are kept. Mutation: fill the room in path order alone, and a
// live skill is left out for the archive.
func TestTheFilesAHarnessLoadsTakeTheSetsRoomFirst(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	part := strings.Repeat("p", 700<<10)
	archived := skill("skills/.archive/old/SKILL.md", part)
	archived.Unloaded = true
	res := applyTurn(t, harnessWriter(t, n, objects), turnOf(newTurnID(), archived,
		skill("skills/live1/SKILL.md", part), skill("skills/live2/SKILL.md", part)))

	want := []executorkeep.LeftOut{{Path: "skills/.archive/old/SKILL.md", Why: executorkeep.LeftOverSet}}
	if !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the apply left out %+v; want %+v", res.LeftOut.Files, want)
	}
	var kept []string
	for _, f := range harnessSet(t, n).Files {
		kept = append(kept, f.Path)
	}
	if !slices.Equal(kept, []string{"skills/live1/SKILL.md", "skills/live2/SKILL.md"}) {
		t.Errorf("the set keeps %q; want both live skills", kept)
	}
}

// A SKILL IS KEPT WHOLE OR NOT AT ALL where the set runs out of room: a run's change to one
// that does not fit is named file by file, what the set held of the skill stands, a stored file
// gives its room only where that lets in the whole of it, and the next skill finds the room it
// did not take.
//
// Mutations, each red: judge each file of a skill by itself; count the files of one left out;
// know a skill by the files the turn changed alone.
func TestASkillIsKeptWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	const old, page, run = "skills/.archive/old/SKILL.md", "skills/b/SKILL.md", "skills/b/run.sh"
	part := func(kib int) string { return strings.Repeat("p", kib<<10) }
	changed := change(run, executorkeep.WholeFile, some("was\n"), some("is\n"))
	changed.Kind = executorkeep.FileSkill
	const over = executorkeep.LeftOverSet
	for name, c := range map[string]struct {
		notes int // KiB of the seat's notes beside its skills
		left  map[string]executorkeep.LeftOutReason
		kept  []string
	}{
		"no room even evicting": {900, map[string]executorkeep.LeftOutReason{"skills/b/a.md": over, run: over, "skills/b/z.md": over},
			[]string{old, "skills/a/SKILL.md", "skills/a/data.md", page, run, "skills/c/SKILL.md", "skills/c/data.md"}},
		"room once one is evicted": {800, map[string]executorkeep.LeftOutReason{old: executorkeep.LeftEvicted, "skills/c/SKILL.md": over,
			"skills/c/data.md": over}, []string{"skills/a/SKILL.md", "skills/a/data.md", page, "skills/b/a.md", run, "skills/b/z.md"}},
	} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		applyTurn(t, w, turnOf(newTurnID(), memory("memory/notes.md", nil, some(part(c.notes))),
			unloadedOf(skill(old, part(100))), skill(page, "b\n"), skill(run, "was\n")))
		n.drain()
		res := applyTurn(t, w, turnOf(newTurnID(), skill("skills/a/SKILL.md", "a\n"), skill("skills/a/data.md", part(400)),
			skill("skills/b/a.md", part(400)), changed, skill("skills/b/z.md", part(400)),
			skill("skills/c/SKILL.md", "c\n"), skill("skills/c/data.md", part(300))))
		left := map[string]executorkeep.LeftOutReason{}
		for _, f := range res.LeftOut.Files {
			left[f.Path] = f.Why
		}
		if !maps.Equal(left, c.left) {
			t.Errorf("%s: the apply left out %v; want %v", name, left, c.left)
		}
		var kept []string
		set := harnessSet(t, n)
		for _, f := range set.Files {
			if f.Kind == executorkeep.FileSkill {
				kept = append(kept, f.Path)
			}
		}
		slices.Sort(kept)
		slices.Sort(c.kept)
		if !slices.Equal(kept, c.kept) {
			t.Errorf("%s: the set keeps %q; want %q", name, kept, c.kept)
		}
		want := "is\n"
		if c.left[run] != "" {
			want = "was\n"
		}
		if f, _ := fileIn(set, run); f.Content != want {
			t.Errorf("%s: the set holds the skill's script as %q; want %q, with the rest of it", name, f.Content, want)
		}
	}
}

// unloadedOf is c as a file its harness keeps and never loads.
func unloadedOf(c executorkeep.FileChange) executorkeep.FileChange {
	c.Unloaded = true
	return c
}

// A FULL SET GIVES THE ROOM OF ITS OLDEST STORED FILES ITS HARNESS NEVER LOADS
// TO A NEWER FILE, across turns, where that makes room: a topic, a newly
// archived skill or a new observation evicts the oldest of them, removed and
// named evicted, the newer staying; a stored loaded file is never displaced,
// however old, so a new observation with none of them left is over the set; at
// the set's file bound the oldest goes for one more file; and where evicting all
// of them would not make room, nothing goes.
//
// Mutation, red: never evict; evict for a loaded file alone; evict the newest;
// let a loaded file be evicted; leave the file count out of the room evicting
// makes; evict where it makes no room; leave the bit off the row.
func TestANewerFileEvictsTheOldestStoredUnloadedOnes(t *testing.T) {
	t.Parallel()
	part := func(kib int) string { return strings.Repeat("p", kib<<10) }
	obs := func(path string, kib int) executorkeep.FileChange {
		return unloadedOf(memory(path, nil, some(part(kib))))
	}
	topic := func(path string, kib int) executorkeep.FileChange { return memory(path, nil, some(part(kib))) }
	const ws = "workspaces/crewlet-workspace/"
	var many []executorkeep.FileChange
	for i := range executorkeep.HarnessSetMaxFiles {
		many = append(many, unloadedOf(memory(fmt.Sprintf("global/observations/_inbox/%03d.md", i), nil, some("o"))))
	}
	for name, c := range map[string]struct {
		earlier [][]executorkeep.FileChange
		last    executorkeep.FileChange
		left    []executorkeep.LeftOut
		kept    map[string]bool // each path the set keeps: whether it reads unloaded
		gone    []string
	}{
		"a topic, observations": {
			earlier: [][]executorkeep.FileChange{{obs(ws+"observations/_inbox/a.md", 900)},
				{obs("global/observations/_inbox/b.md", 900)}},
			last: topic(ws+"topics/deploys.md", 900),
			left: []executorkeep.LeftOut{{Path: ws + "observations/_inbox/a.md", Why: executorkeep.LeftEvicted}},
			kept: map[string]bool{"global/observations/_inbox/b.md": true, ws + "topics/deploys.md": false},
			gone: []string{ws + "observations/_inbox/a.md"},
		},
		"a new observation, the oldest observation": {
			earlier: [][]executorkeep.FileChange{{obs("global/observations/_inbox/a.md", 900)},
				{obs("global/observations/_inbox/b.md", 900)}},
			last: obs("global/observations/_inbox/c.md", 900),
			left: []executorkeep.LeftOut{{Path: "global/observations/_inbox/a.md", Why: executorkeep.LeftEvicted}},
			kept: map[string]bool{"global/observations/_inbox/b.md": true, "global/observations/_inbox/c.md": true},
			gone: []string{"global/observations/_inbox/a.md"},
		},
		"a live skill, archived ones": {
			earlier: [][]executorkeep.FileChange{{unloadedOf(skill("skills/.archive/z/SKILL.md", part(700)))},
				{unloadedOf(skill("skills/.archive/a/SKILL.md", part(700)))}},
			last: skill("skills/live/SKILL.md", part(700)),
			left: []executorkeep.LeftOut{{Path: "skills/.archive/z/SKILL.md", Why: executorkeep.LeftEvicted}},
			kept: map[string]bool{"skills/.archive/a/SKILL.md": true, "skills/live/SKILL.md": false},
			gone: []string{"skills/.archive/z/SKILL.md"},
		},
		"an older topic stays": {
			earlier: [][]executorkeep.FileChange{{topic(ws+"topics/old.md", 900)},
				{obs(ws+"observations/_inbox/a.md", 900)}},
			last: topic(ws+"topics/new.md", 900),
			left: []executorkeep.LeftOut{{Path: ws + "observations/_inbox/a.md", Why: executorkeep.LeftEvicted}},
			kept: map[string]bool{ws + "topics/old.md": false, ws + "topics/new.md": false},
			gone: []string{ws + "observations/_inbox/a.md"},
		},
		"no observation left to evict": {
			earlier: [][]executorkeep.FileChange{{topic(ws+"topics/old.md", 900)}, {topic(ws+"topics/new.md", 900)}},
			last:    obs(ws+"observations/_inbox/c.md", 900),
			left:    []executorkeep.LeftOut{{Path: ws + "observations/_inbox/c.md", Why: executorkeep.LeftOverSet}},
			kept:    map[string]bool{ws + "topics/old.md": false, ws + "topics/new.md": false},
			gone:    []string{ws + "observations/_inbox/c.md"},
		},
		"the file bound": {
			earlier: [][]executorkeep.FileChange{many},
			last:    topic(ws+"topics/deploys.md", 1),
			left:    []executorkeep.LeftOut{{Path: "global/observations/_inbox/000.md", Why: executorkeep.LeftEvicted}},
			kept:    map[string]bool{"global/observations/_inbox/001.md": true, ws + "topics/deploys.md": false},
			gone:    []string{"global/observations/_inbox/000.md"},
		},
		"no room even evicting": {
			earlier: [][]executorkeep.FileChange{{topic(ws+"topics/t1.md", 900)}, {topic(ws+"topics/t2.md", 900)},
				{obs(ws+"observations/_inbox/a.md", 100)}},
			last: topic(ws+"topics/t3.md", 900),
			left: []executorkeep.LeftOut{{Path: ws + "topics/t3.md", Why: executorkeep.LeftOverSet}},
			kept: map[string]bool{ws + "observations/_inbox/a.md": true, ws + "topics/t1.md": false,
				ws + "topics/t2.md": false},
			gone: []string{ws + "topics/t3.md"},
		},
	} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		for _, files := range c.earlier {
			applyTurn(t, w, turnOf(newTurnID(), files...))
		}
		if res := applyTurn(t, w, turnOf(newTurnID(), c.last)); !slices.Equal(res.LeftOut.Files, c.left) {
			t.Errorf("%s: the apply left out %+v; want %+v", name, res.LeftOut.Files, c.left)
		}
		set := harnessSet(t, n)
		for path, unloaded := range c.kept {
			if f, ok := fileIn(set, path); !ok || f.Unloaded != unloaded {
				t.Errorf("%s: the set holds %s: %v, unloaded %v; want held, unloaded %v", name, path, ok,
					f.Unloaded, unloaded)
			}
		}
		for _, path := range c.gone {
			if _, ok := fileIn(set, path); ok {
				t.Errorf("%s: the set still holds %s", name, path)
			}
		}
	}
}

// A CHANGED FILE KEEPS ITS ROOM FROM A NEW ONE: in a full set, a new file finds no
// room and every stored file the turn changed is kept as the turn left it, whether
// the new one is planned before them or after.
//
// Mutation, red: count a changed file's stored copy for nothing until its turn.
func TestAChangedFileKeepsItsRoomFromANewOne(t *testing.T) {
	t.Parallel()
	for _, added := range []string{"a-new.md", "z-new.md"} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		var full []executorkeep.FileChange
		for i := range executorkeep.HarnessSetMaxFiles {
			full = append(full, memory(fmt.Sprintf("n/%04d.md", i), nil, some("n")))
		}
		applyTurn(t, w, turnOf(newTurnID(), full...))
		n.drain()
		files := []executorkeep.FileChange{memory(added, nil, some("new"))}
		for i := range 5 {
			files = append(files, memory(fmt.Sprintf("n/%04d.md", 10*i), some("n"), some("changed")))
		}
		res := applyTurn(t, w, turnOf(newTurnID(), files...))
		if want := []executorkeep.LeftOut{{Path: added, Why: executorkeep.LeftOverSet}}; !slices.Equal(res.LeftOut.Files, want) {
			t.Errorf("beside %s the apply left out %+v, want %+v", added, res.LeftOut.Files, want)
		}
		set := harnessSet(t, n)
		for _, f := range files[1:] {
			if kept, _ := fileIn(set, f.Path); kept.Digest != f.Digest {
				t.Errorf("beside %s the set holds %s as %q, want it as the turn left it", added, f.Path, kept.Content)
			}
		}
	}
}

// A FILE LEFT OUT FOR THE RECORD'S ROOM EVICTS NOTHING: an index whose keys
// alone push its turn's record past the log's bound is left out (no_room), and
// the stored observation it would have evicted stays, named nowhere, while the
// turn's other files are kept.
//
// Mutation: leave the crowded file out of the plan as it stands, its
// evictions kept, and the observation goes.
func TestAFileLeftOutForTheRecordsRoomEvictsNothing(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	big := strings.Repeat("p", 1000<<10)
	old := unloadedOf(memory("global/observations/_inbox/old.md", nil, some(big)))
	applyTurn(t, w, turnOf(newTurnID(), old))
	applyTurn(t, w, turnOf(newTurnID(), unloadedOf(memory("global/observations/_inbox/new.md", nil, some(big)))))
	// The index's 640 keys take some 42 KiB of a record, its 117 KiB past the
	// set's room; sixty paths of escaped "&" (`\u0026`, six bytes) some 110.
	var lines strings.Builder
	for i := range executorkeep.HarnessSetMaxEntries {
		fmt.Fprintf(&lines, "- t/%058d.md %s\n", i, strings.Repeat("n", 120))
	}
	files := []executorkeep.FileChange{index(nil, some(lines.String()))}
	for i := range 60 {
		files = append(files, memory(fmt.Sprintf("memory/%s%03d.md", strings.Repeat("&", 240), i), nil, some("x")))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	if !slices.Contains(res.LeftOut.Files, executorkeep.LeftOut{Path: "MEMORY.md", Why: executorkeep.LeftNoRoom}) {
		t.Fatalf("the apply left out %+v; want MEMORY.md, for the record's room", res.LeftOut.Files)
	}
	for _, l := range res.LeftOut.Files {
		if l.Why == executorkeep.LeftEvicted {
			t.Errorf("the apply evicted %s for a file it left out", l.Path)
		}
	}
	set := harnessSet(t, n)
	for path, want := range map[string]bool{old.Path: true, "MEMORY.md": false, files[60].Path: true} {
		if _, ok := fileIn(set, path); ok != want {
			t.Errorf("the set holds %s: %v; want %v", path, ok, want)
		}
	}
}

// A CROWDED INDEX STILL LOSES THE LINE OF A FILE THE SET EVICTED: the turn's own
// copy of the index is left out (no_room), and the stored copy is written
// without the line of the unloaded file a newer one took the room of, so no
// entry names a file the set no longer keeps, while the rest of it stays.
//
// Mutation: skip a crowded path in the unlink, and the stored index keeps the
// evicted file's line.
func TestACrowdedIndexStillLosesTheLineOfAFileTheSetEvicted(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const stored = "- memory/old.md about it\n- memory/b.md about b\n"
	big := strings.Repeat("p", executorkeep.HarnessFileMaxBytes)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some(stored)), memory("memory/b.md", nil, some("B")),
		unloadedOf(memory("memory/old.md", nil, some(big)))))
	// As in the record-room case: 639 keys and b's crowd the index's record.
	var lines strings.Builder
	for i := range executorkeep.HarnessSetMaxEntries - 1 {
		fmt.Fprintf(&lines, "- t/%058d.md %s\n", i, strings.Repeat("n", 120))
	}
	lines.WriteString("- memory/b.md about b\n")
	files := []executorkeep.FileChange{index(some(stored), some(lines.String())),
		memory("memory/a-new.md", nil, some(big[:len(big)-(64<<10)]))}
	for i := range 60 {
		files = append(files, memory(fmt.Sprintf("memory/%s%03d.md", strings.Repeat("&", 240), i), nil,
			some(strings.Repeat("x", 2<<10))))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	for _, want := range []executorkeep.LeftOut{{Path: "MEMORY.md", Why: executorkeep.LeftNoRoom},
		{Path: "memory/old.md", Why: executorkeep.LeftEvicted}} {
		if !slices.Contains(res.LeftOut.Files, want) {
			t.Fatalf("the apply left out %+v; want %+v", res.LeftOut.Files, want)
		}
	}
	set := harnessSet(t, n)
	if f, _ := fileIn(set, "MEMORY.md"); f.Content != "- memory/b.md about b\n" {
		t.Errorf("the stored index is %q after the set evicted memory/old.md; want only b's line", f.Content)
	}
	if _, ok := fileIn(set, "memory/old.md"); ok {
		t.Error("the evicted file is still kept")
	}
}

// AN INDEX LEFT AS STORED FOR WANT OF ROOM KEEPS EVERY FILE IT NAMES: its
// change crowds the record (no_room), which holds the turn's removals
// (removal_held), so the copy stays as stored and no entry names a file the
// set no longer keeps, while the turn's other files are kept.
//
// Mutation: hold no removal for a file the record had no room for, and the
// removed file's line is lost with what the turn may have moved it into.
func TestAnIndexLeftAsStoredKeepsEveryFileItNames(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	var lines strings.Builder
	for i := range executorkeep.HarnessSetMaxEntries - 1 {
		fmt.Fprintf(&lines, "- t/%058d.md %s\n", i, strings.Repeat("n", 120))
	}
	captured := lines.String()
	stored := captured + "- memory/a.md about a\n"
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some(stored)), memory("memory/a.md", nil, some("A"))))
	files := []executorkeep.FileChange{index(some(stored), some(captured)), memory("memory/a.md", some("A"), nil)}
	for i := range 60 {
		files = append(files, memory(fmt.Sprintf("memory/%s%03d.md", strings.Repeat("&", 240), i), nil, some("x")))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	for _, want := range []executorkeep.LeftOut{{Path: "MEMORY.md", Why: executorkeep.LeftNoRoom},
		{Path: "memory/a.md", Why: executorkeep.LeftRemovalHeld}} {
		if !slices.Contains(res.LeftOut.Files, want) {
			t.Errorf("the apply left out %+v; want %+v", res.LeftOut.Files, want)
		}
	}
	set := harnessSet(t, n)
	if f, _ := fileIn(set, "MEMORY.md"); f.Digest != executorkeep.FileDigest(stored) {
		t.Errorf("the index is not as stored: %d bytes, want %d", f.Size, len(stored))
	}
	if f, ok := fileIn(set, "memory/a.md"); !ok || f.Content != "A" {
		t.Errorf("the file the stored index names is gone (%v, %q)", ok, f.Content)
	}
	if _, ok := fileIn(set, files[61].Path); !ok {
		t.Errorf("the set holds no %s, which had room", files[61].Path)
	}
}

// AN INDEX LEFT AS STORED KEEPS AN UNLOADED FILE IT NAMES FROM EVICTION: a
// newer file takes the room of an unloaded one only where no index left as
// stored for want of room names it, so the newer file is left out for the set
// (over_set) and the index names no file the set no longer keeps. The state is
// built here as no runner's today would: Claude Code's index naming a file
// its harness never loads.
//
// Mutation: evict a file such an index names, and it dangles.
func TestAnIndexLeftAsStoredKeepsAnUnloadedFileItNamesFromEviction(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	var lines strings.Builder
	for i := range executorkeep.HarnessSetMaxEntries - 1 {
		fmt.Fprintf(&lines, "- t/%058d.md %s\n", i, strings.Repeat("n", 120))
	}
	captured := lines.String()
	stored := captured + "- memory/old.md about it\n"
	big := strings.Repeat("p", 1000<<10)
	applyTurn(t, w, turnOf(newTurnID(), index(nil, some(stored)), unloadedOf(memory("memory/old.md", nil, some(big)))))
	files := []executorkeep.FileChange{index(some(stored), some(captured)), memory("memory/new.md", nil, some(big))}
	for i := range 60 {
		files = append(files, memory(fmt.Sprintf("memory/%s%03d.md", strings.Repeat("&", 240), i), nil, some("x")))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	for _, want := range []executorkeep.LeftOut{{Path: "MEMORY.md", Why: executorkeep.LeftNoRoom},
		{Path: "memory/new.md", Why: executorkeep.LeftOverSet}} {
		if !slices.Contains(res.LeftOut.Files, want) {
			t.Errorf("the apply left out %+v; want %+v", res.LeftOut.Files, want)
		}
	}
	set := harnessSet(t, n)
	if f, _ := fileIn(set, "MEMORY.md"); f.Digest != executorkeep.FileDigest(stored) {
		t.Errorf("the index is not as stored: %d bytes, want %d", f.Size, len(stored))
	}
	if _, ok := fileIn(set, "memory/old.md"); !ok {
		t.Error("the unloaded file the stored index names was evicted")
	}
}

// usageOf is Hermes's skill usage record naming each of names, as Hermes
// writes it, each member padded by pad bytes.
func usageOf(pad int, names ...string) string {
	members := make([]string, len(names))
	for i, name := range names {
		members[i] = fmt.Sprintf("  %q: {\n    \"created_by\": \"agent\",\n    \"note\": %q\n  }", name,
			strings.Repeat("n", pad))
	}
	return "{\n" + strings.Join(members, ",\n") + "\n}"
}

// strictUsage is Hermes's usage record as a build reads it that no longer
// splits a layout an older build kept by entry.
type strictUsage struct {
	executorkeep.Format
	executorkeep.SkillRecords
}

func (strictUsage) Split(string) ([]executorkeep.Entry, error) {
	return nil, errors.New("a layout this build no longer reads")
}

// hermesSkillFile is a stored skill file of Hermes's naming its skill name.
func hermesSkillFile(path, name string) executorkeep.FileChange {
	return skill(path, "---\nname: "+name+"\n---\nDo it.\n")
}

// bigHermesSkillFile is [hermesSkillFile] past the inline room, kept in an
// object a test can lose.
func bigHermesSkillFile(path, name string) executorkeep.FileChange {
	return skill(path, "---\nname: "+name+"\n---\n"+strings.Repeat("d", executordomain.HarnessInlineMaxBytes))
}

// A SKILL'S DELETE TAKES ITS RECORD ONLY WHERE THE HARNESS'S OWN WOULD, AND
// NEVER FAILS FOR A RECORD: the record stays for an archived skill, one in a
// skill's support directory (references/) and a name another skill carries;
// where the delete cannot read or key the record, or read a skill file to
// tell the name is unshared, it stays, named, and the skill goes all the
// same. A record file not in Hermes's layout is kept whole and stays unnamed.
//
// Mutations, each red: forget an unloaded or support skill's record; forget a
// shared name; keep the record of a skill under a support-named directory of
// no skill; fail the delete on an unkeyed or unread record; take the record
// where a skill file is unread; read a format naming no file to unlink.
func TestASkillsDeleteTakesItsRecordOnlyWhereItsHarnessWould(t *testing.T) {
	t.Parallel()
	const records = "skills/.usage.json"
	many := make([]string, 120)
	for i := range many {
		many[i] = fmt.Sprintf("s%03d", i)
	}
	for _, tc := range []struct {
		name      string
		skills    []executorkeep.FileChange
		record    string
		unread    bool
		strict    bool
		delete    string
		wantKept  bool
		wantStays bool
		wantTaken bool
	}{
		{name: "an archived skill", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/.archive/old/SKILL.md", "old"), hermesSkillFile("skills/live/SKILL.md", "live")},
			record: usageOf(0, "live", "old"), delete: "skills/.archive/old", wantStays: true},
		{name: "a name a skill nested in it carries", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/live/SKILL.md", "live"), hermesSkillFile("skills/live/own/SKILL.md", "live")},
			record: usageOf(0, "live"), delete: "skills/live", wantStays: true},
		{name: "a name its archived copy carries", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/x/SKILL.md", "x"), hermesSkillFile("skills/.archive/x-1797000000/SKILL.md", "x")},
			record: usageOf(0, "x"), delete: "skills/x", wantStays: true},
		{name: "a skill inside another's support directory", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/foo/SKILL.md", "foo"), hermesSkillFile("skills/foo/references/bar/SKILL.md", "bar"),
			hermesSkillFile("skills/bar/SKILL.md", "bar-live")},
			record: usageOf(0, "bar", "foo"), delete: "skills/foo/references/bar", wantStays: true},
		{name: "a support-named directory under no skill", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/scripts/foo/SKILL.md", "foo"), hermesSkillFile("skills/bar/SKILL.md", "bar")},
			record: usageOf(0, "bar", "foo"), delete: "skills/scripts/foo", wantTaken: true},
		{name: "a skill file that cannot be read", skills: []executorkeep.FileChange{
			bigHermesSkillFile("skills/x/SKILL.md", "x")},
			record: usageOf(0, "x"), unread: true, delete: "skills/x", wantKept: true, wantStays: true},
		{name: "another skill's file that cannot be read", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/x/SKILL.md", "x"), bigHermesSkillFile("skills/y/SKILL.md", "y")},
			record: usageOf(0, "x", "y"), unread: true, delete: "skills/x", wantKept: true, wantStays: true},
		{name: "a record kept whole", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/x/SKILL.md", "x")},
			record: `{"x": {"created_by": "agent"}}`, delete: "skills/x", wantStays: true},
		{name: "a record its format no longer keys", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/x/SKILL.md", "x")},
			record: usageOf(0, "x"), strict: true, delete: "skills/x", wantKept: true, wantStays: true},
		{name: "a record that cannot be read", skills: []executorkeep.FileChange{
			hermesSkillFile("skills/x/SKILL.md", "x")},
			record: usageOf(900, append([]string{"x"}, many...)...), unread: true, delete: "skills/x",
			wantKept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, backend := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			usage := change(records, executorkeep.HermesSkillUsage, nil, some(tc.record))
			usage.Kind = executorkeep.FileSkill
			applyTurn(t, w, turnOf(newTurnID(), append(slices.Clone(tc.skills), usage)...))
			if tc.unread {
				var names []string
				if err := backend.List(t.Context(), func(o objstore.Info) error {
					names = append(names, o.Name)
					return nil
				}); err != nil || len(names) == 0 {
					t.Fatalf("the record is in no object to lose (%v)", err)
				}
				if err := backend.DeleteBatch(t.Context(), names); err != nil {
					t.Fatal(err)
				}
			}
			if tc.strict {
				format := executorkeep.HermesSkillUsage
				strict := strictUsage{format, format.(executorkeep.SkillRecords)}
				w = harnessWriterWith(t, n, objects, executorkeep.Formats{format.Name(): strict})
			}
			res, err := w.RemoveHarnessFile(t.Context(), personDelete(tc.delete, ""), "ana", "claude-code",
				tc.delete, nil)
			if err != nil || res.Outcome != statelog.OutcomeApplied {
				t.Fatalf("the skill's delete answered (%+v, %v); want it applied", res, err)
			}
			if kept := slices.Equal(res.RecordsKept, []string{records}); kept != tc.wantKept ||
				(!tc.wantKept && len(res.RecordsKept) > 0) {
				t.Errorf("the delete answered records kept %q; want the record named %v", res.RecordsKept,
					tc.wantKept)
			}
			set := harnessSet(t, n)
			if _, ok := fileIn(set, tc.delete+"/SKILL.md"); ok {
				t.Errorf("%s is still in the set", tc.delete)
			}
			if f, _ := fileIn(set, records); tc.wantStays && f.Content != tc.record {
				t.Errorf("the record is now %q; want it as it was, %q", f.Content, tc.record)
			} else if want := usageOf(0, "bar"); tc.wantTaken && f.Content != want {
				t.Errorf("the record is now %q; want only foo's entry taken, %q", f.Content, want)
			}
		})
	}
}
