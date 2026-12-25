package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// loginShellReady is the line [inLoginShell] prints between what the login
// profile printed and what its script does.
const loginShellReady = "crewlet-login-shell-ready"

// inLoginShell is the command running script in a login shell, as a harness starts,
// after [loginShellReady] on a line of its own: a profile may print too, with or
// without a line end. [loginShellSaid] reads what the script printed.
func inLoginShell(script string) string {
	return "sh -lc " + shellword.Quote(`printf '\n%s\n' `+loginShellReady+"\n"+script)
}

// loginShellSaid is what [inLoginShell]'s script printed, of the shell's whole
// output, and false where the shell ended before the script began. A profile's
// EXIT trap may print after it.
func loginShellSaid(out string) (string, bool) {
	_, said, ready := strings.Cut(out, "\n"+loginShellReady+"\n")
	return said, ready
}

// loginShellEnded says what to do about box's login shell ending, as res, before the
// script it was started for began: which profile ends it, asked of the box by
// reading the machine's alone. Both are named where the box does not answer that.
func loginShellEnded(ctx context.Context, box sandbox.Sandbox, paths Paths, res sandbox.ExecResult,
	opts sandbox.ExecOptions) string {

	const machine = "/etc/profile"
	home := paths.Home + "/.profile"
	at := machine + " or " + home
	alone, err := box.Exec(ctx, "sh -c "+shellword.Quote("if [ -r "+machine+" ]; then . "+machine+"; fi\n"+
		`printf '\n%s\n' `+loginShellReady), opts)
	if err == nil {
		at = machine
		if _, ready := loginShellSaid(alone.Stdout); ready {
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
