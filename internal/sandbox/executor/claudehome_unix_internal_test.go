//go:build unix

package executor

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// linkedClaudeHome is a box home whose `.claude` is a link out of it, to a
// directory holding files; and that directory.
func linkedClaudeHome(t *testing.T, files map[string]string) (Paths, string) {
	t.Helper()
	paths, linked := Paths{Home: t.TempDir()}, filepath.Join(t.TempDir(), "claude")
	for rel, body := range files {
		putAt(t, filepath.Join(linked, rel), body)
	}
	link(t, linked, paths.ClaudeConfigDir())
	for _, dir := range []string{linked, paths.WorkDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return paths, linked
}

// runClaudeHome runs under argv the part of a script that settles where Claude
// Code keeps its state, a launch's or the question's before one, and then after.
func runClaudeHome(t *testing.T, argv []string, paths Paths, launch bool, after string) (out, said string, err error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", claudeHome(paths, launch)+after)...) //nolint:gosec // the script under test
	cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+paths.ClaudeConfigDir(), "HOME="+paths.Home)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	return string(raw), stderr.String(), err
}

// claudeDirs prints the two directories Claude Code is started with and the state
// file it reads.
const claudeDirs = `printf '%s|%s|%s' "$CLAUDE_CONFIG_DIR" "${CLAUDE_SECURESTORAGE_CONFIG_DIR-}" "$chs"`

// claudeSettled is [runClaudeHome] of a script that starts its harness, which
// answers [claudeDirs].
func claudeSettled(t *testing.T, argv []string, paths Paths, launch bool) (dirs, said string) {
	t.Helper()
	dirs, said, err := runClaudeHome(t, argv, paths, launch, claudeDirs)
	if err != nil {
		t.Fatalf("the script's part ended with %v: %s", err, said)
	}
	return dirs, said
}

// inEveryBoxShell runs f as a subtest under every shell and tools a box may have.
func inEveryBoxShell(t *testing.T, f func(t *testing.T, argv []string)) {
	t.Helper()
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			f(t, sh.argv)
		})
	}
}

// namesIn is the names of what stands in dir, sorted, nil where it does not.
func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// leadsTo fails the test unless at is a link to want.
func leadsTo(t *testing.T, at, want string) {
	t.Helper()
	if to, err := os.Readlink(at); err != nil || to != want {
		t.Errorf("%s leads to %q (%v), want %q", at, to, err, want)
	}
}

// removedInPlace is what a launch says of what it removed at own/name.
func removedInPlace(own, name string) string {
	return "crewlet: " + own + "/" + name + " stood in the place of a link, so it was removed with what it held\n"
}

// A RUN OVER A `~/.claude` LINKED OUT OF THE HOME GETS A DIRECTORY OF THE BOX'S OWN,
// closed to others, with the listed entries linked in and nothing else of the
// linked directory; its sign-in directory is the linked one. The directories Claude
// Code makes none of through a dead link are made there, the others only linked,
// and what is written through a link lands in the linked directory.
//
// Mutations, each red: leave either variable; drop an entry of any list, or link
// one more; make one of the six; make none of the seven.
func TestALinkedClaudeDirectoryGivesTheRunOneOfItsOwn(t *testing.T) {
	t.Parallel()
	made := []string{"agent-memory", "file-history", "plans", "plugins", "projects", "skills", "tasks"}
	linkedOnly := []string{"agents", "commands", "hooks", "output-styles", "rules", "workflows"}
	files := []string{"CLAUDE.md", "settings.json"}
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, map[string]string{"skills/mine/SKILL.md": "mine",
			".credentials.json": "{}", "history.jsonl": "{}", "cache/x": "x", "backups/y": "y"})
		own, dir := paths.ClaudeRunConfig(), paths.ClaudeConfigDir()
		dirs, said := claudeSettled(t, argv, paths, true)
		if want := own + "|" + dir + "|" + paths.ClaudeState(); dirs != want || said != "" {
			t.Fatalf("Claude Code starts with %q (said %q), want %q", dirs, said, want)
		}
		if info, err := os.Lstat(own); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("the box's own directory is %v (%v), want one closed to others", info, err)
		}
		want := slices.Sorted(slices.Values(slices.Concat([]string{".claude.json"}, files, made, linkedOnly)))
		if got := namesIn(t, own); !slices.Equal(got, want) {
			t.Errorf("the box's own directory holds %q, want %q", got, want)
		}
		for _, name := range slices.Concat(files, made, linkedOnly) {
			leadsTo(t, own+"/"+name, dir+"/"+name)
		}
		leadsTo(t, own+"/.claude.json", paths.ClaudeState())
		want = slices.Sorted(slices.Values(slices.Concat([]string{".credentials.json", "backups", "cache", "history.jsonl"}, made)))
		if got := namesIn(t, linked); !slices.Equal(got, want) {
			t.Errorf("the linked directory holds %q, want %q", got, want)
		}

		// What the run makes by its path in `~/.claude`, and what it writes through a link.
		putAt(t, dir+"/agents/reviewer.md", "mine")
		if got := readAt(own + "/agents/reviewer.md"); got != "mine" {
			t.Errorf("an agent made in the linked directory reads %q in the box's own", got)
		}
		for _, name := range files {
			putAt(t, own+"/"+name, "a run's")
			if got := readAt(linked + "/" + name); got != "a run's" {
				t.Errorf("%s written through its link reads %q in the linked directory", name, got)
			}
		}
		if _, said = claudeSettled(t, argv, paths, true); said != "" {
			t.Errorf("the launch after says %q, want nothing", said)
		}
	})
}

