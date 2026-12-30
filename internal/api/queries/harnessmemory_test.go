package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executordomain/executordomaintest"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ---- a seat's harness memory -------------------------------------------- //

// harnessLog is a seat's harness files as the executor log keeps them: the
// shipped applier and reader over one data node's estate
// (executordomaintest), a file kept in an object opened out of a real session
// store. It records which seat was read, so a refusal can be shown to have
// read nothing.
type harnessLog struct {
	log   *executordomaintest.Log
	store *executordomain.SessionStore

	asked  bool
	handle string

	// kept is what VendorKept answers.
	kept []string
}

func (h *harnessLog) HarnessSets(ctx context.Context, handle, after string,
	_ statelog.Freshness) (executordomain.HarnessPage, error) {
	h.asked, h.handle = true, handle
	return h.log.HarnessSets(ctx, handle, after)
}

func (h *harnessLog) HarnessFile(ctx context.Context, handle, harness, path string,
	_ statelog.Freshness) (executordomain.HarnessFile, error) {
	h.asked, h.handle = true, handle
	return h.log.HarnessFile(ctx, handle, harness, path)
}

func (h *harnessLog) HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
	_ statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	h.asked, h.handle = true, handle
	return h.log.HarnessUnmerged(ctx, handle, harness, path, digest)
}

func (h *harnessLog) OpenHarnessFile(ctx context.Context, f executordomain.HarnessFile) (string, error) {
	return h.store.OpenHarnessFile(ctx, f)
}

func (h *harnessLog) VendorKept(string) []string { return h.kept }

// emptyHarness is a node whose seats keep no harness file.
type emptyHarness struct{}

func (emptyHarness) HarnessSets(context.Context, string, string,
	statelog.Freshness) (executordomain.HarnessPage, error) {
	return executordomain.HarnessPage{}, nil
}

func (emptyHarness) HarnessFile(_ context.Context, handle, harness, path string,
	_ statelog.Freshness) (executordomain.HarnessFile, error) {
	return executordomain.HarnessFile{}, fmt.Errorf("%w: %s's %s file %q", executordomain.ErrNotFound, handle,
		harness, path)
}

func (emptyHarness) HarnessUnmerged(_ context.Context, handle, harness, path, digest string,
	_ statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	return executordomain.HarnessUnmerged{}, fmt.Errorf("%w: %s's %s file %q, text %s", executordomain.ErrNotFound,
		handle, harness, path, digest)
}

func (emptyHarness) OpenHarnessFile(context.Context, executordomain.HarnessFile) (string, error) {
	return "", nil
}

func (emptyHarness) VendorKept(string) []string { return nil }

// newHarnessLog is an empty log and the store its objects are sealed in.
func newHarnessLog(t *testing.T) *harnessLog {
	t.Helper()
	store, _ := sessionObjectStore(t)
	return &harnessLog{log: executordomaintest.Open(t), store: store}
}

// write applies one record of a seat's harness files, failing the test if the
// log refuses it.
func (h *harnessLog) write(t *testing.T, op executordomain.OpKind, files executordomain.HarnessFiles) {
	t.Helper()
	if err := h.log.Harness(t.Context(), op, files); err != nil {
		t.Fatalf("apply %s's %s files: %v", files.Handle, files.Harness, err)
	}
}

// inline is a file a record carries inline, its entries those given.
func inline(path, format, content string, entries ...executordomain.HarnessEntries) executordomain.HarnessPut {
	return executordomain.HarnessPut{Path: path, Kind: executorkeep.FileMemory, Format: format,
		Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Content: content, Entries: entries}
}

// sealed is a file a record names in an object, sealed in h's store as the
// writer seals one past a record's room.
func (h *harnessLog) sealed(t *testing.T, handle, harness, path, content string,
	entries ...executordomain.HarnessEntries) executordomain.HarnessPut {
	t.Helper()
	object, err := h.store.PutHarnessFile(t.Context(), handle, harness, path, content)
	if err != nil {
		t.Fatalf("seal %s: %v", path, err)
	}
	put := inline(path, executorkeep.WholeFile.Name(), content, entries...)
	put.Content, put.Object, put.ObjectHash = "", object.Object.Key.String(), string(object.Object.Hash)
	put.ObjectSize, put.ContentKey = object.Object.Size, object.ContentKey
	return put
}

// anyTurn is the provenance of a turn whose capture wrote nothing this test
// reads by.
func anyTurn() *executorkeep.TurnProvenance {
	return &executorkeep.TurnProvenance{Turn: uuid.NewString()}
}

// wholeBy is a whole file's one entry, written by turn ("" for the record's
// actor).
func wholeBy(turn string) executordomain.HarnessEntries {
	return executordomain.HarnessEntries{Turn: turn, Keys: []string{""}}
}

// harnessSources answers the harness memory questions over trailCompany's
// three agent seats, with no lead relation among them.
func harnessSources(t *testing.T, h queries.SeatHarnessMemory) queries.Sources {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(trailCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, cfg), Chart: flatChart{},
		HarnessMemory: h}
}

// harnessFile asks for one of ana's files as ana, with any more parameters
// given in pairs.
func harnessFile(t *testing.T, h *harnessLog, harness, path string, more ...any) queries.HarnessFileAnswer {
	t.Helper()
	params := map[string]any{"harness": harness, "path": path}
	for i := 0; i+1 < len(more); i += 2 {
		params[more[i].(string)] = more[i+1]
	}
	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_file", params)
	if err != nil {
		t.Fatalf("read ana's %s file %s: %v", harness, path, err)
	}
	return got.(queries.HarnessFileAnswer)
}

// A SEAT'S HOLDER IS TOLD WHERE A VENDOR KEEPS ITS HARNESS MEMORY, with no
// admin grant: the answer carries the engine's words for the seat, empty and
// never null where no vendor keeps any, so a screen reads them off the answer
// rather than off the seat's model entries, which only an admin is sent.
//
// Mutation: leave VendorKept off the answer, or send null for none, and a
// check goes red.
func TestASeatsHolderIsToldWhereAVendorKeepsItsHarnessMemory(t *testing.T) {
	t.Parallel()
	for _, kept := range [][]string{{"A vendor keeps it elsewhere."}, nil} {
		h := newHarnessLog(t)
		h.kept = kept
		got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
		if err != nil {
			t.Fatalf("list ana's harness memory as ana: %v", err)
		}
		page := got.(queries.HarnessMemoryAnswer)
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		want := `"vendor_kept":[]`
		if kept != nil {
			want = `"vendor_kept":["A vendor keeps it elsewhere."]`
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("ana's harness memory, the engine saying %q, sends %s, want %s", kept, raw, want)
		}
	}
}

