package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jsonscan"
)

// shapedKey is a credential only its shape gives away.
const shapedKey = "ghp_" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv1wXy4zAb7d"

// THE DIGEST IS POSIX CKSUM'S, byte for byte as the box's `cksum` prints it for
// its standard input — the digest a box's restore compares a carried archive
// by, so one the engine computes is one the box recognises. Over nothing, a
// byte, the CRC check string, and lengths whose count needs one, two and three
// bytes to fold in.
//
// Mutation: fold the length in most significant byte first, leave the count
// out, skip the complement, or use hash/crc32's reflected table, and every
// digest below differs from cksum's.
func TestTheDigestIsPOSIXCksums(t *testing.T) {
	t.Parallel()
	for _, input := range [][]byte{
		nil, []byte("a"), []byte("123456789"),
		bytes.Repeat([]byte{0xff}, 255), bytes.Repeat([]byte("x"), 256), bytes.Repeat([]byte("yz"), 40000),
	} {
		sum := &cksum{}
		_, _ = sum.Write(input)
		cmd := exec.Command("cksum")
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("cksum: %v", err)
		}
		if want := strings.TrimSpace(string(out)); sum.String() != want {
			t.Errorf("the digest of %d bytes is %q, cksum says %q", len(input), sum.String(), want)
		}
	}
}

// A transcript line stays JSON and loses every secret in it: a value the engine
// named, a key's lines inside one string (only the decoded string has them as
// lines), a string or number under a credential's key, and a cloud session a
// run obtained itself (key id by shape, secret and token by key, as members or
// printed text; a Google access token by shape). A torn, non-JSON last line is
// scrubbed as text, the engine's value taken out in its JSON-escaped form.
// A key is a string like any other: a tool's result can name a member by a
// secret.
//
// Mutation: redact the raw line or the strings alone, keep a key as it came or
// a number under a credential's key, take out only a raw form, merge a line of
// two values, or drop session words from redact, and a case goes red.
func TestATranscriptLineStaysJSONAndLosesEverySecret(t *testing.T) {
	t.Parallel()
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEowIBAAKCAQEAu7Jx9f3Lm2Pq8Rt5Vw1Yz4Bc6De9Fg0Hi3Jk5Lm7No9Pq2Rs4\n", 6) +
		"-----END RSA PRIVATE KEY-----"
	encodedPEM, _ := json.Marshal(pem)
	s := newScrubber([]string{"opaque-engine-value", `with"quote-value`})
	for name, tc := range map[string]struct {
		line string
		gone []string
	}{
		"a value the engine named": {
			line: `{"text":"the token opaque-engine-value here"}`, gone: []string{"opaque-engine-value"}},
		"its JSON-escaped form": {
			line: `{"text":"see with\"quote-value now"}`, gone: []string{`with\"quote-value`}},
		"a key inside one string": {
			line: `{"content":` + string(encodedPEM) + `}`, gone: []string{"MIIEowIBAAKCAQEAu7Jx9f3Lm2"}},
		"a value under a credential's key": {
			line: `{"input":{"api_key":"looks-like-nothing-at-all"}}`, gone: []string{"looks-like-nothing-at-all"}},
		"a key the engine named": {
			line: `{"toolUseResult":{"opaque-engine-value":1}}`, gone: []string{"opaque-engine-value"}},
		"a key only its shape gives away": {
			line: `{"env":{"` + shapedKey + `":"set"}}`, gone: []string{shapedKey}},
		"a number under a credential's key": {
			line: `{"input":{"db_password":73519046284}}`, gone: []string{"73519046284"}},
		"an AWS session under its keys": {
			line: `{"toolUseResult":{"Credentials":{"AccessKeyId":"ASIAEXAMPLESESSION01",` +
				`"SecretAccessKey":"secret-access-key-filler-0123456789",` +
				`"SessionToken":"session-token-filler-0123456789abcdef","Expiration":"2026-11-04T12:00:00Z"}}}`,
			gone: []string{"ASIAEXAMPLESESSION01", "secret-access-key-filler", "session-token-filler"}},
		"a session's token in a credentials file's spelling": {
			line: `{"input":{"aws_session_token":"session-token-filler-0123456789abcdef"}}`,
			gone: []string{"session-token-filler"}},
		"a session's token as a request's header": {
			line: `{"headers":{"X-Amz-Security-Token":"session-token-filler-0123456789abcdef"}}`,
			gone: []string{"session-token-filler"}},
		"a Google access token in a tool's output": {
			line: `{"stdout":"ya29.c.c0ASRK0GaBcDeFgHiJkLmNoPqRsTuVwXyZ-_12\n"}`,
			gone: []string{"ASRK0GaBcDeFgHiJkLmNoPqRsTuVwXyZ"}},
		"an AWS session a tool printed as text": {
			line: `{"stdout":"export AWS_ACCESS_KEY_ID=ASIAEXAMPLESESSION01\n` +
				`export AWS_SECRET_ACCESS_KEY=Qw3/Qw3/Qw3/Qw3/Qw3/Qw3/Qw3/Qw3/Qw3/Qw3/\n` +
				`export AWS_SESSION_TOKEN=Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+Ab3+==\n"}`,
			gone: []string{"ASIAEXAMPLESESSION01", "Qw3/Qw3/", "Ab3+Ab3+"}},
	} {
		got := rewriteLine(t, tc.line, s)
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: the line is no longer JSON: %q", name, got)
		}
		for _, secret := range tc.gone {
			if strings.Contains(got, secret) {
				t.Errorf("%s: %q survived: %q", name, secret, got)
			}
		}
	}
	if got := rewriteLine(t, `{"text":"cut off mid opaque-engine-value`, s); strings.Contains(got,
		"opaque-engine-value") {
		t.Errorf("a line that is not JSON kept its secret: %q", got)
	}
	// A TORN LINE HOLDS A VALUE AS ITS STRING ESCAPED IT, and nothing decodes
	// the string before the scrub reads it: only the escaped form is there.
	if got := rewriteLine(t, `{"text":"cut off see with\"quote-value`, s); strings.Contains(got,
		"quote-value") {
		t.Errorf("a torn line kept the escaped form of a value: %q", got)
	}
	// TWO VALUES ON ONE LINE are not the one JSON value a transcript's line
	// is: the line is redacted as the text it is, rather than split in two.
	if got := rewriteLine(t, `{"a":"opaque-engine-value"} {"b":1}`, s); strings.Contains(got,
		"opaque-engine-value") || strings.Contains(got, "\n") || !strings.HasSuffix(got, `} {"b":1}`) {
		t.Errorf("a line of two values was kept as %q", got)
	}
}

// testBounds is the scrub at the plaintext a kept session's scrub reads.
var testBounds = plainBounds(256 << 20)