// A DIRECTORY THE LINKED ONE LACKS AND THAT CANNOT BE MADE THERE IS SAID, and the
// run starts: nothing it would keep there is lost without a word.
//
// Mutation, red: drop the line, or refuse the run.
func TestALinkedClaudeDirectoryThatTakesNoDirectorySaysSo(t *testing.T) {
	t.Parallel()
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, nil)
		putAt(t, linked+"/plans", "a file, not a directory")
		_, said := claudeSettled(t, argv, paths, true)
		want := "crewlet: " + paths.ClaudeConfigDir() + " has no plans, and it could not be made there, so the run keeps nothing in it\n"
		if said != want {
			t.Errorf("the launch says %q, want %q", said, want)
		}
	})
}

// A `~/.claude` IN THE HOME IS USED AS IT STANDS, whether it is missing, a directory
// or a link that stays in the home: the directory the wrapper names, the state the
// home's own or the `.config.json` there, which Claude Code reads first, no sign-in
// directory named. One the box had of its own goes at the launch, which says so once
// and not where none stood; the question before a launch leaves it, so that the
// launch can say it.
//
// Mutations, each red: give such a home a directory of the box's own; name a
// sign-in directory; leave the box's own; drop the line, or say it always; have
// the question remove it; look for no `.config.json`.
func TestAClaudeDirectoryInTheHomeIsUsedAsItStands(t *testing.T) {
	t.Parallel()
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		for _, lies := range []string{"missing", "a directory", "a link in the home"} {
			paths, linked := linkedClaudeHome(t, nil)
			dir, own := paths.ClaudeConfigDir(), paths.ClaudeRunConfig()
			moved := func() {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				switch lies {
				case "a directory":
					putAt(t, dir+"/settings.json", "{}")
				case "a link in the home":
					putAt(t, paths.Home+"/dotfiles/claude/settings.json", "{}")
					link(t, "dotfiles/claude", dir)
				}
			}
			claudeSettled(t, argv, paths, true)
			putAt(t, own+"/notes.md", "a run's")
			moved()
			want := dir + "||" + paths.ClaudeState()
			if dirs, said := claudeSettled(t, argv, paths, false); dirs != want || said != "" {
				t.Errorf("%s: the question starts with %q (said %q), want %q", lies, dirs, said, want)
			}
			if got := readAt(own + "/notes.md"); got != "a run's" {
				t.Errorf("%s: the question left %q of the box's own directory", lies, got)
			}
			line := "crewlet: " + dir + " lies in the box's home again, so the run uses it, and the box's own " + own + " was removed\n"
			for i, says := range []string{line, ""} {
				if dirs, said := claudeSettled(t, argv, paths, true); dirs != want || said != says {
					t.Errorf("%s: launch %d starts with %q (said %q), want %q (%q)", lies, i, dirs, said, want, says)
				}
				if _, err := os.Lstat(own); !os.IsNotExist(err) {
					t.Errorf("%s: launch %d left the box's own directory (%v)", lies, i, err)
				}
			}
			leadsTo(t, dir+"/.claude.json", paths.ClaudeState())
			if got := namesIn(t, linked); slices.Contains(got, ".claude.json") {
				t.Errorf("%s: the directory linked before holds %q", lies, got)
			}
			putAt(t, dir+"/.config.json", "{}")
			if dirs, _ := claudeSettled(t, argv, paths, true); dirs != dir+"||"+dir+"/.config.json" {
				t.Errorf("%s: over a .config.json there the run starts with %q", lies, dirs)
			}
		}
	})
}

