package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// heldNone marks a home file held as none: the home had no such file, so
// putting it back removes the run's. An empty file is held as an empty copy,
// and comes back empty. WHERE A LINK LEADING NOWHERE STOOD THERE, THE MARK HOLDS
// WHERE IT LED, and putting it back makes that link again: written through, it
// would create the file it names, which nobody could tell from the home's own.
const heldNone = ".none"

// heldPart is a home file's copy while it is made, beside held and moved
// over it whole: a copy cut short (a full disk, a SIGKILL mid-cp) is never
// held, so a put-back never writes part of the person's file over the whole.
// Every put-back removes one left behind.
const heldPart = ".tmp"

// heldTarget and heldToken are a shared hold's records beside held
// ([holdHomeAt]): the file live leads to, and the run's token, which names its
// entry among the holders. Written before the entry is made, so a run killed
// at any point is put back by the next ([putBackHome]). Without the target or
// the place ([heldPlace]) no hold is looked for, and the run's entry is left to
// its lease ([heldReap]).
const (
	heldTarget = ".target"
	heldToken  = ".token"
)

// heldPlace ends the name of the record, beside held, of where the home file lay
// ([homePlaces]): its own path, the link it was, "" for none, and the file, a line each; a
// link leading nowhere is a file of its own there, its path in both.
// Touched each minute ([heldRefresh]), it is the run's last sign of life where its entry is
// gone. THREE RULES DECIDE EVERY STEP OF A PUT-BACK, since a path may lead anywhere by then:
//
//   - A recorded path is acted on only while it is still that place, else it is somebody's.
//     With neither record nor target nothing is written or removed there: what is held is
//     kept in the run's own directory ([heldAside]).
//   - The run's own copy goes only once the person's bytes are seen back in place.
//   - The run's entry goes once the file is back, its own records after that, so a put-back cut
//     short is finished by the next.
const heldPlace = ".place"

// heldBegun marks, beside held, a put-back writing into a file that stands: made before its
// first byte, gone once its bytes and mode are back. Cut short (a full disk, a SIGKILL), what
// stands is a beginning of what is held, and such a beginning IN THE FILE THE MARK NAMES, by its
// number, is the put-back's to finish (`hcut`), however new; anything else is somebody's, a beginning
// in another file too: they took its last lines out, or all of them, and an empty text can only be
// told by its number, there being nothing of it to keep. Saved in place, theirs can't be told from a
// write cut short, so the piece is kept and named first (`hpiece`); few are, a small file being
// written in one go. It holds 1 before the colon where the write goes over an edit made since the
// run died (`hbeg`), for whoever finishes to say ([heldEdited]).
const heldBegun = ".begun"

// heldMoved ends the name of the record, beside held, of what is being moved aside ([homeTaken]),
// its path and the name it gets, a line each: written before the move and gone once it is dropped
// or named, so that the next clear names what a put-back killed in between left.
const heldMoved = ".moved"

// heldAside ends the name a put-back gives what it can neither leave in its place nor
// delete: a file somebody may have changed, or a copy with nowhere to go.
const heldAside = ".crewlet-kept"

// heldShared names, beside the file a home file leads to, the person's own
// copy every run holding that file shares (its .none where there is none), the
// holders' entries (.d) and their lock (.lock): two boxes' links, or homes,
// may lead to one file, and a copy of each run's own would hold the other
// run's bytes as the person's and put them back over the person's. They stand
// while a run holds the file, and a dead holder's entry until the next hold or
// put-back of the file drops it: the last to leave removes them.
const heldShared = ".crewlet-shared"

// heldDetailLimit bounds what a hold's or a put-back's shell said as its launch
// fails, in bytes: a line names a file or two, each path at most 4,096 bytes
// on Linux, and the last ends in what to do, which a readable line's bound
// ([transcriptDetailLimit]) cut off.
const heldDetailLimit = 9 << 10

// heldLockPoll, heldLockBreak and heldLockGiveUp pace a wait for a shared
// hold's lock, polled every tenth of a second. What holds it does a few
// copies of one file, so a lock whose
// holder (its content) has not changed in 30 s was left by a run killed holding
// it and is broken; one not had in 60 s fails the hold, naming the file. A clock
// tells of at most heldLockSeen of the 30 s: it goes on while a machine sleeps,
// whose holder is live as it wakes, so whoever breaks a lock saw it stand for the
// last two seconds itself.
const (
	heldLockPoll   = "0.1"
	heldLockBreak  = 300
	heldLockSeen   = heldLockBreak - 20
	heldLockGiveUp = 600
)

// heldRefreshSeconds and heldLapseSeconds are the lease of a shared hold's
// holder, on whatever host: its run's script touches its entry every minute
// while it lives ([heldRefresh]), and one untouched for three is dead
// ([heldReap]): it no longer keeps the person's own from going back, nor
// another text from a skill's name ([heldLeaseReap]). A minute costs a box one
// touch per held file; three ride out one missed touch plus the loop's own
// drift. No clocks need agree: now is the file system's own time too
// ([heldReapBy]). A run's life has no bound to lease by instead: a turn has a
// wall-clock cap only where a schedule's timeout_seconds sets one.
const (
	heldRefreshSeconds = 60
	heldLapseSeconds   = 3 * heldRefreshSeconds
)

// homeTarget is the shell setting the variable v to the file the home file
// the shell word live names leads to: through a link, its end missing too ([homeEnds]),
// or its directory resolved; empty where that can't be told. One command group, so that
// it runs whole or not at all behind a `||`.
func homeTarget(live, v string) string {
	return `{ ` + v + `=; if [ -L ` + live + ` ] && [ -e ` + live + ` ]; then ` + v + `=$(readlink -f -- ` + live + `) || ` + v + `=; ` +
		`elif [ -L ` + live + ` ]; then ` + dirUp + homeWhere + homeEnds + `hends ` + live + ` "$(readlink ` + live + `)"; ` + v + `=$hwt; else hta=` +
		live + `; if [ -d "${hta%/*}/" ]; then ` + v + `=$(cd -P "${hta%/*}/" && pwd -P) && ` + v + `=${` + v + `%/}/${hta##*/} || ` + v + `=; fi; fi; }`
}

// homeWhere is the shell function `hwhere PATH` setting hwp to PATH with the nearest directory
// above it that stands, hnd, resolved, a link at PATH itself not followed; "" where that can't be
// entered. It needs [dirUp].
const homeWhere = `hwhere() { dirup "$1"; while [ ! -e "$dru" ] && [ ! -L "$dru" ] && [ "$dru" != . ]; do dirup "$dru"; done; ` +
	`hnd=$dru hnc=${dru%/}; hwp=$(cd -P "$hnd" 2> /dev/null && pwd -P) || hwp=; [ -z "$hwp" ] || hwp=${hwp%/}${1#"$hnc"}; }; `

// homeDel is the shell function `hdel`, `rm` as its words have it where anything stands at a path they
// name, and nothing where none does. MOST OF WHAT A HOLD, A LAUNCH AND A PUT-BACK CLEAR AWAY IS NOT THERE,
// being what only a killed one leaves, and a program for each was a third of all that they start. A path
// in a directory that is missing, or closed to a look, is left to rm ([mayStand]).
const homeDel = `hdel() { for hdf in "$@"; do case $hdf in -*) continue;; esac; if ` + mayStand + `; then rm "$@"; return "$?"; fi; done; return 0; }; `

// homePlaces is the shell functions that judge a home file's place, by [homeWhere] and [homeEnds]:
//
//   - `hstill PATH` answers 0 where PATH is still the place it names, 2 where that can't be
//     looked at, 1 where it is another's; PATH "" is the one hwhere just found no place for.
//   - `hkept PATH` sets hqk to a name beside PATH that nothing had ([heldAside]), taken by an
//     empty file, so that nobody else is given it, where one can be made.
//   - `hlone FILE` closes FILE, set aside, to all but its owner, since it can hold what a run wrote there: a copy
//     of it where it has a second name, which keeps its mode unless none can be made. A link or a directory stays as it is; the hold's own
//     copy, which may yet go back, is closed only once moved (hown): killed between the two, it stays open unnamed.
//   - `hplace` records the place of "$l", held at "$h" ([heldPlace]), setting hwa, hwk and
//     hwt to its lines, and hwd where it is a link leading nowhere. A path no line can hold is
//     refused first (`hone`). A link another run takes away as it is read is looked at again.
const homePlaces = homeDel + dirUp + homeWhere + homeVia + `hstill() { if [ -n "$1" ]; then hwhere "$1"; [ "$hwp" != "$1" ] || return 0; fi; ` +
	`[ -n "$hwp" ] || [ ! -d "$hnd" ] || return 2; return 1; }; ` +
	`hhas() { [ -e "$1" ] || [ -L "$1" ]; }; hkept() { hqk=$1` + heldAside + ` hqn=0; ` +
	`while hhas "$hqk" || { ! ( set -C; printf '' > "$hqk" ) 2> /dev/null && hhas "$hqk"; }; do hqn=$((hqn+1)); hqk=$1` + heldAside + `.$hqn; done; }; ` +
	`hlone() { [ -f "$1" ] && [ ! -L "$1" ] || return 0; hlnk=$(ls -ldn -- "$1" 2> /dev/null) || hlnk=; hlnk=${hlnk#* }; hlnk=${hlnk#"${hlnk%%[! ]*}"}; ` +
	`case ${hlnk%% *} in ''|1|*[!0-9]*) ;; *) ( umask 077; hdel -f "$1.new"; cp "$1" "$1.new" && touch -c -r "$1" "$1.new" && mv -f "$1.new" "$1" ) 2> /dev/null && return 0; ` +
	`hdel -f "$1.new";; esac; chmod go= "$1" 2> /dev/null || :; }; ` +
	`hone() { case $1 in *"$hnl"*"$hnl"*) echo "crewlet: a file was not held: its path, or where that leads, holds a line break, so it cannot be held there. ` +
	`Give it a name without one: $l" >&2; exit 1;; esac; }; ` +
	`hplace() { hnl=$(printf '\n.'); hnl=${hnl%.}; hone "$l$hnl"; hwhere "$l"; hone "$(cd -P "$hnd" 2> /dev/null && pwd -P; echo .)"; hwa=$hwp hwk= hwt=$hwp hwd=; ` +
	`if [ -L "$l" ]; then hwk=$(readlink "$l" || :; echo .); hone "$hwk"; hwk=${hwk%.}; hwk=${hwk%"$hnl"}; ` +
	`[ -n "$hwk" ] || { hwi=$((${hwi:-0}+1)); [ "$hwi" -lt 5 ] || { echo "crewlet: $l was not held: where it leads kept changing" >&2; exit 1; }; hplace; return 0; }; ` +
	`if [ -e "$l" ]; then hwt=$(readlink -f -- "$l" 2> /dev/null || :; echo .); hone "$hwt"; hwt=${hwt%.}; hwt=${hwt%"$hnl"}; else hwd=1; fi; fi; ` +
	`{ { printf '%s\n%s\n%s\n' "$hwa" "$hwk" "$hwt"; [ -z "$hwk" ] || [ -n "$hwd" ] || ( hvia "$hwa" "$hwk" ); } > "$h` + heldPlace + `"; } 2> /dev/null || ` +
	`{ echo "crewlet: $l was not held: $h` + heldPlace + ` could not be written" >&2; exit 1; }; }; `

// homeVia is the shell function `hvia LINK TO` printing each further link on the way from the link at LINK, which
// reads TO: its path and what it reads, a line each. The last run's end makes one that a save made a file the link
// again too (`hzmid`). It stops at a ring, and at a name no line can hold.
const homeVia = `hvia() { hve=$1 hvt=$2 hvj=0 hnl=$(printf '\n.'); hnl=${hnl%.}; while [ "$hvj" -lt 40 ]; do hvj=$((hvj+1)); ` +
	`case $hvt in /*) hwhere "$hvt";; *) dirup "$hve"; hwhere "${dru%/}/$hvt";; esac; hve=$hwp; [ -n "$hve" ] && [ "$hve" != "$1" ] && [ -L "$hve" ] || return 0; ` +
	`hvt=$(readlink "$hve" && echo .) || return 0; hvt=${hvt%??}; case $hve$hvt in *"$hnl"*) return 0;; esac; printf '%s\n%s\n' "$hve" "$hvt"; done; }; `

// homeEnds is the shell function `hends LINK TO` setting hwt to the path the link at LINK, which
// reads TO, ends at, each link counted from its own directory. FOR A LINK WHOSE END IS MISSING:
// `readlink -f` may name nothing there, where the home's own path would then pass for the file, or
// a path counted from the working directory. "" where the end can't be told: links in a ring (back
// at LINK, or more than 40, Linux's own bound), or a directory closed to a look. A link another
// run takes away as it is read is the end.
const homeEnds = `hends() { hwt=$1 hwe=$2 hwj=0; while case $hwe in /*) hwhere "$hwe";; *) dirup "$hwt"; hwhere "${dru%/}/$hwe";; esac; ` +
	`hwt=$hwp; [ -L "$hwt" ]; do hwj=$((hwj+1)); { [ "$hwt" != "$1" ] && [ "$hwj" -lt 40 ]; } || { hwt=; return 0; }; ` +
	`hwe=$(readlink "$hwt" && echo .) || hwe=; hwe=${hwe%??}; [ -n "$hwe" ] || return 0; done; return 0; }; `

// heldMade ends the name of the record, beside held, of the topmost directory a hold made for the
// home file ([holdHomeWith]), written before it is made; heldDirs, beside the shared copy, that of
// whichever run made it, for the last to end. It goes by `rmdir` alone, with those under it, once
// nobody holds the file ([homeMade]): with the person's file back in it, or a harness's, it stays.
const (
	heldMade = ".made"
	heldDirs = ".dirs"
)

