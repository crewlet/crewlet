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

// launchedStands defines a run's script's `ownhome [STEP]`, which holds the
// home's settings file live, held at held, to what this run's launch wrote
// ([Paths.LaunchedSettings]) before the harness reads it: a second launch over
// the same linked file writes its own there while this script is still on its
// way to its harness. Where the two differ the run's own is written again,
// through the link, under the shared hold's lock where one stands
// ([heldLock]), and the script ends naming the file where it cannot be. STEP,
// a function of the script's own that writes further into the file, runs under
// the same lock, the record then what it left.
//
// THE FILE HOLDS THE RUN'S BRIDGE TOKEN, so a copy of it made here is its
// owner's alone, as the launch's own writes are (hostbox.FileMode).
//
// What a launch writes between the last look and the harness's own read of the
// file is not seen: no harness says when it has read it.
func launchedStands(live, held string, paths Paths) string {
	q := shellword.Quote
	return strings.NewReplacer("LIVE", q(live), "RECORD", q(paths.LaunchedSettings()), "NONE", q(paths.LaunchedSettings()+heldNone),
		"TARGET", q(held+heldTarget), "SHARED", heldShared, "LOCK", heldLock("$l was not looked at, so the run was not started"),
	).Replace(`ownhome() { ( l=LIVE; if [ -f TARGET ] && [ ! -L TARGET ]; then k=$(cat TARGET)SHARED; LOCK; fi; ` +
		`if [ -e NONE ]; then [ ! -e "$l" ] || rm -f "$l"; ` +
		`else oha=$(od -An -v -tx1 RECORD) && { ohb=$(od -An -v -tx1 "$l" 2> /dev/null) && [ "$ohb" = "$oha" ] || ( umask 077; cat RECORD > "$l" ); }; fi || ` +
		`{ echo "crewlet: $l is no longer as this run's launch wrote it, and could not be written again, so the run was not started: launch it again" >&2; exit 1; }; ` +
		`[ -z "${1-}" ] || { "$1" && rm -f NONE && if [ -e "$l" ]; then ( umask 077; cat "$l" > RECORD ); else : > NONE; fi; } ) || exit 1; }
`)
}
