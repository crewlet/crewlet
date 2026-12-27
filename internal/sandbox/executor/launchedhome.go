package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// LaunchedSettings is the home's settings file as this run's launch wrote it,
// or, with [heldNone] after it, that the launch left none there, which its
// script holds the file to before its harness reads it ([launchedStands]).
func (p Paths) LaunchedSettings() string { return p.WorkDir() + "/launched-settings" }

// launchedArtifacts is what [recordLaunched] leaves, for the harness's
// artifactFiles: a later run must not find it.
func launchedArtifacts(p Paths) []string {
	return []string{p.LaunchedSettings(), p.LaunchedSettings() + heldNone}
}

// recordLaunched records body as what the launch leaves at the home's settings
// file, nil for none ([Paths.LaunchedSettings]).
func recordLaunched(ctx context.Context, box sandbox.Sandbox, paths Paths, body []byte) error {
	at := paths.LaunchedSettings()
	if body == nil {
		at += heldNone
	}
	if err := box.WriteFile(ctx, at, body); err != nil {
		return fmt.Errorf("executor: recording the box home's settings as the launch wrote them: %w", err)
	}
	return nil
}

// launchedStands defines a run's script's `ownhome [STEP]`, which holds the home's
// settings file live, held at held, to what this run's launch wrote
// ([Paths.LaunchedSettings]) before the harness reads it: a second launch over one
// linked file writes its own there meanwhile. Where they differ the run's is written
// again, through the link, under the shared hold's lock where one stands ([heldLock]),
// or the script ends naming the file. STEP, a function of the script's that writes
// further into it, runs under that lock, asking for it (`hstays`, [underHold]) before
// each write, the record then what it left. A link where the launch left no file is
// another run's end's, so the script ends. A copy made
// here is its owner's alone, since THE FILE HOLDS THE RUN'S BRIDGE TOKEN. What a
// launch writes after the last look is not seen: no harness says when it has read it.
func launchedStands(live, held string, paths Paths) string {
	q := shellword.Quote
	return strings.NewReplacer("RECORD", q(paths.LaunchedSettings()), "NONE", q(paths.LaunchedSettings()+heldNone),
		"HELD", underHold(live, held, "$l was not looked at, so the run was not started"),
	).Replace(`ownhome() { ( HELD; ` +
		`if [ -e NONE ]; then [ ! -e "$l" ] || { [ ! -L "$l" ] && hstays && rm -f "$l"; }; ` +
		`else oha=$(od -An -v -tx1 RECORD) && { ohb=$(od -An -v -tx1 "$l" 2> /dev/null) && [ "$ohb" = "$oha" ] || { hstays && ( umask 077; cat < RECORD > "$l" ); }; }; fi || ` +
		`{ echo "crewlet: $l is no longer as this run's launch wrote it, and could not be written again, so the run was not started: launch it again" >&2; exit 1; }; ` +
		`[ -z "${1-}" ] || { "$1" && rm -f NONE && if [ -e "$l" ]; then ( umask 077; cat < "$l" > RECORD ); else : > NONE; fi; } ) || exit 1; }
`)
}

// underHold is the shell taking the shared hold's lock over the home's file live, held
// at held, where one stands ([heldLock]), with l naming live; failed is what it says
// where the lock is not had. `hstays` answers whether it is still the run's, for the
// line before each write: a holder that stood still finds another's file behind it.
func underHold(live, held, failed string) string {
	q := shellword.Quote
	return strings.NewReplacer("LIVE", q(live), "TARGET", q(held+heldTarget), "SHARED", heldShared, "LOCK", heldLock(failed), "FAILED", failed).Replace(
		`hln=; l=LIVE; hstays() { [ -z "$hln" ] || [ "$(cat "$k.lock" 2> /dev/null)" = "$hln" ] || ` +
			`{ echo "crewlet: the lock was broken from under the run: FAILED ($k.lock)" >&2; return 1; }; }; if [ -f TARGET ] && [ ! -L TARGET ]; then k=$(cat TARGET)SHARED; LOCK; fi`)
}
