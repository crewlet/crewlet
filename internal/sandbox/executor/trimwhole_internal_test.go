package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// boxAwk is one awk a box's image may run a pack's media count under, held as
// `awk` in a directory of its own, which [boxAwk.with] puts first on PATH.
type boxAwk struct{ name, dir string }

// boxAwkNames is every awk a box's image may carry, each a prerequisite of
// the suite (ci.yml's "install every awk and shell a box may run"): mawk
// (Debian, Ubuntu), gawk (Fedora, RHEL, Arch), busybox's (Alpine) and BWK's
// (macOS, a `direct` box).
var boxAwkNames = []string{"mawk", "gawk", "busybox", "original-awk"}

// boxAwkOn is the awk name found on PATH ([prereqtest.OnPath]), as `awk` in a
// directory of its own: a busybox named so runs its awk.
func boxAwkOn(t *testing.T, name string) boxAwk {
	t.Helper()
	path := prereqtest.OnPath(t, name, "a box's pack counts its session's media under it",
		"install "+name+", as ci.yml does")
	dir := t.TempDir()
	if err := os.Symlink(path, filepath.Join(dir, "awk")); err != nil {
		t.Fatal(err)
	}
	return boxAwk{name: name, dir: dir}
}

// forEachBoxAwk runs test under every awk in [boxAwkNames], in parallel.
func forEachBoxAwk(t *testing.T, test func(t *testing.T, awk boxAwk)) {
	t.Helper()
	for _, name := range boxAwkNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, boxAwkOn(t, name))
		})
	}
}

// with is script run with a's awk first on PATH.
func (a boxAwk) with(script string) string {
	return "PATH=" + shellword.Quote(a.dir) + `:"$PATH" && ` + script
}

// trimWholeRun packs record as [trimTarRun] does, its media counted under awk,
// with what the pack keeps of the archive it cut ([wholeKept]): the trimmed
// archive, the whole one beside it (nil for none) and the pack's word on it
// ("" for none). pre is shell run first, a stand-in for what the box lacks.
func trimWholeRun(t *testing.T, awk boxAwk, record []byte, at trimPoints, pre string) (trimmed, whole []byte,
	word string) {
	t.Helper()
	home := t.TempDir()
	paths := Paths{Home: home}
	if err := os.MkdirAll(filepath.Join(home, filepath.Dir(trimTarBeside)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{trimTarMember: record, trimTarBeside: []byte(trimTarBesideBody)} {
		if err := os.WriteFile(filepath.Join(home, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	q := shellword.Quote
	staged, dest := filepath.Join(home, "staged"), filepath.Join(home, "capture.tar.gz")
	tar := `tar -czf ` + q(staged+"/capture") + ` -C ` + q(home) + ` "$@"`
	script := pre + "\n" + trimRelVar + "=9.9.9\ns=sess-1\n" + `set -- ` + trimTarMember + ` ` +
		filepath.Dir(trimTarBeside) + "\n" + `rm -rf ` + q(staged) + ` && mkdir -p ` + q(staged) + ` && ` +
		trimTar(trimLastLine{}, at, q(home), trimTarMember, staged, tar) + ` && ` + packUnmark(dest) +
		` && mv -f ` + q(staged+"/capture") + ` ` + q(dest) + ` && ` + trimMarked(dest) + "; " +
		wholeKept(paths, "s", staged, dest)
	if _, errText, code := codexShell(t, home, awk.with(script)); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	trimmed = codexFile(t, dest)
	whole, err := os.ReadFile(wholeArchiveOf(dest))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	said, err := os.ReadFile(wholeWordOf(dest))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(whole) > 0 {
		digests, _ := os.ReadFile(paths.SessionDigests())
		var sum cksum
		_, _ = sum.Write(whole)
		if !strings.Contains(string(digests), "sess-1 "+sum.String()) {
			t.Errorf("the whole archive's digest is not recorded: %q", digests)
		}
	}
	return trimmed, whole, string(said)
}

// A TRIMMER'S PACK KEEPS THE ARCHIVE IT CUT WHERE ITS TEXT PROVABLY FITS: past
// the packed point, a record whose payloads the box counts keeps the archive
// it cut beside the trimmed one, its digest recorded and its word naming the
// trimmed one by its cksum and `whole`; and none, its word saying why, where
// the text the box cannot count as media is past the room, the archive past
// the kept bound, the cut at the plaintext point, or the box's count failed.
// What it counts and cuts is what its tar packed, never a payload its harness
// wrote after.
//
// Mutation: keep the archive whatever its text, read the bound by the
// archive's size alone, keep it past a plaintext cut, take a failed count as
// zero, or count or cut the live record, and a case goes red.
func TestATrimmersPackKeepsTheArchiveItCutWhereItsTextFits(t *testing.T) {
	t.Parallel()
	payload := mediaPayload(61, mediaMinBytes+64)
	media := []byte(`{"type":"read","data":"` + payload + `"}` + "\n" + `{"n":2}` + "\n")
	text := []byte(`{"text":"` + strings.Repeat("words ", 4<<10) + `"}` + "\n" + `{"n":2}` + "\n")
	roomy := trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 64 << 10}
	// A HARNESS STILL WRITING appends a payload once tar has packed its
	// record: 2 MiB of text is past the room, and less the payload within it.
	late := filepath.Join(t.TempDir(), "late.jsonl")
	if err := os.WriteFile(late, media[:len(media)-len(`{"n":2}`+"\n")], 0o600); err != nil {
		t.Fatal(err)
	}
	afterTar := `tar() { command tar "$@" || return; [ -n "$tl" ] || { tl=1; cat ` + shellword.Quote(late) + ` >> ` +
		trimTarMember + `; }; }`
	long := []byte(`{"text":"` + strings.Repeat("words ", 2<<20/6) + `"}` + "\n" + `{"n":2}` + "\n")
	cases := map[string]struct {
		record []byte
		at     trimPoints
		pre    string
		want   sandbox.WholeOutcome
	}{
		"its payload counted, its text within the room": {media, roomy, "", sandbox.WholeKept},
		"its text past the room":                        {text, roomy, "", sandbox.WholeText},
		"past the kept bound": {media, trimPoints{plain: 1 << 40, packed: 1, kept: 1024, room: 64 << 10}, "",
			sandbox.WholeSize},
		"cut at the plaintext point": {media, trimPoints{plain: 1, packed: 1, kept: 1 << 40, room: 64 << 10}, "",
			sandbox.WholePlain},
		"its count failed": {media, roomy, `awk() { return 2; }`, sandbox.WholeCounter},
		"a payload written after its tar": {long, trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 7 << 20},
			afterTar, sandbox.WholeText},
	}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				trimWholeCase(t, awk, c.record, c.at, c.pre, c.want)
			})
		}
	})
}

