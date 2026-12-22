package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// piTrimSession is the session every pack of Pi's is compared for.
const piTrimSession = "66666666-6666-4666-8666-666666666666"

// piTrimEntry is what [piResumeLoads] reads of a session line: its own
// members, decoded.
type piTrimEntry struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	ParentID   string `json:"parentId"`
	CustomType string `json:"customType"`
	FirstKept  string `json:"firstKeptEntryId"`
	Message    struct {
		Role string `json:"role"`
	} `json:"message"`
}

// piReadOffTheBranch reports whether a line before the firstKept one is one
// the measurement found a 1.6.0 resume reads there (a model or thinking level
// change, a system message) or its code reads (a router model's state),
// written out apart from [piTrimAwk], which the pack cuts by.
func piReadOffTheBranch(e piTrimEntry) bool {
	switch e.Type {
	case "model_change", "thinking_level_change":
		return true
	case "message":
		return e.Message.Role == "system"
	case "custom":
		return e.CustomType == "pi.virtual-model-state"
	}
	return false
}

// piActiveBranch is the lines of entries a 1.6.0 resume walks, by index: from
// the last entry that decoded up by parentId to the one naming none, false
// where a parent named is not there.
func piActiveBranch(entries []piTrimEntry) (map[int]bool, bool) {
	at, last := map[string]int{}, 0
	for i, e := range entries {
		if i > 0 && e.Type != "" {
			at[e.ID], last = i, i
		}
	}
	branch := map[int]bool{}
	for i := last; i > 0; {
		branch[i] = true
		if entries[i].ParentID == "" {
			return branch, true
		}
		i = at[entries[i].ParentID]
	}
	return nil, false
}

// piResumeLoads is what a 1.6.0 resume of record loads, read as the
// measurement read it (each line decoded, one torn passed over): its header; of
// the active branch before the newest compaction's firstKept line, each line
// [piReadOffTheBranch] in order, its own parentId set onto the one kept before
// it (the first onto null); the firstKept line set onto the last of them; and
// every line after it as written. record whole where that branch holds no such
// compaction or line, or nothing is left out.
func piResumeLoads(t *testing.T, record []byte) []byte {
	t.Helper()
	lines := bytes.SplitAfter(record, []byte("\n"))
	lines = lines[:len(lines)-1]
	entries := make([]piTrimEntry, len(lines))
	compaction := -1
	for i, line := range lines {
		if err := json.Unmarshal(line, &entries[i]); err != nil {
			entries[i] = piTrimEntry{}
		}
		if entries[i].Type == "compaction" {
			compaction = i
		}
	}
	branch, whole := piActiveBranch(entries)
	if !whole || !branch[compaction] {
		return record
	}
	kept := 0
	for i, e := range entries {
		if i > 0 && e.ID == entries[compaction].FirstKept {
			kept = i
		}
	}
	if kept < 1 || kept > compaction || !branch[kept] {
		return record
	}
	out, parent, left := slices.Clone(lines[0]), "null", 0
	for i := 1; i < kept; i++ {
		if !branch[i] || !piReadOffTheBranch(entries[i]) {
			left++
			continue
		}
		out = append(out, piRelinked(t, lines[i], parent)...)
		id, err := json.Marshal(entries[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		parent = string(id)
	}
	if left == 0 {
		return record
	}
	out = append(out, piRelinked(t, lines[kept], parent)...)
	return append(out, bytes.Join(lines[kept+1:], nil)...)
}

// piRelinked is line with its own parentId, the member a decoder finds at its
// top level, set to parent, a JSON value.
func piRelinked(t *testing.T, line []byte, parent string) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(line))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("line %.80q is no object", line)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if key == "parentId" {
			end := int(dec.InputOffset())
			return slices.Concat(line[:end-len(value)], []byte(parent), line[end:])
		}
	}
	t.Fatalf("line %.80q holds no parentId", line)
	return nil
}

