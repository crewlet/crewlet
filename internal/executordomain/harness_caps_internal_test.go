package executordomain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// worstHarnessTurn is a turn's provenance at its caps.
func worstHarnessTurn() executorkeep.TurnProvenance {
	authors := make([]executorkeep.EntryAuthor, executorkeep.TurnAuthorsMax)
	for i := range authors {
		authors[i] = executorkeep.EntryAuthor{Kind: iam.ActorAgent,
			Seat: fmt.Sprintf("%s%02d", strings.Repeat("a", iam.MaxLogin-2), i)}
	}
	return executorkeep.TurnProvenance{Turn: statelog.NewOpID(monday, ""), Authors: authors,
		MoreAuthors: 1 << 30, Outside: true, Web: true}
}

// worstLeftOut is what an apply names left out at its caps, every path of `<`
// and every one a store with its size.
func worstLeftOut() executorkeep.LeftOuts {
	var out executorkeep.LeftOuts
	for range executorkeep.LeftOutNamedMax + 1 {
		out.AddSized(strings.Repeat("<", executorkeep.HarnessPathMaxBytes), executorkeep.LeftStoreRefused, 1<<62)
	}
	return out
}

// A RECORD CHANGING ONE FILE KEEPS IT INLINE UP TO HarnessInlineMaxBytes: its
// path, its entries, its turn's provenance and what it left out, each at its
// caps, fit beside it within MaxRecordBytes, so the room the bound leaves is
// the room such a record takes. Mutation: shrink harnessRecordRoom to 8 KiB,
// and the record no longer fits.
func TestARecordChangingOneFileKeepsItInlineToTheBound(t *testing.T) {
	t.Parallel()
	turn := worstHarnessTurn()
	keys := make([]string, 32)
	for i := range keys {
		keys[i] = fmt.Sprintf("%064d", i)
	}
	content := strings.Repeat("<", HarnessInlineMaxBytes/6)
	record := HarnessFiles{V: 1, Handle: strings.Repeat("a", iam.MaxLogin), Harness: strings.Repeat("h",
		executorkeep.HarnessMaxBytes), Turn: &turn, LeftOut: worstLeftOut(), SeenRemoval: 1 << 62,
		Put: []HarnessPut{{Path: strings.Repeat("<", executorkeep.HarnessPathMaxBytes), Kind: executorkeep.FileInstructions,
			Format: strings.Repeat("f", executorkeep.FormatNameMaxBytes), Digest: executorkeep.FileDigest(content),
			Size: int64(len(content)), Content: content,
			Entries: []HarnessEntries{{Turn: turn.Turn, Keys: keys}}}}}
	if err := harnessWellFormed(OpHarnessApply, record); err != nil {
		t.Fatalf("the premise: the worst record is refused: %v", err)
	}
	by := iam.Actor{Name: strings.Repeat("<", executorkeep.ActorMaxBytes), Kind: iam.ActorHuman}
	decided, err := decision(statelog.Stamp{Writer: strings.Repeat("n", 128), Gen: 1 << 30}, by,
		HarnessSubject(record.Handle, record.Harness), OpHarnessApply, harnessScope(record.Handle),
		statelog.NewOpID(monday, "executor"), record, monday)
	if err != nil {
		t.Fatalf("encode the worst record: %v", err)
	}
	if len(decided.Payload) > MaxRecordBytes {
		t.Errorf("a record changing one file at its inline bound is %d bytes, past the log's %d",
			len(decided.Payload), MaxRecordBytes)
	}
}