// A `~/.claude` THE BOX CANNOT FOLLOW STARTS NOTHING, a launch's script and a
// question's alike: one that came to lead nowhere after the engine looked.
//
// Mutation, red: go on as for one in the home, or as for one outside it.
func TestAClaudeDirectoryTheBoxCannotFollowStartsNothing(t *testing.T) {
	t.Parallel()
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, nil)
		if err := os.Remove(linked); err != nil {
			t.Fatal(err)
		}
		for _, launch := range []bool{true, false} {
			out, said, err := runClaudeHome(t, argv, paths, launch, "echo started")
			want := "crewlet: " + paths.ClaudeConfigDir() + " is a link this box cannot follow, so the run does not start\n"
			if err == nil || out != "" || said != want {
				t.Errorf("launch %v: %q, said %q (%v), want nothing started and %q", launch, out, said, err, want)
			}
		}
		if _, err := os.Lstat(paths.ClaudeRunConfig()); !os.IsNotExist(err) {
			t.Errorf("a script that starts nothing made a directory (%v)", err)
		}
	})
}

// THE STATE A RUN READS IS THE HOME'S OWN, whatever the linked directory is to
// others, but for a state file that directory holds as a file: that one is read,
// `.config.json` before `.claude.json` as Claude Code takes them, and the run says
// that it reads none of the home's MCP servers where the home names some. A link
// at either name there stands and is not read, and one taken away again gives the
// home's back.
//
// Mutations, each red: read a link there; leave a file there; say the line of a
// home that names no server, or drop it; leave the link to a file that is gone.
func TestAClaudeRunOverALinkedDirectoryReadsTheHomesState(t *testing.T) {
	t.Parallel()
	const servers = `{"mcpServers": {"notes": {"command": "x"}}}`
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, nil)
		other := Paths{Home: t.TempDir()}
		link(t, linked, other.ClaudeConfigDir())
		for _, home := range []Paths{paths, other} {
			putAt(t, home.ClaudeState(), "state of "+home.Home)
			if dirs, _ := claudeSettled(t, argv, home, true); dirs != home.ClaudeRunConfig()+"|"+home.ClaudeConfigDir()+"|"+home.ClaudeState() {
				t.Errorf("a run in %s starts with %q", home.Home, dirs)
			}
		}
		for _, home := range []Paths{paths, other} {
			if got := readAt(home.ClaudeRunConfig() + "/.claude.json"); got != "state of "+home.Home {
				t.Errorf("a run in %s reads %q", home.Home, got)
			}
		}

		own, dir := paths.ClaudeRunConfig(), paths.ClaudeConfigDir()
		elsewhere := filepath.Join(t.TempDir(), "state.json")
		putAt(t, elsewhere, servers)
		for _, name := range []string{".claude.json", ".config.json"} {
			link(t, elsewhere, linked+"/"+name)
		}
		putAt(t, paths.ClaudeState(), servers)
		if dirs, said := claudeSettled(t, argv, paths, true); !strings.HasSuffix(dirs, "|"+paths.ClaudeState()) || said != "" {
			t.Errorf("over links at the state's names the run starts with %q (said %q)", dirs, said)
		}
		leadsTo(t, own+"/.claude.json", paths.ClaudeState())
		for _, name := range []string{".claude.json", ".config.json"} {
			leadsTo(t, linked+"/"+name, elsewhere)
			if err := os.Remove(linked + "/" + name); err != nil {
				t.Fatal(err)
			}
		}
		if slices.Contains(namesIn(t, own), ".config.json") {
			t.Error("the box's own directory leads to a link at .config.json")
		}

		for _, state := range []struct {
			names string
			said  bool
		}{{servers, true}, {"{\n  \"mcpServers\": {\n    \"notes\": {}\n  }\n}\n", true}, {`{"mcpServers": {}}`, false},
			{`{"numStartups": 1}`, false}, {"", false}} {
			putAt(t, paths.ClaudeState(), state.names)
			putAt(t, linked+"/.claude.json", `{"kept": true}`)
			want := ""
			if state.said {
				want = "crewlet: the run reads " + dir + "/.claude.json, so none of the MCP servers " + paths.ClaudeState() + " names\n"
			}
			if dirs, said := claudeSettled(t, argv, paths, true); !strings.HasSuffix(dirs, "|"+dir+"/.claude.json") || said != want {
				t.Errorf("over a home of %q the run starts with %q and says %q, want %q", state.names, dirs, said, want)
			}
			leadsTo(t, own+"/.claude.json", dir+"/.claude.json")
		}
		putAt(t, linked+"/.config.json", `{"kept": true}`)
		if dirs, _ := claudeSettled(t, argv, paths, true); !strings.HasSuffix(dirs, "|"+dir+"/.config.json") {
			t.Errorf("over a .config.json the run starts with %q", dirs)
		}
		leadsTo(t, own+"/.config.json", dir+"/.config.json")
		for _, name := range []string{".claude.json", ".config.json"} {
			if err := os.Remove(linked + "/" + name); err != nil {
				t.Fatal(err)
			}
		}
		if dirs, _ := claudeSettled(t, argv, paths, true); !strings.HasSuffix(dirs, "|"+paths.ClaudeState()) {
			t.Errorf("once the linked directory holds none the run starts with %q", dirs)
		}
		leadsTo(t, own+"/.claude.json", paths.ClaudeState())
		if slices.Contains(namesIn(t, own), ".config.json") {
			t.Error("the box's own directory still leads to the .config.json that is gone")
		}
	})
}

