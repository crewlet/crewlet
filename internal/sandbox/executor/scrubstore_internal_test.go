package executor

import (
	"bytes"
	"strings"
	"testing"
)

// storePage is a stand-in for a database page: binary bytes with text cells
// among them, each found by its offset and length alone.
func storePage(cells ...string) []byte {
	var b bytes.Buffer
	for i, cell := range cells {
		b.Write([]byte{0x0d, 0x00, byte(i), 0xff, 0x00, 0x81, 0x7f})
		b.WriteString(cell)
		b.Write([]byte{0x00, 0x00, 0xfe})
	}
	return b.Bytes()
}

// A database member keeps its length through the scrub, byte for byte where
// nothing is taken out: a SQLite file places every record by offset and
// length, so a marker of another length would break each page after it. The
// engine's value and a secret's shape are both gone, each written over by a
// marker cut or padded to the length it replaces.
func TestADatabaseMemberKeepsItsLengthThroughTheScrub(t *testing.T) {
	const value = "engine-put-this-value-in-the-box-0123"
	page := storePage("a note before", "the value "+value+" in a cell", "a key "+shapedKey+" kept", "after")
	var out bytes.Buffer
	if err := rewriteStore(&out, bytes.NewReader(page), newScrubber([]string{value}), pieceGate{}); err != nil {
		t.Fatalf("rewriteStore: %v", err)
	}
	got := out.Bytes()
	if len(got) != len(page) {
		t.Fatalf("the member is %d bytes after the scrub, %d before", len(got), len(page))
	}
	for _, secret := range []string{value, shapedKey} {
		if bytes.Contains(got, []byte(secret)) {
			t.Errorf("the scrubbed member still holds %q", secret)
		}
	}
	at := bytes.Index(page, []byte(value))
	if !strings.HasPrefix(scrubMarker, string(got[at:at+len(value)])) &&
		!strings.HasPrefix(string(got[at:at+len(value)]), scrubMarker) {
		t.Errorf("the value's place holds %q, not the engine's marker fitted to it", got[at:at+len(value)])
	}
	for i := range page {
		inValue := i >= at && i < at+len(value)
		k := bytes.Index(page, []byte(shapedKey))
		inKey := i >= k && i < k+len(shapedKey)
		if !inValue && !inKey && got[i] != page[i] {
			t.Fatalf("byte %d changed from %#x to %#x outside every secret", i, page[i], got[i])
		}
	}
}

// A marker is fitted to the stretch it stands for: cut where it is longer,
// padded where it is shorter, the same length either way.
func TestAFittedMarkerIsTheLengthItReplaces(t *testing.T) {
	marker := []byte("[REDACTED:x]")
	for _, n := range []int{1, 5, len(marker), len(marker) + 9} {
		got := fitMarker(marker, n)
		if len(got) != n {
			t.Errorf("fitMarker(%q, %d) is %d bytes", marker, n, len(got))
		}
		if !bytes.HasPrefix(marker, got) && !bytes.HasPrefix(got, marker) {
			t.Errorf("fitMarker(%q, %d) = %q, neither a cut of the marker nor the marker padded", marker, n, got)
		}
	}
	if !bytes.Equal(marker, []byte("[REDACTED:x]")) {
		t.Errorf("fitMarker wrote into the marker it was handed: %q", marker)
	}
}