// A PERSON SEES EVERY FILE A SEAT'S HARNESSES KEEP, AND EACH FILE'S ENTRIES:
// every harness in name order, each file in path order with its kind, format,
// size and last writer, each entry with the turn that wrote it (none for a
// file a record's actor wrote whole), no contents in the listing, and each
// file's text through its own question. Another seat's files are not ana's.
//
// Mutation: list another seat's sets, drop a harness or a file, leave an
// entry's turn or read out, or answer a file's text other than as kept, and a
// check goes red.
func TestAPersonSeesEverySeatHarnessFileAndItsEntries(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	turn := uuid.NewString()
	whole := executorkeep.WholeFile.Name()
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Handle: "ana", Harness: "claude-code",
		Turn: &executorkeep.TurnProvenance{Turn: turn},
		Put: []executordomain.HarnessPut{
			inline("memory/release.md", whole, "the release window moved to Thursday", wholeBy(turn)),
			inline("CLAUDE.md", whole, "answer in English", wholeBy(turn)),
		}})
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana", Harness: "codex",
		Put: []executordomain.HarnessPut{inline("AGENTS.md", whole, "run the tests first", wholeBy(""))}})
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "bo", Harness: "claude-code",
		Put: []executordomain.HarnessPut{inline("CLAUDE.md", whole, "bo's own", wholeBy(""))}})

	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list ana's harness memory: %v", err)
	}
	page := got.(queries.HarnessMemoryAnswer)
	var listed []string
	for _, set := range page.Harnesses {
		for _, f := range set.Files {
			listed = append(listed, set.Harness+":"+f.Path)
			if f.Kind != executorkeep.FileMemory || f.Format != whole || f.WrittenBy == "" ||
				f.WrittenAt.IsZero() || f.Size == 0 {
				t.Errorf("%s:%s is listed as %+v, want its row's kind, format, size and writer", set.Harness,
					f.Path, f)
			}
			if len(f.Entries) != 1 || f.Entries[0].Key != "" {
				t.Errorf("%s:%s lists entries %+v, want its one whole entry", set.Harness, f.Path, f.Entries)
				continue
			}
			e := f.Entries[0]
			switch set.Harness {
			case "claude-code":
				if e.Turn != turn || e.Read == nil {
					t.Errorf("%s's entry names turn %q and read %+v, want turn %s and what it read", f.Path,
						e.Turn, e.Read, turn)
				}
			default:
				if e.Turn != "" || e.Read != nil {
					t.Errorf("%s's entry names turn %q and read %+v, want none: a record's actor wrote it",
						f.Path, e.Turn, e.Read)
				}
			}
		}
	}
	want := []string{"claude-code:CLAUDE.md", "claude-code:memory/release.md", "codex:AGENTS.md"}
	if page.Handle != "ana" || !slices.Equal(listed, want) || page.Next != "" {
		t.Fatalf("ana's harness memory lists %v for %q (next %q), want %v whole", listed, page.Handle,
			page.Next, want)
	}

	for path, text := range map[string]string{
		"memory/release.md": "the release window moved to Thursday", "CLAUDE.md": "answer in English",
	} {
		file := harnessFile(t, h, "claude-code", path)
		if len(file.Parts) != 1 || file.Parts[0].Text != text || file.Parts[0].Turn != turn ||
			file.Parts[0].Read == nil || file.Cut || file.Whole != "" || file.Unreadable != "" {
			t.Errorf("%s reads %+v, want its text %q whole, by turn %s", path, file, text, turn)
		}
		if file.File.Path != path || file.File.Size != int64(len(text)) {
			t.Errorf("%s's answer names its file as %+v", path, file.File)
		}
	}
}

// A SKILL'S FILES ARE LISTED UNDER THEIR SKILL: each file of a skill names the
// nearest directory above it holding a SKILL.md, which a delete takes whole,
// and a file of no skill names none, so the listing offers one delete per
// skill and none on a file inside it. A SKILL.md straight in the folder of the skills
// is a file of no skill, so no delete is offered of the whole folder.
//
// Mutation: name the farthest skill, or a memory file's directory, or the folder.
func TestASkillsFilesAreListedUnderTheirSkill(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	whole := executorkeep.WholeFile.Name()
	skill := func(path string) executordomain.HarnessPut {
		put := inline(path, whole, path, wholeBy(""))
		put.Kind = executorkeep.FileSkill
		return put
	}
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana",
		Harness: "claude-code", Put: []executordomain.HarnessPut{skill("skills/ops/SKILL.md"),
			skill("skills/ops/release/SKILL.md"), skill("skills/ops/release/go.sh"), skill("skills/ops/a.md"),
			skill("skills/loose/b.md"), skill("skills/SKILL.md"), inline("memory/SKILL.md", whole, "x", wholeBy("")),
			inline("memory/c.md", whole, "c", wholeBy(""))}})

	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list ana's harness memory: %v", err)
	}
	skills := map[string]string{}
	for _, f := range got.(queries.HarnessMemoryAnswer).Harnesses[0].Files {
		skills[f.Path] = f.Skill
	}
	want := map[string]string{"skills/ops/SKILL.md": "skills/ops", "skills/ops/release/SKILL.md": "skills/ops/release",
		"skills/ops/release/go.sh": "skills/ops/release", "skills/ops/a.md": "skills/ops", "skills/loose/b.md": "", "skills/SKILL.md": "",
		"memory/SKILL.md": "", "memory/c.md": ""}
	if !maps.Equal(skills, want) {
		t.Errorf("the files are listed under skills %v, want %v", skills, want)
	}
}

// A SKILL'S FILES NAME THE RECORDS ITS DELETE TAKES, AS THE WRITER JUDGES
// THEM: a skill Hermes loads names its usage record, and an archived one,
// which Hermes never loads and whose delete keeps the record, names none, so
// the dialog promises only what the delete does.
//
// Mutation: name the record for every skill, or none.
func TestASkillsFilesNameTheRecordsItsDeleteTakes(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	whole := executorkeep.WholeFile.Name()
	skill := func(path, name string) executordomain.HarnessPut {
		put := inline(path, whole, "---\nname: "+name+"\n---\n", wholeBy(""))
		put.Kind = executorkeep.FileSkill
		return put
	}
	usage := inline("skills/.usage.json", executorkeep.HermesSkillUsage.Name(), "{}", wholeBy(""))
	usage.Kind = executorkeep.FileSkill
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana",
		Harness: "hermes", Put: []executordomain.HarnessPut{skill("skills/live/SKILL.md", "live"),
			skill("skills/.archive/old/SKILL.md", "old"), usage}})

	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list ana's harness memory: %v", err)
	}
	records := map[string][]string{}
	for _, f := range got.(queries.HarnessMemoryAnswer).Harnesses[0].Files {
		if f.Skill != "" {
			records[f.Skill] = f.SkillRecords
		}
	}
	want := map[string][]string{"skills/live": {"skills/.usage.json"}, "skills/.archive/old": nil}
	if !maps.EqualFunc(records, want, slices.Equal) {
		t.Errorf("the skills name the records %v, want %v", records, want)
	}
}

