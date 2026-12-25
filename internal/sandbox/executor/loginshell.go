package executor

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// loginShellEnded says what to do about box's login shell ending, as res, before the
// script it was started for began: which profile ends it, asked of the box by
// reading the machine's alone. Both are named where the box does not answer that.
func loginShellEnded(ctx context.Context, box sandbox.Sandbox, paths Paths, res sandbox.ExecResult,
	opts sandbox.ExecOptions) string {

	const machine = "/etc/profile"
	home := paths.Home + "/.profile"
	at := machine + " or " + home
	alone, err := box.Exec(ctx, "sh -c "+shellword.Quote("if [ -r "+machine+" ]; then . "+machine+"; fi\n"+
		`printf '\n%s\n' `+shellword.LoginReady), opts)
	if err == nil {
		at = machine
		if _, ready := shellword.LoginSaid(alone.Stdout); ready {
			at = home
		}
	}
	why := ""
	if said := firstLine(res.Stderr, transcriptDetailLimit); said != "" {
		why = ": " + said
	}
	return fmt.Sprintf("the box's login shell ended in %s (exit %d%s), so no harness can start there: that file "+
		"exits, does not parse, or sources a file that is missing. A setup step, the image or an earlier run may have "+
		"written it; correct it there", at, res.ExitCode, why)
}
