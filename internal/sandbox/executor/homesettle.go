package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// homeSettings is a harness's settings file in the box's home as a run holds it: the
// harness by the name [homesettings.For] has for it, the file, where it is held, the
// run's note helper, which tells the run's entries from a person's change, and the box; closes,
// whether the launch closes the file to others while its harness runs ([launchedStands]).
type homeSettings struct {
	harness, live, held, helper, home, box string
	launched                               string // the file as the run's launch wrote it
	closes                                 bool
}

func (p Paths) codexSettings() homeSettings {
	return homeSettings{"codex", p.CodexLiveConfig(), p.CodexHomeConfig(), p.CodexNoteHelper(), p.Home, p.Box, p.LaunchedSettings(), true}
}

func (p Paths) copilotSettings() homeSettings {
	return homeSettings{"copilot", p.CopilotSettings(), p.CopilotHeldSettings(), p.CopilotNoteHelper(), p.Home, p.Box, p.LaunchedSettings(), false}
}

func (p Paths) grokSettings() homeSettings {
	return homeSettings{"grok", p.GrokConfig(), p.GrokConfigBox(), p.GrokNoteHelper(), p.Home, p.Box, p.LaunchedSettings(), false}
}

func (p Paths) kimiSettings() homeSettings {
	return homeSettings{"kimi-code", p.KimiMCPConfig(), p.KimiHomeMCPConfig(), p.KimiNoteHelper(), p.Home, p.Box, p.LaunchedSettings(), false}
}

func (p Paths) museSettings() homeSettings {
	return homeSettings{"muse-code", p.MuseSettings(), p.MuseHeldSettings(), p.MuseNoteHelper(), p.Home, p.Box, p.LaunchedSettings(), false}
}

// putBack is the shell putting the file back once its run has stopped ([putBackHome]).
func (s homeSettings) putBack() string { return putBackHome(s.live, s.held, s.box, s.settle()) }

// stillHeld reports whether a run's own stands in the file's place, this box's run or, where their homes
// lead to one file, another's: a hold's copy of the home's, or its mark of none, stays until it is given back.
func (s homeSettings) stillHeld(ctx context.Context, box sandbox.Sandbox) (bool, error) {
	held := shellword.Quote(s.held)
	res, err := box.Exec(ctx, homeTarget(shellword.Quote(s.live), "hct")+`; if [ -e `+held+` ] || [ -e `+held+heldNone+
		` ] || { [ -n "$hct" ] && `+sharedStands(`"$hct"`)+`; }; then echo held; fi`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = heldFailure(res)
	}
	if err != nil {
		return false, fmt.Errorf("executor: asking the box whether %s is its home's own: %w", s.live, err)
	}
	return strings.TrimSpace(res.Stdout) != "", nil
}

// The records a settings file's hold keeps beside the copy given back, "$k" or a run's own. EACH MAY
// HOLD A RUN'S BRIDGE TOKEN, so all are their owner's alone and go with the copy.
const (
	// heldRan, a directory, is the last launch's: `launched`, the file as it wrote it, `from`,
	// the person's own it wrote it over, and `was`, the file as it stood before, each missing
	// for no file. `whole` says the write was over. It is made beside its place, `ready` last, and moved there.
	//
	// `first` is the copy as that launch left it, `nofirst` that there was none, once a look has changed
	// it, and `last` the file as that look read it, none where it told nothing: EVERY LOOK STARTS AT `first`,
	// or a save taking a change back would read as the launch's own text.
	heldRan = ".ran"
	// heldWrites, a directory, is what EVERY launch over the file wrote since the hold began, the last among
	// them, a directory each by its number: `launched` and `from` as heldRan has them, or a mark that there was
	// none, and `by.<sum>` for each path that was a link to the file then, its checksum. The note helper goes by
	// all of them ([homesettings.Texts]): an editor open since before a launch saves an earlier one's text.
	heldWrites = ".wrote"
	//
	// heldLaunches is how many it keeps, the oldest going first: runs that overlap without a break never let
	// a hold end. A text older than all of them is held to the last launch's, or the place's: what that old run had
	// there and no kept one has too stays as if the person had written it.
	heldLaunches = 64
	// heldLook is the file as a look read it.
	heldLook = ".now"
	// heldWhen is that file's times, as a look first read there what somebody saved, or as the first launch found it: OUR OWN
	// WRITES move them, and no save's time is taken from what one of them left. Written beside its place and moved there: a look cut
	// short leaves the one before, or none.
	heldWhen = ".when"
	// heldSince is that file's times as the shared copy was made of it: THOSE OF ITS LAST SAVE, not of when the link there became a file. A look
	// that takes a later save up leaves that one's in [heldWhen], which counts then.
	heldSince = ".since"
	// heldOut is what the copy is to be.
	heldOut = ".out"
	// heldGave marks a put-back writing the copy into the file, and holds that file's number: what stands in it may be
	// the copy's beginning, as with [heldBegun], or what somebody made of that: the note helper keeps it beside the file.
	heldGave = ".gave"
	// heldHalves, a directory, names by its checksum each path of a run's that was a file, no link, as a launch made a half
	// written file whole: what is saved there, looked at by nobody yet, may have been made from that half.
	heldHalves = ".halves"
	// heldTold is, until a launch writes the file, its text as what a run that is over had left in it was last named, by
	// the hold or a look: the file has it until then, and what was saved there since nobody has named (the note helper's settings-back).
	heldTold = ".told"
	// heldRuns lists the homes of the runs that held the file, a line each.
	heldRuns = ".runs"
	// heldMine, as heldWrites, is what this box's own launches wrote, beside the run's own copy: another's
	// end may have taken the file's records along ([homePut]'s hrelink says when).
	heldMine = ".mine"
	// heldFrom is a private hold's own copy as it was made, a look since having changed it.
	heldFrom = ".from"
	// heldOver is a file saved over the link the home's path was, as a look read it.
	heldOver = ".over"
	// heldSeen is that beside the run's own copy, for the link to be made again over it ([homePut]).
	heldSeen = ".seen"
	// heldAlong, a directory beside it, is each file on the way to the settings file that was a link, by its path's checksum, as the look
	// at the home's own path took it up (`hzway`): its own turn only makes it the link again.
	heldAlong = ".along"
	// heldTurned, a directory beside it, is of a path the run held as a file, as its hold became one of the link that path was
	// (`hzturn`): its text, until a look took that up or the note helper has held the result to it, its path, what the person had
	// (heldLent's `own`), its times (heldWhen), and what every launch wrote there (heldWrites), which a file saved there later may have.
	// Of a hold that becomes one of the path itself (`hzmoved`), the copy by then and as the last launch left it.
	heldTurned = ".turned"
	// heldLinked, beside it, is what the file read as that link was made again: what is saved over the link next was read there.
	heldLinked = ".linked"
	// heldLed marks that beside it that the path was a link still once the file had been given back: a file
	// saved there next stays where they made it, WITHOUT WHAT A RUN'S LAUNCH WROTE, since another run may have
	// launched by then, and where that can't be told it is set aside (`hzleft`).
	heldLed = ".led"
	// heldShut is the number and the mode of the file as a put-back closed it for its write, or a launch.
	heldShut = ".shut"
	// heldLeft names the file a run no longer holds, its link having become one, and the entry it had there:
	// what lies beside that file goes by it, after a kill too.
	heldLeft = ".left"
	// heldLent, a directory beside the shared copy of a path, is the word of a run that had the path as a link,
	// for whoever ends last there to make it again: where that led, the file, and the person's own as that run's
	// launch started from it, which tells what was changed at the path since.
	heldLent = ".link"
)

// unsettled is what a hold of anything but a settings file does at each step [homeSettings.settle]
// has: `hgiven` is `hback` alone.
const unsettled = `hzd= hzn=; hzrm() { :; }; hzgone() { :; }; hzruns() { :; }; hzsync() { :; }; hzstill() { :; }; hzlooks() { :; }; hzmark() { :; }; hzshut() { hmode "$1"; }; ` + writeByPath +
	`hzleave() { :; }; hzled() { return 1; }; hzseen() { [ -z "${che-}" ] || hsame "$1" "$hwt"; }; hzmoved() { :; }; hztake() { :; }; hzspare() { return 1; }; hzstray() { :; }; hzkeeps() { return 1; }; hzpast() { return 1; }; hzonly() { return 1; }; hzstays() { return 1; }; hzhand() { :; }; hznet() { :; }; hzclean() { :; }; hzsince() { :; }; hzfresh() { :; }; hzlaid() { :; }; hztell() { return 1; }; hgiven() { hback "$@"; }; `

// writeByPath is the shell functions that write a file, and give it a mode, where no note helper does ([writeOpened]): `hzwrite FILE
// NUMBER` puts stdin there, and `hzgive MODE FILE NUMBER` is `chmod`. Each program opens FILE by itself. `hzready` settles who writes.
const writeByPath = `hzready() { :; }; hzwrite() { cat > "$1"; }; hzgive() { chmod "$1" "$2"; }; `

// writeOpened is those by the note helper HELPER, ON THE FILE THAT WAS LOOKED AT AND NO OTHER: it opens FILE once, holds that to
// NUMBER and to the text the look read, and works on what it opened (its settings-put and settings-mode). One that has
// another file or text by then is to be looked at again (hzn), and so is one the helper was stopped at or that was saved
// over behind it (hzwz): only where it did nothing, and the file stands as the look read it, is it written by its path.
// Where it met the other before it wrote, no mark says that somebody saved a half ("$hzbGAVE"): of a helper that knows the
// word, 2 is a crash, which may have left one. hzc is 16 after an `hzgive` that met another file, whose mode is somebody's.
//
// NOTHING STARTS BETWEEN THAT MARK AND THE WRITE, since what is saved there reads as made from a half. So `hzready` asks once, before
// it, whether there is a helper that knows these words (hzhw), by one that does nothing: no file has the number 0. Where there is
// none, or an older one, the script writes by itself, with no look more ([writeByPath]): each would leave somebody's save, or a
// mode they set, one program longer to come in.
const writeOpened = `hzready() { [ -z "${hzhw-}" ] || return 0; hzhw=no; [ -f HELPER ] && [ ! -L HELPER ] || return 0; [ -x HELPER ] || chmod 700 HELPER 2> /dev/null || :; ` +
	`if HELPER -adapter settings-mode -mode 700 -file HELPER -number 0 < /dev/null > /dev/null 2>&1; then hzhw=yes; else case $? in 2|126|127) ;; *) hzhw=yes;; esac; fi; }; ` +
	`hzopen() { hzready; hzc=2; [ "$hzhw" = no ] || { hzc=0; HELPER "$@" || hzc=$?; }; }; ` +
	`hzpath() { case $hzc in 15|126|127) hino "$1" && [ "$hin" = "$2" ] && hzstill "$1" && [ ! -L "$1" ] && return 0; hzc=16;; 1) return 1;; 16) ;; *) hzwz=1;; esac; [ "$hzc" != 16 ] || [ -z "${hzwg-}" ] || hdel -f "$hzbGAVE"; hzn=1; return 1; }; ` +
	`hzwrite() { hzready; [ "$hzhw" = yes ] || { hzc=2; cat > "$1"; return "$?"; }; hzx=; [ -z "$hzd" ] || hzx=$hzbNOW; hzopen -adapter settings-put -file "$1" -number "$2" -now "$hzx" -was "${hbq-}"; [ "$hzc" != 0 ] || return 0; hzpath "$1" "$2" && cat > "$1"; }; ` +
	`hzgive() { hzready; [ "$hzhw" = yes ] || { hzc=16; [ ! -L "$2" ] || return 1; hzc=2; chmod "$1" "$2"; return "$?"; }; hzopen -adapter settings-mode -mode "$1" -file "$2" -number "$3" < /dev/null; [ "$hzc" != 0 ] || return 0; case $hzc in 2|15|126|127) hino "$2" && [ "$hin" = "$3" ] && [ ! -L "$2" ] || { hzc=16; return 1; }; chmod "$1" "$2";; *) return 1;; esac; }; `