// homeTaken is the shell functions that take away, under the lock beside it ("$k"), what stands at
// a path others may write. WHAT IS MOVED ASIDE WHILE THE LOCK IS OURS, AND STILL OURS AFTER, IS
// THIS PUT-BACK'S TO DROP OR KEEP, however long it stood still since; removed, or moved over, where
// it stands, it could be another's by then. `hours`: the lock is still the take's; where none can
// be had, nobody else has it either. `hlink COPY TO MARK` makes the missing file TO, over nothing
// there by then: by a hard link, or, where the file system has none, by an exclusive create, MARK
// made first ([heldBegun]). `haway PATH WHY THEN` moves PATH to a name of its own, hqk, recorded at
// "$haw" ([heldMoved]), and says so where it is kept (WHY and THEN); `hdrop PATH` removes it,
// a directory only where it is empty, and `hgive PATH` gives it back; else they name it (`hname`).
const homeTaken = `hours() { [ -z "${hln-}" ] || [ "$(cat "$k.lock" 2> /dev/null)" = "$hln" ] || ` +
	`{ [ -n "${hba-}" ] || echo "crewlet: the lock was broken from under the hold, so it stopped ($k.lock)" >&2; return 1; }; }; ` +
	// A directory made at TO by then takes the link into itself, and gives it back. The copy is
	// opened first: where it is gone, no empty file is made. 3 is what a file made here
	// and cut short answers, the only one that is this put-back's to remove. One that no longer
	// reads as the copy was saved since, and keeps the mode and the time that gave it.
	`hlink() { if ln "$1" "$2" 2> /dev/null; then [ -d "$2" ] || return 0; hdel -f "$2/${1##*/}"; return 1; fi; ` +
	`! hhas "$2" && [ -f "$1" ] || return 1; [ -z "${3-}" ] || hbeg "$3" "$2" || return 1; hlk=0; ` +
	// Marked again once it is there, and has a number.
	`( umask 077; set -C; { { [ -z "${3-}" ] || hbeg "$3" "$2"; } && { [ -z "${3+x}" ] || { hino "$2" && hzmark "$hin"; }; } && cat <&3 >&4 || exit 3; } 3< "$1" 4> "$2" ) 2> /dev/null || hlk=$?; [ "$hlk" != 3 ] || ! hours || hdel -f "$2"; [ "$hlk" = 0 ] && hours || return 1; ` +
	`hmode "$1"; ! hino "$2" || [ -L "$2" ] || ! hsame "$1" "$2" || { [ -z "$hmo" ] || [ -L "$2" ] || hzgive "$hmo" "$2" "$hin" 2> /dev/null || :; [ -L "$2" ] || ! hsame "$1" "$2" || [ -L "$2" ] || touch -c -r "$1" "$2" 2> /dev/null || :; }; return 0; }; ` +
	`hname() { ! hhas "$hqk" || { echo "crewlet: what stood at $1 is $hqk" >&2; hlone "$hqk"; hztake "$hqk"; }; [ -z "$haw" ] || hdel -f "$haw"; }; ` +
	`hgive() { if ! hhas "$1"; then if [ -f "$hqk" ] && [ ! -L "$hqk" ]; then ! hlink "$hqk" "$1" || hdel -f "$hqk"; elif [ -L "$hqk" ]; then ! hlin "$1" "$(readlink "$hqk")" || hdel -f "$hqk"; else mv -f "$hqk" "$1"; fi; fi; hname "$1"; }; ` +
	`haway() { hours || return 1; hkept "$1"; [ -L "$1" ] || [ ! -d "$1" ] || hdel -f "$hqk"; [ -z "$haw" ] || { printf '%s\n%s\n' "$1" "$hqk" > "$haw"; } 2> /dev/null || ` +
	`{ hdel -f "$haw"; [ -s "$hqk" ] || hdel -f "$hqk"; echo "crewlet: $1 is left as it stands: $haw could not be written" >&2; return 1; }; ` +
	`[ -z "${2-}" ] || echo "crewlet: $2. What stood there is $hqk, and it is $3" >&2; ` +
	`if mv -f "$1" "$hqk" 2> /dev/null; then if hours; then [ -z "${2-}" ] || { hlone "$hqk"; hztake "$hqk"; [ -z "$haw" ] || hdel -f "$haw"; }; return 0; fi; hgive "$1"; ` +
	`else [ -s "$hqk" ] || hdel -f "$hqk"; [ -z "$haw" ] || hdel -f "$haw"; fi; [ -z "${2-}" ] || hhas "$hqk" || echo "crewlet: $1 is left as it stands" >&2; return 1; }; ` +
	`hdrop() { if [ -d "$hqk" ] && [ ! -L "$hqk" ] && ! rmdir "$hqk" 2> /dev/null; then hname "$1"; else hdel -f "$hqk" "${haw:-$hqk}"; fi; return 0; }; `

// movedLeft is the shell naming what a put-back killed as it moved a file aside left of it
// ([heldMoved]), or removing the name it had only taken. So does the hold of a link leading nowhere,
// whose link this put-back makes again by its record: the one moved goes unsaid. So does a settings file
// nobody changed (hzspare), and one given back by a link (hgive), its other name left: closing that would
// close the file in its place.
const movedLeft = `hwo=; if [ -f "$haw" ] && [ ! -L "$haw" ]; then hqk=; { IFS= read -r hwo; IFS= read -r hqk; } < "$haw" || :; ` +
	`case $hqk in "$hwo` + heldAside + `"*) if hhas "$hwo" && [ -f "$hqk" ] && [ ! -L "$hqk" ] && [ ! -s "$hqk" ] || { hwas "$crn" && hleads "$hqk"; } || hzspare "$hqk" || { [ ! -L "$hqk" ] && [ ! -L "$hwo" ] && [ "$hqk" -ef "$hwo" ]; }; then hdel -f "$hqk" "$hqk.new"; ` +
	`elif hhas "$hqk"; then echo "crewlet: what stood at $hwo as a put-back was cut short is $hqk" >&2; hlone "$hqk"; hztake "$hqk"; fi;; esac; hdel -f "$haw"; fi; `

// homeMade is the shell functions for those records: `hmerge FROM TO STAGE` gives FROM's directory
// to TO, but where TO names one as high, and `hunmake DIR` removes the recorded file's directory
// ("$hwt", still its place) and those above it up to DIR, each while it is empty, or none where
// DIR is no directory above that file.
const homeMade = `hmerge() { [ -f "$1" ] && [ ! -L "$1" ] || return 0; if [ -f "$2" ] && [ ! -L "$2" ]; then hma=$(cat "$1") hmb=$(cat "$2"); ` +
	`[ -z "$hmb" ] || [ "${#hmb}" -gt "${#hma}" ] || return 0; fi; cp "$1" "$3" && hours && mv -f "$3" "$2"; }; ` +
	`hunmake() { [ -n "$1" ] || return 0; dirup "$hwt"; case $dru/ in "$1"/*) ` +
	`while { [ ! -e "$dru" ] || rmdir "$dru" 2> /dev/null; } && [ "$dru" != "$1" ]; do dirup "$dru"; done;; esac; return 0; }; `

// homePut is the shell reading that record for the put-back of "$crl", held at "$crh": hwa is
// the home's own path, hwk the link it was, hwt the file, hqa and hqt what `hstill` said of
// hwa and hwt; hqu, no record says where the file lay, so what the path leads to is
// somebody's (`hlost`). Its functions name their status: mksh's bare return is an EXIT trap's own.
//
//   - `hlived FILE`: written before a killed run's last sign of life; busybox's tie is not.
//   - `hled PATH` says where a link there leads, before it goes.
//   - `hput COPY NONE` gives the file back ([heldBack]), or keeps the run's copy (`hown WHY`).
//   - `hmine` ends the run's own copy, `hlast` once it is nobody else's; b is set while others hold "$k", "-" past its entry.
//     Given back from "$k" (hqb), the file is not read again: a write since then stays.
//   - `hrelink` makes the home's path the link again.
func homePut() string {
	// WHAT CHANGES WHAT A PATH IS, A FILE OR A LINK, HOLDS THE LOCK BESIDE THAT PATH from its look
	// to its move (`hlock PATH WHY`), where its directory takes one (`hlcan PATH`): a hold that
	// looked before looks again under it ([holdHomeWith]). What goes, goes aside first
	// ([homeTaken]). ONE LOCK AT A TIME: the file's is let go before the link's is asked for, so no
	// two runs wait for each other, and none is broken as its holder waits. One not had fails the
	// put-back, its records standing, so the next look finishes it.
	// `hpriv` gives a copy of the run's own back under the file's, for a hold that came once its directory took one.
	//
	// `hcut FILE`: FILE is what a put-back cut short had written of the person's own ([heldBegun]), read last, so
	// that nothing runs between that and what goes by it: with no number, an empty one alone. Asked again, it is
	// the same file as it read then (hpf): the mark names by then what stands there as the write begins.
	// `haside WHY` moves what stands at the file's place to a name of its own.
	place, own := `"$crh`+heldPlace+`"`, `{ [ -f "$crh" ] && [ ! -L "$crh" ]; }`
	return strings.NewReplacer("PLACE", place, "OWN", own, "SHARED", heldShared, "KEEPS", heldKeeps, "BEGUN", heldBegun,
		"STANDS", sharedStands(`"$hwt"`),
		"LOCK", heldLock("$crl $hlm")).Replace(
		`hbk=$crhBEGUN; hrd=; hlock() { hlm=$2 k=$1SHARED; LOCK; }; ` +
			`hlcan() { [ -n "$1" ] && dirup "$1" || return 1; [ -d "$dru" ] || { ! OWN && ! hwas "$crn"; } || mkdir -p "$dru" 2> /dev/null || :; ` +
			`[ -n "$hrd" ] || hrd=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$hrd" ] && [ -w "$dru" ] && ` +
			`{ printf '' > "$1SHARED.lockn.$hrd"; } 2> /dev/null && hdel -f "$1SHARED.lockn.$hrd"; }; ` +
			`hwa= hwk= hwt= hqa= hqt= hqb= hqu=; if [ -f PLACE ] && [ ! -L PLACE ]; then { IFS= read -r hwa; IFS= read -r hwk; IFS= read -r hwt; } < PLACE || :; fi; ` +
			`if [ -z "$hwa" ]; then hwhere "$crl"; hwa=$hwp hwk=; if [ -f "$crt" ] && [ ! -L "$crt" ]; then hwt=$(cat "$crt"); ` +
			`echo "crewlet: where $crl itself lay is no longer recorded, so only $hwt is put back" >&2; else hqu=1 hqa=1 hqt=1; fi; fi; ` +
			`[ -n "$hwt" ] || hwt=$hwa; [ -n "$hqu" ] || { hstill "$hwa" || hqa=$?; hstill "$hwt" || hqt=$?; }; ` +
			`hlived() { [ -n "${che-}" ] || return 0; hql=PLACE; [ -z "${o-}" ] || [ ! -f "$k.d/$o" ] || hql=$k.d/$o; [ -f "$hql" ] && [ "$hql" -nt "$1" ]; }; ` +
			`hcut() { [ -f "$hbk" ] && [ ! -L "$hbk" ] && [ -f "$1" ] && hsc=$(cat "$hbk") && hino "$1" && hsa=$(od -An -v -tx1 "$crh" 2> /dev/null) && hsb=$(od -An -v -tx1 "$1" 2> /dev/null) || return 1; ` +
			`[ "$hin" = "${hsc#*:}" ] || [ -z "${hsc#*:}$hsb" ] || return 1; [ -z "$hpc" ] || [ "$hpf" = "$hin:$hsb" ] || return 1; case $hsa in "$hsb"*) hed=${hsc%%:*} hpc=1 hpf=$hin:$hsb; return 0;; esac; return 1; }; hsince() { ! hlived "$1"; }; hpc=; ` +
			`hlost() { if ! OWN; then if hwas "$crn"; then hkept "$crh"; echo "crewlet: $crl was not put back: no record says where it lay, so what stands there may still be the run's. ` +
			`As it was before the run, a link to $hwv, it is $hqk, until this box is removed" >&2; hdel -f "$hqk"; ln -s -- "$hwv" "$hqk"; return "$?"; fi; [ ! -f "$crn" ] || [ ! -e "$crl" ] || echo "crewlet: $crl was not put back: no record says where it lay. There was none before the run, and what stands there may still be the run's" >&2; return 0; fi; ` +
			`hkept "$crh"; echo "crewlet: $crl was not put back: no record says where it lay, so what stands there may still be the run's. ` +
			`As it was before the run it is $hqk, until this box is removed" >&2; hlone "$crh"; mv -f "$crh" "$hqk" || return 1; return 0; }; ` +
			`haside() { dirup "$hwt"; if [ -w "$dru" ]; then haway "$hwt" "$1" "as it was before the run"; return "$?"; fi; [ -w "$hwt" ] || return 0; ` +
			`hcopy "$hwt" "$crp" || { hdel -f "$crp"; return 1; }; hkept "$crh"; ` +
			`echo "crewlet: $1. What stood there is $hqk, until this box is removed, and it is as it was before the run" >&2; hlone "$crp"; mv -f "$crp" "$hqk" || return 1; hztake "$hqk"; return 0; }; ` +
			`hput() { if [ -n "$hqu" ]; then hlost; return "$?"; fi; if [ -n "$hqt" ]; then hown "was not put back: $hwt is no longer the place it was taken from"; return "$?"; fi; ` +
			`if { [ -f "$1" ] || hwas "$2"; } && dirup "$hwt" && [ ! -d "$dru" ]; then hown "was not put back: the directory of $hwt cannot be made"; return "$?"; fi; if [ -n "${hzo-}" ]; then hback "$hwt" "$1" "$2" "$crl"; else hgiven "$hwt" "$1" "$2" "$crl"; fi; return "$?"; }; ` +
			`hown() { if ! OWN; then ! hwas "$crn" || echo "crewlet: $crl $1. Before the run it was a link to $hwv" >&2; return 0; fi; hqw=; if [ -z "$hqt" ] && hlcan "$hwt"; then hbt=$hwtSHARED.lockn.$hrd; hcopy "$crh" "$hbt" 2> /dev/null || ` +
			`{ hdel -f "$hbt"; echo "crewlet: $crl $1, and what it was before the run could not be kept beside it, so it is still held" >&2; return 1; }; ` +
			`hkept "$hwt"; else hkept "$crh"; hqw=", until this box is removed" hbt=$crh; fi; ` +
			`echo "crewlet: $crl $1. As it was before the run it is $hqk$hqw" >&2; mv -f "$hbt" "$hqk" || { [ -s "$hqk" ] || hdel -f "$hqk"; return 1; }; hlone "$hqk"; return 0; }; ` +
			`hmine() { [ -z "$hqb" ] || return 0; OWN || [ -f "$crn" ] || return 0; hzo=1; if [ -n "$b" ]; then if [ "$b$m" = 11 ] || { [ -f "$crn" ] && [ -e "$k` + heldNone + `" ]; } || hsame "$crh" "$k"; then ` +
			`[ "$b" != - ] || echo "crewlet: $crl was no longer held by the run, its entry gone, so nothing was written back" >&2; return 0; fi; ` +
			`hown "was no longer held by the run, and another holds it"; return "$?"; fi; ` +
			`if [ -n "$hqt" ]; then hput; return "$?"; fi; [ -z "$hzdir" ] || ! hzonly "$hwa" || return 0; ` +
			// LOOKED AT AGAIN where it was saved since, as `hgiven` does: this way settles nothing, so it takes its own look.
			`hzi=0 hzbo=${hzb-}; while :; do hzn= hzwz= hpc= hzq=0; hlast || hzq=$?; [ -n "$hzn" ] && [ -z "$hzwz" ] || break; hzi=$((hzi+1)); ` +
			`[ "$hzi" -lt 5 ] || { echo "crewlet: $crl was not put back: it kept changing" >&2; break; }; done; hdel -f "$crh` + heldLook + `"; hzd= hzb=$hzbo; return "$hzq"; }; ` +
			`hlast() { if OWN; then [ -e "$hbk" ] || ! hsame "$crh" "$hwt" || return 0; elif hwas "$crn"; then ! hleads "$hwt" || return 0; else [ -e "$hwt" ] || return 0; fi; ` +
			`hzlooks "$crh" "$hwt"; if hcut "$hwt"; then hput "$crh" "$crn"; return "$?"; fi; ` +
			`if [ -e "$hwt" ] && ! hlived "$hwt"; then echo "crewlet: $crl was no longer held by the run and has changed since it was last seen alive, so it stays as it stands" >&2; ` +
			`hown "stays as it stands"; return "$?"; fi; ` +
			`if [ -e "$hwt" ] && [ ! -L "$hwt" ]; then haside "$crl was no longer held by the run" || return 1; fi; ` +
			// Set aside by a copy where its directory takes no new name, it still stands, and is held to the look it had.
			`hhas "$hwt" || hzlooks "$crh"; ` +
			`hput "$crh" "$crn"; return "$?"; }; ` +
			heldByAny +
			`hpriv() { ( b= m= hll=; if [ -z "$hqt" ] && hlcan "$hwt"; then hlock "$hwt" "was not put back"; hll=1; ! hheld "$hwt" || b=-; fi; ` +
			`hly=0; ( if [ -n "$b" ]; then hmine; else hed=; [ ! -e "$hwt" ] || hcut "$hwt" || hlived "$hwt" || hed=1; hput "$crh" "$crn" && hznet; fi ) || hly=$?; ` +
			`[ -z "$hll" ] || { [ "$hly" != 0 ] || hours || hly=1; hlfree; }; exit "$hly" ); }; ` +
			// A PATH ANOTHER RUN HOLDS AS A FILE IS LEFT, and one whose file another run still uses by
			// that same path (its entry names it): that run makes the link as it ends. What a clear
			// finds there goes only where it reads as the person's own, else it is set aside. With the
			// place alone recorded, a hold that never held, nothing is made; nor for a link that led
			// nowhere (hwt is hwa), which went back as the file it was held as ([heldBack]).
			// One that has the path further on its way (its entry's lines past the fifth) is waited for over a plain
			// file there alone, which it may read still (`hzmid`): anything else, or nothing, is this end's to see to.
			`hqwaits() { { [ -f "$hwa" ] && [ ! -L "$hwa" ]; } || { hqe=; { IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; } < "$1" || :; [ "$hqe" = "$hwa" ]; }; }; ` +
			`hrelink() { [ -z "$hqu" ] || return 0; hwhere "$crl"; [ -n "$hqa" ] || [ "$hwp" = "$hwa" ] || { [ -z "$hwp" ] && [ -d "$hnd" ]; } || { hqe=$(readlink -f -- "$crl" 2> /dev/null) && { [ "$hqe" = "$hwa" ] || [ "$hqe" = "$hwt" ]; }; } || ` +
			`echo "crewlet: $crl no longer leads to $hwa, as it did before the run, and is left so" >&2; ` +
			`[ -n "$hwk" ] && [ "$hwt" != "$hwa" ] || return 0; OWN || [ -e "$crn" ] || [ -e "$crt" ] || [ -n "$hzlate" ] || return 0; [ -z "$hqa" ] || { echo "crewlet: $crl was not made the link to $hwk again that it was: its directory leads elsewhere by now" >&2; return 0; }; ` +
			`{ [ ! -L "$hwa" ] || [ "$(readlink "$hwa")" != "$hwk" ]; } || return 0; hlm="was not made the link to $hwk again that it was"; ` +
			`{ dirup "$hwa" && mkdir -p "$dru"; } 2> /dev/null && hlcan "$hwa" || { echo "crewlet: $crl $hlm" >&2; return 0; }; ( hlock "$hwa" "$hlm"; hly=0; ( ` +
			`if [ -L "$hwa" ] && [ "$(readlink "$hwa")" = "$hwk" ]; then exit 0; fi; ` +
			`[ -n "$hqt" ] || for hqf in "$hwtSHARED.d"/*; do [ -f "$hqf" ] && [ ! -L "$hqf" ] || continue; hqe=; ` +
			`! grep -qxF -e "$hwa" -- "$hqf" 2> /dev/null || ! hqwaits "$hqf" || { [ -n "${hzst-}" ] && { IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hql; } < "$hqf" && [ "$hqe" = "$crh" ] && [ "$hql" = "$crb" ]; } || { ` +
			`echo "crewlet: $crl $hlm yet: another run still uses it, and makes it the link as it ends if a plain file or nothing is there then" >&2; exit 0; }; done; ` +
			`hqk= hql= hqg= hqe=" Your own is $hwt"; hhas "$hwa" || [ "$hwo" = "$hwa" ] || hqg=1; if [ -L "$hwa" ]; then hql=$(readlink "$hwa"); hled "$hwa"; else for hqf in "$k.d"/*; do [ -e "$hqf" ] || continue; ` +
			`if [ ! -f "$k` + heldNone + `" ] || [ -L "$k` + heldNone + `" ]; then hzhand; if hztell; then echo "crewlet: $crl $hlm yet: another run holds it, and makes it the link as it ends if a plain file or nothing is there then" >&2; else echo "crewlet: $crl $hlm: another run holds it as a file.$hqe" >&2; fi; exit 0; fi; ` +
			// Its mark of none then says the link, for the last of them to make ([heldBack]).
			`{ printf '%s' "$hwk" > "$k.lockn.$hln" && hours && mv -f "$k.lockn.$hln" "$k` + heldNone + `"; } 2> /dev/null || { echo "crewlet: $crl $hlm" >&2; exit 1; }; ` +
			`echo "crewlet: $crl $hlm yet: another run holds it, and makes it the link as it ends if a plain file or nothing is there then" >&2; exit 0; done; fi; ` +
			`[ -n "${hzst-}" ] || ! hzled "$hwa" || exit 0; ` +
			// Saved since the look the hold's end has just had, it is for one more ([sharedRelease]).
			`! hzstays "$hwa" || exit 0; [ -z "${hzst-}" ] || ! hzplain || hzseen "$hwa" || exit 8; set --; if [ -e "$hwa" ] && [ ! -L "$hwa" ] && ! hzseen "$hwa"; then ` +
			`set -- "$crl was no link any more as the run that held it was over" "the link to $hwk again"; fi; ` +
			`hno() { echo "crewlet: $crl $hlm" >&2; exit "$1"; }; ` +
			`! hhas "$hwa" || haway "$hwa" "$@" || { [ ! -d "$hwa" ] || [ -L "$hwa" ] || ! hours || hno 0; hno 1; }; hzlaid; ` +
			`if hours && hlin "$hwa" "$hwk" && hours; then [ -z "$hqg" ] || echo "crewlet: $crl was deleted during the run, and is the link to $hwk again" >&2; [ -z "$hqk" ] || [ "$#" != 0 ] || ` +
			// What was moved aside is looked at once more: a file saved there since reads otherwise.
			`if [ -f "$hqk" ] && [ ! -L "$hqk" ] && ! hzseen "$hqk"; then hname "$hwa"; else [ ! -L "$hqk" ] || [ "$(readlink "$hqk")" = "$hql" ] || hled "$hwa" "$hqk"; hdrop "$hwa"; fi; exit 0; fi; hzlaid gone; ` +
			// The lock another's by now, this link is no longer theirs to find; what was moved aside is
			// then named, and given back while it is ours.
			`if hours; then [ -z "$hqk" ] || hgive "$hwa"; else [ ! -L "$hwa" ] || [ "$(readlink "$hwa")" != "$hwk" ] || hdel -f "$hwa"; ` +
			`[ -z "$hqk" ] || [ "$#" != 0 ] || hname "$hwa"; fi; hno 1 ) || hly=$?; hlfree; exit "$hly" ) || { [ "$?" != 8 ] || return 8; return 1; }; return 0; }; ` + homeRests)
}

