package sandbox

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// clearOwnFolder removes from a box that is used again every file of the folder
// that holds nothing but what a launch writes there ([Given.OwnFolder]), relative
// to the box's home. What an earlier launch wrote for an app the agent no longer
// has would else stay for its tools to find.
//
// A LINK IN THE FOLDER'S PLACE IS REMOVED AND NEVER FOLLOWED: the run could have
// made it, and what it leads to is not the engine's.
func clearOwnFolder(ctx context.Context, box Sandbox, folder string) error {
	if folder == "" {
		return nil
	}
	at := shellword.Quote(strings.TrimSuffix(box.Home(), "/") + "/" + folder)
	script := `d=` + at + `; if [ -L "$d" ]; then exec rm -f -- "$d"; fi; [ -d "$d" ] || exit 0; exec rm -rf -- "$d"`
	result, err := box.Exec(ctx, script, ExecOptions{TimeoutSec: DefaultSetupTimeout.Seconds()})
	switch {
	case err != nil:
		return fmt.Errorf("%w: clearing %s: %w", errNotEmptied, folder, err)
	case result.ExitCode != 0:
		return fmt.Errorf("%w: clearing %s: exit %d: %s", errNotEmptied, folder, result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	return nil
}

// renewOwnFolder has folder hold what setup writes there and nothing else, in the
// box a turn's earlier job left: no setup runs in it again, so a credential
// replaced since would be new in the job's environment and old in its file.
func renewOwnFolder(ctx context.Context, box Sandbox, folder string, setup []SetupStep) error {
	if folder == "" {
		return nil
	}
	if err := clearOwnFolder(ctx, box, folder); err != nil {
		return err
	}
	credentials, _ := splitCredentials(setup)
	var steps []SetupStep
	for _, step := range credentials {
		files := map[string]string{}
		for p, content := range step.Files {
			if strings.HasPrefix(homeRel(p), folder+"/") {
				files[p] = content
			}
		}
		if len(files) > 0 {
			steps = append(steps, SetupStep{Name: step.Name, Files: files, Credentials: true})
		}
	}
	return ApplySetup(ctx, box, steps, nil)
}
