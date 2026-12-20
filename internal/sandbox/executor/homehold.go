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
// ([holdHomeAt]): the file live leads to, and the run's entry among its
// holders. Written before the entry is made, so a run killed at any point is
// put back by the next ([putBackHomeAt]); one a run left lost is found again
// ([homeTarget], [heldEntry]).
const (
	heldTarget = ".target"
	heldToken  = ".token"
)

// heldShared names, beside the file a home file leads to, the person's own
// copy every run holding that file shares (its .none where there is none), the
// holders' entries (.d) and their lock (.lock): two boxes' links, or homes,
// may lead to one file, and a copy of each run's own would hold the other
// run's bytes as the person's and put them back over the person's.
const heldShared = ".crewlet-shared"

// heldLockPoll, heldLockBreak and heldLockGiveUp pace a wait for a shared
// hold's lock: polled every tenth of a second; what holds it does a few
// copies of one file, so a lock held 30 s was left by a run killed holding it
// and is broken; one not had in 60 s fails the hold, naming the file.
const (
	heldLockPoll   = "0.1"
	heldLockBreak  = 300
	heldLockGiveUp = 600
)

// homeTarget is the shell setting t to the file the home file the shell
// word live names leads to: through a link, or its directory resolved; empty
// where neither stands.
func homeTarget(live string) string {
	return `t=; if [ -L ` + live + ` ]; then t=$(readlink -f -- ` + live + `) || t=; else d=$(dirname ` + live +
		`); if [ -d "$d" ]; then t=$(cd -P "$d" && pwd -P)/$(basename ` + live + `) || t=; fi; fi`
}

// heldEntry is the shell setting o to the run's entry among a shared hold's
// holders, named from the box's host name and the shell word held. The hold
// writes it to the token record, which a release reads first; this is its
// fallback where that record is lost. The held path alone is every container's
// and pod's same home, and the box id reaches no container or pod. The name
// lasts as long as the host name: a direct box's host, a container's (a kept
// container made again gets another), a pod's (its home's new pod another);
// past that, a token record lost with it leaves the run's entry standing.
func heldEntry(held string) string {
	return `o=$(printf '%s %s' "$(uname -n)" ` + held + ` | cksum | tr ' ' -)`
}

// heldLock is the shell taking the lock of the shared hold "$k" names
// ([heldShared]), an exclusive create, and releasing it as its subshell ends.
// One that will not be made (its directory no longer takes a file) fails at
// once, as one that stayed taken does, saying failed: what was not done.
func heldLock(failed string) string {
	return fmt.Sprintf(`hlc=0; until ( set -C; : > "$k.lock" ) 2> /dev/null; do hlc=$((hlc+1)); `+
		`[ -e "$k.lock" ] || [ -w "$(dirname "$k")" ] || { echo "crewlet: %[4]s: $k.lock will not be made" >&2; exit 1; }; `+
		`[ "$hlc" != %[1]d ] || rm -f "$k.lock"; [ "$hlc" -lt %[2]d ] || { echo "crewlet: %[4]s: $k.lock stayed taken" >&2; `+
		`exit 1; }; sleep %[3]s; done; trap 'rm -f "$k.lock"' EXIT; trap 'exit 1' HUP INT TERM`,
		heldLockBreak, heldLockGiveUp, heldLockPoll, failed)
}

