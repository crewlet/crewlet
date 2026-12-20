package executor

import (
	"context"
	"crypto/rand"
	"fmt"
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
// put back by the next ([putBackHomeAt]).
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

// heldLock is the shell taking the lock of the shared hold "$k" names
// ([heldShared]), an exclusive create, and releasing it as its subshell ends.
func heldLock() string {
	return fmt.Sprintf(`hlc=0; until ( set -C; : > "$k.lock" ) 2> /dev/null; do hlc=$((hlc+1)); `+
		`[ "$hlc" != %d ] || rm -f "$k.lock"; [ "$hlc" -lt %d ] || { echo "crewlet: $k.lock stayed taken" >&2; exit 1; }; `+
		`sleep %s; done; trap 'rm -f "$k.lock"' EXIT; trap 'exit 1' HUP INT TERM`,
		heldLockBreak, heldLockGiveUp, heldLockPoll)
}

// holdHomeAt is the shell holding the home file the shell word live names at
// held before a run writes in its place, a subshell failing where it cannot.
// Where held is held already (an earlier run's script ended before it put the
// home's back), nothing. A link leading nowhere is moved aside whole
// ([heldLink]). Otherwise the file live leads to, in a directory that takes a
// new file, is held SHARED ([heldShared]): under the lock, the first holder
// copies the person's own (or marks there is none) and every holder adds its
// entry and copies that, never the file as another run left it. One in a
// directory that takes none, or none in a directory there is not, is held as
// a copy of the run's own ([heldPart], [heldNone]); no run writes there.
func holdHomeAt(live, held string) string {
	q := shellword.Quote
	return fmt.Sprintf(`( l=%s; h=%s; [ ! -e "$h" ] && [ ! -e "$h%s" ] && [ ! -L "$h%s" ] || exit 0; `+
		`mkdir -p "$(dirname "$h")" || exit 1; `+
		`if [ -L "$l" ] && [ ! -e "$l" ]; then mv -f "$l" "$h%[4]s"; exit; fi; t=; `+
		`if [ -L "$l" ]; then t=$(readlink -f -- "$l") || exit 1; `+
		`else d=$(dirname "$l"); if [ -d "$d" ]; then t=$(cd -P "$d" && pwd -P)/$(basename "$l") || exit 1; fi; fi; `+
		`if [ -z "$t" ] || [ ! -w "$(dirname "$t")" ]; then `+
		`if [ -e "$l" ]; then cp "$l" "$h%[5]s" && mv -f "$h%[5]s" "$h"; else : > "$h%[3]s"; fi; exit; fi; `+
		`k=$t%[6]s; o=; [ ! -f "$h%[7]s" ] || o=$(cat "$h%[7]s"); `+
		`[ -n "$o" ] || o=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n'); [ -n "$o" ] || exit 1; %[9]s; `+
		`printf '%%s' "$t" > "$h%[8]s" && printf '%%s' "$o" > "$h%[7]s" && `+
		`{ [ -e "$k" ] || [ -e "$k%[3]s" ] || if [ -e "$t" ]; then cp "$t" "$k%[5]s" && mv -f "$k%[5]s" "$k"; `+
		`else : > "$k%[3]s"; fi; } && mkdir -p "$k.d" && : > "$k.d/$o" && `+
		`if [ -e "$k" ]; then cp "$k" "$h%[5]s" && mv -f "$h%[5]s" "$h"; else : > "$h%[3]s"; fi )`,
		live, q(held), heldNone, heldLink, heldPart, heldShared, heldToken, heldTarget, heldLock())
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
// stopped, by its script's end or the next run's clear ([homeKeeper]): a held
// link moved back over the run's file ([heldLink]); a shared hold's entry
// removed, and where it was the last, the person's own written over the file
// it leads to, or the run's removed where there was none ([heldShared]); a
// copy of the run's own written over the run's, through a link as the home
// keeps it, or the run's removed where the home had none; a copy cut short
// first removed ([heldPart]). One command group, so its status is the
// put-back's wherever it is chained. Nothing where none is held, so it runs
// any number of times; what will not go back says which file on the error
// stream and fails, leaving it held for the next try.
func putBackHome(live, held string) string { return putBackHomeAt(shellword.Quote(live), held) }

// putBackHomeAt is [putBackHome] for the live file the shell word live names,
// which may be a variable's expansion.
func putBackHomeAt(live, held string) string {
	return fmt.Sprintf(`{ ( l=%s; h=%s; rm -f "$h%s"; if [ -L "$h%s" ]; then `+
		`{ rm -f "$l" && mv -f "$h%[4]s" "$l"; } 2> /dev/null || `+
		`{ echo "crewlet: $l was not put back from $h%[4]s" >&2; exit 1; }; `+
		`elif [ -f "$h%[5]s" ]; then t=$(cat "$h%[5]s") || exit 1; o=; [ ! -f "$h%[6]s" ] || o=$(cat "$h%[6]s"); `+
		`if [ -n "$o" ]; then k=$t%[7]s; %[9]s; b=; for f in "$k.d"/*; do `+
		`[ ! -e "$f" ] || [ "$f" = "$k.d/$o" ] || { b=1; break; }; done; `+
		`if [ -z "$b" ]; then { { if [ -e "$k%[8]s" ]; then rm -f "$t"; elif [ -e "$k" ]; then cat "$k" > "$t"; fi; } `+
		`2> /dev/null && rm -f "$k" "$k%[8]s" "$k%[3]s"; } || { echo "crewlet: $l was not put back from $k" >&2; exit 1; }; fi; `+
		`rm -f "$k.d/$o"; [ -n "$b" ] || rmdir "$k.d" 2> /dev/null; fi; rm -f "$h" "$h%[8]s" "$h%[6]s" "$h%[5]s"; `+
		`elif [ -e "$h%[8]s" ]; then { { rm -f "$l"; } 2> /dev/null && rm -f "$h%[8]s"; } || `+
		`{ echo "crewlet: $l was not put back" >&2; exit 1; }; elif [ -e "$h" ]; then `+
		`{ { cat "$h" > "$l"; } 2> /dev/null && rm -f "$h"; } || `+
		`{ echo "crewlet: $l was not put back from $h" >&2; exit 1; }; fi ); }`,
		live, shellword.Quote(held), heldPart, heldLink, heldTarget, heldToken, heldShared, heldNone, heldLock())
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

// homeStagingName is where [writeHome] stages a write through a link to
// target: beside it, so the move over it is a rename, under a name no other
// run's write shares, since two runs' links may lead to one file.
func homeStagingName(target string) string { return target + ".crewlet-part." + rand.Text() }

// writeHome writes body over live, a file of the home's, as the home keeps
// it, whole or not at all: where live is a link, over the file it leads to,
// staged beside that file and moved over it by the box's own shell (the box
// writes no file through a link from outside it), the link kept; otherwise as
// a file ([sandbox.Sandbox.WriteFile] stages and renames too). A link leading
// nowhere is refused naming it: written through, it would create the file it
// names, wherever that is.
func writeHome(ctx context.Context, box sandbox.Sandbox, paths Paths, live string, body []byte) error {
	q := shellword.Quote
	res, err := box.Exec(ctx, "if [ -L "+q(live)+" ]; then if [ -e "+q(live)+" ]; then echo link; readlink -f -- "+
		q(live)+"; else echo nowhere; fi; fi", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return fmt.Errorf("executor: looking at %s: %w", live, err)
	}
	kind, target, _ := strings.Cut(strings.TrimSpace(res.Stdout), "\n")
	switch {
	case kind == "":
		return box.WriteFile(ctx, live, body)
	case kind != "link" || target == "":
		return fmt.Errorf("executor: %s is a symbolic link leading nowhere, through which the run would create the "+
			"file it names: point the link at its file, or remove it", live)
	}
	staged, next := paths.WorkDir()+"/home-staged", homeStagingName(target)
	if err = box.WriteFile(ctx, staged, body); err != nil {
		return err
	}
	return execOK(ctx, box, "if cp "+q(staged)+" "+q(next)+" && mv -f "+q(next)+" "+q(target)+"; then rm -f "+
		q(staged)+"; else rm -f "+q(next)+" "+q(staged)+"; false; fi", "writing "+live+" through its link to "+target)
}
