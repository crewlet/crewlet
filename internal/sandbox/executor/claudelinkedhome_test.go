package executor_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A CLAUDE CODE RUN OVER A `.claude` LINKED OUT OF THE HOME NEEDS A RELEASE THAT
// KEEPS ITS SIGN-IN THERE, in a box of every backend: an older one, or a link to
// nothing, refuses the question a launch may ask first and the launch itself, each
// naming the directory and neither writing a byte in the home or where the link
// leads, a link standing there and what it leads to included. A release that
// cannot be read is no reason, and neither is an older one over a link that stays
// in the home.
//
// Mutations, each red: ask it of the question alone, or of the launch alone; ask
// it after the launch's clear; pass over an older release, or a link that leads
// nowhere; refuse a release it cannot read; ask the release of every home.
func TestAClaudeRunOverALinkedDirectoryNeedsAReleaseThatSignsInThere(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	const old, printed = "2.1.143 (Claude Code)", `echo '2.1.322 (Claude Code)'; exit 0`
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				in     bool // the link stays in the home, by an absolute path
				gone   bool // nothing stands where the link leads
				linked bool // a file of the directory is itself a link
				prints string
				exit   int
				says   string
			}{
				{name: "an older release", prints: old, says: " leads out of the box's home, and this box runs Claude Code " +
					"2.1.143, older than 2.1.144"},
				{name: "an older release, a link in it", prints: old, linked: true, says: " leads out of the box's home, and"},
				{name: "a link out to nothing", gone: true, prints: "2.1.322 (Claude Code)", says: " is a link the box cannot follow"},
				{name: "a link in it to nothing", in: true, gone: true, prints: "2.1.322 (Claude Code)",
					says: " is a link the box cannot follow"},
				{name: "the oldest release", prints: "2.1.144 (Claude Code)"},
				{name: "no release this reads", prints: "Claude Code, built from source"},
				{name: "no release at all", exit: 3},
				{name: "an older release in the home", in: true, prints: old},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := newLinkedCase(t, executor.ClaudeCodeName, b, b.box(t))
					home, paths := c.box.Home(), executor.PathsFor(c.box)
					bin := paths.BinDir() + "/claude"
					stand := hostFile(t, bin)
					if strings.Count(stand, printed) != 1 {
						t.Fatal("the stand-in prints its release otherwise, so no case sets one")
					}
					writeBoxStandIn(t, c.box, bin, strings.Replace(stand, printed,
						fmt.Sprintf("echo '%s'; exit %d", tc.prints, tc.exit), 1))
					row := linkedEntry{entry: ".claude", file: "CLAUDE.md", own: "Mine.\n"}
					target := c.link(t, []linkedEntry{row}, linkPlace{c.dotfiles(t, tc.in), false}.all)[0].target
					plantFile(t, filepath.Join(target, "settings.json"), "{\"theme\": \"dark\"}\n")
					if tc.gone {
						if err := os.RemoveAll(target); err != nil {
							t.Fatal(err)
						}
					}
					further := t.TempDir()
					if tc.linked {
						plantFile(t, filepath.Join(further, "state.json"), "{\"numStartups\": 3}\n")
						if err := os.Symlink(filepath.Join(further, "state.json"), filepath.Join(target, ".claude.json")); err != nil {
							t.Fatal(err)
						}
					}
					plantFile(t, paths.Stream(), "an earlier run's\n") // which a launch's clear removes
					ask := func() error {
						_, err := c.run.ReadBoxPoint(t.Context(), c.box, sandbox.PointAsk{Release: "2.1.322"})
						return err
					}
					if tc.says == "" {
						if err := ask(); err != nil {
							t.Errorf("the question: %v", err)
						}
						seen := filepath.Join(home, linkedDir, "seen")
						if err := os.RemoveAll(seen); err != nil {
							t.Fatal(err)
						}
						c.ended(t, "the launch", c.run, sandbox.RunRequest{Brief: "work", Placement: c.req.Placement})
						if _, err := os.Stat(seen); err != nil {
							t.Errorf("the launch started no harness (%v): %s", err, hostFile(t, paths.Err()))
						}
						return
					}
					start := func() error {
						_, err := c.run.Start(t.Context(), c.box, c.req)
						return err
					}
					dirs := []string{home, target, further}
					stood := map[string]map[string]string{}
					for _, at := range dirs {
						stood[at] = standsUnder(t, at, at != home)
					}
					for _, step := range []struct {
						name string
						do   func() error
					}{{"the question", ask}, {"the launch", start}} {
						if err := step.do(); err == nil || !strings.Contains(err.Error(), paths.ClaudeConfigDir()+tc.says) {
							t.Errorf("%s answers %v, want it refused with %q", step.name, err, paths.ClaudeConfigDir()+tc.says)
						}
						for _, at := range dirs {
							if now := standsUnder(t, at, at != home); !maps.Equal(now, stood[at]) {
								t.Errorf("%s, refused, changed %s: %.2000s", step.name, at, changedBelow(stood[at], now))
							}
						}
					}
				})
			}
		})
	}
}