// WHAT EACH TAKE OF A SET LEFT OUT IS SHOWN FROM THE LOG, so it outlives the
// run whose take it was and the seat's next: a take whose launch delivered a
// file the run then changed applies no file and names it delivered, a later one
// counts its own, and the listing shows both beside the set, the newest first,
// each with its turn and only the later as the newest take's. A set whose takes
// left nothing out shows none.
//
// Mutations, each red: leave left_outs off the set; show the newest take's
// alone; show a set whose takes left nothing out as not known.
func TestADeliveredRefusalIsShownAfterItsRunIsGone(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	turn := uuid.NewString()
	whole := executorkeep.WholeFile.Name()
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana",
		Harness: "codex", Put: []executordomain.HarnessPut{inline("AGENTS.md", whole, "run the tests", wholeBy(""))}})
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Handle: "ana", Harness: "claude-code",
		Turn: &executorkeep.TurnProvenance{Turn: turn},
		LeftOut: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "skills/deploy/SKILL.md",
			Why: executorkeep.LeftDelivered}, {Path: "state.sqlite", Why: executorkeep.LeftStoreRefused,
			Size: 38 << 20}}}})
	later := anyTurn()
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Handle: "ana", Harness: "claude-code",
		Turn: later, LeftOut: executorkeep.LeftOuts{More: 3}})
	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list ana's harness memory: %v", err)
	}
	left := map[string][]queries.HarnessMemoryLeftOut{}
	for _, set := range got.(queries.HarnessMemoryAnswer).Harnesses {
		left[set.Harness] = set.LeftOuts
	}
	size := int64(38 << 20)
	lines := left["claude-code"]
	for i := range lines {
		if lines[i].At.IsZero() {
			t.Errorf("%+v says no instant it was applied at", lines[i])
		}
		lines[i].At = time.Time{}
	}
	if want := []queries.HarnessMemoryLeftOut{{Files: 3, Takes: 1, Turn: later.Turn, Newest: true},
		{Path: "skills/deploy/SKILL.md", Why: executorkeep.LeftDelivered, Files: 1, Takes: 1, Turn: turn},
		{Path: "state.sqlite", Why: executorkeep.LeftStoreRefused, Size: &size, Files: 1, Takes: 1, Turn: turn},
	}; !reflect.DeepEqual(lines, want) {
		t.Errorf("claude-code's set shows %+v left out, want %+v", lines, want)
	}
	if l := left["codex"]; l == nil || len(l) != 0 {
		t.Errorf("codex's set shows %+v left out, want an empty list", l)
	}
}

// A TEXT NO RUN HAS MERGED IS LISTED AND READ, the file it is of standing: the
// listing names it with its turn, what that turn had read and its size, no text; its
// digest reads it whole, redacted; and one the set does not keep is not found.
//
// Mutations, each red: leave it off the set; answer the file's text for it; show its
// secret; answer an unknown digest.
func TestATextNoRunHasMergedIsListedAndRead(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	whole := executorkeep.WholeFile.Name()
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana",
		Harness: "claude-code", Put: []executordomain.HarnessPut{inline("memory/a.md", whole, "stands", wholeBy(""))}})
	lost := "deploy with sk-ant-" + strings.Repeat("a1B2", 12) + " on Thursday"
	turn := &executorkeep.TurnProvenance{Turn: uuid.NewString(), Web: true}
	digest := executorkeep.FileDigest(lost)
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: turn, Handle: "ana",
		Harness: "claude-code", Unmerged: []executordomain.HarnessUnmerged{{Path: "memory/a.md",
			Kind: executorkeep.FileMemory, Digest: digest, Size: int64(len(lost)), Turn: turn.Turn, Content: lost}}})
	s := harnessSources(t, h)
	listed, err := askHolding(t, s, "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := listed.(queries.HarnessMemoryAnswer).Harnesses[0].Unmerged
	if len(rows) != 1 || rows[0].Path != "memory/a.md" || rows[0].Digest != digest || rows[0].Turn != turn.Turn ||
		rows[0].Read == nil || !rows[0].Read.Web || rows[0].Size != int64(len(lost)) || rows[0].At.IsZero() {
		t.Fatalf("the listing shows %+v to merge; want the one text with its turn", rows)
	}
	ask := func(digest string) (queries.HarnessFileAnswer, error) {
		got, err := askHolding(t, s, "ana", "seat_harness_file",
			map[string]any{"harness": "claude-code", "path": "memory/a.md", "unmerged": digest})
		answer, _ := got.(queries.HarnessFileAnswer)
		return answer, err
	}
	text, err := ask(digest)
	if err != nil || text.Unmerged != digest || len(text.Parts) != 1 || text.Parts[0].Turn != turn.Turn ||
		!strings.HasSuffix(text.Parts[0].Text, " on Thursday") || strings.Contains(text.Parts[0].Text, "a1B2a1B2") {
		t.Errorf("the text reads %+v (%v); want it whole, redacted, with its turn", text, err)
	}
	if _, err = ask(executorkeep.FileDigest("another")); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a text the set does not keep: %v; want not found", err)
	}
}

// takesAnswer is a seat's one harness set with what takes left out.
type takesAnswer struct {
	*contractHarness
	takes []executordomain.HarnessLeftOut
}

func (a takesAnswer) HarnessSets(ctx context.Context, handle, after string,
	fresh statelog.Freshness) (executordomain.HarnessPage, error) {
	page, err := a.contractHarness.HarnessSets(ctx, handle, after, fresh)
	page.Sets[0].LeftOuts = a.takes
	return page, err
}

