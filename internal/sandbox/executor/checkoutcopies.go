package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A REPOSITORY'S SKILL IN A DIRECTORY RUNS SHARE. Several boxes' homes may
// link a harness's skills to one directory, so a copy the helper lands there
// (internal/notehelper's copyshare.go) is every run's that uses it. Its records
// stand beside the directory's real path, never in it: Codex, Copilot, Kimi,
// Grok and Hermes list a SKILL.md of a records directory within it, and none
// lists one beside it. `.crewlet-shared.c/<name>` is the copy's list, what
// landed there ([copyGone]); `.crewlet-shared.d` holds an entry a run: its
// host, an empty line, its box, where in the box its records are, and
// `n:<name>` for each copy it uses. The entries are told live from dead and
// locked as a home file's hold is ([heldReap], [heldLock]), but by their lease
// alone: a killed run's is let go of within [heldLapseSeconds], whether or not
// its box still stands.

// copyRetake ends the name of the record, beside the hold's [heldTarget] and
// [heldToken], of what the run's script runs where its entry is gone
// ([heldRefresh]): the helper, then its config, a line each.
const copyRetake = ".retake"

// copyRecords is where a run's records of its hold of the skills directory
// are, past the path they begin with.
var copyRecords = []string{heldTarget, heldToken, copyRetake}

// copyLockShell is the shell the helper runs to hold the lock of the shared
// directory's records ("$1") while it works: the entries of the dead but the
// run's own ("$2") dropped, the lock's token printed, and the lock let go of
// as its input ends, the helper's own end included. "$3", where not "", is how
// many seconds the lock has held "$4" as the run's earlier firings waited for it,
// so one a killed run left is broken as soon as it stood long enough for them all.
// A second is ten [heldLockPoll]s, so a zero after its digits makes them polls,
// which no shell's integers wrap; more than four digits is past any wait, more
// than [heldLockSeen] counts as that, and what is no number is no wait.
func copyLockShell() string {
	said := func(what string) string {
		return `{ echo "crewlet: the skills of the run's repositories were not copied: ` + what + `" >&2; exit 1; }`
	}
	return `k=$1 o=$2; ` + heldLockFrom(fmt.Sprintf(`hlc=0 hlb=0 hls=; case ${3-} in ''|*[!0-9]*) ;; `+
		`*) hls=:$4 hlb=${3}0; [ ${#hlb} -le 4 ] && [ "$hlb" -le %[1]d ] || hlb=%[1]d;; esac`, heldLockSeen),
		said("$k.lockn.$hln could not be written"), said("$k.lock stayed taken")) + `; ` + heldReap() + `; ` + heldWhileRead
}

// heldWhileRead ends a shell the note helper holds a lock by ([heldLock]): it
// prints the lock's token and keeps the lock until its input ends.
const heldWhileRead = `printf '%s\n' "$hln"; read -r hlx || :`

// copyLists is the directory of the copies' lists, past the skills directory's
// real path (internal/notehelper's copyLists).
const copyLists = heldShared + ".c"

// copySums is the shell setting crs to the program that prints a SHA-256
// here, "" for none.
const copySums = `crs=; if command -v sha256sum > /dev/null 2>&1; then crs=sha256sum; ` +
	`elif command -v shasum > /dev/null 2>&1; then crs='shasum -a 256'; fi; `

// copyAt is the shell function `crat PATH` entering the directory that holds
// the entry PATH of the copy at "$cro", crb then its name there. PATH is as a
// list gives it, which anybody may have written, so it answers 2, for none of
// the copy's, where PATH is no plain relative path or a link stands on its
// way, and 1 where nothing is there. What follows works on "./$crb", so a link
// put on the way since leads it nowhere.
const copyAt = `crat() { crb=${1##*/} crp=; [ "$crb" = "$1" ] || crp=/${1%/*}; ` +
	`case "/$1/" in *//*|*/./*|*/../*) return 2;; esac; [ -e "$cro/$1" ] || [ -L "$cro/$1" ] || return 1; ` +
	`cd -P "$cro$crp" 2> /dev/null && [ "$(pwd -P)" = "$cro$crp" ] || return 2; }; `

