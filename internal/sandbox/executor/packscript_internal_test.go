package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/copilottrust"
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
func packedBy(ctx context.Context, t *testing.T, b *sandbox.FakeSandbox) string {
	t.Helper()
	scripts := packScripts(b, b)
	if len(scripts) != 1 {
		t.Fatalf("the box holds the pack scripts %q, want one", scripts)
	}
	script, err := b.ReadFile(ctx, scripts[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}

// NO PACK OR SAVE IS AN ARGUMENT: the box's login shell sources each one's script from
// a file beside its staging directory, which the script removes first, in one group the
// shell reads whole before (dash reads a sourced file as it goes), so none meets
// the one argument Linux takes (MAX_ARG_STRLEN, 128 KiB). Under a home of 3,800 bytes
// every harness's but Kimi Code's passes it, Qwen Code's at 630 KB.
//
// Mutations, each red: hand the shell the script itself; leave the file behind,
// where the box could not be asked to run it, ran out of time or was cut short in its
// write; leave the script out of a group.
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
				if len(scripts) != 1 || !slices.Contains(commands, shellword.Login(". "+shellword.Quote(scripts[0]))) {
					t.Fatalf("the box holds %d pack script(s), want one its login shell sourced (the pack answered %.300v)", len(scripts), err)
				}
				script, err := b.ReadFile(t.Context(), scripts[0])
				if err != nil || !strings.HasPrefix(string(script), "{ rm -f "+shellword.Quote(scripts[0])+"\n") ||
					!strings.HasSuffix(string(script), "\n}\n") {
					t.Errorf("the script (%d bytes, %v) is not one group that removes its own file first", len(script), err)
				}
				for never, answer := range map[string]func() (sandbox.ExecResult, error){
					"is gone":         func() (sandbox.ExecResult, error) { return sandbox.ExecResult{}, errors.New("the box is gone") },
					"ran out of time": func() (sandbox.ExecResult, error) { return sandbox.ExecResult{ExitCode: 124}, nil },
				} {
					before := len(b.Execs())
					b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
						if strings.HasPrefix(cmd, "sh -lc ") {
							return answer()
						}
						return sandbox.ExecResult{}, nil
					}
					if err := pack(b); err == nil {
						t.Errorf("a pack whose box %s answered no error", never)
					}
					if !slices.ContainsFunc(b.Execs()[before:], removesScript) {
						t.Errorf("a pack whose box %s left its script", never)
					}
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

// NOR IS CODEX'S PUT-BACK AND HOLD: a launch has the box's shell source both from
// [Paths.ClearScript]. [TestNoLaunchIsAnArgument] meets them under the longest home
// Codex's socket allows alone, where one argument still holds both.
//
// Mutation: hand the box the script itself, and it is red.
func TestCodexsPutBackAndHoldAreNoArgument(t *testing.T) {
	t.Parallel()
	b := longHomeBox{sandbox.NewFakeSandbox("box-1"), "/" + strings.Repeat("h", 3799)}
	p := PathsFor(b)
	if _, err := codexHomeConfig(t.Context(), homeFiles(b), p); err != nil {
		t.Fatal(err)
	}
	for _, e := range b.Execs() {
		// The kernel counts the argument's closing NUL: 131,072 bytes is refused.
		if len(e.Command) >= 128<<10 {
			t.Errorf("the box was handed a command of %d bytes, past the one argument Linux takes", len(e.Command))
		}
	}
	raw, err := b.ReadFile(t.Context(), p.ClearScript())
	script := string(raw)
	if err != nil || !slices.ContainsFunc(b.Execs(), func(e sandbox.FakeExec) bool {
		return e.Command == ". "+shellword.Quote(p.ClearScript())
	}) {
		t.Fatalf("the box sourced no script of the put-back and the hold (%v)", err)
	}
	for what, step := range map[string]string{
		"put-back": codexRestoreHome(p),
		"hold":     holdHomeShell(p.CodexLiveConfig(), p.CodexHomeConfig(), p.Box, p.codexSettings().settle()),
	} {
		if !strings.Contains(script, step) {
			t.Errorf("the script the box sourced (%d bytes) lacks the %s", len(script), what)
		}
	}
}

// NOR IS A QUESTION WITH A LINE FOR EACH ENTRY A PERSON WROTE: the folders a
// config.json trusts, and the skill switches of a Codex configuration, each of which
// a box's own shell answers however many there are.
//
// Mutations, each red: hand the box either question itself.
func TestNoQuestionOfAPersonsListIsAnArgument(t *testing.T) {
	t.Parallel()
	b, p := directBoxHere(t)
	folders := make([]string, 2000)
	for i := range folders {
		folders[i] = fmt.Sprintf("/srv/a-folder-a-person-trusts/of-many/%d", i)
	}
	below := sandbox.Workspace(p.Home) + "/app"
	config, err := json.Marshal(map[string]any{"trustedFolders": append(slices.Clone(folders), below)})
	if err != nil {
		t.Fatal(err)
	}
	putAt(t, p.CopilotConfig(), string(config))
	left, changed, err := copilotTrustsLeft(t.Context(), b, p, config, true)
	if err != nil || !changed {
		t.Fatalf("of %d folders the start leaves, changed %t: %v", len(folders)+1, changed, err)
	}
	if got, err := copilottrust.Folders(left); err != nil || !slices.Equal(got, folders) {
		t.Errorf("the start leaves %d folders (%v), want the person's %d", len(got), err, len(folders))
	}

	skills, entries := make([]runSkill, 15), make([]codexSkillEntry, 200)
	for i := range skills {
		skills[i] = runSkill{name: fmt.Sprintf("crewlet:a-skill-of-the-seat-%d", i)}
	}
	last := p.CodexSkills() + "/" + skills[14].name + "/SKILL.md"
	putAt(t, last, "the skill")
	for i := range entries {
		at := fmt.Sprintf("/srv/skills-of-a-person/%d/SKILL.md", i)
		entries[i].Path = &at
	}
	entries[199].Path = &last
	same, err := codexSkillPathsSame(t.Context(), b, entries, skills, p)
	if err != nil {
		t.Fatalf("of %d switches and %d skills: %v", len(entries), len(skills), err)
	}
	if !same(199, skills[14].name) || same(198, skills[14].name) || same(199, skills[13].name) {
		t.Error("the last switch does not name the last skill alone")
	}
}

// A HOME FILE LARGER THAN A COMMAND'S OUTPUT IS HELD AND READ WHOLE: a box cuts what a
// command says at 256 KiB, and a configuration cut there reads as broken.
//
// Mutation: answer a home file from the hold's output, and it is red.
func TestAHomeFileLargerThanACommandsOutputIsReadWhole(t *testing.T) {
	t.Parallel()
	own := strings.Repeat("# a line of a person's own\n", 300<<10/27) + "last = true\n"
	for name, hold := range map[string]func(sandbox.Sandbox, Paths) (live string, got []byte, err error){
		"Grok's config.toml": func(b sandbox.Sandbox, p Paths) (string, []byte, error) {
			putAt(t, p.GrokConfig(), own)
			got, err := holdHomeBytes(t.Context(), b, p.grokSettings())
			return p.GrokConfig(), got, err
		},
		"Codex's config.toml": func(b sandbox.Sandbox, p Paths) (string, []byte, error) {
			putAt(t, p.CodexLiveConfig(), own)
			got, err := codexHomeConfig(t.Context(), b, p)
			return p.CodexLiveConfig(), []byte(got), err
		},
	} {
		b, p := directBoxHere(t)
		live, got, err := hold(b, p)
		if err != nil || string(got) != own {
			t.Errorf("%s of %d bytes is held as %d (%v)", name, len(own), len(got), err)
		}
		if readAt(live) != own {
			t.Errorf("%s was changed by its hold", name)
		}
	}
}

// WHAT A KILLED WRITE LEFT IN THE WORK DIRECTORY GOES AT THE NEXT CLEAR: a box stages
// each file it writes beside its place, and a pack's script is one a save.
//
// Mutation: leave [sandbox.StagedWrites] out of the clear's patterns.
func TestAKilledWritesFileGoesAtTheNextClear(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close(t.Context()) })
	work := PathsFor(b).WorkDir()
	left := []string{work + "/.crewlet-tmp-KILLED", work + "/.crewlet-write-0123456789abcdef"}
	for _, at := range left {
		if err := b.WriteFile(t.Context(), at, []byte("part")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewClaudeCode().ClearArtifacts(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	for _, at := range left {
		if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the clear left a killed write's %s (%v)", at, err)
		}
	}
}