// WHAT STANDS IN THE PLACE OF A LINK IS THE LINK AGAIN AT THE NEXT LAUNCH, which
// names each file and filled directory it removes; an empty directory and another
// link bring no line, and neither does a sign-in in the box's own directory, which
// is gone before every run. The question before a launch leaves all of them, since
// its error stream is not the run's.
//
// Mutations, each red: leave a file; drop the line; say it of an empty directory, a
// link or the sign-in; leave the sign-in; have the question remove any.
func TestALaunchSaysWhatItRemovesOfTheBoxsOwnClaudeDirectory(t *testing.T) {
	t.Parallel()
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, map[string]string{"settings.json": "theirs"})
		own, dir := paths.ClaudeRunConfig(), paths.ClaudeConfigDir()
		claudeSettled(t, argv, paths, true)
		for _, name := range []string{"settings.json", "CLAUDE.md", "plans", "agents", "rules", "hooks", ".claude.json"} {
			if err := os.Remove(own + "/" + name); err != nil {
				t.Fatal(err)
			}
		}
		stood := map[string]string{"settings.json": "a run's", "plans/today.md": "a run's", "agents/a.md": "a run's",
			".claude.json": "a run's", ".config.json": "a run's", ".credentials.json": "a run's"}
		for name, body := range stood {
			putAt(t, own+"/"+name, body)
		}
		for _, name := range []string{"rules", "hooks"} {
			if err := os.Mkdir(own+"/"+name, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		link(t, linked+"/elsewhere", own+"/CLAUDE.md")

		if _, said := claudeSettled(t, argv, paths, false); said != "" {
			t.Errorf("the question says %q, want nothing", said)
		}
		for name, body := range stood {
			if got := readAt(own + "/" + name); got != body {
				t.Errorf("the question left %q at %s, want what stood there", got, name)
			}
		}
		_, said := claudeSettled(t, argv, paths, true)
		want := removedInPlace(own, "plans") + removedInPlace(own, "agents") + removedInPlace(own, "settings.json") +
			removedInPlace(own, ".config.json") + removedInPlace(own, ".claude.json")
		if said != want {
			t.Errorf("the launch says %q, want %q", said, want)
		}
		for _, name := range []string{"settings.json", "CLAUDE.md", "plans", "agents", "rules", "hooks"} {
			leadsTo(t, own+"/"+name, dir+"/"+name)
		}
		leadsTo(t, own+"/.claude.json", paths.ClaudeState())
		for _, name := range []string{".credentials.json", ".config.json"} {
			if slices.Contains(namesIn(t, own), name) {
				t.Errorf("the launch left the %s in the box's own directory", name)
			}
		}
		if got := readAt(linked + "/settings.json"); got != "theirs" {
			t.Errorf("the linked directory's settings.json reads %q", got)
		}
		if _, said = claudeSettled(t, argv, paths, true); said != "" {
			t.Errorf("the launch after says %q, want nothing", said)
		}
	})
}

