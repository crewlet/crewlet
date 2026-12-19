package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MACHINE'S POLICY CANNOT SWITCH A CLAUDE CODE RUN'S HOOKS OFF UNSEEN
// EITHER. Managed settings rank above every other file (measured on 2.1.330),
// a drop-in after the main file (read from its loader), so their
// `disableAllHooks` decides over a repository's false, and their
// `allowManagedHooksOnly` runs no hook of the run's; that key anywhere else is
// ignored (measured), and no later false clears a true (fail closed). The
// answer is read section by section, a file whose bytes hold the mark kept
// whole. Mutations, each red: read allowManagedHooksOnly outside managed files;
// let a later false clear a true; cut a section at a mark inside it; hold the
// lock to a run without notes; read a lock on other surfaces.
func TestAManagedPolicySwitchingClaudeCodesHooksOffRefusesTheRun(t *testing.T) {
	t.Parallel()
	answer := func(files ...[2]string) string {
		var b strings.Builder
		for _, f := range files {
			b.WriteString(boxFilesMark + "N " + strconv.Itoa(len(f[1])) + " " + f[0] + "\n" + f[1])
		}
		return b.String() + boxFilesEnd + "N\n"
	}
	const repo = "/home/u/workspace/.claude/settings.json"
	const managed = "/etc/claude-code/managed-settings.json"
	const dropIn = "/etc/claude-code/managed-settings.d/50-hooks.json"
	for name, tc := range map[string]struct {
		files [][2]string
		notes bool
		names string
	}{
		"a managed true over the repository's false": {files: [][2]string{{repo, `{"disableAllHooks": false}`},
			{managed, `{"disableAllHooks": true}`}}, names: managed + " sets disableAllHooks to true"},
		"a drop-in's false clears nothing of the managed file's true": {files: [][2]string{{managed, `{"disableAllHooks": true}`},
			{dropIn, `{"disableAllHooks": false}`}}, names: managed + " sets disableAllHooks to true"},
		"managed hooks alone": {files: [][2]string{{dropIn, `{"allowManagedHooksOnly": true}`}},
			names: dropIn + " sets allowManagedHooksOnly to true"},
		"managed hooks alone, outside a managed file": {files: [][2]string{{repo, `{"allowManagedHooksOnly": true}`}}},
		"a managed lock on hooks, the notes riding them": {files: [][2]string{
			{dropIn, `{"strictPluginOnlyCustomization": ["mcp", "hooks"]}`}}, notes: true,
			names: dropIn + ` sets strictPluginOnlyCustomization to ["mcp","hooks"]`},
		"a managed lock Claude Code reads as on": {files: [][2]string{{managed, `{"strictPluginOnlyCustomization": "x"}`}},
			notes: true, names: managed + ` sets strictPluginOnlyCustomization to "x"`},
		"a managed lock on other surfaces": {files: [][2]string{
			{managed, `{"strictPluginOnlyCustomization": ["mcp"]}`}}, notes: true},
		"a managed lock on hooks, no notes riding them": {files: [][2]string{
			{managed, `{"strictPluginOnlyCustomization": true}`}}},
		"a lock outside managed settings": {files: [][2]string{{repo, `{"strictPluginOnlyCustomization": true}`}},
			notes: true},
		"a file holding the mark in its bytes": {files: [][2]string{
			{repo, `{"env": {"X": "` + boxFilesMark + `N 9 /x"}, "disableAllHooks": true}`}},
			names: repo + " sets disableAllHooks to true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files, whole := boxFilesParse(answer(tc.files...), "N")
			if !whole {
				t.Fatal("a whole answer reads as cut")
			}
			got := claudeHooksOffVerdict(files, tc.notes, nil)
			if tc.names == "" && got != "" {
				t.Fatalf("a run nothing switches off is refused: %s", got)
			}
			if !strings.Contains(got, tc.names) {
				t.Fatalf("the refusal does not say %q: %q", tc.names, got)
			}
		})
	}
}