// copyOurs is the shell functions `crhas`, whether the lock of "$k" still holds
// the token "$hln", and `crours`, which ends the removal of the copy "$crd" where
// it does not, said. A removal asks right before each thing it removes or writes,
// starting no program for it: at the bound it takes seconds, and one that stood
// still past the lock's break finds another run's copy under the same name.
func copyOurs() string {
	return `crhas() { crt=; { IFS= read -r crt < "$k.lock"; } 2> /dev/null; [ -n "$crt" ] && [ "$crt" = "$hln" ]; }; ` +
		`crours() { crhas || ` + heldOurs("the copied skill $crd was not taken out whole") + `; }; `
}

// copyAside is the shell function `craside SUM` setting "$crx", a changed SKILL.md of
// the copy "$crd", aside as its removal finds it, its directory entered and SUM its
// checksum: under the name the next landing would give it (internal/notehelper's
// setAside), by eight digits, or all of them where another text has that name. One
// neither name is free for stays.
const copyAside = `craside() { crz=${1#????????}; for cry in "${1%"$crz"}" "$1"; do cry=SKILL.md.changed-$cry; ` +
	`if [ -e "./$cry" ] || [ -L "./$cry" ]; then [ -f "./$cry" ] && [ ! -L "./$cry" ] || continue; ` +
	`crz=$($crs < "./$cry") || continue; [ "${crz%% *}" = "$1" ] || continue; fi; crours; mv -f ./SKILL.md "./$cry" || return 1; ` +
	`echo "crewlet: $crd/$crx is not as the repository has it, so it is set aside as $cry" >&2; return 0; done; return 0; }; `

