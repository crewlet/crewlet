package queries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SEAT'S HARNESS MEMORY, read by a person.
//
// The files a seat's harness keeps between turns (memory, skills,
// instructions; executorkeep's package doc, "A seat's harness files"), as the
// executor log holds them. `seat_harness_memory` lists a seat's harnesses a
// page at a time, each file with the keys of its entries and, per entry, the
// turn that wrote it and what that turn had read: no contents.
// `seat_harness_file` reads one file's text, split into entries by the format
// its row names, through the registry the writer splits by
// ([executorkeep.BuiltinFormats]), so a format a later build registers shows
// split here unchanged. A format this build does not know, one with no
// entries and a Split that fails each show the file whole, the failure named.

// Both are a seat's TRAIL, decided per seat by [authz.ActionSeatTrailRead]
// through [Sources.trailSeat], as its transcripts are: what a
// harness kept is what its runs read and wrote. Rows come through the estate
// router, so any node answers; a file past its record's room opens out of its
// sealed object on this node. Text passes [redact.Secrets] at this read and is
// held to [SeatHarnessFileViewMaxBytes].

// THE HOPS A FILE'S BYTES TAKE, and the bound on each. The estate router
// answers `executor.harness_file` and `executor.harness_sets` with the STORED
// rows, never this view: content inline to a record's cap
// (executordomain.HarnessInlineMaxBytes), entries at theirs, within one read's
// answer (statelog.AnswerBytes), which P1's caps keep it in (estate's
// TestASeatsHarnessFilesAtTheirCapsCrossTheEstateRouter). Content in an
// object opens on this node out of the object store and crosses no router.
// The view is built here, after those hops, so only the reply to the person
// carries it, and [SeatHarnessFileViewMaxBytes] binds that hop alone.

// SeatHarnessFileViewMaxBytes is the most a read hands out of one harness
// file's parts, measured as the answer sends them: each part's JSON, its text
// escaped and its key, turn and read beside it ([harnessParts]). Counted
// encoded, so the bound holds the answer whatever the text escapes to and
// however many entries the file holds.
//
// SEVEN MEBIBYTES: the 8 MiB reply a message carries, the API's to the person
// (queue.MaxPayloadBytes), less one for the file's row and the reply's own
// fields, which take a few KiB. The largest file a seat keeps
// ([executorkeep.HarnessFileMaxBytes]), every byte escaped six times, beside
// every entry its set may hold at their caps, is sent whole
// (TestAHarnessFileAtItsCapsIsSentWhole).
const SeatHarnessFileViewMaxBytes = queue.MaxPayloadBytes - 1<<20

// SeatHarnessMemory is a seat's harness files as this surface reads them: a
// page of its sets without contents and one file whole through the estate
// router (estate.ExecutorReads), and a file's content out of the sealed
// object its row names where the row does not hold it
// (executordomain.SessionStore); and where a vendor keeps the memory of a
// harness the seat runs, which no set lists (engine.SeatHarnessMemory's
// VendorKept). Reads only.
type SeatHarnessMemory interface {
	HarnessSets(ctx context.Context, handle, after string,
		fresh statelog.Freshness) (executordomain.HarnessPage, error)
	HarnessFile(ctx context.Context, handle, harness, path string,
		fresh statelog.Freshness) (executordomain.HarnessFile, error)
	HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
		fresh statelog.Freshness) (executordomain.HarnessUnmerged, error)
	OpenHarnessFile(ctx context.Context, f executordomain.HarnessFile) (string, error)
	VendorKept(handle string) []string
}

// HarnessMemoryAnswer is a page of a seat's harness memory, a harness at a
// time in name order.
type HarnessMemoryAnswer struct {
	Handle    string             `json:"handle"`
	Harnesses []HarnessMemorySet `json:"harnesses"`

	// VendorKept says, in the engine's constant words, where the vendor of
	// each harness of the seat's executor chain keeps the memory a run of it
	// is offered, and who reads and deletes it: nothing a set lists, so an
	// empty page is not read as none. Judged as the seat's prompt is, on the
	// env its runs get; on every page, empty for none.
	VendorKept []string `json:"vendor_kept"`

	// Waiting is the seat's memory not in Harnesses yet: taken, and waiting for a
	// node that can apply it. On every page, NULL WHERE IT IS NOT KNOWN, the
	// store it waits in having not answered.
	Waiting *HarnessMemoryWaiting `json:"waiting"`

	Next      string             `json:"next_cursor,omitempty"`
	ReadLevel statelog.ReadLevel `json:"read_level"`
}

