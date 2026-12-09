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
	record, _ := os.ReadFile(filepath.Join(dir, grokCompacted+".jsonl"))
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
	rt := grokNodeRuntime(t)
	node := filepath.Join(rt, "build", "node", "bin", "node")
	from := Paths{Home: t.TempDir()}
	untar(t, grokFixture(t, "compacted.session.tgz"), from.GrokSessions())
	writeHere(t, from.GrokHelper())
	if err := os.WriteFile(from.GrokHelper(), grokHelperScript, 0o600); err != nil {
		t.Fatal(err)
	}
	at0 := packAt{staged: from.WorkDir() + "/staged", dest: from.WorkDir() + "/held"}
	script := "s=" + grokCompacted + " packed= " + trimRelVar + "=" + release + "\n" + grokNode(from) +
		grokPackAt(from, at0, at) + `[ -n "$packed" ] || exit 9`
	cmd := exec.Command("sh", "-c", script) //nolint:gosec // the test's own script
	cmd.Env = append(os.Environ(), "GROK_AGENT_HOST_RUNTIME_DIR="+rt)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the pack: %v %s", err, out)
	}
	list, err := exec.Command("tar", "-tzf", at0.dest).Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	archive, _ := os.ReadFile(at0.dest)
	untar(t, archive, dir)
	word, _ := os.ReadFile(trimMarkOf(at0.dest))
	return grokBlobs(t, node, filepath.Join(dir, grokCompacted, "session.sqlite")), strings.Fields(string(list)),
		string(word)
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
		"below the points":  {grokSupported(), trimAt},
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
			grokPackAt(p, packAt{staged: p.SessionStaging(), dest: p.SessionCapture()}, trimAt)},
		"stop": {Grok{}.Pack(p, grokCompacted, p.SessionPackStaging("1"), p.SessionPackHeld("1"), true),
			grokPackAt(p, packAt{staged: p.SessionPackStaging("1"), dest: p.SessionPackHeld("1")}, trimAt)},
		"save": {save, grokPackAt(p, packAt{staged: p.SessionSaveStaging("t", "1"), dest: p.SessionSave("t", "1")},
			trimAt)},
	} {
		if !strings.Contains(c.script, c.want) || !strings.Contains(c.want, fmt.Sprint(trimPlainPoint)) {
			t.Errorf("the %s pack does not trim at the take's bounds by its release", name)
		}
	}
}
