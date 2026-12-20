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

// holdHomeShell is the shell holding live, a file of the home's, at held before
// a run writes its own in its place, printing `h` and the home's text, or `n`
// where the home has none: a whole copy where it has the file ([heldPart]),
// the link itself ([heldLink]) where a link leading nowhere stands there, the
// marker held+[heldNone] where it has none. Where one is held already, an
// earlier run's script ended before it put the home's back, so what is held
// is the home's own and the live file an earlier run's.
func holdHomeShell(live, held string) string {
	q := shellword.Quote
	h, none, l, link, part := q(held), q(held+heldNone), q(live), q(held+heldLink), q(held+heldPart)
	return fmt.Sprintf(`set -e; if [ -e %[1]s ]; then printf h; cat %[1]s; elif [ -e %[2]s ] || [ -L %[4]s ]; then printf n; `+
		`elif [ -e %[3]s ]; then cp %[3]s %[5]s; mv -f %[5]s %[1]s; printf h; cat %[1]s; `+
		`elif [ -L %[3]s ]; then mv -f %[3]s %[4]s; printf n; else : > %[2]s; printf n; fi`, h, none, l, link, part)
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
// stopped, by its script's end or the next run's clear ([homeKeeper]): the
// held copy written over the run's, through a link as the home keeps it, the
// held link moved back over it ([heldLink]), or the run's removed where the
// home had none, a cut-short copy ([heldPart]) removed first. One command
// group, so its status is the put-back's wherever it is chained; nothing
// where none is held. What will not go back says which file on the error
// stream and fails, leaving it held for the next try. A RECORD A RUN LEFT
// LOST ([lostFile]) is never read ([homeLost]), what is held being kind; a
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
	// The longer tokens first: a replacer tries its pairs in order.
	return strings.NewReplacer(
		"PARTGONE", removeAny(part), "LIVEFILE", liveFileOnly(l), "SAYLOST", homeLost(h+" "+none+" "+link, kind, l),
		"NONELOST", lostFile(none), "HELDLOST", lostFile(h),
		"HELD", q(held), "NONE", q(held+heldNone), "LIVE", live, "LINK", q(held+heldLink), "PART", q(held+heldPart),
	).Replace(`{ crh=HELD crn=NONE crl=LIVE crk=LINK crp=PART crhl=; PARTGONE; ` +
		`if [ -L "$crk" ]; then { LIVEFILE && rm -f "$crl" && mv -f "$crk" "$crl"; } 2> /dev/null || ` +
		`{ echo "crewlet: $crl was not put back from $crk" >&2; false; }; ` +
		`elif [ -e "$crk" ] || NONELOST; then crhl=1; ` +
		`elif [ -e "$crn" ]; then { LIVEFILE && { rm -f "$crl"; } 2> /dev/null && rm -f "$crn"; } || ` +
		`{ echo "crewlet: $crl was not put back" >&2; false; }; elif HELDLOST; then crhl=1; elif [ -e "$crh" ]; then ` +
		`{ { LIVEFILE && cat "$crh" > "$crl"; } 2> /dev/null && rm -f "$crh"; } || ` +
		`{ echo "crewlet: $crl was not put back from $crh" >&2; false; }; fi && { [ -z "$crhl" ] || SAYLOST; }; }`)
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
