package executor

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// refuseHome implements [homeRefuser]: a run starts only where the home's
// `.claude` really lies in the box's home ([homeSides]), a link that stays in it
// or a volume mounted there included.
func (ClaudeCode) refuseHome(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	dir := paths.ClaudeConfigDir()
	sides, err := homeSides(ctx, box, paths.Home, map[string]string{dir: dir})
	if err != nil {
		return err
	}
	switch sides[dir] {
	case homeOutside:
		return fmt.Errorf("executor: %s leads out of the box's home, which is not supported yet for Claude Code: "+
			"make it a directory in the home, whose settings.json, CLAUDE.md and skills directory may still be links "+
			"that lead out", dir)
	case homeUnknown:
		return fmt.Errorf("executor: %s is a link the box cannot follow to a directory: point it at one in the box's "+
			"home, or remove it", dir)
	default:
		return nil
	}
}