// writesGone takes the launches' records away in one step, as they are removed: HALF OF ONE would read as
// another launch's, and what a person had there as that run's own.
const writesGone = `for hzf in WRITES MINE; do [ ! -d "$hzb$hzf" ] || { hdel -rf "$hzb$hzf.gone"; mv -f "$hzb$hzf" "$hzb$hzf.gone"; }; done; `

// settling is the shell functions of a put-back that settles what it finds before it writes, own
// being its `hsettle` ([homeSettings.settle], [skillSettle]):
//
//   - `hgiven FILE COPY NONE NAMED` settles, then gives FILE back ([heldBack]), and again where
//     FILE was saved in between (hzn), its records gone once that is done, but while `hzkeeps`.
//   - `hzstill FILE`: FILE still reads as the look read it, heldLook, which `hzlooks COPY [FILE]` alone takes beside COPY, and `hzsteady` what was saved over a link to it.
func settling(own string) string {
	return strings.NewReplacer("RANNEW", heldRan+".new", "RANOLD", heldRan+".old", "RAN", heldRan, "NOW", heldLook, "OUT", heldOut, "GAVE", heldGave,
		"RUNS", heldRuns, "FROM", heldFrom, "OVER", heldOver, "SHUT", heldShut, "WRITES", heldWrites, "MINE", heldMine, "HALVES", heldHalves, "TOLD", heldTold, "WHEN", heldWhen, "SINCE", heldSince, "LENT", heldLent).Replace(
		writeByPath+`hzp=; hzkeeps() { return 1; }; hzpast() { return 1; }; hzonly() { return 1; }; hzstays() { return 1; }; hzhand() { :; }; hznet() { :; }; hzclean() { :; }; hzsince() { :; }; hzfresh() { :; }; hzlaid() { :; }; hztell() { return 1; }; hzsteady() { :; }; hzfree() { :; }; hzshut() { hmode "$1"; }; hzrm() { `+writesGone+`for hzf in WRITES WRITES.gone MINE MINE.gone NOW WHEN WHEN.new SINCE OUT GAVE HALVES TOLD TOLD.new RANNEW RANOLD RAN RUNS FROM OVER SHUT .new; do ! hhas "$hzb$hzf" || `+removeAny(`"$hzb$hzf"`)+`; done; }; `+
			`hzgone() { hzb=$k; ! hours || { hzrm; for hzf in LENT LENT.new; do ! hhas "$k$hzf" || hdel -rf "$k$hzf"; done; }; }; `+
			`hzstill() { [ -n "$hzd" ] || return 0; if [ -e "$hzbNOW" ]; then hsame "$hzbNOW" "$1"; else ! hhas "$1"; fi; }; `+
			`hzlooks() { hzb=$1 hzd=1; hdel -f "$hzbNOW"; [ ! -f "${2-}" ] || ( umask 077; cat < "$2" > "$hzbNOW" ) 2> /dev/null; }; `+
			`hgiven() { hzi=0 hzb=$2; while :; do hzn= hzw=; hsettle "$1" "$2" "$3" "$4" || return 1; hzq=0; hback "$1" "$2" "$3" "$4" || hzq=$?; hzb=$2; `+
			`if [ "$hzq" = 0 ] && { ! hzfree || ! hzsteady; }; then hzn=1; elif [ "$hzq" = 0 ]; then hours || return 1; hzkeeps || hzrm; hzd=; return 0; fi; [ -n "$hzn" ] || return "$hzq"; hzi=$((hzi+1)); `+
			`[ -z "$hzw" ] || echo "crewlet: $4 was saved again since, and is looked at once more" >&2; `+
			`[ "$hzi" -lt 5 ] || { echo "crewlet: $4 was not put back: it kept changing" >&2; return 1; }; done; }; `) + own
}

// settleModes is the shell by which A COPY IS OPEN TO NOBODY THE FILE IS CLOSED TO BY NOW: a launch keeps
// the file's mode, so somebody closed it, but where a put-back did for its write, or a launch (hzclose).
//
//   - `hzgrant FILE COPY NONE` sets hmo to the mode COPY is to have, and `hzbar FILE COPY NONE` gives it that.
//   - `hzbars MODE` takes from hmo what MODE lacks, and `hzmode FILE [NUMBER]` sets it to FILE's, or to the one it
//     had as a put-back closed it (heldShut), which `hzshut FILE COPY` notes of the number hin holds, asked for no
//     second time, for a file saved since has another; COPY is narrowed once more. hzraw is
//     FILE's own as the look read it: a mode set since is somebody's, and stays ([heldBack]).
const settleModes = `hzwide() { hza=$1; while [ "${#hza}" -lt 4 ]; do hza=0$hza; done; }; ` +
	`hzbars() { [ -n "$1" ] && [ -n "$hmo" ] || { hmo=; return 0; }; hzwide "$1"; hzx=$hza; hzwide "$hmo"; hzy=$hza; hmo=; ` +
	`while [ -n "$hzx" ]; do hz1=${hzx%"${hzx#?}"} hz2=${hzy%"${hzy#?}"}; [ "${#hz1}${#hz2}" = 11 ] || { hmo=; return 0; }; hmo=$hmo$((hz1 & hz2)); hzx=${hzx#?} hzy=${hzy#?}; done; while [ "${#hmo}" -gt 1 ] && [ "${hmo#0}" != "$hmo" ]; do hmo=${hmo#0}; done; }; ` +
	`hzmode() { hmode "$1"; hzm0=$hmo; [ "$hmo" = 600 ] && [ -f "$hzbSHUT" ] && { [ -n "${2-}" ] || hino "$1"; } && { read -r hzx && read -r hzy; } < "$hzbSHUT" && [ "$hzx" = "$hin" ] && hmo=$hzy; return 0; }; ` +
	// Whose closing it is can't be told of a file closed already: one closed by hand after a launch did so reads as the launch's.
	`hzours() { hmode "$1"; [ "$hmo" = 600 ] || return 1; hzmode "$1"; [ "$hmo" != 600 ]; }; ` +
	// THE NUMBER FIRST, and that file alone is closed: one saved since is another's, whose mode was never noted.
	`hzclose() { hzwj=0; while [ ! -L "$1" ] && hino "$1"; do hzwi=$hin; hmode "$1"; [ "$hmo" != 600 ] || return 0; ` +
	`[ -z "$hmo" ] || ( umask 077; printf '%s\n' "$hzwi" "$hmo" > "$hzbSHUT" ) || return 1; ! hzgive 600 "$1" "$hzwi" || return 0; ` +
	`hzwj=$((hzwj+1)); [ "${hzc-}" = 16 ] && [ "$hzwj" -lt 5 ] || return 1; done; hmode "$1"; [ "$hmo" = 600 ]; }; ` +
	`hzshut() { hzmode "$1" "$hin"; [ ! -L "$1" ] || return 1; hzu=$hmo; hzbars "$hbm"; [ -z "$hmo" ] || [ "$hmo" = "$hbm" ] || { chmod "$hmo" "$2" && hbm=$hmo; } || return 1; hmo=$hzu; ( umask 077; printf '%s\n' "$hin" "$hmo" > "$hzbSHUT" ); }; ` +
	`hzgrant() { if [ -e "$hzr/first" ]; then hmode "$hzr/first"; elif [ -f "$2" ] && [ ! -e "$3" ]; then hmode "$2"; elif [ -f "$1" ]; then hzmode "$1"; else hmo=777; fi; ` +
	`if [ -f "$1" ]; then hzg=$hmo; hzmode "$1"; hzbars "$hzg"; fi; for hzf in "$hzr"/over.*/mode; do [ ! -f "$hzf" ] || { hzg=$hmo; read -r hmo < "$hzf" || hmo=; hzbars "$hzg"; }; done; }; ` +
	`hzbar() { [ -f "$2" ] && [ ! -e "$3" ] || return 0; hzgrant "$@"; [ ! -f "$1" ] || hzraw="$hzm0 $1"; [ -n "$hmo" ] || return 0; hzh=$hmo; hmode "$2"; [ "$hmo" != "$hzh" ] || return 0; hzkeep "$2" "$3" && chmod "$hzh" "$2"; }; `

// settleHalf is the shell function by which EVERY SAVE IS ASKED ABOUT what it was made from. `hzhalf TEXT COPY` sets hzha to what
// stopped as it wrote the file, a put-back (heldGave), a launch (no `whole`), or a write, where it may be either, where TEXT is what
// that one left, or was made of it: it reads as none of the whole texts that stood there. What a save made from a half lacks, nobody took out, so the
// helper gives the person's own back and keeps the save beside it. One over the link is asked about as it is first seen, by
// the file it was read from, or by heldHalves once a launch has made that whole, and `half` in its record says so from then on (`hzover`).
const settleHalf = `hzhalf() { hzha=; [ -f "$1" ] || return 0; [ ! -d "$hzr" ] || [ -e "$hzr/whole" ] || hzha=launch; if [ -e "$hzbGAVE" ]; then hzha=${hzha:+write}; hzha=${hzha:-put-back}; elif [ -z "$hzha" ] || hsame "$1" "$hzr/was"; then hzha=; return 0; fi; ` +
	`for hzf in "$2" "$hzr/launched" "$hzr/last"; do ! hsame "$1" "$hzf" || hzha=; done; }; `

