package executor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// grokCompacted is the session of compacted.session.tgz: two turns that
// called a tool, a compaction, and a turn after it, on 2.0.15.
const grokCompacted = "11111111-2222-4333-8444-00000000a010"

// Measured on that store with a walk of its own (a byte search for every
// blob's id in every blob the root reaches): it holds 59 blobs, its root
// reaches 28, and 6 of those are messages its conversation no longer lists.
const (
	grokCompactedBlobs = 59
	grokCompactedKept  = 22
)

// grokHelperRun runs the helper's command on node, its exit and its words.
func grokHelperRun(t *testing.T, node string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(node, append([]string{"--no-warnings", "grok_helper.mjs"}, args...)...) //nolint:gosec // the suite's own helper
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// grokBlobs is how many blobs the store at path holds, read with node's own
// SQLite, apart from the helper.
func grokBlobs(t *testing.T, node, path string) int {
	t.Helper()
	const script = `import { DatabaseSync } from 'node:sqlite'
const db = new DatabaseSync(process.argv[1], { readOnly: true })
process.stdout.write(String(db.prepare("select count(*) as n from cursorDiskKV where key like 'agentKv:blob:%'").get().n))`
	out, err := exec.Command(node, "--no-warnings", "--input-type=module", "-e", script, path).CombinedOutput() //nolint:gosec // the test's own script
	if err != nil {
		t.Fatalf("counting %s's blobs: %v %s", path, err, out)
	}
	n, err := strconv.Atoi(string(out))
	if err != nil {
		t.Fatalf("counting %s's blobs: %q", path, out)
	}
	return n
}

// THE HELPER CUTS A STORE TO WHAT A RESUME READS: of a real 2.0.15 session
// compacted with a turn after it, the cut keeps the blobs its root reaches
// but the messages its conversation no longer lists (the count an independent
// walk of the same store kept), so the cut exports the record the whole one
// does, and is smaller; a store with no manifest fails closed, untouched.
//
// Mutations, each red: keep every blob; keep only the root and its listed
// messages; drop a listed message; read a nested field's bytes as no message.
func TestTheGrokHelperCutsAStoreToWhatAResumeReads(t *testing.T) {
	t.Parallel()
	rt, dir := grokNodeRuntime(t), t.TempDir()
	node := filepath.Join(rt, "build", "node", "bin", "node")
	untar(t, grokFixture(t, "compacted.session.tgz"), dir)
	whole := filepath.Join(dir, grokCompacted, "session.sqlite")
	if code, out := grokHelperRun(t, node, "export", whole, dir+"/whole.jsonl"); code != 0 {
		t.Fatalf("export of the whole exit %d: %s", code, out)
	}
	record, _ := os.ReadFile(dir + "/whole.jsonl")
	if n := grokBlobs(t, node, whole); n != grokCompactedBlobs {
		t.Fatalf("the fixture holds %d blobs, want %d", n, grokCompactedBlobs)
	}
	cut := filepath.Join(dir, "cut.sqlite")
	if code, out := grokHelperRun(t, node, "snapshot", whole, cut); code != 0 {
		t.Fatalf("snapshot exit %d: %s", code, out)
	}
	if code, out := grokHelperRun(t, node, "cut", cut); code != 0 {
		t.Fatalf("cut exit %d: %s", code, out)
	}
	if n := grokBlobs(t, node, cut); n != grokCompactedKept {
		t.Errorf("the cut keeps %d blobs, want the %d a resume reads", n, grokCompactedKept)
	}
	if code, out := grokHelperRun(t, node, "export", cut, dir+"/cut.jsonl"); code != 0 {
		t.Fatalf("export of the cut exit %d: %s", code, out)
	}
	if got, _ := os.ReadFile(dir + "/cut.jsonl"); !bytes.Equal(got, record) || len(record) == 0 {
		t.Errorf("the cut exports\n%s\nwant the whole one's record\n%s", got, record)
	}
	wi, _ := os.Stat(whole)
	ci, _ := os.Stat(cut)
	if ci == nil || wi == nil || ci.Size() >= wi.Size() {
		t.Errorf("the cut is %v bytes of the whole's %v, want fewer", ci, wi)
	}
	bare := filepath.Join(dir, "bare.sqlite")
	if code, out := grokHelperRun(t, node, "snapshot", whole, bare); code != 0 {
		t.Fatalf("snapshot exit %d: %s", code, out)
	}
	const drop = `import { DatabaseSync } from 'node:sqlite'
new DatabaseSync(process.argv[1]).exec("delete from ItemTable")`
	if out, err := exec.Command(node, "--no-warnings", "--input-type=module", "-e", drop, bare).CombinedOutput(); err != nil { //nolint:gosec // the test's own script
		t.Fatalf("dropping the manifest: %v %s", err, out)
	}
	if code, _ := grokHelperRun(t, node, "cut", bare); code != 3 {
		t.Errorf("a store with no manifest was cut, exit %d, want 3", code)
	}
	if n := grokBlobs(t, node, bare); n != grokCompactedBlobs {
		t.Errorf("a refused cut left %d blobs of %d", n, grokCompactedBlobs)
	}
}

// grokTrimPack packs the compacted session in a home of its own, its release
// written as release, at the points at: the archive's store's blobs, the
// archive's members and the word beside it.
func grokTrimPack(t *testing.T, release string, at trimPoints) (blobs int, members []string, mark string) {
	t.Helper()
	dest, node := grokPackRun(t, release, at, "", nil)
	list, err := exec.Command("tar", "-tzf", dest).Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	archive, _ := os.ReadFile(dest)
	untar(t, archive, dir)
	word, _ := os.ReadFile(trimMarkOf(dest))
	return grokBlobs(t, node, filepath.Join(dir, grokCompacted, "session.sqlite")), strings.Fields(string(list)),
		string(word)
}

// grokPackRun packs the compacted session, the files beside written in its
// session's directory, in a home of its own, its release written as release,
// at the points at, pre run first: where the archive was left, and the node
// that reads its store.
func grokPackRun(t *testing.T, release string, at trimPoints, pre string, beside map[string][]byte) (dest,
	node string) {
	t.Helper()
	rt := grokNodeRuntime(t)
	from := Paths{Home: t.TempDir()}
	untar(t, grokFixture(t, "compacted.session.tgz"), from.GrokSessions())
	for name, body := range beside {
		if err := os.WriteFile(filepath.Join(from.GrokSessions(), grokCompacted, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeHere(t, from.GrokHelper())
	if err := os.WriteFile(from.GrokHelper(), grokHelperScript, 0o600); err != nil {
		t.Fatal(err)
	}
	at0 := packAt{staged: from.WorkDir() + "/staged", dest: from.WorkDir() + "/held"}
	script := pre + "s=" + grokCompacted + " packed= " + trimRelVar + "=" + release + "\n" + grokNode(from) +
		grokPackAt(from, at0, at) + `[ -n "$packed" ] || exit 9`
	cmd := exec.Command("sh", "-c", script) //nolint:gosec // the test's own script
	cmd.Env = append(os.Environ(), "GROK_AGENT_HOST_RUNTIME_DIR="+rt)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the pack: %v %s", err, out)
	}
	return at0.dest, filepath.Join(rt, "build", "node", "bin", "node")
}

// A TRIMMED GROK PACK CARRIES THE CUT STORE, SAID SO: past the point, on the
// measured release, the archive's store is the helper's cut, every member
// still in it, and the word beside the archive names its size and the
// members' bytes before and kept, as the take reads it ([Runner.trimOf]).
//
// Mutation: tar before the cut, cut the box's own store, or leave the word
// unsaid, and the test goes red.
func TestATrimmedGrokPackCarriesTheCutStore(t *testing.T) {
	t.Parallel()
	blobs, members, mark := grokTrimPack(t, grokSupported(), trimEverything)
	if blobs != grokCompactedKept {
		t.Errorf("the archive's store holds %d blobs, want the cut's %d", blobs, grokCompactedKept)
	}
	if len(members) == 0 || members[0] != grokCompacted+".jsonl" {
		t.Errorf("the archive lists %q, want the record first", members)
	}
	var size, before, kept int64
	if n, err := fmt.Sscanf(mark, "%d %d %d\n", &size, &before, &kept); n != 3 || err != nil || kept >= before ||
		kept <= 0 || size <= 0 {
		t.Errorf("the word beside the archive is %q, want its size and the bytes before and kept", mark)
	}
}

// A GROK PACK WHOSE CUT WAS NOT COUNTED IS WHOLE: where the members' bytes could
// not be read again after the cut, the archive holds the whole store and no word
// beside it says otherwise.
//
// Mutation, red: leave the cut in its place.
func TestAGrokPackWhoseCutWasNotCountedIsWhole(t *testing.T) {
	t.Parallel()
	calls := shellword.Quote(filepath.Join(t.TempDir(), "calls"))
	// The members are counted past the point, before the cut and after it.
	dest, node := grokPackRun(t, grokSupported(), trimEverything, `xargs() { printf . >> `+calls+
		`; [ "$(cat `+calls+`)" = . ] || [ "$(cat `+calls+`)" = .. ] || return 1; command xargs "$@"; }
`, nil)
	archive, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	untar(t, archive, dir)
	if n := grokBlobs(t, node, filepath.Join(dir, grokCompacted, "session.sqlite")); n != grokCompactedBlobs {
		t.Errorf("the archive's store holds %d blobs, want the whole one's %d", n, grokCompactedBlobs)
	}
	if word, err := os.ReadFile(trimMarkOf(dest)); !errors.Is(err, os.ErrNotExist) && len(word) > 0 {
		t.Errorf("the word beside the archive is %q, want none", word)
	}
	if made, _ := os.ReadFile(strings.Trim(calls, "'")); len(made) < 3 {
		t.Fatalf("the premise: the pack counted its members %d times, want one after the cut", len(made))
	}
}

// A GROK PACK BELOW THE POINTS OR ON ANOTHER RELEASE IS WHOLE: a store below
// both points, or one another release wrote, or one whose writer the pack was
// not told, is packed whole, with no word beside it.
//
// Mutation: drop the release's check or the plain point's, and a case goes red.
func TestAGrokPackBelowThePointsOrOnAnotherReleaseIsWhole(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		release string
		at      trimPoints
	}{
		"below the points":  {grokSupported(), trimAt()},
		"another release":   {"2.0.16", trimEverything},
		"an unread release": {"", trimEverything},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			blobs, _, mark := grokTrimPack(t, c.release, c.at)
			if blobs != grokCompactedBlobs || mark != "" {
				t.Errorf("the archive's store holds %d blobs, saying %q; want all %d, unsaid", blobs, mark,
					grokCompactedBlobs)
			}
		})
	}
}