// homeRests is the shell function `hrests [UPTO]` seeing to each further link on the way ([homeVia]), up to UPTO, the
// last first, for [homePut], whose words it is written in: one that is gone is made the link again as the home's path
// is, wherever that one lies by now, where the file is there and what the link led to, a link that leads nowhere among
// it. One that is another link or a directory by now is SOMEBODY'S OWN DOING, no run having written there, so it stays,
// and is named. One that is a file is `hzmid`'s, and one that is another run's own path that run's (`hrest LINK TO`).
// With hrm set none is made, the file being gone: that is said alone.
const homeRests = `hrests() { [ -n "$hwk" ] && [ -z "$hqu" ] && [ -f PLACE ] && { OWN || [ -e "$crn" ] || [ -e "$crt" ] || [ -n "$hzlate" ]; } || return 0; ` +
	`( hru=${1-}; { IFS= read -r hwt; IFS= read -r hwt; IFS= read -r hwt; hrn=; if [ -n "$hqt" ]; then hrn="$hwt lies elsewhere by now"; elif [ -n "${hrm-}" ] || ! hhas "$hwt"; then hrn="$hwt is gone"; fi; hrwalk; } < PLACE ); }; ` +
	`hrwalk() { IFS= read -r hqe && IFS= read -r hqk && [ "$hqe" != "$hru" ] || return 0; set -- "$hqe" "$hqk"; hrwalk || return 1; hrest "$1" "$2" < /dev/null; }; ` +
	`hrest() { if [ -L "$1" ]; then [ "$(readlink "$1")" != "$2" ] || return 0; elif [ -f "$1" ]; then return 0; fi; ` +
	`for hqf in "$hwtSHARED.d"/*; do [ -f "$hqf" ] && [ ! -L "$hqf" ] || continue; hqe=; { IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; IFS= read -r hqe; } < "$hqf" || :; [ "$hqe" != "$1" ] || return 0; done; ` +
	`if [ -L "$1" ]; then echo "crewlet: $1, a link to $2 as the run started, leads to $(readlink -f -- "$1" 2> /dev/null || readlink "$1") by now, and is left so" >&2; return 0; fi; ` +
	`if [ -e "$1" ]; then echo "crewlet: $1, a link to $2 as the run started, is no link any more, and is left so" >&2; return 0; fi; ` +
	`hlm="was not made the link to $2 again that it was"; hstill "$1" || { echo "crewlet: $1 $hlm: its directory leads elsewhere by now, or cannot be looked into" >&2; return 0; }; ` +
	`dirup "$1"; [ -d "$dru" ] || { echo "crewlet: $1 $hlm: its directory is gone" >&2; return 0; }; ` +
	`[ -z "$hrn" ] || { echo "crewlet: $1 $hlm: $hrn" >&2; return 0; }; ` +
	`case $2 in /*) hwhere "$2";; *) hwhere "${dru%/}/$2";; esac; [ -n "$hwp" ] && hhas "$hwp" || { echo "crewlet: $1 $hlm: ${hwp:-what it led to} is gone" >&2; return 0; }; ` +
	`if hheld "$1" && [ ! -f "$1SHARED` + heldNone + `" ]; then echo "crewlet: $1 $hlm: another run holds it as a file" >&2; return 0; fi; ` +
	`( hwa=$1 hwk=$2 crl=$1 hqa=; hrelink ); }; `

// heldByAny is the shell function `hheld FILE`: some run holds FILE.
const heldByAny = `hheld() { for hqf in "$1` + heldShared + `.d"/*; do [ ! -e "$hqf" ] && [ ! -L "$hqf" ] || return 0; done; return 1; }; `

// sharedStands is the shell test for a shared hold standing beside the file
// the shell word target names, lost parts included ([heldShared]).
func sharedStands(target string) string {
	k := `"` + strings.TrimSuffix(strings.TrimPrefix(target, `"`), `"`) + heldShared
	return `{ [ -e ` + k + `.d" ] || [ -e ` + k + `" ] || [ -L ` + k + `" ] || [ -e ` + k + heldNone + `" ] || [ -L ` + k +
		heldNone + `" ]; }`
}

// sharedGone is the shell removing the shared copy of the hold "$k" names, and its mark of none,
// the lock asked for before each ([heldOurs], saying failed); a settings file's records last
// ([heldRan]), since what stands beside a copy without them is taken for the person's.
func sharedGone(failed string) string {
	return `for f in "$k" "$k` + heldNone + `"; do hhas "$f" || continue; ` + heldOurs(failed) + `; ` + removeAny(`"$f"`) + `; done; hzgone`
}

// heldLock is the shell taking the lock of the shared hold "$k" names
// ([heldShared]), made holding the take's token ([heldPut]) and released as
// its subshell ends while it still holds that token ([heldFree]). A lock whose content X
// (one empty, unread or no name: "-") stood [heldLockBreak] polls is broken by
// one waiter alone: it claims the break by making "$k.lock.X", holding its token
// (past a claim holding C, made as long ago, its claimer killed, "$CLAIM.C": each
// name new), and renames its token over the lock while it still holds X, so the
// lock is never absent and a stale breaker finds X gone. A claim whose age is not
// read ([heldLockAge]) is passed when seen so twice, a break apart. A take whose token
// is not written (a full disk) fails at once where no lock stands, naming the
// write, as one not had in [heldLockGiveUp] polls does, saying failed.
func heldLock(failed string) string {
	// THE WINDOW the 30 s rule already assumes away: a holder stalled 30 s that
	// releases between a breaker's check of X and its rename has the next
	// waiter's take replaced, as a claimer only stalled has its claim passed.
	// Release's check-then-remove, and each re-read before a write or removal
	// ([heldOurs]) of what is not moved aside first ([homeTaken]), has the same
	// gap; a holder that resumes after its lock was broken and retaken finds
	// another token and stops. Past a shared copy's or an entry's removal there the
	// file keeps the other run's text, the person's own beside it, named; past the
	// look before the person's own is written, it holds that, whole ([heldBack]).
	// Each take removes the claims and the waiters' token files, never before: a
	// waiter whose file went fails its link or rename and waits on. A directory at
	// the lock or a claim, which either would go into, is neither taken nor broken.
	said := func(what string) string { return `{ echo "crewlet: ` + failed + `: ` + what + `" >&2; exit 1; }` }
	return heldLockFrom(`hlc=0 hlb=0 hls=`, said("$k.lockn.$hln could not be written"), said("$k.lock stayed taken"))
}

