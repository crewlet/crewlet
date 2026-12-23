package executor

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// held is a protobuf length-delimited field numbered n that holds parts.
func held(n uint64, parts ...string) string {
	body := strings.Join(parts, "")
	return string(binary.AppendUvarint(binary.AppendUvarint(nil, n<<3|2), uint64(len(body)))) + body
}

// number is a protobuf varint field numbered n.
func number(n, v uint64) string {
	return string(binary.AppendUvarint(binary.AppendUvarint(nil, n<<3), v))
}

// storeSecret is a sample of one of the redaction's shapes, and its last bytes,
// which nothing scrubbed holds.
type storeSecret struct{ name, text, end string }

// storeSecrets are the samples ([redacttest.Shapes]) a scrub takes the end of,
// standing alone.
func storeSecrets(t *testing.T) []storeSecret {
	t.Helper()
	var all []storeSecret
	for _, shape := range redacttest.Shapes() {
		s := storeSecret{name: shape.Name, text: shape.Sample, end: shape.Sample[max(0, len(shape.Sample)-8):]}
		if _, text := scrubbedBlob(t, s.text); !strings.Contains(text, s.end) {
			all = append(all, s)
		}
	}
	if len(all) < 10 {
		t.Fatalf("a scrub takes the end of %d of the redaction's samples, want ten or more", len(all))
	}
	return all
}

// fieldBuffers are the stage buffers these tests scrub through: a set of its own
// for each value takes most of its scrub.
var fieldBuffers = sync.OnceValue(func() *redact.StageBuffers { return redact.NewStageBuffers(4) })

// scrubbedBlob is v scrubbed as a blob, and as a text, whose markers cover all
// they match.
func scrubbedBlob(t *testing.T, v string) (blob, text string) {
	t.Helper()
	s, buffers := newScrubber(nil), fieldBuffers()
	b, err := scrubStoreBlob(t.Context(), []byte(v), "", s, &storeMarkers{of: map[string]int{}}, buffers)
	if err != nil {
		t.Fatal(err)
	}
	x, err := scrubStoreValue(t.Context(), []byte(v), "", s, &storeMarkers{of: map[string]int{}}, buffers)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), string(x)
}

// matches are the stretches of a text the redaction's markers stand for.
type matches []span

func (m *matches) WritePiece(_ []byte, from, to int, marker bool) error {
	if marker && to > from {
		*m = append(*m, span{from, to})
	}
	return nil
}

// framesOf is each field's framing in v, in order.
func framesOf(v string) []span {
	var all []span
	for w := framingOf([]byte(v)); w != nil; {
		frame, ok := w.next()
		if !ok {
			break
		}
		all = append(all, frame)
	}
	return all
}

// matchesIn are the stretches of text a redaction of it as one text covers.
func matchesIn(t *testing.T, text string) matches {
	t.Helper()
	found := &matches{}
	set, err := fieldBuffers().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stream := redact.NewPieceStream(found)
	stream.Resume(set)
	defer stream.Park()
	if _, err := stream.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	return *found
}

// holdsTheRule fails t unless v scrubbed as a blob is, byte for byte, a marker
// wherever a match covers it, of v read as one text or of one of its message's
// texts read on its own, and as it was everywhere else, its framing always. Scrubbed
// as a text, only the first reading's matches are markers. It answers how many bytes
// of framing the matches covered, which the scrub of a text stars and this one
// leaves.
func holdsTheRule(t *testing.T, name, v string) (left int) {
	t.Helper()
	const asWas, covered, framing = 0, 1, 2
	kind := make([]byte, len(v))
	cover := func(base int, found matches) {
		for _, m := range found {
			for i := base + m.from; i < base+m.to; i++ {
				kind[i] = covered
			}
		}
	}
	cover(0, matchesIn(t, v))
	textKind := bytes.Clone(kind)
	for _, f := range fieldsIn(v) {
		cover(f.from, matchesIn(t, v[f.from:f.to]))
	}
	for _, f := range framesOf(v) {
		for i := f.from; i < f.to; i++ {
			if kind[i] == covered {
				left++
			}
			kind[i] = framing
		}
	}
	blob, text := scrubbedBlob(t, v)
	for _, c := range []struct {
		as, got string
		kind    []byte
	}{{"a blob", blob, kind}, {"a text", text, textKind}} {
		if len(c.got) != len(v) {
			t.Errorf("%s: as %s it is %d bytes, want its own %d", name, c.as, len(c.got), len(v))
			continue
		}
		for from := 0; from < len(v); {
			to := from + 1
			for to < len(v) && c.kind[to] == c.kind[from] {
				to++
			}
			switch part := c.got[from:to]; {
			case c.kind[from] == covered && !ownMarker([]byte(part)):
				t.Errorf("%s: as %s, bytes %d..%d of a match are %.80q, want a marker", name, c.as, from, to, part)
			case c.kind[from] != covered && part != v[from:to]:
				t.Errorf("%s: as %s, bytes %d..%d are %.80q, want them as they were: %.80q", name, c.as, from, to, part, v[from:to])
			}
			from = to
		}
	}
	return left
}

