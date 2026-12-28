package executor

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// refuseHome implements [homeRefuser]: a run starts over any `.claude` the box can
// follow, and over one that really lies outside the box's home ([homeSides]) only
// from [claudeSignInFloor] on ([claudeHome]). A RELEASE THAT CANNOT BE READ IS NO
// REASON, as at every other gate ([releaseAtLeast]): one that is too old after all
// ends as not signed in, and the run says why ([claudeHomeEnded]). Asking leaves
// nothing in either directory (measured on 2.1.143, 2.1.144, 2.1.330 and 2.1.355).
func (ClaudeCode) refuseHome(ctx context.Context, box sandbox.Sandbox, paths Paths) error {
	dir := paths.ClaudeConfigDir()
	sides, err := homeSides(ctx, box, paths.Home, map[string]string{dir: dir})
	if err != nil {
		return err
	}
	switch sides[dir] {
	case homeOutside:
		release, _, unread := releaseIn(ctx, box, ClaudeCode{}, ClaudeCode{})
		if unread == nil && !releaseAtLeast(release, claudeSignInFloor) {
			return fmt.Errorf("executor: %s leads out of the box's home, and this box runs Claude Code %s, older than %s, "+
				"the oldest that runs over such a directory: update Claude Code in the box, or make %s a directory in the home",
				dir, release, claudeSignInFloor, dir)
		}
		return nil
	case homeUnknown:
		return fmt.Errorf("executor: %s is a link the box cannot follow to a directory: point it at one in the box's "+
			"home, or remove it", dir)
	default:
		return nil
	}
}