// heldLockNow is [heldLock] for a look that waits on nobody: it exits, saying
// nothing, where the lock stands taken or can't be written, but breaks one as
// old as a lease ([heldLapseSeconds], [heldLockAge]) that stands on as it is for
// what is left of the break ([heldLockSeen]), whose holder was killed.
func heldLockNow() string {
	return heldLockFrom(fmt.Sprintf(`hlc=%d hlb=0 hls=; if [ -e "$k.lock" ]; then %s; `+
		`if [ "$hrg" -ge %d ]; then hlr=$(cat "$k.lock" 2> /dev/null) || hlr=; hls=:$hlr hlb=%d hlc=%d; fi; fi`,
		heldLockGiveUp, heldLockAge(`"$k.lock"`), heldLapseSeconds, heldLockSeen, heldLockGiveUp-(heldLockBreak-heldLockSeen)), "exit 0", "exit 0")
}

// heldLockAge is the shell setting hrg to the age of the lock or a claim of it, at
// the shell word at, beside the take's own token file, written now ([heldReapBy]);
// hra is "" where no time of it was read.
func heldLockAge(at string) string {
	return `{ : > "$k.lockn.$hln"; } 2> /dev/null; ` + heldTime(`"$k.lockn.$hln"`) + `; hrw=$hra; ` + heldTime(at) + `; ` + heldAge
}

// heldLockFrom is [heldLock] beginning with its counts as start sets them, and
// running unwritten where a take's token is not written, taken where it gives
// up.
func heldLockFrom(start, unwritten, taken string) string {
	return heldPut + fmt.Sprintf(`hln=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$hln" ] || exit 1; %[7]s; hlh= hle=; `+
		`until [ -n "$hlh" ] || hlput "$k.lock" "$hln"; do `+
		`[ -z "$hlu" ] || [ -e "$k.lock" ] || %[4]s; `+
		`hlr=$(cat "$k.lock" 2> /dev/null) || hlr=; hlr=:$hlr; if [ "$hlr" != "$hls" ]; then hls=$hlr hlb=0; `+
		`elif [ "$hlb" -ge %[1]d ]; then hlr=${hls#:}; case $hlr in ''|*[!0-9A-Za-z_-]*) hlr=-;; esac; hlw=$k.lock.$hlr hlt=; while :; do `+
		`if hlput "$hlw" "$hln"; then hlt=$hlw; break; fi; hlv=$(cat "$hlw" 2> /dev/null) || hlv=; %[5]s; `+
		`case $hlv in ''|*[!0-9A-Za-z_-]*) hra=;; esac; case $hra in ''|*[!0-9]*) `+
		`case "|$hle|" in *"|$hlw|"*) hlw=$hlw.-; continue;; esac; hle="$hle|$hlw"; break;; esac; `+
		`[ "$hrg" -ge %[6]d ] || break; hlw=$hlw.$hlv; done; `+
		`if [ -n "$hlt" ]; then hlz=$(cat "$k.lock" 2> /dev/null) || hlz=; [ -f "$k.lock" ] && [ ":$hlz" = "$hls" ] && `+
		`printf '%%s' "$hln" > "$k.lockn.$hln" && mv -f "$k.lockn.$hln" "$k.lock" && hlh=1; hdel -f "$hlt" "$k.lockn.$hln"; fi; `+
		`hls= hlb=0; continue; fi; `+
		`[ "$hlc" -lt %[2]d ] || %[8]s; `+
		`sleep %[3]s; hlc=$((hlc+1)) hlb=$((hlb+1)); done; hdel -f "$k.lock".?* "$k.lockn".?*`,
		heldLockBreak, heldLockGiveUp, heldLockPoll, unwritten, heldLockAge(`"$hlw"`), heldLockBreak/10, start, taken)
}

// heldPut is the shell function `hlput FILE TEXT` making FILE, the lock or a
// claim of it ([heldLock]), hold TEXT, which names the take ("$hln"), failing
// where FILE stands or, hlu set, TEXT is not written: TEXT is written to
// "$k.lockn.<token>" and hard-linked to FILE, so FILE is never empty. A FILE
// holding TEXT though the link failed is the take's (an NFS client's link sent
// twice). Where a link beside the token file fails too while that file stands
// (another take's sweep may have removed it), the directory takes no hard link,
// and FILE is created exclusively, then written. THE WINDOW that leaves: a
// breaker whose view of an empty lock is 30 s old can rename its token over
// such a lock in the instant it is empty; its maker finds that as it reads it
// back, here and in [heldOurs].
const heldPut = homeDel + `hlput() { hlu=; [ ! -d "$1" ] || return 1; { printf '%s' "$2" > "$k.lockn.$hln"; } 2> /dev/null || ` +
	`{ hdel -f "$k.lockn.$hln"; hlu=1; return 1; }; ` +
	`if ln "$k.lockn.$hln" "$1" 2> /dev/null || [ "$(cat "$1" 2> /dev/null)" = "$2" ]; then hdel -f "$k.lockn.$hln"; return 0; fi; ` +
	`hlx=; [ -e "$1" ] || ln "$k.lockn.$hln" "$k.lockn.$hln.l" 2> /dev/null || ` +
	`[ -e "$k.lockn.$hln.l" ] || [ ! -e "$k.lockn.$hln" ] || hlx=1; hdel -f "$k.lockn.$hln" "$k.lockn.$hln.l"; ` +
	`[ -n "$hlx" ] && ( set -C; printf '%s' "$2" > "$1" ) 2> /dev/null && [ "$(cat "$1" 2> /dev/null)" = "$2" ]; }; ` + heldFree

// heldFree is the shell function `hlfree`, removing the lock while it holds the
// take's token, and the traps running it however the subshell ends, set before
// the take: a signal between the two would leave the lock. A signal runs it by
// name, again where it came during a release: one to the whole job kills the
// `cat` too, and an unread lock passes for another's. A SUBSHELL STARTED IN A
// SCRIPT'S EXIT TRAP CALLS IT AS A STEP ([sharedRelease]): there busybox runs no
// EXIT trap of its own, nor does bash inside a signal's trap, and mksh exits by
// that trap's status.
const heldFree = `hln=; hlfree() { trap - EXIT; ` +
	`[ -z "$hln" ] || [ "$(cat "$k.lock" 2> /dev/null)" != "$hln" ] || hdel -f "$k.lock"; hln=; }; ` +
	`trap hlfree EXIT; trap 'hlfree; exit 1' HUP INT TERM; `

// heldOurs is the shell stopping a hold under [heldLock] whose lock no longer
// holds its token (a waiter broke it, the hold stalled past [heldLockBreak]
// polls), saying failed, before a step that makes or removes the shared copy
// or writes the person's own back: a stalled hold never undoes another's.
func heldOurs(failed string) string {
	return `{ [ "$(cat "$k.lock" 2> /dev/null)" = "$hln" ] || { echo "crewlet: the lock was broken from under ` +
		`the hold, so it stopped: ` + failed + ` ($k.lock)" >&2; exit 1; }; }`
}

// heldReap is [heldReapKept] removing the last dead entry too.
func heldReap() string { return heldReapKept() + "; " + heldDeadGone() }

// heldReapKept is the shell, under the lock of the shared hold "$k" names, that
// sorts its entries: "$o"'s, where set, the run's own (m); each other one live
// (b) or dead (r), removed but for the last where none lives ([heldDeadGone]);
// hed stays set where the held file "$t" changed after every entry's last touch
// ([heldEdited]). An entry holds its holder's host, held path and box, a skill's version (a
// home file's line is empty), and the home path it holds the file by. The holder's
// token record at that path naming the entry, where this host sees it, proves it
// live; otherwise the lease alone decides
// ([heldLapseSeconds]), on every host: a host name may name two machines (a
// default name, a container given its host's), so it never proves death. An
// entry whose time no stat here reads (`-c %Y`, or a BSD's `-f %m`) is kept
// as live, said on the error stream.
func heldReapKept() string {
	return heldReapBy(fmt.Sprintf(`if [ -n "$ep" ] && [ -f "$ep%[1]s" ] && [ ! -L "$ep%[1]s" ] && `+
		`[ "$(cat "$ep%[1]s" 2> /dev/null)" = "$n" ]; then b=1; continue; fi; `, heldToken), `[ "$t" -nt "$f" ]`)
}

// heldLeaseReap is [heldLeaseReapKept] removing the last dead entry too.
func heldLeaseReap() string { return heldLeaseReapKept() + "; " + heldDeadGone() }

// heldLeaseReapKept is [heldReapKept] with the lease alone deciding. A killed run's
// token record stands while its box is kept, and a skill's hold refuses others
// ([skillJudge]), who can't wait for that. THE PRICE: a run whose machine slept
// past the lease may lose its hold to another launch before its next touch. A
// file that still reads as the launch wrote it was edited by nobody
// ([skillWrote]): a launch writes it after its entry, so one killed before its
// script first touches the entry leaves the file newer.
func heldLeaseReapKept() string {
	return skillWrote + heldReapBy("", `[ "$t" -nt "$f" ] && ! hwrote "$f"`)
}

// heldDeadGone is the shell removing the dead entry [heldReapKept] left, "$r", the
// last touched. IT STANDS UNTIL THE PERSON'S OWN IS BACK: a hold with a copy and no
// entry is taken for one killed before its run wrote, and what stands there for the
// person's; and its time and its text's sum still tell the next look, where the
// person's own could not go back, whether anybody edited the file since.
func heldDeadGone() string {
	return `{ [ -z "$r" ] || ` + removeAny(`"$r"`) + `; }`
}

// heldReapBy is [heldReapKept], proof what proves an entry live beside its lease,
// edited whether "$t" was changed since the entry "$f"'s holder was last alive.
// NOW IS THE TIME OF THE LOCK, a file this take has just written ([heldPut]): an
// entry's time is the file system's, which no box's own clock need agree with. A
// take that stood still since reads it early, which counts nobody as dead. `hsince FILE`
// asks the same of FILE, and of the entries that stand, the run's own and the last dead one.
func heldReapBy(proof, edited string) string {
	return fmt.Sprintf(`hsince() { hst=$t hsr=1; t=$1; for f in "$k.d/$o" "$r"; do [ -n "${f##*/}" ] && [ -f "$f" ] || continue; `+
		`hsr=0; %[6]s || { hsr=1; break; }; done; t=$hst; return "$hsr"; }; hn=$(uname -n); %[7]s; hrw=$hra; m= b= r= hed=1; for f in "$k.d"/*; do `+
		`{ [ -e "$f" ] || [ -L "$f" ]; } || continue; %[6]s || hed=; n=${f##*/}; if [ -n "$o" ] && [ "$n" = "$o" ]; then m=1; continue; fi; `+
		`eh= ep=; if [ -f "$f" ] && [ ! -L "$f" ]; then { IFS= read -r eh; IFS= read -r ep; } < "$f" || :; fi; %[1]s`+
		`%[5]s; `+
		`case $hra in ''|*[!0-9]*) echo "crewlet: no time of $f could be read, so its holder is kept as live" >&2; `+
		`b=1; continue;; esac; %[4]s; if [ "$hrg" -lt %[2]d ]; then b=1; continue; fi; `+
		`if [ -z "$r" ] || [ "$f" -nt "$r" ]; then n=$f; f=$r; r=$n; fi; [ -z "$f" ] || %[3]s; done; `+
		`[ -z "$b" ] || %[8]s`, proof, heldLapseSeconds, removeAny(`"$f"`), heldAge, heldTime(`"$f"`), edited,
		heldTime(`"$k.lock"`), heldDeadGone())
}

// heldTime is the shell setting hra to when the file the shell word names was
// last touched, "" where no stat here reads it (`-c %Y`, or a BSD's `-f %m`).
func heldTime(word string) string {
	return `hra=$(stat -c %Y -- ` + word + ` 2> /dev/null) || hra=$(stat -f %m -- ` + word + ` 2> /dev/null) || hra=`
}

// heldNow is the shell setting hrw to now for a look that takes no lock
// ([heldReapBy]): the time of a directory it makes at the shell word and removes,
// on the file system of what it judges, "" where it can't. One a killed look
// left there is read early.
func heldNow(word string) string {
	return `mkdir ` + word + ` 2> /dev/null || :; ` + heldTime(word) + `; hrw=$hra; rmdir ` + word + ` 2> /dev/null || :`
}

// heldAge is the shell setting hrg to the seconds between the clock readings
// hra (an entry's time) and hrw (now), exactly, negative for an entry ahead
// of now: their upper digits (all but the last six) are compared as numbers,
// and the age is the last six digits' difference where they agree, with 10⁶
// added or taken where they differ by one. Upper digits further apart set more
// than any lease; either not read sets 0, so nobody is dead for want of a clock.
// So a shell of 32-bit integers (mksh), which wraps the clock itself from
// 2038-01-19, meets no number past 2·10⁶ ([sinceShell]).
const heldAge = `hrg=0; case $hrw:$hra in :*|*:|*[!0-9:]*) ;; *) hrg=9999999 hrp=${hrw%??????} hrq=${hra%??????}; ` +
	`hrs=${hrw#"$hrp"} hrt=${hra#"$hrq"}; case ${#hrs}${#hrt} in 66) if [ "$hrp" = "$hrq" ]; then ` +
	`hrg=$((1$hrs - 1$hrt)); elif [ "${#hrp}" = "${#hrq}" ] && [ "${#hrq}" -le 9 ] && [ "$((1$hrq + 1))" = "1$hrp" ]; ` +
	`then hrg=$((1$hrs + 1000000 - 1$hrt)); elif [ "${#hrp}" = "${#hrq}" ] && [ "${#hrp}" -le 9 ] && ` +
	`[ "$((1$hrp + 1))" = "1$hrq" ]; then hrg=$((1$hrs - 1000000 - 1$hrt)); fi;; esac;; esac`

// heldMode is the shell function `hmode FILE` setting hmo to the permissions
// of the file FILE leads to, "" where no stat here reads them.
// `hino FILE` sets hin to the number of the file itself, and `hshut FILE` asks whether that is the
// one a put-back closed for its write (hbc): a file saved over it since keeps the mode it was saved with.
const heldMode = `hino() { hin=$(ls -di -- "$1" 2> /dev/null) && hin=${hin#"${hin%%[! ]*}"} && hin=${hin%% *} && [ -n "$hin" ]; }; ` +
	`hbc=; hshut() { [ -n "$hbc" ] && hino "$1" && [ "$hin" = "$hbc" ] && [ ! -L "$1" ]; }; hmode() { hmo=$(stat -L -c %a -- "$1" 2> /dev/null) || hmo=$(stat -L -f %Lp -- "$1" 2> /dev/null) || hmo=; }; `

// heldCopy is the shell function `hcopy FROM TO` making TO a copy of the
// person's own at FROM, its permissions and its time with it, for [heldBack] to
// judge by: nobody but the box's user reads it before it has them.
const heldCopy = heldMode + `hcopy() { ( umask 077; cp "$1" "$2" ) || return 1; hmode "$1"; ` +
	`[ -n "$hmo" ] || [ -e "$1" ] || { echo "crewlet: $1 went as it was copied" >&2; return 1; }; [ -z "$hmo" ] || chmod "$hmo" "$2" || :; ` +
	`touch -c -r "$1" "$2" 2> /dev/null || :; }; `