// fieldsIn is what every field of v holds, a message's own fields in its place.
func fieldsIn(v string) []span {
	var all []span
	w := framingOf([]byte(v))
	if w == nil {
		return nil
	}
	at := 0
	for {
		frame, ok := w.next()
		if !ok {
			frame.from = len(v)
		}
		if frame.from > at {
			all = append(all, span{at, frame.from})
		}
		if at = frame.to; !ok {
			return all
		}
	}
}

// A SECRET AT A FIELD'S END LEAVES ITS MESSAGE'S FRAMING AS IT WAS, or a harness
// drops the message without a word: one in a nested message, one in two fields
// side by side, and one that is only asked for, its name the field's last words.
// It is gone wherever it stood, and what no match covers is as it was.
//
// Mutation: star the framing a match runs over, or leave a match's rest once it
// met framing, and a case fails.
func TestASecretAtAFieldsEndLeavesTheRestOfItsMessage(t *testing.T) {
	t.Parallel()
	const after, more = "the answer's next part", " and more"
	cases := map[string]string{}
	for _, asks := range []string{"password:", "password=", `{"password":`, "Password:\n"} {
		for n := uint64(1); n <= 20; n++ {
			cases[fmt.Sprintf("an answer ending in %q before field %d", asks, n)] = number(30, 1) +
				held(1, "now type your ", asks) + held(n, "now type your ", asks) + held(n, after)
		}
	}
	for _, sample := range storeSecrets(t) {
		secret := sample.text
		for name, v := range map[string]string{
			"at a field's end":           held(1, "it is ", secret) + held(2, after) + number(3, 7),
			"before a field's end":       held(1, "it is ", secret, more) + held(2, after),
			"in a nested message":        held(1, number(1, 4), held(2, "it is ", secret), number(3, 9)) + held(2, after),
			"in two fields side by side": held(1, secret) + held(2, secret) + held(3, after),
			"before a short field":       held(1, secret) + held(2, "x") + held(3, "y") + held(4, after),
			"before a binary field":      held(1, secret) + held(2, "\x00\xff\xfe") + held(3, after),
		} {
			cases[sample.name+" "+name] = v
			if blob, _ := scrubbedBlob(t, v); strings.Contains(blob, sample.end) {
				t.Errorf("%s %s: the secret is left: %q", sample.name, name, blob)
			}
		}
	}
	lost := 0
	for name, v := range cases {
		before := framesOf(v)
		if len(before) == 0 {
			t.Errorf("%s: %q is no message", name, v)
		}
		holdsTheRule(t, name, v)
		blob, text := scrubbedBlob(t, v)
		if now := framesOf(blob); !slices.Equal(before, now) {
			t.Errorf("%s: the message's framing is %v, want %v: %q", name, now, before, blob)
		}
		if !slices.Equal(before, framesOf(text)) {
			lost++
		}
	}
	if lost == 0 {
		t.Error("no case kept a message that a scrub of it as a text loses")
	}
}