// rewriteLine is one line of a transcript, with no break, as the scrub keeps
// it ([keptLines]).
func rewriteLine(t testing.TB, line string, s scrubber) string {
	t.Helper()
	return keptLines(t, line, s)
}

// keptLines is a transcript's text as both readings of a tar keep it, each
// staging its texts as a take's do, the first read again where a take's is
// ([firstReadings]): what the second copies of the spool, held to the size
// the first counted.
func keptLines(t testing.TB, text string, s scrubber) string {
	t.Helper()
	var size int64
	spool, err := newUnitSpool(spoolPlace{dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer spool.remove()
	plan, err := firstReadings(strings.NewReader(text), func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(text)), nil
	}, s, scrubBounds{}, spool, func(src io.Reader, s scrubber, plan *tarPlan) error {
		h := &tar.Header{Name: "projects/p/s.jsonl", Typeflag: tar.TypeReg}
		if _, err := plan.memberAt(0, h, src); err != nil {
			return err
		}
		plan.markMember(0, 0, h.Name)
		var err error
		size, err = measureLines(src, s, plan)
		return err
	})
	if err != nil {
		t.Fatalf("the first reading of the transcript: %v", err)
	}
	return copiedSpool(t, plan, size)
}

// copiedSpool is what the second reading copies of plan's spool, all of it,
// held to the size the first reading counted.
func copiedSpool(t testing.TB, plan *tarPlan, size int64) string {
	t.Helper()
	kept, err := plan.spool.reader()
	if err != nil {
		t.Fatalf("reading the spool back: %v", err)
	}
	from := newSpoolCopy(kept, plan, nil)
	var out bytes.Buffer
	if _, err = io.Copy(&out, from); err != nil {
		t.Fatalf("the second reading of the spool: %v", err)
	}
	if !plan.edits.done() {
		t.Fatal("the second reading of the spool left some of the plan unread")
	}
	if int64(out.Len()) != size {
		t.Fatalf("the first reading counted %d bytes and the second wrote %d", size, out.Len())
	}
	return out.String()
}

// spooledPlan is a plan writing into a spool of the test's own.
func spooledPlan(t testing.TB) *tarPlan {
	t.Helper()
	spool, err := newUnitSpool(spoolPlace{dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spool.remove)
	return &tarPlan{spool: spool}
}

// A VALUE TOO SHORT TO BE A CREDENTIAL IS NEVER TAKEN OUT BY VALUE, and a long
// one that begins with another is taken out whole.
//
// Mutation: drop the floor, and a transcript loses every occurrence of a
// three-letter word; drop the longest-first order, and a value that begins with
// another — the one place a replacer's order decides which it takes — leaves
// its tail behind.
func TestTheScrubTakesOutCredentialsNotWords(t *testing.T) {
	t.Parallel()
	s := newScrubber([]string{"yes", "inner-secret", "inner-secret-value-tail"})
	got := s.apply("yes: inner-secret-value-tail and inner-secret")
	if want := "yes: " + scrubMarker + " and " + scrubMarker; got != want {
		t.Errorf("scrubbed to %q, want %q", got, want)
	}
}

// A HANDED VALUE A TOOL PRINTED INSIDE A DOCUMENT IS TAKEN OUT OF THE KEPT
// SESSION, whatever encoder wrote it: in a transcript's line, whose own string
// holds the document as text, and in a file kept as text.
//
// Mutation: look for the value as it is and as plainjson writes it alone.
func TestAHandedValueIsTakenOutOfADocumentAToolPrinted(t *testing.T) {
	t.Parallel()
	const value = `s3cr&t<v>"l\é/longer`
	s := newScrubber([]string{value})
	printed, err := json.Marshal(map[string]string{"answer": value})
	if err != nil {
		t.Fatal(err)
	}
	for _, document := range []string{string(printed),
		`{"answer": "s3cr&t<v>\"l\\\u00e9/longer"}`,
		`{"answer":"s3cr&t<v>\"l\\\u00e9\/longer"}`} {
		line, err := json.Marshal(map[string]string{"type": "user", "text": document})
		if err != nil {
			t.Fatal(err)
		}
		for what, text := range map[string]string{"the text": document, "the record's text": string(line)} {
			got := s.apply(text)
			if strings.Contains(got, "s3cr") || strings.Contains(got, "longer") || !strings.Contains(got, scrubMarker) {
				t.Errorf("%s %q was kept as %q", what, text, got)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("%s %q is no JSON once scrubbed: %q", what, text, got)
			}
		}
	}
}

// A credential's key is read however its words are joined (`SessionToken`,
// `aws_session_token`, `X-Amz-Security-Token`, `x-api-key`, `PRIVATE-TOKEN`,
// refresh, authorization, client credentials, API, bearer and ID tokens, and a
// Docker config's `auth`, identity and registry tokens), and a transcript's own
// keys are no credential's.
//
// Not credentials: token counts, session names, an access key's id, a cache's
// key, a session's expiry, `paid_tokens` (an ID token's `id` is a word of its
// own), and a commit's author or OAuth settings (only the whole key is `auth`).
//
// Mutation: drop any name from the list, keep separators, or read `token`,
// `key`, `id` or `auth` anywhere in a key, and a case goes red.
func TestACredentialsKeyIsReadHoweverItsWordsAreJoined(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"SessionToken":            true,
		"sessionToken":            true,
		"aws_session_token":       true,
		"AWS_SESSION_TOKEN":       true,
		"X-Amz-Security-Token":    true,
		"AWS_SECURITY_TOKEN":      true,
		"SecretAccessKey":         true,
		"access_token":            true,
		"refresh_token":           true,
		"Proxy-Authorization":     true,
		"client_credentials":      true,
		"x-api-key":               true,
		"api_token":               true,
		"X-Auth-Token":            true,
		"PRIVATE-TOKEN":           true,
		"bearer_token":            true,
		"id_token":                true,
		"idToken":                 true,
		"OIDC_ID_TOKEN":           true,
		"Private-Key":             true,
		"token":                   true,
		"auth":                    true,
		"Auth":                    true,
		"identitytoken":           true,
		"IdentityToken":           true,
		"registrytoken":           true,
		"RegistryToken":           true,
		"sessionId":               false,
		"session_id":              false,
		"input_tokens":            false,
		"cache_read_input_tokens": false,
		"tokens":                  false,
		"Expiration":              false,
		"AccessKeyId":             false,
		"keyId":                   false,
		"cache_key":               false,
		"paid_tokens":             false,
		"invalid_tokens":          false,
		"author":                  false,
		"authors":                 false,
		"oauth_provider":          false,
		"auth_method":             false,
	} {
		if got := credentialKey(key); got != want {
			t.Errorf("credentialKey(%q) = %v, want %v", key, got, want)
		}
	}
}

