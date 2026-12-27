package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// EACH ANSWER THE PUT-BACK'S SCRIPT ACTS ON, what the file is to be beside it, and what is said: a
// change stays, a file that can't be told is the person's own again and what stood there is kept
// beside it, and no answer says a value.
//
// Mutations, each red: answer exitDone for a changed file; take a record that was never finished
// for a whole one; say nothing of a file kept.
func TestSettingsBackAnswersWhatIsToStand(t *testing.T) {
	const none = "-" // no file, no record
	for name, tc := range map[string]struct {
		home, from, launched, now string // DIR in each is the case's own directory
		cut                       bool   // the launch was killed as it wrote the file
		link                      string // where the path led as a link leading nowhere
		code                      int
		out                       string
		said                      string // a piece of what is said, "" for nothing
		kept                      string // what is kept beside the file
	}{
		"the run's alone": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "b = 1\na = 1\n",
			code: exitDone, out: none, kept: none},
		"a value changed": {home: "a = 1 # c\n", from: "a = 1 # c\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2 # c\n", kept: none},
		"none before, and none of it somebody's": {home: none, from: none, launched: "b = 1\n", now: "b = 1\n",
			code: exitDone, out: none, kept: none},
		"none before, and a value added": {home: none, from: none, launched: "b = 1\n", now: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"a run before it left a change": {home: "a = 2\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\nb = 1\nc = 3\n",
			code: exitSettingsOut, out: "a = 2\nc = 3\n", kept: none},
		"a run before it left an entry in a list": {home: "[shell_environment_policy]\nexclude = [\"X\"]\n", from: "[shell_environment_policy]\nexclude = [\"X\", \"E\"]\n",
			launched: "[shell_environment_policy]\nexclude = [\"X\", \"E\", \"R\"]\n", now: "[shell_environment_policy]\nexclude = [\"E\", \"R\", \"N\"]\n",
			code: exitSettingsOut, out: "[shell_environment_policy]\nexclude = [\"E\", \"N\"]\n", kept: none},
		"deleted": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: none,
			code: exitSettingsGone, out: none, kept: none},
		"the run's server edited": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n[mcp_servers.crewlet]\nurl = \"http://twelve\"\n", now: "a = 1\n[mcp_servers.crewlet]\nurl = \"http://twelve\"\nenabled = false\n",
			code: exitDone, out: none, said: "mcp_servers.crewlet", kept: none},
		"a change the comments have no place beside": {home: "t = {a = 1} # c\n", from: "t = {a = 1} # c\n", launched: "[t]\na = 1\n", now: "[t]\na = 2\n",
			code: exitSettingsOut, out: "[t]\n  a = 2\n", said: "but not its comments", kept: none},
		"trust for the home of a run before it": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n", now: "a = 1\n[projects.\"DIR/earlier/x\"]\ntrust_level = \"trusted\"\n",
			code: exitDone, out: none, kept: none},
		"trust for the run's home through a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n", now: "a = 1\n[projects.\"DIR/link/x\"]\ntrust_level = \"trusted\"\n",
			code: exitDone, out: none, kept: none},
		"where a link led nowhere": {home: none, from: none, launched: "b = 1\n", now: "a = 2\nb = 1\n", link: "/dotfiles/none.toml",
			code: exitDone, out: none, said: "was a link to /dotfiles/none.toml", kept: "a = 2\nb = 1\n"},
		"no launch wrote it": {home: "a = 1\nb = 1\n", from: none, launched: none, now: "a = 2\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"it does not read": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = \"twelve-bytes-and-more\"\n", now: "a = 5\nb = \"twelve-bytes-and-more\"\nc = \n",
			code: exitDone, out: none, said: "no longer reads", kept: "a = 5\nb = \"*********************\"\nc = \n"},
		"changed as the launch was cut short": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 7\n", cut: true,
			code: exitDone, out: none, said: "cut short", kept: "a = 7\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
			writeSettings(t, base+settingsRuns, dir+"/earlier\n")
			if err := errors.Join(os.Mkdir(dir+"/home", 0o700), os.Symlink("home", dir+"/link")); err != nil {
				t.Fatal(err)
			}
			for at, text := range map[string]string{base: tc.home, base + ".now": tc.now,
				base + settingsRan + "/from": tc.from, base + settingsRan + "/launched": tc.launched} {
				if text != none {
					writeSettings(t, at, strings.ReplaceAll(text, "DIR", dir))
				}
			}
			if tc.home == none {
				writeSettings(t, base+".none", tc.link)
			}
			if tc.launched != none && !tc.cut {
				writeSettings(t, base+settingsRan+"/whole", "")
			}
			var stderr bytes.Buffer
			// TWICE, as a put-back killed behind the first asks again: the answer is the same, and
			// one file is kept.
			for range 2 {
				stderr.Reset()
				code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
					"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "the box home's config.toml",
					"-out", base + ".out"}, nil, nil, nil, &stderr)
				if !once || code != tc.code {
					t.Fatalf("settings-back = %d (%v), want %d: %s", code, once, tc.code, stderr.String())
				}
			}
			if out := readSettings(base + ".out"); out != tc.out {
				t.Errorf("-out holds %q, want %q", out, tc.out)
			}
			said := stderr.String()
			if (said == "") != (tc.said == "") || !strings.Contains(said, tc.said) || strings.Contains(said, "twelve") {
				t.Errorf("it said %q, want it to say %q and no value", said, tc.said)
			}
			kept, err := filepath.Glob(file + settingsKept + "*")
			if err != nil || (len(kept) == 1) != (tc.kept != none) || len(kept) > 1 {
				t.Fatalf("beside the file are kept %q (%v), want %q", kept, err, tc.kept)
			}
			for _, at := range kept {
				if got := readSettings(at); got != tc.kept {
					t.Errorf("%s holds %q, want %q", at, got, tc.kept)
				}
				if !strings.Contains(said, at) {
					t.Errorf("it said %q, want it to name %s", said, at)
				}
			}
		})
	}
}