// A MESSAGE'S FRAMING IS KEPT HOWEVER DEEP IT IS NESTED: the tag and length of the
// field after a secret, two to eight messages down, told by where the message was
// built to hold them and not by the scrub's own walk of it.
//
// Mutation: follow messages two deep alone.
func TestAMessagesFramingIsKeptHoweverDeepItIsNested(t *testing.T) {
	t.Parallel()
	const after = "the answer's next part"
	for depth := 2; depth <= 8; depth++ {
		lost := 0
		for _, sample := range storeSecrets(t) {
			v := number(1, 4) + held(2, "it is ", sample.text) + held(6, after)
			for range depth - 1 {
				v = number(1, 4) + held(3, v) + number(7, 9)
			}
			secret, next := strings.Index(v, sample.text), strings.Index(v, after)
			blob, text := scrubbedBlob(t, v)
			if blob[:secret] != v[:secret] || blob[next-2:next] != v[next-2:next] ||
				!strings.HasSuffix(blob, strings.Repeat(number(7, 9), depth-1)) {
				t.Errorf("%s, %d messages down: the framing is not as it was: %q", sample.name, depth, blob)
			}
			if strings.Contains(blob, sample.end) {
				t.Errorf("%s, %d messages down: the secret is left: %q", sample.name, depth, blob)
			}
			if text[next-2:next] != v[next-2:next] {
				lost++
			}
		}
		if lost == 0 {
			t.Errorf("%d messages down, no match ran over the next field's framing, so nothing was held", depth)
		}
	}
}

// EACH TEXT OF A MESSAGE IS ALSO READ ON ITS OWN, whatever stands before it: every
// sample alone in two fields, in quotes, and behind words, before a field that only
// asks for a value, and behind a number's letter, is gone from the message, whose
// framing is as it was. All the first reading takes is a marker still.
//
// Mutation: read the message once, or its texts with a line break for the framing
// between them, or in the first reading's place, and a case fails.
func TestEachTextOfAMessageIsAlsoReadOnItsOwn(t *testing.T) {
	t.Parallel()
	alone := 0
	for _, sample := range storeSecrets(t) {
		for name, v := range map[string]string{
			"twice":                   held(1, sample.text) + number(3, 7) + held(8, sample.text),
			"twice in quotes":         held(1, `"`, sample.text, `"`) + number(3, 7) + held(8, `"`, sample.text, `"`),
			"twice behind words":      held(1, "it is ", sample.text) + number(3, 7) + held(8, "it is ", sample.text),
			"behind a text that asks": held(1, "now type your password:") + held(8, sample.text) + number(3, 7),
			"behind a letter":         number(3, 'a') + held(12, sample.text) + number(3, 7),
			"in a nested message":     held(1, sample.text) + held(2, number(1, 4), held(2, sample.text)),
		} {
			name = sample.name + " " + name
			holdsTheRule(t, name, v)
			blob, text := scrubbedBlob(t, v)
			if strings.Contains(blob, sample.end) {
				t.Errorf("%s: the message still holds the sample's end: %q", name, blob)
			}
			if strings.Contains(text, sample.end) {
				alone++
			}
			if now := framesOf(blob); !slices.Equal(framesOf(v), now) {
				t.Errorf("%s: the message's framing is %v, want %v", name, now, framesOf(v))
			}
			for _, m := range matchesIn(t, v) {
				for i := m.from; i < m.to; i++ {
					framed := slices.ContainsFunc(framesOf(v), func(f span) bool { return f.from <= i && i < f.to })
					if !framed && !strings.ContainsRune("*[]r0123456789", rune(blob[i])) {
						t.Fatalf("%s: byte %d, which the first reading takes, is %q", name, i, blob[i])
					}
				}
			}
		}
	}
	if alone == 0 {
		t.Error("the first reading took every sample, so nothing shows the second")
	}
	// Each text on its own, not with one line break for the framing between them: a
	// text that asks takes no word of the next.
	const asks, next = "now type your password:", "yesterday"
	v := held(1, asks) + held(8, next) + number(3, 7)
	blob, text := scrubbedBlob(t, v)
	if _, broken := scrubbedBlob(t, asks+"\n"+next); !strings.Contains(text, next) || strings.Contains(broken, next) {
		t.Errorf("read as a text it is %q, and its texts a line apart are %q: want %q in the first alone, or this "+
			"case shows no reading of a text on its own", text, broken, next)
	}
	holdsTheRule(t, "a text after one that asks", v)
	if !strings.Contains(blob, next) {
		t.Errorf("a text after one that asks: the message lost %q: %q", next, blob)
	}
}