// A KEY THE ENGINE HANDED A BOX IS TAKEN OUT A LINE AT A TIME, AND ITS ARMOUR
// STAYS, so every other key of its kind in the session is still one the shape
// pass reads. A deploy key a setup step wrote from a reference is handed whole;
// its BEGIN and END lines are every OPENSSH key's, and taken out by value they
// were taken off a second key the run printed, whose body the shape pass then
// could not place and kept.
//
// Mutation: take the armour lines out by value, and the printed key's body
// survives below.
func TestAHandedKeysArmourStaysForTheShapePass(t *testing.T) {
	t.Parallel()
	armoured := func(body string) string {
		return "-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat(body+"\n", 6) +
			"-----END OPENSSH PRIVATE KEY-----"
	}
	handed := armoured("b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtz")
	printed := armoured("QyNTUxOQAAACDhRunsOwnPrintedKeyBodyLineOfBase64Chars0123456789ab")
	s := newScrubber([]string{handed})
	for name, text := range map[string]string{
		"the handed key":        handed,
		"a key the run printed": printed,
	} {
		got := rewriteLine(t, `{"type":"tool_result","content":`+jsonString(t, "cat k\n"+text)+`}`, s)
		if strings.Contains(got, "QyNTUxOQAAACDhRunsOwnPrintedKeyBodyLineOfBase64Chars0123456789ab") ||
			strings.Contains(got, "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtz") {
			t.Errorf("%s: a line of a key's body survived: %q", name, got)
		}
	}
}

// A HANDED VALUE OF SEVERAL LINES IS TAKEN OUT OF A LINE THAT HOLDS ONE OF THEM: a
// file printed a line a record, numbered or quoted, holds no shape of a key.
//
// Mutation: look for a value whole alone.
func TestAHandedValuesLinesAreEachTakenOutAlone(t *testing.T) {
	t.Parallel()
	lines := []string{"MIIEpAIBAAKCAQEAwMadeUpFirstBodyLineOfAKey0123456789abcdefghijkl",
		"QmadeUpSecondBodyLineOfAKeyThatNoShapeWouldTell0123456789abcdefg", "madeUpLast+/=="}
	key := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Join(lines, "\n") + "\n-----END RSA PRIVATE KEY-----\n"
	s := newScrubber([]string{key, "first made-up line\nsecond made-up line"})
	for _, line := range append(lines, "first made-up line", "second made-up line") {
		for _, printed := range []string{line, "    12\t" + line, "> " + line + "\r"} {
			got := rewriteLine(t, `{"type":"tool_result","content":`+jsonString(t, printed)+`}`, s)
			if strings.Contains(got, line) || !strings.Contains(got, scrubMarker) {
				t.Errorf("printed as %q, the value's line survived: %q", printed, got)
			}
		}
	}
}

// jsonString is s as a JSON string.
func jsonString(t *testing.T, s string) string {
	t.Helper()
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A TAR IS WRITTEN WITH EVERY MEMBER'S SIZE AS REWRITTEN: the second reading
// copies exactly what the first counted as it spooled it, under a header that
// says so.
//
// Mutation: write the header sizes from the members' own, and the tar is
// unreadable.
func TestATarIsWrittenWithEachMembersSizeAsRewritten(t *testing.T) {
	t.Parallel()
	archive := tarOf(t, map[string]string{
		"projects/p/s.jsonl":        `{"text":"opaque-engine-value"}` + "\n",
		"projects/p/s/tool/out.txt": "out opaque-engine-value\n",
	})
	s := newScrubber([]string{"opaque-engine-value"})
	var out bytes.Buffer
	err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out, s, testBounds)
	if err != nil {
		t.Fatalf("scrubTar: %v", err)
	}
	zr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the scrubbed tar does not read: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil || int64(len(body)) != h.Size || strings.Contains(string(body), "opaque-engine-value") {
			t.Errorf("%s: %q (header says %d bytes), %v", h.Name, body, h.Size, err)
		}
	}
}

// AN ARCHIVE THAT CHANGED NAMES ITS MEMBER SHORT, whichever way it changed.
// The name is the archive's, which the box wrote, at up to a MiB a member, and
// the failure becomes the reason the run's session was not kept, which the
// run's row, the launch's record and a box host's reply to the node that asked
// for the read carry: so it quotes the name as a transcript line quotes a path
// — its first line, redacted and held to [transcriptDetailLimit]
// ([memberNamed]). A reading that goes on from a transcript's line that is no
// JSON meets the changes it can meet in that member ([tarPlan.memberAt]), its
// size and its kind, and each is a case.
//
// Mutation: quote the member's name whole where either change is met, or hold
// it to more than a transcript line quotes of a path, and a case goes red.
func TestAChangedArchiveNamesItsMemberShort(t *testing.T) {
	t.Parallel()
	name := "projects/p/" + strings.Repeat("n", 64<<10) + ".jsonl"
	s := newScrubber([]string{"opaque-engine-value"})
	torn := `{"a":"opaque-engine-value"}` + "\n" + `{"b":` + "\n"
	for change, again := range map[string][]byte{
		// SHORTER the second time, so the reading cannot go on from where
		// the first ended.
		"its size": tarOf(t, map[string]string{name: "{}\n"}),
		// A FILE the first time and a directory under the same name the
		// second.
		"its kind": tarOfMembers(t, []tarMember{{h: tar.Header{Name: name, Mode: 0o700, Typeflag: tar.TypeDir}}}),
	} {
		first := tarOf(t, map[string]string{name: torn})
		err := scrubTar(t.Context(), bytes.NewReader(first), reopenOf(again), io.Discard, s, testBounds)
		if err == nil {
			t.Errorf("%s: an archive that changed between its readings was written", change)
			continue
		}
		_, quoted, _ := strings.Cut(err.Error(), "changed its member ")
		quoted, _, found := strings.Cut(quoted, " while it was read")
		if want := firstLine(name, transcriptDetailLimit); !found || quoted != want ||
			len(quoted) > transcriptDetailLimit {
			t.Errorf("%s: the failure names the member as %d bytes, %.60q…; want the %d bytes a transcript "+
				"line quotes of it, %.60q…", change, len(quoted), quoted, len(want), want)
		}
	}
}

// tarOf is a gzipped tar of files, in name order.
func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)),
			Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tarMember is one member of a tar a case writes, header and all.
type tarMember struct {
	h    tar.Header
	body string
}