// copyGone is the shell function `crgone DIR NAME` taking the copy NAME out of
// DIR by its list alone, under the lock ([copyOurs]): each file that still has the
// checksum listed, SKILL.md first, so no harness lists half of it, then its
// directories where nothing is left in them. A changed SKILL.md is set aside
// ([copyAside]); any other changed file, or one that cannot be read, stays; a name
// that is none of the copy's ([copyAt]) is left alone. The list goes last, so a
// removal cut short is finished from it. Where the directory stays, the list then
// names, of no version, its directories, for the next copy to land around, and the
// files changed, for it to set aside, but for the one run that ever held the copy,
// whose line (`h `) goes with them (internal/notehelper's heldByMany); that is said
// once. A damaged list goes for a deleted one, all of it a person's. It answers 3,
// nothing removed, where no program here tells a checksum.
func copyGone() string {
	return copySums + copyAt + copyOurs() + copyAside + `crgone() ( LC_ALL=C; export LC_ALL; crl=$1` + copyLists + `/$2 crd=$1/$2; ` +
		`[ -e "$crl" ] || [ -L "$crl" ] || exit 0; crx=1; ` +
		`if [ -f "$crl" ] && [ ! -L "$crl" ]; then cat "$crl" > /dev/null 2>&1 || ` +
		`{ echo "crewlet: the list of what was copied to $crd cannot be read, so all of it stays" >&2; exit 1; }; ` +
		`[ "$(tail -n 1 "$crl")" != end ] || ! head -n 1 "$crl" | grep -Eqx 'copy (-|[0-9a-f]{64})' || ` +
		`sed '1d;$d' "$crl" | grep -Evq '^(h |(d|[fx] [0-9a-f]{64}) .)' || crx=; fi; ` +
		`[ -z "$crx" ] || { echo "crewlet: the list of what was copied to $crd is damaged, so all of it stays as a person's own" >&2; ` +
		`crours; rm -f "$crl"; exit 0; }; ` +
		`[ -d "$crd" ] && [ ! -L "$crd" ] || { crours; rm -f "$crl"; exit 0; }; ` +
		`crh=; ! grep -q '^[fx] ' "$crl" || crh=1; [ -z "$crh" ] || [ -n "$crs" ] || exit 3; ` +
		`[ "$(head -n 1 "$crl")" != 'copy -' ] || crh=; ` +
		`crours; chmod u+rwx "$crd" 2> /dev/null; cd -P "$crd" 2> /dev/null || ` +
		`{ echo "crewlet: the copied skill $crd cannot be entered, so it stays" >&2; exit 1; }; cro=$(pwd -P) crf=; ` +
		`crno() { echo "crewlet: the list of what was copied to $crd names $1, which is no entry of it, so that was left alone" >&2; }; ` +
		`while IFS= read -r crx; do case $crx in d\ *) ! crat "${crx#d }" || [ -L "./$crb" ] || [ ! -d "./$crb" ] || ` +
		`chmod u+rwx "./$crb" 2> /dev/null;; esac; done < "$crl"; ` +
		`while IFS= read -r crx; do case $crx in [fx]\ *) ;; *) continue;; esac; crx=${crx#??}; crw=${crx%% *} crx=${crx#* } crr=0; ` +
		`crat "$crx" || crr=$?; case $crr in 1) continue;; 2) crno "$crx"; continue;; esac; ` +
		`[ -f "./$crb" ] && [ ! -L "./$crb" ] || continue; { crv=$($crs < "./$crb"); } 2> /dev/null || ` +
		`{ [ -z "$crh" ] || echo "crewlet: $crd/$crx cannot be read, so it stays as one changed since" >&2; continue; }; ` +
		`[ "${crv%% *}" = "$crw" ] || { [ "$crb" != SKILL.md ] || craside "${crv%% *}" || crf=1; continue; }; ` +
		`crours; rm -f "./$crb" || crf=1; done < "$crl"; ` +
		`[ -z "$crf" ] || { echo "crewlet: the copied skill $crd was not taken out whole" >&2; exit 1; }; ` +
		`grep '^d ' "$crl" | sort -r | while IFS= read -r crx; do crr=0; crat "${crx#d }" || crr=$?; crhas || exit 1; ` +
		`case $crr in 0) rmdir "./$crb" 2> /dev/null;; 2) crno "${crx#d }";; esac; done; ` +
		`cd /; crours; if rmdir "$crd" 2> /dev/null; then crours; rm -f "$crl"; exit 0; fi; crn=$k.lockn.$hln; ` +
		`{ echo 'copy -'; sed '1d;$d' "$crl" | while IFS= read -r crx; do crw=${crx#??} crr=-f; case $crx in h\ *) printf '%s\n' "$crx"; continue;; d\ *) crr=-d;; *) crw=${crw#* };; esac; ` +
		`! crat "$crw" || [ -L "./$crb" ] || [ ! "$crr" "./$crb" ] || printf '%s\n' "$crx"; done; echo end; } > "$crn" && { crhas || rm -f "$crn"; crours; mv -f "$crn" "$crl"; } || ` +
		`{ echo "crewlet: the list of what is left of the skill copied to $crd was not written" >&2; exit 1; }; ` +
		`[ -z "$crh" ] || echo "crewlet: $crd holds files that did not come with the skill copied there, or were changed since, so they stay" >&2 ); `
}

// copySumless is what is said, once however many copies it is of, where a hold
// was given up and copies stay for want of a program to check them with.
const copySumless = "neither sha256sum nor shasum is here to tell what was copied from what was changed, so no copy was removed"

// copyGoneShell is the shell the helper takes one copy out by, "$1" the
// directory, "$2" its name and "$3" the token the helper holds the lock by.
func copyGoneShell() string {
	return copyGone() + `k=$1` + heldShared + ` hln=$3 crr=0; crgone "$1" "$2" || crr=$?; [ "$crr" != 3 ] || echo "` + copySumless + `" >&2; exit "$crr"`
}

// mountTable lists the mounts a process sees, the fifth field of a line where.
const mountTable = "/proc/self/mountinfo"

// copyMine is the shell function `crmy REMOVE` setting crm where an entry of the
// hold "$k" names is the run's, by its box and by where its records are, "$h",
// and, REMOVE not empty, removing each.
const copyMine = `crmy() { crm=; for f in "$k.d"/*; do [ -f "$f" ] && [ ! -L "$f" ] || continue; eb= ep=; ` +
	`{ { IFS= read -r eh; IFS= read -r eh; IFS= read -r eb; IFS= read -r ep; } < "$f"; } 2> /dev/null || :; ` +
	`[ "$eb" = BOXID ] && [ "$ep" = "$h" ] || continue; crm=1; [ -z "$1" ] || rm -f "$f" || ` +
	`{ echo "crewlet: the run's hold of the skills in $t was not given up" >&2; return 1; }; done; return 0; }; `