// WHAT EVERY TAKE LEAVES OUT IS ONE LINE, A FILE AND REASON, with how many takes
// did and the last one's turn, instant and size: a file its seat can never carry
// does not bury the change another run lost. AN ENTRY LEFT OUT OF A FILE IS A LINE
// OF ITS OWN, by its name. A line is the newest take's only where that take is one
// of them, so none is where it left nothing out.
//
// Mutations, each red: a line a take; join two reasons, or two entries, of one file;
// keep the first take's turn or size; count a line's takes from the newest alone; call
// the newest line the newest take's though that one left nothing out.
func TestWhatEveryTakeLeavesOutIsOneLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	take := func(turn string, ago time.Duration, more int, files ...executorkeep.LeftOut) executordomain.HarnessLeftOut {
		return executordomain.HarnessLeftOut{Turn: turn, At: at.Add(-ago), LeftOuts: executorkeep.LeftOuts{Files: files,
			More: more}}
	}
	refused := func(size int64) executorkeep.LeftOut {
		return executorkeep.LeftOut{Path: "state.sqlite", Why: executorkeep.LeftStoreRefused, Size: size}
	}
	lost := executorkeep.LeftOut{Path: "state.sqlite", Why: executorkeep.LeftUnapplied}
	setting := func(name string) executorkeep.LeftOut {
		return executorkeep.LeftOut{Path: ".claude/settings.json", Why: executorkeep.LeftOverrules, Config: true, Entry: name}
	}
	third, second := take("t3", 0, 0, refused(3)), take("t2", time.Hour, 2, refused(2), lost, setting("model"), setting("env.HOME"))
	first := take("t1", 2*time.Hour, 5, refused(1), setting("env.HOME"))
	size := int64(3)
	line := func(newest bool) []queries.HarnessMemoryLeftOut {
		return []queries.HarnessMemoryLeftOut{
			{Path: "state.sqlite", Why: executorkeep.LeftStoreRefused, Size: &size, Files: 1, Takes: 3, Turn: "t3", At: at,
				Newest: newest},
			{Path: "state.sqlite", Why: executorkeep.LeftUnapplied, Files: 1, Takes: 1, Turn: "t2", At: at.Add(-time.Hour)},
			{Path: ".claude/settings.json", Entry: "model", Why: executorkeep.LeftOverrules, Files: 1, Takes: 1, Turn: "t2",
				At: at.Add(-time.Hour)},
			{Path: ".claude/settings.json", Entry: "env.HOME", Why: executorkeep.LeftOverrules, Files: 1, Takes: 2, Turn: "t2",
				At: at.Add(-time.Hour)},
			{Files: 2, Takes: 2, Turn: "t2", At: at.Add(-time.Hour)},
		}
	}
	for name, c := range map[string]struct {
		takes []executordomain.HarnessLeftOut
		want  []queries.HarnessMemoryLeftOut
	}{
		"the newest take left a file out": {[]executordomain.HarnessLeftOut{third, second, first}, line(true)},
		"a later take left nothing out":   {[]executordomain.HarnessLeftOut{take("t4", 0, 0), third, second, first}, line(false)},
		"no take left anything out":       {[]executordomain.HarnessLeftOut{}, []queries.HarnessMemoryLeftOut{}},
		"what they left out is not known": {nil, nil},
	} {
		got, err := askHolding(t, harnessSources(t, takesAnswer{newContractHarness(), c.takes}), "ana",
			"seat_harness_memory", nil)
		if err != nil {
			t.Fatalf("%s: list ana's harness memory: %v", name, err)
		}
		if lines := got.(queries.HarnessMemoryAnswer).Harnesses[0].LeftOuts; !reflect.DeepEqual(lines, c.want) {
			t.Errorf("%s: the set shows %+v, want %+v", name, lines, c.want)
		}
	}
}

// waits is the coordination store's answer of what waits of one seat.
type waits struct {
	of      string
	listing coord.HarnessPendingListing
	err     error
}

func (w waits) ListHarnessPending(_ context.Context, handle string) (coord.HarnessPendingListing, error) {
	if handle != w.of {
		return coord.HarnessPendingListing{}, fmt.Errorf("asked what waits of %q", handle)
	}
	return w.listing, w.err
}

// waitsOf is a listing of ana's: a capture for each turn, an hour apart, the
// first the oldest, and unread more that do not read.
func waitsOf(unread int, turns ...string) waits {
	w := waits{of: "ana"}
	for i, turn := range turns {
		w.listing.Heads = append(w.listing.Heads, coord.HarnessPendingHead{Turn: turn, Changes: 1,
			ID: coord.HarnessPendingID{Handle: "ana", Harness: "claude-code",
				TakenAt: time.Date(2031, 4, 7, 9+i, 0, 0, 0, time.UTC)}})
	}
	w.listing.Unread = make([]coord.UnreadHarnessPending, unread)
	return w
}

// changing sets how many files the nth of what waits changes.
func (w waits) changing(n, files int) waits {
	w.listing.Heads[n].Changes = files
	return w
}

// MEMORY THAT WAITS IS SAID ON THE SEAT'S PAGE, by its runs and its oldest's
// instant, a turn's two jobs being one run, one of no change none, and the records
// that do not read apart. A store that does not say is not known, never none, and costs the page
// nothing else.
//
// Mutations, each red: count records, or one that changes nothing; say the newest's instant; drop the unread;
// answer none, or fail the page, where the store does not say; ask for every seat.
func TestMemoryThatWaitsIsSaidOnItsSeatsPage(t *testing.T) {
	t.Parallel()
	oldest := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	second := oldest.Add(time.Hour)
	silent := waits{of: "ana", err: errors.New("no answer")}
	for name, c := range map[string]struct {
		store queries.HarnessWaiting
		want  *queries.HarnessMemoryWaiting
	}{
		"two runs, one of two jobs": {waitsOf(2, "t1", "t1", "t2"), &queries.HarnessMemoryWaiting{Runs: 2, Since: &oldest, Unread: 2}},
		"one of no change, the oldest": {waitsOf(0, "t0", "t1").changing(0, 0),
			&queries.HarnessMemoryWaiting{Runs: 1, Since: &second}},
		"nothing waits":               {waitsOf(0), &queries.HarnessMemoryWaiting{}},
		"the store does not answer":   {silent, nil},
		"no store was given the page": {nil, nil},
	} {
		s := harnessSources(t, newContractHarness())
		s.HarnessWaiting = c.store
		got, err := askHolding(t, s, "ana", "seat_harness_memory", nil)
		if err != nil {
			t.Errorf("%s: the page failed: %v", name, err)
			continue
		}
		answer := got.(queries.HarnessMemoryAnswer)
		if !reflect.DeepEqual(answer.Waiting, c.want) || len(answer.Harnesses) != 1 {
			t.Errorf("%s: the page says %+v waits beside %d harnesses, want %+v beside one", name, answer.Waiting,
				len(answer.Harnesses), c.want)
		}
	}
}

// olderAnswer is a seat's harness sets as a data node of a build that kept only
// its newest take's left-outs answers them: no such list.
type olderAnswer struct{ *contractHarness }

func (o olderAnswer) HarnessSets(ctx context.Context, handle, after string,
	fresh statelog.Freshness) (executordomain.HarnessPage, error) {
	page, err := o.contractHarness.HarnessSets(ctx, handle, after, fresh)
	for i := range page.Sets {
		page.Sets[i].LeftOuts = nil
	}
	return page, err
}

// A SET WHOSE LEFT-OUTS ARE NOT KNOWN SAYS SO, never that there are none.
//
// Mutation: answer an empty list for them.
func TestLeftOutsAnOlderNodeDoesNotSayAreNull(t *testing.T) {
	t.Parallel()
	got, err := askHolding(t, harnessSources(t, olderAnswer{newContractHarness()}), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list ana's harness memory: %v", err)
	}
	set := rowsOf(t, asMap(t, got)["harnesses"])[0]
	if left, sent := set["left_outs"]; !sent || left != nil {
		t.Errorf("left_outs reads %v (sent %v), want null", left, sent)
	}
}