// tarOfMembers is a gzipped tar of members, in order, each header as given and
// its size its body's.
func tarOfMembers(t *testing.T, members []tarMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, m := range members {
		h := m.h
		h.Size = int64(len(m.body))
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// gzipOf is text gzipped.
func gzipOf(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// reopenOf opens archive again from its start, as a box's file is reopened.
func reopenOf(archive []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil }
}

// THE SCRUB READS NOTHING PAST ITS BOUNDS, AND REFUSES NOTHING FOR ITS LENGTH,
// whatever the box's own code wrote: a gzip that expands past the plaintext one
// reading admits, a tar's or an export's, is refused, the same archive within
// its bounds is not; a transcript's line, a document's string, a run of blanks
// and a stretch the redaction reads on (a key with no END) each far longer than
// the scanner's and the redaction's windows are kept; and a value nested past
// the scanner's depth is no JSON value, one at the depth is.
//
// Mutation: drop the plaintext's bound, and something below is read to its
// end; hold a line, a string or a stretch to a bound below them, and it is
// refused.
func TestTheScrubReadsNothingPastItsBoundsAndRefusesNothingForItsLength(t *testing.T) {
	t.Parallel()
	s := newScrubber(nil)
	small := scrubBounds{plain: 1 << 20}
	bomb := tarOf(t, map[string]string{
		"projects/p/s.jsonl": strings.Repeat(`{"text":"ordinary"}`+"\n", (2<<20)/20),
	})
	if err := scrubTar(t.Context(), bytes.NewReader(bomb), reopenOf(bomb), io.Discard, s,
		small); !errors.Is(err, errScrubBound) {
		t.Errorf("a tar expanding past its plaintext's bound: %v, want errScrubBound", err)
	}
	if err := scrubTar(t.Context(), bytes.NewReader(bomb), reopenOf(bomb), io.Discard, s, testBounds); err != nil {
		t.Errorf("the same tar within its bounds: %v", err)
	}
	export := gzipOf(t, `{"messages":[`+strings.Repeat(`"ordinary",`, (2<<20)/11)+`"end"]}`)
	if err := scrubDocument(bytes.NewReader(export), reopenOf(export), io.Discard, s,
		small); !errors.Is(err, errScrubBound) {
		t.Errorf("an export expanding past its plaintext's bound: %v, want errScrubBound", err)
	}
	long := strings.Repeat("a", 3<<20)
	for name, files := range map[string]map[string]string{
		"a transcript line":   {"projects/p/s.jsonl": `{"text":"` + long + `"}` + "\n"},
		"a document's string": {"tasks/s/1.json": `{"text":"` + long + `"}`},
		"a run of blanks":     {"tasks/s/1.json": `{"text":` + strings.Repeat(" \n", 1<<20) + `"a"}`},
		"a key with no END": {"projects/p/s/tool-results/out.txt": "-----BEGIN RSA PRIVATE KEY-----\n" +
			strings.Repeat(keyLine+"\n", (3<<20)/len(keyLine))},
	} {
		archive := tarOf(t, files)
		if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), io.Discard, s,
			testBounds); err != nil {
			t.Errorf("%s: %v, want it kept", name, err)
		}
	}
	deep := func(n int) string { return strings.Repeat("[", n) + `"x"` + strings.Repeat("]", n) }
	var fault *jsonscan.Error
	if err := rewriteDocument(io.Discard, strings.NewReader(deep(jsonscan.MaxDepth+1)), s, pieceGate{}); !errors.As(err, &fault) ||
		fault.Fault != jsonscan.FaultDepth {
		t.Errorf("a value nested past the depth: %v, want the scanner's FaultDepth", err)
	}
	if err := rewriteDocument(io.Discard, strings.NewReader(deep(jsonscan.MaxDepth)), s, pieceGate{}); err != nil {
		t.Errorf("a value nested at the depth: %v", err)
	}
}

// A TAR LEAVES THE BOX WITH NOTHING OF THE BOX'S BUT ITS SESSION'S FILES: a
// member's name scrubbed as the transcript's paths to it are; a header carrying
// only its kind, name, mode, size and time — no owner, no extended record; a
// link the box's own code made left out; and a `.json` file that is not one
// JSON value kept as the text it is, scrubbed, rather than costing the session.
//
// Mutation: copy the box's header through, keep a link, write a member's name
// as it came, or refuse the session over a torn task file, and a check here
// goes red.
func TestATarLeavesTheBoxWithOnlyItsSessionsFiles(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_700_000_000, 0)
	archive := tarOfMembers(t, []tarMember{
		{h: tar.Header{Name: "projects/p/s.jsonl", Typeflag: tar.TypeReg, Mode: 0o644, ModTime: at,
			Uname: "box-user", Gname: "box-group", Uid: 4242, Gid: 4242, Format: tar.FormatPAX,
			PAXRecords: map[string]string{"SCHILY.xattr.user.note": "opaque-engine-value"}},
			body: `{"type":"user"}` + "\n"},
		{h: tar.Header{Name: "projects/p/s/tool-results/opaque-engine-value.txt", Typeflag: tar.TypeReg,
			Mode: 0o600, ModTime: at}, body: "spilled\n"},
		{h: tar.Header{Name: "projects/p/s/escape", Typeflag: tar.TypeSymlink, ModTime: at,
			Linkname: "/etc/opaque-engine-value"}},
		{h: tar.Header{Name: "tasks/s/1.json", Typeflag: tar.TypeReg, Mode: 0o600, ModTime: at},
			body: `{"subject":"opaque-engine-value","status":"in_prog`},
	})
	var out bytes.Buffer
	if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out,
		newScrubber([]string{"opaque-engine-value"}), testBounds); err != nil {
		t.Fatalf("scrubTar: %v", err)
	}
	zr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	kept := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the scrubbed tar does not read: %v", err)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			t.Errorf("kept a member of kind %q: %s", h.Typeflag, h.Name)
		}
		if h.Uname != "" || h.Gname != "" || h.Uid != 0 || h.Gid != 0 || len(h.PAXRecords) != 0 ||
			h.Linkname != "" {
			t.Errorf("%s keeps the box's header: %+v", h.Name, h)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		kept[h.Name] = string(body)
	}
	for name, body := range kept {
		if strings.Contains(name, "opaque-engine-value") || strings.Contains(body, "opaque-engine-value") {
			t.Errorf("%s still holds the engine's value: %q", name, body)
		}
	}
	if _, ok := kept["projects/p/s/escape"]; ok || len(kept) != 3 {
		t.Errorf("kept %v, want the transcript, the tool result and the task, and no link", slices.Sorted(maps.Keys(kept)))
	}
	if task, ok := kept["tasks/s/1.json"]; !ok || !strings.HasPrefix(task, `{"subject":"`) {
		t.Errorf("the torn task file was kept as %q, want its text", task)
	}
}

