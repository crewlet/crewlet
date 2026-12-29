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