// settleOver is the shell for a file saved over the link the home's path was ([homePut]'s hwa and hwk). `hzover COPY NONE`
// records it, where no other run holds the path as a file, hzp then being that path, for `hsettle` to
// have both taken up; `hzleave FILE COPY NONE NAMED` has it alone, for a run ending while others hold FILE. `hzsteady`: it
// reads so still. `hzseen PATH`: as what was taken up, or, nothing being so, as FILE: a later save that reads as FILE takes that back. `hzfree` marks the path a link as FILE is given back
// (heldLed), `hzled PATH`: a file saved since, holding nothing of a run's now, and `hzpast`: one saved as but the last
// records were left. `hzkeeps`: the path is a file still, so the records stay until it is the link (hzgo: it won't be).
// `hzmoved`: the file was moved over that link, or is gone and the path stands: THE PATH STAYS A FILE, the run's hold
// one of its own there, by the same copy and record; `hzlet` ends the one it was (heldLeft). `hzelse FILE`: a path some
// holder has FILE by is a file, or leads to one, so FILE gone is no deletion, but where a launch put it for a link that led
// nowhere. `hzname PATH` sets hzg to PATH's checksum, `over.<sum>`'s, and `hzplace PATH` hze to the last launch's record PATH
// was a link to the file for, else the box's own, else the last: for where THE TEXT ITSELF TELLS NOTHING.
const settleOver = `hzplace() { hzname "$1" || return 1; hze=$hzbRAN hzj=0; for hzf in "$hzbWRITES"/*/by."$hzg"; do [ -e "$hzf" ] || continue; hzf=${hzf%/*}; hzx=${hzf##*/}; if LATER; then hzj=$hzx hze=$hzf; fi; done; ` +
	`[ "$hzj" = 0 ] && [ "$1" != "${hwt-}" ] && [ -n "${crh-}" ] || return 0; for hzf in "$crhMINE"/*; do [ -d "$hzf" ] || continue; hzx=${hzf##*/}; if LATER; then hzj=$hzx hze=$hzf; fi; done; }; ` +
	`hzname() { hzg=$(printf %s "$1" | cksum) && hzg=${hzg%% *} && [ -n "$hzg" ]; }; ` +
	`hzplain() { [ -f "$hwa" ] && [ ! -L "$hwa" ]; }; hzwants() { [ -n "${hwk-}" ] && [ -z "${hqa-}" ] && [ "$hwa" != "$hwt" ] && hzplain && ! hheld "$hwa"; }; ` +
	// A path another run holds by now is that run's to look at, whatever was taken up further on.
	`hzsteady() { ! hzplain || { [ -n "$hzp" ] && hsame "$hzbOVER" "$hwa"; } || ! hzwants; }; ` +
	// ONE THAT READS AS IT WAS TAKEN UP says nothing more, and one changed since is held to that, where
	// what it had said is in the copy by now and no record of it. WITH NO LAUNCH'S RECORD, what it is held to is what an earlier look read there, the records gone
	// since, or the copy, as if a launch had written nothing.
	// A launch since leaves what was taken up on record (hztook), for whoever looks there next.
	// IT IS READ ONCE, and that copy compared and noted: one saved between two reads would take the place of the text before it.
	// IT IS NOTED WHOLE OR NOT AT ALL: held to a beginning of it, the rest would be somebody's change.
	`hzover() { hzovers "$@" && hzway "$@"; }; hzovers() { hzp= hzanew= hzr=$hzbRAN; hzwhole || return 1; [ -z "${crh-}" ] || hdel -f "$crhLED"; hzwants && hzplace "$hwa" || return 0; ( umask 077; cat < "$hwa" > "$hzbOVER" ) || { echo "crewlet: $hwa could not be looked at, so nothing was put back there" >&2; return 1; }; hzt1= hzt2=$hzr/over.$hzg hzaf=; if [ -n "${crh-}" ] && [ -f "$crhSEEN" ]; then ` +
	`if hsame "$hzbOVER" "$crhSEEN" && { [ ! -d "$hzt2" ] || hsame "$hzbOVER" "$hzt2/text"; }; then hdel -f "$crhLINKED"; hzp=$hwa; return 0; fi; [ -d "$hzt2" ] || hzt1=$crhSEEN; fi; ` +
	// ONE SAVED AFTER ANOTHER THAT WAS TAKEN UP goes on top of it (`after`), that one's record staying beside it, read first: it is held to what
	// stood there before, the other's text, or, once the link was made again, the file. None can go while looks start at `first`: there is one
	// for each look since the last launch that found another text, so a put-back's or a killed one's.
	`hzprior "$@" || return 1; if [ -d "$hzt2" ] && ! hsame "$hzbOVER" "$hzt2/text"; then hzolder || return 1; fi; ` +
	`if [ -d "$hzt2" ]; then hzt1=$hzt2/seen; [ ! -e "$hzt2/after" ] || hzaf=1; else for hzf in "$hzr"/over.0*".$hzg"; do [ ! -f "$hzf/text" ] || hzt1=$hzf/text hzaf=1; done; ` +
	`[ -z "${crh-}" ] || [ ! -f "$crhLINKED" ] || hzt1=$crhLINKED hzaf=1; fi; [ -f "$hzt1" ] || hzt1=; ` +
	// One saved where the last save still stood was read from that, never from the file.
	`hzha=; if [ -d "$hzt2" ]; then [ ! -e "$hzt2/half" ] || hzha=1; elif [ -z "$hzt1" ] || [ "$hzt1" = "${crh-}LINKED" ]; then hzhalf "$hwt" "$1"; [ ! -e "$hzbHALVES/$hzg" ] || hzha=1; fi; ` +
	`hzfar; ( umask 077; hzrec "$hwa" "$hzbOVER" "$@" && ` +
	`{ [ -z "${crh-}" ] || { cat < "$hzbOVER" > "$crhSEEN" && hdel -f "$crhLINKED"; }; } ) || { echo "crewlet: $hwa could not be looked at, so nothing was put back there" >&2; return 1; }; hztaken; hzp=$hwa hzanew=1; }; ` +
	`hztaken() { [ -n "${crh-}" ] && [ -f "$crhTURNED/text" ] || return 0; for hzf in "$hzr"/over.0*".$hzg" "$hzr/over.$hzg"; do ! hsame "$hzf/text" "$crhTURNED/text" || { hdel -f "$crhTURNED/text"; return "$?"; }; done; }; ` +
	`hzolder() { hzf=over.0; while [ -e "$hzr/$hzf.$hzg" ]; do hzf=${hzf}z; done; mv -f "$hzt2" "$hzr/$hzf.$hzg"; }; ` +
	// WHAT STOOD AT A PATH AS ITS HOLD BECAME ONE OF THE LINK (heldTurned) is taken up before one saved over it since: that one was
	// made from it, or from what a launch wrote there, and says nothing of what it has in common with those.
	`hzprior() { [ -n "${crh-}" ] && [ -f "$crhTURNED/text" ] && ! hsame "$hzbOVER" "$crhTURNED/text" || return 0; for hzf in "$hzr"/over.0*".$hzg" "$hzt2"; do ! hsame "$hzf/text" "$crhTURNED/text" || return 0; done; ` +
	`if [ -d "$hzt2" ]; then hzolder || return 1; hzt1=$hzr/$hzf.$hzg/text hzaf=1; fi; hzha=; hzfar; ( umask 077; hzrec "$hwa" "$crhTURNED/text" "$@" ) || return 1; hzt1= hzaf=; }; ` +
	// ONE RECORD, of the text $2 saved at $1. ITS TIMES ARE READ BEFORE ANY STEP OF OURS moves them, and kept with that text.
	`hzrec() { hzwn=; [ ! -f "$hzr/over.$hzg/when" ] || ! hsame "$hzr/over.$hzg/text" "$2" || hzwn=$(cat "$hzr/over.$hzg/when"); [ -n "$hzwn" ] || [ -z "${crh-}" ] || [ ! -f "$crhTURNED/when" ] || ! hsame "$2" "$crhTURNED/text" || hzwn=$(printf '%s\n' "$hzwy"; cat "$crhTURNED/when"); [ -n "$hzwn" ] || hzwn=$(printf '%s\n' "$hzwy"; hztimes "$1"); ` +
	`{ [ -d "$hzr" ] || { hdel -rf "$hzr.new"; mkdir "$hzr.new" && { hzf=; [ -e "$4" ] || hzf=$3; [ -z "$hzf" ] || { cat < "$hzf" > "$hzr.new/launched" && cat < "$hzf" > "$hzr.new/from"; }; } && : > "$hzr.new/whole" && mv -f "$hzr.new" "$hzr"; }; } && ` +
	`hdel -rf "$hzr/new.over" && mkdir "$hzr/new.over" && cat < "$2" > "$hzr/new.over/text" && printf '%s\n' "$1" > "$hzr/new.over/path" && printf '%s\n' "$hzwn" > "$hzr/new.over/when" && hmode "$1" && printf '%s\n' "$hmo" > "$hzr/new.over/mode" && { [ -z "$hzaf" ] || : > "$hzr/new.over/after"; } && { [ -z "$hzha" ] || : > "$hzr/new.over/half"; } && ` +
	// THE FILE AS IT STANDS THEN goes along where the path is about to be the link again: what it has too is its own to say since.
	`{ [ ! -f "${hzbes-}" ] || cat < "$hzbes" > "$hzr/new.over/beside"; } && ` +
	`if [ -n "$hzt1" ]; then for hzf in launched from seen; do cat < "$hzt1" > "$hzr/new.over/$hzf" || return 1; done; else for hzf in launched from; do [ ! -f "$hze/$hzf" ] || cat < "$hze/$hzf" > "$hzr/new.over/$hzf" || return 1; done; [ "$hze" != "$hzbRAN" ] || hzbefore "$1" || return 1; fi && hdel -rf "$hzr/over.$hzg" && mv -f "$hzr/new.over" "$hzr/over.$hzg" && hdel -f "$hzbHALVES/$hzg"; }; ` +
	// What it was probably made from where its path led elsewhere until another run held the file: a launch's alone to say ([launchedStands]).
	`hzbefore() { :; }; hzsince() { ( umask 077; hztimes "$1" > "$2SINCE" ); }; ` +
	`hztimes() { stat -c '%Y %Z' -- "$1" 2> /dev/null || stat -f '%m %c' -- "$1" 2> /dev/null || :; }; ` +
	// How many links the home's path is from the file: of two whose order can't be told, the nearer the home counts.
	`hzfar() { hzwy=0 hzwf=${crh:+$crhPLACE}; [ -n "$hzwf" ] || hzwf=${hzpla-}; [ -f "$hzwf" ] || return 0; { IFS= read -r hzwx; IFS= read -r hzwx; IFS= read -r hzwx; while IFS= read -r hzwx && IFS= read -r hzwx; do hzwy=$((hzwy+1)); done; } < "$hzwf"; }; ` +
	// THE FURTHER LINKS THAT ARE FILES BY NOW are looked at with the home's path, a link itself or not: WHICH WAS SAVED LATER shows only
	// where all are known, before the file is given back. Another run's look may have been first, its records standing.
	`hzway() { [ -n "${hwk-}" ] && [ -z "${hqa-}" ] && [ "$hwa" != "$hwt" ] || return 0; hzfar; hzways hztakes "$@"; }; ` +
	// Of each before the file, hzwq, hzwx is what it read.
	`hzways() { [ -f "$hzwf" ] && [ "$hwa" != "$hwt" ] || return 0; { IFS= read -r hzwx; IFS= read -r hzwx; IFS= read -r hzwx; while IFS= read -r hzwq && IFS= read -r hzwx; do hzwy=$((hzwy-1)); ` +
	`[ "$hzwq" != "$hwt" ] || break; [ -f "$hzwq" ] && [ ! -L "$hzwq" ] && [ "$hzwq" != "$hwa" ] && hstill "$hzwq" || continue; "$@" || return 1; done; } < "$hzwf"; }; ` +
	`hztakes() { ! hheld "$hzwq" || return 0; hzone "$hzwq" "$@" || { echo "crewlet: $hzwq could not be looked at, so nothing was put back there" >&2; return 1; }; hzp=$hzwq; }; ` +
	`hzone() { hzwr=0 hzwl=${hzwf%PLACE}ALONG; ( umask 077; cat < "$1" > "$hzwl.new" ) && hzfurther "$@" || hzwr=1; hdel -f "$hzwl.new"; return "$hzwr"; }; ` +
	`hzfurther() { hzplace "$1" || return 1; hzt1= hzaf= hzha= hzt2=$hzr/over.$hzg hzwt=$hzwl/$hzg; if [ -d "$hzt2" ]; then ! hsame "$hzwl.new" "$hzt2/text" || { hzalong; return "$?"; }; ` +
	`hzolder || return 1; hzt1=$hzr/$hzf.$hzg/text hzaf=1; ` +
	`elif [ -f "$hzwt" ]; then ! hsame "$hzwl.new" "$hzwt" || return 0; hzt1=$hzwt; else hzhalf "$hwt" "$2"; [ ! -e "$hzbHALVES/$hzg" ] || hzha=1; fi; ` +
	`hzanew=1; ( umask 077; hzrec "$1" "$hzwl.new" "$2" "$3" ) && hzalong; }; ` +
	// ONE AN END TOOK UP has no record left once the file was given back, only its text beside the hold (heldAlong): it says nothing more, and is made the
	// link again as any that a look took up.
	`hzheard() { hzname "$1" && { hsame "$hzr/over.$hzg/text" "$1" || hsame "${hzwf%PLACE}ALONG/$hzg" "$1"; }; }; ` +
	// A launch makes it the link again at once, so what is saved there next was read through it.
	`hzalong() { [ -n "${crh-}" ] || return 0; ( umask 077; mkdir -p "$hzwl" ) && mv -f "$hzwl.new" "$hzwt"; }; ` +
	// ASKED ONCE BY ONE END (hzst), unless its later look finds more: the same answer would only be said again.
	`hzleave() { hzb=$2 hzv= hzm=1 hzbes=$1; hzover "$2" "$3" || return 1; hzbes=; [ -z "$hzp" ] || { [ -n "${hzst-}" ] && [ -z "$hzanew" ]; } || { hzask "$@" && hzbar "$1" "$2" "$3"; }; }; ` +
	// NOTED ONCE THE PATH IS EMPTY: a file saved over one still there was read from that one, never from the file the link leads to.
	`hzlaid() { [ -z "${1-}" ] || { [ -z "${crh-}" ] || hdel -f "$crhLINKED"; return 0; }; [ -n "${crh-}" ] && [ -f "$hwt" ] && [ ! -L "$hwt" ] || return 0; ( umask 077; cat < "$hwt" > "$crhLINKED.new" ) 2> /dev/null && mv -f "$crhLINKED.new" "$crhLINKED" || hdel -f "$crhLINKED.new" "$crhLINKED"; }; ` +
	`hzfree() { [ -n "${crh-}" ] && [ -L "$hwa" ] || return 0; ( umask 077; : > "$crhLED" ) 2> /dev/null || return 0; [ -L "$hwa" ] || { hdel -f "$crhLED"; return 1; }; }; ` +
	`hzled() { [ -f "$crhLED" ] && [ -f "$1" ] && [ ! -L "$1" ] && ! hheld "$hwt" && hzleft "$1"; }; ` +
	`hzkeeps() { hzowes || hzmid || hzword; }; hzowes() { [ -z "${hzgo-}" ] && [ -n "${crh-}" ] && [ -n "${hwk-}" ] && [ -z "${hqa-}${hqt-}" ] && [ "$hwa" != "$hwt" ] && hzplain; }; ` +
	`hzpast() { [ -f "$crhPLACE" ] && [ -n "${hwk-}" ] && [ -z "$hqa$hqt$hqu" ] && [ "$hwa" != "$hwt" ] && hzplain && [ ! -e "$crh" ] && [ ! -e "$crn" ] && [ ! -e "$crt" ] && { [ -e "$crhLED" ] || [ -e "$crhSEEN" ] || [ -d "$crhMINE" ]; }; }; ` +
	`hzseen() { hzf=$crhSEEN; [ -f "$hzf" ] || hzf=$hwt; hsame "$1" "$hzf"; }; ` +
	`hzentry() { hzh1= hzh2= hzh3= hze=; [ -f "$1" ] && [ ! -L "$1" ] && { IFS= read -r hze; IFS= read -r hzh2; IFS= read -r hzh3; IFS= read -r hze; IFS= read -r hze; } < "$1" || hze=; }; ` +
	`hzheir() { [ -n "$hze" ] && [ "$hze" != "$1" ] && [ -f "$hze" ] && [ ! -s "$hzeSHAREDNONE" ]; }; ` +
	`hzelse() { hze=${hwa-}; ! hzheir "$1" || return 0; [ -n "${hln-}" ] || return 1; for hzf in "$k.d"/*; do hzentry "$hzf"; ! hzheir "$1" || return 0; done; return 1; }; ` +
	`hzlet() { [ -f "$crhLEFT" ] || return 0; hze= hzx=; hzy=; { IFS= read -r hze; IFS= read -r hzx; IFS= read -r hzy; } < "$crhLEFT" || :; [ "$hze" != "$hwt" ] || hze=$hzy; ` +
	`if [ -n "$hze" ] && [ -n "$hzx" ] && [ "$hze" != "$hwt" ] && hlcan "$hze"; then hly=0; ( hlock "$hze" "was not put back"; hly=0; ( hdel -f "$k.d/${hzx##*/}"; ` +
	`[ ! -d "$k.d" ] || rmdir "$k.d" 2> /dev/null || exit 0; hours || exit 1; hzgone; hdel -f "$k" "$kNONE" ) || hly=$?; hlfree; exit "$hly" ) || return "$?"; fi; hdel -f "$crhLEFT"; }; ` +
	`hzmoved() { hzlet || return "$?"; [ -n "$hwk" ] && [ -z "$hqa$hqt$hqu" ] && [ "$hwa" != "$hwt" ] && hzplain && ! hhas "$hwt" && [ -d "$hwtSHARED.d" ] && hlcan "$hwa" && hlcan "$hwt" || return 0; ` +
	`hly=0; ( hlock "$hwt" "was not put back"; hly=0; ( ! hhas "$hwt" && hzplain && ! hheld "$hwa" || exit 0; o=; [ ! -f "$cro" ] || o=$(cat "$cro"); hzo=; ` +
	`for hzf in "$k.d"/*; do hzentry "$hzf"; if [ "${hzf##*/}" = "$o" ] || { [ -n "$crb" ] && [ "$hzh3" = "$crb" ] && [ "$hzh2" = "$crh" ]; }; then hzo=$hzf; elif [ "$hze" = "$hwa" ]; then exit 0; fi; done; [ -n "$hzo" ] || exit 0; ` +
	// NOTHING IS HELD THERE ANY MORE: the file was given back, and only the entry is left of that end. The links further on
	// are spoken of before the hold's record of its place forgets them.
	`[ -f "$k" ] || [ -e "$kNONE" ] || exit 0; ( hrm=1; hrests ); hzb=$k hzr=$kRAN; hzwhole; hzs=$k; [ ! -e "$kNONE" ] || hzs=; [ ! -f "$hzr/first" ] || hzs=$hzr/first; [ ! -e "$hzr/nofirst" ] || hzs=; hzplace "$hwa" || exit 1; hzhalf "$hwa" "$hzs"; [ ! -e "$kHALVES/$hzg" ] || hzha=write; ` +
	`( umask 077; hdel -rf "$crhRAN.new" "$crhRAN" "$crhWRITES"; [ ! -d "$kWRITES" ] || cp -R "$kWRITES" "$crhWRITES" || exit 1; if [ -d "$hze" ]; then mkdir "$crhRAN.new" && for hzf in launched from; do [ ! -f "$hze/$hzf" ] || cat < "$hze/$hzf" > "$crhRAN.new/$hzf" || exit 1; done && ` +
	// WHAT WAS SAVED OVER ANOTHER LINK goes along: the copy it starts from is from before that.
	`for hzf in "$hzr"/over.*; do [ ! -d "$hzf" ] || [ "${hzf##*.}" = "$hzg" ] || cp -R "$hzf" "$crhRAN.new/" || exit 1; done && case $hzha in launch|write) ;; *) : > "$crhRAN.new/whole";; esac && mv -f "$crhRAN.new" "$crhRAN" || exit 1; fi; ` +
	// WHAT LOOKS TOOK UP SINCE THE LAST LAUNCH goes along for the check (heldTurned): the copy it starts from is from before that too.
	`if [ -f "$k" ] && ! hsame "$k" "$hzs" && [ ! -f "$crhTURNED/text" ]; then mkdir -p "$crhTURNED" && hdel -f "$crhTURNED/own" "$crhTURNED/when" && { [ -z "$hzs" ] || cat < "$hzs" > "$crhTURNED/own"; } && printf '%s\n' "$hwa" > "$crhTURNED/path" && cat < "$k" > "$crhTURNED/text.new" && mv -f "$crhTURNED/text.new" "$crhTURNED/text" || exit 1; fi; ` +
	`for hzf in RUNS SHUT TOLD; do [ ! -f "$k$hzf" ] || cat < "$k$hzf" > "$crh$hzf" || exit 1; done; case $hzha in put-back|write) if [ -e "$kGAVE" ]; then cat < "$kGAVE"; fi > "$crhGAVE";; esac ) || exit 1; ` +
	`if [ -n "$hzs" ]; then hcopy "$hzs" "$crp" && mv -f "$crp" "$crh" && hdel -f "$crn" || exit 1; else : > "$crn" && hdel -f "$crh" || exit 1; fi; ` +
	// THE TOKEN AND TARGET GO FIRST: without them the entry is still found, by the box and the copy it names.
	`( umask 077; printf '%s\n%s\n' "$hwt" "${hzo##*/}" > "$crhLEFT" ) && hours && hdel -f "$cro" "$crt" && printf '%s\n\n%s\n' "$hwa" "$hwa" > "$crhPLACE.new" && hours && mv -f "$crhPLACE.new" "$crhPLACE" || exit 1; ` +
	`echo "crewlet: $crl stays the file it became during the run: $hwt, which it was a link to, is gone" >&2; exit 9 ) || hly=$?; hlfree; exit "$hly" ) || hly=$?; ` +
	`[ "$hly" != 9 ] || { hwk= hwt=$hwa; hzlet; return "$?"; }; return "$hly"; }; `