// HarnessMemoryWaiting is what waits of a seat's harness memory: from how many
// runs, since when the oldest does (null for none), and how many more waiting
// records do not read, which nothing will apply.
type HarnessMemoryWaiting struct {
	Runs   int        `json:"runs"`
	Since  *time.Time `json:"since"`
	Unread int        `json:"unread"`
}

// HarnessWaiting is the harness memory that waits, off the coordination store
// ([coord.HarnessPendings]).
type HarnessWaiting interface {
	ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error)
}

// harnessWaitingBudget is how long a page waits for what waits: a listing of a
// few dozen headers is milliseconds, and a store that is down may not hold back
// the files, which are read off another.
const harnessWaitingBudget = 3 * time.Second

// HarnessMemorySet is one harness's files of a seat, in path order, and what
// its takes left out: kept on the executor log beside the set, so it outlives
// the run whose take it was. A line a file and reason, however many takes named
// it, the newest first. Empty where none left anything out, and NULL WHERE IT IS
// NOT KNOWN: the data node that answered runs a build that does not say.
type HarnessMemorySet struct {
	Harness  string                 `json:"harness"`
	Files    []HarnessMemoryFile    `json:"files"`
	LeftOuts []HarnessMemoryLeftOut `json:"left_outs"`

	// Unmerged is each text a run left that another change stands in the place of,
	// kept beside the file until a run or a person merges it. Null as LeftOuts is.
	Unmerged []HarnessMemoryUnmerged `json:"unmerged"`
}

// HarnessMemoryUnmerged is one text of a file no run has merged yet: whose path it
// is of, its digest (what `seat_harness_file` and a delete name it by), the turn
// that wrote it, what that turn had read, and when the log recorded it.
type HarnessMemoryUnmerged struct {
	Path   string                `json:"path" untrusted:"name"`
	Kind   executorkeep.FileKind `json:"kind"`
	Digest string                `json:"digest"`
	Size   int64                 `json:"size"`
	Turn   string                `json:"turn_id"`
	Read   *HarnessTurnRead      `json:"read"`
	At     time.Time             `json:"at"`
}

// HarnessMemoryLeftOut is one file a set's takes left out, or one entry of it, by
// why (executorkeep.LeftOutReason, a newer build's said as it came), with the last
// such take's size of it, its turn and when the log RECORDED it, which may be
// long after the run. With no path it is the files no take could name, as many
// as the last such take counted.
type HarnessMemoryLeftOut struct {
	Path  string                     `json:"path" untrusted:"name"`
	Entry string                     `json:"entry,omitempty" untrusted:"name"` // as [HarnessLeftOutFile.Entry]
	Why   executorkeep.LeftOutReason `json:"why"`
	Size  *int64                     `json:"size"` // as [HarnessLeftOutFile.Size]
	// Files is one, or how many a line with no path counts.
	Files int `json:"files"`
	// Takes is how many of the set's listed takes left it out.
	Takes int       `json:"takes"`
	Turn  string    `json:"turn_id"`
	At    time.Time `json:"at"`
	// Newest is whether the set's newest take is one of them: what is left out
	// now, where every other line is past.
	Newest bool `json:"newest"`
}

// HarnessLeftOutFile is one file an apply left out, and why, with its size
// where the reason sizes one: a store, any file another change met, or a
// directory of another key ([executorkeep.LeftOut]). Null is one nobody sized
// or one the run emptied, which the log does not tell apart, so a screen draws
// no size for it.
type HarnessLeftOutFile struct {
	Path string `json:"path" untrusted:"name"`

	// Entry is the one entry left out of a file the rest of which was taken, by the
	// name a person knows it by ([executorkeep.EntryName]), absent for the file.
	Entry string `json:"entry,omitempty" untrusted:"name"`

	Why  executorkeep.LeftOutReason `json:"why"`
	Size *int64                     `json:"size"`
}

