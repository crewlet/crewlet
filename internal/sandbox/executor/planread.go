package executor

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/words"
)

// A SESSION'S PLANS ARE READ as its transcript is, from the archive the
// executor log names, in the reader's transcript slots ([takeSlots]) and held
// to the transcript's read budget, by kind ([PlanKind]):
//   - PlanFiles: each member the runner's row names, its text redacted and
//     the whole read's text held to [Reader.plansBytes], what is cut said;
//   - PlanInRecord: the record walked whole for the newest call of a tool
//     its row names, that call's input as the plan, never offered a reset;
//   - PlanNone: no read at all, the row's reason said.
// The plans are the harness's model's words: every path, tool and text is
// declared somebody's ([PlanFile]).

// PlanInRecordWhy is what a reader is told of a PlanInRecord session's plans.
const PlanInRecordWhy = "kept in the conversation record"

// PlansMaxFiles is the most plan files one read hands out: a page's entries
// ([TranscriptMaxEntries]), a Claude Code task list being a file a task.
const PlansMaxFiles = TranscriptMaxEntries

// Plans is what one read of a session's plans and task lists came to.
type Plans struct {
	// Kind is how the session's runner keeps them, and Why, the engine's
	// words, says why the read holds no files where it is not [PlanFiles].
	Kind PlanKind `json:"kind"`
	Why  string   `json:"why,omitempty"`

	// Resettable says a person may reset them ([PlansResettable]); where
	// not, NotResettable says why.
	Resettable    bool   `json:"resettable"`
	NotResettable string `json:"not_resettable,omitempty"`

	// Files are the plan and task files read, in the archive's order, or the
	// newest plan call alone for [PlanInRecord]: none for [PlanNone].
	Files []PlanFile `json:"files"`

	// Cut is why Files ends before the plans do: [CutEntries] past
	// [PlansMaxFiles], [CutBytes] past the read's text bound, [CutRead] past
	// the archive's read budget. Empty where the read is whole.
	Cut TranscriptCut `json:"cut,omitempty"`
}

// PlanFile is one plan or task file, or the plan call that wrote one.
type PlanFile struct {
	// Path is the file's name in the archive, relative to the runner's
	// root; Tool the call's for a plan read from the record. A model names
	// both.
	Path string `json:"path,omitempty" untrusted:"name"`
	Tool string `json:"tool,omitempty" untrusted:"name"`

	// At is when the call was recorded, zero for a file.
	At time.Time `json:"at,omitzero"`

	// Text is what it holds, redacted and cut where Cut says; Bytes the size
	// of its whole redaction, or its size as recorded where it was not read
	// whole: past the read's bound, or too long to redact whole.
	Text  string `json:"text" untrusted:"fence"`
	Bytes int    `json:"bytes"`
	Cut   bool   `json:"cut,omitempty"`
}

// PlanStoreOf is what a session harness wrote is told of its plans before
// any is read: its kind, why it holds none where it holds none apart, and
// whether a person may reset them. False for a harness no runner drives.
func PlanStoreOf(harness string) (Plans, bool) {
	row, ok := sessionPlans[harness]
	if !ok {
		return Plans{}, false
	}
	p := Plans{Kind: row.Kind, Files: []PlanFile{}}
	p.Resettable, p.NotResettable = PlansResettable(harness)
	switch row.Kind {
	case PlanInRecord:
		p.Why = PlanInRecordWhy
	case PlanNone:
		p.Why = "this harness keeps no plans a session carries: " + row.Why
	}
	return p, true
}

// plansBytes is the most plan text by's read hands out: a person's the
// bound a read of them is held to; a seat's a page of its transcript, half
// a tool's answer ([SeatTranscriptMaxBytes]).
func (r Reader) plansBytes() int {
	if r == ReadBySeat {
		return SeatTranscriptMaxBytes
	}
	return executorkeep.SessionPlansMaxBytes
}

// ReadPlans reads the plans and task lists of one session archive harness
// wrote in format, which open opens, for by. open is called only once by's
// slots are held, and the slots are given back once the archive is closed,
// as [ReadTranscript]'s. A harness or format this build does not read is
// [ErrUnsupportedArchive]; a malformed archive a [MalformedArchiveError].
func ReadPlans(ctx context.Context, by Reader, harness string, format int,
	open func(context.Context) (io.ReadCloser, error)) (Plans, error) {

	if !by.Valid() {
		return Plans{}, fmt.Errorf("executor: plans are read for %s, not %q", words.Or(Readers), by)
	}
	plans, ok := PlanStoreOf(harness)
	if !ok {
		return Plans{}, fmt.Errorf("%w: this build carries no session of the harness %q",
			ErrUnsupportedArchive, harness)
	}
	if plans.Kind == PlanNone {
		return plans, nil
	}
	c, why := carried(harness, format)
	if c == nil {
		return Plans{}, fmt.Errorf("%w: %s", ErrUnsupportedArchive, why)
	}
	release, err := takeSlots(ctx, by)
	if err != nil {
		return Plans{}, err
	}
	defer release()
	archive, err := open(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return Plans{}, ctx.Err()
	case err != nil:
		return Plans{}, fmt.Errorf("executor: opening the session's archive: %w", err)
	}
	defer func() { _ = archive.Close() }()
	row := sessionPlans[harness]
	if plans.Kind == PlanInRecord {
		return newestPlanCall(ctx, c, archive, plans, row.Tools, by.plansBytes())
	}
	return planFilesOf(ctx, archive, plans, row.Paths, by.plansBytes())
}