// holdHomeAt is the shell holding the home file the shell word live names at
// held before a run writes in its place, a subshell failing where it cannot.
// Where held is held already (an earlier run's script ended before it put the
// home's back), nothing. A link leading nowhere is moved aside whole
// ([heldLink]). Otherwise the file live leads to, in a directory that takes a
// new file, is held SHARED ([heldShared]): under the lock, the first holder
// copies the person's own (or marks there is none), a copy no holder's entry
// stands beside being dropped first as one a killed hold left, and every
// holder adds its entry and copies that, never the file as another run left
// it. One in a directory that takes none, or none in a directory there is
// not, is held as a copy of the run's own ([heldPart], [heldNone]).
func holdHomeAt(live, held string) string {
	q := shellword.Quote
	return fmt.Sprintf(`( l=%s; h=%s; [ ! -e "$h" ] && [ ! -e "$h%s" ] && [ ! -L "$h%s" ] || exit 0; `+
		`mkdir -p "$(dirname "$h")" || exit 1; `+
		`if [ -L "$l" ] && [ ! -e "$l" ]; then mv -f "$l" "$h%[4]s"; exit; fi; %[10]s; `+
		`if [ -z "$t" ] || [ ! -w "$(dirname "$t")" ]; then `+
		`if [ -e "$l" ]; then cp "$l" "$h%[5]s" && mv -f "$h%[5]s" "$h"; else : > "$h%[3]s"; fi; exit; fi; `+
		`k=$t%[6]s; %[11]s; [ -n "$o" ] || exit 1; %[9]s; `+
		`printf '%%s' "$t" > "$h%[8]s" && printf '%%s' "$o" > "$h%[7]s" && `+
		`e=; for f in "$k.d"/*; do [ ! -e "$f" ] || { e=1; break; }; done; [ -n "$e" ] || rm -f "$k" "$k%[3]s"; `+
		`{ [ -e "$k" ] || [ -e "$k%[3]s" ] || if [ -e "$t" ]; then cp "$t" "$k%[5]s" && mv -f "$k%[5]s" "$k"; `+
		`else : > "$k%[3]s"; fi; } && mkdir -p "$k.d" && : > "$k.d/$o" && `+
		`if [ -e "$k" ]; then cp "$k" "$h%[5]s" && mv -f "$h%[5]s" "$h"; else : > "$h%[3]s"; fi )`,
		live, q(held), heldNone, heldLink, heldPart, heldShared, heldToken, heldTarget, heldLock("$l was not held"),
		homeTarget(`"$l"`), heldEntry(`"$h"`))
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

// A home file's hold has three calls: [holdHome] (or [holdHomeAt]) holds it;
// [putBackHome] releases it with restore, the run's end or the next clear;
// [releaseHomeHold] releases it without restore, where the clear keeps the
// held copy another way (a set-aside). Each runs any number of times.

// putBackHome is the shell putting a held home file back once the run has
// stopped, by its script's end or the next run's clear ([homeKeeper]): a
// shared hold released with restore ([sharedRelease]); a held link moved back
// over the run's file ([heldLink]); a copy of the run's own written over the
// run's, through a link as the home keeps it, or the run's removed where the
// home had none; a copy cut short first removed ([heldPart]). One command
// group, its status the put-back's; nothing where none is held. What will
// not go back says which file on the error stream and fails, held for the
// next try. A RECORD A RUN LEFT LOST ([lostFile]) is never read ([homeLost]),
// what is held being kind; a shared hold's own are found again, so only its
// shared copy can be, and the clear then releases it without restore. A
// directory or fifo at the live path is removed, the held copy written there.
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
		"SHAREDBACK", sharedRelease(true), "CLEARRELEASE", `{ [ -z "${chl-}" ] || `+releaseClaimed()+`; }`,
		"SHAREDHELD", sharedHeld,
		"NONELOST", lostFile(none), "HELDLOST", lostFile(h),
		"HELD", q(held), "NONE", q(held+heldNone), "LIVE", live, "LINK", q(held+heldLink), "PART", q(held+heldPart),
		"TARGET", q(held+heldTarget), "TOKEN", q(held+heldToken),
	).Replace(`{ crh=HELD crn=NONE crl=LIVE crk=LINK crp=PART crt=TARGET cro=TOKEN crhl=; PARTGONE; ` +
		`if SHAREDHELD; then SHAREDBACK || { [ "$?" = 3 ] && crhl=1; }; ` +
		`elif [ -L "$crk" ]; then { LIVEFILE && rm -f "$crl" && mv -f "$crk" "$crl"; } 2> /dev/null || ` +
		`{ echo "crewlet: $crl was not put back from $crk" >&2; false; }; ` +
		`elif [ -e "$crk" ] || NONELOST; then crhl=1; ` +
		`elif [ -e "$crn" ]; then { LIVEFILE && { rm -f "$crl"; } 2> /dev/null && rm -f "$crn"; } || ` +
		`{ echo "crewlet: $crl was not put back" >&2; false; }; elif HELDLOST; then crhl=1; elif [ -e "$crh" ]; then ` +
		`{ { LIVEFILE && cat "$crh" > "$crl"; } 2> /dev/null && rm -f "$crh"; } || ` +
		`{ echo "crewlet: $crl was not put back from $crh" >&2; false; }; fi && ` +
		`{ [ -z "$crhl" ] || { CLEARRELEASE && SAYLOST; }; }; }`)
}