// A SETTINGS FILE THAT IS ITSELF A LINK IS LINKED BY ITS LAST FILE, which Claude Code
// then writes: following one link and putting a new file where it leads, as it does
// (measured), changes that file, and each link before it stands. One that leads
// round in a circle leaves the run to start.
//
// Mutation, red: link to the path in `~/.claude`.
func TestAClaudeSettingsFileBehindLinksIsWrittenAtItsEnd(t *testing.T) {
	t.Parallel()
	const save = `to=$(readlink "$CLAUDE_CONFIG_DIR/settings.json"); echo changed > "$to.new"; mv "$to.new" "$to"`
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, linked := linkedClaudeHome(t, nil)
		last := filepath.Join(t.TempDir(), "settings.json")
		putAt(t, last, "theirs")
		link(t, last, linked+"/dotfiles/settings.json")
		link(t, "dotfiles/settings.json", linked+"/settings.json")
		link(t, "CLAUDE.md", linked+"/CLAUDE.md")
		if _, said, err := runClaudeHome(t, argv, paths, true, save); err != nil || said != "" {
			t.Fatalf("the script's part ended with %v: %s", err, said)
		}
		if got := readAt(last); got != "changed\n" {
			t.Errorf("the last file reads %q, want the change", got)
		}
		leadsTo(t, linked+"/settings.json", "dotfiles/settings.json")
		leadsTo(t, linked+"/dotfiles/settings.json", last)
	})
}

// releaseBox is a box that answers how it was asked for its harness's release, or
// that it could not be asked, and runs every other command.
type releaseBox struct {
	sandbox.Sandbox

	home, release string
	unasked       error
	asks          int
}

func (b *releaseBox) ID() string { return "release" }

func (b *releaseBox) Home() string { return b.home }

func (b *releaseBox) Exec(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if strings.Contains(cmd, ClaudeCode{}.VersionCommand()) {
		b.asks++
		return sandbox.ExecResult{Stdout: shellword.LoginAnswer(b.release)}, b.unasked
	}
	out, err := exec.CommandContext(ctx, "sh", "-c", cmd).Output()
	return sandbox.ExecResult{Stdout: string(out)}, err
}

// A BOX THAT COULD NOT BE ASKED FOR ITS RELEASE STARTS ITS RUN OVER A LINKED
// DIRECTORY, as one whose release this cannot read does: only an older release it
// states is refused.
//
// Mutation, red: refuse where the question failed.
func TestABoxNotAskedForItsReleaseRunsClaudeCodeOverALinkedDirectory(t *testing.T) {
	t.Parallel()
	paths, _ := linkedClaudeHome(t, nil)
	for _, tc := range []struct {
		name string
		box  releaseBox
		says string // the refusal, "" for none
	}{
		{name: "not asked", box: releaseBox{unasked: errors.New("the box did not answer")}},
		{name: "an older release", box: releaseBox{release: "2.1.143 (Claude Code)\n"}, says: "runs Claude Code 2.1.143, older than"},
	} {
		tc.box.home = paths.Home
		err := ClaudeCode{}.refuseHome(t.Context(), &tc.box, paths)
		if tc.box.asks != 1 {
			t.Errorf("%s: the box was asked for its release %d times, want once", tc.name, tc.box.asks)
		}
		if tc.says == "" && err != nil || tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
			t.Errorf("%s: the run is refused with %v, want %q", tc.name, err, tc.says)
		}
	}
}