// RunMemoryLeftOut is what the newest take of a run's harness memory left out,
// on the run's row.
type RunMemoryLeftOut struct {
	Files []HarnessLeftOutFile `json:"files"`
	More  int                  `json:"more"`
}

// HarnessFileRow is what a harness file's row says of it, no contents.
type HarnessFileRow struct {
	// Path is the file's path in its harness's home, which the harness
	// named.
	Path   string                `json:"path" untrusted:"name"`
	Kind   executorkeep.FileKind `json:"kind"`
	Format string                `json:"format"`
	Size   int64                 `json:"size"`

	// Binary is whether it is a store of its harness's, a SQLite file kept
	// whole and never shown as text.
	Binary bool `json:"binary"`

	// WrittenBy is the actor of the record that last wrote the file, and
	// WrittenAt the log's instant of it.
	WrittenBy string    `json:"written_by" untrusted:"name"`
	WrittenAt time.Time `json:"written_at"`
}

// HarnessMemoryFile is one harness file as a listing shows it: its row, and
// its entries' keys and turns.
type HarnessMemoryFile struct {
	HarnessFileRow

	// Skill is the skill directory the file belongs to, "" for a file of
	// none: a skill is one entry, deleted by its directory alone
	// ([executorkeep.SkillDir]).
	Skill string `json:"skill,omitempty" untrusted:"name"`

	// SkillRecords are the files a delete of Skill takes its record out of,
	// unless another kept skill carries its name
	// ([executordomain.HarnessSet.SkillRecords]): none for a skill its
	// harness does not load, such as an archived one.
	SkillRecords []string `json:"skill_records,omitempty" untrusted:"name"`

	Entries []HarnessMemoryEntry `json:"entries"`
}

// HarnessMemoryEntry is one entry of a harness file: its key in the file's
// format ("" for a file kept whole), the turn that wrote it (absent for one a
// record's actor wrote whole) and what that turn had read (null where the
// log names none).
type HarnessMemoryEntry struct {
	Key  string           `json:"key" untrusted:"name"`
	Turn string           `json:"turn_id,omitempty"`
	Read *HarnessTurnRead `json:"read"`
}

// HarnessTurnRead is what the turn that wrote an entry had read: the authors
// of what it was served, at most executorkeep.TurnAuthorsMax named and the
// rest counted in MoreAuthors, up to where the count stops; whether any is
// outside the company; whether it read web content nothing attributes.
type HarnessTurnRead struct {
	Authors     []HarnessAuthor `json:"authors"`
	MoreAuthors int             `json:"more_authors"`
	// MorePast says MoreAuthors is where the count stopped
	// (executorkeep.TurnMoreAuthorsMax): more than that many.
	MorePast bool `json:"more_authors_past"`
	Outside  bool `json:"outside"`
	Web      bool `json:"web"`
}

// HarnessAuthor is one author a turn read: its kind, and its seat where it
// holds one.
type HarnessAuthor struct {
	Kind iam.ActorKind `json:"kind"`
	Seat string        `json:"seat,omitempty" untrusted:"name"`
}

// HarnessFileAnswer is one harness file's text, as its format splits it.
type HarnessFileAnswer struct {
	Handle  string `json:"handle"`
	Harness string `json:"harness"`

	// Parts are the file's text in file order: its entries as its format
	// splits them, or the file whole as one part (key "") where Whole says
	// why. Empty where Unreadable says why nothing was read. Each carries
	// its entry's turn and read, so no other list of entries rides along. A
	// store (File.Binary) is one part of no text: whose turn wrote it.
	Parts []HarnessFilePart `json:"parts"`

	// PartsOmitted counts the parts past the read's bound, none of whose
	// text is in Parts.
	PartsOmitted int `json:"parts_omitted"`

	// Whole says, in the engine's words, why the file is shown whole rather
	// than by entry: a format this build does not know, or the format's own
	// failure to split it, which can quote the file. Absent where the
	// format split it, or keeps it whole by design.
	Whole string `json:"whole,omitempty" untrusted:"fence"`

	// Unreadable says, in the engine's words, why the file's content could
	// not be read: its object gone, sealed under a key this node lacks, or
	// on a node that opens no object. Absent where it was read.
	Unreadable string `json:"unreadable,omitempty" untrusted:"fence"`

	// Cut says Parts end before the file does, at the read's bound
	// (`parts_bytes`, [SeatHarnessFileViewMaxBytes]); the file's whole size
	// is File.Size.
	Cut bool `json:"cut"`

	File HarnessFileRow `json:"file"`

	// Unmerged is the digest of the text no run has merged yet that Parts are,
	// absent for the file itself: File is then the text's, written by its turn at
	// the log's instant of it, and names no actor.
	Unmerged string `json:"unmerged,omitempty"`

	ReadLevel statelog.ReadLevel `json:"read_level"`
}

