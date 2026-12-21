package executor

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// heldNone marks a home file held as none: the home had no such file, so
// putting it back removes the run's. An empty file is held as an empty copy,
// and comes back empty.
const heldNone = ".none"

// heldLink is a home file held as the link that stood in its place leading
// nowhere, moved aside whole for the run: written through, it would create
// the file it names, which putting back could not tell from the home's own.
// Putting it back moves the link back over the run's file, as it was.
const heldLink = ".link"

// heldPart is a home file's copy while it is made, beside held and moved
// over it whole: a copy cut short (a full disk, a SIGKILL mid-cp) is never
// held, so a put-back never writes part of the person's file over the whole.
// Every put-back removes one left behind.
const heldPart = ".tmp"

// heldTarget and heldToken are a shared hold's records beside held
// ([holdHomeAt]): the file live leads to, and the run's token, which names its
// entry among the holders. Written before the entry is made, so a run killed
// at any point is put back by the next ([putBackHomeAt]); without them the
// hold is found from the live file, and the run's entry, its own records gone,
// left to its lease ([heldReap]).
const (
	heldTarget = ".target"
	heldToken  = ".token"
)

// heldShared names, beside the file a home file leads to, the person's own
// copy every run holding that file shares (its .none where there is none), the
// holders' entries (.d) and their lock (.lock): two boxes' links, or homes,
// may lead to one file, and a copy of each run's own would hold the other
// run's bytes as the person's and put them back over the person's. They stand
// while a run holds the file, and a dead holder's entry until the next hold or
// put-back of the file drops it: the last to leave removes them.
const heldShared = ".crewlet-shared"

// heldLockPoll, heldLockBreak and heldLockGiveUp pace a wait for a shared
// hold's lock, polled every tenth of a second. What holds it does a few
// copies of one file, so a lock whose holder (its content) has not changed in
// 30 s was left by a run killed holding it and is broken; one not had in 60 s
// fails the hold, naming the file.
const (
	heldLockPoll   = "0.1"
	heldLockBreak  = 300
	heldLockGiveUp = 600
)

// heldRefreshSeconds and heldLapseSeconds are the lease of a shared hold's
// holder, on whatever host: its run's script touches its entry every minute
// while it lives ([heldRefresh]), and
// one untouched for three is dead ([heldReap]). Nothing waits on it: it only
// says when a dead holder stops keeping the person's own from going back. A
// minute costs a box one touch per held file; three ride out one missed touch
// plus the loop's own drift (60 sleeps of a second and its work run past the
// minute) and clocks seconds apart. A run's life has no bound to lease by
// instead: a turn has a wall-clock cap only where a schedule's
// timeout_seconds sets one.
const (
	heldRefreshSeconds = 60
	heldLapseSeconds   = 3 * heldRefreshSeconds
)

// homeTarget is the shell setting the variable v to the file the home file
// the shell word live names leads to: through a link, or its directory
// resolved; empty where neither stands.
func homeTarget(live, v string) string {
	return v + `=; if [ -L ` + live + ` ]; then ` + v + `=$(readlink -f -- ` + live + `) || ` + v + `=; else crd=$(dirname ` +
		live + `); if [ -d "$crd" ]; then ` + v + `=$(cd -P "$crd" && pwd -P)/$(basename ` + live + `) || ` + v + `=; fi; fi`
}

// sharedStands is the shell test for a shared hold standing beside the file
// the shell word target names, lost parts included ([heldShared]).
func sharedStands(target string) string {
	k := `"` + strings.TrimSuffix(strings.TrimPrefix(target, `"`), `"`) + heldShared
	return `{ [ -e ` + k + `.d" ] || [ -e ` + k + `" ] || [ -L ` + k + `" ] || [ -e ` + k + heldNone + `" ] || [ -L ` + k +
		heldNone + `" ]; }`
}