// settleLent is the shell by which THE LAST RUN TO END MAKES A SHARED PATH THE LINK AGAIN that it was before another
// run's hold, though it never saw that link:
//
//   - `hztell`, as a run ends that had "$hwa" as a link while others hold it as a file, leaves them its word (heldLent),
//     under that path's lock and before its own hold goes. The first one stands.
//   - `hzword`: the file "$hwt" has such a word, and nobody else holds it.
//   - `hzturn`, the file given back, HAS THE RUN'S HOLD BE ONE OF THE LINK, which then ends as any whose link was saved
//     over, held to what that word says the person had. It holds the link's file first, then lets go of the path, by one move of
//     its place's record: heldLeft names both, so that a look after a kill lets go of whichever that record does not
//     name. It fails where the link's file can't be held, and the path stays a file, said.
//   - `hzmid`: a further link on the way ([homeVia]) is a file by now, hzvq, and hzvt what it read; `hznext` HAS THE
//     HOLD GO BY THAT ONE, the home's own path done: the same file by another path, whose turn is as the first's was.
const settleLent = `hzmid() { [ -z "${hzgo-}" ] && [ -n "${crh-}" ] && [ -n "${hwk-}" ] && [ -z "${hqa-}${hqt-}${hqu-}" ] && [ -f "$crhPLACE" ] || return 1; ` +
	`{ IFS= read -r hzx; IFS= read -r hzx; IFS= read -r hzx; while IFS= read -r hzvq && IFS= read -r hzvt; do ` +
	`if [ -f "$hzvq" ] && [ ! -L "$hzvq" ] && [ "$hzvq" != "$hwa" ] && [ "$hzvq" != "$hwt" ] && hstill "$hzvq"; then return 0; fi; done; } < "$crhPLACE"; return 1; }; ` +
	// The links before that one are seen to first: the hold's record of its place forgets them.
	`hznext() { hrests "$hzvq" || exit 1; ( umask 077; { printf '%s\n%s\n%s\n' "$hzvq" "$hzvt" "$hwt"; ` +
	`{ hzx=; IFS= read -r hze; IFS= read -r hze; IFS= read -r hze; while IFS= read -r hze && IFS= read -r hzy; do [ -z "$hzx" ] || printf '%s\n%s\n' "$hze" "$hzy"; [ "$hze" != "$hzvq" ] || hzx=1; done; } < "$crhPLACE"; } > "$crhPLACE.new" ) && hdel -f "$crhSEEN" "$crhLED" "$crhLINKED" && hzname "$hzvq" && { [ ! -f "$crhALONG/$hzg" ] || mv -f "$crhALONG/$hzg" "$crhSEEN"; } && mv -f "$crhPLACE.new" "$crhPLACE" && hwa=$hzvq hwk=$hzvt crl=$hzvq; }; ` +
	`hztell() { [ ! -d "$kLENT" ] || return 0; [ -z "$hqt" ] || return 1; hzb=$hwtSHARED; [ -d "$hzbRAN" ] || hzb=$crh; hzplace "$hwa" || return 1; hzx=$hze/from; [ -f "$hzx" ] || hzx=$hwt; ` +
	`( umask 077; hdel -rf "$kLENT.new"; mkdir "$kLENT.new" && printf '%s\n' "$hwk" > "$kLENT.new/to" && printf '%s\n' "$hwt" > "$kLENT.new/file" && cat < "$hzx" > "$kLENT.new/own" && ` +
	// WHAT THAT FILE IS LEFT AS goes along with the times it had before: after this end's write they are nobody's save's.
	`hzx=$hwtSHARED && { [ -f "$hzx" ] || hzx=$crh; } && { [ ! -f "$hzx" ] || cat < "$hzx" > "$kLENT.new/left"; } && { [ ! -f "$hzxWHEN" ] || cat < "$hzxWHEN" > "$kLENT.new/when"; } ) 2> /dev/null && hours && mv -f "$kLENT.new" "$kLENT"; }; ` +
	`hzword() { [ -z "${hzgo-}" ] && [ -n "${crh-}" ] && [ -z "${b-}${hqt-}${hqu-}" ] && [ -f "$hwtSHAREDLENT/to" ] && [ ! -L "$hwtSHAREDLENT" ] && [ ! -L "$hwt" ]; }; ` +
	`hzturn() { hzto= hzat=; { IFS= read -r hzto < "$hwtSHAREDLENT/to"; IFS= read -r hzat < "$hwtSHAREDLENT/file"; } 2> /dev/null || :; ` +
	`[ -n "$hzto" ] && [ -n "$hzat" ] && hstill "$hzat" && [ -f "$hzat" ] && [ ! -L "$hzat" ] && hlcan "$hzat" || { echo "crewlet: $hwt was not made the link to $hzto again that it was: the file that led to can no longer be written. It stays a file" >&2; return 1; }; ` +
	`[ -n "$o" ] || for hzf in "$hwtSHARED.d"/*; do hzentry "$hzf"; if [ -n "$crb" ] && [ "$hzh3" = "$crb" ] && [ "$hzh2" = "$crh" ]; then o=${hzf##*/}; fi; done; [ -n "$o" ] || return 1; hrests || exit 1; ` +
	`( umask 077; printf '%s\n%s\n%s\n' "$hzat" "$o" "$hwt" > "$crhLEFT" ) || return 1; hly=0; ( hlock "$hzat" "was not put back"; hly=0; ( t=$hzat; REAPED; ` +
	// A copy with no entry is a killed hold's ([holdHomeWith]).
	`if [ -z "$b$r$m" ]; then COPYGONE; fi; [ -e "$k" ] || [ -e "$kNONE" ] || { hcopy "$t" "$k.lockn.$hln" && hzclean "$k.lockn.$hln" "$t" && hours && mv -f "$k.lockn.$hln" "$k"; } || exit 1; ` +
	// WHAT WAS CHANGED IN THAT FILE SINCE THE WORD WAS LEFT, no run holding it, is told by the word's own text (settings-back's `word`).
	// Where the word has no time none is known, and the note is empty: the file was last saved before that run's hold then, so before the link was saved over.
	`hheld "$t" || [ -d "$kRAN" ] || [ ! -f "$k" ] || { ( umask 077; hdel -rf "$kRAN.new"; mkdir "$kRAN.new" && for hzf in launched from; do cat < "$k" > "$kRAN.new/$hzf" || exit 1; done && cat < "$hwtSHAREDLENT/own" > "$kRAN.new/word" && ` +
	`{ if [ -f "$hwtSHAREDLENT/left" ] && hsame "$t" "$hwtSHAREDLENT/left"; then [ ! -f "$hwtSHAREDLENT/when" ] || cat < "$hwtSHAREDLENT/when"; else hztimes "$t"; fi; } > "$kWHEN.new" && mv -f "$kWHEN.new" "$kWHEN" && : > "$kRAN.new/whole" ) && hours && mv -f "$kRAN.new" "$kRAN"; } || exit 1; ` +
	`[ -f "$k" ] && [ ! -L "$k" ] && mkdir -p "$k.d" && { printf '%s\n%s\n%s\n\n%s\n' "$hn" "$crh" "$crb" "$hwt"; ( hvia "$hwt" "$hzto" ); } > "$k.lockn.$hln" && hours && mv -f "$k.lockn.$hln" "$k.d/$o" || exit 1; hzruns ) || hly=$?; hlfree; exit "$hly" ) || { hzlet; return 1; }; ` +
	// ANOTHER RUN AT THE PATH BY NOW is for one more look. A file saved there since it was given back is the next one's (`hzprior`).
	`( hlock "$hwt" "was not put back"; hly=0; ( for hzf in "$k.d"/*; do [ "${hzf##*/}" = "$o" ] || ! hhas "$hzf" || exit 8; done; ` +
	`( umask 077; hdel -rf "$crhTURNED" "$crhTURNED.new"; mkdir "$crhTURNED.new" && { [ ! -d "$kWRITES" ] || cp -R "$kWRITES" "$crhTURNED.new/wrote"; } && { [ ! -f "$k" ] || { cat < "$k" > "$crhTURNED.new/text" && cat < "$kLENT/own" > "$crhTURNED.new/own" && printf '%s\n' "$hwt" > "$crhTURNED.new/path" && { [ ! -f "$kWHEN" ] || cat < "$kWHEN"; } > "$crhTURNED.new/when"; }; } && mv -f "$crhTURNED.new" "$crhTURNED" && cat < "$kLENT/own" > "$crhSEEN" ) && hdel -f "$crhLINKED" && hcopy "$hzatSHARED" "$crp" && mv -f "$crp" "$crh" && hdel -f "$crn" && { printf '%s\n%s\n%s\n' "$hwt" "$hzto" "$hzat"; ( hvia "$hwt" "$hzto" ); } > "$crhPLACE.new" && hours && mv -f "$crhPLACE.new" "$crhPLACE" || exit 1; ` +
	`printf '%s' "$hzat" > "$crt"; hdel -f "$k.d/$o"; rmdir "$k.d" 2> /dev/null || exit 0; hours || exit 0; hzgone; hdel -f "$k" "$kNONE" ) || hly=$?; hlfree; exit "$hly" ) || hly=$?; ` +
	`case $hly in 0) hwa=$hwt hwk=$hzto hwt=$hzat t=$hzat hqa=; hzlet;; 8) hzlet;; *) hzlet; return 1;; esac; return "$?"; }; `