// A RUN SAYS WHERE ITS RELEASE KEPT NO SIGN-IN IN THE LINKED DIRECTORY: one it wrote
// in the box's own, or an end as not signed in while the linked directory holds
// one; naming the release and the variable. No other end says either.
//
// Mutations, each red: drop either; say the second of a directory with no sign-in,
// of a run that failed otherwise or of one that answered with those words; say
// either over a `~/.claude` in the home; read an earlier result than the last.
func TestAClaudeRunSaysWhereItsReleaseKeptNoSignInInTheLinkedDirectory(t *testing.T) {
	t.Parallel()
	const (
		signedIn = `{"claudeAiOauth":{"accessToken":"sk-ant-placeholder"}}`
		out      = `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}` + "\n"
		done     = `{"type":"result","subtype":"success","is_error":false,"result":"done"}` + "\n"
	)
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		for _, tc := range []struct {
			name, theirs, wrote, stream, release, says string
			inHome                                     bool
		}{
			{name: "a run that ended well", theirs: signedIn, stream: done},
			{name: "a run with no result", theirs: signedIn},
			{name: "a sign-in in the box's own directory", theirs: signedIn, wrote: signedIn, stream: done, release: "2.1.999",
				says: "crewlet: Claude Code 2.1.999 kept a sign-in in %OWN% and not in %DIR%, where CLAUDE_SECURESTORAGE_CONFIG_DIR " +
					"puts it; the next run removes it, so sign in to %DIR%\n"},
			{name: "not signed in over a sign-in", theirs: signedIn, stream: done + out, release: "2.1.999",
				says: "crewlet: Claude Code 2.1.999 did not take the sign-in in %DIR%, where CLAUDE_SECURESTORAGE_CONFIG_DIR " +
					"puts it, so the run ended as not signed in\n"},
			{name: "not signed in, the release unread", theirs: signedIn, stream: out,
				says: "crewlet: Claude Code (its release unread) did not take the sign-in in %DIR%, where " +
					"CLAUDE_SECURESTORAGE_CONFIG_DIR puts it, so the run ended as not signed in\n"},
			{name: "not signed in before it was", theirs: signedIn, stream: out + done},
			{name: "not signed in, and no sign-in there", theirs: `{"mcpOAuth":{}}`, stream: out},
			{name: "another failure", theirs: signedIn, stream: strings.Replace(out, "Not logged in", "Overloaded", 1)},
			{name: "an answer in those words", theirs: signedIn, stream: strings.Replace(out, `"is_error":true`, `"is_error":false`, 1)},
			{name: "in the home", inHome: true, theirs: signedIn, stream: out},
		} {
			paths, linked := linkedClaudeHome(t, map[string]string{".credentials.json": tc.theirs})
			if tc.inHome {
				if err := os.Remove(paths.ClaudeConfigDir()); err != nil {
					t.Fatal(err)
				}
				putAt(t, paths.ClaudeConfigDir()+"/.credentials.json", tc.theirs)
			}
			putAt(t, paths.Stream(), tc.stream)
			putAt(t, paths.Home+"/signin", tc.wrote)
			_, said, err := runClaudeHome(t, argv, paths, true, "n="+tc.release+
				"; [ ! -s \"$HOME/signin\" ] || cp \"$HOME/signin\" \"$CLAUDE_CONFIG_DIR/.credentials.json\"\n"+claudeHomeEnded(paths))
			want := strings.NewReplacer("%OWN%", paths.ClaudeRunConfig(), "%DIR%", paths.ClaudeConfigDir()).Replace(tc.says)
			if err != nil || said != want {
				t.Errorf("%s: the run says %q (%v), want %q", tc.name, said, err, want)
			}
			if got := readAt(linked + "/.credentials.json"); got != tc.theirs {
				t.Errorf("%s: the linked directory's sign-in reads %q", tc.name, got)
			}
		}
	})
}

// THE SELECTOR'S MARK IS JUDGED IN THE DIRECTORY THE RUN'S MEMORY IS IN: the box's
// own where its launch named none, as Claude Code names it there, and the one its
// launch named otherwise, a link there followed.
//
// Mutations, each red: take the linked directory's path; pass over the one named; look
// at the link alone.
func TestAClaudeRunsSelectorMarkFollowsTheBoxsOwnDirectory(t *testing.T) {
	t.Parallel()
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, _ := linkedClaudeHome(t, map[string]string{"projects/" + claudeProjectDir + "/memory/MEMORY.md": "- [a](a.md)\n",
			"projects/" + claudeProjectDir + "/memory/a.md": "a note\n"})
		before, _ := recordParts(t, ClaudeCode{}, paths, "x")
		linked := paths.Home + "/linked"
		link(t, paths.ClaudeConfigDir()+"/projects/"+claudeProjectDir+"/memory", linked)
		for named, notes := range map[string]string{"": "1", paths.Home + "/notes": "", linked: "1"} {
			want := cmp.Or(named, paths.ClaudeRunConfig()+"/projects/"+claudeProjectDir+"/memory") + "|" + notes
			if err := os.RemoveAll(paths.memoryAnnounced()); err != nil {
				t.Fatal(err)
			}
			if named != "" {
				putAt(t, paths.memoryAnnounced(), named+"\n")
			}
			out, said, err := runClaudeHome(t, argv, paths, true, before+"\nprintf '%s|%s' \"$cmdir\" \"$cm\"")
			if err != nil || out != want {
				t.Errorf("with %q named the mark is judged in %q (%v, %s), want %q", named, out, err, said, want)
			}
		}
	})
}