// AN EXPORT IS ONE DOCUMENT, KEPT AS ONE AND SCRUBBED: every string and every
// key rewritten as a transcript's are, a value under a credential's key taken
// out whole, the document still JSON — and an export holding a second document
// after the first is refused, never kept as something its harness would not
// import.
//
// Mutation: skip the document's rewrite, write its keys as they came, or let a
// second value through, and a check here goes red.
func TestAnExportIsOneDocumentKeptScrubbed(t *testing.T) {
	t.Parallel()
	s := newScrubber([]string{"opaque-engine-value"})
	doc := `{"info":{"id":"ses_1"},"messages":[{"text":"the token opaque-engine-value and ` + shapedKey +
		`"},{"opaque-engine-value":"named","input":{"password":"opaque-but-keyed"}}]}`
	var out bytes.Buffer
	archive := gzipOf(t, doc)
	if err := scrubDocument(bytes.NewReader(archive), reopenOf(archive), &out, s, testBounds); err != nil {
		t.Fatalf("scrubDocument: %v", err)
	}
	zr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(kept) || !strings.Contains(string(kept), `"id":"ses_1"`) {
		t.Fatalf("the export was kept as %q, want the same document", kept)
	}
	for _, secret := range []string{"opaque-engine-value", shapedKey, "opaque-but-keyed"} {
		if strings.Contains(string(kept), secret) {
			t.Errorf("the export kept %q: %s", secret, kept)
		}
	}
	twice := gzipOf(t, doc+"\n"+doc)
	var fault *jsonscan.Error
	if err := scrubDocument(bytes.NewReader(twice), reopenOf(twice), io.Discard, s,
		testBounds); !errors.As(err, &fault) || fault.Fault != jsonscan.FaultTrailing {
		t.Errorf("an export of two documents: %v, want the scanner's FaultTrailing", err)
	}
}