// heldLock is the shell taking the lock of the shared hold "$k" names
// ([heldShared]), an exclusive create holding a token of this take, released
// as its subshell ends while it still holds that token. A lock whose token X
// stood [heldLockBreak] polls is broken by one waiter alone: it claims the
// break by an exclusive create of "$k.lock.X" (past a claim C that stood as
// long, its claimer killed, of "$CLAIM.C": each name new), and takes the lock
// by renaming its token, from "$k.lockn.<token>", over it while it still holds
// X: the lock is never absent, and a stale breaker finds X gone. A claim no
// stat dates is live. Each take removes the claims and waiters' token files,
// only after a take, so never a livelock: a breaker whose file went fails its
// rename and waits on. One not made (its directory takes no file) fails at
// once, as one not had in [heldLockGiveUp] polls does, saying failed.
func heldLock(failed string) string {
	// THE WINDOW the 30 s rule already assumes away: a holder stalled 30 s that
	// releases between a breaker's check of X and its rename has the next
	// waiter's take replaced, as a claimer only stalled has its claim passed.
	// Release's check-then-remove has the same gap; a holder that resumes after
	// its lock was broken and retaken finds another token and removes nothing.
	return fmt.Sprintf(`hln=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$hln" ] || exit 1; hlc=0 hlb=0 hls= hlh=; `+
		`until [ -n "$hlh" ] || ( set -C; printf '%%s' "$hln" > "$k.lock" ) 2> /dev/null; do `+
		`[ -e "$k.lock" ] || [ -w "$(dirname "$k")" ] || { echo "crewlet: %[4]s: $k.lock will not be made" >&2; exit 1; }; `+
		`hlr=$(cat "$k.lock" 2> /dev/null) || hlr=; if [ "$hlr" != "$hls" ]; then hls=$hlr hlb=0; `+
		`elif [ "$hlb" -ge %[1]d ] && [ -n "$hls" ]; then hlw=$k.lock.$hls hlt=; `+
		`while :; do if ( set -C; printf '%%s' "$hln" > "$hlw" ) 2> /dev/null; then hlt=$hlw; break; fi; `+
		`hlq=$(cat "$hlw" 2> /dev/null) || break; [ -n "$hlq" ] || break; hrw=$(date +%%s); `+
		`hra=$(stat -c %%Y -- "$hlw" 2> /dev/null) || hra=$(stat -f %%m -- "$hlw" 2> /dev/null) || hra=; `+
		`case $hra in ''|*[!0-9]*) break;; esac; %[5]s; [ "$hrg" -ge %[6]d ] || break; hlw=$hlw.$hlq; done; `+
		`if [ -n "$hlt" ]; then [ "$(cat "$k.lock" 2> /dev/null)" = "$hls" ] && printf '%%s' "$hln" > "$k.lockn.$hln" && `+
		`mv -f "$k.lockn.$hln" "$k.lock" && hlh=1; rm -f "$hlt" "$k.lockn.$hln"; fi; hls= hlb=0; continue; fi; `+
		`[ "$hlc" -lt %[2]d ] || { echo "crewlet: %[4]s: $k.lock stayed taken" >&2; exit 1; }; `+
		`sleep %[3]s; hlc=$((hlc+1)) hlb=$((hlb+1)); done; rm -f "$k.lock".?* "$k.lockn".?*; `+
		`trap '[ "$(cat "$k.lock" 2> /dev/null)" != "$hln" ] || rm -f "$k.lock"' EXIT; trap 'exit 1' HUP INT TERM`,
		heldLockBreak, heldLockGiveUp, heldLockPoll, failed, heldAge, heldLockBreak/10)
}