// AN ENTRY SHOWS THE TURN THAT WROTE IT AND THE AUTHORS THAT TURN READ: the
// first executorkeep.TurnAuthorsMax named with their kind and seat, the rest
// counted, a person outside the company marked, and web content nothing
// attributes marked; in the listing and beside the file's text alike.
//
// Mutation: drop an author, the count, the outside mark or the web mark, or
// show the listing's read and not the text's, and a check goes red.
func TestAnEntryShowsTheTurnAndTheAuthorsItRead(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	turn := uuid.NewString()
	var authors []provenance.Author
	for i := range executorkeep.TurnAuthorsMax + 2 {
		authors = append(authors, provenance.Author{Kind: iam.ActorAgent, Seat: "seat-" + string(rune('a'+i))})
	}
	// A PERSON NO SEAT HOLDS, past the named ones: counted, and still marked.
	authors = append(authors, provenance.Author{Kind: iam.ActorHuman})
	read := executorkeep.NewTurnProvenance(turn, authors, true)
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Handle: "ana", Harness: "claude-code",
		Turn: &read, Put: []executordomain.HarnessPut{
			inline("memory/a.md", executorkeep.WholeFile.Name(), "kept", wholeBy(turn))}})

	want := queries.HarnessTurnRead{MoreAuthors: 3, Outside: true, Web: true}
	for _, a := range authors[:executorkeep.TurnAuthorsMax] {
		want.Authors = append(want.Authors, queries.HarnessAuthor{Kind: a.Kind, Seat: a.Seat})
	}
	got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	listed := got.(queries.HarnessMemoryAnswer).Harnesses[0].Files[0].Entries[0]
	if listed.Turn != turn || listed.Read == nil || !reflect.DeepEqual(*listed.Read, want) {
		t.Errorf("the listing's entry is by %q having read %+v, want %s having read %+v", listed.Turn,
			listed.Read, turn, want)
	}
	part := harnessFile(t, h, "claude-code", "memory/a.md").Parts[0]
	if part.Turn != turn || part.Read == nil || !reflect.DeepEqual(*part.Read, want) {
		t.Errorf("the file's text is by %q having read %+v, want %s having read %+v", part.Turn, part.Read,
			turn, want)
	}
}

// A FILE OF A FORMAT THIS BUILD DOES NOT KNOW IS SHOWN WHOLE, SAYING SO: a
// newer build's format, written while a rolling upgrade mixes builds, is
// still read, never refused, and the reason names the format.
//
// Mutation: refuse the read, or show it whole without saying why, and the
// check goes red.
func TestAFileOfAFormatThisBuildDoesNotKnowIsShownWhole(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	content := "- memory/a.md the release\n- memory/b.md the rota\n"
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana", Harness: "claude-code",
		Put: []executordomain.HarnessPut{inline("MEMORY.md", "memory_index", content,
			executordomain.HarnessEntries{Keys: []string{"memory/a.md", "memory/b.md"}})}})

	file := harnessFile(t, h, "claude-code", "MEMORY.md")
	if len(file.Parts) != 1 || file.Parts[0].Text != content || file.Parts[0].Key != "" ||
		!strings.Contains(file.Whole, `"memory_index"`) {
		t.Errorf("a file of an unknown format reads %+v, want it whole, saying its format is unknown", file)
	}
	listed, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sets := listed.(queries.HarnessMemoryAnswer).Harnesses; len(sets) != 1 || len(sets[0].Files) != 1 ||
		len(sets[0].Files[0].Entries) != 2 {
		t.Errorf("the listing names %+v, want the file's both keys", sets)
	}
}

// A FILE KEPT IN AN OBJECT OPENS FROM THE STORE: past a record's room the
// content is sealed in the fleet's object store, and the read opens it under
// its own associated data, redacted. An object that no longer opens is an
// answer saying so, never a failure, the row still named.
//
// Mutation: answer the row's empty inline content, skip the redaction, or fail
// the read of a gone object, and a check goes red.
func TestAnObjectBackedFileOpensFromTheStore(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	content := strings.Repeat("a line the harness kept\n", executordomain.HarnessInlineMaxBytes/20) +
		"token sk-ant-api03-" + strings.Repeat("x", 40) + "\n"
	put := h.sealed(t, "ana", "claude-code", "memory/long.md", content, wholeBy(""))
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana", Harness: "claude-code",
		Put: []executordomain.HarnessPut{put}})

	file := harnessFile(t, h, "claude-code", "memory/long.md")
	if len(file.Parts) != 1 || file.Parts[0].Text != redact.Secrets(content) || file.Cut || file.Unreadable != "" {
		t.Fatalf("the object-backed file reads %d parts (cut %v, unreadable %q), want its content whole",
			len(file.Parts), file.Cut, file.Unreadable)
	}
	if strings.Contains(file.Parts[0].Text, strings.Repeat("x", 40)) {
		t.Error("the file's text hands out a key: it is not redacted at this read")
	}

	// AN OBJECT THE STORE NO LONGER HOLDS: one over another backend.
	h.store, _ = sessionObjectStore(t)
	gone := harnessFile(t, h, "claude-code", "memory/long.md")
	if len(gone.Parts) != 0 || gone.Unreadable == "" || gone.File.Path != "memory/long.md" {
		t.Errorf("a file whose object does not open reads %+v, want the row and why it cannot be read", gone)
	}
}

// A STORE IS LISTED AS ONE AND NEVER OPENED AS TEXT: its row says it is binary
// beside its size, and its own read names the turn that wrote it in one part
// of no text, reading no object, so nothing says it is unreadable.
//
// Mutations, each red: leave the mark off its row, or open it as a text file.
func TestAStoreIsListedAsOneAndNeverReadAsText(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	turn := anyTurn()
	content := "SQLite format 3\x00" + strings.Repeat("\x01", 200)
	object, err := h.store.PutHarnessStore(t.Context(), "ana", "codex", "state.sqlite", strings.NewReader(content),
		int64(len(content)), executorkeep.FileDigest(content))
	if err != nil {
		t.Fatal(err)
	}
	put := inline("state.sqlite", executorkeep.WholeFile.Name(), content, wholeBy(turn.Turn))
	put.Binary, put.Content, put.Object, put.ObjectHash = true, "", object.Object.Key.String(), string(object.Object.Hash)
	put.ObjectSize, put.ContentKey = object.Object.Size, object.ContentKey
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: turn, Handle: "ana", Harness: "codex",
		Put: []executordomain.HarnessPut{put}})

	file := harnessFile(t, h, "codex", "state.sqlite")
	if !file.File.Binary || file.File.Size != int64(len(content)) {
		t.Errorf("the store's row is %+v, want it binary at %d bytes", file.File, len(content))
	}
	if len(file.Parts) != 1 || file.Parts[0].Text != "" || file.Parts[0].Turn != turn.Turn ||
		file.Unreadable != "" || file.Whole != "" || file.Cut {
		t.Errorf("the store reads %+v, want one part of no text naming its turn", file)
	}
}