// settleAside is the shell for a settings file no hold is of any more. What the launch wrote is WROTE's, and what every other
// did (heldWrites) lies beside the run's own copy, or the file's shared one (`hzlist`). `hztake FILE` takes what is the run's
// out of FILE, set aside, by the note helper's settings-kept (`hzlook`), or says it may be in it still; `hzstray` says so of
// another file the path leads to by now. `hzleft FILE` takes out of FILE, saved at the home's path past the run's end, what is
// a run's (`hzrid`, the helper's settings-left), and fails where nobody can tell; `hzhand` does so of the copy "$k" a run made of the
// path as a file. BY THE FORM ALONE go `hzclean FILE NAMED`, for a copy a hold makes, and `hznet`, for the file itself, given back
// and held by nobody, the copy first. `hzonly PATH`: the file is gone and PATH one of its own, so a link would lead nowhere
// and the run's copy is the older, but where its whole directory went (hzdir), every hold with it; `hzstays PATH` says so and
// takes a run's out of it. `hzspare FILE`: FILE, moved aside, reads as it was taken up, or, nothing being so, as the launch wrote it.
const settleAside = `hzlist() { hzy1=${crh:-${k-}} hzl=${crh:+$crhWRITES}; [ -n "$hzy1" ] || return 1; [ -z "$hzl" ] || [ ! -d "$hzl" ] || return 0; hzl=${hwt-}; if [ -z "$hzl" ] && [ -n "${crh-}" ] && [ -f "$crhPLACE" ]; then { IFS= read -r hzy; IFS= read -r hzl; IFS= read -r hzl; } < "$crhPLACE" || :; [ -n "$hzl" ] || hzl=$hzy; fi; hzl=${hzl:+$hzlSHAREDWRITES}; }; ` +
	// STAGED BESIDE IT UNDER A NAME OF THE HOLD'S: the home's own path takes its lock's, which the next take
	// removes, and what the hold keeps has names of its own already.
	`hzin() { hzs1=$1.new; [ "$1" != "${hwa-}" ] || hzs1=$1SHARED.lockn.${hln:-$$}; ( umask 077; { hdel -f "$hzs1"; cat < "$2" > "$hzs1"; } 2> /dev/null && hmode "$1" && { [ -z "$hmo" ] || chmod "$hmo" "$hzs1"; } && mv -f "$hzs1" "$1" || { hdel -f "$hzs1"; exit 1; } ); }; ` +
	`hzlook() { hzlist || return 1; hzx=${crh-}; [ -f "$hzx" ] || hzx=$hwt; [ -f "$hzx" ] && [ -f WROTE ] && [ -f HELPER ] && [ ! -L HELPER ] || return 1; hdel -f "$hzy1OUT"; ` +
	`HELPER -adapter settings-kept -harness HARNESS -home HOME -base WROTE -wrote "$hzl" -mine "${crh:+$crhMINE}" -kept "$hzx" -now "$1" -out "$hzy1OUT" < /dev/null 2> /dev/null; }; ` +
	`hztake() { [ -f "$1" ] && [ ! -L "$1" ] && [ -s "$1" ] || return 0; if [ -n "${2-}" ]; then hzwithout "$1" kept; else hzc=0; hzlook "$1" || hzc=$?; case $hzc in 10|13) ` +
	// OVER IT IN ONE STEP, made beside it: it may be all there is of what somebody wrote.
	`hzin "$1" "$hzy1OUT" || hzc=1;; esac; fi; [ -z "${hzy1-}" ] || hdel -f "$hzy1OUT"; ` +
	`case $hzc in 0|10) ;; *) echo "crewlet: $1 may still hold what a run's launch wrote, its address and token among it" >&2;; esac; return 0; }; ` +
	`hzspare() { [ -n "${crh-}" ] && [ -f "$1" ] && [ ! -L "$1" ] && { hzf=$crhSEEN; [ -f "$hzf" ] || hzf=WROTE; [ -f "$hzf" ] && hsame "$1" "$hzf"; }; }; ` +
	`hzstray() { [ -n "$hwk" ] && [ -L "$hwa" ] && [ "$(readlink "$hwa")" = "$hwk" ] && hzx=$(readlink -f -- "$hwa" 2> /dev/null) && [ "$hzx" != "$hwt" ] && [ -f "$hzx" ] || return 0; ` +
	// ONE ANOTHER RUN HAS ON ITS WAY is made the link again as that one ends.
	`for hzf in "$hwtSHARED.d"/*; do [ -f "$hzf" ] && [ ! -L "$hzf" ] && grep -qxF -e "$hzx" -- "$hzf" 2> /dev/null && return 0; done; ` +
	`hzg=$hzx hzc=0; hzlook "$hzg" || hzc=$?; hdel -f "$crhOUT"; [ "$hzc" = 0 ] || echo "crewlet: $crl no longer leads to $hwt, but to $hzg by now, and $hzg still holds what the run's launch wrote: take that out there" >&2; return 0; }; ` +
	`hzhas() { [ -f "$1" ] && [ ! -L "$1" ] && grep -q -F -e FORMURL -e FORMWORDS -e FORMDIR -- "$1" 2> /dev/null; }; ` +
	`hzrid() { [ -f HELPER ] && [ ! -L HELPER ] || return 1; hzc=0; hdel -f "$2"; chmod 700 HELPER 2> /dev/null; HELPER -adapter settings-left -harness HARNESS -home HOME -now "$1" -out "$2" -kept "$3" -say "$4" -mine "$5" -wrote "$6" < /dev/null || hzc=$?; return "$hzc"; }; ` +
	// THE FILE AT THE HOME'S OWN PATH IS ALL THERE IS of what somebody saved, and they may save it still: it is read once, and what is
	// made of that goes there by the helper's settings-swap, over that text and no other, else it is looked at anew, five times at most.
	// One the helper was stopped at, or crashed at (2, of one that knows the word), is settled first: what that left beside the file is
	// the old text, or a save's only copy.
	`hzwithout() { hzopen -adapter settings-swap -file "$1" < /dev/null; hzwj=0; while :; do hzc=1 hzws=; [ ! -L "$1" ] && hino "$1" && hzwi=$hin && ( umask 077; cat < "$1" > "$crhNOW" ) 2> /dev/null || break; hzc=0; ` +
	`if [ "$2" = left ]; then hzx=$hwt; [ -f "$hzx" ] || hzx=$crh; hzws=$(hzrid "$crhNOW" "$crhOUT" "$hzx" "$1" "$crhMINE" "$hzl" 2>&1) || hzc=$?; else hzlook "$crhNOW" || hzc=$?; fi; ` +
	`case $2$hzc in left10|kept10|kept13) ;; *) break;; esac; hzwc=$hzc; hzswap "$1" && { hzc=$hzwc; break; }; hzws= hzwj=$((hzwj+1)); [ "$hzc" = 16 ] && [ "$hzwj" -lt 5 ] || { hzc=1; break; }; done; ` +
	`[ -z "$hzws" ] || printf '%s\n' "$hzws" >&2; hdel -f "$crhNOW" "$crhOUT"; }; ` +
	`hzswap() { hzopen -adapter settings-swap -file "$1" -number "$hzwi" -now "$crhNOW" < "$crhOUT"; case $hzhw$hzc in yes0) return 0;; no*|yes126|yes127) hino "$1" && [ "$hin" = "$hzwi" ] && hsame "$crhNOW" "$1" && [ ! -L "$1" ] || { hzc=16; return 1; }; hzin "$1" "$crhOUT" && return 0; hzc=1;; yes1|yes15|yes16) ;; *) hzopen -adapter settings-swap -file "$1" < /dev/null; [ "$hzc" != 0 ] || hzc=16;; esac; return 1; }; ` +
	`hzleft() { hzlist || return 1; hzwithout "$1" left; case $hzc in 0|10) ;; *) return 1;; esac; }; ` +
	`hzonly() { [ -z "$hqt" ] && ! hhas "$hwt" && [ -f "$1" ] && [ ! -L "$1" ]; }; hzstays() { hzonly "$1" || return 1; echo "crewlet: $crl stays the file it is: $hwt, which it was a link to, is gone" >&2; hzleft "$1" || hztake "$1" own; return 0; }; ` +
	`hzhand() { hzlist || return 0; hzy=$hwa; for hzf in "$k" "$kRAN/first"; do [ -f "$hzf" ] && [ ! -L "$hzf" ] || continue; ` +
	`hzrid "$hzf" "$crhOUT" "$hwt" "$hzy" "$crhMINE" "$hzl" || case $hzc in 10|13) hzin "$hzf" "$crhOUT" || :;; esac; hzy=; hdel -f "$crhOUT"; done; }; ` +
	`hzclean() { hzhas "$1" || return 0; hzrid "$1" "$1.out" "" "$2" "" "" || [ "$hzc" != 10 ] || { ( umask 077; cat < "$1" > "$1TOLD" ) 2> /dev/null; hzin "$1" "$1.out"; } || :; hdel -f "$1.out"; return 0; }; ` +
	`hznet() { hzhas "$hwt" || return 0; hzy="crewlet: $hwt still holds what looks like a run's, and it stays there:"; [ -n "${hln-}" ] || { echo "$hzy whether that run is over cannot be told" >&2; return 0; }; [ -w "$hwt" ] || { echo "$hzy the file is read-only" >&2; return 0; }; ` +
	// What stands there is read once and compared again right before the write; saved since, it is looked at anew. A WRITE THAT WAS STOPPED
	// (hzwz, `hzpath`) leaves a half, which holds nothing of a run's to look for: that fails, the hold and its mark staying for the next look.
	`hzb=${hzb:-$crh}; ( umask 077; cat < "$hwt" > "$hzbNOW" ) 2> /dev/null || return 1; hzc=0; hzws=$(hzrid "$hzbNOW" "$crhOUT" "" "$hwt" "" "" 2>&1) || hzc=$?; [ "$hzc" != 0 ] || { hdel -f "$hzbNOW"; return 0; }; [ "$hzc" = 10 ] || { [ -z "$hzws" ] || printf '%s\n' "$hzws" >&2; hdel -f "$crhOUT" "$hzbNOW"; echo "$hzy it could not be taken out" >&2; return 0; }; ` +
	`hmode "$hwt"; [ -z "$hmo" ] || chmod "$hmo" "$crhOUT" || return 1; hzx=$crh; [ ! -f "${k-}" ] || { hzx=$k; hcopy "$crhOUT" "$crp" && mv -f "$crp" "$crh" || return 1; }; hours && mv -f "$crhOUT" "$hzx" && hdel -f "$crn" && hed= hzd=1 hzn= || return 1; hznq=0 hzwz=; hback "$hwt" "$hzx" "$crn" "$crl" || hznq=$?; hdel -f "$hzbNOW"; hzd=; if [ "$hznq" = 0 ] || [ -z "$hzn" ] || [ -n "$hzwz" ]; then [ -z "$hzws" ] || printf '%s\n' "$hzws" >&2; [ "$hznq" = 0 ]; return "$?"; fi; ` +
	`hzny=$((${hzny:-0}+1)); [ "$hzny" -lt 5 ] || { echo "$hzy it kept changing" >&2; return 0; }; hznet; }; `