// ONE HARNESS'S SET AT EVERY CAP IS ONE READ ANSWER: a launch restores a set
// with one read, which a node holding no data takes through the estate router
// as one reply of at most statelog.AnswerBytes. Every file's path, entries,
// writer and provenance at their caps, an entry no key names on each, half of the files stores at the stores'
// bound, which the answer names and never holds, and the text at the set's.
// What its takes left out is no part of it (estate's page is the one that
// carries those). Mutation: raise HarnessSetMaxBytes to 4 MiB,
// HarnessSetMaxFiles to 512 or TurnAuthorsMax to 64, and the set no longer
// fits; leave a field of a file, an entry or its turn unset, and it is named.
func TestAHarnessSetAtEveryCapIsOneReadAnswer(t *testing.T) {
	t.Parallel()
	turn := worstHarnessTurn()
	files := make([]HarnessFile, executorkeep.HarnessSetMaxFiles)
	stores := len(files) / 2
	share := executorkeep.HarnessSetMaxBytes / (len(files) - stores) / 6
	key := objstore.KeyAt(monday)
	for i := range files {
		path := fmt.Sprintf("%s%03d", strings.Repeat("<", executorkeep.HarnessPathMaxBytes-3), i)
		content := strings.Repeat("<", share)
		files[i] = HarnessFile{Handle: strings.Repeat("a", iam.MaxLogin), Harness: strings.Repeat("h",
			executorkeep.HarnessMaxBytes), Path: path, Kind: executorkeep.FileInstructions,
			Executable: true, Unloaded: true,
			Format: strings.Repeat("f", executorkeep.FormatNameMaxBytes), Digest: executorkeep.FileDigest(content),
			Size: int64(len(content)), KeptBytes: int64(6 * len(content)), Inline: true, Content: content,
			Object:    objstore.Object{Key: key, Hash: objstore.HashOf([]byte(path)), Size: 1 << 40},
			WrittenBy: strings.Repeat("<", executorkeep.ActorMaxBytes), WrittenAt: monday.Add(time.Hour),
			// A keyring's id, of letters, digits, dots, dashes and underscores.
			ContentKey: strings.Repeat("k", ContentKeyMaxBytes),
			// What no key names of it, beside the keyed ones below.
			Entries: []HarnessEntry{{Turn: turn.Turn, Provenance: &turn}}}
		if i < stores {
			f := &files[i]
			f.Binary, f.Inline, f.Content = true, false, ""
			f.Size = executorkeep.HarnessStoresMaxBytes / int64(stores)
			if i == 0 {
				f.Size += executorkeep.HarnessStoresMaxBytes % int64(stores)
			}
			f.KeptBytes = f.Size
		}
	}
	for i := range executorkeep.HarnessSetMaxEntries {
		f := &files[i%len(files)]
		f.Entries = append(f.Entries, HarnessEntry{Key: fmt.Sprintf("%064d", i), Turn: turn.Turn,
			Provenance: &turn})
	}
	set := HarnessSet{Handle: files[0].Handle, Harness: files[0].Harness, Files: files,
		Version: fmt.Sprintf("%d.%d", len(files), int64(math.MaxInt64))}
	for _, of := range [][]any{{files[0], files[len(files)-1]}, {files[0].Entries[1]}, {turn}, {turn.Authors[0]}} {
		if unset := unsetFields(of...); len(unset) > 0 {
			t.Errorf("the worst set leaves %v of a %T unset: give each its most here, so its room in one read "+
				"is counted", unset, of[0])
		}
	}
	if set.Bytes() > executorkeep.HarnessSetMaxBytes {
		t.Fatalf("the premise: the worst set keeps %d bytes, past its bound", set.Bytes())
	}
	if set.StoreBytes() != executorkeep.HarnessStoresMaxBytes {
		t.Fatalf("the premise: the worst set's stores hold %d bytes, want their bound", set.StoreBytes())
	}
	answer, err := json.Marshal(HarnessRead{Set: set, Complete: true,
		Position: statelog.Position{Stream: strings.Repeat("s", 64), Generation: 1 << 30, Seq: 1 << 62}})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	if len(answer) > statelog.AnswerBytes {
		t.Errorf("one harness's set at every cap is %d bytes as an answer, past the %d one read carries: for a "+
			"field added to a file or an entry lower HarnessSetMaxFiles or HarnessSetMaxEntries, which each cost "+
			"their fields, before HarnessSetMaxBytes, which is every seat's text", len(answer), statelog.AnswerBytes)
	}
	t.Logf("the worst set answers in %d of %d bytes", len(answer), statelog.AnswerBytes)
}

// unsetFields is each field that every one of vs, all of one struct type, leaves at
// its zero.
func unsetFields(vs ...any) (names []string) {
	for i := range reflect.TypeOf(vs[0]).NumField() {
		set := false
		for _, v := range vs {
			set = set || !reflect.ValueOf(v).Field(i).IsZero()
		}
		if !set {
			names = append(names, reflect.TypeOf(vs[0]).Field(i).Name)
		}
	}
	return names
}