// A GROK PACK PAST THE PACKED POINT ALONE IS TRIMMED: a store below the plain
// point whose archive is past the packed one is cut and tarred again.
//
// Mutation: drop the packed point's check, and the test goes red.
func TestAGrokPackPastThePackedPointIsTrimmed(t *testing.T) {
	t.Parallel()
	blobs, _, mark := grokTrimPack(t, grokSupported(), trimPoints{plain: 1 << 40, packed: 1})
	if blobs != grokCompactedKept || mark == "" {
		t.Errorf("the archive's store holds %d blobs, saying %q; want the cut's %d, said", blobs, mark,
			grokCompactedKept)
	}
}

// A GROK PACK KEEPS THE ARCHIVE IT CUT WHERE ITS TEXT PROVABLY FITS: past
// the packed point, a session whose payload, in a file beside its store, the
// box counts keeps the archive it cut beside the trimmed one, the store whole
// in it, its word naming the trimmed one and `whole`; and none, its word
// saying why, where its text is past the room or the cut was at the
// plaintext point. Under every awk a box may carry.
//
// Mutation: count nothing of the staged members, leave the archive it cut
// in place for the cut's tar, or keep it past a plaintext cut, and a case
// goes red.
func TestAGrokPackKeepsTheArchiveItCutWhereItsTextFits(t *testing.T) {
	t.Parallel()
	beside := map[string][]byte{"read.json": []byte(`{"type":"read","data":"` + mediaPayload(67, 4<<20) + `"}`)}
	cases := map[string]struct {
		at   trimPoints
		want sandbox.WholeOutcome
	}{
		"its payload counted, its text within the room": {trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40,
			room: 2 << 20}, sandbox.WholeKept},
		"its text past the room": {trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 64 << 10},
			sandbox.WholeText},
		"cut at the plaintext point": {trimPoints{plain: 1, packed: 1, kept: 1 << 40, room: 2 << 20},
			sandbox.WholePlain},
	}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pre := "PATH=" + shellword.Quote(awk.dir) + `:"$PATH"` + "\n"
				dest, node := grokPackRun(t, grokSupported(), c.at, pre, beside)
				trimmed, word := codexFile(t, dest), codexFile(t, wholeWordOf(dest))
				var sum cksum
				_, _ = sum.Write(trimmed)
				if said := sum.String() + " " + string(c.want) + "\n"; string(word) != said {
					t.Errorf("the pack's word is %q, want %q", word, said)
				}
				whole, err := os.ReadFile(wholeArchiveOf(dest))
				switch {
				case c.want != sandbox.WholeKept && !errors.Is(err, os.ErrNotExist):
					t.Errorf("a whole archive is kept beside it (%v)", err)
				case c.want == sandbox.WholeKept:
					dir := t.TempDir()
					untar(t, whole, dir)
					store := filepath.Join(dir, grokCompacted, "session.sqlite")
					if n := grokBlobs(t, node, store); n != grokCompactedBlobs {
						t.Errorf("the whole archive's store holds %d blobs, want all %d", n, grokCompactedBlobs)
					}
					got, _ := os.ReadFile(filepath.Join(dir, grokCompacted, "read.json"))
					if !bytes.Equal(got, beside["read.json"]) {
						t.Error("the whole archive does not hold the payload's file as it was")
					}
				}
			})
		}
	})
}