// A BOX'S ANSWER NAMING ITS FILES READS AS CUT WHEREVER ITS OUTPUT BOUND CUT IT:
// inside a file, inside a mark's line, between two files, or before the close,
// the bound's note following what it kept, or the note alone; and where the
// note fills the last file's declared size exactly, which reads like a whole
// section; and a file grown past its size forging a section or the close
// without the read's nonce. Only sections then the close, as the box's shell
// prints them, are whole. So a reader never takes a cut answer for all the box
// holds. Mutation: skip what is no section, read a section past its end as
// whole, drop the close, or the nonce, and a row goes red.
func TestABoxFilesAnswerCutAnywhereReadsCut(t *testing.T) {
	t.Parallel()
	const note = "\n(9 more bytes of output not kept: past the 256 KiB a control command's output may hold)"
	const nonce = "N0NCE"
	mark, end := boxFilesMark+nonce+" ", boxFilesEnd+nonce+"\n"
	one := mark + "2 /a\nab"
	for name, c := range map[string]struct {
		out   string
		files int // of a whole answer
	}{
		"whole":                   {one + mark + "3 /b\ncde" + end, 2},
		"none":                    {end, 0},
		"cut between two files":   {one + note, -1},
		"cut inside a file":       {one + mark + "3 /b\ncd" + note, -1},
		"cut in a mark's line":    {one + mark + "3 /" + note, -1},
		"cut in the close":        {one + end[:5] + note, -1},
		"the note alone":          {note[1:], -1},
		"nothing":                 {"", -1},
		"the note filling a file": {one + mark + strconv.Itoa(len("cd"+note)) + " /b\ncd" + note, -1},
		"past the close":          {one + end + "x", -1},
		"a grown file's section":  {one + boxFilesMark + "OTHER 2 /etc/x\n{}" + mark + "3 /b\ncde" + end, -1},
		"a grown file's close":    {one + boxFilesEnd + "OTHER\n" + end, -1},
	} {
		files, whole := boxFilesParse(c.out, nonce)
		if whole != (c.files >= 0) || whole && len(files) != c.files {
			t.Errorf("%s: read %d files, whole %v; want %d (-1: cut)", name, len(files), whole, c.files)
		}
	}
	dir := t.TempDir()
	forged := boxFilesEnd + "OTHER\n"
	for name, body := range map[string]string{"a": "{}", "b": forged} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sh := prereqtest.OnPath(t, "sh", "the box's shell prints the answer", "install a POSIX shell")
	nonce2 := boxFilesNonce()
	out, err := exec.Command(sh, "-c", boxFilesCommand([]string{dir + "/*"}, nonce2)).Output()
	if files, whole := boxFilesParse(string(out), nonce2); err != nil || !whole || len(files) != 2 ||
		string(files[1].raw) != forged {
		t.Errorf("the box's shell answered %q (%v): read %d files, whole %v; want both, whole", out, err,
			len(files), whole)
	}
}

// A CUT ANSWER OF CLAUDE CODE'S SETTINGS READS AS SWITCHING ITS HOOKS OFF: a
// file past the box's output bound may hold the switch, so the run takes the
// path a file saying so takes (refused for its hooks, or started without the
// checkouts' hook), never a launch error that would stop every run of the box,
// nor hooks a file it never read switched off.
//
// Mutation: fail the read, or leave either answer empty, and this goes red.
func TestACutAnswerOfClaudeCodesSettingsSwitchesItsHooksOff(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Stdout: boxFilesMark + boxNonceOf(t, cmd) + " 2 /etc/claude-code/managed-settings.json\n{}" +
			"\n(9 more bytes of output not kept: past the 256 KiB a control command's output may hold)"}, nil
	}
	why, by, err := claudeHooksOff(t.Context(), box, PathsFor(box), true, nil)
	if err != nil || !strings.Contains(why, claudeHooksCut) || !slices.Equal(by, []string{claudeHooksCut}) {
		t.Fatalf("a cut answer read as switched off %q, by %q (%v); want %q for both", why, by, err, claudeHooksCut)
	}
}

// boxNonceOf is the nonce of the [boxFilesCommand] cmd, read off its close.
func boxNonceOf(t *testing.T, cmd string) string {
	t.Helper()
	_, rest, ok := strings.Cut(cmd, "printf '"+boxFilesEnd)
	nonce, _, ok2 := strings.Cut(rest, `\n'`)
	if !ok || !ok2 || nonce == "" {
		t.Fatalf("no box files command: %s", cmd)
	}
	return nonce
}
