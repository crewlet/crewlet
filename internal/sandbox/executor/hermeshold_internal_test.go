package executor

import (
	"os"
	"os/exec"
	"slices"
	"testing"
)

// A LINE OF A TURN OF HERMES'S OWN IS ADDED ONCE, though the script is told to
// end as it adds it, under every sh a box may have: what it adds as the run ends
// goes on from there.
//
// Mutation: add the lines and count them in the script itself, whose trap then
// runs between the two.
func TestALineOfATurnOfHermessOwnIsAddedOnce(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			paths := Paths{Home: t.TempDir()}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			const lines = "one\ntwo\n"
			if err := os.WriteFile(paths.HermesOwn(), []byte(lines), 0o600); err != nil {
				t.Fatal(err)
			}
			// TOLD AS THE LINES ARE OUT, before anything else can run.
			script := hermesTurnOrder(paths) + `sed() { command sed "$@"; kill -s TERM "$$"; }
trap 'trap "" TERM; owned; echo ended; exit 0' TERM
owned; echo untold`
			out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).Output() //nolint:gosec // the script under test
			if err != nil || string(out) != lines+"ended\n" {
				t.Errorf("it adds %q (%v), want each line once and the end's word", out, err)
			}
		})
	}
}