// heldReap is the shell, under the lock of the shared hold "$k" names, that
// sorts its entries: "$o"'s, where set, the run's own (m); each other one live
// (b) or dead, removed (r). An entry holds its holder's host and held path.
// The holder's token record at that path naming the entry, where this host
// sees it, proves it live; otherwise the lease alone decides
// ([heldLapseSeconds]), on every host: a host name may name two machines (a
// default name, a container given its host's), so it never proves death. An
// entry whose time no stat here reads (`-c %Y`, or a BSD's `-f %m`) is kept
// as live, said on the error stream.
func heldReap() string {
	return fmt.Sprintf(`hn=$(uname -n); hrw=$(date +%%s); m= b= r=; for f in "$k.d"/*; do `+
		`{ [ -e "$f" ] || [ -L "$f" ]; } || continue; n=${f##*/}; if [ -n "$o" ] && [ "$n" = "$o" ]; then m=1; continue; fi; `+
		`eh= ep=; if [ -f "$f" ] && [ ! -L "$f" ]; then { IFS= read -r eh; IFS= read -r ep; } < "$f" || :; fi; `+
		`if [ -n "$ep" ] && [ -f "$ep%[1]s" ] && [ ! -L "$ep%[1]s" ] && `+
		`[ "$(cat "$ep%[1]s" 2> /dev/null)" = "$n" ]; then b=1; continue; fi; `+
		`hra=$(stat -c %%Y -- "$f" 2> /dev/null) || hra=$(stat -f %%m -- "$f" 2> /dev/null) || hra=; `+
		`case $hra in ''|*[!0-9]*) echo "crewlet: no time of $f could be read, so its holder is kept as live" >&2; `+
		`b=1; continue;; esac; %[4]s; if [ "$hrg" -lt %[2]d ]; then b=1; continue; fi; `+
		`%[3]s; r=1; done`, heldToken, heldLapseSeconds, removeAny(`"$f"`), heldAge)
}

// heldAge is the shell setting hrg to the seconds between the clock readings
// hra (an entry's time) and hrw (now), exactly, negative for an entry ahead
// of this clock: their upper digits (all but the last six) are compared as
// numbers, and the age is the last six digits' difference where they agree,
// with 10⁶ added or taken where they differ by one. Upper digits further
// apart, or no reading, set more than any lease. So a shell of 32-bit
// integers (mksh), which wraps the clock itself from 2038-01-19, meets no
// number past 2·10⁶ ([sinceShell]).
const heldAge = `hrg=9999999; case $hrw:$hra in :*|*:|*[!0-9:]*) ;; *) hrp=${hrw%??????} hrq=${hra%??????}; ` +
	`hrs=${hrw#"$hrp"} hrt=${hra#"$hrq"}; case ${#hrs}${#hrt} in 66) if [ "$hrp" = "$hrq" ]; then ` +
	`hrg=$((1$hrs - 1$hrt)); elif [ "${#hrp}" = "${#hrq}" ] && [ "${#hrq}" -le 9 ] && [ "$((1$hrq + 1))" = "1$hrp" ]; ` +
	`then hrg=$((1$hrs + 1000000 - 1$hrt)); elif [ "${#hrp}" = "${#hrq}" ] && [ "${#hrp}" -le 9 ] && ` +
	`[ "$((1$hrp + 1))" = "1$hrq" ]; then hrg=$((1$hrs - 1000000 - 1$hrt)); fi;; esac;; esac`

// sharedRestore is the shell writing the shared hold "$k" names back over the
// file "$t", or removing that file where the person had none, failing with
// words on the error stream, naming l.
func sharedRestore(l string) string {
	return `{ { ` + liveFileOnly(`"$t"`) + ` && if [ -e "$k` + heldNone + `" ]; then rm -f "$t"; elif [ -e "$k" ]; then ` +
		`cat "$k" > "$t"; fi; } 2> /dev/null || { echo "crewlet: "` + l + `" was not put back from $k" >&2; exit 1; }; }`
}