// settle is the shell functions by which a settings file's put-back keeps what somebody
// changed in it during a run. BEFORE THE FILE IS WRITTEN, THE COPY IS WHAT CHANGES (`hsettle`): it
// takes the change up, by the launches' records, and goes back as any copy does, so the next finishes one cut short.
//
//   - `hsettle FILE COPY NONE NAMED` ([settling]): the file as last launched, or before it, says nothing
//     (a launch cut short left it so); one deleted stays deleted; else the note helper says what
//     COPY is to be, and what is not kept (`hzask`). Without it COPY stands, and that is said (hzw
//     where the helper found a text that tells nothing). A launch's record that can't be read fails the look.
//   - `hzkeep COPY NONE` keeps the copy as `first` before it changes, `hzfirst COPY NONE` has it be that again.
//   - `hzsync` gives the run's own copy what the shared one took up, before that goes.
//   - `hzfresh FILE COPY NONE NAMED` has COPY take up what was changed so far, for a hold beside other runs: its launch
//     writes what it finds there, and the change would stand undone in the file until the last run's end.
func (s homeSettings) settle() string {
	q := shellword.Quote
	return settling(strings.NewReplacer("HARNESS", q(s.harness), "HELPER", q(s.helper), "HOME", q(s.home), "WROTE", q(s.launched), "RAN", heldRan,
		"NOW", heldLook, "WHEN", heldWhen, "SINCE", heldSince, "OUT", heldOut, "GAVE", heldGave, "RUNS", heldRuns, "NONE", heldNone, "OVER", heldOver, "SEEN", heldSeen, "ALONG", heldAlong, "TURNED", heldTurned, "LINKED", heldLinked, "LED", heldLed, "SHUT", heldShut, "PLACE", heldPlace, "LEFT", heldLeft, "SHARED", heldShared, "WRITES", heldWrites, "MINE", heldMine, "HALVES", heldHalves, "TOLD", heldTold, "LATER", sizeBelow("hzj", "hzx"),
		"LENT", heldLent, "REAPED", heldReapKept(), "COPYGONE", sharedGone("$t was not written"),
		"FORMURL", "/mcp/crewlet_rt", "FORMWORDS", "crewlet-seat-instructions", "FORMDIR", "/"+sandbox.WorkDirName+"/").Replace(
		writeOpened + settleModes + settleHalf + settleOver + settleLent + settleAside + `hzfresh() { [ -z "$b" ] || [ -n "$hwd" ] || { hzb=$2; hsettle "$@"; hzx=$?; hzd= hzp=; return "$hzx"; }; }; hzruns() { ( umask 077; printf '%s\n' HOME >> "$kRUNS" ) 2> /dev/null || :; }; hzmark() { if [ "$#" != 0 ]; then hzwg=; [ -e "$hzbGAVE" ] || hzwg=1; printf '%s' "$1" >| "$hzbGAVE"; else hztold || :; [ ! -e "$hzbGAVE" ] || hdel -f "$hzbGAVE"; fi; }; ` +
			// GIVEN THE COPY WHOLE, with what was saved over a link in it, THE FILE IS WHERE LOOKS START FROM, the launch's record gone in
			// one step: held to the launch, a file that was taken out of again would say nothing, and the record add it once
			// more. A text with a run's own in it is known by heldWrites still.
			`hztold() { for hzf in "$hzbRAN"/over.*; do [ -d "$hzf" ] || continue; hdel -rf "$hzbRAN.new" "$hzbRAN.old"; mv -f "$hzbRAN" "$hzbRAN.old" || return 1; hdel -rf "$hzbRAN.old" || :; return 0; done; return 1; }; ` +
			`hzgave() { [ -f "$hzbGAVE" ] && hzx=$(cat "$hzbGAVE") && hino "$1" && { [ "$hin" = "$hzx" ] || { [ -z "$hzx" ] && [ ! -s "$hzbNOW" ]; }; } && hzcut "$2" "$hzbNOW"; }; ` +
			`hzcut() { [ -f "$1" ] && hzx=$(od -An -v -tx1 "$1" 2> /dev/null) && hzy=$(od -An -v -tx1 "$2" 2> /dev/null) || return 1; case $hzx in "$hzy"*) return 0;; esac; return 1; }; ` +
			`hzsync() { if [ -e "$kNONE" ]; then [ -e "$crn" ] || : > "$crn" || return 1; hdel -f "$crh"; elif [ -f "$k" ] && ! hsame "$k" "$crh"; then hcopy "$k" "$crp" && mv -f "$crp" "$crh" && hdel -f "$crn"; fi; }; ` +
			`hzkeep() { [ -d "$hzr" ] || return 0; if [ "$hzv" = "$hzbNOW" ] && [ -f "$hzv" ]; then ( umask 077; cat < "$hzv" > "$hzr/last.new" ) && hdel -f "$hzr/lastWHEN" && mv -f "$hzr/last.new" "$hzr/last" && { [ ! -f "$hzbWHEN" ] || ( umask 077; cat < "$hzbWHEN" > "$hzr/lastWHEN" ); } || return 1; ` +
			`elif [ -z "$hzv" ] || [ "$hzv" = "$hzbNOW" ]; then hdel -f "$hzr/last" "$hzr/lastWHEN"; fi; ` +
			`[ ! -e "$hzr/first" ] && [ ! -e "$hzr/nofirst" ] || return 0; if [ -e "$2" ]; then : > "$hzr/nofirst"; else hcopy "$1" "$hzr/first.new" && mv -f "$hzr/first.new" "$hzr/first"; fi; }; ` +
			`hzfirst() { if [ -e "$hzr/first" ]; then { [ ! -e "$2" ] && hsame "$hzr/first" "$1"; } || { hcopy "$hzr/first" "$hzbOUT" && mv -f "$hzbOUT" "$1" && hdel -f "$2"; }; ` +
			`elif [ -e "$hzr/nofirst" ]; then [ -e "$2" ] || { : > "$2" && hdel -f "$1"; }; fi; }; ` +
			`hzwhole() { [ -e "$hzr" ] || [ ! -e "$hzr.new/ready" ] || mv -f "$hzr.new" "$hzr"; }; ` +
			`hzask() { hzha=; [ "$hzv" != "$hzbNOW" ] || hzhalf "$hzbNOW" "$2"; hzc=1; if [ -f HELPER ] && [ ! -L HELPER ]; then chmod 700 HELPER 2> /dev/null; hzc=0; HELPER -adapter settings-back -harness HARNESS -home HOME -base "$hzb" -mine "${crh:+$crhMINE}" -kept "$2" -none "$3" ` +
			`-now "$hzv" -half "$hzha" -out "$hzbOUT" -file "$1" -say "$4" < /dev/null || hzc=$?; fi; hours || return 1; ` +
			`case $hzc in 0) [ -z "$hzm" ] || hzkeep "$2" "$3" || return 1;; 12) hzw=1;; 14) return 1;; 10|13) [ "$hzc" = 10 ] || hzv=$hzr/last; hzkeep "$2" "$3" || return 1; if [ -e "$hzr/first" ] && hsame "$hzr/first" "$hzbOUT"; then hzfirst "$2" "$3" || return 1; hed=; return 0; fi; ` +
			`hzgrant "$1" "$2" "$3"; [ -z "$hmo" ] || chmod "$hmo" "$hzbOUT" 2> /dev/null; mv -f "$hzbOUT" "$2" && hdel -f "$3" || return 1;; ` +
			`11) hzkeep "$2" "$3" && : > "$3" && hdel -f "$2" || return 1;; ` +
			`*) echo "crewlet: $4 no longer reads as the run left it, and is given back as it was before: this box's note helper, which tells a change of yours from the run's, is missing or failed. If you changed it, make that change again" >&2;; ` +
			`esac; case $hzc in 0|1[0-3]) [ -z "${crh-}" ] || hdel -f "$crhTURNED/text";; esac; [ ! -e "$hzbTOLD.new" ] || mv -f "$hzbTOLD.new" "$hzbTOLD" || return 1; hed=; return 0; }; ` +
			`hsettle() { hzd= hzp= hpc= hzr=$hzbRAN; hdel -f "$hzbNOW" "$hzbOUT" "$hzbOVER" "$hzbTOLD.new"; hzwhole || return 1; ` +
			`[ ! -L "$1" ] && { [ ! -e "$1" ] || [ -f "$1" ]; } && { [ -f "$2" ] || [ -e "$3" ]; } || return 0; hzd=1; hzover "$2" "$3" || return 1; ` +
			`hzm=; for hzf in "$hzr"/over.*; do [ ! -d "$hzf" ] || { [ -f "$hzf/seen" ] && hsame "$hzf/seen" "$hzf/text" && [ ! -e "$hzr/first" ] && [ ! -e "$hzr/nofirst" ]; } || hzm=1; done; [ -z "${crh-}" ] || [ ! -f "$crhTURNED/text" ] || hzm=1; hzv=$hzbNOW hzh=ask; ` +
			`if [ ! -e "$1" ]; then if [ -d "$hzr" ] && { [ ! -e "$hzr/launched" ] || { [ ! -e "$hzr/whole" ] && [ ! -e "$hzr/was" ]; }; }; then hzh=first hzv=; elif [ -f "$2" ] && [ ! -e "$3" ] && ! hzelse "$1"; then hzh=gone; else hzh=stands; fi; ` +
			`else ( umask 077; cat < "$1" > "$hzbNOW" ) || { echo "crewlet: $4 could not be read, so it was not put back" >&2; return 1; }; ` +
			`if [ ! -e "$3" ] && { hsame "$2" "$hzbNOW" || { hzgave "$1" "$2" && hpc=1 hed=; }; }; then hzh=stands; [ -z "$hzm" ] || { hzv=$hzr/last; ` +
			// What an earlier look put there is no text of the file's own.
			`[ -f "$hzv" ] || { hzv=$2; [ ! -e "$hzr/first" ] && [ ! -e "$hzr/nofirst" ] || hzv=; }; }; ` +
			`elif [ -f "$hzr/launched" ] && hsame "$hzr/launched" "$hzbNOW"; then hzh=first hzv=; ` +
			// A launch cut short as it wrote leaves the file empty, or a piece that the helper keeps: it may be somebody's own save.
			`elif [ -d "$hzr" ] && [ ! -e "$hzr/whole" ] && { { [ -f "$hzr/was" ] && hsame "$hzr/was" "$hzbNOW"; } || { [ -f "$hzr/launched" ] && [ ! -s "$hzbNOW" ]; }; }; then hzh=first hzv=; fi; { [ "$hzh" != ask ] && { [ "$hzh" != stands ] || [ -z "${hzany-}" ] || [ -n "${hwk-}" ] || [ -e "$hzbWHEN" ]; }; } || { ( umask 077; hztimes "$1" > "$hzbWHEN.new" ) && mv -f "$hzbWHEN.new" "$hzbWHEN"; } || return 1; fi; ` +
			`[ -z "$hzm" ] || hzh=ask; case $hzh in stands) ;; first) hed=; hzfirst "$2" "$3" || return 1;; ` +
			`gone) hzkeep "$2" "$3" && : > "$3" && hdel -f "$2" || return 1; hed=; hzx=$4; [ -z "${hwk-}" ] || hzx=$1; echo "crewlet: $hzx was deleted during the run, and stays so" >&2;; *) hzask "$@" || return 1;; esac; hzbar "$1" "$2" "$3" || return 1; return 0; }; `))
}

