package executor

import (
	"bytes"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A RECORD THE RUN'S SCRIPT CANNOT READ IS SAID, NEVER PASSED OVER. Most
// harnesses' spend and count are read off files their script appends to its
// stream, or asks the box for ([storeCounted]), in the box's own shell, which
// has no refusal of its own ([refusedRecord] reads a box read's). So every
// such read goes through [unreadRecordShell], which says a file or directory
// that stands where the record is looked for and is no plain readable one:
// one line ([unreadRecordMark]) the collection reads the same for every
// harness ([decodedStream.unread]): the spend marked short, the piece named
// and a capped run's cap unheld.

// unreadRecordMark is the line a script writes for a record it could not read.
const unreadRecordMark = `{"type":"crewlet.record_unread"}`

// unreadRecordShell defines, for a script's parts that read a record:
// crunread, which says one unread; crplain, whether $1 is a plain file the box
// may read, never a link, nor a pipe an open would wait on; crthere, whether
// something stands at $1 or its absence cannot be told, a directory above it
// being closed; and crrecord and crrecords, whether the record $1, or the
// directory of them, may be read, saying it unread where it is there and may
// not. One that is not there is no record, and says nothing. crlisted, for a
// record no listing of $1's tree found, says it unread where the tree cannot
// be listed whole, a directory in it being closed.
const unreadRecordShell = `crunread() { printf '\n%s\n' '` + unreadRecordMark + `'; }
crplain() { [ -f "$1" ] && [ ! -L "$1" ] && [ -r "$1" ]; }
crthere() { crp=$1; while [ ! -e "$crp" ] && [ ! -L "$crp" ]; do case $crp in /*/*) crp=${crp%/*};; *) return 1;; esac; done; [ "$crp" = "$1" ] || [ ! -x "$crp" ]; }
crrecord() { if crplain "$1"; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
crlisted() { find "$1" > /dev/null 2>&1 || crunread; }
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