// A FILE LARGER THAN ANY SETTINGS IS NOT READ IN PART: its beginning would pass for the whole.
func TestASettingsFileTooLargeIsNotReadInPart(t *testing.T) {
	at := filepath.Join(t.TempDir(), "config.toml")
	writeSettings(t, at, "a = 1\n")
	if err := os.Truncate(at, maxSettingsBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := settingsText(at); err == nil {
		t.Error("a file past the limit was read")
	}
}

// A KEPT FILE THAT WAS CUT SHORT IS FINISHED by the next put-back, and one a person has changed
// since is left as it is.
//
// Mutation: take any file of that name for the one kept.
func TestAKeptSettingsFileCutShortIsFinished(t *testing.T) {
	dir := t.TempDir()
	base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
	writeSettings(t, base, "a = 1\n")
	writeSettings(t, base+".now", "a = 5\nc = \n")
	back := func() {
		t.Helper()
		var stderr bytes.Buffer
		if code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-kept", base,
			"-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "it", "-out", base + ".out"}, nil, nil, nil, &stderr); !once || code != exitDone {
			t.Fatalf("settings-back = %d (%v): %s", code, once, stderr.String())
		}
	}
	back()
	kept, err := filepath.Glob(file + settingsKept + "*")
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept %q (%v), want one file", kept, err)
	}
	for stands, want := range map[string]string{"a = 5": "a = 5\nc = \n", "mine now": "mine now"} {
		writeSettings(t, kept[0], stands)
		if back(); readSettings(kept[0]) != want {
			t.Errorf("the kept file that held %q holds %q, want %q", stands, readSettings(kept[0]), want)
		}
	}
}

func writeSettings(t *testing.T, at, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readSettings is the file at path, "-" where there is none.
func readSettings(at string) string {
	text, err := os.ReadFile(at)
	if err != nil {
		return "-"
	}
	return string(text)
}