// WHAT IS NOT SURELY A MESSAGE IS SCRUBBED AS A TEXT, no framing left: a text
// that reads as a message, whole or as a message's field, and a message cut off
// before its last byte.
//
// Mutation: read a text's own bytes as fields, or leave framing in what reads as a
// message only at its start, and a case fails.
func TestWhatIsNotSurelyAMessageIsScrubbedAsAText(t *testing.T) {
	t.Parallel()
	// "\n" and a printable length byte begin a field 1, so this is a text and a
	// message both; its second line's field begins inside the secret.
	first := "it is password=Zz9Kq7Wm3Xv5Tn1R/and/more"
	both := "\n" + string(rune(len(first))) + first + "\n!" + strings.Repeat("a", '!')
	if !readsAsMessage([]byte(both)) || !plainText([]byte(both)) {
		t.Fatalf("%q is not both a text and a message", both)
	}
	if f := fieldsIn(both); f != nil {
		t.Errorf("a text that reads as a message has the fields %v, want none", f)
	}
	if f := fieldsIn(held(2, both) + number(1, 1)); len(f) != 1 {
		t.Errorf("a field that is a text and reads as a message is the fields %v, want one", f)
	}
	if blob, text := scrubbedBlob(t, both); blob != text || strings.Contains(blob, "Zz9Kq7Wm3Xv5Tn1R") {
		t.Errorf("a text that reads as a message is scrubbed to %q, want %q", blob, text)
	}
	framed := 0
	for _, secret := range storeSecrets(t) {
		whole := held(1, "it is ", secret.text) + held(2, "x") + held(3, "y") + held(4, "the answer's next part")
		if blob, text := scrubbedBlob(t, whole); blob != text {
			framed++
		}
		blob, text := scrubbedBlob(t, whole[:len(whole)-3])
		if blob != text || strings.Contains(blob, secret.end) {
			t.Errorf("a message cut off after a %s is scrubbed to %q, want %q", secret.name, blob, text)
		}
	}
	if framed == 0 {
		t.Error("no whole message keeps framing a match ran over, so one cut off shows nothing")
	}
}

// A BLOB'S SCRUB TAKES OUT ALL A TEXT'S DOES BUT FRAMING, byte for byte
// ([holdsTheRule]): over every blob of the stores this package's tests hold, over
// messages of random fields with secrets among them, over each secret cut in
// some forty places into two fields, a key's lines in a field each with no END line, a key
// without its BEGIN line behind a password, and a line that reads as a message by
// chance, whose own bytes a field's number or varint then is.
//
// Mutation: end a marker where the field it begins in ends, or redact each field
// by itself, and this goes red.
func TestABlobsScrubTakesOutAllATextsDoesButFraming(t *testing.T) {
	t.Parallel()
	blobs := map[string]string{}
	for _, name := range []string{"agy-1.5.30.store", "header.store", "unique.store", "big-row.store"} {
		db := openStore(t, []byte(storeFixture(t, name)))
		tables, err := db.QueryContext(t.Context(), "SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE '%sqlite_%'")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for tables.Next() {
			var n string
			if err := tables.Scan(&n); err != nil {
				t.Fatal(err)
			}
			names = append(names, n)
		}
		if err := tables.Err(); err != nil {
			t.Fatal(err)
		}
		_ = tables.Close()
		for _, table := range names {
			for i, row := range rowsOf(t, db, table) {
				for j, v := range row {
					if b, ok := v.([]byte); ok && len(b) < 1<<20 {
						blobs[fmt.Sprintf("%s %s row %d col %d", name, table, i, j)] = string(b)
					}
				}
			}
		}
	}
	secrets, messages := storeSecrets(t), 0
	for name, v := range maps.Clone(blobs) {
		fields := fieldsIn(v)
		if len(fields) > 0 {
			messages++
		}
		// The same record with a secret as the end of each of its first fields.
		for i, f := range fields[:min(len(fields), 6)] {
			for _, secret := range secrets {
				if n := len(secret.text); f.to-f.from > n {
					blobs[fmt.Sprintf("%s, a %s ending field %d", name, secret.name, i)] = v[:f.to-n] + secret.text + v[f.to:]
				}
			}
		}
	}
	if messages == 0 {
		t.Error("no store the tests hold keeps a message in a blob")
	}
	r := rand.New(rand.NewPCG(3076, 1)) //nolint:gosec // a repeatable case, no secret
	for i := range 400 {
		blobs[fmt.Sprintf("random %d", i)] = randomMessage(r, secrets, 3)
	}
	for _, secret := range secrets {
		for at := 1; at < len(secret.text); at += 1 + len(secret.text)/40 {
			blobs[fmt.Sprintf("a %s cut at %d", secret.name, at)] = number(1, 1) + held(2, secret.text[:at]) +
				held(8, secret.text[at:]) + held(9, "the answer's next part")
		}
	}
	lines := strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj\n", 12)
	for _, n := range []uint64{1, 2, 4, 6, 9, 15} {
		key := number(30, 1) + held(n, "-----BEGIN PRIVATE "+"KEY-----\n")
		for line := range strings.Lines(lines) {
			key += held(n, line)
		}
		blobs[fmt.Sprintf("a key's lines in fields %d", n)] = key
	}
	blobs["a key without its BEGIN line behind a password"] = held(1, "\x00\x01password: Zz9Kq7Wm3Xv5Tn1R") +
		held(2, lines, "-----END PRIVATE "+"KEY-----\n")
	chances := 0
	for range 100000 {
		line := []byte("a\x07b password: Zz9Kq7Wm3Xv5Tn1R\n")
		for range r.IntN(30) {
			line = slices.Insert(line, r.IntN(4), byte(' '+r.IntN(0x5f))) //nolint:gosec // a printable byte
		}
		if framingOf(line) != nil {
			chances++
			blobs[fmt.Sprintf("by chance a message %d", chances)] = string(line)
		}
	}
	if chances == 0 {
		t.Error("no line read as a message by chance")
	}
	blobs["varints under a password"] = held(1, "password: Zz9Kq7") + number(9, 0x41) + number(10, 0x42) + number(11, 0x43) + held(2, "\x00")
	left := 0
	for name, v := range blobs {
		left += holdsTheRule(t, name, v)
	}
	if left == 0 {
		t.Error("no match ran over framing, so nothing shows it is left")
	}
}

