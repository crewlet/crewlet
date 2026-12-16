//go:build unix

package executor

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHETHER ONE PATH IS UNDER ANOTHER BY NO LINK IS ANSWERED FOR ANY TWO, one that
// is not under it at all among them, so no caller's script can wait on it.
//
// Mutation: climb from a path that is not under the other, or pass a link on
// the way, and a row goes red.
func TestAPathIsUnderAnotherByNoLinkOrItIsNot(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the script's own check", "install a POSIX shell")
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/top/a/b", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"/top/a", dir+"/top/link"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, under string
		want        bool
	}{
		{"itself", dir + "/top", true},
		{"below it", dir + "/top/a/b", true},
		{"by a link", dir + "/top/link/b", false},
		{"a link", dir + "/top/link", false},
		{"beside it", dir + "/other/a", false},
		{"a longer name", dir + "/topmost/a", false},
		{"above it", dir, false},
		{"relative", "top/a", false},
		{"nothing", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			err := exec.CommandContext(ctx, sh, "-c", unreadRecordShell+"crunder "+shellword.Quote(dir+"/top")+" "+
				shellword.Quote(c.under)).Run()
			if ctx.Err() != nil {
				t.Fatal("the check never ended")
			}
			if got := err == nil; got != c.want {
				t.Errorf("under it: %v (%v), want %v", got, err, c.want)
			}
		})
	}
}