// newestPlanCall is plans holding the newest call of one of tools in the
// record archive holds, which c's harness packed, its input cut to budget.
func newestPlanCall(ctx context.Context, c carrier, archive io.Reader, plans Plans, tools []string,
	budget int) (Plans, error) {

	bounds := TranscriptReadBounds()
	bounds.Entries, bounds.Bytes, bounds.EntryBytes = math.MaxInt, math.MaxInt, budget
	b := newTranscriptBuilder(0, bounds, TranscriptFilter{Kinds: []EntryKind{EntryToolCall}})
	b.newest = func(e TranscriptEntry) bool { return slices.Contains(tools, e.Tool) }
	read, err := b.decode(ctx, c, archive)
	if err != nil {
		return Plans{}, err
	}
	for _, e := range read.Entries {
		plans.Files = append(plans.Files, PlanFile{Tool: e.Tool, At: e.At, Text: e.Text, Bytes: e.Bytes,
			Cut: e.Cut})
	}
	plans.Cut = read.Cut
	return plans, nil
}

// planFilesOf is plans holding each member of archive one of paths names, a
// plain file, in the archive's order: their text together held to budget,
// each cut to what is left of it, a member past it named with no text.
func planFilesOf(ctx context.Context, archive io.Reader, plans Plans, paths []planPath,
	budget int) (Plans, error) {

	src := &sourceReader{r: archive}
	inflated := &budgetReader{left: TranscriptReadBytes}
	handed := &budgetReader{left: TranscriptReadBytes}
	failed := func(err error) (Plans, error) {
		switch {
		case ctx.Err() != nil:
			return Plans{}, ctx.Err()
		case src.err != nil:
			return Plans{}, fmt.Errorf("executor: reading the session's archive: %w", src.err)
		case inflated.spent, handed.spent:
			plans.Cut = CutRead
			return plans, nil
		}
		return Plans{}, malformed(err)
	}
	zr, err := gzip.NewReader(src)
	if err != nil {
		if errors.Is(err, gzip.ErrHeader) || errors.Is(err, io.EOF) {
			err = fmt.Errorf("%w: %w", errNotGzip, err)
		}
		return failed(err)
	}
	inflated.r = zr
	tr := tar.NewReader(inflated)
	handed.r = tr
	left := budget
	for {
		if err := ctx.Err(); err != nil {
			return Plans{}, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return plans, nil
		} else if err != nil {
			return failed(fmt.Errorf("%w: %w", errNotTar, err))
		}
		name, local := planMember(h.Name)
		switch {
		case h.Typeflag != tar.TypeReg || !local || !namesPlan(paths, name):
			continue
		case len(plans.Files) == PlansMaxFiles:
			plans.Cut = CutEntries
			return plans, nil
		}
		f := PlanFile{}
		f.Path, _, _ = entryOpening(name, transcriptNameMaxBytes)
		f.Path = strings.Clone(f.Path)
		recorded := int(min(h.Size, math.MaxInt32))
		if left <= 0 {
			// PAST THE BOUND: named, its text unread, so its size as recorded.
			f.Cut, f.Bytes = recorded > 0, recorded
			plans.Files = append(plans.Files, f)
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(handed, TranscriptValueMaxBytes+1))
		if err != nil {
			return failed(err)
		}
		f.Text, f.Cut, f.Bytes = entryOpening(string(raw), left)
		if len(raw) > TranscriptValueMaxBytes {
			f.Cut, f.Bytes = true, recorded
		}
		f.Text = strings.Clone(f.Text)
		if f.Cut {
			plans.Cut = CutBytes
		}
		left -= len(f.Text)
		plans.Files = append(plans.Files, f)
	}
}

// namesPlan reports whether name, a member of a runner's archive as
// [planMember] reads it, is one of paths: a file one names, or a member under
// a directory one names, the session's id standing for any one segment
// ([sessionToken]).
func namesPlan(paths []planPath, name string) bool {
	got := strings.Split(name, "/")
	for _, p := range paths {
		dir := strings.HasSuffix(p.Pattern, "/")
		want := strings.Split(strings.TrimSuffix(p.Pattern, "/"), "/")
		if len(got) < len(want) || (dir && len(got) == len(want)) || (!dir && len(got) != len(want)) {
			continue
		}
		if segmentsMatch(want, got) {
			return true
		}
	}
	return false
}

// planMember is a tar member's name relative to the archive's root, and
// whether it is a clean local path, as every member a runner packs is. A name
// that is absolute, or holds an empty, "." or ".." segment, is no plan member:
// cleaned, it would read as another path than the one the archive names.
func planMember(name string) (string, bool) {
	name = strings.TrimPrefix(name, "./")
	return name, name != "." && fs.ValidPath(name)
}

// segmentsMatch reports whether the opening segments of got match want, each
// equal, or holding a non-empty id where want holds [sessionToken].
func segmentsMatch(want, got []string) bool {
	for i, w := range want {
		before, after, token := strings.Cut(w, sessionToken)
		switch {
		case !token && got[i] != w:
			return false
		case token && (len(got[i]) <= len(before)+len(after) || !strings.HasPrefix(got[i], before) ||
			!strings.HasSuffix(got[i], after)):
			return false
		}
	}
	return true
}
