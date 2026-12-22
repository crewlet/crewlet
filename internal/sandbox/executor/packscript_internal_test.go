package executor

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// longHomeBox is a box whose home is home.
type longHomeBox struct {
	*sandbox.FakeSandbox
	home string
}

func (b longHomeBox) Home() string { return b.home }

// scriptCutBox is a box whose write of a pack's script is cut short.
type scriptCutBox struct{ longHomeBox }

func (b scriptCutBox) WriteFile(ctx context.Context, path string, content []byte) error {
	if !strings.HasSuffix(path, ".sh") {
		return b.longHomeBox.WriteFile(ctx, path, content)
	}
	return errors.Join(errors.New("cut short"), b.longHomeBox.WriteFile(ctx, path, content[:1]))
}

// removesScript is whether e removes a pack's script.
func removesScript(e sandbox.FakeExec) bool {
	return strings.HasPrefix(e.Command, "rm -rf ") && strings.HasSuffix(e.Command, ".sh'")
}

// packScripts is every pack's script the fake holds under b's home, which no fake runs.
func packScripts(b sandbox.Sandbox, fake *sandbox.FakeSandbox) []string {
	return slices.DeleteFunc(fake.Files(), func(f string) bool {
		return !strings.HasPrefix(f, PathsFor(b).WorkDir()+"/session-") || !strings.HasSuffix(f, ".sh")
	})
}

// packedBy is the one script the fake's box was handed to pack its session by.
func packedBy(t *testing.T, b *sandbox.FakeSandbox) string {
	t.Helper()
	scripts := packScripts(b, b)
	if len(scripts) != 1 {
		t.Fatalf("the box holds the pack scripts %q, want one", scripts)
	}
	script, err := b.ReadFile(t.Context(), scripts[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}

// NO PACK OR SAVE IS AN ARGUMENT: the box's login shell sources each one's script from
// a file beside its staging directory, which the script removes first, so none meets
// the one argument Linux takes (MAX_ARG_STRLEN, 128 KiB). Under a home of 3,800 bytes
// every harness's but Kimi Code's passes it, Qwen Code's at 630 KB.
//
// Mutations, each red: hand the shell the script itself; leave the file behind,
// where the box could not be asked to run it, or where its write was cut short.
func TestNoPackOrSaveIsAnArgument(t *testing.T) {
	t.Parallel()
	const id = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b"
	releases := map[string]string{ClaudeCodeName: claudeCarriedWriterFloor, OpenCodeName: openCodeRelease(), CodexName: codexCarryRelease}
	home, packed := "/"+strings.Repeat("h", 3799), 0
	for _, h := range Registered() {
		runner := New(h)
		packs := map[string]func(sandbox.Sandbox) error{}
		if _, ok := h.(carrier); ok {
			for name, working := range map[string]bool{"a pack": false, "a pack beside a working harness": true} {
				packs[name] = func(b sandbox.Sandbox) error {
					_, _, _, err := runner.packCapture(t.Context(), b, working, id)
					return err
				}
			}
		}
		if runner.Saves() {
			packs["a save"] = func(b sandbox.Sandbox) error {
				_, err := runner.PackSave(t.Context(), b, "node-a:1", id)
				return err
			}
		}
		for name, pack := range packs {
			packed++
			t.Run(h.Name()+"/"+name, func(t *testing.T) {
				t.Parallel()
				b := longHomeBox{sandbox.NewFakeSandbox("box-1"), home}
				record := "id " + id + "\ncontinued yes\nwhy \nrelease " + cmp.Or(releases[h.Name()], runnerFloor(h.Name())) + "\n"
				b.Put(PathsFor(b).SessionRecord(), record)
				err := pack(b) // no archive, from a box that runs nothing
				var commands []string
				for _, e := range b.Execs() {
					// The kernel counts the argument's closing NUL: 131,072 bytes is refused.
					if len(e.Command) >= 128<<10 {
						t.Errorf("the box was handed a command of %d bytes, past the one argument Linux takes", len(e.Command))
					}
					commands = append(commands, e.Command)
				}
				scripts := packScripts(b, b.FakeSandbox)
				if len(scripts) != 1 || !slices.Contains(commands, "sh -lc "+shellword.Quote(". "+shellword.Quote(scripts[0]))) {
					t.Fatalf("the box holds %d pack script(s), want one its login shell sourced (the pack answered %.300v)", len(scripts), err)
				}
				script, err := b.ReadFile(t.Context(), scripts[0])
				if err != nil || !strings.HasPrefix(string(script), "rm -f "+shellword.Quote(scripts[0])+"\n") {
					t.Errorf("the script (%d bytes, %v) does not remove its own file first", len(script), err)
				}
				b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
					if strings.HasPrefix(cmd, "sh -lc ") {
						return sandbox.ExecResult{}, errors.New("the box is gone")
					}
					return sandbox.ExecResult{}, nil
				}
				if err := pack(b); err == nil {
					t.Error("a pack whose box is gone answered no error")
				}
				if !slices.ContainsFunc(b.Execs()[len(commands):], removesScript) {
					t.Error("a pack its box never ran left its script")
				}
				cut := longHomeBox{sandbox.NewFakeSandbox("box-1"), home}
				cut.Put(PathsFor(cut).SessionRecord(), record)
				if err := pack(scriptCutBox{cut}); err == nil || len(packScripts(cut, cut.FakeSandbox)) != 1 {
					t.Errorf("a pack whose script was cut short as it was written answered %v", err)
				}
				if !slices.ContainsFunc(cut.Execs(), removesScript) {
					t.Error("a script cut short as it was written was left")
				}
			})
		}
	}
	if packed == 0 {
		t.Fatal("no harness packs a session")
	}
}
