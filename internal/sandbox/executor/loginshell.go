package executor

import (
	"context"
	"fmt"
	"strings"
	"syscall"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// loginShellEnded says what to do about box's login shell not saying, as res, that the
// script it was started for began: which profile ends it or loses its output, asked of
// the box by reading the machine's alone. Both are named where the box does not answer that.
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
	return fmt.Sprintf("the box's login shell ended, or what it prints was lost, in %s (exit %d%s), so no harness "+
		"can start there: that file exits, does not parse, sources a file that is missing, closes its output or sends "+
		"it elsewhere, or prints more than a command's output holds. A setup step, the image or an earlier run may "+
		"have written it; correct it there", at, res.ExitCode, why)
}

// heard is err or, where res, of a question put to box through [shellword.Login], says that
// its shell never began it, why: [sandbox.ErrUnheard] either way. THE SHELL'S OWN WORD
// DECIDES ([shellword.LoginSaid]), never the exit: a container's runtime that takes no exec
// (no daemon, a container paused or stopped) exits as a command does. A question killed at
// its bound counts as heard without the word too: what the shell printed is kept past the
// kill, but a profile may have lost it, and the harness may then have been at it.
func heard(ctx context.Context, box sandbox.Sandbox, paths Paths, res sandbox.ExecResult, err error) error {
	if err != nil {
		return fmt.Errorf("%w: %w", sandbox.ErrUnheard, err)
	}
	if _, ready := shellword.LoginSaid(res.Stdout); ready || res.ExitCode == 124 || res.ExitCode == 128+int(syscall.SIGKILL) {
		return nil
	}
	opts := sandbox.ExecOptions{TimeoutSec: sandbox.ControlTimeout.Seconds()}
	if plain, plainErr := box.Exec(ctx, "echo "+shellword.LoginReady, opts); plainErr == nil && strings.TrimSpace(plain.Stdout) == shellword.LoginReady {
		again, againErr := box.Exec(ctx, shellword.Login(":"), opts)
		if _, ready := shellword.LoginSaid(again.Stdout); againErr == nil && !ready {
			return fmt.Errorf("%w: %s", sandbox.ErrUnheard, loginShellEnded(ctx, box, paths, res, opts))
		}
	}
	return sandbox.Because(sandbox.WhyProviderUnavailable, fmt.Errorf("%w: the box ran no command (exit %d: %s)",
		sandbox.ErrUnheard, res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit)))
}
