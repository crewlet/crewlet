package executor

import (
	"bytes"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A RECORD THE RUN'S SCRIPT CANNOT READ IS SAID, NEVER PASSED OVER. Most
// harnesses' spend and count are read in the box's own shell, which has no
// refusal of its own ([refusedRecord] reads a box read's), so each such read
// goes through [unreadRecordShell], whose one line ([unreadRecordMark]) leaves
// the spend marked short, the piece named and a cap unheld
// ([decodedStream.unread]). A LINK IS REFUSED from the harness's own directory
// of records down: no harness makes one, a box read is held to the home where a
// shell's is not, and `find` enters none, so what it hides would go unsaid.
// Above that directory (a home on a mounted volume) one is followed. A LENGTH
// the launch could not count is none saved, and what it bounds is said unread:
// an earlier run's spend would be charged as this one's.

// unreadRecordMark is the line a script writes for a record it could not read.
const unreadRecordMark = `{"type":"crewlet.record_unread"}`

// unreadRecordERE matches [unreadRecordMark] alone on its line, for the
// `grep -E` a script filters a record through.
const unreadRecordERE = `^[{]"type":"crewlet[.]record_unread"[}]$`

// wrapRecordLines is the sed that writes each line of a record it is handed
// between head and a closing brace, and [unreadRecordMark] as it is. head is the
// text of a JSON object's opening, with no slash, quote or ampersand of sed's.
func wrapRecordLines(head string) string {
	return `sed -e '/^` + unreadRecordMark + `$/b' -e 's/^/` + head + `/' -e 's/$/}/'`
}

// unreadRecordShell defines, for a script's parts that read a record:
// crunread, which says one unread; crplain, whether $1 is a plain file the box
// may read, never a link, nor a pipe an open would wait on; crthere, whether
// something stands at $1 or its absence cannot be told, a directory above it
// being closed; and crrecord and crrecords, whether the record $1, or the
// directory of them, may be read, saying it unread where it is there and may
// not. One that is not there is no record, and says nothing. crdirect says $1
// unread where it is a link; crunder, whether $2 is under $1 by no link;
// crwhole, whether the tree $1, where there is one, can be listed whole, every
// directory in it open; and crlisted says a record of it unread where it
// cannot, or holds a link. crpast writes the lines of $2 past the first $1, as
// [linesPast] does, and says a read that failed.
const unreadRecordShell = `crunread() { printf '\n%s\n' '` + unreadRecordMark + `'; }
crplain() { [ -f "$1" ] && [ ! -L "$1" ] && [ -r "$1" ]; }
crthere() { crp=$1; while [ ! -e "$crp" ] && [ ! -L "$crp" ]; do case $crp in /*/*) crp=${crp%/*};; *) return 1;; esac; done; [ "$crp" = "$1" ] || [ ! -x "$crp" ]; }
crrecord() { if crplain "$1"; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
crdirect() { [ ! -L "$1" ] || { crunread; return 1; }; }
crunder() { crp=$2; while [ "$crp" != "$1" ]; do [ ! -L "$crp" ] || return 1; crp=${crp%/*}; done; }
crwhole() { ! crthere "$1" || find "$1" > /dev/null 2>&1; }
crlisted() { if crp=$(find "$1" -type l 2> /dev/null) && [ -z "$crp" ]; then return 0; fi; crunread; }
crpast() { if [ "$1" = 0 ]; then cat "$2" || crunread; else { tail -n +"$1" "$2" || crunread; } | tail -n +2; fi; }
crrecords() { if [ -d "$1" ] && [ ! -L "$1" ] && [ -r "$1" ] && [ -x "$1" ]; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
`

// saysUnreadRecord reports whether line is [unreadRecordMark].
func saysUnreadRecord(line []byte) bool {
	return string(bytes.TrimSpace(line)) == unreadRecordMark
}

// spendsBesideRecords is a decoder whose run's spend may be whole without the
// records its script appends: wholeSpend says it is, so a record unread leaves
// its count short and not its spend.
type spendsBesideRecords interface{ wholeSpend() bool }

// unreadGap is gap and why, the decoder's own, of a stream that said a record
// of the run unread: what the decoder charged is short by it.
func unreadGap(dec Decoder, spent *runSpend, gap types.SpendGap, why types.SpendGapWhy) (types.SpendGap,
	types.SpendGapWhy) {
	if w, ok := dec.(spendsBesideRecords); ok && w.wholeSpend() {
		return gap, why
	}
	if spent == nil {
		spent = &runSpend{}
	}
	return shortBy(*spent, types.SpendWhyRecordRefused)
}