// piFixtureEdit is record with old replaced by repl in its one line that
// starts with line, failing the test where either is not there exactly once.
func piFixtureEdit(t *testing.T, record []byte, line, old, repl string) []byte {
	t.Helper()
	lines := bytes.SplitAfter(record, []byte("\n"))
	at := -1
	for i, l := range lines {
		if bytes.HasPrefix(l, []byte(line)) {
			if at >= 0 {
				t.Fatalf("two lines start with %.80q", line)
			}
			at = i
		}
	}
	if at < 0 || bytes.Count(lines[at], []byte(old)) != 1 {
		t.Fatalf("no one line starting with %.80q holds %.80q once", line, old)
	}
	lines[at] = bytes.Replace(lines[at], []byte(old), []byte(repl), 1)
	return bytes.Join(lines, nil)
}

// through is 1 to n, in order.
func through(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// piFixtureLines is the fixture name's lines numbered, from 1, in order.
func piFixtureLines(t *testing.T, name string, numbers ...int) []byte {
	t.Helper()
	lines := bytes.SplitAfter(piFixture(t, name), []byte("\n"))
	var out []byte
	for _, n := range numbers {
		out = append(out, lines[n-1]...)
	}
	return out
}

// piTreeLine is a session line of kind under id, its parent parent, holding rest
// after its own members.
func piTreeLine(kind, id, parent, rest string) []byte {
	return fmt.Appendf(nil, `{"type":%q,"id":%q,"parentId":%q,"timestamp":"2026-11-24T23:59:59.000Z",%s}`+"\n", kind, id,
		parent, rest)
}

// piMovedTree is record gone on after its tree was moved back to the entry
// to: the branch's summary and a new brief, as `ctx.navigateTree` with a
// summary and the next prompt write them.
func piMovedTree(record []byte, to string) []byte {
	return slices.Concat(record, piTreeLine("branch_summary", "aaaa0001", to, `"fromId":"root","summary":"the branch left"`),
		piTreeLine("message", "aaaa0002", "aaaa0001", `"message":{"role":"user","content":[{"type":"text","text":"go on"}]}`))
}

// piInserted is record with line put in after the line that starts with after.
func piInserted(t *testing.T, record []byte, after string, line []byte) []byte {
	t.Helper()
	at := bytes.Index(record, []byte("\n"+after))
	if at < 0 {
		t.Fatalf("no line starts with %.80q", after)
	}
	at += 1 + bytes.IndexByte(record[at+1:], '\n') + 1
	return slices.Concat(record[:at], line, record[at:])
}

// piPackRun packs record as the file of the session its header names in a box of
// its own at at, the session written by release, and returns the file's member,
// the archive's size and the word left beside it ("" for none).
func piPackRun(t *testing.T, record []byte, release string, at trimPoints) (member []byte, size int64,
	mark string) {
	t.Helper()
	piGateTools(t)
	p := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.PiSessions(), 0o700); err != nil {
		t.Fatal(err)
	}
	var header piTrimEntry
	if err := json.Unmarshal(bytes.SplitN(record, []byte("\n"), 2)[0], &header); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.PiSessionFile(header.ID), record, 0o600); err != nil {
		t.Fatal(err)
	}
	staged, dest := p.SessionPackStaging("trim"), p.SessionPackHeld("trim")
	script := "s=" + header.ID + " " + trimRelVar + "=" + shellword.Quote(release) + " packed=\n" +
		piPackAt(p, packAt{staged: staged, dest: dest}, at) + `[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, p.Home, script); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	archive := codexFile(t, dest)
	members := codexMembers(t, archive)
	if len(members) != 1 {
		t.Fatalf("the archive holds %d members, want the session's file alone", len(members))
	}
	word, err := os.ReadFile(trimMarkOf(dest))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return []byte(members[".pi/sessions/"+header.ID+".jsonl"]), int64(len(archive)), string(word)
}

// piMeasuredCuts are the bytes the measured cuts of the recorded sessions
// kept, whose resumes sent the request the whole ones did
// (docs/concepts/code-sandbox.md, Pi).
var piMeasuredCuts = map[string]int{"compacted-twice.session.jsonl": 23535, "compacted-custom.session.jsonl": 31745}

// A TRIMMED PI PACK KEEPS WHAT ITS RESUME LOADS: past the point, the packed
// file is what the measured resume reads of it ([piResumeLoads]), on the
// recorded sessions the measured cut byte for byte, and the pack says what it
// kept beside the archive. A payload spelling a line's own members (an id, a
// parentId, a firstKeptEntryId) moves nothing, nor does a branch left behind.
//
// Mutation: keep a line of another kind or drop one read off the branch, leave
// a kept line's link or the firstKept line's as it was, cut at the oldest
// compaction, read an id, a link or a firstKept inside a payload, match a
// custom entry's own members short of its end, keep a setting off the active
// branch, walk from a torn line, cut at one, or read the first line of an id
// written twice, and a case goes red.
func TestATrimmedPiPackKeepsWhatItsResumeLoads(t *testing.T) {
	t.Parallel()
	twice, custom := piFixture(t, "compacted-twice.session.jsonl"), piFixture(t, "compacted-custom.session.jsonl")
	decoys := custom
	for _, e := range []struct{ line, old, repl string }{
		{`{"type":"custom","customType":"cp5b.armed","data":{},"id":"192de295"`, `"customType":"cp5b.armed","data":{}`,
			`"customType":"pi.virtual-model-state","data":{"model":"stub/stub-model"}`},
		{`{"type":"message","id":"457906c7"`, `"message":{"role":"system",`,
			`"message":{"role":"system","parentId":"0badc0de",`},
		{`{"type":"custom","customType":"cp5b.context","data":{"tokens":1,"contextWindow":200000},"id":"e0da6d78"`,
			`"contextWindow":200000}`, `"id":"48dd5b15","parentId":null,"timestamp":"t"}`},
		{`{"type":"custom","customType":"cp5b.context","data":{"tokens":1,"contextWindow":200000},"id":"48dd5b15"`,
			`"contextWindow":200000}`, `"id":"ffffffff","parentId":"eeeeeeee","timestamp":"t"}`},
		{`{"type":"compaction","id":"17433c98"`, `"details":{`, `"details":{"firstKeptEntryId":"e6578f04",`},
	} {
		decoys = piFixtureEdit(t, decoys, e.line, e.old, e.repl)
	}
	alone := piFixtureEdit(t, piFixtureLines(t, "compacted-twice.session.jsonl", 1, 5, 6, 13, 14),
		`{"type":"compaction","id":"971d3a16"`, `"firstKeptEntryId":"66bd5c9b"`, `"firstKeptEntryId":"c4c6fcf4"`)
	alone = piFixtureEdit(t, alone, `{"type":"message","id":"3795d494"`, `"parentId":"750be3dc"`, `"parentId":null`)
	alone = piFixtureEdit(t, alone, `{"type":"compaction","id":"971d3a16"`, `"parentId":"c5053e79"`,
		`"parentId":"c4c6fcf4"`)
	abandoned := piInserted(t, twice, `{"type":"message","id":"3795d494"`, slices.Concat(
		piTreeLine("thinking_level_change", "dddd0001", "3795d494", `"thinkingLevel":"xhigh"`),
		piTreeLine("message", "dddd0002", "dddd0001", `"message":{"role":"system","content":"another branch's"}`)))
	repeated := piInserted(t, piInserted(t, twice, `{"type":"thinking_level_change","id":"6bef7a09"`,
		piTreeLine("thinking_level_change", "6bef7a09", "c5a74b3d", `"thinkingLevel":"xhigh"`)),
		`{"type":"message","id":"59dd48fa"`, piTreeLine("message", "59dd48fa", "8b53d9e9",
			`"message":{"role":"assistant","content":[{"type":"text","text":"again"}]}`))
	newest := piFixtureLines(t, "compacted-twice.session.jsonl", 22)
	torn := string(newest[:bytes.Index(newest, []byte(`,"fromHook"`))])
	if !strings.HasSuffix(torn, "}") || !strings.Contains(torn, `"firstKeptEntryId":"59dd48fa"`) {
		t.Fatalf("the torn compaction ends in %.40q", torn[max(0, len(torn)-40):])
	}
	for name, record := range map[string][]byte{
		"compacted.session.jsonl":        piFixture(t, "compacted.session.jsonl"),
		"compacted-twice.session.jsonl":  twice,
		"compacted-custom.session.jsonl": custom,
		"payloads spelling members":      decoys,
		"a firstKept custom message": piFixtureEdit(t, custom, `{"type":"compaction","id":"17433c98"`,
			`"firstKeptEntryId":"48dd5b15"`, `"firstKeptEntryId":"62b23581"`),
		"a firstKept that is its compaction": piFixtureEdit(t, twice, `{"type":"compaction","id":"c6ea41c9"`,
			`"firstKeptEntryId":"59dd48fa"`, `"firstKeptEntryId":"c6ea41c9"`),
		"nothing kept before the firstKept":        alone,
		"a tree moved to after the compaction":     piMovedTree(twice, "09571dce"),
		"ids written twice":                        repeated,
		"settings on a branch left before the cut": abandoned,
		"a torn last line naming an earlier parent": append(slices.Clone(twice),
			`{"type":"message","id":"eeee0001","parentId":"c4c6fcf4","timestamp":"t","message":{"ro`+"\n"...),
		// A compaction torn after an inner brace, its line ended by the next
		// start: pi passes over it, so the one before is the newest.
		"a torn compaction ending in a brace": append(piFixtureLines(t, "compacted-twice.session.jsonl", through(21)...),
			torn+"\n"...),
		"a torn last line ending in a brace inside a text": append(slices.Clone(twice),
			`{"type":"compaction","id":"eeee0002","parentId":"6e891265","timestamp":"t","firstKeptEntryId":"6e891265","summary":"{}`+"\n"...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := piResumeLoads(t, record)
			if bytes.Equal(want, record) {
				t.Fatal("the record holds no compaction to trim at")
			}
			if measured, ok := piMeasuredCuts[name]; ok && len(want) != measured {
				t.Fatalf("the resume's load is %d bytes, want the %d the measured cut kept", len(want), measured)
			}
			member, size, mark := piPackRun(t, record, piSupported(), trimEverything)
			if !bytes.Equal(member, want) {
				t.Errorf("the pack kept %d bytes of the file, want the %d its resume loads:\n%s", len(member),
					len(want), firstApart(string(member), string(want)))
			}
			if got := parseTrimMark(mark, size); got != (sandbox.ArchiveTrim{RecordBytes: int64(len(record)),
				KeptBytes: int64(len(want))}) {
				t.Errorf("the pack's word %q reads as %+v, want the file's bytes before and kept", mark, got)
			}
		})
	}
}

// A PI PACK WITH NOTHING TO TRIM AT IS PACKED WHOLE: a file with no
// compaction, one whose newest compaction's firstKept line is not there or
// comes after it, one holding compactions only inside a payload, one with a
// line before the firstKept one of a shape 1.6.0 does not write, one whose
// header is no v3 session's, one with nothing before the firstKept line to
// leave out, and one whose active branch lacks the compaction or its firstKept
// line, or is broken, keep every line, and no word says otherwise.
//
// Mutation: cut past a firstKept not found or after its compaction, match a
// compaction anywhere in a line, cut past a line of unknown shape, skip the
// header's check, cut where nothing is left out, take the file's newest
// compaction for the branch's, or cut a broken branch, and a case goes red.
func TestAPiPackWithNothingToTrimAtIsPackedWhole(t *testing.T) {
	t.Parallel()
	twice := piFixture(t, "compacted-twice.session.jsonl")
	newest := `{"type":"compaction","id":"c6ea41c9"`
	var nested []byte
	for line := range bytes.SplitAfterSeq(twice, []byte("\n")) {
		if bytes.HasPrefix(line, []byte(`{"type":"compaction",`)) {
			var own piTrimEntry
			if err := json.Unmarshal(line, &own); err != nil {
				t.Fatal(err)
			}
			line = fmt.Appendf(nil, `{"type":"message","id":%q,"parentId":%q,"timestamp":"t",`+
				`"message":{"role":"toolResult","details":%s}}`+"\n", own.ID, own.ParentID, bytes.TrimSuffix(line, []byte("\n")))
		}
		nested = append(nested, line...)
	}
	for name, record := range map[string][]byte{
		"no compaction": piFixture(t, "tool.session.jsonl"),
		"a firstKept not found": piFixtureEdit(t, twice, newest, `"firstKeptEntryId":"59dd48fa"`,
			`"firstKeptEntryId":"deadbeef"`),
		"a firstKept after its compaction": piFixtureEdit(t, twice, newest, `"firstKeptEntryId":"59dd48fa"`,
			`"firstKeptEntryId":"6e891265"`),
		"compactions inside a payload": nested,
		"members out of order": piFixtureEdit(t, twice, `{"type":"message","id":"c4c6fcf4",`,
			`{"type":"message","id":"c4c6fcf4",`, `{"id":"c4c6fcf4","type":"message",`),
		"a custom entry its own members do not end": piFixtureEdit(t,
			piFixture(t, "compacted-custom.session.jsonl"), `{"type":"custom","customType":"cp5b.armed","data":{},"id":"192de295"`,
			`"timestamp":"2026-11-24T23:59:29.402Z"}`, `"timestamp":"2026-11-24T23:59:29.402Z","more":1}`),
		"a header of another version": piFixtureEdit(t, twice, `{"type":"session",`, `"version":3,`,
			`"version":2,`),
		"nothing to leave out": piFixtureEdit(t, piFixtureEdit(t,
			piFixtureLines(t, "compacted-twice.session.jsonl", 1, 2, 3, 4, 5, 13), `{"type":"compaction","id":"971d3a16"`,
			`"firstKeptEntryId":"66bd5c9b"`, `"firstKeptEntryId":"3795d494"`), `{"type":"compaction","id":"971d3a16"`,
			`"parentId":"c5053e79"`, `"parentId":"3795d494"`),
		"a tree moved to before the compaction":                    piMovedTree(twice, "c4c6fcf4"),
		"a tree moved to between the firstKept and the compaction": piMovedTree(twice, "11f97959"),
		"a firstKept on a branch left behind": piFixtureEdit(t, piInserted(t, twice, `{"type":"message","id":"d46b8b61"`,
			piTreeLine("message", "bbbb0001", "12eacbf3", `"message":{"role":"user","content":"left"}`)), newest,
			`"firstKeptEntryId":"59dd48fa"`, `"firstKeptEntryId":"bbbb0001"`),
		"a parent missing before the firstKept": append(piFixtureLines(t, "compacted-twice.session.jsonl", through(6)...),
			piFixtureLines(t, "compacted-twice.session.jsonl", through(24)[7:]...)...),
		"a parent written after its child": append(piFixtureLines(t, "compacted-twice.session.jsonl", 1, 3, 2),
			piFixtureLines(t, "compacted-twice.session.jsonl", through(24)[3:]...)...),
		"a last line of another shape": append(slices.Clone(twice),
			`{"id":"cccc0001","type":"message","parentId":"c4c6fcf4","timestamp":"t","message":{"role":"user","content":"x"}}`+"\n"...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			member, _, mark := piPackRun(t, record, piSupported(), trimEverything)
			if !bytes.Equal(member, record) || mark != "" {
				t.Errorf("the pack kept %d of %d bytes and said %q, want it whole and unsaid", len(member),
					len(record), mark)
			}
		})
	}
}

// A PI SESSION READ TO BE DAMAGED IS NOT PACKED, at the run's end, on demand or
// as a save: the last archive stands, and the pack fails saying why. So it stands
// before a file of no conversation, which the launch itself leaves where pi wrote
// nothing after it: nothing to pack, and no damage. One the check could not read,
// or that lost no message, is packed.
//
// Mutation: pack a damaged file or a header alone, call the header damaged, refuse
// one that was not checked, or move the archive before the check: a case goes red.
func TestADamagedPiSessionIsNotPacked(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "3f1c2a4e-5b00-4c00-8000-000000000001"
	lines := func(gone int) []byte {
		return piFixtureLines(t, "compacted-twice.session.jsonl", slices.Delete(through(24), gone-1, gone)...)
	}
	for name, c := range map[string]struct {
		record []byte
		node   string // the box's node, "" for this machine's
		packs  bool
		empty  bool // it holds no conversation
	}{
		"damaged":                         {record: lines(23)},
		"a header alone":                  {record: piFixtureLines(t, "compacted-twice.session.jsonl", 1), empty: true},
		"a header and pi's own settings":  {record: piFixtureLines(t, "compacted-twice.session.jsonl", 1, 2, 3), empty: true},
		"no message lost":                 {record: lines(7), packs: true},
		"damaged, by a node that says no": {record: lines(23), node: "#!/bin/sh\nexit 1\n", packs: true},
	} {
		for pack, script := range map[string]func(p Paths, dest string) string{
			"end": func(p Paths, dest string) string {
				return "s=" + id + " packed=\n" + piPack(p, packAt{staged: p.SessionStaging(), dest: dest}) +
					fmt.Sprintf(`[ -n "$packed" ] || exit %d`, packFailed)
			},
			"on demand": func(p Paths, dest string) string {
				return Pi{}.Pack(p, id, p.SessionPackStaging("1"), dest, false)
			},
			"save": func(p Paths, dest string) string {
				save, err := Pi{}.PackSave(p, sessionRecord{id: id}, p.SessionSaveStaging("t", "1"), dest)
				if err != nil {
					t.Fatal(err)
				}
				return save
			},
		} {
			t.Run(name+"/"+pack, func(t *testing.T) {
				t.Parallel()
				p, bin := Paths{Home: t.TempDir()}, t.TempDir()
				dest := p.WorkDir() + "/kept.tar.gz"
				if err := errors.Join(os.MkdirAll(p.PiSessions(), 0o700), os.MkdirAll(p.WorkDir(), 0o700),
					os.WriteFile(p.PiSessionFile(id), c.record, 0o600), os.WriteFile(dest, []byte("earlier"), 0o600)); err != nil {
					t.Fatal(err)
				}
				if c.node != "" {
					writeHostProgram(t, bin+"/node", []byte(c.node), 0o700)
				}
				_, errText, code := codexShell(t, p.Home, "PATH="+shellword.Quote(bin)+`:"$PATH"`+"\n"+script(p, dest))
				kept := codexFile(t, dest)
				if c.packs {
					if code != 0 || codexMembers(t, kept)[".pi/sessions/"+id+".jsonl"] != string(c.record) {
						t.Fatalf("the pack exited %d and kept %d bytes: %s", code, len(kept), errText)
					}
					return
				}
				if c.empty {
					want := packNothing
					if pack == "end" {
						want = packFailed // the case's own word for a pack not made
					}
					if code != want || string(kept) != "earlier" || errText != "" {
						t.Fatalf("the pack exited %d, keeps %.20q and says %q; want %d, the last archive kept and nothing said",
							code, kept, errText, want)
					}
					return
				}
				if code != packFailed || string(kept) != "earlier" || !strings.Contains(errText, "its file is damaged") {
					t.Fatalf("the pack exited %d, keeps %.20q and says %q; want it refused and the last archive kept", code,
						kept, errText)
				}
			})
		}
	}
}

// ONLY THE MEASURED PI RELEASE IS TRIMMED: a session another release wrote,
// or one whose writer the pack was not told, is packed whole past the point.
//
// Mutation: drop the release's check, or trim on a release that reads as
// 1.6.0's prefix, and a case goes red.
func TestOnlyTheMeasuredPiReleaseIsTrimmed(t *testing.T) {
	t.Parallel()
	record := piFixture(t, "compacted-twice.session.jsonl")
	for _, release := range []string{"", "1.5.9", "1.6.1", piSupported() + "1"} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			member, _, mark := piPackRun(t, record, release, trimEverything)
			if !bytes.Equal(member, record) || mark != "" {
				t.Errorf("a session %q wrote was packed as %d of %d bytes, saying %q; want it whole", release,
					len(member), len(record), mark)
			}
		})
	}
}

// A PI SAVE SHORT OF ITS CHECK'S ROOM IS PACKED UNCHECKED, AND SAYS SO: the check
// needs once its session plus 96 MiB beside the working run, read before any Node
// starts, and the pack some 11 MiB, so only the check is left out. With the room, or
// one not read, the file is checked as before; one the box's Node could not read is
// packed too, and said in the same words. A pack on demand asks for no room.
//
// Mutation: refuse the save, check it all the same, leave the session out of the
// need, or say nothing, and a case goes red.
func TestAPiSaveShortOfItsChecksRoomIsPackedUnchecked(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "3f1c2a4e-5b00-4c00-8000-000000000001"
	record := piFixture(t, "compacted-twice.session.jsonl")
	need := len(record) + 96<<20
	short := fmt.Sprintf("the save's check needs about %d bytes of memory, and its box has %d", need, need-1)
	for name, c := range map[string]struct {
		room    string // what the box's memory reads
		node    int    // what its Node ends with
		checked bool
		said    string // why it was not checked
		code    int
	}{
		"just enough":                      {fmt.Sprintf("limit=%d\nheld=1000\n", need+1000), 0, true, "", 0},
		"one byte short":                   {fmt.Sprintf("limit=%d\nheld=1000\n", need+999), 0, false, short, 0},
		"one byte short, the file damaged": {fmt.Sprintf("limit=%d\nheld=1000\n", need+999), piDamaged, false, short, 0},
		"enough, the file damaged":         {fmt.Sprintf("limit=%d\nheld=1000\n", need+1000), piDamaged, true, "", packFailed},
		"enough, a node that cannot read":  {fmt.Sprintf("limit=%d\nheld=1000\n", need+1000), 9, true, "this box's node could not read it", 0},
		"a room not read":                  {"limit=max\n", 0, true, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, bin := Paths{Home: t.TempDir()}, t.TempDir()
			dest, ran := p.WorkDir()+"/kept.tar.gz", filepath.Join(bin, "ran")
			if err := errors.Join(os.MkdirAll(p.PiSessions(), 0o700), os.MkdirAll(p.WorkDir(), 0o700),
				os.WriteFile(p.PiSessionFile(id), record, 0o600)); err != nil {
				t.Fatal(err)
			}
			writeHostProgram(t, filepath.Join(bin, "node"),
				fmt.Appendf(nil, "#!/bin/sh\n: > %s\nexit %d\n", shellword.Quote(ran), c.node), 0o700)
			save, err := Pi{}.PackSave(p, sessionRecord{id: id}, p.SessionSaveStaging("t", "1"), dest)
			if err != nil {
				t.Fatal(err)
			}
			const read = "crewlet_memory 2> /dev/null |"
			if strings.Count(save, read) != 1 {
				t.Fatalf("a save reads its box's memory %d times, want once", strings.Count(save, read))
			}
			save = strings.Replace(save, read, "printf %s "+shellword.Quote(c.room)+" |", 1)
			out, errText, code := codexShell(t, p.Home, "PATH="+shellword.Quote(bin)+`:"$PATH"`+"\n"+save)
			_, checked := os.Stat(ran)
			_, packed := os.Stat(dest)
			if code != c.code || (checked == nil) != c.checked || (packed == nil) != (c.code == 0) {
				t.Errorf("the save ended %d, its session checked %v and packed %v, saying %q; want %d and checked %v", code,
					checked == nil, packed == nil, errText, c.code, c.checked)
			}
			want := c.said
			if want != "" {
				want = piSavedUnchecked + want
			}
			if got := packUnchecked(out); got != want {
				t.Errorf("the save says %q was not checked, want %q", got, want)
			}
		})
	}
	p := Paths{Home: "/home/user"}
	if strings.Contains(Pi{}.Pack(p, id, p.SessionPackStaging("1"), p.SessionPackHeld("1"), true), "crewlet_memory") {
		t.Error("a pack on demand is held to its box's room")
	}
}

// WHAT A SAVE'S PACK COULD NOT CHECK REACHES ITS ARCHIVE'S DESCRIPTION, whatever a
// login shell says before it, and never from the launch's own record, which says it
// of the session the run continued.
//
// Mutation: read the first line alone, or keep the record's own.
func TestASavesDescriptionSaysWhatItsPackCouldNotCheck(t *testing.T) {
	t.Parallel()
	const id = "3f1c2a4e-5b00-4c00-8000-000000000001"
	for name, c := range map[string]struct{ stdout, want string }{
		"unchecked": {"a login shell's words\n\n" + packUncheckedMark + piSavedUnchecked + "why\n", piSavedUnchecked + "why"},
		"checked":   {"a login shell's words\n", ""},
	} {
		box := sandbox.NewFakeSandbox("box-1")
		p := PathsFor(box)
		box.Put(p.SessionRecord(), "id "+id+"\ncontinued yes\nwhy \nunchecked the launch's own\nrelease "+piSupported()+"\n")
		var dest string
		box.ExecFunc = func(ctx context.Context, _ string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			dest = regexp.MustCompile(regexp.QuoteMeta(p.WorkDir()) + `/session-save\.[0-9a-f]+\.[0-9a-f-]{36}`).
				FindString(packedBy(ctx, t, box))
			box.Put(dest, "an archive")
			return sandbox.ExecResult{Stdout: c.stdout}, nil
		}
		save, err := NewPi().PackSave(t.Context(), box, "node:1", "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if save.Path == "" || save.Path != dest || save.Unchecked != c.want {
			t.Errorf("%s: the save at %q says %q was not checked, want %q at %q", name, save.Path, save.Unchecked, c.want, dest)
		}
	}
}

// EVERY PI PACK TRIMS AT THE TAKE'S BOUNDS, BY THE RELEASE THAT WROTE ITS
// SESSION: the run's end, a pack on demand (a stop's) and a save each run the
// one trim at [trimAt]; the run's end names the box's bare release, read as
// the engine reads a record's, and every pack made on demand the release its
// record names.
//
// Mutation: pack one path at other points or untrimmed, or leave a path's
// release unset, and a case goes red.
func TestEveryPiPackTrimsAtTheTakesBounds(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	save, err := Pi{}.PackSave(p, sessionRecord{id: piTrimSession}, p.SessionSaveStaging("t", "1"),
		p.SessionSave("t", "1"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ script, want string }{
		"end": {piCapture(p), trimRelVar + "=$n\n" +
			piPackAt(p, packAt{staged: p.SessionStaging(), dest: p.SessionCapture()}, trimAt())},
		"stop": {Pi{}.Pack(p, piTrimSession, p.SessionPackStaging("1"), p.SessionPackHeld("1"), true),
			piPackAt(p, packAt{staged: p.SessionPackStaging("1"), dest: p.SessionPackHeld("1"), working: true},
				trimAt())},
		"save": {save, piPackAt(p, packAt{staged: p.SessionSaveStaging("t", "1"), dest: p.SessionSave("t", "1"),
			working: true}, trimAt())},
	} {
		if !strings.Contains(c.script, c.want) || !strings.Contains(c.want, fmt.Sprint(trimPlainPoint)) {
			t.Errorf("the %s pack does not trim at the take's bounds by its release", name)
		}
	}
	for printed, want := range map[string]string{piSupported(): piSupported(), piSupported() + "-beta.1": "", "": ""} {
		out, _, code := codexShell(t, t.TempDir(), "v="+shellword.Quote(printed)+"\n"+piReleaseParse()+
			piCapture(Paths{Home: t.TempDir()})+`printf '%s' "$`+trimRelVar+`"`)
		if code != 0 || out != want || releaseOf(printed) != want {
			t.Errorf("%q: the run's end trims by %q (exit %d), want %q as the engine reads it", printed, out, code,
				want)
		}
	}
	box := sandbox.NewFakeSandbox("box-1")
	box.Put(PathsFor(box).SessionRecord(), "id "+piTrimSession+"\ncontinued yes\nwhy \nrelease "+piSupported()+"\n")
	box.ExecFunc = func(_ context.Context, _ string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{ExitCode: packNothing}, nil
	}
	if _, err := NewPi().PackSave(t.Context(), box, "node:1", piTrimSession); err != nil {
		t.Fatal(err)
	}
	if script, want := packedBy(t.Context(), t, box), trimRelVar+"="+shellword.Quote(piSupported())+"\n"; !strings.Contains(script, want) {
		t.Errorf("a save names no release off its record to trim by: %.400s", script)
	}
}