// A LOADED TOOL DEFINITION THE SCRUB RENAMED IS LEFT OUT OF THE KEPT SESSION.
// The harness sends every definition of this record again on every request of
// a session it resumes, and one named outside the provider's pattern has each
// of those requests refused. A definition the scrub did not touch stays, and
// so does every other line that names the tool.
//
// Mutation: return the rewritten line as it is, and the first case goes red.
func TestALoadedToolDefinitionTheScrubRenamedIsLeftOut(t *testing.T) {
	t.Parallel()
	s := newScrubber([]string{"cloudhost"}).cuttingDefinitions(true)
	record := `{"type":"attachment","uuid":"u-1","attachment":{"type":"deferred_tools_record","entries":[` +
		`{"name":"mcp__cloudhost__backup_list","description":"Lists <b>backups</b>","input_schema":{"type":"object"}},` +
		`{"name":"mcp__monitor__search","description":"Searches","input_schema":{"type":"object"}}]}}`
	got := rewriteLine(t, record, s)
	var kept struct {
		UUID       string `json:"uuid"`
		Attachment struct {
			Type    string `json:"type"`
			Entries []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"entries"`
		} `json:"attachment"`
	}
	if err := json.Unmarshal([]byte(got), &kept); err != nil {
		t.Fatalf("the record is no longer JSON: %v: %q", err, got)
	}
	if len(kept.Attachment.Entries) != 1 || kept.Attachment.Entries[0].Name != "mcp__monitor__search" ||
		kept.UUID != "u-1" || kept.Attachment.Type != loadedToolsRecord {
		t.Fatalf("the record kept %+v, want the one definition the scrub did not rename", kept)
	}
	for _, entry := range kept.Attachment.Entries {
		if !providerToolName(entry.Name) {
			t.Errorf("the kept record names %q, which the provider refuses", entry.Name)
		}
	}
	for name, want := range map[string]bool{
		"mcp__monitor__search": true, "a-b_C9": true, strings.Repeat("a", 128): true,
		"": false, strings.Repeat("a", 129): false, "mcp__[REDACTED:engine-secret]__x": false,
		"with space": false, "dot.ted": false, "caf\u00e9": false,
	} {
		if providerToolName(name) != want {
			t.Errorf("providerToolName(%q) = %v, want %v", name, !want, want)
		}
	}
	if rewriteLine(t, record, s) != got {
		t.Error("two rewrites of one record differ, and a tar's two readings must write the same bytes")
	}

	untouched := `{"type":"attachment","attachment":{"type":"deferred_tools_record","entries":[` +
		`{"name":"mcp__monitor__search","description":"Searches <b>all</b>"}]}}`
	if got := rewriteLine(t, untouched, s); got != untouched {
		t.Errorf("a record the scrub renamed nothing in was rewritten: %q", got)
	}
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__cloudhost__backup_list"}]}}`
	if got := rewriteLine(t, call, s); !strings.Contains(got, "tool_use") ||
		!strings.Contains(got, scrubMarker) {
		t.Errorf("a call's own line was not kept as rewritten: %q", got)
	}
}

// THE LOADED-TOOLS RECORDS THE CASES BELOW CUT, shaped as Claude Code writes
// them: the record's keys in the order 2.1.310 and 2.1.322 write them, as
// measured on sessions driven as the engine drives a box's executor (each of
// the 72 such records those sessions wrote, a main thread's or a subagent's,
// is in one of the two shapes [ltRecord] writes), and each definition's as
// its list holds one. The renamed definition is a tool of a server whose name
// is a value the launch handed the box, which the scrub takes out of the name.
const (
	ltServer  = "cloudhost"
	ltRenamed = `{"name":"mcp__cloudhost__backup_list","description":"Lists <b>backups</b> & their \"tags\".",` +
		`"input_schema":{"type":"object","properties":{"tag":{"type":"string"}}},"defer_loading":true}`
	ltEcho = `{"name":"mcp__seat__echo","description":"Answers after the given seconds.","input_schema":` +
		`{"type":"object","properties":{"tag":{"type":"string"},"seconds":{"type":"number"}}},"defer_loading":true}`
	ltSend = `{"name":"SendMessage","description":"# SendMessage\n\nSend a message to another agent.\n\n| ` +
		"`to`" + ` | |\n|---|---|","input_schema":{"type":"object","properties":{}},"defer_loading":true}`
)

// ltRecord is a loaded-tools record holding definitions, as release writes
// one: a main thread's, or a subagent's where agent names the subagent.
func ltRecord(release, agent string, definitions ...string) string {
	thread := `"isSidechain":false,`
	if agent != "" {
		thread = `"isSidechain":true,"agentId":"` + agent + `",`
	}
	return `{"parentUuid":"` + ctUUID(40) + `",` + thread + `"attachment":{"type":"deferred_tools_record",` +
		`"entries":[` + strings.Join(definitions, ",") + `]},"type":"attachment","uuid":"` + ctUUID(41) +
		`","timestamp":"` + ctStamp + `",` + ctTail(release) + `}`
}

// ltAnnounced is a loaded-tools record as both releases' writers also write
// one, read from their code, since none of the measured sessions had one
// written: the names announced to the model alone, without their definitions,
// after the list.
func ltAnnounced(definitions ...string) string {
	return strings.Replace(ltRecord("2.1.322", "", definitions...), `]},"type":"attachment"`,
		`],"nameOnlyAnnouncements":["mcp__seat__later"]},"type":"attachment"`, 1)
}

// A loaded tool definition the scrub renamed is cut out of its line as written:
// the definition goes with its joining comma and every other byte stays, key
// order above all: a line that began `{"parentUuid":` (where Claude Code's
// prune of a session file past 5 MiB finds a record) still does, and a
// subagent's `"isSidechain":true` stays in the first 256 bytes (where 2.1.310
// looks for it). Over each record shape, with the renamed definition first,
// between two kept, last, alone and twice.
//
// Mutation: write the record again from a map, drop nothing, cut the
// definition beside the renamed one, or cut a kept one's comma, and a case
// goes red.
func TestALoadedToolDefinitionIsCutOutOfItsLineAsWritten(t *testing.T) {
	t.Parallel()
	s := newScrubber([]string{ltServer}).cuttingDefinitions(true)
	for shape, record := range map[string]func(definitions ...string) string{
		"a main thread's, by 2.1.310": func(d ...string) string { return ltRecord("2.1.310", "", d...) },
		"a main thread's, by 2.1.322": func(d ...string) string { return ltRecord("2.1.322", "", d...) },
		"a subagent's":                func(d ...string) string { return ltRecord("2.1.310", ctAgent, d...) },
		"with names announced alone":  ltAnnounced,
		"the scrub's first case's": func(d ...string) string {
			return `{"type":"attachment","uuid":"u-1","attachment":{"type":"deferred_tools_record","entries":[` +
				strings.Join(d, ",") + `]}}`
		},
	} {
		for placed, tc := range map[string]struct{ written, kept []string }{
			"first":            {[]string{ltRenamed, ltEcho, ltSend}, []string{ltEcho, ltSend}},
			"between two kept": {[]string{ltEcho, ltRenamed, ltSend}, []string{ltEcho, ltSend}},
			"last":             {[]string{ltEcho, ltSend, ltRenamed}, []string{ltEcho, ltSend}},
			"alone":            {[]string{ltRenamed}, nil},
			"twice, apart":     {[]string{ltRenamed, ltEcho, ltRenamed}, []string{ltEcho}},
			"twice, together":  {[]string{ltEcho, ltRenamed, ltRenamed, ltSend}, []string{ltEcho, ltSend}},
		} {
			line, want := record(tc.written...), record(tc.kept...)
			got := rewriteLine(t, line, s)
			if got != want {
				t.Errorf("%s, the renamed definition %s: kept\n%s\nwant\n%s", shape, placed, got, want)
			}
			if strings.HasPrefix(got, `{"parentUuid":`) != strings.HasPrefix(line, `{"parentUuid":`) {
				t.Errorf("%s, the renamed definition %s: the line begins %.24q, where it began %.24q",
					shape, placed, got, line)
			}
		}
	}
}

// THE CUT TAKES NOTHING BUT THE DEFINITION AND ITS COMMA, whatever else the
// line holds: blanks between its tokens, inside the list as much as outside
// it, and in its other values escapes, a line separator raw and escaped, a lone
// surrogate's escape and a byte that is no UTF-8. The line is kept as the
// rewrite writes it, no blank between its tokens and every key and string
// written as [jsonStringWriter] writes one, so what the cut takes is held to the
// rewrite of the same line less the definition: nothing else of it moves.
//
// Mutation: cut the definition beside the renamed one, or keep a cut one's
// comma, and the line differs from its rewrite less the definition.
func TestTheCutTakesNothingButTheDefinitionAndItsComma(t *testing.T) {
	t.Parallel()
	renamed := `{"name": "mcp__` + scrubMarker + `__backup_list", "description": "Lists backups"}`
	kept := `{ "name" : "ok_tool" , "input_schema" : { "type" : "object" } }`
	other := `{"name":"SendMessage","description":"a\tb \"c\" d\\e \u00e9 \ud83d` + "\u2028 \xff" + `"}`
	text := `"tab\there, \"quoted\", back\\slash, line\nbreak, \u2028 and ` + "\u2028" +
		` separated, \ud83d lone, caf\u00e9, café, <&>, ` + "\xff" + `"`
	for placed, tc := range map[string]struct{ list, cut string }{
		"first":            {`[ ` + renamed + ` , ` + kept + ` ,` + "\t" + other + "\t]", renamed + ` , `},
		"between two kept": {`[ ` + kept + ` , ` + renamed + ` ,` + "\t" + other + ` ]`, ` , ` + renamed},
		"last":             {`[` + kept + `,` + other + ` , ` + renamed + ` ]`, ` , ` + renamed},
		"alone":            {`[ ` + renamed + ` ]`, renamed},
	} {
		line := `{"parentUuid": "` + ctUUID(1) + `" , "isSidechain": false, "attachment": {"type": ` +
			`"deferred_tools_record", "entries": ` + tc.list + `}, "type": "attachment", "text": ` + text + `}`
		want := rewriteLine(t, strings.Replace(line, tc.cut, "", 1), newScrubber(nil).cuttingDefinitions(true))
		if got := rewriteLine(t, line, newScrubber(nil).cuttingDefinitions(true)); got != want {
			t.Errorf("the renamed definition %s: kept\n%q\nwant\n%q", placed, got, want)
		}
	}
}

// A line the cut has nothing to take from is handed on as it came: a line with
// no marker (even where its writer named a definition outside the pattern), a
// record whose definitions keep their names (a marker in a description renames
// nothing), an empty or null list, and every line that is not the loaded
// tools' record as JSON.parse reads it (another attachment's list, a list that
// is an object, no attachment or a string one, a torn line, two values, a list
// of records, a key written twice read by its last value). Where the list is
// written twice, only the one JSON.parse reads is cut.
//
// Mutation: judge the definitions of a line that holds no marker, read a key
// by its first value, or cut a line that is more than one object, and a case
// goes red.
func TestALineTheCutHasNothingToTakeFromIsHandedOnAsItCame(t *testing.T) {
	t.Parallel()
	renamed := `{"name":"mcp__` + scrubMarker + `__backup_list"}`
	described := `{"name":"mcp__seat__echo","description":"was ` + scrubMarker + `"}`
	loaded := func(attachment string) string {
		return `{"parentUuid":null,"isSidechain":false,"attachment":` + attachment + `,"type":"attachment"}`
	}
	cuttable := loaded(`{"type":"deferred_tools_record","entries":[` + renamed + `]}`)
	for name, line := range map[string]string{
		"no marker, a name its writer wrote outside the pattern": loaded(
			`{"type":"deferred_tools_record","entries":[{"name":"dot.ted"},{"name":"mcp__seat__echo"}]}`),
		"no name renamed":          loaded(`{"type":"deferred_tools_record","entries":[` + described + `]}`),
		"an empty list":            loaded(`{"type":"deferred_tools_record","entries":[],"note":"` + scrubMarker + `"}`),
		"a null list":              loaded(`{"type":"deferred_tools_record","entries":null,"note":"` + scrubMarker + `"}`),
		"a list that is an object": loaded(`{"type":"deferred_tools_record","entries":` + renamed + `}`),
		"another attachment's list": loaded(`{"type":"deferred_tools_delta","entries":[` + renamed +
			`],"of":"deferred_tools_record"}`),
		"no attachment":                  `{"type":"deferred_tools_record","entries":[` + renamed + `]}`,
		"an attachment that is a string": loaded(`"deferred_tools_record ` + scrubMarker + `"`),
		"a torn line":                    strings.TrimSuffix(cuttable, `}`),
		"a line of two values":           cuttable + ` {}`,
		"a list of records":              `[` + cuttable + `]`,
		"a list the record reads past": loaded(`{"type":"deferred_tools_record","entries":[` + renamed +
			`],"entries":[` + described + `]}`),
		"a type that is another's": loaded(`{"type":"deferred_tools_record","entries":[` + renamed +
			`],"type":"deferred_tools_delta"}`),
		"an attachment the record reads past": `{"parentUuid":null,"attachment":{"type":"deferred_tools_record",` +
			`"entries":[` + renamed + `]},"attachment":{"type":"date"}}`,
	} {
		if got := rewriteLine(t, line, newScrubber(nil).cuttingDefinitions(true)); got != line {
			t.Errorf("%s: handed on as\n%s\nwant it as it came\n%s", name, got, line)
		}
	}
	twice := loaded(`{"type":"deferred_tools_record","entries":[` + described + `],"entries":[` + renamed + `,` +
		described + `]}`)
	want := loaded(`{"type":"deferred_tools_record","entries":[` + described + `],"entries":[` + described + `]}`)
	if got := rewriteLine(t, twice, newScrubber(nil).cuttingDefinitions(true)); got != want {
		t.Errorf("a list written twice: kept\n%s\nwant\n%s", got, want)
	}
}

// THE CUT READS EACH KEY BY ITS NAME EXACTLY, as JSON.parse does: an
// `Attachment`, a `TYPE` or an `Entries` written after the record's own
// `attachment`, `type` and `entries` is another key, which the cut reads past
// and keeps as written, a renamed definition in it and all; and a key whose
// name is spelled with escapes is the key the escapes spell, cut as that key
// is. In each record below LIST is the list the cut reads, which holds a
// renamed definition before a sound one, and only that definition goes.
//
// Mutation: fold a name's case, and the key written after it in another case
// is read in its place; compare a name as written, and a name spelled with
// escapes is read as none.
func TestTheCutReadsEachKeyByItsExactName(t *testing.T) {
	t.Parallel()
	renamed := `{"name":"mcp__` + scrubMarker + `__backup_list"}`
	described := `{"name":"mcp__seat__echo","description":"was ` + scrubMarker + `"}`
	written, kept := `[`+renamed+`,`+described+`]`, `[`+described+`]`
	for name, record := range map[string]string{
		"an Attachment after the attachment": `{"parentUuid":null,"attachment":{"type":"deferred_tools_record",` +
			`"entries":LIST},"Attachment":{"type":"deferred_tools_record","entries":[` + renamed + `]},` +
			`"type":"attachment"}`,
		"a TYPE after the type": `{"parentUuid":null,"attachment":{"type":"deferred_tools_record","entries":LIST,` +
			`"TYPE":"deferred_tools_delta"},"type":"attachment"}`,
		"an Entries after the entries": `{"parentUuid":null,"attachment":{"type":"deferred_tools_record",` +
			`"entries":LIST,"Entries":[` + renamed + `]},"type":"attachment"}`,
		"an attachment spelled with escapes": `{"parentUuid":null,"\u0061ttachment":{"type":` +
			`"deferred_tools_record","entries":LIST},"type":"attachment"}`,
		"a type spelled with escapes": `{"parentUuid":null,"attachment":{"typ\u0065":"deferred_tools_record",` +
			`"entries":LIST},"type":"attachment"}`,
		"entries spelled with escapes": `{"parentUuid":null,"attachment":{"type":"deferred_tools_record",` +
			`"\u0065ntries":LIST},"type":"attachment"}`,
	} {
		line := strings.Replace(record, "LIST", written, 1)
		want := rewriteLine(t, strings.Replace(record, "LIST", kept, 1), newScrubber(nil).cuttingDefinitions(true))
		if got := rewriteLine(t, line, newScrubber(nil).cuttingDefinitions(true)); got != want {
			t.Errorf("%s: kept\n%s\nwant\n%s", name, got, want)
		}
	}
}

// A loaded tool definition is judged by the name Claude Code sends it under:
// its `name`, that key exactly and the last written of it, as JSON.parse reads
// one (2.1.310 and 2.1.322 key each definition by it). A renamed `name` beside
// a sound `NAME` is cut, a renamed `Name` beside a sound `name` is not, and a
// definition with only a `Name` or no name is cut. Of a `name` written twice
// the last is judged; one that is no string names nothing the provider takes,
// so the definition is cut.
//
// Mutation: read the name with encoding/json's case-folding decode, decode the
// whole definition into a name, pass a non-string `name` over, or judge the
// first `name`, and a case goes red.
func TestALoadedToolDefinitionIsJudgedByTheNameClaudeCodeSends(t *testing.T) {
	t.Parallel()
	renamed := "mcp__" + scrubMarker + "__backup_list"
	described := `{"name":"mcp__seat__echo","description":"was ` + scrubMarker + `"}`
	for name, tc := range map[string]struct {
		definition string
		cut        bool
	}{
		"a renamed name, then a sound NAME": {`{"name":"` + renamed + `","NAME":"mcp__seat__later"}`, true},
		"a sound name, then a renamed Name": {`{"name":"mcp__seat__later","Name":"` + renamed + `"}`, false},
		"a Name alone":                      {`{"Name":"mcp__seat__later"}`, true},
		"no name":                           {`{"description":"later"}`, true},
		"a sound name, then a renamed one":  {`{"name":"mcp__seat__later","name":"` + renamed + `"}`, true},
		"a renamed name, then a sound one":  {`{"name":"` + renamed + `","name":"mcp__seat__later"}`, false},
		"a sound name, then a number":       {`{"name":"mcp__seat__later","name":5}`, true},
		"a sound name, then an object":      {`{"name":"mcp__seat__later","name":{"x":[1]}}`, true},
		"a sound name, then a null":         {`{"name":"mcp__seat__later","name":null}`, true},
		"a number, then a sound name":       {`{"name":5,"name":"mcp__seat__later"}`, false},
		"an object, then a sound name":      {`{"name":{"x":1},"name":"mcp__seat__later"}`, false},
	} {
		line := `{"parentUuid":null,"isSidechain":false,"attachment":{"type":"deferred_tools_record","entries":[` +
			described + `,` + tc.definition + `]},"type":"attachment"}`
		want := line
		if tc.cut {
			want = strings.Replace(line, `,`+tc.definition, "", 1)
		}
		if got := rewriteLine(t, line, newScrubber(nil).cuttingDefinitions(true)); got != want {
			t.Errorf("%s: kept\n%s\nwant\n%s", name, got, want)
		}
	}
}

// The scrub keeps every record where Claude Code finds it, whatever it takes
// out of a session: every line, and each record's uuid, parentUuid, type and
// every key at every depth in the order written, so a line that began
// `{"parentUuid":` still does and a subagent's `"isSidechain":true` stays where
// 2.1.310 looks for it; a record loses only a cut loaded tool definition. Over
// a line of every record kind in 2.1.118, 2.1.310 and 2.1.322, main thread and
// subagent, beside the probes' loaded-tools records, through the scrub of a
// whole archive that takes the session's id out of every line (so every line
// is rewritten) and a tool server's name out of a definition and a call.
//
// Mutation: write a loaded-tools record again from a map, or lose a line's
// break, and a line here goes red.
func TestTheScrubKeepsEveryRecordWhereClaudeCodeFindsIt(t *testing.T) {
	t.Parallel()
	// held is one line of a thread: as it is written, and as the scrub keeps
	// it but for the text inside its strings.
	type held struct{ written, kept string }
	same := func(lines ...string) []held {
		out := make([]held, 0, len(lines))
		for _, line := range lines {
			out = append(out, held{line, line})
		}
		return out
	}
	call := `[{"type":"tool_use","id":"toolu_test_c1","name":"mcp__cloudhost__backup_list","input":{"tag":"t1"}}]`
	mainThread := append(same(ctMain...), same(
		ctMode,
		ctNotification(ctUUID(16), ctUUID(17)),
		ctSkillHook(ctUUID(17), ctUUID(18)),
		ctSkillText(ctUUID(18), ctUUID(19)),
		ctBoundary(ctUUID(20), ctUUID(21), ctUUID(18), ctUUID(19)),
		ctCompactSummary(ctUUID(20), ctUUID(21)),
		ctMicrocompactBoundary(ctUUID(21), ctUUID(22)),
		ctSpan(ctUUID(22), ctUUID(23), ""),
		ctSynthetic(ctUUID(23), ctUUID(24)),
		ctInterrupted(ctUUID(24), ctUUID(25)),
		ctKilled(ctUUID(25), ctUUID(26)),
		ctReported(t, ctEdits(ctClearing, ctThinking)),
		ctAssistant(ctUUID(41), ctUUID(42), call),
	)...)
	mainThread = append(mainThread,
		held{ltRecord("2.1.310", "", ltEcho, ltRenamed), ltRecord("2.1.310", "", ltEcho)},
		held{ltRecord("2.1.322", "", ltRenamed, ltSend), ltRecord("2.1.322", "", ltSend)},
		held{ltAnnounced(ltRenamed), ltAnnounced()})
	threads := map[string][]held{
		"projects/p/s.jsonl": mainThread,
		"projects/p/s/subagents/agent-" + ctAgent + ".jsonl": append(
			same(ctSubagentPrompt(ctUUID(50)), ctCoordinator(ctUUID(50), ctUUID(51))),
			held{ltRecord("2.1.310", ctAgent, ltRenamed, ltEcho), ltRecord("2.1.310", ctAgent, ltEcho)}),
	}
	files := map[string]string{}
	for name, lines := range threads {
		var file strings.Builder
		for _, line := range lines {
			file.WriteString(line.written + "\n")
		}
		files[name] = file.String()
	}
	archive := tarOf(t, files)
	var out bytes.Buffer
	s := newScrubber([]string{ctSession, ltServer}).cuttingDefinitions(true)
	if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out, s, testBounds); err != nil {
		t.Fatalf("scrubTar: %v", err)
	}
	scrubbed := untarOf(t, out.Bytes())
	for name, lines := range threads {
		file, ok := scrubbed[name]
		got := strings.Split(strings.TrimSuffix(file, "\n"), "\n")
		if !ok || !strings.HasSuffix(file, "\n") || len(got) != len(lines) {
			t.Errorf("%s: kept as %d lines (kept at all: %t), want %d, each ended by its break",
				name, len(got), ok, len(lines))
			continue
		}
		for i, line := range lines {
			where := fmt.Sprintf("%s, line %d", name, i+1)
			if got[i] == line.written || strings.Contains(got[i], ctSession) {
				t.Errorf("%s: the scrub did not take the session's id out of %.100s", where, got[i])
			}
			keys, top := recordKeys(t, got[i])
			wantKeys, wantTop := recordKeys(t, line.kept)
			for _, key := range []string{"uuid", "parentUuid", "type"} {
				value, there := top[key]
				want, wantThere := wantTop[key]
				if value != want || there != wantThere {
					t.Errorf("%s: its %s is %s (written: %t), want %s (written: %t)",
						where, key, value, there, want, wantThere)
				}
			}
			if !slices.Equal(keys, wantKeys) {
				t.Errorf("%s: its keys are\n%s\nwant\n%s", where, strings.Join(keys, " "), strings.Join(wantKeys, " "))
			}
			if strings.HasPrefix(got[i], `{"parentUuid":`) != strings.HasPrefix(line.kept, `{"parentUuid":`) {
				t.Errorf("%s: it begins %.24q, where it began %.24q", where, got[i], line.kept)
			}
		}
	}
}

// recordKeys is every key of a record's line, at every depth, as its path from
// the record (`/attachment/entries/0/name`) in the order written, and the
// value of each of the record's own keys as written, the last where a key is
// written twice.
func recordKeys(t *testing.T, line string) ([]string, map[string]string) {
	t.Helper()
	var keys []string
	top := map[string]string{}
	var walk func(raw json.RawMessage, path string) error
	walk = func(raw json.RawMessage, path string) error {
		switch wireKind(raw) {
		case "an object":
			return eachKey(raw, func(name []byte, value json.RawMessage, _ int) error {
				at := path + "/" + string(name)
				keys = append(keys, at)
				if path == "" {
					top[string(name)] = string(value)
				}
				return walk(value, at)
			})
		case "a list":
			n := 0
			return eachElement(raw, func(element json.RawMessage, _ int) error {
				n++
				return walk(element, path+"/"+strconv.Itoa(n-1))
			})
		}
		return nil
	}
	if err := walk(json.RawMessage(line), ""); err != nil {
		t.Fatalf("%.120s does not read: %v", line, err)
	}
	return keys, top
}

// untarOf is every file a gzipped tar holds, by its name.
func untarOf(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("the tar does not read: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(body)
	}
}