// trimWholeCase is one case of
// [TestATrimmersPackKeepsTheArchiveItCutWhereItsTextFits]: record packed under
// awk past at, pre run first, its pack's word want.
func trimWholeCase(t *testing.T, awk boxAwk, record []byte, at trimPoints, pre string, want sandbox.WholeOutcome) {
	t.Helper()
	trimmed, whole, word := trimWholeRun(t, awk, record, at, pre)
	var sum cksum
	_, _ = sum.Write(trimmed)
	if said := sum.String() + " " + string(want) + "\n"; word != said {
		t.Errorf("the pack's word is %q, want %q", word, said)
	}
	if got := codexMembers(t, trimmed)[trimTarMember]; got != `{"n":2}`+"\n" {
		t.Errorf("the trimmed archive holds %.60q, want the record cut", got)
	}
	switch {
	case want == sandbox.WholeKept && !bytes.Equal([]byte(codexMembers(t, whole)[trimTarMember]), record):
		t.Error("the whole archive beside it does not hold the record as it was")
	case want != sandbox.WholeKept && whole != nil:
		t.Error("a whole archive is kept beside it")
	}
}

// THE BOX'S COUNT OF A SESSION'S MEDIA: every complete string token whose bytes
// are a payload as the take classes one ([mediaRun]), a data URI's included,
// whatever key it is under, and nothing a take keeps inline: a key, a token
// escaped, of two alphabets, padded amiss, of a length no encoding writes,
// under the mebibyte, behind a head the class refuses, one a line ends inside,
// nor any in a file the take does not read as JSON; at most its first
// [keptApartFloor]. Under every awk a box may carry ([boxAwks]), a line of
// 55 MB included.
//
// Mutation: count a key, a torn token, a token of a file not read as JSON, one
// the class refuses (behind a head of any name among them), or past the floor,
// and a case goes red.
func TestTheBoxCountsOnlyWhatATakeKeepsApart(t *testing.T) {
	t.Parallel()
	count := func(t *testing.T, awk boxAwk, dir, files string) string {
		t.Helper()
		out, errText, code := codexShell(t, dir, awk.with(mediaLowIn("", files)))
		if code != 0 {
			t.Fatalf("the count exited %d: %s", code, errText)
		}
		return strings.TrimSpace(out)
	}
	p := mediaPayload(62, mediaMinBytes+16)
	escaped := strings.Replace(p, "/", `\/`, 1)
	escapedTwice := strings.Replace(p, "/", `\/`, 2)
	n := int64(len(p))
	url := strings.NewReplacer("+", "-", "/", "_").Replace(p)
	part := strings.Repeat("x", mediaHeadPartMax)
	cases := map[string]struct {
		file, body string
		want       int64
	}{
		"a value":                   {"s.jsonl", `{"data":"` + p + `"}` + "\n", n},
		"a data URI":                {"e.json", `{"url":"data:image/png;base64,` + p + `"}`, n},
		"the longest head":          {"e.json", `{"url":"data:` + part + "/" + part + ";base64," + p + `"}`, n},
		"a head past its part":      {"e.json", `{"url":"data:` + part + "x/png;base64," + p + `"}`, 0},
		"a head with a parameter":   {"e.json", `{"url":"data:image/png;charset=x;base64,` + p + `"}`, 0},
		"a type no name spells":     {"e.json", `{"url":"data:ima@ge/png;base64,` + p + `"}`, 0},
		"a subtype no name spells":  {"e.json", `{"url":"data:image/p@ng;base64,` + p + `"}`, 0},
		"a type opening on a sign":  {"e.json", `{"url":"data:+image/png;base64,` + p + `"}`, 0},
		"twice":                     {"s.jsonl", `{"a":"` + p + `","b":"` + p + `"}` + "\n", 2 * n},
		"a key":                     {"s.jsonl", `{"` + p + `":1}` + "\n", 0},
		"a key, a break before ':'": {"e.json", "{\"" + p + "\"\n\t: 1}", 0},
		"a credential's value":      {"s.jsonl", `{"api_key": "` + p + `"}` + "\n", n},
		"after a key's armour":      {"s.jsonl", `{"k":"-----BEGIN PRIVATE KEY-----","data":"` + p + `"}` + "\n", n},
		"an invalid line":           {"s.jsonl", `{"n":NaN,"data":"` + p + `" "x":1` + "\n", n},
		"the URL alphabet":          {"s.jsonl", `{"data":"` + url + `"}` + "\n", n},
		"two alphabets":             {"s.jsonl", `{"data":"-` + p[1:] + `"}` + "\n", 0},
		"padded":                    {"s.jsonl", `{"data":"` + p[:len(p)-2] + `=="}` + "\n", n},
		"padded short of four":      {"s.jsonl", `{"data":"` + p[:len(p)-3] + `=="}` + "\n", 0},
		"a pad inside":              {"s.jsonl", `{"data":"` + p[:8] + "=" + p[9:] + `"}` + "\n", 0},
		"three pads":                {"s.jsonl", `{"data":"` + p[:len(p)-3] + `==="}` + "\n", 0},
		"one past four":             {"s.jsonl", `{"data":"` + p + `A"}` + "\n", 0},
		"an escaped one":            {"s.jsonl", `{"data":"` + escaped + `"}` + "\n", 0},
		"two escaped ones":          {"s.jsonl", `{"data":"` + escapedTwice + `"}` + "\n", 0},
		"under the mebibyte":        {"s.jsonl", `{"data":"` + p[:mediaMinBytes-4] + `"}` + "\n", 0},
		"a line ending in it":       {"s.jsonl", `{"data":"` + p + "\n" + `{"n":1}` + "\n", 0},
		"after a torn line":         {"s.jsonl", `{"a":"x` + "\n" + `{"data":"` + p + `"}` + "\n", n},
		"a document's break":        {"e.json", "{\"a\":\"x\ny\",\"data\":\"" + p + "\"}", n},
		"the file ending in it":     {"s.jsonl", `{"data":"` + p, 0},
		"not read as JSON":          {"s.log", `{"data":"` + p + `"}` + "\n", 0},
	}
	var floor strings.Builder
	for range keptApartFloor + 1 {
		floor.WriteString(`{"data":"` + p + `"}` + "\n")
	}
	cases["past the floor"] = struct {
		file, body string
		want       int64
	}{"s.jsonl", floor.String(), keptApartFloor * n}
	long := mediaPayload(63, 55_000_000)
	cases["a line of 55 MB"] = struct {
		file, body string
		want       int64
	}{"s.jsonl", `{"type":"read","data":"` + long + `","n":[` + strings.Repeat(`"x",`, 1000) + `"y"]}` + "\n",
		int64(len(long))}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for name, c := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.body), 0o600); err != nil {
					t.Fatal(err)
				}
				if got := count(t, awk, dir, shellword.Quote(c.file)); got != strconv.FormatInt(c.want, 10) {
					t.Errorf("the box counts %q, want %d", got, c.want)
				}
			})
		}
	})
}