// EVERY GROK PACK TRIMS AT THE TAKE'S BOUNDS, BY THE RELEASE THAT WROTE ITS
// SESSION: the run's end, a pack on demand (a stop's) and a save each run the
// one trim at [trimAt]; the run's end names the box's bare release, and every
// pack made on demand the release its record names ([Runner.packNow]).
//
// Mutation: pack one path at other points, or leave the run's end's release
// unset, and a case goes red.
func TestEveryGrokPackTrimsAtTheTakesBounds(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	save, err := Grok{}.PackSave(p, sessionRecord{id: grokCompacted}, p.SessionSaveStaging("t", "1"),
		p.SessionSave("t", "1"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ script, want string }{
		"end": {grokCapture(p), bareReleaseShell(trimRelVar) +
			grokPackAt(p, packAt{staged: p.SessionStaging(), dest: p.SessionCapture()}, trimAt())},
		"stop": {Grok{}.Pack(p, grokCompacted, p.SessionPackStaging("1"), p.SessionPackHeld("1"), true),
			grokPackAt(p, packAt{staged: p.SessionPackStaging("1"), dest: p.SessionPackHeld("1")}, trimAt())},
		"save": {save, grokPackAt(p, packAt{staged: p.SessionSaveStaging("t", "1"), dest: p.SessionSave("t", "1")},
			trimAt())},
	} {
		if !strings.Contains(c.script, c.want) || !strings.Contains(c.want, fmt.Sprint(trimPlainPoint)) {
			t.Errorf("the %s pack does not trim at the take's bounds by its release", name)
		}
	}
}