// oversized is a seat whose one file holds content past any file's cap,
// which only a reader that skips the log's bounds could hand over.
type oversized struct {
	emptyHarness
	content string
}

func (o oversized) HarnessFile(_ context.Context, handle, harness, path string,
	_ statelog.Freshness) (executordomain.HarnessFile, error) {
	return executordomain.HarnessFile{Handle: handle, Harness: harness, Path: path,
		Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Size: int64(len(o.content)),
		Inline: true, Content: o.content}, nil
}

func (o oversized) OpenHarnessFile(context.Context, executordomain.HarnessFile) (string, error) {
	return o.content, nil
}

// sentBytes is what parts cost an answer, their JSON and a comma each.
func sentBytes(t *testing.T, parts []queries.HarnessFilePart) int {
	t.Helper()
	n := 0
	for _, p := range parts {
		encoded, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		n += len(encoded) + 1
	}
	return n
}

// A FILE PAST THE READ'S BOUND IS CUT, AND SAYS SO: a read asking for less
// (`parts_bytes`) is shown the opening of the file's redaction that fits, as
// sent, marked cut, its whole size named; one asking exactly what the file
// sends is shown it whole, not marked; and none is handed more than
// [queries.SeatHarnessFileViewMaxBytes] however much it asks for.
//
// Mutation: cut at `>=` rather than `>`, cut before redacting, leave the mark
// off, or ignore or stop clamping `parts_bytes`, and a check goes red.
func TestAFilePastTheViewBoundIsCut(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	long := strings.Repeat("pwd=x\n", executorkeep.HarnessFileMaxBytes/6)
	redacted := redact.Secrets(long)
	if redacted == long {
		t.Fatal("the fixture redacts to itself: it proves nothing of redacting before the cut")
	}
	h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: "ana", Harness: "claude-code",
		Put: []executordomain.HarnessPut{h.sealed(t, "ana", "claude-code", "memory/long.md", long, wholeBy(""))}})

	opening := harnessFile(t, h, "claude-code", "memory/long.md", "parts_bytes", 8<<10)
	if !opening.Cut || len(opening.Parts) != 1 || !strings.HasPrefix(redacted, opening.Parts[0].Text) ||
		sentBytes(t, opening.Parts) > 8<<10 || sentBytes(t, opening.Parts) <= 8<<10-6 ||
		opening.File.Size != int64(len(long)) {
		t.Errorf("a read asking for 8 KiB reads cut=%v, %d parts sending %d bytes, size %d; want the opening "+
			"of the file's redaction that fits, marked, and its whole size %d", opening.Cut, len(opening.Parts),
			sentBytes(t, opening.Parts), opening.File.Size, len(long))
	}
	exact := sentBytes(t, []queries.HarnessFilePart{{Text: redacted}})
	if whole := harnessFile(t, h, "claude-code", "memory/long.md", "parts_bytes", exact); whole.Cut ||
		len(whole.Parts) != 1 || whole.Parts[0].Text != redacted {
		t.Errorf("a read asking exactly what the file sends reads cut=%v with %d parts, want it whole",
			whole.Cut, len(whole.Parts))
	}

	// NONE IS HANDED MORE THAN THE BOUND, even of a file no log would keep.
	big := oversized{content: strings.Repeat("<", queries.SeatHarnessFileViewMaxBytes/6+1<<10)}
	got, err := askHolding(t, harnessSources(t, big), "ana", "seat_harness_file",
		map[string]any{"harness": "claude-code", "path": "x.md", "parts_bytes": 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	greedy := got.(queries.HarnessFileAnswer)
	if sent := sentBytes(t, greedy.Parts); !greedy.Cut || sent > queries.SeatHarnessFileViewMaxBytes ||
		sent < queries.SeatHarnessFileViewMaxBytes-6 {
		t.Errorf("a read asking for 16 MiB reads cut=%v, sending %d bytes; want it held to the bound %d",
			greedy.Cut, sent, queries.SeatHarnessFileViewMaxBytes)
	}
}

// ONLY THE SEAT, ITS LEAD OR AN ADMIN READS ITS HARNESS MEMORY: the trail's
// one verb (authz.ActionSeatTrailRead), decided before anything is read. A
// lead of another seat and a caller holding every app are refused, the
// refusal naming admin, and the reader is never asked.
//
// Mutation: register either question on another verb or none, or read before
// deciding, and a check goes red.
func TestOnlyTheSeatsOwnerOrLeadReadsItsHarnessMemory(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"seat_harness_memory", "seat_harness_file"} {
		params := func(id string) map[string]any {
			return map[string]any{"id": id, "harness": "claude-code", "path": "CLAUDE.md"}
		}
		seeded := func(t *testing.T) *harnessLog {
			h := newHarnessLog(t)
			for _, handle := range []string{"ana", "bo", "cy"} {
				h.write(t, executordomain.OpHarnessApply, executordomain.HarnessFiles{Turn: anyTurn(), Handle: handle,
					Harness: "claude-code", Put: []executordomain.HarnessPut{
						inline("CLAUDE.md", executorkeep.WholeFile.Name(), handle+"'s", wholeBy(""))}})
			}
			return h
		}
		own := seeded(t)
		if _, err := askHolding(t, harnessSources(t, own), "ana", what, params("")); err != nil ||
			own.handle != "ana" {
			t.Errorf("%s: the seat's own: %v (read %q)", what, err, own.handle)
		}
		admin := seeded(t)
		if _, err := askHolding(t, harnessSources(t, admin), "pat", what, params("bo"),
			iam.GrantAdmin); err != nil || admin.handle != "bo" {
			t.Errorf("%s: an admin reading bo's: %v (read %q)", what, err, admin.handle)
		}
		led := seeded(t)
		s := harnessSources(t, led)
		s.Chart = leadsChart{lead: "ana", report: "bo"}
		if _, err := askHolding(t, s, "ana", what, params("bo")); err != nil || led.handle != "bo" {
			t.Errorf("%s: bo's lead reading bo's: %v (read %q)", what, err, led.handle)
		}
		for _, c := range []struct {
			name   string
			chart  authz.Chart
			asked  string
			grants []iam.Grant
		}{
			{"a lead asking for a seat they do not lead", leadsChart{lead: "ana", report: "bo"}, "cy", nil},
			{"a caller holding every app and leading nobody", flatChart{}, "bo", slices.Clone(iam.Apps)},
		} {
			refused := seeded(t)
			s := harnessSources(t, refused)
			s.Chart = c.chart
			_, err := askHolding(t, s, "ana", what, params(c.asked), c.grants...)
			var refusal *queries.Refusal
			if !errors.As(err, &refusal) || !slices.Equal(refusal.Grants, []iam.Grant{iam.GrantAdmin}) {
				t.Errorf("%s: %s read %s's: %v", what, c.name, c.asked, err)
			}
			if refused.asked {
				t.Errorf("%s: %s: the reader was asked about %q anyway", what, c.name, refused.handle)
			}
		}
	}
}