// boxAndTake is the box's count of files' media under each awk a box may run
// it under ([boxAwkNames]) and the inline text a take keeping media apart keeps
// of them, packed as a box packs them, scrubbed by s: the plaintext of the
// archive, each awk's count, and the inline text's bytes.
func boxAndTake(t *testing.T, files map[string]string, s scrubber) (plain int64, counted map[string]int64,
	inline []byte) {
	t.Helper()
	dir := t.TempDir()
	var names []string
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, shellword.Quote(name))
	}
	counted = make(map[string]int64, len(boxAwkNames))
	for _, name := range boxAwkNames {
		out, errText, code := codexShell(t, dir, boxAwkOn(t, name).with(mediaLowIn("", strings.Join(names, " "))))
		if code != 0 {
			t.Fatalf("the count under %s exited %d: %s", name, code, errText)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if err != nil {
			t.Fatalf("the count under %s printed %q", name, out)
		}
		counted[name] = n
	}
	archive := tarOf(t, files)
	whole, body := mediaTake(t, archiveTar, archive, s, executorkeep.SessionMaxBytes)
	_, _, apart := keptApart(t, body)
	for _, member := range gzipMembers(t, whole) {
		digest := sha256.Sum256(member)
		if _, ok := apart[hex.EncodeToString(digest[:])]; !ok {
			inline = append(inline, mediaPlain(t, member)...)
		}
	}
	return plainOf(t, archive), counted, inline
}