// heldKeeps is what [heldBack] answers where the person's own is still held.
const heldKeeps = "4"

// heldEdited is the shell function `hedited NAMED BECAME` saying that a file put
// back after a run that died holding it had changed since that run's last sign of
// life, its entry's last touch ([heldReap] sets hed), and what it became: a person
// may have edited it, and nothing else would tell them. THE WORDS ASK, since a
// launch killed before its script began, a harness's last write or a later run's
// text sets it off too. Said by the clear of a killed run (che set,
// [Runner.ClearArtifacts]) and by whoever drops a dead holder (r); a run that ends
// (m) puts its own back unsaid, beside a dead holder too, whose file its harness
// wrote since. Nothing of the file is said.
const heldEdited = `hafter() { [ -n "${che-}" ] || { [ -n "${r-}" ] && [ -z "${m-}" ]; }; }; ` +
	`hbeg() { hbw=; [ -z "${hed-}" ] || ! hafter || hbw=1; hino "$2" || hin=; hbw=$hbw:$hin; { [ -f "$1" ] && [ "$(cat "$1")" = "$hbw" ]; } || { printf '%s' "$hbw" >| "$1"; } || { hdel -f "$1"; return 1; }; }; ` +
	`hedited() { [ -z "${hed-}" ] || ! hafter || ` +
	`echo "crewlet: $1 changed after the run that held it was last seen alive, and is $2. ` +
	`If you edited it since, that edit is gone: make it again" >&2; }; `

// heldPiece is the shell function `hpiece FILE COPY` keeping a copy of the piece FILE is (hpc, `hcut`),
// once, named beside it before the rest is written over it: it may be somebody's own save
// ([heldBegun]). One kept already is named again, and one empty tells nothing. It holds nothing of
// a run's, being a beginning of COPY, the person's own. Where none can be kept, the words ask.
const heldPiece = `hpiece() { [ "${hpc-}" = 1 ] && [ -s "$1" ] && [ -w "$1" ] && [ ! -L "$1" ] && ! hsame "$2" "$1" || return 0; hours || return 1; hpc=2 hqk=; ` +
	`for hqf in "$1` + heldAside + `"*; do ! { [ -f "$hqf" ] && [ ! -L "$hqf" ] && hsame "$hqf" "$1"; } || hqk=$hqf; done; ` +
	`if [ -z "$hqk" ]; then hkept "$1"; { [ -z "$haw" ] || printf '%s\n%s\n' "$1" "$hqk" > "$haw"; } 2> /dev/null && hcopy "$1" "$hqk.new" 2> /dev/null && hlone "$hqk.new" && mv -f "$hqk.new" "$hqk" || ` +
	`{ hdel -f "$hqk.new" "$hqk"; hqk=; }; fi; if [ -n "$hqk" ]; then echo "crewlet: what stood at $1 as a put-back was cut short is $hqk" >&2; ` +
	`else echo "crewlet: $1 is given back whole, a put-back of it having been cut short. If you took something out of it since, that edit is gone: make it again" >&2; fi; ` +
	`[ -z "$haw" ] || hdel -f "$haw"; return 0; }; `

// heldNew is the shell function `hnew FILE`, asked AT THE ACT: it sets hed where FILE, what was
// moved aside or is about to be written where it stands, changed since, by the look's own question
// ([heldReapBy]'s `hsince`), or is no longer the piece a put-back cut short had written (hpc,
// `hcut`): a save between the look and the act would else go unsaid ([heldEdited]). A link, which
// that question would follow, is `hled`'s to say.
const heldNew = `hnew() { if [ -n "${hed-}$hzd" ] || ! hafter || [ -L "$1" ]; then return 0; fi; ` +
	`if [ -n "${hpc-}" ]; then hcut "$1" || hed=1; elif hsince "$1"; then hed=1; fi; return 0; }; `

// homeLinkShell is the shell functions for a link at a home file's path:
//
//   - `hwas NONE` sets hwv to where the link led that the mark NONE says ([heldNone]), failing
//     where it says none; `hleads PATH`: PATH is that link.
//   - `hled PATH AT` says where a link there leads, before it goes, or, read at AT, where one led
//     that is moved aside by now: another may have been put there since the first look.
//   - `hlin PATH TO` makes PATH a link to TO, over nothing there by then: a directory made at PATH
//     takes the link into itself, and gives it back.
const homeLinkShell = `hwas() { hwv=; [ -f "$1" ] && [ ! -L "$1" ] && [ -s "$1" ] && hwv=$(cat "$1") && [ -n "$hwv" ]; }; ` +
	`hleads() { [ -L "$1" ] && [ "$(readlink "$1")" = "$hwv" ]; }; ` +
	`hled() { hqs=${2:-$1}; echo "crewlet: $1 led to $({ [ -e "$hqs" ] && readlink -f -- "$hqs"; } || readlink "$hqs") by the end, which is left as it stands, and is put back as it was. ` +
	`If you made that link since, make it again" >&2; }; ` +
	`hlin() { ln -s -- "$2" "$1" 2> /dev/null || return 1; [ "$(readlink "$1")" != "$2" ] || return 0; ` +
	`hqe=${2%/}; hqe=$1/${hqe##*/}; [ "$(readlink "$hqe")" != "$2" ] || hdel -f "$hqe"; return 1; }; `

// heldBack is the shell function `hback FILE COPY NONE NAMED` giving FILE back
// as the person had it: COPY's bytes and mode, or, where NONE stands, no file, or
// the link NONE says. A link at FILE goes, said, and what it leads to is left alone, but where
// it is the one NONE says; one put there since is met at the act, and goes the same way, once. WHERE THE RUN CHANGED NOTHING, NOTHING IS WRITTEN: a file closed
// to writes (a /nix/store one) is as it was, and a write would fail every later clear. FILE
// is read ONCE, and that reading decides. One the run did change that is read-only now is
// left so, the person having closed it: said, naming NAMED, and answered [heldKeeps], COPY
// staying held, so the next run starts from the person's own and never takes the run's for
// it; COPY is opened as the words ask FILE to be. Any other failure is said and fails.
// A directory goes only at the home's own path, "$hwa", set aside once the run is gone
// (`hafter`): elsewhere it is somebody's, left and said. A file is given back with its time, one saved since excepted.
func heldBack() string {
	return sameFile + heldEdited + heldPiece + heldNew + homePlaces + homeTaken + homeLinkShell + unsettled + `hback() { if [ -L "$1" ] && { [ -e "$2" ] || [ -e "$3" ]; }; then ` +
		`! hwas "$3" || ! hleads "$1" || return 0; hql=$(readlink "$1"); hled "$1"; haway "$1" || return 1; if [ -L "$hqk" ]; then [ "$(readlink "$hqk")" = "$hql" ] || hled "$1" "$hqk"; hdrop "$1"; else hname "$1"; fi; fi; if [ -e "$1" ] && [ ! -f "$1" ] && [ "$1" != "${hwa-}" ] && { [ -e "$2" ] || [ -e "$3" ]; }; then ` +
		`echo "crewlet: $4 was not put back: $1, where it was taken from, is no file by now. ` +
		`Move that away for the next launch to put your own back" >&2; return ` + heldKeeps + `; fi; ` +
		`if [ -e "$1" ] && [ ! -f "$1" ] && hafter; then haway "$1" "$4 was no file any more once the run that held it was gone" "as it was before the run" || return 1; fi; ` +
		`if { [ ! -e "$1" ] || [ -f "$1" ] || { [ ! -e "$2" ] && [ ! -e "$3" ]; } || { haway "$1" && hdrop "$1"; }; }; then if [ -e "$3" ]; then ` +
		`hqk= hbe="removed, as there was none before that run"; ! hwas "$3" || hbe="the link to $hwv again that it was before that run"; ` +
		`{ ! hhas "$1" || haway "$1"; } && { [ -z "$hqk" ] || { hzstill "$hqk" || { hzn=1; hgive "$1"; return 1; }; hnew "$hqk"; }; if [ -n "$hwv" ] && ! { hours && hlin "$1" "$hwv"; }; then ` +
		`[ -z "$hqk" ] || if hours; then hgive "$1"; else hname "$1"; fi; else [ ! -L "$hqk" ] || hled "$1" "$hqk"; hedited "$4" "$hbe"; [ -z "$hqk" ] || hdrop "$1"; return 0; fi; }; ` +
		`[ -z "$hwv" ] || { hours || [ -z "${hba-}" ] || return 1; echo "crewlet: $4 was not made the link to $hwv again that it was" >&2; return 1; }; elif [ ! -e "$2" ]; then return 0; else ` +
		`hpiece "$1" "$2" || return 1; case ${hzraw-} in *" $1") hbq=${hzraw%% *};; *) hbq=; [ ! -f "$1" ] || { hmode "$1"; hbq=$hmo; };; esac; hzraw=; hbs= hbc= hbt=$1; if [ ! -e "$1" ]; then hbt=${hln:-${hrd-}}; [ -n "$hbt" ] && hbt=$1` + heldShared + `.lockn.$hbt && hcopy "$2" "$hbt"; elif hsame "$2" "$1"; then hbs=1; else ` +
		// WRITTEN WHERE IT STANDS, never moved aside first: it stays the person's own file, so that a
		// hard link to it, or a mount of the file alone, goes on leading to it, and it keeps its owner,
		// who may be another user than the box's, and its access list. That leaves one
		// command's gap behind the look at the lock ([heldLock]). THE COPY IS OPENED FIRST: where
		// another take has given it back and dropped it, nothing of the file is touched. Whether FILE
		// is a link is asked before each program that would follow one, and its number BEFORE that question: a
		// file saved between has another, and is a person's. `hzwrite` holds the file it opens to both ([writeOpened]).
		`hzready; [ -w "$1" ] && hmode "$2" && hbm=$hmo && hmode "$1" && { { [ -z "${hbk-}" ] || hbeg "$hbk" "$1"; } && ` +
		`{ [ "$hbm" = "$hmo" ] || { hours && [ -f "$1" ] && [ ! -L "$1" ] && hino "$1" && hzshut "$1" "$2" && [ ! -L "$1" ] && hzgive 600 "$1" "$hin" && hbc=$hin hbq=600; } || :; } && { hours || { ! hshut "$1" || hzgive "$hbm" "$1" "$hin"; false; }; } && ` +
		`{ hino "$1"; hbj=$hin hbo=${hed-}; hnew "$1"; [ "$hbo" = "${hed-}" ] || [ -z "${hbk-}" ] || hbeg "$hbk" "$1"; } && { { hzstill "$1" || { hzn=1; false; }; } && [ ! -L "$1" ] && hzmark "$hbj" && hzwrite "$1" "$hbj" || { [ -z "$hzn" ] || ! hshut "$1" || hzgive "$hmo" "$1" "$hin"; false; }; } && hzmark; } < "$2"; fi 2> /dev/null && hmode "$2" && hbm=$hmo && hmode "$hbt" && ` +
		`{ [ -z "$hbm" ] || [ "$hbm" = "$hmo" ] || { [ "$hbt" = "$1" ] && [ "$hmo" != "$hbq" ]; } || [ -L "$hbt" ] || { ! hshut "$hbt" && ! { hino "$hbt" && hsame "$2" "$hbt"; }; } || [ -L "$hbt" ] || hzgive "$hbm" "$hbt" "$hin" 2> /dev/null || [ "${hzc-}" = 16 ] || echo "crewlet: $4 was put back, but not its mode $hbm" >&2; } && ` +
		`{ { [ ! "$hbt" -nt "$2" ] && [ ! "$2" -nt "$hbt" ]; } || [ -L "$hbt" ] || ! hsame "$2" "$hbt" || [ -L "$hbt" ] || touch -c -r "$2" "$hbt" 2> /dev/null || :; } && ` +
		`{ [ "$hbt" = "$1" ] || { hours && hlink "$hbt" "$1" "${hbk-}" && hdel -f "$hbt"; }; } && ` +
		`hzmark && { { [ -n "$hbs" ] && case $(cat "${hbk:-/dev/null}" 2> /dev/null) in 1*) false;; esac; } || hedited "$4" "given back as it was before that run"; [ -z "${hbk-}" ] || [ ! -e "$hbk" ] || hdel -f "$hbk"; } && return 0; [ "$hbt" = "$1" ] || hdel -f "$hbt" 2> /dev/null; [ -z "$hzn" ] || return 1; ` +
		`if [ -z "${hbl-}" ] && hours && [ -L "$1" ]; then hbl=1; hback "$@"; set -- "$?"; hbl=; return "$1"; fi; ` +
		`if [ -f "$1" ] && [ ! -w "$1" ]; then echo "crewlet: $4 was not put back: it changed under a run and is read-only. ` +
		`Make it writable (chmod u+w) for the next launch to put your own back from $2, or delete $2 to keep the file as it is" >&2; ` +
		`chmod u+w "$2" 2> /dev/null; return ` + heldKeeps + `; fi; fi; fi; hours || [ -z "${hba-}" ] || return 1; echo "crewlet: $4 was not put back from $2" >&2; return 1; }; `
}

// sharedRestore is the shell giving the file "$t" back from the shared hold
// "$k" names ([heldBack]), naming the shell word l; kept is what follows where
// the person's own stays held, and again where the lock is another's by the end,
// whatever came of it: that take gives the file back, or has done so.
func sharedRestore(l, kept, again string) string {
	return `{ hba=1 hbr=0; hgiven "$t" "$k" "$k` + heldNone + `" ` + l + ` || hbr=$?; hours || { hba=; ` + again + `; }; hba=; ` +
		`case $hbr in 0) ;; ` + heldKeeps + `) ` + kept + `;; *) exit 1;; esac; }`
}

// holdHomeAt is the shell holding the home file the shell word live names at held before a run
// writes in its place, a subshell failing where it cannot. Where held is held already (an earlier
// run's script ended before it put the home's back), nothing. The file live leads to is held SHARED ([heldShared]), and a link leading
// nowhere at its own path, as none but for where it led ([heldNone]), so that every run that comes
// by that path finds it held: under
// the lock, dead holders' entries go ([heldReapKept]), the person's own written back where none
// live is left, and a copy no entry stood beside dropped as a killed hold's; the first holder
// copies the person's own (or marks there is none), and every holder adds its entry and copies
// that. One in a directory that takes no new file is held as a copy of the run's own ([heldPart],
// [heldNone]). A DIRECTORY THERE IS NOT IS MADE, recorded first ([heldMade]), for the hold to be
// seen: a run still at work may have had it, and gives the person's own back there, which this
// one's end would remove as none before it. Nothing is made behind a link that leads nowhere.
func holdHomeAt(live, held, box, settle string) string {
	return holdHomeWith(live, shellword.Quote(held), holdTerms{alone: `if [ -e "$l" ]; then hcopy "$l" "$h` + heldPart +
		`" && mv -f "$h` + heldPart + `" "$h"; else : > "$h` + heldNone + `"; fi; exit`,
		entry: `printf '%s\n%s\n%s\n\n' "$hn" "$h" ` + shellword.Quote(box), reap: heldReapKept(), settle: settle})
}