// EVERY VARIABLE THAT SIGNS CLAUDE CODE IN KEEPS THE RUN FROM SAYING THAT IT USES
// THE LINKED DIRECTORY'S SIGN-IN, under every shell; without one it says so.
//
// Mutation, red: leave a route's keys, or what may sign, out of the names.
func TestEveryVariableThatSignsClaudeCodeInKeepsTheSignInUnsaid(t *testing.T) {
	t.Parallel()
	names := claudeSignInNames()
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"ANTHROPIC_IDENTITY_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		if !slices.Contains(names, name) {
			t.Errorf("%s is none of the names: %v", name, names)
		}
	}
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		paths, _ := linkedClaudeHome(t, nil)
		part := "unset " + strings.Join(names, " ") + "\n" + uncheckedShell + "said() { " + claudeSignInSaid(sandbox.RunRequest{Logins: []string{".claude/.credentials.json"}}, paths) + "}\n"
		for _, name := range names {
			part += "( export " + name + "=yes; said )\n"
		}
		if _, said, err := runClaudeHome(t, argv, paths, true, part); err != nil || said != "" {
			t.Errorf("with one of %v each it says %q (%v), want nothing", names, said, err)
		}
		want := "crewlet: " + signInKept("Claude Code directory") + "\n"
		if _, said, err := runClaudeHome(t, argv, paths, true, part+"said\n"); err != nil || said != want {
			t.Errorf("with none it says %q (%v), want %q", said, err, want)
		}
	})
}

// diskBox writes what a launch writes to this host's own disk.
type diskBox struct{ releaseBox }

func (b *diskBox) WriteFile(_ context.Context, at string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	return os.WriteFile(at, content, 0o600)
}

// A RUN OVER A LINKED DIRECTORY THAT ENDS WITH A SUB-AGENT AT WORK IS ASKED ABOUT IT, as
// one in the home is: its plugin starts, the Stop hook that asks runs in the directory
// the harness runs in, the script ends the harness by that hook's mark, and the run ended
// well, its result kept. What asks lies in the run's work directory, nothing of it in the
// linked one.
//
// Mutations, each red: start no plugin; keep it, or the mark, in the linked directory;
// end the harness by another mark than the hook's.
func TestAClaudeRunOverALinkedDirectoryIsAskedAboutWorkItLeaves(t *testing.T) {
	t.Parallel()
	for name, inHome := range map[string]bool{"linked": false, "in the home": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths, linked := linkedClaudeHome(t, nil)
			dir := paths.ClaudeRunConfig()
			if inHome {
				if dir = paths.ClaudeConfigDir(); os.Remove(dir) != nil || os.Mkdir(dir, 0o700) != nil {
					t.Fatal("the home's own directory could not be made")
				}
			}
			req := claudeHeldRequest()
			if err := writeClaudeHold(t.Context(), &diskBox{releaseBox{home: paths.Home}}, req, Session{ID: "s"}, paths); err != nil {
				t.Fatal(err)
			}
			req.MCPServers = nil // nothing here serves one, which the run would be ended for
			program := func(at, does string) {
				put(t, "/", at, "#!/bin/sh\n"+does)
				if err := os.Chmod(at, 0o700); err != nil { //nolint:gosec // the stand-in runs
					t.Fatal(err)
				}
			}
			program(paths.ClaudeNoteHelper(), `[ "$2" = claude-hook ] || exit 0
printf '%s\n' "$CLAUDE_CONFIG_DIR" > "$HOME/asked"; cat >> "$HOME/asked"
while [ $# -gt 0 ]; do [ "$1" != -ended ] || echo '1 0a' > "$2"; shift; done
`)
			bin := t.TempDir()
			program(bin+"/claude", `[ "$1" != --version ] || { echo '2.1.330 (Claude Code)'; exit 0; }
trap 'exit 143' TERM
cat > /dev/null
printf '%s\n' '`+claudeAsked+`' '`+claudeAgents+`' '`+claudeDone+`'
while [ $# -gt 0 ]; do
  if [ "$1" = --plugin-dir ] && [ -e "$2/hooks/hooks.json" ]; then
    asks=$(sed -n 's/^ *"command": "\(.*claude-hook.*\)",*$/\1/p' "$2/hooks/hooks.json")
    [ -z "$asks" ] || echo at-its-stop | sh -c "$asks"
  fi
  shift
done
i=0; while [ $i -lt 300 ]; do sleep 0.1; i=$((i + 1)); done
`)
			stream, err := os.Create(paths.Stream())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stream.Close() }()
			var said strings.Builder
			cmd := exec.Command("sh", scriptFile(t, claudeScript(req, Session{ID: "s"}, paths, "", sandbox.JobStopGrace))) //nolint:gosec // the script under test
			cmd.Env, cmd.Stdin = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + paths.Home,
				"CLAUDE_CONFIG_DIR=" + paths.ClaudeConfigDir()}, strings.NewReader("x") // as every run is pinned to ([ClaudeCode.Pins])
			cmd.Stdout, cmd.Stderr = stream, &said
			if err = cmd.Run(); err != nil {
				t.Errorf("the run ended with %v: %s", err, said.String())
			}
			if got := readAt(paths.Home + "/asked"); got != dir+"\nat-its-stop\n" {
				t.Errorf("the hook that asks ran as %q, want once, in %s", got, dir)
			}
			if out := readAt(paths.Stream()); !strings.Contains(out, `{"type":"`+claudeOverEvent+`","result":`+claudeDone+"}") {
				t.Errorf("the run's stream ends with no result of the run the engine ended: %s", out)
			}
			if inHome {
				return
			}
			for _, entry := range namesIn(t, linked) {
				if !slices.Contains(claudeMadeDirs, entry) {
					t.Errorf("the run left %s in the linked directory", entry)
				}
			}
		})
	}
}