// releaseCopies is the shell giving up the run's hold of the skills directory
// skills, by its records at held or, those lost, by the entry that names box
// and held, and taking out every copy there no live run holds, a dead run's
// too ([copyGone]). It takes the lock only where a copy or a record stands,
// and a second run of it changes nothing. A directory that is a mount point of
// its own is left alone: no copy lands there, and one another box landed where
// it is mounted elsewhere is held beside a path not seen here. ONLY THE RUN'S
// OWN HOLD FAILS IT: without the lock it takes nothing out, as it could take
// one another run just joined, and fails where an entry there is the run's. A
// copy that stays, or a lock not had where the run has no entry, is said alone:
// another box's, or a directory closed to this one, stops no launch.
func releaseCopies(skills, held, box string) string {
	q := shellword.Quote
	return strings.NewReplacer("SKILLS", q(skills), "HELDPATH", q(held), "TARGET", heldTarget,
		"TOKEN", heldToken, "RETAKE", copyRetake, "SHARED", heldShared, "MOUNTS", mountTable, "FUNCTION", copyGone(),
		"MINE", strings.ReplaceAll(copyMine, "BOXID", q(box)),
		"EVERYLIST", `"$t`+copyLists+`"/* "$t`+copyLists+`"/.[!.]* "$t`+copyLists+`"/..?*`, "LISTS", copyLists, "SUMLESS", copySumless,
		"LOCK", heldLock("$t was not looked over for the run's copied skills"), "REAP", heldReap(),
		"GONE", removeAny(`"$f"`)).Replace(
		`( FUNCTIONMINEh=HELDPATH t=; if [ -f "$hTARGET" ] && [ ! -L "$hTARGET" ]; then t=$(cat "$hTARGET") || t=; fi; ` +
			`[ -n "$t" ] || t=$(cd -P SKILLS 2> /dev/null && pwd -P) || t=; ` +
			`cre=$(printf '%s\n' "$t" | sed 's/\\/\\134/g; s/ /\\040/g'); ` +
			`if [ -n "$t" ] && [ -d "$t" ] && ! { cut -d ' ' -f 5 MOUNTS | grep -qxF -- "$cre"; } 2> /dev/null; then ` +
			`k=$tSHARED cra=; for f in EVERYLIST "$k.d"/*; do { [ ! -e "$f" ] && [ ! -L "$f" ]; } || { cra=1; break; }; done; ` +
			// ITS LOCK LET GO OF AS A STEP, in a script's EXIT trap too ([heldFree]).
			`if [ -n "$cra" ]; then crmy ''; ( LOCK; o=; crmy 1 || { hlfree; exit 1; }; crg=$crm; REAP; crg=$crg$r; ( crq=; ` +
			`for f in EVERYLIST; do [ -e "$f" ] || [ -L "$f" ] || continue; f=${f##*/} n=1; ` +
			`[ -z "$b" ] || { LC_ALL=C grep -qxF -- "n:$f" "$k.d"/* 2> /dev/null; n=$?; }; [ "$n" = 1 ] || continue; ` +
			`crr=0; crgone "$t" "$f" || crr=$?; case $crr in 0) ;; 3) crq=1;; *) crhas || exit 1;; esac; done; ` +
			`[ -z "$crq" ] || [ -z "$crg" ] || echo "crewlet: $t: SUMLESS" >&2; ` +
			`! crhas || rmdir "$tLISTS" "$k.d" 2> /dev/null ); hlfree; exit 0 ) || [ -z "$crm" ] || exit 1; fi; fi; ` +
			`crf=0; for f in "$hTARGET" "$hTOKEN" "$hRETAKE"; do GONE || crf=1; done; [ "$crf" = 0 ] )`)
}
