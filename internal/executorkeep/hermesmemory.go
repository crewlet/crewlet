package executorkeep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
)

// HermesMemoryEntries is Hermes Agent's memory file (`memories/MEMORY.md` and
// `USER.md` under its home): entries joined by `\n§\n`, with no index. Hermes
// 0.23.3 reads a file as its pieces between delimiters, each stripped, the
// empty ones dropped and a repeated one kept once, first wins
// (tools/memory_tool_store.py:26,248,702-704 at v0.23.3, read), so a hand
// edit's blank pieces and a bare `§` load clean (measured). An entry is one
// piece, keyed by a digest of its stripped text, since an entry has no name of
// its own; a blank piece rides with the entry before it, or opens the file
// under the empty key. A piece repeating another's text is a copy the format
// does not key ([ErrUnsplit]): Hermes loads it once, and a merge by entry
// would have two keys for one memory.
var HermesMemoryEntries Format = hermesMemoryEntries{}

type hermesMemoryEntries struct{}

// hermesEntryDelimiter is what Hermes joins a file's entries with.
const hermesEntryDelimiter = "\n§\n"

// hermesEntryKeyHex is how many hex digits of an entry's digest key it: 64
// bits, past any collision a seat's few hundred entries could meet.
const hermesEntryKeyHex = 16

func (hermesMemoryEntries) Name() string { return "hermes_memory_entries" }

// KeyedByText marks the format [TextKeyed].
func (hermesMemoryEntries) KeyedByText() {}

func (hermesMemoryEntries) Split(content string) ([]Entry, error) {
	var out []Entry
	seen := map[string]bool{}
	for i, piece := range strings.Split(content, hermesEntryDelimiter) {
		text := HermesStrip(piece)
		if i == 0 {
			// utf-8-sig: Hermes reads past a leading byte-order mark.
			text = HermesStrip(strings.TrimPrefix(piece, "\uFEFF"))
		}
		switch {
		case text == "" && len(out) == 0:
			out = append(out, Entry{Text: piece})
		case text == "":
			out[len(out)-1].Text += hermesEntryDelimiter + piece
		default:
			sum := sha256.Sum256([]byte(text))
			key := hex.EncodeToString(sum[:])[:hermesEntryKeyHex]
			if seen[key] {
				return nil, fmt.Errorf("two of the file's pieces hold one entry's text (key %s)", key)
			}
			seen[key] = true
			out = append(out, Entry{Key: key, Text: piece})
		}
	}
	return out, nil
}

// Join is the entries joined by the delimiter, as Hermes writes them.
func (hermesMemoryEntries) Join(entries []Entry) string {
	texts := make([]string, len(entries))
	for i, e := range entries {
		texts[i] = e.Text
	}
	return strings.Join(texts, hermesEntryDelimiter)
}

// HermesStrip is s without the leading and trailing characters Python's
// str.strip takes: Unicode white space and the separators U+001C to U+001F.
func HermesStrip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}