// HarnessFilePart is one part of a file's text: an entry's key, its text
// redacted, and the turn that wrote it with what that turn had read (absent
// and null where no entry of the row carries the key).
type HarnessFilePart struct {
	Key  string           `json:"key" untrusted:"name"`
	Text string           `json:"text" untrusted:"fence"`
	Turn string           `json:"turn_id,omitempty"`
	Read *HarnessTurnRead `json:"read"`
}

// seatHarnessMemory answers a page of a seat's harness sets after the
// harness `cursor`, contents left out, at the caller's freshness.
func (s Sources) seatHarnessMemory(ctx context.Context, p Params) (any, error) {
	seat, err := s.trailSeat(ctx, strings.TrimSpace(p.String("id")))
	if err != nil {
		return nil, err
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	// BEFORE THE SETS: what is applied between the two is then in both, never in
	// neither.
	waiting := s.harnessWaiting(ctx, seat.Handle)
	page, err := s.HarnessMemory.HarnessSets(ctx, seat.Handle, strings.TrimSpace(p.String("cursor")), fresh)
	if err != nil {
		return nil, harnessRefusal(err)
	}
	formats := s.harnessFormats()
	sets := make([]HarnessMemorySet, 0, len(page.Sets))
	for _, set := range page.Sets {
		files := make([]HarnessMemoryFile, 0, len(set.Files))
		skills := make(map[string]bool)
		for _, f := range set.Files {
			if f.Kind == executorkeep.FileSkill {
				skills[f.Path] = true
			}
		}
		records := make(map[string][]string)
		for _, f := range set.Files {
			row := harnessFileRow(f)
			if f.Kind == executorkeep.FileSkill {
				row.Skill, _ = executorkeep.SkillDir(f.Path, func(p string) bool { return skills[p] })
			}
			if row.Skill != "" {
				if _, ok := records[row.Skill]; !ok {
					records[row.Skill] = recordPaths(set.SkillRecords(formats, row.Skill))
				}
				row.SkillRecords = records[row.Skill]
			}
			files = append(files, row)
		}
		sets = append(sets, HarnessMemorySet{Harness: set.Harness, Files: files, LeftOuts: leftOutLines(set.LeftOuts),
			Unmerged: unmergedRows(set.Unmerged)})
	}
	kept := s.HarnessMemory.VendorKept(seat.Handle)
	if kept == nil {
		kept = []string{}
	}
	return HarnessMemoryAnswer{Handle: seat.Handle, Harnesses: sets, VendorKept: kept, Waiting: waiting,
		Next: page.Next, ReadLevel: fresh.Level}, nil
}

// harnessFormats are the formats a harness file is split and judged by, the
// built-in ones where none were given.
func (s Sources) harnessFormats() executorkeep.Formats {
	if s.HarnessFormats == nil {
		return executorkeep.BuiltinFormats()
	}
	return s.HarnessFormats
}

// unmergedRows is a set's unmerged texts as this surface shows them, nil where the
// answer did not say.
func unmergedRows(texts []executordomain.HarnessUnmerged) []HarnessMemoryUnmerged {
	if texts == nil {
		return nil
	}
	out := make([]HarnessMemoryUnmerged, 0, len(texts))
	for _, u := range texts {
		out = append(out, HarnessMemoryUnmerged{Path: u.Path, Kind: u.Kind, Digest: u.Digest, Size: u.Size,
			Turn: u.Turn, Read: turnRead(u.Provenance), At: u.KeptAt.UTC()})
	}
	return out
}

// recordPaths is each file's path, nil for none.
func recordPaths(files []executordomain.HarnessFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

// seatHarnessFile answers one of a seat's harness files, `harness` and
// `path`, its text split by its format and redacted, at the caller's
// freshness, held to `parts_bytes` (at most and by default
// [SeatHarnessFileViewMaxBytes]): a reader of one step, the assistant's
// generic read, asks for less. With `unmerged`, a digest, it answers that text of
// the file no run has merged yet, whole, in the file's place.
func (s Sources) seatHarnessFile(ctx context.Context, p Params) (any, error) {
	seat, err := s.trailSeat(ctx, strings.TrimSpace(p.String("id")))
	if err != nil {
		return nil, err
	}
	harness, path := strings.TrimSpace(p.String("harness")), p.String("path")
	switch {
	case harness == "":
		return nil, badParams("harness", "", nil)
	case path == "":
		return nil, badParams("path", "", nil)
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	bound := Clamp(p.Int("parts_bytes", 0), SeatHarnessFileViewMaxBytes, SeatHarnessFileViewMaxBytes)
	if digest := strings.TrimSpace(p.String("unmerged")); digest != "" {
		return s.unmergedText(ctx, seat.Handle, harness, path, digest, fresh, bound)
	}
	f, err := s.HarnessMemory.HarnessFile(ctx, seat.Handle, harness, path, fresh)
	if err != nil {
		return nil, harnessRefusal(err)
	}
	out := HarnessFileAnswer{Handle: seat.Handle, Harness: harness, File: harnessFileRow(f).HarnessFileRow,
		Parts: []HarnessFilePart{}, ReadLevel: fresh.Level}
	if f.Binary {
		out.Parts, _, _, err = harnessParts([]executorkeep.Entry{{}}, f.Entries, bound)
		return out, err
	}
	content, err := s.HarnessMemory.OpenHarnessFile(ctx, f)
	switch {
	case errors.Is(err, executordomain.ErrUnreadable), errors.Is(err, executordomain.ErrNoObjects):
		// AN ANSWER, NOT A FAILURE, as a transcript's object is: the
		// listing still names the file and its entries.
		out.Unreadable = redact.Secrets(err.Error())
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("%w: open %s's %s file: %w", ErrUnavailable, seat.Handle, harness, err)
	}
	var parts []executorkeep.Entry
	parts, out.Whole = splitHarnessFile(s.harnessFormats(), f.Format, content)
	if out.Parts, out.PartsOmitted, out.Cut, err = harnessParts(parts, f.Entries, bound); err != nil {
		return nil, err
	}
	return out, nil
}

// unmergedText is one text of a file no run has merged yet, as one part: whole,
// since what a run left is compared with the file whole.
func (s Sources) unmergedText(ctx context.Context, handle, harness, path, digest string, fresh statelog.Freshness,
	bound int) (any, error) {

	u, err := s.HarnessMemory.HarnessUnmerged(ctx, handle, harness, path, digest, fresh)
	if err != nil {
		return nil, harnessRefusal(err)
	}
	out := HarnessFileAnswer{Handle: handle, Harness: harness, Unmerged: u.Digest, ReadLevel: fresh.Level,
		File: HarnessFileRow{Path: u.Path, Kind: u.Kind, Format: executorkeep.WholeFile.Name(), Size: u.Size,
			WrittenAt: u.KeptAt.UTC()}}
	out.Parts, out.PartsOmitted, out.Cut, err = harnessParts([]executorkeep.Entry{{Text: u.Content}},
		[]executordomain.HarnessEntry{{Turn: u.Turn, Provenance: u.Provenance}}, bound)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// splitHarnessFile is content's parts as the format named splits it, or the
// content whole as one part, with why, where formats holds no such format or
// it fails to split it. A format that answers no entry for content that is
// not empty fails it too: the text would otherwise be shown as nothing.
func splitHarnessFile(formats executorkeep.Formats, format, content string) ([]executorkeep.Entry, string) {
	whole := []executorkeep.Entry{{Text: content}}
	f, ok := formats[format]
	if !ok {
		return whole, fmt.Sprintf("this build does not know the file's format %q, so it is shown whole", format)
	}
	parts, err := f.Split(content)
	switch {
	case err != nil:
		return whole, fmt.Sprintf("the file's format %q could not split it, so it is shown whole: %v",
			format, err)
	case len(parts) == 0 && content != "":
		return whole, fmt.Sprintf("the file's format %q found no entry in it, so it is shown whole", format)
	}
	return parts, ""
}

// harnessParts is parts redacted and paired with their row entries by key,
// held to bound bytes of their JSON, each part and its comma: what a part
// costs is what the answer sends of it, its text escaped and its key, turn
// and read beside it. The part that crosses the bound is cut on a rune
// boundary (dropped where nothing of its text fits), the rest counted, not
// sent, and cut says the bound was reached with text left over.
func harnessParts(parts []executorkeep.Entry, entries []executordomain.HarnessEntry,
	bound int) (out []HarnessFilePart, omitted int, cut bool, err error) {

	byKey := make(map[string]executordomain.HarnessEntry, len(entries))
	for _, e := range entries {
		byKey[e.Key] = e
	}
	out = make([]HarnessFilePart, 0, len(parts))
	left := bound
	for i, p := range parts {
		part := HarnessFilePart{Key: p.Key, Text: redact.Secrets(p.Text)}
		if e, ok := byKey[p.Key]; ok {
			part.Turn, part.Read = e.Turn, turnRead(e.Provenance)
		}
		cost, measureErr := partBytes(part)
		if measureErr != nil {
			return nil, 0, false, measureErr
		}
		if cost > left {
			if part.Text, measureErr = fittedText(part, left); measureErr != nil {
				return nil, 0, false, measureErr
			}
			if part.Text == "" {
				return out, len(parts) - i, true, nil
			}
			return append(out, part), len(parts) - i - 1, true, nil
		}
		out = append(out, part)
		left -= cost
	}
	return out, 0, false, nil
}

// partBytes is what part costs an answer: its JSON and the comma after it.
func partBytes(part HarnessFilePart) (int, error) {
	encoded, err := json.Marshal(part)
	if err != nil {
		return 0, fmt.Errorf("measure harness file part %q: %w", part.Key, err)
	}
	return len(encoded) + 1, nil
}

// fittedText is the longest prefix of part's text, on a rune boundary, with
// which part costs at most left, "" where none does: searched by halves, as a
// prefix costs more the longer it is and a byte of text costs one to six as
// JSON escapes it.
func fittedText(part HarnessFilePart, left int) (string, error) {
	text := part.Text
	fits := func(n int) (bool, error) {
		part.Text = runePrefix(text, n)
		cost, err := partBytes(part)
		return cost <= left, err
	}
	lo, hi := 0, len(text)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		ok, err := fits(mid)
		if err != nil {
			return "", err
		}
		if ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if ok, err := fits(lo); err != nil || !ok {
		return "", err
	}
	return runePrefix(text, lo), nil
}

// runePrefix is s's longest prefix of at most n bytes that ends on a rune
// boundary.
func runePrefix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// harnessFileRow is a file's row as a listing shows it.
func harnessFileRow(f executordomain.HarnessFile) HarnessMemoryFile {
	entries := make([]HarnessMemoryEntry, 0, len(f.Entries))
	for _, e := range f.Entries {
		entries = append(entries, HarnessMemoryEntry{Key: e.Key, Turn: e.Turn, Read: turnRead(e.Provenance)})
	}
	return HarnessMemoryFile{HarnessFileRow: HarnessFileRow{Path: f.Path, Kind: f.Kind, Format: f.Format,
		Size: f.Size, Binary: f.Binary, WrittenBy: f.WrittenBy, WrittenAt: f.WrittenAt.UTC()}, Entries: entries}
}

// leftOutLines is what a set's takes, the newest first, left out as this surface
// shows it, nil where the answer did not say. AN EMPTY TAKE LEADS where the
// newest left nothing out ([executordomain.HarnessSet.LeftOuts]), so no line is
// the newest's then.
func leftOutLines(takes []executordomain.HarnessLeftOut) []HarnessMemoryLeftOut {
	if takes == nil {
		return nil
	}
	type line struct {
		path, entry string
		why         executorkeep.LeftOutReason
	}
	lines, at := []HarnessMemoryLeftOut{}, map[line]int{}
	for i, take := range takes {
		said := map[line]bool{}
		add := func(f HarnessLeftOutFile, files int) {
			key := line{f.Path, f.Entry, f.Why}
			if said[key] {
				return
			}
			said[key] = true
			if n, ok := at[key]; ok {
				lines[n].Takes++
				return
			}
			at[key] = len(lines)
			lines = append(lines, HarnessMemoryLeftOut{Path: f.Path, Entry: f.Entry, Why: f.Why, Size: f.Size, Files: files,
				Takes: 1, Turn: take.Turn, At: take.At, Newest: i == 0})
		}
		for _, f := range leftOutFiles(take.LeftOuts) {
			add(f, 1)
		}
		if take.More > 0 {
			add(HarnessLeftOutFile{}, take.More)
		}
	}
	return lines
}

// harnessWaiting is what waits of handle's harness memory, nil where the store
// did not say. RUNS, NOT RECORDS: a turn's jobs file one each, and a capture of no
// change, which waits to clear its run's row alone, is no memory of anybody's.
func (s Sources) harnessWaiting(ctx context.Context, handle string) *HarnessMemoryWaiting {
	if s.HarnessWaiting == nil {
		return nil
	}
	asking, cancel := context.WithTimeout(ctx, harnessWaitingBudget)
	defer cancel()
	listing, err := s.HarnessWaiting.ListHarnessPending(asking, handle)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "harness_memory_waiting_unknown", "seat", handle, "error", err.Error(),
			"detail", "the coordination store did not say whether harness memory of the seat waits to be "+
				"applied, so its page says that is not known")
		return nil
	}
	out := &HarnessMemoryWaiting{Unread: len(listing.Unread)}
	turns := map[string]bool{}
	for _, h := range listing.Heads {
		if h.Changes == 0 {
			continue
		}
		turns[h.Turn] = true
		if out.Since == nil || h.ID.TakenAt.Before(*out.Since) {
			since := h.ID.TakenAt.UTC()
			out.Since = &since
		}
	}
	out.Runs = len(turns)
	return out
}

// leftOutFiles is each file l names as a client reads it.
func leftOutFiles(l executorkeep.LeftOuts) []HarnessLeftOutFile {
	files := make([]HarnessLeftOutFile, 0, len(l.Files))
	for _, f := range l.Files {
		row := HarnessLeftOutFile{Path: f.Path, Entry: f.Entry, Why: f.Why}
		if f.Size != 0 { // 0 is one not sized, or emptied
			row.Size = &f.Size
		}
		files = append(files, row)
	}
	return files
}

// runMemoryLeftOut is what the newest take of run's memory left out, nil where
// it left nothing out.
func runMemoryLeftOut(run sandbox.PendingRun) *RunMemoryLeftOut {
	l := run.MemoryLeftOut.LeftOuts()
	if l == nil {
		return nil
	}
	return &RunMemoryLeftOut{Files: leftOutFiles(*l), More: l.More}
}

// turnRead is what a turn had read as this surface shows it, or nil where the
// log names nothing of it.
func turnRead(p *executorkeep.TurnProvenance) *HarnessTurnRead {
	if p == nil {
		return nil
	}
	authors := make([]HarnessAuthor, 0, len(p.Authors))
	for _, a := range p.Authors {
		authors = append(authors, HarnessAuthor{Kind: a.Kind, Seat: a.Seat})
	}
	return &HarnessTurnRead{Authors: authors, MoreAuthors: min(p.MoreAuthors, executorkeep.TurnMoreAuthorsMax),
		MorePast: p.MorePast(), Outside: p.Outside, Web: p.Web}
}

// harnessRefusal is a failed read of a seat's harness files in this surface's
// words: a file the set does not hold is not found; a listing this node's
// rows cannot answer whole is unavailable here, which another node or a later
// read answers; anything else is [executorRefusal]'s.
func harnessRefusal(err error) error {
	switch {
	case errors.Is(err, executordomain.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, errorTail(err, executordomain.ErrNotFound))
	case errors.Is(err, executordomain.ErrIncomplete):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return executorRefusal(err)
}