// A RUN THAT ENDS AS NOT SIGNED IN OVER A LINKED DIRECTORY'S SIGN-IN SAYS SO ON ITS
// ERROR STREAM, naming its release, where a person reads why it failed.
//
// Mutation, red: leave the end's part out of the run's script.
func TestAClaudeRunNotSignedInOverALinkedDirectorySaysWhy(t *testing.T) {
	t.Parallel()
	runner, box := realBox(t)
	p, linked := executor.PathsFor(box), t.TempDir()
	writeBoxStandIn(t, box, p.BinDir()+"/claude", `#!/bin/sh
case "$1" in --version) echo '2.1.330 (Claude Code)'; exit 0;; esac
echo '{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}'
exit 1
`)
	plantFile(t, filepath.Join(linked, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"sk-ant-placeholder"}}`)
	if err := os.Symlink(linked, p.ClaudeConfigDir()); err != nil {
		t.Fatal(err)
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
	want := "crewlet: Claude Code 2.1.330 did not take the sign-in in " + p.ClaudeConfigDir() + ","
	if said := boxFile(t, box, p.Err()); res.Success || !strings.Contains(said, want) {
		t.Errorf("the run ended with success %v and says %q, want a failure and %q", res.Success, said, want)
	}
}

// A CLAUDE CODE RUN SAYS WHOSE SIGN-IN IT USES WHERE IT IS NOT THE COMPANY'S: its
// `.claude` is a link out of the box and the company set a Claude Code login for the
// seat. Its error stream says it once and its record holds that alone. It says
// nothing where the company set none, where the directory lies in the home, or where
// a key, a token or a cloud goes before any login file, from the environment or a
// settings file of the start directory. A directory in the home whose sign-in file
// is a link was not given the company's login either: the run names that file alike.
//
// Mutations, each red: say it of every linked directory, of any login handed, or of
// a directory in the home; pass over the environment, any settings or a switch
// that is off; write the record before it; say nothing of a link at the file.
func TestAClaudeRunSaysWhoseSignInItUsesWhereItIsNotTheCompanys(t *testing.T) {
	t.Parallel()
	const says = "this box's Claude Code directory is a link out of it, so the run uses the sign-in kept there, not the login the company set for the seat"
	const file = "not given to the run, of the login the company set for the seat: .claude/.credentials.json " +
		"(a link there leads elsewhere, and Claude Code finds what stands where it leads)"
	login := []string{".claude/.credentials.json"}
	settings := sandbox.WorkspaceSubdir + "/.claude/settings"
	for name, tc := range map[string]struct {
		in     bool // `.claude` lies in the home, a directory or a link that stays in it
		link   bool
		file   string // the sign-in file: "" for none, "link", "nowhere" for a link to nothing, "own"
		logins []string
		env    map[string]string
		plant  map[string]string
		says   string
	}{
		"a linked directory and a company login":          {logins: login, says: says},
		"a linked directory and no login":                 {},
		"a linked directory, another's login":             {logins: []string{".codex/auth.json"}},
		"a directory in the home":                         {in: true, logins: login},
		"a link that stays in the home":                   {in: true, link: true, logins: login},
		"its sign-in file a link":                         {in: true, file: "link", logins: login, says: file},
		"its sign-in file a link to nothing":              {in: true, file: "nowhere", logins: login, says: file},
		"its sign-in file a link, no login set":           {in: true, file: "link"},
		"its sign-in file a link, another's login":        {in: true, file: "link", logins: []string{".codex/auth.json"}},
		"its sign-in file in the box":                     {in: true, file: "own", logins: login},
		"a linked directory whose sign-in file is a link": {file: "link", logins: login, says: says},
		"its sign-in file a link beside a token": {in: true, file: "link", logins: login,
			env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "placeholder"}},
		"its sign-in file a link beside a key": {in: true, file: "link", logins: login,
			env: map[string]string{"ANTHROPIC_API_KEY": "placeholder"}},
		"its sign-in file a link, a key its settings fetch": {in: true, file: "link", logins: login,
			plant: map[string]string{".claude/settings.json": `{"apiKeyHelper": "true"}`}},
		"a linked directory whose settings fetch a key": {logins: login, says: says,
			plant: map[string]string{".claude/settings.json": `{"apiKeyHelper": "true"}`}},
		"a token beside the login":           {logins: login, env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "placeholder"}},
		"a key beside the login":             {logins: login, env: map[string]string{"ANTHROPIC_API_KEY": "placeholder"}},
		"a gateway's token beside the login": {logins: login, env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "placeholder"}},
		"an identity beside the login":       {logins: login, env: map[string]string{"ANTHROPIC_IDENTITY_TOKEN_FILE": "/placeholder"}},
		"a cloud beside the login":           {logins: login, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}},
		"a cloud that is off, a tool's key": {logins: login, says: says,
			env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "False", "CLAUDE_CODE_USE_VERTEX": "0", "AWS_ACCESS_KEY_ID": "placeholder"}},
		"a key a checkout's settings fetch": {logins: login,
			plant: map[string]string{settings + ".json": `{"apiKeyHelper": "true"}`}},
		"a token of the local settings": {logins: login,
			plant: map[string]string{settings + ".local.json": "{\n  \"env\": {\n    \"ANTHROPIC_AUTH_TOKEN\" : \"placeholder\"\n  }\n}\n"}},
		"settings that sign nothing in": {logins: login, says: says,
			plant: map[string]string{settings + ".json": `{"env": {"NOTE": "apiKeyHelper"}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := realBox(t)
			p := executor.PathsFor(box)
			writeBoxStandIn(t, box, p.BinDir()+"/claude", `#!/bin/sh
case "$1" in --version) echo '2.1.330 (Claude Code)'; exit 0;; esac
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'
`)
			if !tc.in || tc.link {
				leads := t.TempDir()
				if tc.in {
					leads = filepath.Join(box.Home(), "elsewhere")
					if err := os.Mkdir(leads, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(leads, p.ClaudeConfigDir()); err != nil {
					t.Fatal(err)
				}
			}
			plant(t, box, tc.plant)
			if at := filepath.Join(p.ClaudeConfigDir(), ".credentials.json"); tc.file != "" {
				if err := os.MkdirAll(p.ClaudeConfigDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				kept := filepath.Join(t.TempDir(), "login.json")
				if tc.file == "own" {
					kept = at
				}
				if tc.file != "nowhere" {
					plantFile(t, kept, `{"claudeAiOauth":{"accessToken":"sk-ant-placeholder"}}`)
				}
				if tc.file != "own" {
					if err := os.Symlink(kept, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Logins: tc.logins, Env: tc.env})
			errs, record := boxFile(t, box, p.Err()), boxFile(t, box, p.SessionRecord())
			if !res.Success {
				t.Fatalf("the run failed: %s\n%s", res.Error, errs)
			}
			if !strings.Contains(record, "\nunchecked "+tc.says+"\nrelease ") {
				t.Errorf("the run's record is\n%s\nwant its unchecked line to be %q", record, tc.says)
			}
			var got []string // each line of the error stream that speaks of a login, whole
			for line := range strings.Lines(errs) {
				if strings.Contains(line, "sign-in") || strings.Contains(line, "login") {
					got = append(got, strings.TrimSuffix(line, "\n"))
				}
			}
			var want []string
			if tc.says != "" {
				want = []string{"crewlet: " + tc.says}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the run's error stream says %q of a login, want %q", got, want)
			}
		})
	}
}

// A START ITS SCRIPT REFUSES OVER A LINKED DIRECTORY RECORDS NO SESSION: the box
// could not make a directory of its own, so no harness was asked for the session the
// run was to continue. Its collection says it continued none, where one that did and
// never began its turn counts against that session, and the next start continues it.
//
// Mutation, red: write the record before the script settles the directory.
func TestAClaudeStartRefusedOverALinkedDirectoryRecordsNoSession(t *testing.T) {
	t.Parallel()
	runner, box := sessionBox(t, "2.1.330")
	p := executor.PathsFor(box)
	if err := os.Symlink(t.TempDir(), p.ClaudeConfigDir()); err != nil {
		t.Fatal(err)
	}
	_, ran := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin"})
	if ran.SessionID == "" || !ran.Success {
		t.Fatalf("the first run: %+v\n%s", ran, boxFile(t, box, p.Err()))
	}
	goOn := sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID}
	refuses, started := p.BinDir()+"/ln", filepath.Join(box.Home(), "argv")
	writeBoxStandIn(t, box, refuses, "#!/bin/sh\ncase \"$*\" in *'"+p.ClaudeRunConfig()+"/projects') exit 1 ;; esac\nexec /bin/ln \"$@\"\n")
	if err := errors.Join(os.RemoveAll(p.ClaudeRunConfig()), os.Remove(started)); err != nil {
		t.Fatal(err)
	}
	_, res := runToEnd(t, runner, box, goOn)
	said := boxFile(t, box, p.Err())
	if _, err := os.Stat(started); !os.IsNotExist(err) || !strings.Contains(said, "/projects, so the run does not start\n") {
		t.Fatalf("the script refused no start (%v): %s", err, said)
	}
	if record, err := os.ReadFile(p.SessionRecord()); !os.IsNotExist(err) { //nolint:gosec // the case's own file
		t.Errorf("a start its script refused left the record %q (%v)", record, err)
	}
	if res.Success || res.Continued {
		t.Errorf("a start its script refused is collected as success %v, continued %v, want neither", res.Success, res.Continued)
	}
	if err := os.Remove(refuses); err != nil {
		t.Fatal(err)
	}
	if _, res = runToEnd(t, runner, box, goOn); !res.Continued || !res.Success {
		t.Errorf("the next start has continued %v, success %v, want both:\n%s", res.Continued, res.Success, boxFile(t, box, p.Err()))
	}
}

// standsUnder is what stands below dir, by path: a file's mode and bytes, a link's
// text, another entry's mode, and with times when each last changed; nothing where
// dir does not stand.
func standsUnder(t *testing.T, dir string, times bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return out
	}
	if err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		about := ""
		switch {
		case d.Type().IsRegular():
			raw, readErr := os.ReadFile(at) //nolint:gosec // the case's own files
			about, err = string(raw), readErr
		case d.Type()&fs.ModeSymlink != 0:
			about, err = os.Readlink(at)
		}
		if out[at] = info.Mode().String() + " " + about; times {
			out[at] += " " + info.ModTime().String()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// changedBelow names each path that [standsUnder] reads differently in now than
// in before, with both.
func changedBelow(before, now map[string]string) string {
	var out strings.Builder
	for at, was := range before {
		if is, ok := now[at]; !ok || is != was {
			fmt.Fprintf(&out, "%s was %.200q, is %.200q; ", at, was, is)
		}
	}
	for at, is := range now {
		if _, ok := before[at]; !ok {
			fmt.Fprintf(&out, "%s is new, %.200q; ", at, is)
		}
	}
	return out.String()
}