// THE BOX COUNTS NO TOKEN A TAKE KEEPS INLINE, in units that parse: each token
// it counts is kept apart by the take, or written as a marker in its place (a
// value under a credential's key, at any depth, a password's), never left in
// the inline text, so the text the take keeps inline is within the box's
// estimate, the scrub's growth of what the count leaves plus a marker for each
// counted token. A key the box passes over stays inline, a value holding a
// configured secret is kept apart without it, and an armour or a configured
// value beside a payload changes neither. Under every awk a box may carry.
//
// Mutation: count a key, or a token of a unit's name, and a case goes red.
func TestTheBoxCountsNoTokenATakeKeepsInline(t *testing.T) {
	t.Parallel()
	const planted = "PlantedTokenValue0123456789abcde"
	p := mediaPayload(71, mediaMinBytes+64)
	q := p[:len(p)/2] + planted + p[len(p)/2+len(planted):]
	n := int64(len(p))
	line := func(rest string) string { return `{"type":"user","sessionId":"s",` + rest + "}\n" }
	g := scrubGrowth()
	for name, c := range map[string]struct {
		body  string
		count int64
	}{
		"a value":                    {line(`"data":"` + p + `"`), n},
		"a data URI":                 {line(`"url":"data:image/png;base64,` + p + `"`), n},
		"a credential's value":       {line(`"api_key":"` + p + `"`), n},
		"a password's value":         {line(`"password":"` + p + `"`), n},
		"under a credential, nested": {line(`"auth":{"x":[{"y":"` + p + `"}]}`), n},
		"a key":                      {line(`"` + p + `":1`), 0},
		"a value holding a secret":   {line(`"data":"` + q + `"`), n},
		"beside an armour":           {line(`"k":"-----BEGIN PRIVATE KEY-----","data":"` + p + `"`), n},
		"beside a secret":            {line(`"data":"` + p + `","k":"` + planted + `"`), n},
		"twice":                      {line(`"a":"` + p + `","api_key":"` + p + `"`), 2 * n},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"projects/p/s.jsonl": c.body}
			plain, counts, inline := boxAndTake(t, files, newScrubber([]string{planted}))
			if bytes.Contains(inline, []byte(planted)) {
				t.Errorf("the take keeps the configured value inline")
			}
			for awk, counted := range counts {
				if counted != c.count {
					t.Errorf("the box counts %d bytes under %s, want %d", counted, awk, c.count)
				}
				if counted > 0 && bytes.Contains(inline, []byte(p[:64])) {
					t.Errorf("the take keeps inline a token the box counts under %s", awk)
				}
				if est := (plain-counted)*g.num + wholeMarkerRoom()*g.den; int64(len(inline))*g.den > est {
					t.Errorf("the take keeps %d bytes inline, past the box's estimate under %s %d/%d", len(inline),
						awk, est, g.den)
				}
			}
		})
	}
}