// holdTerms is what a hold does its own way, each a line of its shell
// ([holdHomeWith]): reap, which drops the dead holders' entries under the lock
// ([heldReapKept], [heldLeaseReapKept]); judge, run once they are gone, which may exit
// without holding; alone, where the file's directory takes no shared hold;
// entry, printing the holder's entry; and text, a shell word naming the run's own
// text, written in the file's place as the hold's last step ([heldWrite]), "" where
// the launch writes it past the hold; and settle, how a dead run's copy takes up what was changed
// ([homeSettings.settle]), "" for a file that is given back as it was.
type holdTerms struct{ reap, judge, alone, entry, text, settle string }

// heldWrite is the shell writing the text the shell word text names at the shell
// word at, unless it reads so already ([sameFile]): staged at the shell word stage
// beside it, with the mode of the file it replaces, then moved into place whole, so
// nobody reads half of it. still is what must hold right before the move.
func heldWrite(text, at, stage, still string) string {
	return strings.NewReplacer("TEXT", text, "AT", at, "STAGE", stage, "STILL", still).Replace(
		`{ hsame AT TEXT || { hdel -f STAGE; cp TEXT STAGE && { [ ! -e AT ] || { hmode AT; [ -z "$hmo" ] || chmod "$hmo" STAGE; }; } && ` +
			`( STILL ) && mv -f STAGE AT; } || { hdel -f STAGE; echo "crewlet: $l was not written" >&2; exit 1; }; }`)
}

// holdHomeWith is [holdHomeAt] under terms, held a shell word and the box named
// by the terms' entry.
func holdHomeWith(live, held string, terms holdTerms) string {
	// THE SHARED COPY IS MADE EXCLUSIVELY, from a copy under a name of the
	// hold's own, which another take's sweep removes: a hold whose lock was
	// broken as it copied never replaces what the breaker made, the file by
	// then holding the breaker's run's. Where the link fails under a lock still
	// the hold's, the copy stands (an NFS client's link sent twice), or the
	// directory takes no hard link and it is renamed into place.
	// THE RUN'S TEXT GOES IN UNDER THE SAME LOCK, still the hold's: written past it,
	// it could land once another hold had dropped this one and given the person's own
	// back, and stand as theirs. One an earlier run's hold still stands at is refused:
	// its text is in the file, and what it holds is the person's.
	stands, write := "exit 0", ""
	if terms.text != "" {
		stands = `{ echo "crewlet: $l was not held: what an earlier run of this box held of it is still at $h" >&2; exit 1; }`
		write = ` && ` + heldWrite(terms.text, `"$t"`, `"$k.lockn.$o"`, heldOurs("$l was not written"))
	}
	//
	// ITS PUT-BACK OF A DEAD RUN'S COPY WRITES NO [heldBegun] (hbk empty): the shared copy and the
	// dead entry stand until the file is back, so a look after one cut short writes it all again.
	return strings.NewReplacer("NONE", heldNone, "PART", heldPart, "SHARED", heldShared, "BEGUN", heldBegun, "TOLD", heldTold,
		"WAYS", homeWays(), "MKDIR", `if [ -n "$t" ] && [ ! -d "$dru" ]; then hmt=$dru; while dirup "$hmt"; [ ! -e "$dru" ] && [ ! -L "$dru" ] && [ "$dru" != "$hmt" ]; do hmt=$dru; done; `+
			`{ printf '%s\n' "$hmt" > "$h`+heldPart+`" && hmerge "$h`+heldPart+`" "$h`+heldMade+`" "$h`+heldPart+`.m" && hdel -f "$h`+heldPart+`" && dirup "$t" && mkdir -p "$dru"; } 2> /dev/null || hdel -f "$h`+heldPart+`"; dirup "$t"; fi`,
		"MADE", heldMade, "DIRS", heldDirs,
		"TOKEN", heldToken, "TARGETREC", heldTarget, "LOCK", heldLock("$l was not held"), "REAP", terms.reap,
		"OURS", heldOurs("$l was not held"), "JUDGE", terms.judge, "ALONE", terms.alone, "ENTRY", terms.entry,
		"RESTORE", sharedRestore(`"$l"`, ":", `hbn=$((hbn+1)); [ "$hbn" -ge 5 ] || { hlfree; continue; }; `+
			heldOurs("$l was not held")), "KLOST", lostFile(`"$k"`)+" || "+lostFile(`"$k`+heldNone+`"`),
		"KGONE", sharedGone("$l was not held"), "LIVE", live, "HELD", held).Replace(
		`( hln=; ` + heldCopy + heldBack() + homeMade + terms.settle + `l=LIVE; h=HELD haw=$h` + heldMoved + `; [ ! -e "$h" ] && [ ! -e "$hNONE" ] || ` + stands + `; hzb=$h; hzrm; ` +
			`dirup "$h"; mkdir -p "$dru" || exit 1; ` +
			`o=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$o" ] || exit 1; hbk=; [ ! -e "$hBEGUN" ] || hdel -f "$hBEGUN"; ` +
			// LOOKED AT AGAIN UNDER THE LOCK: another run's end may have made the path the
			// link again that it was, and this lock is then another file's.
			// WHERE THE PATH IS A LINK, a dead run's hold is looked for first beside every other place on
			// the way, which this hold never sees: its own is the last, or the path where none is.
			`if [ -L "$l" ]; then hcs=first; [ ! -e "$l" ] || hcs=last; WAYS hways "$l" || exit 1; fi; ` +
			// AND FROM THE START where the lock was broken as a dead holder's copy went back, or what
			// stands at the path as the hold ends is not the link it looked at (hbn).
			`hbn=0; while :; do hwn=0; while :; do hplace; t=$hwt k=$hwtSHARED; ` +
			`dirup "$t"; MKDIR; if [ -z "$t" ] || [ ! -w "$dru" ] || ! { printf '' > "$k.lockn.$o"; } 2> /dev/null; then ` +
			`if [ -n "$t" ] && [ ! -d "$dru" ] && [ "$hwn" -lt 5 ]; then hwn=$((hwn+1)); continue; fi; [ -z "$hwd" ] || { echo "crewlet: $l was not held: it is a link leading nowhere, and its directory takes no new file" >&2; exit 1; }; ALONE; fi; ` +
			`hdel -f "$k.lockn.$o"; LOCK; hwl=$hwd:$hwa; hplace; [ "$hwl" != "$hwd:$hwa" ] || [ "$t" != "$hwt" ] || break; hlfree; ` +
			`hwn=$((hwn+1)); [ "$hwn" -lt 5 ] || { echo "crewlet: $l was not held: where it leads kept changing" >&2; exit 1; }; done; ` +
			`printf '%s' "$t" > "$hTARGETREC" && printf '%s' "$o" > "$hTOKEN" && hmerge "$hMADE" "$kDIRS" "$k.lockn.$o" || exit 1; hbr=0; REAP; JUDGE` +
			`if [ -z "$b" ]; then OURS; if [ -n "$r$m" ] && ! { KLOST; } && { [ -e "$k" ] || [ -e "$kNONE" ]; }; then RESTORE; ` +
			// The path the link again that it was ([homePut]), or no longer the one looked at: what
			// stands there is looked at anew.
			`if [ "$hbr" = 0 ] && { [ -n "$hwd" ] || [ -L "$t" ] || hwas "$kNONE"; }; then ` + heldDeadGone() + `; KGONE; rmdir "$k.d" 2> /dev/null; hlfree; continue; fi; else KGONE; fi; fi; ` +
			`! { KLOST; } || { echo "crewlet: $l was not held: what stands at $k or $kNONE, where another run holds it, is no file. Remove that once no run uses $t" >&2; exit 1; }; ` +
			`{ [ -e "$k" ] || [ -e "$kNONE" ] || { OURS; hzgone; if [ -z "$hwd" ] && [ -e "$t" ]; then hzsince "$t" "$k" && hcopy "$t" "$k.lockn.$o" && hzclean "$k.lockn.$o" "$l" && ` +
			`{ OURS; ln "$k.lockn.$o" "$k" 2> /dev/null || { OURS; [ -e "$k" ] || mv -f "$k.lockn.$o" "$k"; }; }; ` +
			`hlx=$?; [ ! -e "$k.lockn.$oTOLD" ] || [ "$hlx" != 0 ] || mv -f "$k.lockn.$oTOLD" "$kTOLD"; hdel -f "$k.lockn.$o" "$k.lockn.$oTOLD"; [ "$hlx" = 0 ]; ` +
			`else ( set -C; printf '%s' "${hwd:+$hwk}" > "$kNONE" ) 2> /dev/null || { OURS; { [ -e "$kNONE" ] && [ "$(cat "$kNONE")" = "${hwd:+$hwk}" ]; } || ` +
			`{ echo "crewlet: $l was not held: $kNONE could not be made" >&2; false; }; }; fi; }; } && ` +
			// THE ENTRY COMES WITH THE LOCK'S TIME, older than this hold's look at the file: with its
			// own, a save made since would pass for the run's were the hold killed here ([homePut]'s hlived).
			`{ { mkdir -p "$k.d" && { ENTRY && printf '%s\n' "$hwa" && { [ -z "$hwk" ] || [ -n "$hwd" ] || ( hvia "$hwa" "$hwk" ); }; } > "$k.lockn.$o" && touch -c -r "$k.lock" "$k.lockn.$o" && mv -f "$k.lockn.$o" "$k.d/$o"; } 2> /dev/null || ` +
			`{ hdel -f "$k.lockn.$o"; OURS; echo "crewlet: $l was not held: $k.d/$o could not be written" >&2; false; }; } && ` +
			// ITS ENTRY COUNTS ONLY UNDER A LOCK STILL ITS OWN: before it, another take may have
			// dropped the copy for a killed hold's, which "none" here would then pass for. Past it, one
			// may have left the file to this hold, so THE HOLD BEGINS AGAIN, its own entry (m) then
			// standing for the file as a dead run's does.
			`{ hba=1; if hours; then hba=; else hba= hbn=$((hbn+1)); [ "$hbn" -ge 5 ] || { hlfree; continue; }; OURS; fi; } && hzruns && ` + heldDeadGone() + ` && hzfresh "$t" "$k" "$kNONE" "$l" && if [ -e "$k" ]; then hcopy "$k" "$hPART" && mv -f "$hPART" "$h"; ` +
			`elif [ -e "$kNONE" ]; then cat < "$kNONE" > "$hNONE"; else echo "crewlet: $l was not held: what was held of it is gone" >&2; false; fi && ` +
			`if [ -z "$hwd" ]; then :; elif [ -n "$b" ] || [ "$hbr" != 0 ]; then ` + linkUnderAnother + `; else ` + linkLast + `; fi && break; exit 1; done` + write + ` )`)
}

// linkUnderAnother is the last step of a hold whose path was a link leading nowhere
// ([holdHomeWith]), where another run holds it too: a link there goes, and one that run's mark
// doesn't say was put there since, so it is not the person's as it was before them, and is said.
const linkUnderAnother = `if [ -L "$t" ]; then ` +
	`{ haway "$t" && { [ -L "$hqk" ] || { hgive "$t"; false; }; } && ` +
	`{ { hwas "$hNONE" && hleads "$hqk"; } || echo "crewlet: $l led to $(readlink "$hqk"), put there while another run holds it. That link is not kept" >&2; } && hdrop "$t"; } || ` +
	`{ echo "crewlet: $l was not held: the link there could not be moved aside" >&2; false; }; fi`

// linkLast is that step where nobody else holds the path. THE LINK GOES LAST, the mark that says it
// standing, and what is moved is the link looked at, with nothing there after it: anything else was
// put there since, by nobody's run. It then stands, or is named beside what does, what the hold
// recorded goes by gone, and the hold begins again.
const linkLast = `{ hcl=; if [ -L "$t" ] && haway "$t"; then if hwas "$hNONE" && hleads "$hqk"; then hdrop "$t"; if hhas "$t"; then echo "crewlet: $l was a link to $hwv before the run, and is what was put there since. If you want that link, make it again" >&2; else hcl=1; fi; ` +
	`else hgive "$t"; fi; fi; ` +
	`[ -n "$hcl" ] || { OURS; hbn=$((hbn+1)); hdel -f "$h" "$hNONE" "$k.d/$o"; KGONE; rmdir "$k.d" 2> /dev/null; hlfree; ` +
	`[ "$hbn" -lt 5 ] || { echo "crewlet: $l was not held: where it leads kept changing" >&2; exit 1; }; continue; }; }`

// HeldRefresh names the process keeping a run's shared holds live
// ([heldRefresh]), as [Paths.HoldBeat] does a turn's beat.
func (p Paths) HeldRefresh() string { return p.WorkDir() + "/held-refresh" }