// A FILE THE SEAT DOES NOT KEEP IS NOT FOUND, and a read naming no harness or
// no path is the caller's to change.
//
// Mutation: answer an empty file for one not kept, or read with an empty
// path, and a check goes red.
func TestAHarnessFileTheSeatDoesNotKeepIsNotFound(t *testing.T) {
	t.Parallel()
	h := newHarnessLog(t)
	s := harnessSources(t, h)
	if _, err := askHolding(t, s, "ana", "seat_harness_file",
		map[string]any{"harness": "claude-code", "path": "CLAUDE.md"}); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("a file ana does not keep: %v, want not found", err)
	}
	for _, params := range []map[string]any{{"path": "CLAUDE.md"}, {"harness": "claude-code"}} {
		if _, err := askHolding(t, s, "ana", "seat_harness_file", params); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("a read naming %v: %v, want it refused as the caller's to change", params, err)
		}
	}
}

// THE HARNESS MEMORY VIEW DECLARES EVERY FIELD A HARNESS WROTE (ADR-0040):
// a path, a skill's directory, an entry's key and an author's seat are names; an entry's text and
// the engine's sentences that can quote the file are fenced. Every other text
// field of the answers is the engine's own. A read tool handing these answers
// to a model fences or names them by these declarations alone.
//
// Mutation: drop or change any declaration, or add an undeclared text field,
// and the check goes red.
func TestTheHarnessMemoryViewDeclaresEveryHarnessWrittenField(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"HarnessFileRow.Path": provenance.FieldName, "HarnessFileRow.WrittenBy": provenance.FieldName,
		"HarnessMemoryEntry.Key": provenance.FieldName, "HarnessAuthor.Seat": provenance.FieldName,
		"HarnessFilePart.Key": provenance.FieldName, "HarnessFilePart.Text": provenance.FieldFence,
		"HarnessFileAnswer.Whole": provenance.FieldFence, "HarnessFileAnswer.Unreadable": provenance.FieldFence,
		"HarnessLeftOutFile.Path": provenance.FieldName, "HarnessMemoryLeftOut.Path": provenance.FieldName,
		"HarnessLeftOutFile.Entry": provenance.FieldName, "HarnessMemoryLeftOut.Entry": provenance.FieldName,
		"HarnessMemoryFile.Skill":        provenance.FieldName,
		"HarnessMemoryUnmerged.Path":     provenance.FieldName,
		"HarnessMemoryFile.SkillRecords": provenance.FieldName,
	}
	// THE ENGINE'S OWN: the seat it resolved, the harness it keys by, the
	// format it registered, the turn id it minted, the reason it named.
	engines := map[string]bool{
		"HarnessMemoryAnswer.Handle": true, "HarnessMemorySet.Harness": true, "HarnessFileRow.Format": true,
		"HarnessMemoryEntry.Turn": true, "HarnessFileAnswer.Handle": true, "HarnessFileAnswer.Harness": true,
		"HarnessFilePart.Turn": true, "HarnessMemoryAnswer.Next": true, "HarnessFileRow.Kind": true,
		"HarnessAuthor.Kind": true, "HarnessMemoryAnswer.ReadLevel": true, "HarnessFileAnswer.ReadLevel": true,
		"HarnessMemoryLeftOut.Turn": true, "HarnessMemoryLeftOut.Why": true, "HarnessLeftOutFile.Why": true,
		"HarnessMemoryUnmerged.Kind": true, "HarnessMemoryUnmerged.Digest": true, "HarnessMemoryUnmerged.Turn": true,
		"HarnessFileAnswer.Unmerged": true,
	}
	got := map[string]string{}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[queries.HarnessMemoryAnswer](), reflect.TypeFor[queries.HarnessMemorySet](),
		reflect.TypeFor[queries.HarnessFileRow](), reflect.TypeFor[queries.HarnessMemoryFile](),
		reflect.TypeFor[queries.HarnessMemoryEntry](),
		reflect.TypeFor[queries.HarnessTurnRead](), reflect.TypeFor[queries.HarnessAuthor](),
		reflect.TypeFor[queries.HarnessFileAnswer](), reflect.TypeFor[queries.HarnessFilePart](),
		reflect.TypeFor[queries.HarnessMemoryLeftOut](), reflect.TypeFor[queries.HarnessLeftOutFile](),
		reflect.TypeFor[queries.RunMemoryLeftOut](), reflect.TypeFor[queries.HarnessMemoryWaiting](),
		reflect.TypeFor[queries.HarnessMemoryUnmerged](),
	} {
		for i := range typ.NumField() {
			field := typ.Field(i)
			name := typ.Name() + "." + field.Name
			kind, declared := field.Tag.Lookup(provenance.FieldTag)
			switch {
			case declared:
				got[name] = kind
			case field.Type.Kind() == reflect.String && !engines[name]:
				t.Errorf("%s is text no declaration names: declare it somebody's words, or the engine's "+
					"own here", name)
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the view declares %v, want %v", got, want)
	}
}

// contractHarness is a seat whose harness files fill every half of both
// answers: a later page, an entry a turn wrote and one a record's actor wrote,
// an author with a seat and one without, a file of a format this build does
// not know, a file whose content no object store opens, a skill's file, and
// Hermes's skill usage record (skills/.usage.json), so the skill names it.
type contractHarness struct {
	files map[string]executordomain.HarnessFile
}

func newContractHarness() *contractHarness {
	turn := uuid.NewString()
	read := &executorkeep.TurnProvenance{Turn: turn, Authors: []executorkeep.EntryAuthor{
		{Kind: iam.ActorAgent, Seat: "bo"}, {Kind: iam.ActorHuman}}, MoreAuthors: 2, Outside: true, Web: true}
	file := func(path, format, content string, inline bool,
		entry executordomain.HarnessEntry) executordomain.HarnessFile {
		return executordomain.HarnessFile{Handle: "ana", Harness: "claude-code", Path: path,
			Kind: executorkeep.FileMemory, Format: format, Size: int64(len(content)), Inline: inline,
			Content: content, WrittenBy: "sandbox", WrittenAt: time.Now().UTC(),
			Entries: []executordomain.HarnessEntry{entry}}
	}
	whole := executorkeep.WholeFile.Name()
	byTurn := executordomain.HarnessEntry{Turn: turn, Provenance: read}
	skill := file("skills/deploy/SKILL.md", whole, "deploy with make", true, byTurn)
	skill.Kind = executorkeep.FileSkill
	usage := file("skills/.usage.json", executorkeep.HermesSkillUsage.Name(), "{}", true, byTurn)
	usage.Kind = executorkeep.FileSkill
	store := file("state.sqlite", whole, "", false, byTurn)
	store.Binary = true
	return &contractHarness{files: map[string]executordomain.HarnessFile{
		"skills/.usage.json":     usage,
		"CLAUDE.md":              file("CLAUDE.md", whole, "answer in English", true, byTurn),
		"AGENTS.md":              file("AGENTS.md", whole, "run the tests first", true, executordomain.HarnessEntry{}),
		"lines.md":               file("lines.md", "line_list", "one\ntwo", true, byTurn),
		"sealed.md":              file("sealed.md", whole, "", false, executordomain.HarnessEntry{}),
		"skills/deploy/SKILL.md": skill,
		"state.sqlite":           store,
	}}
}

func (c *contractHarness) HarnessSets(context.Context, string, string,
	statelog.Freshness) (executordomain.HarnessPage, error) {
	set := executordomain.HarnessSet{Handle: "ana", Harness: "claude-code",
		LeftOuts: []executordomain.HarnessLeftOut{{Turn: uuid.NewString(), At: time.Now().UTC(),
			LeftOuts: executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "skills/x/SKILL.md",
				Why: executorkeep.LeftDelivered}, {Path: "state.sqlite", Why: executorkeep.LeftStoreRefused,
				Size: 1 << 20}, {Path: ".claude/settings.json", Entry: "model", Why: executorkeep.LeftInvalid}}, More: 1}}},
		Unmerged: []executordomain.HarnessUnmerged{c.unmerged("CLAUDE.md", "d1")}}
	for _, path := range slices.Sorted(maps.Keys(c.files)) {
		set.Files = append(set.Files, c.files[path])
	}
	return executordomain.HarnessPage{Sets: []executordomain.HarnessSet{set}, Next: "claude-code"}, nil
}