// A COUNTED TOKEN'S MARKERS ARE WITHIN THE ROOM: a token the box counts as
// media that the take does not keep apart whole leaves at most two markers in
// the inline text, its own and one a match decided before it ends inside it.
// The room reserves two of the longest for each token the box counts, at most
// [keptApartFloor], the count the awk stops at, so every marker a scrub
// writes (the shape rules', a configured value's, a credential's, a cut run's)
// is within it.
//
// Mutation: reserve one marker a token, or for the executor's markers alone,
// leave the reserve out of the room, or let the awk count past the floor.
func TestEveryMarkerForACountedTokenIsWithinTheRoom(t *testing.T) {
	t.Parallel()
	if redact.LongestMarker() <= max(len(scrubMarker), len(credentialMarker)) {
		t.Fatalf("the premise: a rule's marker (%d bytes) is longer than the executor's own", redact.LongestMarker())
	}
	for name, n := range map[string]int{"the redaction's longest": redact.LongestMarker(),
		"a configured value's": len(scrubMarker), "a credential's": len(credentialMarker),
		"a cut run's": len(undecidedMarker)} {
		if 2*keptApartFloor*int64(n) > wholeMarkerRoom() {
			t.Errorf("%d tokens each written as two of %s marker take %d bytes, past the room's %d",
				keptApartFloor, name, 2*keptApartFloor*int64(n), wholeMarkerRoom())
		}
	}
	base := int64(executorkeep.SpoolMembersMostBytes + 2*executorkeep.MediaMaxCount*executorkeep.GzipMemberBytes)
	if executorkeep.GzipMostBytes(wholeTextRoom())+base+wholeMarkerRoom() > executorkeep.SessionMaxBytes {
		t.Errorf("the text room %d leaves no %d bytes for the counted tokens' markers", wholeTextRoom(),
			wholeMarkerRoom())
	}
	if !strings.Contains(mediaLowAwk(), "seen >= "+strconv.FormatInt(keptApartFloor, 10)+" ") {
		t.Errorf("the awk stops counting elsewhere than at the floor %d the room reserves for", keptApartFloor)
	}
	if keptApartFloor < 1 || keptApartFloor > 19 {
		t.Errorf("the box counts at most %d tokens, want the pace floor, 19 at most", keptApartFloor)
	}
}

// THE SCRUB'S GROWTH BOUNDS EVERY WAY IT WRITES MORE THAN IT READ: the shape
// rules' (redact.GrowthBound), a configured value's marker over the shortest
// value taken, a credential's marker for the shortest member, and a byte the
// rewrite writes as U+FFFD; and the box reaches it exactly, as integers.
//
// Mutation: leave any of them out, or bound it short, and the case goes red.
func TestTheScrubsGrowthBoundsEveryWayItWritesMore(t *testing.T) {
	t.Parallel()
	g := scrubGrowth()
	at := func(out, in int64) bool { return out*g.den <= g.num*in }
	num, den := redact.GrowthBound()
	if !at(int64(num), int64(den)) || !at(int64(len(scrubMarker)), minScrubBytes) ||
		!at(int64(len(`"key":"`+credentialMarker+`"`)), int64(len(`"key":`))+1) || !at(3, 1) {
		t.Errorf("the scrub's growth %d/%d is short of a way it writes more", g.num, g.den)
	}
	if got := redact.Secrets("pwd=x"); int64(len(got))*g.den > g.num*5 {
		t.Errorf("a password's shortest redaction %q grows past %d/%d", got, g.num, g.den)
	}
	if wholeTextRoom() <= 0 || executorkeep.GzipMostBytes(wholeTextRoom()) >= executorkeep.SessionMaxBytes {
		t.Errorf("the text room %d is no room within the text bound", wholeTextRoom())
	}
}