// holdHomeAt is the shell holding the home file the shell word live names at
// held before a run writes in its place, a subshell failing where it cannot.
// Where held is held already (an earlier run's script ended before it put the
// home's back), nothing. A link leading nowhere is moved aside whole
// ([heldLink]). Otherwise the file live leads to, in a directory that takes a
// new file, is held SHARED ([heldShared]): under the lock, dead holders'
// entries go ([heldReap]), the person's own written back where none live is
// left, and a copy no entry stood beside dropped as a killed hold's; the
// first holder copies the person's own (or marks there is none), and every
// holder adds its entry and copies that, never the file as another run left
// it. One in a directory that takes none, or none in a directory there is
// not, is held as a copy of the run's own ([heldPart], [heldNone]).
func holdHomeAt(live, held string) string {
	q := shellword.Quote
	return strings.NewReplacer("NONE", heldNone, "LINK", heldLink, "PART", heldPart, "SHARED", heldShared,
		"TOKEN", heldToken, "TARGETREC", heldTarget, "LOCK", heldLock("$l was not held"), "REAP", heldReap(),
		"RESTORE", sharedRestore(`"$l"`), "KLOST", lostFile(`"$k"`)+" || "+lostFile(`"$k`+heldNone+`"`),
		"GONE", removeAny(`"$f"`), "TARGET", homeTarget(`"$l"`, "t"), "LIVE", live, "HELD", q(held)).Replace(
		`( l=LIVE; h=HELD; [ ! -e "$h" ] && [ ! -e "$hNONE" ] && [ ! -L "$hLINK" ] || exit 0; ` +
			`mkdir -p "$(dirname "$h")" || exit 1; ` +
			`if [ -L "$l" ] && [ ! -e "$l" ]; then mv -f "$l" "$hLINK"; exit; fi; TARGET; ` +
			`if [ -z "$t" ] || [ ! -w "$(dirname "$t")" ]; then ` +
			`if [ -e "$l" ]; then cp "$l" "$hPART" && mv -f "$hPART" "$h"; else : > "$hNONE"; fi; exit; fi; ` +
			`k=$tSHARED; o=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$o" ] || exit 1; LOCK; ` +
			`printf '%s' "$t" > "$hTARGETREC" && printf '%s' "$o" > "$hTOKEN" || exit 1; REAP; ` +
			`if [ -z "$b" ]; then if [ -n "$r" ] && ! { KLOST; } && { [ -e "$k" ] || [ -e "$kNONE" ]; }; then RESTORE; ` +
			`else for f in "$k" "$kNONE" "$kPART"; do GONE; done; fi; fi; ` +
			`{ [ -e "$k" ] || [ -e "$kNONE" ] || if [ -e "$t" ]; then cp "$t" "$kPART" && mv -f "$kPART" "$k"; ` +
			`else : > "$kNONE"; fi; } && mkdir -p "$k.d" && printf '%s\n%s\n' "$hn" "$h" > "$k.d/$o" && ` +
			`if [ -e "$k" ]; then cp "$k" "$hPART" && mv -f "$hPART" "$h"; else : > "$hNONE"; fi )`)
}

// HeldRefresh names the process keeping a run's shared holds live
// ([heldRefresh]), as [Paths.HoldBeat] does a turn's beat.
func (p Paths) HeldRefresh() string { return p.WorkDir() + "/held-refresh" }