func (c *contractHarness) HarnessFile(_ context.Context, _, _, path string,
	_ statelog.Freshness) (executordomain.HarnessFile, error) {
	return c.files[path], nil
}

func (c *contractHarness) HarnessUnmerged(_ context.Context, _, _, path, digest string,
	_ statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	return c.unmerged(path, digest), nil
}

// unmerged is a text of path no run has merged, its turn's provenance named.
func (c *contractHarness) unmerged(path, digest string) executordomain.HarnessUnmerged {
	entry := c.files["CLAUDE.md"].Entries[0]
	return executordomain.HarnessUnmerged{Path: path, Kind: executorkeep.FileInstructions, Digest: digest, Size: 9,
		Content: "one run's", Turn: entry.Turn, Provenance: entry.Provenance, KeptAt: time.Now().UTC()}
}

func (c *contractHarness) VendorKept(string) []string {
	return []string{"A vendor keeps this harness's memory, not here."}
}

func (c *contractHarness) OpenHarnessFile(_ context.Context, f executordomain.HarnessFile) (string, error) {
	if f.Inline {
		return f.Content, nil
	}
	return "", executordomain.ErrNoObjects
}

// THE HARNESS MEMORY SCREEN READS WHAT THE ANSWERS SEND.
//
// The seat page's harness memory is typed by `contract/harnessMemory.ts`; this
// holds every shape there to the answers both ways, over a seat that fills
// every half ([contractHarness]), and the three unions to the engine's sets.
func TestTheHarnessMemoryScreenReadsWhatTheAnswersSend(t *testing.T) {
	t.Parallel()
	h := newContractHarness()
	sources := harnessSources(t, h)
	sources.HarnessWaiting = waitsOf(1, "t1")
	listed, err := askHolding(t, sources, "ana", "seat_harness_memory", nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	page := asMap(t, listed)
	holdShape(t, "HarnessMemoryAnswer", []map[string]any{page}, false)
	holdShape(t, "HarnessMemoryWaiting", []map[string]any{asMap(t, page["waiting"])}, false)
	sets := rowsOf(t, page["harnesses"])
	holdShape(t, "HarnessMemorySet", sets, false)
	var leftOuts, unmerged []map[string]any
	for _, set := range sets {
		leftOuts = append(leftOuts, rowsOf(t, set["left_outs"])...)
		unmerged = append(unmerged, rowsOf(t, set["unmerged"])...)
	}
	holdShape(t, "HarnessMemoryLeftOut", leftOuts, false)
	holdShape(t, "HarnessMemoryUnmerged", unmerged, false)
	var files, entries, reads, authors []map[string]any
	collect := func(entryRows []map[string]any) {
		for _, e := range entryRows {
			if r, ok := e["read"].(map[string]any); ok {
				reads = append(reads, r)
				authors = append(authors, rowsOf(t, r["authors"])...)
			}
		}
	}
	for _, set := range sets {
		files = append(files, rowsOf(t, set["files"])...)
	}
	for _, f := range files {
		entries = append(entries, rowsOf(t, f["entries"])...)
	}
	collect(entries)
	holdShape(t, "HarnessMemoryFile", files, false)
	holdShape(t, "HarnessMemoryEntry", entries, false)

	var answers, parts, rows []map[string]any
	for _, path := range slices.Sorted(maps.Keys(h.files)) {
		got, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_file",
			map[string]any{"harness": "claude-code", "path": path})
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		answer := asMap(t, got)
		answers = append(answers, answer)
		if list, ok := answer["parts"].([]any); ok && len(list) > 0 {
			parts = append(parts, rowsOf(t, answer["parts"])...)
		}
		rows = append(rows, asMap(t, answer["file"]))
	}
	text, err := askHolding(t, harnessSources(t, h), "ana", "seat_harness_file",
		map[string]any{"harness": "claude-code", "path": "CLAUDE.md", "unmerged": "d1"})
	if err != nil {
		t.Fatalf("read the unmerged text: %v", err)
	}
	answers = append(answers, asMap(t, text))
	collect(parts)
	holdShape(t, "HarnessFileAnswer", answers, false)
	holdShape(t, "HarnessFilePart", parts, false)
	holdShape(t, "HarnessFileRow", rows, false)
	holdShape(t, "HarnessTurnRead", reads, false)
	holdShape(t, "HarnessAuthor", authors, false)

	for name, engine := range map[string][]string{
		"HarnessFileKind":   stringsOf(executorkeep.FileKinds),
		"HarnessAuthorKind": stringsOf(iam.ActorKinds),
		"HarnessLeftOutWhy": stringsOf(executorkeep.LeftOutReasons),
	} {
		got, err := clientsource.Union(clientsource.Tree(t), name)
		if err != nil {
			t.Fatalf("%v — this gate cannot run without the client's declaration", err)
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(engine)); !slices.Equal(got, want) {
			t.Errorf("the dashboard's %s is %v; the engine sends %v", name, got, want)
		}
	}
}
