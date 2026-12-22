package executor

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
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

// scrubbedBlob is v scrubbed as a blob, and as a text, whose markers nothing
// cuts.
func scrubbedBlob(t *testing.T, v string) (blob, text string) {
	t.Helper()
	s, buffers := newScrubber(nil), redact.NewStageBuffers(1)
	b, err := scrubStoreBlob(t.Context(), []byte(v), s, &storeMarkers{of: map[string]int{}}, buffers)
	if err != nil {
		t.Fatal(err)
	}
	x, err := scrubStoreValue(t.Context(), []byte(v), s, &storeMarkers{of: map[string]int{}}, buffers)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), string(x)
}

// fieldsIn is every field of v ([fieldWalk]).
func fieldsIn(v string) []span {
	var all []span
	w := fieldsOf([]byte(v))
	for f, ok := w.next(); ok; f, ok = w.next() {
		all = append(all, f)
	}
	return all
}

// A SECRET AT A FIELD'S END LEAVES THE REST OF ITS MESSAGE AS IT WAS: every
// frame stays, and every other field's text, or a harness drops the message
// without a word. It is gone wherever it stood, one in the next field too.
//
// Mutation: cut no marker, or leave the next field unread once one is cut, and
// a case fails.
func TestASecretAtAFieldsEndLeavesTheRestOfItsMessage(t *testing.T) {
	t.Parallel()
	const after, more = "the answer's next part", " and more"
	ran := 0
	for _, sample := range storeSecrets(t) {
		secret := sample.text
		for name, c := range map[string]struct {
			v     string
			keeps []string
		}{
			"at a field's end":     {held(1, "it is ", secret) + held(2, after) + number(3, 7), []string{after}},
			"before a field's end": {held(1, "it is ", secret, more) + held(2, after), []string{more, after}},
			"in a nested message": {held(1, number(1, 4), held(2, "it is ", secret), number(3, 9)) + held(2, after),
				[]string{after}},
			"in two fields side by side": {held(1, secret) + held(2, secret) + held(3, after), []string{after}},
			"before a short field":       {held(1, secret) + held(2, "x") + held(3, "y") + held(4, after), []string{after}},
			"before a binary field":      {held(1, secret) + held(2, "\x00\xff\xfe") + held(3, after), []string{"\x00\xff\xfe", after}},
		} {
			blob, text := scrubbedBlob(t, c.v)
			if strings.Contains(blob, sample.end) {
				t.Errorf("%s %s: the secret is left: %q", sample.name, name, blob)
			}
			before, now := fieldsIn(c.v), fieldsIn(blob)
			if len(before) == 0 || !slices.Equal(before, now) {
				t.Errorf("%s %s: the message's fields are %v, want %v: %q", sample.name, name, now, before, blob)
			}
			for _, kept := range c.keeps {
				if _, alone := scrubbedBlob(t, secret+kept); kept == more && !strings.Contains(alone, more) {
					continue // the shape's own words go on
				}
				if !strings.Contains(blob, kept) {
					t.Errorf("%s %s: %q is gone: %q", sample.name, name, kept, blob)
				}
				if !strings.Contains(text, kept) {
					ran++
				}
			}
		}
	}
	if ran == 0 {
		t.Error("no case kept a field that a scrub with nothing cut loses")
	}
}

// WHAT IS NOT SURELY A MESSAGE IS SCRUBBED AS A TEXT, no marker cut: a text
// that reads as a message, whole or as a message's field, and a message cut off
// before its last byte.
//
// Mutation: read a text's own bytes as fields, or cut in what reads as a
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
	cut := 0
	for _, secret := range storeSecrets(t) {
		whole := held(1, "it is ", secret.text) + held(2, "x") + held(3, "y") + held(4, "the answer's next part")
		if blob, text := scrubbedBlob(t, whole); blob != text {
			cut++
		}
		blob, text := scrubbedBlob(t, whole[:len(whole)-3])
		if blob != text || strings.Contains(blob, secret.end) {
			t.Errorf("a message cut off after a %s is scrubbed to %q, want %q", secret.name, blob, text)
		}
	}
	if cut == 0 {
		t.Error("no marker of a whole message is cut, so none of one cut off could be")
	}
}

// CUTTING A MARKER FINDS NO LESS IN ANY FIELD: each byte of the field a marker
// began in that it covers where nothing cuts it is covered where it is cut, and
// no secret is left that it takes out, over every blob of the stores this package's
// tests hold and over messages of random fields with secrets among them. A
// blob scrubbed twice is as it was scrubbed once.
//
// Mutation: cut a marker at the first byte that is no letter, keep what follows
// one unread, or stop after the first pass, and this goes red.
func TestCuttingAMarkerFindsNoLessInAnyField(t *testing.T) {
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
	for name, v := range blobs {
		blob, text := scrubbedBlob(t, v)
		for _, secret := range secrets {
			if strings.Contains(blob, secret.end) && !strings.Contains(text, secret.end) {
				t.Errorf("%s: the end of a %s is left in %.300q", name, secret.name, blob)
				break
			}
		}
		if again, _ := scrubbedBlob(t, blob); again != blob {
			t.Errorf("%s: scrubbed again it is %.300q, want %.300q", name, again, blob)
		}
		fields := fieldsIn(v)
		covered := make([]bool, len(v))
		for _, m := range markersIn(v, blob) {
			for i := m.from; i < m.to; i++ {
				covered[i] = true
			}
		}
		for _, m := range markersIn(v, text) {
			for _, f := range fields {
				if f.from <= m.from && m.from < f.to && slices.Contains(covered[m.from:min(m.to, f.to)], false) {
					t.Errorf("%s: of its field %v, bytes %v are kept in part, and were taken out", name, f, m)
				}
			}
		}
	}
}

var storeMarker = regexp.MustCompile(`\[r[0-9]+\]\**|\*+`)

// markersIn are the markers a scrub put in now, was scrubbed. A marker is found
// by its form: a byte of its own can be the very one it stands for (`ya29` and
// `[r2]` share their third).
func markersIn(was, now string) []span {
	var all []span
	for _, m := range storeMarker.FindAllStringIndex(now, -1) {
		if was[m[0]:m[1]] != now[m[0]:m[1]] {
			all = append(all, span{m[0], m[1]})
		}
	}
	return all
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