// launchedStands defines a run's script's `ownhome`, which has the home's
// settings file hold what this run's launch wrote ([Paths.LaunchedSettings]) before the
// harness reads it, whatever another launch over one linked file, or a person, wrote there
// meanwhile: a person's change is taken up first ([homeSettings.settle]). THE RECORD COMES
// BEFORE THE WRITE ([heldRan]), so that wherever the run is killed the put-back knows whose
// text it finds. All of it under the shared hold's lock where one stands ([heldLock]), asked
// for before each write (`hstays`, [underHold]), or the script ends naming the file. A link
// where the launch left no file is another run's end's, so the script ends. A copy made here
// is its owner's alone, since THE FILE HOLDS THE RUN'S BRIDGE TOKEN; one whose launch closes the file to
// others (closes) notes that as its own (heldShut). What a launch writes after
// the last look is not seen: no harness says when it has read it.
func launchedStands(s homeSettings, paths Paths) string {
	q, closing := shellword.Quote, ":"
	if s.closes {
		closing = `hzclose "$hzt" || { echo "crewlet: $l could not be closed to others, so the run was not started" >&2; exit 1; }`
	}
	return strings.NewReplacer("CLOSE", closing, "RECORD", q(paths.LaunchedSettings()), "NOFILE", q(paths.LaunchedSettings()+heldNone),
		"HOLD", underHold(s.live, s.held, "$l was not looked at, so the run was not started"), "SETTLE", s.settle(),
		"HELD", q(s.held), "PLACE", q(s.held+heldPlace), "FROM", heldFrom, "OVER", heldOver, "NOW", heldLook, "GAVE", heldGave, "RAN", heldRan, "NONE", heldNone, "SHUT", heldShut, "SHARED", heldShared,
		"WRITES", heldWrites, "MINE", heldMine, "HALVES", heldHalves, "TOLD", heldTold, "WHEN", heldWhen, "SINCE", heldSince, "KEPT", strconv.Itoa(heldLaunches), "LATER", sizeBelow("hzj", "hzx"), "EARLIER", sizeBelow("hzx", "hzj"), "COUNTED", countHeld("hzj"),
	).Replace(`ownhome() { ( HOLD; haw=; ` + sameFile + heldCopy + homePlaces + heldPiece + `SETTLE hours() { hstays; }; hzd= hzt= hwa= hwk= hwt= hzany=1 hzpla=PLACE; ! [ -f PLACE ] || { IFS= read -r hwa; IFS= read -r hwk; IFS= read -r hwt; } < PLACE || :; [ -n "$hwt" ] || hwt=$hwa; ` +
		`if [ -n "$hvn" ]; then hwt=$hvn; [ "$hwa" != "$hwt" ] || hwk=; fi; if [ -n "$hln" ]; then hzt=${k%SHARED} hzk=$k hzs=HELD; else hzk=HELD hzs=HELDFROM hzt=$hwt; ` +
		`[ -e "$hzs" ] || [ ! -f HELD ] || ( umask 077; cat < HELD > "$hzs" ) || exit 1; fi; [ -n "$hzt" ] || hzt=$l; hzb=$hzk hzr=$hzkRAN; ` +
		// WHERE THE LAUNCH GOES BY ANOTHER RUN'S HOLD of a further link, a file now, one saved nearer the home's path before that file was
		// last yields to it (settings-back): what the link led to till then goes along, a launch's there or the run's own copy, with that save's times.
		`hzbefore() { hzsw=$kWHEN; [ -e "$hzsw" ] || hzsw=$kSINCE; [ -n "$hvn" ] && [ -s "$hzsw" ] || return 0; hzx=$(hzb=$hvfSHARED hwt=$hvf; hzplace "$1" && printf %s "$hze") || return 1; mkdir "$hzr/new.over/before" && cat < "$hzsw" > "$hzr/new.over/before/when" || return 1; ` +
		`for hzf in launched from; do if [ -d "$hzx" ]; then hzy=$hzx/$hzf; else hzy=HELD; fi; [ ! -f "$hzy" ] || cat < "$hzy" > "$hzr/new.over/before/$hzf" || return 1; done; }; ` +
		`hzas() { if [ -e NOFILE ]; then [ ! -e "$1" ]; else hsame RECORD "$1"; fi; }; ` +
		// FOR EVERY PATH THAT IS A LINK TO THE FILE STILL, a further one on the way ([homeVia]) among them: what is saved
		// over it next was read through it.
		`hzby() { hzname "$1" && : > "$hzl.new/by.$hzg"; }; hzbys() { [ -z "$1" ] || [ ! -L "$1" ] || hzby "$1"; }; hzbyvia() { while IFS= read -r hze && IFS= read -r hzy; do hzbys "$hze" || return 1; done; }; hzof() { if [ -n "$1" ] && [ -f "$1" ]; then cat < "$1" > "$hzl.new/$2"; else : > "$hzl.new/$2NONE"; fi; }; ` +
		`hzalike() { for hzf in "$1"/* "$2"/*; do hzx=${hzf##*/}; [ -f "$1/$hzx" ] && [ -f "$2/$hzx" ] && hsame "$1/$hzx" "$2/$hzx" || return 1; done; }; ` +
		// THE SAME LAUNCH AGAIN is one record, or a file saved over and over as it launches would push out the others'.
		`hznote() { hzl=$1/; mkdir -p "$hzl" && { hdel -rf "$hzl.new"; mkdir "$hzl.new"; } && if [ -e NOFILE ]; then hzof "" launched; else hzof RECORD launched; fi && hzof "$hzs" from && { [ -z "$hwk" ] || hzby "$hwa"; } && { [ ! -f PLACE ] || { IFS= read -r hze; IFS= read -r hze; IFS= read -r hze; hzbyvia; } < PLACE; } && ` +
		`{ [ -z "$hln" ] || [ "$1" != "$hzbWRITES" ] || for hzk in "$k.d"/*; do [ -f "$hzk" ] && [ ! -L "$hzk" ] || continue; ` +
		`{ hze=; IFS= read -r hze; IFS= read -r hze; IFS= read -r hze; IFS= read -r hze; IFS= read -r hze || hze=; hzbys "$hze" && hzbyvia; } < "$hzk" || return 1; done; } || return 1; ` +
		`hzj=0; for hzf in "$hzl"*; do hzx=${hzf##*/}; if LATER; then hzj=$hzx; fi; done; if [ "$hzj" != 0 ] && hzalike "$hzl$hzj" "$hzl.new"; then hdel -rf "$hzl.new"; return "$?"; fi; ` +
		`COUNTED || return 1; hznx=$((hzj+1)); hstays && mv -f "$hzl.new" "$hzl$hznx" || return 1; ` +
		`while :; do hznn=0 hzj=; for hzf in "$hzl"*; do hzx=${hzf##*/}; case $hzx in *[!0-9]*) continue;; esac; hznn=$((hznn+1)); if [ -z "$hzj" ] || EARLIER; then hzj=$hzx; fi; done; ` +
		`[ "$hznn" -gt KEPT ] || return 0; hdel -rf "$hzl.old"; mv -f "$hzl$hzj" "$hzl.old" && hdel -rf "$hzl.old" || return 1; done; }; ` +
		// WHAT WAS TAKEN UP OF A FILE OVER ANOTHER LINK is in what this launch starts from, and what is saved there next is held to it.
		`hztook() { for hzf in "$hzr"/over.[1-9]*; do [ -f "$hzf/text" ] && hzx=$(cat "$hzf/path") && [ -f "$hzx" ] && [ ! -L "$hzx" ] || continue; cp -R "$hzf" "$hzr.new/" && hdel -f "$hzr.new/${hzf##*/}/after" "$hzr.new/${hzf##*/}/half" || return 1; for hzx in launched from seen; do cat < "$hzf/text" > "$hzr.new/${hzf##*/}/$hzx" || return 1; done; done; }; ` +
		// WHAT STOOD THERE HALF WRITTEN GOES AS THIS LAUNCH WRITES: it is kept first, as a put-back keeps it, and what was saved over another link meanwhile is marked.
		`hzwere() { hpiece "$hzt" "$hzk" || return 1; hzhalf "$hzt" "$hzk"; [ -n "$hzha" ] && [ -n "$hln" ] || return 0; ` +
		`for hzx in "$k.d"/*; do hzentry "$hzx"; [ -n "$hze" ] && [ "$hze" != "$hwa" ] && [ -f "$hze" ] && [ ! -L "$hze" ] || continue; ( umask 077; hzname "$hze" && mkdir -p "$hzbHALVES" && : > "$hzbHALVES/$hzg" ) || return 1; done; }; ` +
		`hzput() { ( umask 077; hznote "$hzbWRITES" && { [ -z "$hln" ] || hznote HELDMINE; } ) || return 1; hdel -rf "$hzr.new" "$hzbTOLD"; ( umask 077; mkdir "$hzr.new" && { [ -e NOFILE ] || cat < RECORD > "$hzr.new/launched"; } && { [ ! -f "$hzs" ] || cat < "$hzs" > "$hzr.new/from"; } && ` +
		`{ [ ! -f "$hzbNOW" ] || cat < "$hzbNOW" > "$hzr.new/was"; } && hztook && : > "$hzr.new/ready" ) && hstays && hdel -rf "$hzr.old" && ` +
		// THE OLD RECORD GOES IN ONE STEP: half of it would read as another launch's.
		`{ [ ! -e "$hzr" ] || mv -f "$hzr" "$hzr.old"; } && mv -f "$hzr.new" "$hzr" && hdel -rf "$hzr.old" && { hzours "$hzt" || hdel -f "$hzbSHUT"; }; }; ` +
		// THE LINK AGAIN over a file saved in its place, its change taken up, and each further one on the way: the launch writes through it.
		`hzagain() { [ -n "$hzp" ] || return 0; [ ! -f "$hzbOVER" ] || hzrelink "$hwa" "$hwk" hzsteady || return 1; hzways hzwayed; }; hzwayed() { hzrelink "$hzwq" "$hzwx" hzsaid; }; hzsaid() { hzheard "$hzwq"; }; ` +
		`hzrelink() { hze=$1SHARED.lockn.$$; hdel -f "$hze"; ln -s -- "$2" "$hze" && hstays && "$3" && ! hheld "$1" && mv -f "$hze" "$1" && return 0; hdel -f "$hze"; return 1; }; ` +
		// AN END CUT SHORT TAKES THE SHARED TEXT AWAY FIRST, and this run's hold stands on without it: it is laid again from the run's own copy, or
		// no look has anything to hold the file, and what was saved over a link to it, to.
		`[ -z "$hln" ] || hhas "$hzk" || hhas "$hzkNONE" || { hzx=$hzk.lockn.$hln; if [ -f HELD ]; then hcopy HELD "$hzx" && hstays && mv -f "$hzx" "$hzk"; ` +
		`elif [ -f HELDNONE ]; then ( umask 077; cat < HELDNONE > "$hzx" ) && hstays && mv -f "$hzx" "$hzkNONE"; fi; } || { hdel -f "$hzx"; echo "crewlet: $l was not looked at, so the run was not started" >&2; exit 1; }; ` +
		`hzi=0; until [ -e "$hzr/whole" ] && hzas "$hzr/launched" && hzas "$l"; do hzi=$((hzi+1)); [ "$hzi" -le 5 ] && hsettle "$hzt" "$hzk" "$hzkNONE" "$l" && { hzagain || { hzsteady && hzways hzsaid || continue; false; }; } && hzwere && hzput && ` +
		// The last look comes right before the write, the file's number asked for before it, and the helper compares once more on the
		// file it opens ([writeOpened]): what was saved between is looked at anew. Only where the script writes by itself can one still
		// be lost. Whole again, THE FILE IS NO PUT-BACK'S HALF any more.
		// What is no file is not written: a pipe there would take the text for good.
		`if ! hzas "$l"; then if { [ -e NOFILE ] && [ -L "$l" ]; } || ! { [ -e "$l" ] || { dirup "$l"; mkdir -p "$dru"; }; } || ! hstays; then false; ` +
		`elif hzready; hino "$hzt" || hin=; hzln=$hin; ! hzstill "$hzt" || ! hzsteady || { hzfar; ! hzways false; }; then continue; elif [ -e NOFILE ]; then hdel -f "$l"; elif [ -e "$l" ] && [ ! -f "$l" ]; then false; elif [ -f "$hzt" ] && [ "$l" -ef "$hzt" ]; then hzn= hbq=; hzwrite "$hzt" "$hzln" < RECORD || { [ -z "$hzn" ] || continue; false; }; else ( umask 077; cat < RECORD > "$l" ); fi; fi && { [ ! -e "$hzbGAVE" ] || { hstays && hdel -f "$hzbGAVE"; }; } && : > "$hzr/whole" || ` +
		`{ echo "crewlet: $l is no longer as this run's launch wrote it, and could not be written again, so the run was not started: launch it again" >&2; exit 1; }; done; CLOSE ) || exit 1; }
`)
}

// installLaunched has the home's settings file hold body, as the run's script does again
// before its harness starts ([launchedStands]): for a launch that asks the harness about it.
func installLaunched(ctx context.Context, box sandbox.Sandbox, s homeSettings, paths Paths, body []byte) error {
	if err := recordLaunched(ctx, box, paths, append([]byte{}, body...)); err != nil {
		return err
	}
	res, err := box.Exec(ctx, launchedStands(s, paths)+"ownhome", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = heldFailure(res)
	}
	if err != nil {
		return fmt.Errorf("executor: writing the box home's %s for the run: %w", s.live, err)
	}
	logHoldSaid(ctx, "file", s.live, res.Stderr)
	return nil
}