// A BLOB IS REDACTED ONCE, WHATEVER A MATCH IN IT RUNS OVER: a message of
// thousands of short fields under one password allocates in proportion to the
// stretches its markers stand in, a stream's own once, and its framing is read
// field by field once for each message it is in. Not parallel, so what it counts is
// its own.
//
// Mutation: redact each field a match ran over again, or walk the framing from the
// start for each marker, and it goes red.
func TestABlobIsRedactedOnceWhateverAMatchRunsOver(t *testing.T) {
	const fields = 4000
	worst := number(1, 1) + held(8, "password: "+strings.Repeat("Zx8", 20)) + strings.Repeat(held(8, "!"), fields)
	left := holdsTheRule(t, "a password over short fields", worst)
	if left < fields {
		t.Fatalf("the password ran over %d bytes of framing, want past %d fields", left, fields)
	}
	s, buffers := newScrubber(nil), redact.NewStageBuffers(1)
	scrub := func(v string) float64 {
		return testing.AllocsPerRun(3, func() {
			if _, err := scrubStoreBlob(t.Context(), []byte(v), "", s, &storeMarkers{of: map[string]int{}}, buffers); err != nil {
				t.Fatal(err)
			}
		})
	}
	stream := scrub(number(1, 1) + held(8, "password: "+strings.Repeat("Zx8", 20)))
	if got, most := scrub(worst), 2*stream+4*fields; got > most {
		t.Errorf("a match over %d fields allocated %.0f times, want at most %.0f: a stream's own %.0f and four for each stretch",
			fields, got, most, stream)
	}
	walk, steps := framingOf([]byte(worst)), 0
	for at := range len(worst) {
		before := walk.at
		if _, ok := walk.reaching(at); !ok {
			break
		}
		if walk.at != before {
			steps++
		}
	}
	if want := len(framesOf(worst)); steps > want {
		t.Errorf("the framing was read in %d steps, want one for each of its %d fields", steps, want)
	}
}

// randomMessage is a message of one to six random fields, some of them messages
// down to depth more, some ending in, holding or being a secret.
func randomMessage(r *rand.Rand, secrets []storeSecret, depth int) string {
	var b bytes.Buffer
	for n := range 1 + r.IntN(6) {
		no := uint64(n + 1) //nolint:gosec // one to six
		words := strings.Repeat("some words ", r.IntN(16))
		secret := secrets[r.IntN(len(secrets))].text
		switch kind := r.IntN(8); {
		case kind == 0:
			b.WriteString(number(no, r.Uint64()))
		case kind == 1 && depth > 0:
			b.WriteString(held(no, randomMessage(r, secrets, depth-1)))
		case kind == 2:
			b.WriteString(held(no, words, secret, " ", words))
		case kind == 3:
			b.WriteString(held(no, "\x00\x01", secret))
		case kind < 6:
			b.WriteString(held(no, words, secret))
		default:
			b.WriteString(held(no, words))
		}
	}
	return b.String()
}
