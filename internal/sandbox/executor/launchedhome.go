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

// underHold is the shell taking the shared hold's lock over the home's file live, held at held, where one stands ([heldLock]), with l
// naming live and k that hold; failed is what it says where the lock is not had. `hstays` answers whether it is still the run's, for the
// line before each write: a holder that stood still finds another's file behind it. WHERE THE FILE WAS SAVED OVER A LINK ON THE WAY AND
// ANOTHER RUN HOLDS IT THERE, hvn is that path and the launch goes by that hold: the path stays a file while it is held, and what a launch
// writes through it is for that hold's records to tell from a change.
func underHold(live, held, failed string) string {
	q := shellword.Quote
	return strings.NewReplacer("LIVE", q(live), "TARGET", q(held+heldTarget), "PLACE", q(held+heldPlace), "SHARED", heldShared, "LOCK", heldLock(failed), "FAILED", failed).Replace(
		`hln= hvn=; l=LIVE; hstays() { [ -z "$hln" ] || [ "$(cat "$k.lock" 2> /dev/null)" = "$hln" ] || ` +
			`{ echo "crewlet: the lock was broken from under the run: FAILED ($k.lock)" >&2; return 1; }; }; ` + heldByAny +
			`hvas() { [ "$1" != "$hvf" ] && [ -f "$1" ] && [ ! -L "$1" ] && hheld "$1" && hvn=$1; }; ` +
			`hvnear() { hvn=; [ -f PLACE ] || return 0; { IFS= read -r hvp; IFS= read -r hvq; IFS= read -r hvq; hvas "$hvp" || while IFS= read -r hvp && IFS= read -r hvq; do ! hvas "$hvp" || break; done; } < PLACE; }; ` +
			`hvlock() { k=$1SHARED; LOCK; }; ` +
			`if [ -f TARGET ] && [ ! -L TARGET ]; then hvf=$(cat TARGET) hvi=0; while :; do hvnear; hvo=$hvn; hvlock "${hvn:-$hvf}"; hvnear; [ "$hvn" != "$hvo" ] || break; hlfree; hvi=$((hvi+1)); [ "$hvi" -lt 5 ] || { echo "crewlet: FAILED: other runs kept taking hold of it" >&2; exit 1; }; done; fi`)
}