// THE BOX HOLDS A SESSION'S TEXT TO THE GROWTH EXACTLY: its check is
// (plain − counted) × num ≤ room × den, as plain − counted ≤ ⌊room × den /
// num⌋ ([wholeTextFits]), so a text whose growth fills the room to the byte is
// kept whole and one byte less of room is not, at every count the box may give.
//
// Mutation: hand the box the room rounded, or the text that fits it rounded
// up, and a case goes red.
func TestTheBoxHoldsTheTextToTheGrowthExactly(t *testing.T) {
	t.Parallel()
	g := scrubGrowth()
	dir, plain := t.TempDir(), 10*g.den
	for _, counted := range []int64{0, 3 * g.den} {
		text := plain - counted
		for _, room := range []int64{text * g.num / g.den, text*g.num/g.den - 1} {
			at := trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: room}
			script := "head -c " + strconv.FormatInt(plain, 10) + " /dev/zero | gzip > a.gz && " +
				wholeCheck(at, "a.gz", "echo "+strconv.FormatInt(counted, 10)) + ` && echo "$twk/$twy"`
			out, errText, code := codexShell(t, dir, script)
			want := "1/"
			if text*g.num > room*g.den {
				want = "/" + string(sandbox.WholeText)
			}
			if code != 0 || strings.TrimSpace(out) != want {
				t.Errorf("%d bytes of text, %d counted, in a room of %d at %d/%d: the box says %q (%d, %s), "+
					"want %q", plain, counted, room, g.num, g.den, out, code, errText, want)
			}
		}
	}
}

// THE BOX'S TEXT CHECK HOLDS IN A SHELL OF 32-BIT INTEGERS: it multiplies
// nothing, and every number it computes at the pack's own bounds ([trimAt]) is
// under 2³¹, so mksh never wraps a text past the room into it; and a text past
// the room is so at any size, one whose product passes a 64-bit shell's
// integers (5·10¹⁷ bytes) or whose size does (10²⁰), never wrapped into the
// room nor read as a count that failed.
//
// Mutation: compare (plain − counted) × num with room × den in the shell, or
// read a plaintext of any digits, and a case goes red.
func TestTheBoxsTextCheckHoldsInAShellOf32BitIntegers(t *testing.T) {
	t.Parallel()
	check := wholeCheck(trimAt(), "a.gz", "echo 0")
	for _, arith := range regexp.MustCompile(`\$\(\((.*?)\)\)`).FindAllStringSubmatch(check, -1) {
		if strings.Contains(arith[1], "*") {
			t.Errorf("the box's check multiplies in its shell: $((%s))", arith[1])
		}
	}
	// Every number it is handed, and so every plaintext it reads (no more
	// digits than its bound's), every count and every difference.
	for _, n := range regexp.MustCompile(`[0-9]+`).FindAllString(check, -1) {
		if v, err := strconv.ParseInt(n, 10, 64); err != nil || v >= 1<<31 {
			t.Errorf("the box's check at the pack's bounds is handed %s, past what 2³¹ holds", n)
		}
	}
	at := trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 64 << 10}
	for _, plain := range []string{"500000000000000000", "100000000000000000000"} {
		t.Run(plain, func(t *testing.T) {
			t.Parallel()
			// gzip's plaintext as wc counts it piped, of any size: the archive is small.
			wc := `wc() { if [ -p /dev/stdin ]; then cat > /dev/null; echo ` + plain + `; else command wc "$@"; fi; }`
			script := wc + "\nhead -c 100 /dev/zero | gzip > a.gz && " + wholeCheck(at, "a.gz", "echo 0") +
				` && echo "$twk/$twy"`
			out, errText, code := codexShell(t, t.TempDir(), script)
			if want := "/" + string(sandbox.WholeText); code != 0 || strings.TrimSpace(out) != want {
				t.Errorf("%s bytes of text in a room of %d: the box says %q (%d, %s), want %q", plain, at.room, out,
					code, errText, want)
			}
		})
	}
}