// releaseHomeHold is the shell releasing the hold of the home file live at
// held without restore: a set-aside keeps the held copy instead, so the
// shared hold's entry goes, its shared copy too where it was the last, and
// nothing is written over the file; the held copy is left where it is.
// Nothing where the hold is no shared one.
func releaseHomeHold(live, held string) string {
	q := shellword.Quote
	return "{ crh=" + q(held) + " crn=" + q(held+heldNone) + " crl=" + q(live) + " crt=" + q(held+heldTarget) +
		" cro=" + q(held+heldToken) + "; " + releaseClaimed() + "; }"
}

// sharedHeld is the shell test for a shared hold's record ([heldTarget],
// [heldToken]) standing beside "$crh", lost or not.
const sharedHeld = `{ [ -e "$crt" ] || [ -L "$crt" ] || [ -e "$cro" ] || [ -L "$cro" ]; }`

// releaseClaimed is the shell releasing, without restore, the shared hold of
// "$crl" held at "$crh", where one is held ([sharedHeld]).
func releaseClaimed() string {
	return `{ ! ` + sharedHeld + ` || ` + sharedRelease(false) + `; }`
}

// sharedRelease is the shell releasing the shared hold of "$crl" held at
// "$crh", under its lock ([heldShared]): the run's entry removed and,
// where no other holder's stands, the shared copy removed; with restore, the
// person's own first written over the file it leads to (or that file removed,
// the person having none) where the run was a holder. A shared copy that is
// no file a run's script wrote ([lostFile]) is never read: with restore the
// shell exits 3 for it, changing nothing, for the clear's release without
// restore. A record of the run's lost is found again ([homeTarget],
// [heldEntry]); its held copy is never read. A subshell, for the lock's trap;
// the records go last, so a release cut short runs again.
func sharedRelease(restore bool) string {
	failed, gone, lost, back := "$crt was not released", `"$cro" "$crt"`, "", ""
	if restore {
		failed, gone, lost = "$crl was not put back", `"$crh" "$crn" "$crk" "$cro" "$crt"`, `! { KLOST; } || exit 3; `
		back = `if [ -n "$m" ]; then { { TLIVEFILE && if [ -e "$kNONE" ]; then rm -f "$t"; ` +
			`elif [ -e "$k" ]; then cat "$k" > "$t"; fi; } 2> /dev/null; } || ` +
			`{ echo "crewlet: $crl was not put back from $k" >&2; exit 1; }; fi; `
	}
	return strings.NewReplacer("TLIVEFILE", liveFileOnly(`"$t"`), "KLOST", lostFile(`"$k"`)+" || "+
		lostFile(`"$k`+heldNone+`"`), "GONE", removeAny(`"$f"`), "LOCK", heldLock(failed), "NONE", heldNone,
		"PART", heldPart, "SHARED", heldShared, "TARGET", homeTarget(`"$crl"`), "ENTRY", heldEntry(`"$crh"`)).Replace(
		`( t=; if [ -f "$crt" ] && [ ! -L "$crt" ]; then t=$(cat "$crt") || t=; fi; [ -n "$t" ] || TARGET; ` +
			`o=; if [ -f "$cro" ] && [ ! -L "$cro" ]; then o=$(cat "$cro") || o=; fi; [ -n "$o" ] || ENTRY; ` +
			`if [ -n "$t" ]; then k=$tSHARED; LOCK; ` + lost + `b=; m=; ` +
			`for f in "$k.d"/*; do [ -e "$f" ] || continue; ` +
			`if [ -n "$o" ] && [ "$f" = "$k.d/$o" ]; then m=1; else b=1; fi; done; if [ -z "$b" ]; then ` + back +
			`for f in "$k" "$kNONE" "$kPART"; do GONE; done; fi; [ -z "$o" ] || rm -f "$k.d/$o"; ` +
			`[ -n "$b" ] || rmdir "$k.d" 2> /dev/null; fi; for f in ` + gone + `; do GONE; done )`)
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