// heldRefresh is the shell, begun by every run's script ([endPrologue]),
// keeping what the run holds live for others: the entry each of its records
// names ([heldTarget], [heldToken]) and its helper's staging ([stagingRecord]),
// touched at once and every [heldRefreshSeconds] while the script lives, never
// made where gone: only copied skills are taken back ([copyRetake]), as a home
// file's own may have been put back since. Its own sh, on none of the script's
// streams, in its process group, so the job's stop ends it; it looks for the
// script each second. Marked by id and nonce ([Paths.HeldRefresh]), by the id
// it says on fd 3 as it runs: until its exec, /proc and ps list it as the
// script, and the next job's clear, which ends one whose script still answers
// ([heldRefreshStop]), would pass it over. One that dies first ends the read.
func heldRefresh(paths Paths) string {
	// A MINUTE BY THE CLOCK, read each second, never sixty sleeps: those stand
	// still with a machine that sleeps, whose lease is then renewed in its first
	// second awake. A clock set back renews it too, and where none is read the
	// sleeps are counted.
	//
	// IT BEGINS AGAIN WHERE ITS SHELL GIVES UP, the lease else ending with the run
	// at work: one failed fork, in a box at its process limit, exits dash and
	// busybox's sh, a longer limit bash too. As it exits it runs itself again in its
	// own process, which takes no fork: so there is never a second one, and its mark
	// still names it. Told to end, its script gone or no `sleep` to run, it ends
	// (hrz). It closes 3 to 9 first: a failed `$( )` leaves its pipe open there, and
	// some hundreds of them, handed on by each exec, would end it.
	loop := goneFunction + fmt.Sprintf(`hm=$3 hx=$5 hs=$6 hw=$7 hrz=; trap '[ -n "$hrz" ] || exec sh -c "eval \"\$1\"" crewlet-held-refresh "$@"; `+
		`[ "$(cat "$hm" 2> /dev/null)" != "$$ $hx" ] || rm -f "$hm"' EXIT; `+
		`trap 'hrz=1; exit 0' HUP INT TERM; echo "$$" >&3; exec 3>&- 4>&- 5>&- 6>&- 7>&- 8>&- 9>&-; `+
		`hrn=0 hrl=; while ! gone "$hs"; do hrw=$(date +%%s) || hrw=; hra=$hrl; %[7]s; `+
		`if [ "$hrn" -le 0 ] || [ "$hrg" -ge %[1]d ] || [ "$hrg" -lt 0 ]; then hrn=%[1]d hrl=$hrw; for hrr in "$hw"/*%[2]s; do `+
		`hrc=${hrr%%%[2]s}; [ -f "$hrr" ] && [ ! -L "$hrr" ] && [ -f "$hrc%[3]s" ] && [ ! -L "$hrc%[3]s" ] || continue; `+
		`hre=$(cat "$hrc%[3]s")%[4]s.d/$(cat "$hrr"); touch -c -- "$hre" 2> /dev/null; `+
		`[ ! -e "$hre" ] && [ -f "$hrc%[6]s" ] && [ ! -L "$hrc%[6]s" ] || continue; `+
		`{ IFS= read -r hrp; IFS= read -r hrq; } < "$hrc%[6]s" && "$hrp" -adapter copies-retake -config "$hrq" || :; done; `+
		`for hrr in "$hw"/*%[8]s; do [ ! -f "$hrr" ] || [ -L "$hrr" ] || touch -c -- "$hrr" 2> /dev/null; done; `+
		`for hrr in "$hw"/*%[5]s; do [ -f "$hrr" ] && [ ! -L "$hrr" ] || continue; touch -c -- "$(cat "$hrr")" 2> /dev/null; done; `+
		`fi; hrn=$((hrn-1)); sleep 1 || case $? in 126|127) break;; esac; done; hrz=1`,
		heldRefreshSeconds, heldToken, heldTarget, heldShared, stagingRecord, copyRetake, heldAge, heldPlace)
	q := shellword.Quote
	m := q(paths.HeldRefresh())
	return `hrx=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); if [ -n "$hrx" ]; then hrp=$({ sh -c 'eval "$1"' crewlet-held-refresh ` + q(loop) +
		` -refresh ` + m + ` -refresh-nonce "$hrx" "$$" ` + q(paths.WorkDir()) +
		` 3>&1 > /dev/null 2>&1 < /dev/null & } | { read -r hrp; echo "$hrp"; }); [ -n "$hrp" ] && ` +
		`printf '%s %s' "$hrp" "$hrx" > ` + m + `.next && mv -f ` + m + `.next ` + m + " || :; fi\n"
}

// heldStands is the shell, run by every run's script before its harness
// writes anything ([endPrologue]), refusing the run where an entry its records
// name ([heldTarget], [heldToken]) is gone: nothing touched it between its
// hold and the script's start, so the lease lapsed and another hold dropped
// it, and a harness writing now would write over the person's own unheld,
// with nothing putting it back. Each entry is touched, then looked for, under
// the hold's lock ([heldLock]), so no hold drops it between the look and the
// refresher's first touch. The refusal names the file and says to launch
// again.
func heldStands(paths Paths) string {
	return fmt.Sprintf(`for hrr in %[1]s/*%[2]s; do hrc=${hrr%%%[2]s}; `+
		`[ -f "$hrr" ] && [ ! -L "$hrr" ] && [ -f "$hrc%[3]s" ] && [ ! -L "$hrc%[3]s" ] || continue; `+
		`hsf=$(cat "$hrc%[3]s"); ( k=$hsf%[4]s; %[5]s; hse=$k.d/$(cat "$hrr"); touch -c -- "$hse" 2> /dev/null; `+
		`[ -e "$hse" ] || exit 3 ) || { [ "$?" != 3 ] || echo "crewlet: $hsf was no longer held `+
		`for the run as it started (its hold lapsed and another run dropped it), so the run was not started: `+
		`launch it again" >&2; exit 1; }; done`+"\n", shellword.Quote(paths.WorkDir()), heldToken, heldTarget,
		heldShared, heldLock("$hsf was not looked for as held for the run, so the run was not started"))
}

// heldRefreshStop is the line of the next job's clear, after [holdStops],
// whose holdstop it uses, ending a refresher a run's script left
// ([heldRefresh]) before the put-backs: it marks no entry of the next run's.
func heldRefreshStop(paths Paths) string {
	return "holdstop " + shellword.Quote(paths.HeldRefresh()) + " -refresh -refresh-nonce\n"
}

// holdHomeShell is the shell holding live, a file of the home's, at held
// ([holdHomeAt]), printing `h` where the home has one, or `n` where it has none
// (or a link leading nowhere stood there).
func holdHomeShell(live, held, box, settle string) string {
	h := shellword.Quote(held)
	return "set -e; " + holdHomeAt(shellword.Quote(live), held, box, settle) + "; if [ -e " + h + " ]; then printf h; else printf n; fi"
}

// holdHome is [holdHomeBytes] for a file the launch leaves as it is and only
// its harness may write: one closed to writes is held, and refused only where
// it could never be held ([sandbox.HomeFiles.Holdable]).
func holdHome(ctx context.Context, box sandbox.Sandbox, s homeSettings) error {
	if err := sandbox.HomeHoldable(ctx, box, s.live); err != nil {
		return fmt.Errorf("executor: the box home's %s cannot be held and put back: %w", s.live, err)
	}
	_, err := holdJudged(ctx, box, s)
	return err
}

// holdHomeBytes holds live and answers the home's own bytes as held, nil where
// it had none ([ownAsHeld]). A file whose write through its links would be
// refused is refused first ([homeHeldWritable]), nothing held: the launch
// writes the run's own there next.
func holdHomeBytes(ctx context.Context, box sandbox.Sandbox, s homeSettings) ([]byte, error) {
	if err := homeHeldWritable(ctx, box, s.live); err != nil {
		return nil, fmt.Errorf("executor: the box home's %s cannot be held and put back: %w", s.live, err)
	}
	has, err := holdJudged(ctx, box, s)
	if err != nil || !has {
		return nil, err
	}
	return ownAsHeld(ctx, box, s.live, s.held)
}

// ownAsHeld is the home's own live as the hold just made keeps it at held, never
// nil. READ AS A FILE AND NEVER AS THE HOLD'S OUTPUT, which a box cuts at 256 KiB:
// a larger one would read as broken. One past [sandbox.MaxFileBytes] is refused by
// that bound's name.
func ownAsHeld(ctx context.Context, box sandbox.Sandbox, live, held string) ([]byte, error) {
	own, err := box.ReadFile(ctx, held)
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box home's own %s as it is held: %w", live, err)
	}
	return append([]byte{}, own...), nil
}

// holdJudged runs [holdHomeShell] in box for a file judged already, answering
// whether the home has one; what a hold that held said is logged ([logHoldSaid]).
func holdJudged(ctx context.Context, box sandbox.Sandbox, s homeSettings) (bool, error) {
	res, err := box.Exec(ctx, holdHomeShell(s.live, s.held, box.ID(), s.settle()), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = heldFailure(res)
	}
	if err != nil {
		return false, fmt.Errorf("executor: holding the box home's own %s: %w", s.live, err)
	}
	logHoldSaid(ctx, "file", s.live, res.Stderr)
	return strings.HasPrefix(res.Stdout, "h"), nil
}

// homeHeldWritable refuses live, a file of the home's a launch holds and then
// writes, where a write through its links would be refused
// ([sandbox.HomeFiles.Writable]), but for one closed to it that is a link
// leading nowhere: the hold sets that link aside ([heldNone]) and the
// launch writes in its place, never where it led.
func homeHeldWritable(ctx context.Context, box sandbox.Sandbox, live string) error {
	refused := sandbox.HomeWritable(ctx, box, live)
	if refused == nil || sandbox.HomeHoldable(ctx, box, live) != nil {
		return refused
	}
	l := shellword.Quote(live)
	res, err := box.Exec(ctx, `if [ -L `+l+` ] && [ ! -e `+l+` ]; then echo aside; fi`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode == 0 && strings.TrimSpace(res.Stdout) == "aside" {
		return nil
	}
	return errors.Join(refused, err)
}

// holdSaid is what a hold that held, or a put-back that put back, said on its
// error stream, its own lines alone: an entry kept as live since no time of it
// could be read ([heldReap]), or nothing written back as the run's own was
// gone ([sharedRelease]). Read only where it failed, nobody would hear it.
func holdSaid(stderr string) []string {
	var said []string
	for l := range strings.Lines(stderr) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "crewlet: ") {
			said = append(said, strings.TrimPrefix(l, "crewlet: "))
		}
	}
	return said
}

// heldFailure is a hold or a put-back that failed, with all it said: a program's own line may come
// first, and what to do comes last ([putBackHomeWord]).
func heldFailure(res sandbox.ExecResult) error {
	var said []string
	for l := range strings.Lines(res.Stderr) {
		if l = strings.TrimPrefix(strings.TrimSpace(l), "crewlet: "); l != "" {
			said = append(said, l)
		}
	}
	return fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(strings.Join(said, "; "), heldDetailLimit))
}

// putBackOK is [execOK] of a put-back, one that fails passed on with all it said ([heldFailure]).
func putBackOK(ctx context.Context, box sandbox.Sandbox, cmd, doing string) error {
	res, err := box.Exec(ctx, cmd, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = heldFailure(res)
	}
	if err != nil {
		return fmt.Errorf("executor: %s: %w", doing, err)
	}
	return nil
}

// logHoldSaid logs what a hold or a put-back the engine ran said where it did
// not fail ([holdSaid]), of naming it: a hold's file, a put-back's harness,
// whose lines name each file.
func logHoldSaid(ctx context.Context, of, name, stderr string) {
	for _, s := range holdSaid(stderr) {
		log.WarnContext(ctx, "executor_home_hold_said", of, name, "said", s)
	}
}

// putBackHome is the shell putting a home's held settings file back once the run
// has stopped, by its script's end or the next run's clear ([homeKeeper]): a
// shared hold released with restore ([sharedRelease]), looked for first, where a
// record says the file lay; the home's path made the link again that it was
// ([homePut]); a copy of the run's own given back ([heldBack]), or the run's
// removed where the home had none; a copy cut short first removed
// ([heldPart]). One command group, its status the put-back's, crkp set where
// the person's own is still held ([heldKeeps]). What else will not go back
// says which file and fails, held for the next try. A RECORD A RUN LEFT LOST
// ([lostFile]) is never read ([homeLost]); of a shared hold only its shared copy
// can be, which the clear then releases without restore. One in a directory that can't be looked into stays held and fails nothing.
func putBackHome(live, held, box, settle string) string {
	return putBackHomeWord(shellword.Quote(live), shellword.Quote(held), box, heldReap(), "", settle, sandbox.HomeLeftSettings)
}

// putBackHomeWord is [putBackHome] with live and held shell words, kind what of the
// home is held, reap what drops the dead holders' entries ([holdTerms]), look, a
// line of shell run under a shared hold's lock before anything is written
// ([sharedRelease]), and settle, how the copy takes up what was changed
// ([homeSettings.settle]), "" for one that goes back as it was.
func putBackHomeWord(live, held, box, reap, look, settle string, kind sandbox.HomeLeftKind) string {
	// Each path once, in the box's own variables: a run's script holds several
	// put-backs, and one path may be nearly 4 KiB.
	h, none, l, part := `"$crh"`, `"$crn"`, `"$crl"`, `"$crp"`
	records := h + " " + none + ` "$crt" "$cro" "$hbk" "$crm" "$haw" "$crh` + heldPlace + `"`
	// The longer tokens first: a replacer tries its pairs in order.
	return strings.NewReplacer(
		"PARTGONE", removeAny(part), "SEENGONE", removeAny(`"$crh`+heldSeen+`"`, `"$crh`+heldAlong+`"`, `"$crh`+heldAlong+`.new"`, `"$crh`+heldTurned+`"`, `"$crh`+heldTurned+`.new"`, `"$crh`+heldLinked+`"`, `"$crh`+heldLed+`"`, `"$crh`+heldLeft+`"`), "PLACES", homePut(), "PLACEGONE", removeAny(`"$crh`+heldPlace+`"`), "SAYLOST", homeLost(records, kind, l),
		"SHAREDBACK", sharedRelease(true, reap, look), "CLEARRELEASE", `{ [ -z "${chl-}" ] || [ -z "$crs" ] || `+sharedRelease(false, reap, "")+`; }`,
		"SHAREDHERE", `{ [ -e "$crt" ] || [ -L "$crt" ] || [ -e "$cro" ] || [ -L "$cro" ] || [ -e "$crm" ] || { [ -z "$hqt" ] && `+sharedStands(`"$hwt"`)+`; }; }`,
		"NONELOST", lostFile(none), "HELDLOST", lostFile(h),
		"HELDMADE", held+heldMade, "HELDMOVED", held+heldMoved, "MADEGONE", removeAny(`"$crm"`), "HELD", held, "NONE", held+heldNone, "LIVE", live, "PART", held+heldPart,
		"TARGET", held+heldTarget, "TOKEN", held+heldToken, "BOXID", shellword.Quote(box),
	).Replace(`{ hln=; ` + heldCopy + heldBack() + homeMade + settle + `crkp= crb=BOXID crh=HELD crm=HELDMADE crn=NONE crl=LIVE crp=PART crt=TARGET cro=TOKEN haw=HELDMOVED crhl= crs=; PARTGONE; ` + movedLeft + `PLACEShzlate= hzdir=; ! hzpast || hzlate=1; dirup "$hwt"; [ ! -d "$dru" ] || hzdir=1; ` +
		`if [ "$hqa$hqt" != "${hqa%2}${hqt%2}" ]; then ! { [ -e "$crh" ] || [ -e "$crn" ] || [ -e "$crt" ]; } || { crkp=1; ` +
		`echo "crewlet: $crl was not put back: its directory, or that of $hwt, cannot be looked into. Open it for the next launch to put your own back" >&2; }; ` +
		`elif ! hzmoved; then false; elif SHAREDHERE; then crs=1; SHAREDBACK || case $? in 3) crhl=1;; ` + heldKeeps + `) crkp=1;; *) false;; esac; ` +
		`elif NONELOST; then crhl=1; ` +
		`elif [ ! -e "$crn" ] && HELDLOST; then crhl=1; elif [ -e "$crn" ] || [ -e "$crh" ]; then ` +
		`hpriv && hrelink && hrests && hdel -f "$hbk" "$crn" "$crh" || { [ "$?" = ` + heldKeeps + ` ] && crkp=1; }; elif [ -n "$hzlate" ]; then hrelink && hrests; fi && ` +
		`{ [ -z "$crhl" ] || { CLEARRELEASE && SAYLOST; }; } && ` +
		`{ [ -n "$crkp" ] || { hzstray; if [ -z "$hqt" ] && [ -f "$crm" ] && [ ! -L "$crm" ]; then hunmake "$(cat "$crm")"; fi; MADEGONE; PLACEGONE; hzb=$crh; hzrm; SEENGONE; }; } || ` +
		// THE LAST LINE OF ONE THAT FAILS NAMES THE FILE AND THE WAY OUT, whichever step it was and whatever that said.
		`{ echo "crewlet: $crl was not put back whole, and is looked at again at the next launch. The lines before this say why. Where none does, make room on its disk, and let ${hwt:-$crl}, its directory and what is beside it be read and written" >&2; false; }; }`)
}