// heldRefresh is the shell, begun by every run's script ([endPrologue]),
// keeping the run's shared holds live for holders on other hosts: the entry
// each of its records names ([heldTarget], [heldToken]) touched at once and
// every [heldRefreshSeconds] while the script lives, never made where it is
// gone. Its own sh, on none of the script's streams, so nothing waits on it,
// in the script's process group, so the job's stop ends it; it looks for the
// script each second, ending within one of it. The script marks it by id and
// nonce ([Paths.HeldRefresh]), so nothing of it is written after the script,
// and the next job's clear ends one whose script's id still answers
// ([heldRefreshStop]).
func heldRefresh(paths Paths) string {
	loop := fmt.Sprintf(`hm=$2 hx=$4 hs=$5 hw=$6; trap '[ "$(cat "$hm" 2> /dev/null)" != "$$ $hx" ] || rm -f "$hm"' EXIT; `+
		`trap 'exit 0' HUP INT TERM; `+
		`hrn=0; while kill -0 "$hs" 2> /dev/null; do if [ "$hrn" -le 0 ]; then hrn=%[1]d; for hrr in "$hw"/*%[2]s; do `+
		`hrc=${hrr%%%[2]s}; [ -f "$hrr" ] && [ ! -L "$hrr" ] && [ -f "$hrc%[3]s" ] && [ ! -L "$hrc%[3]s" ] || continue; `+
		`touch -c -- "$(cat "$hrc%[3]s")%[4]s.d/$(cat "$hrr")" 2> /dev/null; done; fi; hrn=$((hrn-1)); sleep 1 || exit 0; done`,
		heldRefreshSeconds, heldToken, heldTarget, heldShared)
	q := shellword.Quote
	m := q(paths.HeldRefresh())
	return `hrx=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n'); if [ -n "$hrx" ]; then sh -c ` + q(loop) +
		` crewlet-held-refresh -refresh ` + m + ` -refresh-nonce "$hrx" "$$" ` + q(paths.WorkDir()) +
		` > /dev/null 2>&1 < /dev/null & printf '%s %s' "$!" "$hrx" > ` + m + `.next && mv -f ` + m + `.next ` + m +
		" || :; fi\n"
}

// heldStands is the shell, run by every run's script before its harness
// writes anything ([endPrologue]), refusing the run where an entry its records
// name ([heldTarget], [heldToken]) is gone: nothing touched it between its
// hold and the script's start, so the lease lapsed and another hold dropped
// it, and a harness writing now would write over the person's own unheld,
// with nothing putting it back. The refusal names the file and says to launch
// again.
func heldStands(paths Paths) string {
	return fmt.Sprintf(`for hrr in %[1]s/*%[2]s; do hrc=${hrr%%%[2]s}; `+
		`[ -f "$hrr" ] && [ ! -L "$hrr" ] && [ -f "$hrc%[3]s" ] && [ ! -L "$hrc%[3]s" ] || continue; `+
		`hsf=$(cat "$hrc%[3]s"); [ -e "$hsf%[4]s.d/$(cat "$hrr")" ] || { echo "crewlet: $hsf was no longer held `+
		`for the run as it started (its hold lapsed and another run dropped it), so the run was not started: `+
		`launch it again" >&2; exit 1; }; done`+"\n", shellword.Quote(paths.WorkDir()), heldToken, heldTarget, heldShared)
}

// heldRefreshStop is the line of the next job's clear, after [holdStops],
// whose holdstop it uses, ending a refresher a run's script left
// ([heldRefresh]) before the put-backs: it marks no entry of the next run's.
func heldRefreshStop(paths Paths) string {
	return "holdstop " + shellword.Quote(paths.HeldRefresh()) + " -refresh -refresh-nonce\n"
}

// holdHomeShell is the shell holding live, a file of the home's, at held
// ([holdHomeAt]), printing `h` and the home's text, or `n` where the home has
// none (or a link leading nowhere stood there).
func holdHomeShell(live, held string) string {
	h := shellword.Quote(held)
	return "set -e; " + holdHomeAt(shellword.Quote(live), held) + "; if [ -e " + h + " ]; then printf h; cat " + h +
		"; else printf n; fi"
}

// holdHome runs [holdHomeShell] in box.
func holdHome(ctx context.Context, box sandbox.Sandbox, live, held string) error {
	res, err := box.Exec(ctx, holdHomeShell(live, held), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: holding the box home's own %s: %w", live, err)
	}
	return nil
}

