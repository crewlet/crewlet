package estate

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// harnessFileAtCaps is one stored harness file row at every cap at once: its
// content inline up to what a record carries of it as JSON encodes it (every
// byte `<`, escaped six times), its path, writer, format and harness at their
// caps of the byte JSON escapes most where they may hold it, and `entries`
// keyed entries and the one no key names, each naming a turn whose provenance names TurnAuthorsMax authors
// of the longest handle.
func harnessFileAtCaps(path string, entries int) executordomain.HarnessFile {
	long := func(c string, n int) string { return strings.Repeat(c, n) }
	var authors []executorkeep.EntryAuthor
	for range executorkeep.TurnAuthorsMax {
		authors = append(authors, executorkeep.EntryAuthor{Kind: iam.ActorOperator, Seat: long("s", iam.MaxLogin)})
	}
	f := executordomain.HarnessFile{Handle: long("h", iam.MaxLogin), Harness: long("c", executorkeep.HarnessMaxBytes),
		Path: path, Kind: executorkeep.FileInstructions, Format: long("f", executorkeep.FormatNameMaxBytes),
		Digest: long("d", 64), Size: executorkeep.HarnessFileMaxBytes, KeptBytes: executorkeep.HarnessFileMaxBytes,
		Executable: true, Inline: true, Content: long("<", executordomain.HarnessInlineMaxBytes/6),
		Object:     objstore.Object{Key: objstore.Key(uuid.Max), Hash: objstore.Hash(long("a", 64)), Size: 1 << 40},
		ContentKey: long("k", executordomain.ContentKeyMaxBytes), WrittenBy: long("<", executorkeep.ActorMaxBytes),
		WrittenAt: time.Date(2026, 12, 14, 23, 59, 59, 999_999_999, time.UTC)}
	for i := range entries + 1 {
		key := fmt.Sprintf("%0*d", executorkeep.EntryKeyMaxBytes, i)
		if i == entries {
			key = "" // what no key names of the file
		}
		turn := fmt.Sprintf("%0*d", executorkeep.TurnIDMaxBytes, i)
		f.Entries = append(f.Entries, executordomain.HarnessEntry{Key: key, Turn: turn,
			Provenance: &executorkeep.TurnProvenance{Turn: turn, Authors: authors, MoreAuthors: 1 << 40,
				Outside: true, Web: true}})
	}
	return f
}

// crossesTheRouter is the sealed reply a data node sends for result, read as
// op's answer is encoded and sealed ([server.encodeReply]), failing t if it does
// not cross as a result or passes statelog.AnswerBytes.
func crossesTheRouter(t *testing.T, spec *opSpec, result any) int {
	t.Helper()
	encoded, err := encodeResult(spec, result)
	if err != nil {
		t.Fatal(err)
	}
	raw := server{self: "data-a", env: fleetEnvelopes}.encodeReply(reply{Node: "data-a", Result: encoded})
	if decoded := rawReply(t, raw); decoded.Err != nil || len(decoded.Result) == 0 {
		t.Fatalf("%s at its caps did not cross as a result: %+v", spec.name, decoded.Err)
	}
	if len(raw) > statelog.AnswerBytes {
		t.Errorf("%s at its caps is %d bytes sealed, past the %d of one read's answer: for a field added to a file or "+
			"an entry lower executorkeep's HarnessSetMaxFiles or HarnessSetMaxEntries", spec.name, len(raw),
			statelog.AnswerBytes)
	}
	return len(raw)
}

