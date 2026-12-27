package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A BOX USED AGAIN HOLDS IN THE FOLDER THAT IS THE LAUNCH'S OWN what this launch
// gives and nothing else, for the box's user alone: a file replaced since, one new
// since, none of what an earlier launch or a person's step put there, and nothing
// beside it touched. In every cell. Mutation: leave out the clearing, or the writing.
func TestABoxUsedAgainHoldsWhatItsLaunchGivesInItsOwnFolder(t *testing.T) {
	t.Parallel()
	const same, odd, gone, beside = ".own/apps/desk/a.json", ".own/apps/desk/it's *.json", ".own/apps/old/key", ".own/token"
	direct := mustCreate(t, newDirect(t), Spec{})
	container, mounted := NewContainerBoxOnHost(t, t.TempDir())
	for name, in := range map[string]struct {
		box  Sandbox
		home string
	}{"direct": {direct, direct.Home()}, "container": {container, mounted}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hold := func(want map[string]string) {
				t.Helper()
				for _, p := range []string{same, odd, gone, beside} {
					on := filepath.Join(in.home, p)
					got, err := os.ReadFile(on)
					if err != nil && !errors.Is(err, fs.ErrNotExist) {
						t.Fatal(err)
					}
					if content, there := want[p]; there != (err == nil) || string(got) != content {
						t.Errorf("%s holds %q (%v), want %q, there %v", p, got, err, content, there)
					}
					if info, err := os.Stat(on); err == nil && info.Mode().Perm() != 0o600 {
						t.Errorf("%s is %v, want it the box's user's alone", p, info.Mode())
					}
				}
			}
			for _, p := range []string{same, gone, beside} {
				if err := ReplaceHomeFile(t.Context(), in.box, p, []byte("old")); err != nil {
					t.Fatal(err)
				}
			}
			setup := []SetupStep{{Name: "a person's", Files: map[string]string{gone: "theirs"}},
				{Name: "the launch's", Credentials: true, Files: map[string]string{same: "new", "~/" + odd: "new", beside: "new"}}}
			if err := renewOwnFolder(t.Context(), in.box, ".own/apps", setup); err != nil {
				t.Fatal(err)
			}
			hold(map[string]string{same: "new", odd: "new", beside: "old"})

			if err := clearOwnFolder(t.Context(), in.box, ".own/apps"); err != nil {
				t.Fatal(err)
			}
			hold(map[string]string{beside: "old"})
			if err := clearOwnFolder(t.Context(), in.box, ".never/made"); err != nil {
				t.Errorf("a box without the folder is refused: %v", err)
			}
		})
	}
}

// A PASTED CREDENTIAL REPLACED BETWEEN TWO JOBS OF ONE TURN is the new one in both
// places the second job reads it: its environment, and the file in the box the first
// left, where no setup runs again. The folder is cleared before it is written.
// Mutation: leave the file as the first job's setup wrote it.
func TestAReplacedCredentialIsNewInTheVariableAndTheFile(t *testing.T) {
	t.Parallel()
	const folder, file = ".own/apps", ".own/apps/desk/config.json"
	given := func(token string) func(context.Context) (Given, error) {
		return gives(Given{OwnFolder: folder, Secrets: []string{token}, Env: map[string]string{"DESK_TOKEN": token},
			Setup: []SetupStep{{Name: "apps", Credentials: true, Files: map[string]string{file: token}}}})
	}
	inBubble(t, func(t *testing.T) {
		rig, _, _ := keepingRigWith(t, func(*CoordinatorOptions) {})
		first := launchReq("t1")
		first.Given = given("pasted-first")
		launched, err := rig.coordinator.Launch(t.Context(), rig.manager, first)
		if err != nil {
			t.Fatal(err)
		}
		rig.suspend("t1")
		box := rig.provider.Box(launched.SandboxID)
		var did []string
		var relaunch LaunchResult
		rig.resumer.during = func(ctx context.Context, r PendingRun) {
			box.ExecFunc = func(_ context.Context, script string, _ ExecOptions) (ExecResult, error) {
				if strings.Contains(script, folder) {
					did = append(did, "cleared")
				}
				return ExecResult{}, nil
			}
			box.WriteErr = func(p string) error {
				if strings.HasSuffix(p, file) {
					did = append(did, "written")
				}
				return nil
			}
			req := launchReq(r.TurnID)
			req.Given = given("pasted-second")
			relaunch, err = rig.coordinator.Launch(ctx, rig.manager, req)
			box.ExecFunc, box.WriteErr = nil, nil
		}
		rig.runner.Finish(Result{Success: true, Text: "first pass"})
		payload, ev := rig.completion("t1")
		if done := rig.coordinator.OnCompleted(t.Context(), payload, ev); done != nil {
			t.Fatalf("OnCompleted: %v", done)
		}
		rig.awaitKeeps()
		if err != nil || !relaunch.Reused || relaunch.SandboxID != launched.SandboxID {
			t.Fatalf("relaunch = %+v (%v), want it continued in the turn's box", relaunch, err)
		}
		if !slices.Equal(did, []string{"cleared", "written"}) {
			t.Errorf("the folder was %v, want it cleared and then written", did)
		}
		if got, err := box.ReadFile(t.Context(), file); err != nil || string(got) != "pasted-second" {
			t.Errorf("the second job's file holds %q (%v)", got, err)
		}
		started := rig.runner.Started()
		if got := started[len(started)-1].Env["DESK_TOKEN"]; len(started) != 2 || got != "pasted-second" {
			t.Errorf("job %d has DESK_TOKEN %q", len(started), got)
		}
	})
}

// A LINK IN THE FOLDER'S PLACE GOES, and what it leads to stays: a run can make
// one, and the engine clears nothing it did not write. Mutation: follow it.
func TestALinkInTheOwnFoldersPlaceIsNotFollowed(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	elsewhere := t.TempDir()
	theirs := filepath.Join(elsewhere, "theirs")
	if err := os.WriteFile(theirs, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(box.Home(), "apps")
	if err := os.MkdirAll(box.Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	if err := clearOwnFolder(t.Context(), box, "apps"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("what the link led to is gone: %v", err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link is still there: %v", err)
	}
}