// putBackHome is the shell putting a held home file back once the run has
// stopped, by its script's end or the next run's clear ([homeKeeper]): a
// shared hold released with restore ([sharedRelease]), looked for first,
// whatever records the run left; a held link moved back over the run's file
// ([heldLink]); a copy of the run's own written over the run's, through a
// link as the home keeps it, or the run's removed where the home had none; a
// copy cut short first removed ([heldPart]). One command group, its status
// the put-back's; nothing where none is held. What will not go back says
// which file and fails, held for the next try. A RECORD A RUN LEFT LOST
// ([lostFile]) is never read ([homeLost]), what is held being kind; of a
// shared hold only its shared copy can be, which the clear then releases
// without restore. A directory or fifo at the live path is removed.
func putBackHome(live, held string, kind sandbox.HomeLeftKind) string {
	return putBackHomeAt(shellword.Quote(live), held, kind)
}

// putBackHomeAt is [putBackHome] for the live file the shell word live names,
// which may be a variable's expansion.
func putBackHomeAt(live, held string, kind sandbox.HomeLeftKind) string {
	q := shellword.Quote
	// Each path once, in the box's own variables: a run's script holds several
	// put-backs within the one argument Linux takes (MAX_ARG_STRLEN).
	h, none, l, link, part := `"$crh"`, `"$crn"`, `"$crl"`, `"$crk"`, `"$crp"`
	records := h + " " + none + " " + link + ` "$crt" "$cro"`
	// The longer tokens first: a replacer tries its pairs in order.
	return strings.NewReplacer(
		"PARTGONE", removeAny(part), "LIVEFILE", liveFileOnly(l), "SAYLOST", homeLost(records, kind, l),
		"SHAREDBACK", sharedRelease(true), "CLEARRELEASE", `{ [ -z "${chl-}" ] || [ -z "$crs" ] || `+sharedRelease(false)+`; }`,
		"SHAREDHERE", `{ [ -e "$crt" ] || [ -L "$crt" ] || [ -e "$cro" ] || [ -L "$cro" ] || { `+homeTarget(l, "crq")+
			`; [ -n "$crq" ] && `+sharedStands(`"$crq"`)+`; }; }`,
		"NONELOST", lostFile(none), "HELDLOST", lostFile(h),
		"HELD", q(held), "NONE", q(held+heldNone), "LIVE", live, "LINK", q(held+heldLink), "PART", q(held+heldPart),
		"TARGET", q(held+heldTarget), "TOKEN", q(held+heldToken),
	).Replace(`{ crh=HELD crn=NONE crl=LIVE crk=LINK crp=PART crt=TARGET cro=TOKEN crhl= crs=; PARTGONE; ` +
		`if SHAREDHERE; then crs=1; SHAREDBACK || { [ "$?" = 3 ] && crhl=1; }; ` +
		`elif [ -L "$crk" ]; then { LIVEFILE && rm -f "$crl" && mv -f "$crk" "$crl"; } 2> /dev/null || ` +
		`{ echo "crewlet: $crl was not put back from $crk" >&2; false; }; ` +
		`elif [ -e "$crk" ] || NONELOST; then crhl=1; ` +
		`elif [ -e "$crn" ]; then { LIVEFILE && { rm -f "$crl"; } 2> /dev/null && rm -f "$crn"; } || ` +
		`{ echo "crewlet: $crl was not put back" >&2; false; }; elif HELDLOST; then crhl=1; elif [ -e "$crh" ]; then ` +
		`{ { LIVEFILE && cat "$crh" > "$crl"; } 2> /dev/null && rm -f "$crh"; } || ` +
		`{ echo "crewlet: $crl was not put back from $crh" >&2; false; }; fi && ` +
		`{ [ -z "$crhl" ] || { CLEARRELEASE && SAYLOST; }; }; }`)
}

