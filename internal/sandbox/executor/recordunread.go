package executor

import (
	"bytes"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RECORD THE RUN'S SCRIPT CANNOT READ IS SAID, NEVER PASSED OVER: a box's
// shell refuses none of its own, as a box read does ([refusedRecord]), so each
// read of one there goes through [unreadRecordShell], whose one line leaves the
// spend marked short, the piece named and a cap unheld ([recordMarks]). A LINK
// BELOW THE HARNESS'S OWN DIRECTORY OF RECORDS IS REFUSED, since no harness
// makes one. That directory itself, or one above it, may be a person's link and
// is followed, in the box: a run already writes its own records in place, so
// following it hands the run nothing new. ONLY WHAT MAY HOLD THE RUN'S RECORD
// IS JUDGED: one found, by itself and the directories down to it, and the whole
// tree only where none is, or a link an earlier run left elsewhere would mark
// every run after it. A LENGTH the launch could not count is none saved, and
// what it bounds is said unread: an earlier run's spend would be charged here.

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

// unreadRecordShell defines, for a script's parts that read a record: crunread,
// which says one unread; crplain, whether $1 is a plain file the box may read,
// no link nor a pipe an open would wait on; crthere, whether something stands at
// $1 or its absence cannot be told, a directory above it closed; and crrecord,
// crrecords and crroot, whether the record $1, a directory of them, or the
// harness's own of all, which may be a link, may be read, saying one that is
// there and may not. crdirect says $1 unread where it is a link; crunder,
// whether $2 is under $1 by no link; crwhole and crrootwhole, whether the tree
// $1, or the harness's own, can be listed whole where it is there; crlisted says
// the harness's own $1 unread where it cannot, or holds a link; and crpast
// writes the lines of $2 past the first $1, as [linesPast] does, and says a
// read that failed.
const unreadRecordShell = `crunread() { printf '\n%s\n' '` + unreadRecordMark + `'; }
crplain() { [ -f "$1" ] && [ ! -L "$1" ] && [ -r "$1" ]; }
crthere() { crp=$1; while [ ! -e "$crp" ] && [ ! -L "$crp" ]; do case $crp in /*/*) crp=${crp%/*};; *) return 1;; esac; done; [ "$crp" = "$1" ] || [ ! -x "$crp" ]; }
crrecord() { if crplain "$1"; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
crdirect() { [ ! -L "$1" ] || { crunread; return 1; }; }
crunder() { crp=$2; while [ "$crp" != "$1" ]; do case $crp in "$1"/*) ;; *) return 1 ;; esac; [ ! -L "$crp" ] || return 1; crp=${crp%/*}; done; }
crwhole() { ! crthere "$1" || find "$1" > /dev/null 2>&1; }
crrootwhole() { ! crthere "$1" || { [ -d "$1" ] && find -H "$1" > /dev/null 2>&1; }; }
crlisted() { if crp=$(find -H "$1" -type l 2> /dev/null) && [ -z "$crp" ]; then return 0; fi; crunread; }
crpast() { if [ "$1" = 0 ]; then cat "$2" || crunread; else { tail -n +"$1" "$2" || crunread; } | tail -n +2; fi; }
crroot() { if [ -d "$1" ] && [ -r "$1" ] && [ -x "$1" ]; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
crrecords() { if [ -d "$1" ] && [ ! -L "$1" ] && [ -r "$1" ] && [ -x "$1" ]; then return 0; fi; if crthere "$1"; then crunread; fi; return 1; }
`

// recordsDueMark and recordsReadMark are the lines a script that reads its run's
// records writes just before it launches its harness and once it has read every
// one. A STREAM WITH THE FIRST AND NOT THE SECOND is a script's that ended in
// between, so what the records state was never read: its run is marked as one
// with a record refused is, in its own words. A script that ended before its
// launch owes nothing, and neither does a runner whose script reads none.
const (
	recordsDueMark  = `{"type":"crewlet.records_due"}`
	recordsReadMark = `{"type":"crewlet.records_read"}`
)

// recordsDue and recordsRead are the shell that writes each: the second on a
// line of its own, whatever a record's last line left.
func recordsDue() string { return "printf '%s\\n' '" + recordsDueMark + "'\n" }

func recordsRead() string { return "printf '\\n%s\\n' '" + recordsReadMark + "'\n" }

// recordMarks is what a stream's own lines say of its run's records: one the
// script could not read, any it still owes a reading, and a request those
// records say was lost ([lostRequestMark]) or would be heard of
// ([lostHeardMark]), never answered ([unansweredMark]) or dropped for a newer
// message ([droppedMark]), a side request given up, or that could not be
// told ([sideMark]), and that no request was sent at all ([noneSentMark]).
type recordMarks struct {
	unread, due, lost, lostUnread, lostUnworded, lostHeard, unanswered, dropped, side, sideUnread, recallLogMissing, noneSent bool
}

// take reads line where it is one of the marks, which no decoder is handed.
func (m *recordMarks) take(line []byte) bool {
	switch string(bytes.TrimSpace(line)) {
	case unreadRecordMark:
		m.unread = true
	case recordsDueMark:
		m.due = true
	case recordsReadMark:
		m.due = false
	case lostRequestMark:
		m.lost = true
	case lostUnreadMark:
		m.lostUnread = true
	case lostUnwordedMark:
		m.lostUnworded = true
	case lostHeardMark:
		m.lostHeard = true
	case unansweredMark:
		m.unanswered = true
	case noneSentMark:
		m.noneSent = true
	case droppedMark:
		m.dropped = true
	case sideMark:
		m.side = true
	case sideUnreadMark:
		m.sideUnread = true
	case recallLogMissingMark:
		m.recallLogMissing = true
	default:
		return false
	}
	return true
}

// short is why the run's records were not read whole, as its reading says it
// and as its spend does, "" where they were.
func (m recordMarks) short() (sandbox.WithheldReason, types.SpendGapWhy) {
	switch {
	case m.unread:
		return sandbox.WithheldRefused, types.SpendWhyRecordRefused
	case m.due:
		return sandbox.WithheldUnreached, types.SpendWhyRecordUnreached
	}
	return "", ""
}

// unreadGap is the gap of a stream that said a record of the run unread, for
// short, whatever gap its decoder found: what it charged is short by the record.
func unreadGap(spent *runSpend, short types.SpendGapWhy) (types.SpendGap, types.SpendGapWhy) {
	if spent == nil {
		spent = &runSpend{}
	}
	return shortBy(*spent, short)
}