// A TAKE AT THE KEPT BOUND READS THE WHOLE ARCHIVE A PACK KEPT, AND NO OTHER
// TAKE DOES: a Codex pack past the packed point keeps the archive it cut, and
// a take at the kept bound reads it, untrimmed, in the trimmed one's place; a
// take at the text bound reads the trimmed one, said so (`bound`); and beside
// a word naming another trimmed archive, as an older pack's leaves one when a
// newer archive replaced its own, the take reads the trimmed one (`unsaid`).
//
// Mutation: read the whole archive at the text bound, or without holding its
// word to the trimmed archive by its cksum, and a case goes red.
func TestATakeAtTheKeptBoundReadsTheWholeArchiveAPackKept(t *testing.T) {
	t.Parallel()
	pack := packedWhole(t)
	trimmed, kept, word, sum := pack.trimmed, pack.kept, pack.word, pack.sum
	stale := "1 " + strconv.Itoa(len(trimmed)) + " " + string(sandbox.WholeKept) + "\n"
	boxed := pack.boxed
	for name, c := range map[string]struct {
		word      string
		maxBytes  int64
		wantWhole bool
		want      sandbox.WholeOutcome
	}{
		"at the kept bound":                {word, executorkeep.SessionKeptMaxBytes, true, ""},
		"at the text bound":                {word, executorkeep.SessionMaxBytes, false, sandbox.WholeBound},
		"beside a word of another archive": {stale, executorkeep.SessionKeptMaxBytes, false, sandbox.WholeUnsaid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := boxed(c.word)
			paths := PathsFor(box)
			taken, err := NewCodex().TakeSession(t.Context(), box, sandbox.SessionTake{Spool: unboundSpool(t.TempDir()),
				MaxBytes: c.maxBytes, Session: codexThread})
			if err != nil || taken.Body == nil {
				t.Fatalf("the take: %+v, %v", taken, err)
			}
			_, _ = io.Copy(io.Discard, taken.Body)
			_ = taken.Body.Close()
			read := taken.Archive.Path == wholeArchiveOf(paths.SessionCapture())
			if read != c.wantWhole || (read && (taken.Archive.Size != int64(len(kept)) || taken.Archive.Trim.Trimmed())) {
				t.Errorf("the take read %s (%d bytes, %+v), want the whole archive: %v", taken.Archive.Path,
					taken.Archive.Size, taken.Archive.Trim, c.wantWhole)
			}
			if !c.wantWhole && taken.Archive.Trim.Whole != c.want {
				t.Errorf("the trimmed archive says %q of the whole one, want %q", taken.Archive.Trim.Whole, c.want)
			}
		})
	}
	// AS IT WAS SIZED: an archive moved over the whole one once the take has
	// sized it is never what the take reads.
	t.Run("moved over once sized", func(t *testing.T) {
		t.Parallel()
		box := boxed(word)
		path := wholeArchiveOf(PathsFor(box).SessionCapture())
		moved := &movedOverOnceSized{FakeSandbox: box, path: path, over: bytes.Repeat([]byte("x"), 2*len(kept))}
		taken, err := NewCodex().TakeSession(t.Context(), moved, sandbox.SessionTake{Spool: unboundSpool(t.TempDir()),
			MaxBytes: executorkeep.SessionKeptMaxBytes, Session: codexThread})
		if err != nil || taken.Body == nil {
			t.Fatalf("the take: %+v, %v", taken, err)
		}
		_, readErr := io.Copy(io.Discard, taken.Body)
		if closeErr := taken.Body.Close(); readErr != nil || closeErr != nil || taken.Archive.Path != path ||
			taken.Archive.Size != int64(len(kept)) {
			t.Errorf("the take read %s (%d bytes): %v, %v; want the whole archive of %d bytes as it was sized",
				taken.Archive.Path, taken.Archive.Size, readErr, closeErr, len(kept))
		}
	})
	// And so is the trimmed one a take at the text bound reads ([Runner.openArchiveAt]).
	t.Run("the trimmed one moved over once sized", func(t *testing.T) {
		t.Parallel()
		box := boxed(word)
		path := PathsFor(box).SessionCapture()
		moved := &movedOverOnceSized{FakeSandbox: box, path: path, over: bytes.Repeat([]byte("x"), 2*len(trimmed))}
		taken, err := NewCodex().TakeSession(t.Context(), moved, sandbox.SessionTake{Spool: unboundSpool(t.TempDir()),
			MaxBytes: executorkeep.SessionMaxBytes, Session: codexThread})
		if err != nil || taken.Body == nil {
			t.Fatalf("the take: %+v, %v", taken, err)
		}
		_, readErr := io.Copy(io.Discard, taken.Body)
		if closeErr := taken.Body.Close(); readErr != nil || closeErr != nil || taken.Archive.Path != path ||
			taken.Archive.Size != int64(len(trimmed)) {
			t.Errorf("the take read %s (%d bytes): %v, %v; want the trimmed archive of %d bytes as it was sized",
				taken.Archive.Path, taken.Archive.Size, readErr, closeErr, len(trimmed))
		}
	})
	if !strings.HasPrefix(word, sum.String()+" ") {
		t.Errorf("the pack's word %q does not name the trimmed archive %s", word, sum.String())
	}
}