// sharedRelease is the shell releasing the shared hold of "$crl" held at
// "$crh", under its lock ([heldShared]): dead holders' entries ([heldReap])
// and the run's own removed, and the shared copy where no live one is left;
// with restore, the person's own first written over the file (or that file
// removed) where the run or a dead holder held it. A shared copy that is no
// file a script wrote ([lostFile]) is never read: with restore the shell
// exits 3, for the clear's release without it. The target is found from the
// live file where its record is not a file. A RUN WHOSE OWN ENTRY IS GONE
// (the one its token names, else this host's naming its held path) writes
// nothing and changes nothing, saying so: a host that dropped it as lapsed, a
// box paused past the lease, may have put the person's own back since. A
// subshell, for the lock's trap; the records go last, for a rerun.
func sharedRelease(restore bool) string {
	failed, gone, lost, back := "$crt was not released", `"$cro" "$crt"`, "", ""
	if restore {
		failed, gone, lost = "$crl was not put back", `"$crh" "$crn" "$crk" "$cro" "$crt"`, `! { KLOST; } || exit 3; `
		back = `if [ -n "$m" ] || [ -n "$r" ]; then RESTORE; fi; `
	}
	return strings.NewReplacer("RESTORE", sharedRestore(`"$crl"`), "KLOST", lostFile(`"$k"`)+" || "+
		lostFile(`"$k`+heldNone+`"`), "GONE", removeAny(`"$f"`), "LOCK", heldLock(failed), "REAP", heldReap(),
		"STANDS", sharedStands(`"$t"`), "NONE", heldNone, "PART", heldPart, "SHARED", heldShared,
		"TARGET", homeTarget(`"$crl"`, "t"), "LAPSED", `echo "crewlet: $crl was no longer held by the run, its entry `+
			`gone (dropped as lapsed), so nothing was written back" >&2`).Replace(
		`( t=; if [ -f "$crt" ] && [ ! -L "$crt" ]; then t=$(cat "$crt") || t=; fi; [ -n "$t" ] || TARGET; ` +
			`o=; if [ -f "$cro" ] && [ ! -L "$cro" ]; then o=$(cat "$cro") || o=; fi; ` +
			`if [ -n "$t" ] && STANDS; then k=$tSHARED; LOCK; mo=; if [ -n "$o" ]; then ` +
			`{ [ -e "$k.d/$o" ] || [ -L "$k.d/$o" ]; } && mo=1; else hn=$(uname -n); for f in "$k.d"/*; do ` +
			`[ -f "$f" ] && [ ! -L "$f" ] || continue; eh= ep=; { IFS= read -r eh; IFS= read -r ep; } < "$f" || :; ` +
			`if [ "$eh" = "$hn" ] && [ "$ep" = "$crh" ]; then o=${f##*/} mo=1; break; fi; done; fi; ` +
			`if [ -z "$mo" ]; then LAPSED; else ` + lost + `REAP; if [ -z "$b" ]; then ` + back +
			`for f in "$k" "$kNONE" "$kPART"; do GONE; done; fi; rm -f "$k.d/$o"; ` +
			`[ -n "$b" ] || rmdir "$k.d" 2> /dev/null; fi; elif [ -n "$o" ]; then LAPSED; fi; for f in ` + gone + `; do GONE; done )`)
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

// liveFileOnly is the shell removing what a run left at the home file the
// shell word live names that is no file a put-back can write (a directory, a
// fifo, a link to either), so the home's own is written in its place; a link
// to a file stays, being how a home may keep it ([putBackHome]).
func liveFileOnly(live string) string {
	return `{ if [ -e ` + live + ` ] && [ ! -f ` + live + ` ]; then ` + removeAny(live) + `; fi; }`
}

// removeAny is the shell removing whatever stands at the shell word at, a
// link and never its target, a directory whole once it is opened (the run's
// files being the box user's).
func removeAny(at string) string {
	return `{ [ -L ` + at + ` ] || [ ! -d ` + at + ` ] || chmod -R u+rwx -- ` + at + ` 2> /dev/null; rm -rf -- ` + at + `; }`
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

// readHomeKept is live, a file of the home's, as the home keeps it: through the
// link where live is one, by the box's own shell (a box's files are read from
// outside it only where they lie), nothing where the link leads nowhere;
// otherwise as a file, nothing where there is none.
func readHomeKept(ctx context.Context, box sandbox.Sandbox, live string) ([]byte, error) {
	q := shellword.Quote(live)
	res, err := box.Exec(ctx, "if [ -L "+q+" ]; then printf l; if [ -e "+q+" ]; then cat -- "+q+"; fi; fi",
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, fmt.Errorf("executor: reading %s through its link: %w", live, err)
	}
	if body, linked := strings.CutPrefix(res.Stdout, "l"); linked {
		return []byte(body), nil
	}
	return box.ReadFile(ctx, live)
}

// heldAside is where the clear sets the home's own copy of the home file
// live aside, beside it, when it cannot tell what a run added to live
// ([sandbox.HomeLeftHeld]): never deleted, as it is the only copy. A later
// clear's goes beside it, numbered ([setAside]).
func heldAside(live string) string { return live + ".crewlet-held" }

// setAside moves held, the home's own copy of the home file live a run's
// launch held, to [heldAside] of live, or that name numbered from 1 where
// anything stands there: an earlier clear's copy, the only one of the home's
// as it was, is never written over, nor a directory moved into.
func setAside(ctx context.Context, box sandbox.Sandbox, held, live string) error {
	return execOK(ctx, box, setAsideScript(held, live), "setting the home's own "+live+" aside")
}

// setAsideScript is [setAside]'s script. Its one number is its own count of
// the names taken, from 0.
func setAsideScript(held, live string) string {
	at := shellword.Quote(heldAside(live))
	return `sa=` + at + `; sai=0; while [ -e "$sa" ] || [ -L "$sa" ]; do sai=$((sai + 1)); sa=` + at +
		`.$sai; done; mv -- ` + shellword.Quote(held) + ` "$sa"`
}

// writeHome writes body over live, a file of the home's, as the home keeps
// it: through the link where live or a directory above it is one (a dotfiles
// checkout), by the box's own shell from a staged copy in the run's work
// directory (the box writes no file through a link from outside it), making
// the directories it lacks; otherwise as a file. Above live, the nearest path
// that stands is judged against the home resolved, so a home whose own path
// passes a link reads as no link of the home's. A link at live leading to no
// file, and anything but a file at live under a linked directory, is refused
// as the box refuses it: the write would make a file where none of the home's
// stood, which no put-back takes away.
func writeHome(ctx context.Context, box sandbox.Sandbox, paths Paths, live string, body []byte) error {
	q := shellword.Quote
	dir := q(path.Dir(live))
	res, err := box.Exec(ctx, "if [ -L "+q(live)+" ]; then if [ -f "+q(live)+" ]; then echo link; else echo astray; fi; "+
		"else wh="+q(paths.Home)+" wd="+dir+
		`; while [ "$wd" != "$wh" ] && [ ! -e "$wd" ] && [ ! -L "$wd" ]; do wd=$(dirname -- "$wd"); done; `+
		`whr=$(cd -P -- "$wh" && pwd -P) && wdr=$(cd -P -- "$wd" 2> /dev/null && pwd -P) && `+
		`[ "$wdr" != "$whr${wd#"$wh"}" ] && { if [ -e `+q(live)+` ] && [ ! -f `+q(live)+` ]; then echo astray; `+
		`else echo link; fi; } || :; fi`, sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("executor: looking at %s: %w", live, err)
	}
	switch strings.TrimSpace(res.Stdout) {
	case "astray":
		return fmt.Errorf("executor: %s is kept through a link that leads to no file: make the file it names, "+
			"or remove the link, and launch again", live)
	case "link":
	default:
		return box.WriteFile(ctx, live, body)
	}
	staged := paths.HomeStaged()
	if err = box.WriteFile(ctx, staged, body); err != nil {
		return err
	}
	return execOK(ctx, box, "mkdir -p -- "+dir+" && cat "+q(staged)+" > "+q(live)+" && rm -f "+q(staged),
		"writing "+live+" through its link")
}
