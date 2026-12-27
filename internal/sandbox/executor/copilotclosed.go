package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotLock ends the name of the lock Copilot saves its settings under, beside the file its
// path leads to (measured with a linked settings.json). Copilot never removes it.
const copilotLock = ".lock"

// copilotShut answers the directory of the home's settings.json, through its links, where the
// file can be written and that directory takes no new file, "" for any other, and whether an
// earlier run's [copilotLock] stands there. WITH THAT LOCK COPILOT SAVES IN PLACE: whole runs on
// 1.0.129 wrote `--experimental` into the file so, and nothing without the lock or into a file
// closed to writes. The hold is then a copy of each run's own ([holdHomeAt]), so of two runs the
// second takes the first one's text for the person's.
func copilotShut(ctx context.Context, box sandbox.Sandbox, paths Paths) (dir string, locked bool, err error) {
	res, err := box.Exec(ctx, `l=`+shellword.Quote(paths.CopilotSettings())+`; [ -f "$l" ] && [ -w "$l" ] || exit 0; `+
		`t=$(readlink -f -- "$l") && [ -n "$t" ] || exit 1; d=${t%/*}; [ ! -w "${d:-/}" ] || exit 0; `+
		`hhas() { [ -e "$1" ] || [ -L "$1" ]; }; if hhas "$t`+copilotLock+`"; then printf 'locked '; else printf 'free '; fi; printf '%s\n' "${d:-/}"`,
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, heldDetailLimit))
	}
	if err != nil {
		return "", false, fmt.Errorf("executor: looking whether the directory of %s takes new files: %w", paths.CopilotSettings(), err)
	}
	how, dir, _ := strings.Cut(strings.TrimSuffix(res.Stdout, "\n"), " ")
	return dir, how == "locked", nil
}

// copilotShutRefused refuses a run that would change the home's settings.json in dir
// ([copilotShut]).
func copilotShutRefused(paths Paths, dir string) error {
	return fmt.Errorf("executor: a Copilot run changes %s while it lasts, and the file cannot be kept safe meanwhile: "+
		"its directory %s takes no new file. Let that directory take new files", paths.CopilotSettings(), dir)
}