// WHAT MOVING A FILE INTO AN OBJECT SAVES ITS RECORD IS WHAT ITS OWN PUT LOSES,
// whatever its text escapes to: the writer moves files by it until they should fit,
// and encodes the whole record only then.
//
// Mutation, red: size a put by its content's length.
func TestAMovedFileIsSizedByItsOwnPut(t *testing.T) {
	t.Parallel()
	w := harnessPlans{now: func() time.Time { return time.Unix(1796112000, 0).UTC() }}
	record := HarnessFiles{V: baseRecordVersion, Handle: "swe", Harness: "claude-code", Put: []HarnessPut{
		{Path: "memory/a.md", Kind: executorkeep.FileMemory, Content: "a"},
		{Path: "memory/<b>.md", Kind: executorkeep.FileMemory, Content: strings.Repeat("<\"\n\u2028é", 100),
			Entries: []HarnessEntries{{Turn: "t1", Keys: []string{"k"}}}}}}
	size := func() int {
		n, err := w.harnessRecordSize(Call{OpID: "op"}, OpHarnessApply, record)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	whole, put := size(), putSize(record.Put[1])
	record.Put[1].Content, record.Put[1].Object, record.Put[1].ObjectSize = "", "2026/12/23/key", 900
	if saved, own := whole-size(), put-putSize(record.Put[1]); saved != own || saved <= 0 {
		t.Errorf("moving a file saves its record %d bytes, and its put is %d smaller", saved, own)
	}
}

// HarnessWideVersion is [harnessWideVersion] for the package's outer tests, which
// name it and no number: it is written once, where it is declared.
const HarnessWideVersion = harnessWideVersion

// HarnessUnmergedVersion is [harnessUnmergedVersion], likewise.
const HarnessUnmergedVersion = harnessUnmergedVersion

// HarnessSavedVersion is [harnessSavedVersion], likewise.
const HarnessSavedVersion = harnessSavedVersion

// A RECORD PAST WHAT AN EARLIER BUILD HOLDS SAYS SO, AND IS STAMPED ABOVE THAT BUILD:
// one file written or removed past 256, or one keyed entry past 512, takes the version
// such a build retains, and one at those counts does not. The apply writes no row for
// a record that says it wrong, and names it, its place and its counts in the log.
//
// Mutations, each red: move either bound with a set's; leave the removals or the
// entries out of the count; admit one that says it wrong; skip it without a word.
func TestARecordPastAnEarlierBuildsBoundsSaysSo(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatText, os.Stderr) })
	turn := executorkeep.TurnProvenance{Turn: newTurn()}
	puts := func(files, entries int) []HarnessPut {
		out := make([]HarnessPut, files)
		for i := range out {
			out[i] = HarnessPut{Path: fmt.Sprintf("n/%04d.md", i), Kind: executorkeep.FileMemory, Content: "n", Size: 1,
				Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest("n"),
				Entries: []HarnessEntries{{Turn: turn.Turn, Keys: []string{""}}}}
		}
		for i := range entries {
			out[0].Entries[0].Keys = append(out[0].Entries[0].Keys, fmt.Sprintf("%064d", i))
		}
		return out
	}
	gone := func(files int) []string {
		out := make([]string, files)
		for i := range out {
			out[i] = fmt.Sprintf("gone/%04d.md", i)
		}
		return out
	}
	for name, c := range map[string]struct {
		put    []HarnessPut
		remove []string
		wide   bool
	}{
		"256 files written": {put: puts(256, 0)}, "257 files written": {put: puts(257, 0), wide: true},
		"256 files removed": {put: puts(1, 0), remove: gone(256)}, "257 files removed": {put: puts(1, 0), remove: gone(257), wide: true},
		"512 entries": {put: puts(1, 512)}, "513 entries": {put: puts(1, 513), wide: true},
	} {
		for _, says := range []bool{c.wide, !c.wide} {
			e := newEstate(t)
			logs.Reset()
			record := HarnessFiles{V: baseRecordVersion, Handle: "swe", Harness: "claude-code", Turn: &turn, Put: c.put,
				Remove: c.remove, Wide: says}
			subject := HarnessSubject("swe", "claude-code")
			env, err := DecodeEnvelope(e.encode(subject, OpHarnessApply, harnessScope("swe"), record))
			if err != nil {
				t.Fatal(err)
			}
			if (env.V == harnessWideVersion) != says {
				t.Errorf("%s, wide %t: stamped %d", name, says, env.V)
			}
			at, rows := e.apply(subject, OpHarnessApply, harnessScope("swe"), record)
			said := logs.String()
			if says == c.wide && (rows == 0 || strings.Contains(said, "executor_harness_record_skipped")) {
				t.Errorf("%s: the apply wrote %d rows and logged %q; want its rows and no such line", name, rows, said)
			}
			if says != c.wide && (rows != 0 || !strings.Contains(said, "executor_harness_record_skipped") ||
				!strings.Contains(said, at.String()) || !strings.Contains(said, fmt.Sprintf("writes %d files", len(c.put)))) {
				t.Errorf("%s, said wrong: the apply at %s wrote %d rows and logged %q; want none, and the record named",
					name, at, rows, said)
			}
		}
	}
}