// THE SEAT'S SERVERS GO INTO THE STATE THE RUN READS, under every shell a box may have, found before its script
// first runs there and after alike: the home's own, or one the folder holds in that one's place, the older name
// first, as Claude Code takes them. One in a person's folder, or behind a link the script did not make, is none
// of the box's.
//
// Mutations, each red: look in the folder alone; take a link there for the script's; take a person's state;
// call a folder that is a link within the home a person's.
func TestTheServersGoIntoTheStateTheRunReads(t *testing.T) {
	t.Parallel()
	in := func(rel string) func(t *testing.T, paths Paths, linked string) {
		return func(t *testing.T, paths Paths, _ string) { putAt(t, paths.Home+"/"+rel, "{}") }
	}
	theirs := func(rel string) func(t *testing.T, paths Paths, linked string) {
		return func(t *testing.T, paths Paths, linked string) {
			putAt(t, linked+"/"+cmp.Or(rel, "CLAUDE.md"), "{}")
			link(t, linked, paths.ClaudeConfigDir())
		}
	}
	for name, tc := range map[string]struct {
		lies func(t *testing.T, paths Paths, linked string)
		side homeSide
		at   string // under the home, where the box's
	}{
		"no state":                     {in("x"), homeInside, ".claude.json"},
		"the home's":                   {in(".claude.json"), homeInside, ".claude.json"},
		"a folder with none":           {in(".claude/settings.json"), homeInside, ".claude.json"},
		"the folder's":                 {in(".claude/.claude.json"), homeInside, ".claude/.claude.json"},
		"the folder's, the older name": {in(".claude/.config.json"), homeInside, ".claude/.config.json"},
		"a folder linked in the home": {func(t *testing.T, paths Paths, _ string) {
			putAt(t, paths.Home+"/dotfiles/claude/x", "")
			link(t, "dotfiles/claude", paths.ClaudeConfigDir())
		}, homeInside, ".claude.json"},
		"the home's, a link": {func(t *testing.T, paths Paths, linked string) { link(t, linked+"/s.json", paths.ClaudeState()) }, homeLinked, ""},
		"the folder's, a link elsewhere": {func(t *testing.T, paths Paths, linked string) {
			in(".claude/x")(t, paths, linked)
			link(t, linked+"/s.json", paths.ClaudeConfigDir()+"/.claude.json")
		}, homeLinked, ""},
		"a person's folder with none":     {theirs(""), homeInside, ".claude.json"},
		"a person's":                      {theirs(".claude.json"), homeOutside, ""},
		"a person's, the older name":      {theirs(".config.json"), homeOutside, ""},
		"a folder that leads nowhere":     {func(t *testing.T, paths Paths, linked string) { link(t, linked+"/none", paths.ClaudeConfigDir()) }, homeUnknown, ""},
		"a directory in the home's place": {in(".claude.json/x"), homeUnknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inEveryBoxShell(t, func(t *testing.T, argv []string) {
				_, plain, _ := memoryBox(t)
				box := underShellBox{homeBox: asHomeBox(plain), argv: argv}
				paths, want := Paths{Home: t.TempDir()}, ""
				tc.lies(t, paths, filepath.Join(t.TempDir(), "claude"))
				if tc.at != "" {
					want = paths.Home + "/" + tc.at
				}
				for _, when := range []string{"before", "after"} {
					at, side, err := claudeStateAt(t.Context(), box, paths)
					if err != nil || side != tc.side || at != want {
						t.Errorf("%s the script the state is %q, on side %v (%v), want %q on %v", when, at, side, err, want, tc.side)
					}
					if tc.side == homeUnknown {
						return // no run starts there
					}
					dirs, _ := claudeSettled(t, argv, paths, true)
					if reads := dirs[strings.LastIndex(dirs, "|")+1:]; want != "" && reads != want {
						t.Errorf("the run reads %s, and its servers go into %s", reads, want)
					}
				}
			})
		})
	}
}