// wholePack is what a Codex pack past its packed point leaves in a box: the
// trimmed archive, the whole one it kept beside it, the trim's mark and the
// word pairing the two by the trimmed one's sum.
type wholePack struct {
	trimmed, kept []byte
	mark, word    string
	sum           cksum
}

// packedWhole is the Codex fixture packed past its packed point, whole kept.
func packedWhole(t *testing.T) wholePack {
	t.Helper()
	return packedWholeOf(t, codexFixture(t, "compaction-note-before.jsonl"))
}

// packedWholeOf is the Codex rollout packed past its packed point, whole kept.
func packedWholeOf(t *testing.T, rollout []byte) wholePack {
	t.Helper()
	p := codexBox(t, rollout)
	at := trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 1 << 40}
	script := "sid=" + codexThread + " " + trimRelVar + "=" + codexCarryRelease + " packed=\n" +
		codexPackAt(p, p.SessionStaging(), p.SessionCapture(), "exit 3", "exit 2", at) + `[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, p.Home, boxAwkOn(t, "mawk").with(script)); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	pack := wholePack{trimmed: codexFile(t, p.SessionCapture()), kept: codexFile(t, wholeArchiveOf(p.SessionCapture())),
		mark: string(codexFile(t, trimMarkOf(p.SessionCapture()))),
		word: string(codexFile(t, wholeWordOf(p.SessionCapture())))}
	_, _ = pack.sum.Write(pack.trimmed)
	return pack
}

// boxed is a box holding the pack, its word word, whose cksum of the trimmed
// archive answers the pack's sum.
func (w wholePack) boxed(word string) *sandbox.FakeSandbox {
	box := sandbox.NewFakeSandbox("box-1")
	paths := PathsFor(box)
	box.Put(paths.SessionRecord(), "id "+codexThread+"\ncontinued yes\nwhy \nrelease codex-cli 0.171.0\n")
	box.Put(paths.SessionCapture(), string(w.trimmed))
	box.Put(trimMarkOf(paths.SessionCapture()), w.mark)
	box.Put(wholeArchiveOf(paths.SessionCapture()), string(w.kept))
	box.Put(wholeWordOf(paths.SessionCapture()), word)
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd == "cksum < "+shellword.Quote(paths.SessionCapture()) {
			return sandbox.ExecResult{Stdout: w.sum.String() + "\n"}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	return box
}

// movedOverOnceSized is a box whose file at path another file is moved over
// once a read has sized it ([sandbox.Sandbox.ReadTail], OpenTail, OpenRange,
// OpenWhole): what a reader that sizes a file, then opens it again, reads.
type movedOverOnceSized struct {
	*sandbox.FakeSandbox
	path string
	over []byte
}

func (b *movedOverOnceSized) moved(p string) {
	if p == b.path {
		b.Put(p, string(b.over))
	}
}

func (b *movedOverOnceSized) ReadTail(ctx context.Context, p string, n int) (sandbox.FileTail, error) {
	defer b.moved(p)
	return b.FakeSandbox.ReadTail(ctx, p, n)
}

func (b *movedOverOnceSized) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	defer b.moved(p)
	return b.FakeSandbox.OpenTail(ctx, p, n)
}

func (b *movedOverOnceSized) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	defer b.moved(p)
	return b.FakeSandbox.OpenRange(ctx, p, off, n)
}

func (b *movedOverOnceSized) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	defer b.moved(p)
	return b.FakeSandbox.OpenWhole(ctx, p)
}