// A SEAT'S HARNESS FILES AT THEIR CAPS CROSS THE ESTATE ROUTER, as a person's
// view of them reads them: the stored row, never the view, which the API node
// builds after the hop (queries.SeatHarnessFileViewMaxBytes). One file, its
// content inline at a record's cap and a set's every entry on it at theirs
// (`executor.harness_file`), and a page of one set of every file a set holds,
// its entries spread over them, every take's left-outs and every text not merged yet
// it keeps at their widest (`executor.harness_sets`), and one such text, each within
// statelog.AnswerBytes sealed, half the reply a message carries. A file kept
// in an object is opened on the API node and crosses no router.
//
// Mutation: raise any of those caps past what the answer holds.
func TestASeatsHarnessFilesAtTheirCapsCrossTheEstateRouter(t *testing.T) {
	t.Parallel()
	maxPath := strings.Repeat("<", executorkeep.HarnessPathMaxBytes)
	file := crossesTheRouter(t, opExecutorHarnessFile.spec,
		harnessFileAtCaps(maxPath, executorkeep.HarnessSetMaxEntries))

	set := executordomain.HarnessSet{Handle: strings.Repeat("h", iam.MaxLogin),
		Harness: strings.Repeat("c", executorkeep.HarnessMaxBytes)}
	perFile := executorkeep.HarnessSetMaxEntries / executorkeep.HarnessSetMaxFiles
	for i := range executorkeep.HarnessSetMaxFiles {
		path := strings.Repeat("<", executorkeep.HarnessPathMaxBytes-4) + fmt.Sprintf("%04d", i)
		f := harnessFileAtCaps(path, perFile)
		f.Inline, f.Content = false, "" // a listing leaves contents out
		set.Files = append(set.Files, f)
	}
	left := executordomain.HarnessLeftOut{Turn: strings.Repeat("t", executorkeep.TurnIDMaxBytes),
		At: time.Date(2026, 12, 14, 23, 59, 59, 999_999_999, time.UTC)}
	for range executorkeep.LeftOutNamedMax + 1 {
		left.Name(executorkeep.LeftOut{Path: maxPath, Why: executorkeep.LeftChangedMeanwhile, Size: 1 << 62, Config: true,
			Entry: strings.Repeat("e", executorkeep.EntryKeyMaxBytes)})
	}
	for range executorkeep.HarnessLeftOutTakes {
		set.LeftOuts = append(set.LeftOuts, left)
	}
	read := set.Files[0].Entries[0]
	for i := range executorkeep.HarnessUnmergedMax {
		set.Unmerged = append(set.Unmerged, executordomain.HarnessUnmerged{Path: maxPath,
			Kind: executorkeep.FileInstructions, Digest: fmt.Sprintf("%064d", i), Size: executorkeep.HarnessFileMaxBytes,
			Turn: strings.Repeat("t", executorkeep.TurnIDMaxBytes), Provenance: read.Provenance, KeptAt: left.At})
	}
	text := set.Unmerged[0]
	text.Content = strings.Repeat("<", executordomain.HarnessInlineMaxBytes/6)
	crossesTheRouter(t, opExecutorHarnessUnmerged.spec, text)
	page := crossesTheRouter(t, opExecutorHarnessSets.spec,
		executordomain.HarnessPage{Sets: []executordomain.HarnessSet{set}, Next: set.Harness})
	t.Logf("sealed at their caps: a file %d bytes, a page of one set %d, of %d", file, page, statelog.AnswerBytes)
}

// WHEN A SET'S PARTS WERE CHANGED IS ONE ANSWER AT ITS CAPS: every file it holds,
// every one it keeps a removal's instant for and a turn an entry, each path of
// characters JSON escapes. Mutation: raise executorkeep.HarnessSetMaxRemovals to
// 2,048.
func TestASetsInstantsAtTheirCapsCrossTheEstateRouter(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 23, 59, 59, 999_999_000, time.UTC)
	path := func(i int) string {
		return strings.Repeat("<", executorkeep.HarnessPathMaxBytes-4) + fmt.Sprintf("%04d", i)
	}
	instants := executordomain.HarnessInstants{Files: map[string]time.Time{}, Version: "1024.9223372036854775807",
		Turns: map[string]time.Time{}, Lost: map[string]time.Time{}, Deletes: map[string]int64{}, SeatRemovedAt: at, Complete: true}
	for i := range executorkeep.HarnessSetMaxFiles {
		instants.Files[path(i)] = at
	}
	for i := range executorkeep.HarnessSetMaxRemovals {
		instants.Lost[path(i)], instants.Deletes[path(i)] = at, math.MaxInt64
	}
	for i := range executorkeep.HarnessSetMaxEntries {
		instants.Turns[fmt.Sprintf("%0*d", executorkeep.TurnIDMaxBytes, i)] = at
	}
	open := executordomain.HarnessOpenTexts{Complete: true}
	for i := range executorkeep.HarnessUnmergedMax {
		open.Texts = append(open.Texts, executordomain.HarnessUnmerged{Path: path(i), Kind: executorkeep.FileMemory,
			Digest: strings.Repeat("d", 64), Turn: strings.Repeat("t", executorkeep.TurnIDMaxBytes),
			Content: strings.Repeat("\x01", executorkeep.HarnessUnmergedMaxBytes/executorkeep.HarnessUnmergedMax)})
	}
	t.Logf("the texts a launch shows at their caps: %d bytes", crossesTheRouter(t, opExecutorHarnessOpen.spec, open))
	saved := executordomain.HarnessSavedCopies{Files: map[string]executordomain.HarnessSavedFile{}, Complete: true}
	for i := range executorkeep.HarnessSetMaxFiles {
		base := executorkeep.FileBase{Digest: strings.Repeat("d", 64), Unsplit: true, Executable: true}
		for j := range executorkeep.HarnessSetMaxEntries / executorkeep.HarnessSetMaxFiles {
			base.Entries = append(base.Entries, executorkeep.EntryDigest{
				Key: fmt.Sprintf("%0*d", executorkeep.EntryKeyMaxBytes, j), Digest: strings.Repeat("e", 64)})
		}
		saved.Files[path(i)] = executordomain.HarnessSavedFile{Path: path(i), Base: &base, Stored: base.Digest,
			Refused: base.Digest}
	}
	t.Logf("a job's saved copies at their caps: %d bytes", crossesTheRouter(t, opExecutorHarnessSaved.spec, saved))
	t.Logf("sealed at their caps: %d bytes, of %d", crossesTheRouter(t, opExecutorHarnessInstants.spec, instants),
		statelog.AnswerBytes)
}