// sharedRelease is the shell releasing the shared hold of "$crl" held at
// "$crh", under its lock ([heldShared]): dead holders' entries (reap) and the
// run's own removed, and the shared copy where no live one is left; with
// restore, the person's own first given back ([heldBack]) where the run or a
// dead holder held it, exiting [heldKeeps], every record in place, where it
// stays held. A shared copy no script wrote ([lostFile]) is never read: with restore the
// shell exits 3, for the clear's release without it. The hold is looked for beside the
// recorded file alone ([heldPlace]). A RUN WHOSE OWN ENTRY IS GONE (its token's, else its box
// and held path's) leaves a file others hold as it stands, and where nobody does goes by its
// last sign of life (hmine, [homePut]): a copy with no entry is nobody's, and goes, but where it
// is all there is. One whose entry stands runs look first, "$t" naming the file as the run left
// it. The link is made again once the lock is let go. A subshell; the records go last.
func sharedRelease(restore bool, reap, look string) string {
	failed, gone, lost, back, own, held := "$crl was not released", `"$cro" "$crt"`, "", "", ":", ""
	stands, relink, leave := "STANDS", "", ""
	first, again, net, relinked, done := "", "", "", "", ""
	if restore {
		failed, lost, held = "$crl was not put back", `! { KLOST; } || exit 3; `, `[ ! -f "$crh" ] || mv -f "$crh" "$crp"; for f in "$hbk" "$crn" "$crh" "$crp"; do GONE; done; `
		gone = `"$hbk" "$crh" "$crn" ` + gone
		stands, relink = `{ STANDS || hlcan "$t"; }`, `[ "$hzgo" = 1 ] || hrelink || exit "$?"; hrests || exit "$?"; `
		// WHILE THE PATH IS A FILE THE RUN'S ENTRY STAYS (`hzkeeps`), and with it what every launch wrote: the
		// file is given back, the lock let go, the link made again, and then the hold looked at once more, since
		// another run may have come by then. Killed at any of it, the next look finds the hold as it was. One whose
		// path another run had as a link becomes a hold of that link then (`hzturn`), and ends as one. A path
		// another run holds is that one's to make the link: this end goes on to the next on the way.
		first = `hzgo= hzst= hzn3=0; while :; do `
		again = `if hzkeeps && [ -n "$mo" ]; then exit 7; fi; `
		relinked = `if [ "$hly" = 7 ]; then hzst=1 hzn3=$((hzn3+1)) hzx=0; if ! hzowes && hzmid; then hzn3=0; hznext || hzgo=1; elif ! hzowes && hzword; then hzst=; hzturn || hzgo=1; else hrelink || hzx=$?; if [ "$hzx" = 8 ]; then :; elif [ "$hzx" != 0 ]; then exit "$hzx"; elif [ -n "$hwk" ] && hzplain; then { hheld "$hwa" && hzmid && hznext && hzn3=0; } || hzgo=1; fi; fi; if [ -z "$hzgo" ] && [ "$hzn3" -ge 5 ]; then hzgo=2; fi; continue; fi; `
		done = `break; done; hzst=; `
		net = `[ -n "$b" ] || hznet || exit 1; `
		back = `if [ -n "$hzst" ] && ! hzwants && { hsame "$k" "$t" || { [ -e "$kNONE" ] && ! hhas "$t"; }; }; then hqb=1; elif { [ -n "$m" ] || [ -n "$r" ]; } && { [ -e "$k" ] || [ -e "$kNONE" ]; }; then hcut "$t" || :; ` +
			// Where the shared mark says a link another run's end wrote there, the run's own says it
			// too before that goes: a put-back cut short after it is finished by the run's alone.
			`if [ -n "$m" ] && [ -f "$crn" ] && [ ! -L "$crn" ] && hwas "$kNONE"; then cp "$kNONE" "$crp" && mv -f "$crp" "$crn" || exit 1; fi; ` +
			`hput "$k" "$kNONE" || exit "$?"; [ -z "$m" ] || hzsync || exit 1; hqb=1; fi; `
		own = `hmine || exit "$?"`
		leave = `elif [ -n "$m" ] && { [ -e "$k" ] || [ -e "$kNONE" ]; }; then OURS; hzleave "$t" "$k" "$kNONE" "$crl" || exit 1; `
	}
	return strings.NewReplacer("KLOST", lostFile(`"$k"`)+" || "+
		lostFile(`"$k`+heldNone+`"`), "KGONE", sharedGone(failed), "GONE", removeAny(`"$f"`), "LOCK", `hlock "$t" "`+strings.TrimPrefix(failed, "$crl ")+`"`, "OURS", heldOurs(failed), "REAP", reap,
		"STANDS", sharedStands(`"$t"`), "NONE", heldNone, "DIRS", heldDirs, "SHARED", heldShared, "LOOK", look).Replace(
		`( t=$hwt b= m=; [ -z "$hqt" ] || t=; ` +
			`o=; if [ -f "$cro" ] && [ ! -L "$cro" ]; then o=$(cat "$cro") || o=; fi; ` + first +
			// ITS STEPS IN A SUBSHELL OF THEIR OWN, so the lock goes however they
			// end, in a script's EXIT trap too ([heldFree]).
			`if [ -n "$t" ] && ` + stands + `; then LOCK; hly=0; ( b= m= mo=; if [ -n "$o" ]; then ` +
			`{ [ -e "$k.d/$o" ] || [ -L "$k.d/$o" ]; } && mo=1; elif [ -n "$crb" ]; then for f in "$k.d"/*; do ` +
			`[ -f "$f" ] && [ ! -L "$f" ] || continue; eh= ep= eb=; { IFS= read -r eh; IFS= read -r ep; IFS= read -r eb; } < "$f" || :; ` +
			`if [ "$eb" = "$crb" ] && [ "$ep" = "$crh" ]; then o=${f##*/} mo=1; break; fi; done; fi; ` +
			`if [ -z "$mo" ]; then ! hheld "$t" || b=-; ` + own + `; if [ -z "$b" ] && { [ ! -e "$k" ] || [ -f "$crh" ] || [ -f "$crn" ] || hsame "$k" "$t"; }; then KGONE; rmdir "$k.d" 2> /dev/null || :; ` + net + `fi; else LOOK` + lost + `REAP; if [ -z "$b" ]; then OURS; ` + back + leave + `fi; ` + own + `; ` + again + net +
			// THE ENTRY STRAIGHT AFTER THE COPY, the lock still held: a hold taken between the two would
			// count this run as one that holds the file, and leave it. ASKED FOR AGAIN once the entry is
			// gone, while the run's copy still stands for the next look; that goes in one step then.
			`if [ -z "$b" ]; then KGONE; fi; OURS; hdel -f "$k.d/$o"; OURS; ` + held +
			`[ -n "$b" ] || rmdir "$k.d" 2> /dev/null; fi; ` +
			// The directories a hold made are the last one's to remove, once the lock in them is gone.
			`if [ -n "$b" ]; then hmerge "$crm" "$kDIRS" "$k.lockn.$hln"; elif hhas "$kDIRS"; then hmerge "$kDIRS" "$crm" "$crp" && OURS && hdel -f "$kDIRS"; fi ) || hly=$?; hlfree; ` + relinked + `[ "$hly" = 0 ] || exit "$hly"; ` +
			`else ` + own + `; fi; ` + done + relink + `for f in ` + gone + `; do GONE; done )`)
}

// dropDeadHold is the shell giving the file the shell word live names back
// from a shared hold whose every lease has lapsed ([heldLeaseReapKept]), as the
// next hold of it would ([holdHomeWith]), and removing the hold's records: beside
// live itself and every place its links lead by ([homeWays]). Like a
// hold's, its put-back writes no [heldBegun], and having no directory of a run's,
// no [heldMoved]. settle is as [putBackHomeWord] has it.
func dropDeadHold(live, settle string) string {
	return `( hln=; ` + heldCopy + heldBack() + homeMade + settle + homeWays() + `l=` + live + ` hbk= haw= hcs=; hways "$l" )`
}

// homeWays is the shell function `hways PATH` looking for a dead run's hold ([dropDeadBeside])
// beside PATH and beside each place the links from there lead by, the last one missing too, but
// for the one hcs names (first, last): a home's link may lead to another's, held at its own path,
// and a file once held may be a link by now. Each link is read before the look beside it, which
// may change it, and counted from its own directory; a ring ends the walk back at PATH, or after
// 40, Linux's own bound. It fails where a look did.
func homeWays() string {
	return `hways() { hcw=$1 hcf= hcn=0 hcr=0; while hwhere "$hcw"; hcw=$hwp; [ -n "$hcw" ] && [ "$hcw" != "$hcf" ] && [ "$hcn" -le 40 ]; do ` +
		`[ -n "$hcf" ] || hcf=$hcw; hce=; [ ! -L "$hcw" ] || { hce=$(readlink "$hcw" && echo .) || hce=; hce=${hce%??}; }; ` +
		`case $hce in "" | /*) ;; *) dirup "$hcw"; hce=${dru%/}/$hce;; esac; ` +
		`if { [ "$hcs" != first ] || [ "$hcn" != 0 ]; } && { [ "$hcs" != last ] || [ -n "$hce" ]; }; then ( hwa=$hcf t=$hcw; ` + dropDeadBeside() + ` ) || hcr=1; fi; ` +
		`[ -n "$hce" ] || break; hcn=$((hcn+1)) hcw=$hce; done; return "$hcr"; }; `
}

// dropDeadBeside is [dropDeadHold] for the hold beside the file "$t", in a subshell
// of its own that has the functions. It waits for no live run's lock ([heldLockNow]).
// A lock, or what a take of it left, that a killed launch left with no hold beside it
// goes too. One a live run is in is left as it is, and so is one whose person's own
// could not go back, for the next look or hold.
func dropDeadBeside() string {
	return strings.NewReplacer("RESTORE", sharedRestore(`"$l"`, "exit 0", "exit 0"),
		"KLOST", lostFile(`"$k"`)+" || "+lostFile(`"$k`+heldNone+`"`), "KGONE", sharedGone("$l was not put back"), "LOCK", heldLockNow(),
		"OURS", heldOurs("$l was not put back"), "REAP", heldLeaseReapKept(), "STANDS", sharedStands(`"$t"`), "NONE", heldNone,
		"SHARED", heldShared, "DIRS", heldDirs).Replace(
		`k=$tSHARED o=; set -- "$k.lock"*; [ -e "$1" ] || STANDS || exit 0; LOCK; REAP; ` +
			`[ -z "$b" ] || exit 0; OURS; ` +
			`if [ -n "$r" ] && ! { KLOST; } && { [ -e "$k" ] || [ -e "$kNONE" ]; }; then RESTORE; fi; OURS; ` + heldDeadGone() + `; ` +
			`KGONE; rmdir "$k.d" 2> /dev/null || :; ` +
			`[ ! -f "$kDIRS" ] || [ -L "$kDIRS" ] || { hmd=$(cat "$kDIRS"); OURS; hdel -f "$kDIRS"; hwt=$t; hlfree; hunmake "$hmd"; }`)
}

// homeLeftMark begins the line a put-back under the clear prints for what of
// a harness's home a lost record leaves ([homeLost]), the kind after it.
const homeLeftMark = "crewlet-home-left:"

// homeLost is the shell for a record of the run's a put-back found lost
// ([lostFile]), of the home file at the shell word live, kind being what of
// the home it held. Under the clear (`chl` set, [Runner.ClearArtifacts]) it
// prints kind's line ([homeLeftMark]) and removes the records (words, shell
// words); in a run's own script it leaves them for that clear, failing with
// words on the error stream, so the clear says it.
func homeLost(words string, kind sandbox.HomeLeftKind, live string) string {
	return fmt.Sprintf(`if [ -n "${chl-}" ]; then echo %s; for crf in %s; do %s; done; else echo "crewlet: "%s" was `+
		`not put back: what held it is no file" >&2; false; fi`, homeLeftMark+string(kind), words, removeAny(`"$crf"`), live)
}

// lostFile is the shell test for a record at the shell word at that is no
// regular file a run's script wrote: a link, a directory, a fifo.
func lostFile(at string) string {
	return `{ [ -L ` + at + ` ] || { [ -e ` + at + ` ] && [ ! -f ` + at + ` ]; }; }`
}

// mayStand is the shell test whether anything stands at "$hdf", or none can be told to: its
// directory is missing, or closed to a look, where `rm` alone says which.
const mayStand = `{ [ -e "$hdf" ] || [ -L "$hdf" ] || [ ! -x "${hdf%/*}" ]; }`

// removeAny is the shell removing whatever stands at the shell words paths, a
// link and never its target, a directory whole once it is opened (the run's
// files being the box user's): by one program, however many they are, and by none
// where nothing stands there ([mayStand]).
func removeAny(paths ...string) string {
	all := strings.Join(paths, " ")
	return `{ hdg=; for hdf in ` + all + `; do [ -L "$hdf" ] || [ ! -d "$hdf" ] || chmod -R u+rwx -- "$hdf" 2> /dev/null; ` +
		`! ` + mayStand + ` || hdg=1; done; [ -z "$hdg" ] || rm -rf -- ` + all + `; }`
}

// everyStep is the shell running each of steps whatever came of the ones
// before, failing where any failed, the first failure's words first on the
// error stream: a put-back that will not go back is reported and never keeps
// a later, independent step from running. A subshell, so a step's own
// variables stay its own.
func everyStep(steps ...string) string {
	var b strings.Builder
	b.WriteString("( r=0")
	for _, step := range steps {
		b.WriteString("; { " + step + "; } || r=1")
	}
	b.WriteString(`; [ "$r" = 0 ] )`)
	return b.String()
}
