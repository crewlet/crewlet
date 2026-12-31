package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/homesettings"
)

// EACH ANSWER THE PUT-BACK'S SCRIPT ACTS ON, what the file is to be beside it, and what is said: a
// change stays, a file that can't be told is the person's own again and what stood there is kept
// beside it, and no answer says a value.
//
// Mutations, each red: answer exitDone for a changed file; take what was made from a
// half for what was made from the whole; say nothing of a file kept; start a look at the copy an earlier one changed;
// leave what was saved over a link, or where it leads, out of account; say nothing where both changed one entry.
func TestSettingsBackAnswersWhatIsToStand(t *testing.T) {
	const none = "-" // no file, no record
	for name, tc := range map[string]struct {
		home, from, launched, now string // DIR in each is the case's own directory
		cut                       bool   // the launch was killed as it wrote the file
		first                     string // the copy as the launch left it, an earlier look having changed it since
		over                      string // the file as saved over a link to it
		half                      string // what stopped as it wrote the file it was made from
		overHalf                  bool   // as that one may have been
		link                      string // where the path led as a link leading nowhere
		code                      int
		out                       string
		said                      string // a piece of what is said, "" for nothing
		kept                      string // what is kept beside the file
		unsaid                    string // what it must not say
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
			code: exitSettingsOut, out: "[shell_environment_policy]\nexclude = [\"E\", \"N\"]\n",
			said: "older than another change of the same, and counts: shell_environment_policy.exclude", kept: "[shell_environment_policy]\nexclude = [\"X\"]\n"},
		"deleted": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: none,
			code: exitSettingsGone, out: none, kept: none},
		"the run's server edited": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n[mcp_servers.crewlet]\nurl = \"http://twelve\"\n", now: "a = 1\n[mcp_servers.crewlet]\nurl = \"http://twelve\"\nenabled = false\n",
			code: exitDone, out: none, said: "mcp_servers.crewlet", kept: none},
		"a change the comments have no place beside": {home: "t = {a = 1} # c\n", from: "t = {a = 1} # c\n", launched: "[t]\na = 1\n", now: "[t]\na = 2\n",
			code: exitSettingsOut, out: "[t]\n  a = 2\n", said: "but not its comments", kept: none},
		"a change taken back": {home: "a = 2\n", first: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\nb = 1\n# laid anew\n",
			code: exitSettingsOut, out: "a = 1\n", said: "had a comment written into it", kept: none},
		"a key added, then removed": {home: "a = 1\nc = 3\n", first: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 5\nb = 1\n",
			code: exitSettingsOut, out: "a = 5\n", kept: none},
		"a file made, then as launched": {home: "a = 2\n", first: none, from: none, launched: "b = 1\n", now: "b = 1\n# laid anew\n",
			code: exitSettingsGone, out: none, said: "had a comment written into it", kept: none},
		"the same found again": {home: "a = 2\n", first: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n",
			code: exitDone, out: none, kept: none},
		"left empty": {home: "a = 2\n", first: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "",
			code: exitSettingsStood, out: none, said: "was left empty", kept: none},
		"cut within a line": {home: "a = 100\n", from: "a = 100\n", launched: "a = 100\n", now: "a = 1",
			code: exitSettingsStood, out: none, said: "holds only the beginning of what stood there", kept: "a = 1"},
		"saved over a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\nb = 1\n", over: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"saved over a link and at its end": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 2\nc = 1\nb = 1\n", over: "a = 1\nc = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\nc = 2\n", said: ", or has it as it was before. That change was kept there: a", kept: none},
		"added at its end, taken out over a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\nmine = 1\nb = 1\n", over: "a = 1\nb = 1\n",
			code: exitSettingsOut, out: "a = 1\nmine = 1\n", said: "/path.toml was saved over a link to DIR/config.toml, and lacks what was changed there during the run, or has it as it was before. That change was kept there: mine", kept: none},
		"that, with a line of its own": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\nmine = 1\nb = 1\n", over: "a = 1\nd = 4\nb = 1\n",
			code: exitSettingsOut, out: "a = 1\nd = 4\nmine = 1\n", said: "during the run, or has it as it was before. That change was kept there: mine\n", kept: none},
		"one entry in both": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n", over: "a = 3\nb = 1\n",
			code: exitSettingsOut, out: "a = 3\n", said: "What was saved at DIR/path.toml counts. What DIR/config.toml had is DIR/config.toml.crewlet-kept-", kept: "a = 2\nb = 1\n"},
		"one server's fields in both": {home: "[mcp_servers.s]\ncommand = \"c\"\n", from: "[mcp_servers.s]\ncommand = \"c\"\n", launched: "[mcp_servers.s]\ncommand = \"c\"\n",
			now: "[mcp_servers.s]\ncommand = \"c\"\nargs = [\"v\"]\n", over: "[mcp_servers.s]\ncommand = \"c\"\ncwd = \"/d\"\n",
			code: exitSettingsOut, out: "[mcp_servers.s]\ncommand = \"c\"\ncwd = \"/d\"\n", said: "which leads there: mcp_servers.s. What was saved at DIR/path.toml counts", kept: "[mcp_servers.s]\ncommand = \"c\"\nargs = [\"v\"]\n"},
		"a server from a text before its last change": {home: "[mcp_servers.s]\nurl = \"u\"\n", from: "[mcp_servers.s]\ncommand = \"c\"\n", launched: "[mcp_servers.s]\ncommand = \"c\"\n",
			now: "[mcp_servers.s]\ncommand = \"c\"\nargs = [\"v\"]\n", code: exitSettingsOut, out: "[mcp_servers.s]\nargs = [\"v\"]\ncommand = \"c\"\n",
			said: "was saved from a text older than another change of the same, and counts: mcp_servers.s. DIR/config.toml with that other change is ", kept: "[mcp_servers.s]\nurl = \"u\"\n"},
		"the same in both": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n", over: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"removed in one, changed in the other": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\n", now: "c = 1\n", over: "a = 1\nc = 2\n",
			code: exitSettingsOut, out: "c = 2\n", said: "config.toml lacks entries it had before DIR/path.toml was saved over a link to it", kept: "a = 1\nc = 2\n"},
		"deleted at its end, saved over a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: none, over: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"moved from its end over the link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: none, over: "a = 1\nb = 1\n",
			code: exitDone, out: none, kept: none},
		"moved so without the run's": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: none, over: "a = 1\n",
			code: exitDone, out: none, kept: none},
		"made anew over a link": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 1\nc = 1\nb = 1\n", over: "d = 4\n",
			code: exitSettingsOut, out: "a = 1\nc = 1\nd = 4\n", said: "/path.toml was saved over a link to DIR/config.toml: what it holds was added there, and what it lacks was left there, since it may never have held that: a, c", kept: none},
		"a server made anew over a link": {home: "a = 1\n[mcp_servers.s]\ncommand = \"c\"\n", from: "a = 1\n[mcp_servers.s]\ncommand = \"c\"\n", launched: "a = 1\nb = 1\n[mcp_servers.s]\ncommand = \"c\"\n",
			now: "a = 1\nb = 1\n[mcp_servers.s]\ncommand = \"c\"\n", over: "[mcp_servers.s]\ncommand = \"d\"\n", code: exitSettingsOut, out: "a = 1\n[mcp_servers.s]\ncommand = \"d\"\n",
			said: "/path.toml was saved over a link to DIR/config.toml with another server by the name of one there, which it takes the place of: mcp_servers.s", kept: none},
		"an entry gone over a link, another changed at its end": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 2\nc = 1\nb = 1\n", over: "a = 1\nd = 4\n",
			code: exitSettingsOut, out: "a = 2\nd = 4\n", said: "/path.toml was saved over a link to DIR/config.toml, and what it lacks was taken out there. That file as it was before is DIR/config.toml.crewlet-kept-", kept: "a = 2\nc = 1\n"},
		"left empty over a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n", over: "\n",
			code: exitSettingsOut, out: "a = 2\n", said: "/path.toml was left empty", unsaid: "was kept there", kept: none},
		"left empty where the link leads": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "", over: "a = 2\nb = 1\n",
			code: exitSettingsOver, out: "a = 2\n", said: "config.toml was left empty", kept: none},
		"trust for the home of a run before it": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n", now: "a = 1\n[projects.\"DIR/earlier/x\"]\ntrust_level = \"trusted\"\n",
			code: exitDone, out: none, kept: none},
		"trust for the run's home through a link": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\n", now: "a = 1\n[projects.\"DIR/link/x\"]\ntrust_level = \"trusted\"\n",
			code: exitDone, out: none, kept: none},
		"where a link led nowhere": {home: none, from: none, launched: "b = 1\n", now: "a = 2\nb = 1\n", link: "/dotfiles/none.toml",
			code: exitDone, out: none, said: "was a link to /dotfiles/none.toml", kept: "a = 2\nb = 1\n"},
		"no launch wrote it": {home: "a = 1\nb = 1\n", from: none, launched: none, now: "a = 2\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"it does not read": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = \"twelve-bytes-and-more\"\n", now: "a = 5\nb = \"twelve-bytes-and-more\"\nc = \n",
			code: exitSettingsStood, out: none, said: "no longer reads", kept: "a = 5\nb = \"*********************\"\nc = \n"},
		"changed as the launch was cut short": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 7\n", cut: true,
			code: exitSettingsStood, out: none, said: "was changed while a run was writing it", kept: "a = 7\n"},
		"as it was, the launch cut short before it wrote": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 1\n", cut: true,
			code: exitDone, out: none, kept: none},
		"made from a put-back's half": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 1\nd = 4\n", half: "put-back",
			code: exitSettingsStood, out: none, said: "was changed after a put-back of it had been cut short", kept: "a = 1\nd = 4\n"},
		"made from either's half": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 1\nd = 4\n", half: "write",
			code: exitSettingsStood, out: none, said: "was changed after a write of it had been cut short", kept: "a = 1\nd = 4\n"},
		"made from a half over a link": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 1\nc = 1\nb = 1\n", over: "a = 1\nd = 4\n", overHalf: true,
			code: exitSettingsStood, out: none, said: "/path.toml may have been saved from a file only half written", kept: "a = 1\nd = 4\n"},
		"made from a half over a link, another changed at its end": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\nb = 1\n", now: "a = 2\nc = 1\nb = 1\n", over: "a = 1\nd = 4\n", overHalf: true,
			code: exitSettingsOut, out: "a = 2\nc = 1\n", said: "/path.toml may have been saved from a file only half written", kept: "a = 1\nd = 4\n"},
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
			if tc.over != "" {
				at := base + settingsRan + "/" + settingsOver + "1"
				for name, text := range map[string]string{"path": dir + "/path.toml\n", "text": tc.over, "launched": tc.launched, "from": tc.from} {
					writeSettings(t, at+"/"+name, text)
				}
				if tc.overHalf {
					writeSettings(t, at+"/"+settingsHalf, "")
				}
			}
			if tc.cut {
				tc.half = "launch"
			}
			switch tc.first {
			case "":
			case none:
				writeSettings(t, base+settingsRan+"/"+settingsNoFirst, "")
			default:
				writeSettings(t, base+settingsRan+"/"+settingsFirst, tc.first)
			}
			var stderr bytes.Buffer
			// TWICE, as a put-back killed behind the first asks again: the answer is the same, and
			// one file is kept.
			for range 2 {
				stderr.Reset()
				code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
					"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "the box home's config.toml",
					"-half", tc.half, "-out", base + ".out"}, nil, nil, nil, &stderr)
				if !once || code != tc.code {
					t.Fatalf("settings-back = %d (%v), want %d: %s", code, once, tc.code, stderr.String())
				}
			}
			if out := readSettings(base + ".out"); out != tc.out {
				t.Errorf("-out holds %q, want %q", out, tc.out)
			}
			said := strings.ReplaceAll(stderr.String(), dir, "DIR")
			if (said == "") != (tc.said == "") || !strings.Contains(said, tc.said) || strings.Contains(said, "twelve") {
				t.Errorf("it said %q, want it to say %q and no value", said, tc.said)
			}
			if tc.unsaid != "" && strings.Contains(said, tc.unsaid) {
				t.Errorf("it said %q, want nothing of %q", said, tc.unsaid)
			}
			kept, err := filepath.Glob(dir + "/*.toml" + settingsKept + "*")
			if err != nil || (len(kept) == 1) != (tc.kept != none) || len(kept) > 1 {
				t.Fatalf("beside the file are kept %q (%v), want %q", kept, err, tc.kept)
			}
			for _, at := range kept {
				if got := readSettings(at); got != tc.kept {
					t.Errorf("%s holds %q, want %q", at, got, tc.kept)
				}
				if !strings.Contains(stderr.String(), at) {
					t.Errorf("it said %q, want it to name %s", said, at)
				}
			}
			for _, at := range append(kept, base+".out") {
				if info, err := os.Stat(at); err == nil && info.Mode().Perm() != 0o600 {
					t.Errorf("%s is %v, want it closed to others until its reader opens it", at, info.Mode().Perm())
				}
			}
		})
	}
}

// A FILE SAVED OVER A LINK AFTER ANOTHER THAT WAS TAKEN UP goes on top of that one: what it took out of it stays out, what a
// file made anew lacks stays and is named, and so is what it changed that was changed where the link leads meanwhile, or
// that it has as it was, each path by its last save. One saved over ANOTHER link to the file knew of neither, and
// stands beside them, whichever is read first.
//
// Mutations, each red: take the two side by side; say nothing of a change it didn't know; name what an earlier save at the
// path lacked.
func TestASaveAfterAnotherGoesOnTopOfIt(t *testing.T) {
	const (
		home  = "a = 1\nc = 1\n"
		ran   = home + "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
		first = "k = 1\n" + ran
	)
	for name, tc := range map[string]struct{ now, second, out, said string }{
		"one line more":              {ran, "m = 1\n" + first, "a = 1\nc = 1\nk = 1\nm = 1\n", ""},
		"the first's line taken out": {ran, "m = 1\n" + ran, "a = 1\nc = 1\nm = 1\n", ""},
		"nothing of the first's":     {ran, ran, home, ""},
		"made anew":                  {ran, "m = 1\n", "a = 1\nc = 1\nk = 1\nm = 1\n", "it may never have held that: a, c, k"},
		"left empty":                 {ran, "\n", "a = 1\nc = 1\nk = 1\n", "was left empty"},
		"changed where it leads too": {strings.Replace(ran, "a = 1", "a = 2", 1), strings.Replace(first, "a = 1", "a = 3", 1), "a = 3\nc = 1\nk = 1\n", "which leads there: a. What was saved at DIR/path.toml counts"},
		"another entry there":        {strings.Replace(ran, "c = 1", "c = 2", 1), strings.Replace(first, "a = 1", "a = 3", 1), "a = 3\nc = 2\nk = 1\n", "That change was kept there: c"},
		"that entry so in the last":  {strings.Replace(ran, "c = 1", "c = 2", 1), strings.Replace(first, "c = 1", "c = 2", 1), "a = 1\nc = 2\nk = 1\n", ""},
	} {
		for _, other := range []string{"", "0", "2"} { // the other link's save, read before that second one or after
			dir := t.TempDir()
			base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
			at := base + settingsRan + "/"
			over := at + settingsOver
			records := map[string]string{base: home, base + ".now": tc.now, at + "launched": ran, at + "from": home, at + "whole": "",
				over + "0.1/path": dir + "/path.toml\n", over + "0.1/text": first, over + "0.1/launched": ran, over + "0.1/from": home,
				over + "1/path": dir + "/path.toml\n", over + "1/text": tc.second, over + "1/launched": first, over + "1/from": first,
				over + "1/" + settingsSeen: first, over + "1/" + settingsAfter: ""}
			want := tc.out
			if other != "" {
				records[over+other+"/path"], records[over+other+"/text"] = dir+"/other.toml\n", "q = 1\n"+ran
				records[over+other+"/launched"], records[over+other+"/from"] = ran, home
				want += "q = 1\n"
			}
			for path, text := range records {
				writeSettings(t, path, text)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
				"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			out, said, others := readSettings(base+".out"), "", ""
			for line := range strings.Lines(strings.ReplaceAll(stderr.String(), dir, "DIR")) {
				if strings.Contains(line, "DIR/other.toml was saved over") { // of that one alone
					others += line
				} else {
					said += line
				}
			}
			if stood := other != "" && strings.Contains(tc.now, "c = 2"); stood != strings.HasSuffix(others, "kept there: c\n") || !stood && others != "" {
				t.Errorf("%s, another link's save %q: of that one it said %q", name, other, others)
			}
			if out == "-" { // it is as the copy
				out = home
			}
			lines := strings.SplitAfter(out, "\n")
			slices.Sort(lines)
			if !once || code == exitError || code == exitSettingsHeld || strings.Join(lines, "") != want || (said == "") != (tc.said == "") || !strings.Contains(said, tc.said) {
				t.Errorf("%s, another link's save %q: it answered %d (%v), giving\n%s\nwant\n%s\nit said %q, want it to say %q", name, other, code, once, out, want, said, tc.said)
			}
		}
	}
}

// OF SAVES AT TWO LINKS OF ONE WAY THE LATER COUNTS where both its times say so, and where that can't be told the text at the link
// nearer the home's path. The other is kept whole, but where it only took out what counts. What was changed further on
// and that text lacks stays, and is named: it may never have held it.
//
// Mutations, each red: go by one of the two times; take them as they lie in the directory; keep nothing; keep what
// was only taken out; take what the nearer lacks for taken out; say nothing of it.
func TestOfSavesAtTwoLinksTheLaterCounts(t *testing.T) {
	const (
		home   = "a = 1\nc = 1\n"
		ran    = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
		counts = "files were saved over the links at DIR/%s and DIR/%s, both to DIR/config.toml, and each changed: a. What DIR/%s has counts"
		had    = ". What DIR/%s had is DIR/config.toml.crewlet-kept-"
	)
	nearer, further := "1\n200 200\n", "0\n100 100\n"
	for name, tc := range map[string]struct{ path, middle, pathWhen, middleWhen, out, said, kept string }{
		"the nearer later":               {"a = 20\nc = 1\n", "a = 10\nc = 1\n", nearer, further, "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"the further later":              {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n100 100\n", "0\n200 200\n", "a = 10\nc = 1\n", fmt.Sprintf(counts, "path", "middle", "middle") + fmt.Sprintf(had, "path"), "a = 20\nc = 1\n"},
		"one second":                     {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n100 100\n", "0\n100 100\n", "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"a kept time":                    {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n50 200\n", further, "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"a kept time at the further":     {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n100 100\n", "0\n50 200\n", "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"no times":                       {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n", "0\n", "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"another program's answer":       {"a = 20\nc = 1\n", "a = 10\nc = 1\n", "1\n  File: x\n", further, "a = 20\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path") + fmt.Sprintf(had, "middle"), "a = 10\nc = 1\n"},
		"taken out, then written":        {"a = 7\nc = 1\n", "c = 1\n", nearer, further, "a = 7\nc = 1\n", fmt.Sprintf(counts, "middle", "path", "path"), ""},
		"added, then taken out":          {"a = 1\nc = 1\nz = 1\n", "a = 1\nb = 1\nc = 1\n", nearer, further, "a = 1\nb = 1\nc = 1\nz = 1\n", "LACKS b", ""},
		"added further, the times alike": {"a = 1\nc = 1\nz = 1\n", "a = 1\nb = 1\nc = 1\n", "1\n100 100\n", "0\n100 100\n", "a = 1\nb = 1\nc = 1\nz = 1\n", "LACKS b", ""},
		"added further, later":           {"a = 1\nc = 1\nz = 1\n", "a = 1\nb = 1\nc = 1\n", "1\n100 100\n", "0\n200 200\n", "a = 1\nb = 1\nc = 1\nz = 1\n", "", ""},
		"the same at both":               {"a = 5\nc = 1\n", "a = 5\nc = 1\n", "1\n100 100\n", "0\n100 100\n", "a = 5\nc = 1\n", "", ""},
	} {
		for _, first := range []string{"path", "middle"} { // how the two lie in the directory
			dir := t.TempDir()
			base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
			at := base + settingsRan + "/"
			records := map[string]string{base: home, base + ".now": home + ran, at + "launched": home + ran, at + "from": home, at + "whole": ""}
			for link, texts := range map[string][2]string{"path": {tc.path, tc.pathWhen}, "middle": {tc.middle, tc.middleWhen}} {
				over := at + settingsOver + "2/"
				if link == first {
					over = at + settingsOver + "1/"
				}
				records[over+"path"], records[over+"text"] = dir+"/"+link+"\n", texts[0]+ran
				records[over+"launched"], records[over+"from"], records[over+settingsWhen] = home+ran, home, texts[1]
			}
			for path, text := range records {
				writeSettings(t, path, text)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
				"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			said, want := strings.ReplaceAll(stderr.String(), dir, "DIR"), tc.said
			if entry, lacks := strings.CutPrefix(want, "LACKS "); lacks {
				want = "DIR/path was saved over a link to DIR/middle, and lacks what was changed there, or has it as it was before. That change was kept in DIR/config.toml: " + entry
			}
			lines := strings.SplitAfter(readSettings(base+".out"), "\n")
			slices.Sort(lines)
			if !once || code != exitSettingsOut || strings.Join(lines, "") != tc.out || (said == "") != (want == "") || !strings.Contains(said, want) {
				t.Errorf("%s, the %s read first: it answered %d (%v), giving\n%s\nwant\n%s\nit said %q, want it to say %q", name, first, code, once, strings.Join(lines, ""), tc.out, said, want)
			}
			kept, _ := filepath.Glob(file + settingsKept + "*")
			if len(kept) != len(tc.kept)/max(len(tc.kept), 1) || len(kept) == 1 && (!strings.HasPrefix(readSettings(kept[0]), tc.kept) || strings.Contains(readSettings(kept[0]), "crewlet_rt1")) {
				t.Errorf("%s, the %s read first: kept %q, want %q", name, first, kept, tc.kept)
			}
		}
	}
}

// THE FILE A LINK LEADS TO IS ONE OF THE TEXTS: what was saved there counts where it was saved later than what was saved over the
// link. The other is kept beside it, without the run's own entries: a harness may have written the later last, for something else.
//
// Mutations, each red: have the path's count whatever came last; go by the file as it stands, not by the times noted; keep nothing
// of what it outdoes; keep a text as it was saved; keep one with the run's address in it.
func TestTheFileALinkLeadsToIsOneOfTheTexts(t *testing.T) {
	const (
		home = "a = 1\nc = 1\n"
		ran  = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
		both = "config.toml was changed during the run, and so was the file saved over the link at DIR/path, which leads there: a. "
		file = both + "What DIR/config.toml itself had counts. What DIR/path had is DIR/config.toml.crewlet-kept-"
		path = both + "What was saved at DIR/path counts"
	)
	for name, tc := range map[string]struct{ now, over, fileWhen, overWhen, out, said, kept string }{
		"the file later":        {"a = 20\nc = 1\n" + ran, "a = 10\nc = 1\n" + ran, "200 200\n", "0\n100 100\n", "a = 20\nc = 1\n", file, "a = 10\nc = 1\n"},
		"the file earlier":      {"a = 20\nc = 1\n" + ran, "a = 10\nc = 1\n" + ran, "100 100\n", "0\n200 200\n", "a = 10\nc = 1\n", path + ". What DIR/config.toml had is DIR/config.toml.crewlet-kept-", "a = 20\nc = 1\n"},
		"one second":            {"a = 20\nc = 1\n" + ran, "a = 10\nc = 1\n" + ran, "100 100\n", "0\n100 100\n", "a = 10\nc = 1\n", path + ". What DIR/config.toml had is DIR/config.toml.crewlet-kept-", "a = 20\nc = 1\n"},
		"no times of the file":  {"a = 20\nc = 1\n" + ran, "a = 10\nc = 1\n" + ran, "", "0\n100 100\n", "a = 10\nc = 1\n", path + ". What DIR/config.toml had is DIR/config.toml.crewlet-kept-", "a = 20\nc = 1\n"},
		"taken out there later": {"c = 1\n" + ran, "a = 10\nc = 1\n" + ran, "200 200\n", "0\n100 100\n", "c = 1\n", file, "a = 10\nc = 1\n"},
		"different entries":     {"a = 20\nc = 1\n" + ran, "a = 20\nc = 3\n" + ran, "200 200\n", "0\n100 100\n", "a = 20\nc = 3\n", "", ""},
	} {
		dir := t.TempDir()
		base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
		at, launched := base+settingsRan+"/", home+ran
		records := map[string]string{base: home, base + ".now": tc.now, base + settingsTimes: tc.fileWhen, at + "launched": launched, at + "from": home, at + "whole": "",
			at + settingsOver + "1/path": dir + "/path\n", at + settingsOver + "1/text": tc.over, at + settingsOver + "1/launched": launched, at + settingsOver + "1/from": home,
			at + settingsOver + "1/" + settingsWhen: tc.overWhen}
		for path, text := range records {
			writeSettings(t, path, text)
		}
		writeSettings(t, file, tc.now) // written just now, which says nothing
		var stderr bytes.Buffer
		code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
			"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
		out, said := readSettings(base+".out"), strings.ReplaceAll(stderr.String(), dir, "DIR")
		if !once || code != exitSettingsOut || out != tc.out || (said == "") != (tc.said == "") || !strings.Contains(said, tc.said) || strings.Contains(said, "crewlet_rt") || strings.Contains(said, `ti\`) || tc.kept != "" && !strings.Contains(said, settingsLess+"\n") {
			t.Errorf("%s: it answered %d (%v), giving\n%s\nwant\n%s\nit said %q, want it to say %q", name, code, once, out, tc.out, said, tc.said)
		}
		kept, _ := filepath.Glob(file + settingsKept + "*")
		if len(kept) != len(tc.kept)/max(len(tc.kept), 1) {
			t.Errorf("%s: kept %q, want %q", name, kept, tc.kept)
			continue
		}
		for _, at := range kept {
			info, err := os.Stat(at)
			if got := readSettings(at); err != nil || info.Mode().Perm() != 0o600 || !strings.HasPrefix(got, tc.kept) || strings.Contains(got, "crewlet_rt1") {
				t.Errorf("%s: kept %q (%v, %v), want %q closed to others and nothing of the run's", name, got, info, err, tc.kept)
			}
		}
	}
}

// A FILE WITH A TYPO IS KEPT WITHOUT THE RUN'S OWN, and the line says so: a word a launch wrote that anybody writes stays in it.
//
// Mutations, each red: say nothing of what it lacks; star out a word of a few letters.
func TestAMistypedFileIsKeptWithoutTheRunsOwn(t *testing.T) {
	dir := t.TempDir()
	base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
	const home, ran = "a = 1\n", "a = 1\n[mcp_servers.docs.env]\nLOG_LEVEL = \"info\"\nAT = \"made/up/address\"\n"
	at := base + settingsRan + "/"
	for path, text := range map[string]string{base: home, base + ".now": "k1 = 1\n" + ran + "own = = 2\n", at + "launched": ran, at + "from": home, at + "whole": ""} {
		writeSettings(t, path, text)
	}
	writeSettings(t, file, readSettings(base+".now"))
	var stderr bytes.Buffer
	code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
		"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
	kept, _ := filepath.Glob(file + settingsKept + "*")
	if !once || code != exitSettingsStood || len(kept) != 1 || !strings.HasSuffix(stderr.String(), ", without what was the run's\n") {
		t.Fatalf("it answered %d (%v), keeping %q and saying %q, want one kept and what it lacks said", code, once, kept, stderr.String())
	}
	want := "k1 = 1\na = 1\n[mcp_servers.docs.env]\nLOG_LEVEL = \"info\"\nAT = \"***************\"\nown = = 2\n"
	if got := readSettings(kept[0]); got != want {
		t.Errorf("kept\n%s\nwant\n%s", got, want)
	}
}

// WHAT ANY TEXT CHANGED IS IN THE FILE, OR THAT TEXT IS KEPT WHOLE AND NAMED, whatever was saved where and in which order: the file a
// link leads to, held by a run, changed while none held it, or before another run launched, and what was saved over two links to it. What a text took out is gone,
// or named.
//
// Mutations, each red: ask nothing at the end; ask of the saves over the links alone; ask of the file alone. And WITH ANY ONE STEP OF
// THE MERGE TAKEN OUT IT STAYS GREEN, since the check goes by the texts: one save's change not applied, the file's own not applied,
// the last entry of a table given back, or every plain entry.
func TestWhatAnyTextChangedIsThereOrKept(t *testing.T) {
	t.Parallel()
	const (
		own = "a = 1\n[t]\nx = 1\n"
		ran = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
	)
	texts := []struct{ text, line, path string }{ // what each has that the home's own has not, or, with no line, lacks
		{own, "", ""},
		{"a = 10\n[t]\nx = 1\n", "a = 10\n", "a"},
		{"a = 20\n[t]\nx = 1\n", "a = 20\n", "a"},
		{"[t]\nx = 1\n", "", "a"},
		{"a = 1\n[t]\n", "", "t.x"},
		{"a = 1\n[t]\nx = 1\ny = 1\n", "y = 1\n", "t.y"},
	}
	lacks := map[string]string{"a": "a = ", "t.x": "x = "}
	dir, n := t.TempDir(), 0
	for _, when := range []string{"during the run", "while none held it", "before another launch"} { // the file was changed
		for _, times := range [][3]string{{"100 100", "200 200", "300 300"}, {"300 300", "200 200", "100 100"}, {"", "", ""}} {
			for f := range texts {
				for p := range texts {
					for m := range texts {
						n++
						root := filepath.Join(dir, strconv.Itoa(n))
						base, file := filepath.Join(root, "base"), filepath.Join(root, "config.toml")
						at := base + settingsRan + "/"
						records := map[string]string{base: own, base + ".now": texts[f].text + ran, at + "launched": own + ran, at + "from": own}
						now := base + ".now"
						switch when {
						case "while none held it":
							records = map[string]string{base: texts[f].text, base + ".now": texts[f].text, at + "launched": texts[f].text, at + "from": texts[f].text, at + settingsWord: own}
						case "before another launch":
							records, now = map[string]string{base: texts[f].text, at + "launched": texts[f].text + ran, at + "from": texts[f].text}, ""
						}
						records[at+"whole"], records[base+settingsTimes] = "", times[0]
						for i, saved := range []int{p, m} {
							over := at + settingsOver + strconv.Itoa(i+1) + "/"
							records[over+"path"], records[over+"text"] = root+"/link"+strconv.Itoa(i+1)+"\n", texts[saved].text+ran
							records[over+"launched"], records[over+"from"], records[over+settingsWhen] = own+ran, own, strconv.Itoa(1-i)+"\n"+times[i+1]
						}
						for path, text := range records {
							writeSettings(t, path, text)
						}
						var stderr bytes.Buffer
						code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(root, "home"),
							"-base", base, "-kept", base, "-none", base + ".none", "-now", now, "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
						out, said := readSettings(base+".out"), stderr.String()
						if out == "-" { // it is as the copy
							out = records[base]
						}
						kept := ""
						for _, at := range keptBy(t, file) {
							if strings.Contains(said, at) {
								kept += "|" + readSettings(at)
							}
						}
						for _, i := range []int{f, p, m} {
							one := texts[i]
							there := one.path == "" || one.line != "" && (strings.Contains(out, one.line) || strings.Contains(kept, "|"+one.text)) ||
								one.line == "" && (!strings.Contains(out, lacks[one.path]) || strings.Contains(said, ": "+one.path))
							if !once || code != exitDone && code != exitSettingsOut || !there {
								t.Errorf("changed %s, the times %q, the texts %d, %d and %d: it answered %d, giving\n%s\nwithout the change of %q; kept %q; said %q", when, times, f, p, m, code, out, one.text, kept, said)
							}
						}
					}
				}
			}
		}
	}
}

// A FILE CUT SHORT AFTER A SAVE OVER A LINK TO IT TAKES NOTHING OF THAT SAVE ALONG. Where no run held it by then, it is as it was before, with the
// save's change, the short text beside it; where a run launched on it so, it stays short and the save is whole beside it. One that lacks whole
// entries alone may be somebody's removal: it stands, and the save is kept too, but where that lacks them as well.
//
// Mutations, each red: go by a short file as it stands; take one that lacks whole entries for one cut short; keep nothing beside one that stands so;
// take a file with a change above the cut for a whole one; ask of what was cut before the run alone; keep a save that lacks the same;
// keep nothing once a launch on a file that does not read is on record.
func TestAFileCutShortTakesNoSaveOverItsLinkAlong(t *testing.T) {
	t.Parallel()
	const (
		server = "[mcp_servers.srv]\ncommand = \"x\"\nargs = [\"y\"]\n"
		own    = "a = 100\nb = 1\n" + server
		saved  = "a = 100\nb = 1\nk = 5\n" + server
		ran    = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
	)
	inside := strings.TrimSuffix(own, "args = [\"y\"]\n")
	for name, tc := range map[string]struct {
		file, out     string // what the file is to have, no run having held it since, "-" as it stands
		held, heldOut string // what is kept where one launched on it, and what it is to have then
		over          string // what was saved over the link
	}{
		"does not read":                   {"a = 100\nb =", saved, saved, "-", saved},
		"empty":                           {"", saved, saved, "k = 5", saved},
		"inside a value":                  {"a = 1", saved, saved, "k = 5", saved},
		"inside a server":                 {inside, saved, saved, "k = 5", saved},
		"its last server gone":            {"a = 100\nb = 1\n", "a = 100\nb = 1\nk = 5\n", saved, "k = 5", saved},
		"more of it gone":                 {"a = 100\n", "a = 100\nk = 5\n", saved, "k = 5", saved},
		"more of it gone, below a change": {"a = 100\nz = 7\n", "a = 100\nz = 7\nk = 5\n", saved, "k = 5", saved},
		"gone from both":                  {"a = 100\nb = 1\n", "a = 100\nb = 1\nk = 5\n", "", "k = 5", "a = 100\nb = 1\nk = 5\n"},
	} {
		for _, held := range []string{"", "by a run", "by a run, the path given on to it",
			"by a run, the path given on to it, another's launch on it on record", "by the run it was cut during"} {
			if strings.Contains(held, "during") && !strings.Contains(name, "below a change") {
				continue // that one is told by itself ([homesettings.ErrCut])
			}
			dir := t.TempDir()
			base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
			at := base + settingsRan + "/"
			over := at + settingsOver + "1/"
			records := map[string]string{base: tc.file, at + "launched": tc.file, at + "from": tc.file, at + "whole": "", base + settingsTimes: "200 200\n",
				over + "path": dir + "/path\n", over + "text": tc.over + ran, over + "launched": own + ran, over + "from": own, over + settingsWhen: "0\n100 100\n"}
			now, kept := "", tc.file
			if strings.Contains(name, "gone") {
				kept = tc.held
			}
			if held != "" {
				now, kept = base+".now", tc.held
				if strings.Contains(held, "given on") { // held to what the file had as the path was a file of another run's
					records[over+"text"], records[over+"launched"], records[over+settingsSeen] = tc.over, own, ""
				}
				records[at+"launched"], records[now] = tc.file+"\n"+ran, tc.file+"\n"+ran
				if strings.Contains(held, "on record") {
					records[base+settingsWrites+"/1/from"], records[base+settingsWrites+"/1/launched"] = tc.file, tc.file+"\n"+ran
				}
				if strings.Contains(held, "during") {
					records[base], records[at+"launched"], records[at+"from"] = own, own+ran, own
				}
			} else {
				records[at+settingsWord] = own
			}
			for path, text := range records {
				writeSettings(t, path, text)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
				"-base", base, "-kept", base, "-none", base + ".none", "-now", now, "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			out, said, beside := readSettings(base+".out"), stderr.String(), keptBy(t, file)
			if right := out == tc.out; !once || code == exitError || code == exitSettingsHeld || held == "" && !right ||
				held != "" && (!strings.Contains(out, tc.heldOut) || strings.Contains(out, "crewlet_rt1")) {
				t.Errorf("%s, held %q: it answered %d, giving\n%s\nit said %q", name, held, code, out, said)
			}
			if (kept == "" && name != "empty") != (said == "") || strings.Contains(said, "something else now") || strings.Contains(said, "lacks entries") != (kept != "" && strings.Contains(name, "gone")) || len(beside) != min(len(kept), 1) {
				t.Errorf("%s, held %q: kept %q; it said %q", name, held, beside, said)
				continue
			}
			for _, at := range beside {
				if text := readSettings(at); !strings.HasPrefix(text, kept) || !strings.Contains(said, at) || strings.Contains(text, "crewlet_rt1") {
					t.Errorf("%s, held %q: kept\n%s\nwant\n%s\nnamed, and nothing of the run's; it said %q", name, held, text, kept, said)
				}
			}
		}
	}
}

// A SAVE MADE FROM A FILE CUT SHORT LEAVES WHAT BOTH LACK BESIDE THE FILE, as it was before the cut, and named by entry, never by value: a part of
// a server, or of a value. Nothing is kept so where the save was made from the whole file, or took out what the cut had not touched, or none was cut.
//
// Mutations, each red: say nothing of what both lack; ask it of a file that was not cut; ask it of whole entries alone; go by what the save lacks,
// whatever the cut touched; go by the home's own as it was before the file's changes.
func TestASaveMadeFromAFileCutShortKeepsWhatThatHad(t *testing.T) {
	t.Parallel()
	const (
		value = "secret-of-theirs"
		last  = "[mcp_servers.srv]\ncommand = \"x\"\nargs = [\"" + value + "\"]\n"
		first = last + "[z]\nb = 100\n"
		ran   = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
	)
	part := func(text string) string { return strings.Replace(text, "args = [\""+value+"\"]\n", "", 1) }
	for name, tc := range map[string]struct {
		own, now, saved, out string
		lacks                string // what the file as it was before is named for, "" for none kept
		earlier              string // what an earlier look took up of the file
	}{
		"a server's part":                         {"a = 1\n" + last, "a = 1\n" + part(last), "k = 1\na = 1\n" + part(last), "k = 1", "mcp_servers.srv", ""},
		"a value's part":                          {"k = 1\n" + first, "k = 1\n" + strings.TrimSuffix(first, "00\n"), "k = 2\n" + strings.TrimSuffix(first, "00\n") + "\n", "k = 2", "z.b", ""},
		"a server's part, another change before":  {"a = 1\n" + last, "a = 1\n" + part(last), "k = 1\na = 1\n" + part(last), "a = 5", "mcp_servers.srv", "a = 5\n" + last},
		"a server's part, the save's own changed": {"a = 1\n" + last, "a = 1\n" + part(last), "a = 1\n" + strings.Replace(last, value, "new", 1), "\"new\"", "mcp_servers.srv", ""},
		"the save made from the whole":            {"a = 1\n" + last, "a = 1\n" + part(last), "k = 1\na = 1\n" + last, "k = 1", "", ""},
		"taken out where the cut touched nothing": {first, strings.TrimSuffix(first, "00\n"), part(first), "b = 100", "", ""},
		"taken out, nothing cut":                  {"a = 1\n" + last, "a = 1\n" + last + ran, "a = 1\n" + part(last), "a = 1", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base, file := dir+"/base", dir+"/config.toml"
			at := base + settingsRan + "/"
			over, whole := at+settingsOver+"1/", tc.own
			if tc.earlier != "" {
				whole = tc.earlier
				writeSettings(t, at+settingsLast, whole+ran)
			}
			for path, text := range map[string]string{base: tc.own, base + ".now": tc.now, at + "launched": tc.own + ran, at + "from": tc.own, base + settingsTimes: "200 200\n",
				over + "path": dir + "/path\n", over + "text": tc.saved + ran, over + "launched": tc.own + ran, over + "from": tc.own, over + settingsWhen: "0\n300 300\n"} {
				writeSettings(t, path, text)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir + "/home",
				"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			said, out := stderr.String(), readSettings(base+".out")
			if !once || code == exitError || code == exitSettingsHeld || !strings.Contains(out, tc.out) || strings.Contains(said, value) {
				t.Fatalf("it answered %d, giving\n%s\nand said %q", code, out, said)
			}
			var kept string
			for _, one := range keptBy(t, file) {
				if readSettings(one) == whole {
					kept = one
				}
			}
			if named := settingsGivenBack + ", but for"; (kept != "") != (tc.lacks != "") || strings.Contains(said, named) != (tc.lacks != "") ||
				!strings.Contains(said, "holds otherwise or not at all: "+tc.lacks+". That file as it was before is "+kept) && tc.lacks != "" {
				t.Errorf("the file as it was before is kept as %q, and it said %q, the file being\n%s\nwant it for %q", kept, said, out, tc.lacks)
			}
		})
	}
}

// A TEXT THAT DOES NOT COUNT IS KEPT IN THE HOME WHERE ITS DIRECTORY TAKES NO NEW FILE of its name, and named; where neither does,
// NOTHING CHANGES, the answer saying which file stays, why, and what would help: it stands nowhere else.
//
// Mutations, each red: answer as if it were kept; go on for a closed directory alone; look nowhere but beside the file.
func TestATextWithNoPlaceBesideItsFileIsKeptInTheHome(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	const first, long = "a = 1\n", "a = 1\nz = 100\n"
	for name, tc := range map[string]struct {
		own, now, over, later, link string // later is saved at over's path after it
		kept                        []string
		code                        int
	}{
		"does not read":              {now: "a = 5\nc = \n", kept: []string{"a = 5\nc = \n"}, code: exitSettingsStood},
		"cut within a line":          {now: "a = 1\nb", kept: []string{"a = 1\nb"}, code: exitSettingsStood},
		"one entry in both":          {now: "a = 2\nb = 1\n", over: "a = 3\nb = 1\n", kept: []string{"a = 2\nb = 1\n"}, code: exitSettingsOut},
		"where a link led nowhere":   {now: "a = 2\nb = 1\n", link: "/none.toml", kept: []string{"a = 2\nb = 1\n"}, code: exitDone},
		"a link's save doesn't read": {now: first + "b = 1\n", over: "a = 3\nc = \n", kept: []string{"a = 3\nc = \n"}, code: exitSettingsStood},
		"a link's earlier save":      {now: first + "b = 1\n", over: "a = 3\nc = \n", later: "a = 4\nb = 1\n", kept: []string{"a = 3\nc = \n"}, code: exitSettingsOut},
		"a save made from a half":    {own: long, now: "a = 1\nz = 1", over: "a = 1\nk = 2\nz = 1\n", kept: []string{"a = 1\nz = 1", long}, code: exitSettingsOver},
	} {
		for what, held := range map[string]bool{"open": false, "closed": true, "open, the file's directory too": false} {
			t.Run(name+", the home "+what, func(t *testing.T) {
				own := first
				if tc.own != "" {
					own = tc.own
				}
				ran := own + "b = 1\n"
				dir := t.TempDir()
				beside, home, records := dir+"/beside", dir+"/home", dir+"/records/copy"
				file, copied := beside+"/config.toml", home+"/copy"
				if strings.HasSuffix(what, "too") { // it takes a new file, but none of the name one is kept by
					file = beside + "/" + strings.Repeat("c", 240)
				}
				texts := map[string]string{records: own, records + ".now": tc.now, records + settingsRan + "/from": own, records + settingsRan + "/launched": ran}
				if tc.link != "" {
					texts[records+".none"], texts[records+settingsRan+"/from"] = tc.link, ""
				}
				for n, saved := range map[string]string{"1/": tc.over, "2/": tc.later} {
					if at := records + settingsRan + "/" + settingsOver + n; saved != "" {
						texts[at+"path"], texts[at+"text"], texts[at+"launched"], texts[at+"from"] = file+"p\n", saved, ran, own
					}
				}
				for at, text := range texts {
					writeSettings(t, at, text)
				}
				for at, shut := range map[string]bool{beside: !strings.HasSuffix(what, "too"), home: what == "closed"} {
					if err := os.Mkdir(at, 0o700); err != nil {
						t.Fatal(err)
					}
					if shut {
						if err := os.Chmod(at, 0o500); err != nil { //nolint:gosec // a directory that takes no new file
							t.Fatal(err)
						}
					}
				}
				var stderr bytes.Buffer
				code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", home, "-base", records, "-kept", records,
					"-none", records + ".none", "-now", records + ".now", "-mine", copied + settingsMine, "-file", file, "-say", file, "-out", records + ".out"}, nil, nil, nil, &stderr)
				said, kept := stderr.String(), keptBy(t, copied)
				if held {
					if !once || code != exitSettingsHeld || len(kept) != 0 || readSettings(records+".out") != readSettings(dir+"/missing") ||
						!strings.HasPrefix(said, "crewlet: "+file+" was not put back: "+beside+"/") || !strings.Contains(said, " and "+copied+settingsKept) ||
						strings.Count(said, "(permission denied)") < 2 || !strings.Contains(said, "a directory that is there and takes a new file") || strings.Count(said, "crewlet: ") != 1 {
						t.Errorf("it answered %d, keeping %q and saying %q, want nothing changed, and the file, why and what helps", code, kept, said)
					}
					return
				}
				var texted []string
				for _, at := range kept {
					if texted = append(texted, readSettings(at)); !strings.Contains(said, at+", until this box is removed") {
						t.Errorf("%s is not named: %q", at, said)
					}
				}
				slices.Sort(texted)
				if !once || code != tc.code || !slices.Equal(texted, slices.Sorted(slices.Values(tc.kept))) {
					t.Errorf("it answered %d, keeping %q and saying %q, want %d and %q in the home", code, texted, said, tc.code, tc.kept)
				}
			})
		}
	}
}

// A TEXT SAVED OVER A LINK IS KEPT BESIDE THAT, ELSE BESIDE THE SETTINGS FILE, ELSE IN THE HOME, whatever stands against each
// place, and the next look names the same one. No directory is made for it.
//
// Mutations, each red: leave the settings file's own directory out; or the home; ask them in another order.
func TestATextSavedOverALinkIsKeptAtTheFirstPlaceThatTakesIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	const own, slip = "a = 1\n", "a = 3\nc = \n"
	shut := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory that takes no new file
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // the test's own directory
	}
	for name, c := range map[string]struct {
		link   func(t *testing.T, dir string) // what becomes of the link's directory
		closed bool                           // the settings file's takes no new file
		want   string
	}{
		"beside the link": {func(*testing.T, string) {}, false, "link"},
		"gone":            {func(t *testing.T, dir string) { drop(t, dir) }, false, "file"},
		"a file in its place": {func(t *testing.T, dir string) {
			drop(t, dir)
			writeSettings(t, dir, "mine")
		}, false, "file"},
		"closed":                {shut, false, "file"},
		"gone, the file's shut": {func(t *testing.T, dir string) { drop(t, dir) }, true, "home"},
		"both closed":           {shut, true, "home"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			records := dir + "/records/copy"
			places := map[string]string{"link": dir + "/link/config.toml", "file": dir + "/file/config.toml", "home": dir + "/home/copy"}
			over := records + settingsRan + "/" + settingsOver + "1/"
			for at, text := range map[string]string{records: own, records + ".now": own + "b = 1\n", records + settingsRan + "/from": own, records + settingsRan + "/launched": own + "b = 1\n",
				over + "path": places["link"] + "\n", over + "text": slip, over + "launched": own + "b = 1\n", over + "from": own,
				places["link"]: slip, places["file"]: own + "b = 1\n", places["home"]: own} {
				writeSettings(t, at, text)
			}
			c.link(t, dir+"/link")
			was, _ := os.Stat(dir + "/link")
			if c.closed {
				shut(t, dir+"/file")
			}
			for range 2 {
				var stderr bytes.Buffer
				code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir + "/home", "-base", records, "-kept", records,
					"-none", records + ".none", "-now", records + ".now", "-mine", places["home"] + settingsMine, "-file", places["file"], "-say", places["file"], "-out", records + ".out"}, nil, nil, nil, &stderr)
				said := stderr.String()
				if !once || code != exitSettingsStood {
					t.Fatalf("it answered %d saying %q, want %d", code, said, exitSettingsStood)
				}
				for place, at := range places {
					kept := keptBy(t, at)
					if place != c.want && len(kept) == 0 {
						continue
					}
					if place != c.want || len(kept) != 1 || readSettings(kept[0]) != slip || !strings.Contains(said, kept[0]) || strings.Contains(said, "until this box is removed") != (place == "home") {
						t.Errorf("by the %s are %q, want the text beside the %s alone, named; said %q", place, kept, c.want, said)
					}
				}
			}
			if is, _ := os.Stat(dir + "/link"); (is == nil) != (was == nil) || is != nil && is.IsDir() != was.IsDir() {
				t.Error("a directory was made where theirs had gone")
			}
		})
	}
}

// drop takes the directory at dir away.
func drop(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// A PLACE WITH NO ROOM ENDS THE SEARCH, though a later one would take the text, and what is said asks for room; any other failure goes on.
//
// Mutations, each red: go on past a full disk; past a full quota; stop at any failure.
func TestATextWaitsForRoomWhereADiskIsFull(t *testing.T) {
	const link, file, home = "/link/c.toml", "/file/c.toml", "/home/copy"
	for name, c := range map[string]struct {
		fails map[string]error
		asked []string
		kept  string
		room  bool
	}{
		"the first full":              {map[string]error{link: syscall.ENOSPC}, []string{link}, "", true},
		"the quota used up":           {map[string]error{link: syscall.EDQUOT}, []string{link}, "", true},
		"the second full":             {map[string]error{link: syscall.ENOENT, file: syscall.ENOSPC}, []string{link, file}, "", true},
		"an error nobody thought of":  {map[string]error{link: syscall.EIO, file: syscall.ENAMETOOLONG}, []string{link, file, home}, home, false},
		"each failing, none for room": {map[string]error{link: syscall.ENOENT, file: syscall.EROFS, home: syscall.EACCES}, []string{link, file, home}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			at, _, err := keeping{file: file, home: home}.place(link, []byte("text"), func(path string, _ []byte) (string, bool, error) {
				asked = append(asked, path)
				if c.fails[path] != nil { // as a write that failed says it, what it began not removed either
					return path, false, errors.Join(&os.PathError{Op: "write", Path: path, Err: c.fails[path]}, &os.PathError{Op: "remove", Path: path, Err: syscall.EBUSY})
				}
				return path, false, nil
			})
			if at != c.kept || !slices.Equal(asked, c.asked) || (err == nil) != (c.kept != "") {
				t.Fatalf("it is kept at %q, asked %q (%v), want %q, asked %q", at, asked, err, c.kept, c.asked)
			}
			if err == nil {
				return
			}
			said := strings.Join((&unkept{file, link, err}).said(), "")
			if strings.Contains(said, "Make room") != c.room || strings.Contains(said, "a directory that is there") == c.room {
				t.Errorf("it says %q, want it to ask for room: %t", said, c.room)
			}
			for _, path := range asked {
				if !strings.Contains(said, path+" ("+c.fails[path].Error()+")") {
					t.Errorf("it says %q, want %s and why", said, path)
				}
			}
		})
	}
}

// keptBy is every text kept beside file.
func keptBy(t *testing.T, file string) []string {
	t.Helper()
	kept, err := filepath.Glob(file + settingsKept + "*")
	if err != nil {
		t.Fatal(err)
	}
	return kept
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
			"-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "it", "-out", base + ".out"}, nil, nil, nil, &stderr); !once || code != exitSettingsStood {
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

// A SETTINGS FILE SET ASIDE KEEPS NOTHING OF THE RUN'S, or it is told that this could not be done.
//
// Mutations, each red: answer that nothing of the run's is in it; write it as it stands; take a launch no
// record tells of for one that wrote nothing; ask nobody about a server of another run's, its records gone.
func TestASettingsFileSetAsideKeepsNothingOfTheRuns(t *testing.T) {
	const other = "[mcp_servers.tracker]\nurl = \"https://tracker.example.com/mcp\"\n"
	const none, home, server = "-", "a = \"the person's own words\"\n", "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/run-token\"\n"
	const unrecorded = "no record of a launch, another's there"
	for name, tc := range map[string]struct {
		launched, now, out string
		code               int
	}{
		"with the run's":    {home + server, "b = 1\n" + home + server, "b = 1\n" + home + strings.Replace(server, "http://127.0.0.1/b/run-token", strings.Repeat("*", 28), 1), exitSettingsOut},
		"without the run's": {home + server, "b = 1\n" + home, none, exitDone},
		"with another run's": {home + server, "b = 1\n" + home + server + other,
			"b = 1\n" + home + strings.Replace(server, "http://127.0.0.1/b/run-token", strings.Repeat("*", 28), 1) + other, exitSettingsOver},
		"with another run's alone": {home + server, "b = 1\n" + home + other, none, exitSettingsStood},
		"no record of a launch":    {none, "b = 1\n" + home + server, none, exitSettingsStood},
		unrecorded:                 {none, "b = 1\n" + home + server, none, exitSettingsStood},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if name == unrecorded {
				writeSettings(t, dir+"/wrote/1/from", home)
				writeSettings(t, dir+"/wrote/1/launched", home+other)
			}
			for at, text := range map[string]string{"launched": tc.launched, "own": home, "now": tc.now} {
				if text != none {
					writeSettings(t, dir+"/"+at, text)
				}
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-kept", "-harness", "codex", "-home", dir, "-base", dir + "/launched",
				"-kept", dir + "/own", "-now", dir + "/now", "-out", dir + "/out", "-wrote", dir + "/wrote"}, nil, nil, nil, &stderr)
			if out := readSettings(dir + "/out"); !once || code != tc.code || out != tc.out {
				t.Errorf("settings-kept = %d (%v), want %d, -out holding %q, want %q: %s", code, once, tc.code, out, tc.out, stderr.String())
			}
		})
	}
}

// A RECORD THAT CAN'T BE READ IS NEVER "NOBODY CHANGED IT": the copy stands, the answer says that the file is
// to stay for the next look and which record it is, and nothing a launch wrote is said. With that one moved away the
// next look goes by the others. A launch's number says how old it is.
//
// Mutations, each red: leave such a launch out; take a text gone from a record for none; answer as for a
// helper that failed; name the directory the records are in, or the last launch's for each; say nothing of what was saved over a link; order the launches by their names' letters.
func TestALaunchsRecordThatCannotBeReadChangesNothing(t *testing.T) {
	const home, token = "a = 1\n", "Bearer 0123456789abcdef"
	const wrote = home + "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/%s\"\nbearer = \"" + token + "\"\n"
	for name, c := range map[string]struct {
		plant func(t *testing.T, records string)
		code  int
		at    string // the record named
	}{
		"all there": {func(*testing.T, string) {}, exitSettingsOut, ""},
		"one being written": {func(t *testing.T, records string) {
			writeSettings(t, records+"/.new/launched", "= {")
		}, exitSettingsOut, ""},
		"a text gone": {func(t *testing.T, records string) {
			if err := os.Remove(records + "/2/launched"); err != nil {
				t.Fatal(err)
			}
		}, exitSettingsHeld, settingsWrites + "/2"},
		"a text that is no file": {func(t *testing.T, records string) {
			if err := errors.Join(os.Remove(records+"/2/from"), os.Mkdir(records+"/2/from", 0o700)); err != nil {
				t.Fatal(err)
			}
		}, exitSettingsHeld, settingsWrites + "/2"},
		"a text that is no settings": {func(t *testing.T, records string) {
			writeSettings(t, records+"/2/launched", wrote+token+" = {")
		}, exitSettingsHeld, settingsWrites + "/2"},
		"the last launch's": {func(t *testing.T, records string) {
			writeSettings(t, strings.TrimSuffix(records, settingsWrites)+settingsRan+"/launched", wrote+token+" = {")
		}, exitSettingsHeld, settingsRan},
		"a file's saved over the link": {func(t *testing.T, records string) {
			over := strings.TrimSuffix(records, settingsWrites) + settingsRan + "/" + settingsOver + "1"
			writeSettings(t, over+"/text", home+"b = 1\n")
			writeSettings(t, over+"/from", home)
			writeSettings(t, over+"/path", "/link\n")
			writeSettings(t, over+"/launched", wrote+token+" = {")
		}, exitSettingsHeld, settingsRan + "/" + settingsOver + "1"},
		"no directory": {func(t *testing.T, records string) {
			if err := errors.Join(os.RemoveAll(records), os.WriteFile(records, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}, exitSettingsHeld, settingsWrites},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base := dir + "/copy"
			for n := 1; n <= 10; n++ {
				at := fmt.Sprintf("%s%s/%d", base, settingsWrites, n)
				writeSettings(t, at+"/from", home)
				writeSettings(t, at+"/launched", fmt.Sprintf(wrote, strconv.Itoa(n)))
			}
			last := fmt.Sprintf(wrote, "10")
			for at, text := range map[string]string{base: home, base + settingsRan + "/from": home, base + settingsRan + "/launched": last, base + settingsRan + "/whole": "",
				dir + "/now": strings.Replace(fmt.Sprintf(wrote, "3"), "a = 1", "a = 2", 1)} {
				writeSettings(t, at, text)
			}
			c.plant(t, base+settingsWrites)
			var stderr bytes.Buffer
			look := func() int {
				stderr.Reset()
				code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir + "/home", "-base", base, "-kept", base,
					"-none", base + ".none", "-now", dir + "/now", "-out", dir + "/out", "-file", dir + "/config.toml", "-say", "config.toml"}, nil, nil, nil, &stderr)
				return code
			}
			code := look()
			out := readSettings(dir + "/out")
			if code != c.code || strings.Contains(stderr.String(), "0123456789") {
				t.Fatalf("settings-back = %d, want %d, saying %q", code, c.code, stderr.String())
			}
			if c.code == exitSettingsOut && out != "a = 2\n" {
				t.Errorf("the copy is to be %q, want the change alone", out)
			}
			if c.code == exitSettingsHeld && (out != readSettings(dir+"/missing") || !strings.Contains(stderr.String(), "config.toml was not put back: "+base+c.at+", a record of")) {
				t.Errorf("-out holds %q, saying %q, want %s named", out, stderr.String(), c.at)
			}
			if over := strings.Contains(c.at, settingsOver); over != strings.Contains(stderr.String(), "what was saved over a link to config.toml, as text:") {
				t.Errorf("of a record that holds what somebody saved: %t, it says %q", over, stderr.String())
			}
			if c.at != "" {
				if err := os.Rename(base+c.at, dir+"/away"); err != nil {
					t.Fatal(err)
				}
				if again := look(); again != exitSettingsOut || !strings.HasPrefix(readSettings(dir+"/out"), "a = 2\n") {
					t.Errorf("with the record moved away it is %d, -out holding %q, saying %q", again, readSettings(dir+"/out"), stderr.String())
				}
			}
		})
	}
	dir := t.TempDir()
	for n := 1; n <= 11; n++ {
		writeSettings(t, fmt.Sprintf("%s/%d/launched", dir, n), strconv.Itoa(n))
		writeSettings(t, fmt.Sprintf("%s/%d/from%s", dir, n, settingsNone), "")
	}
	all, err := readWrites(dir)
	for i, one := range all {
		if string(one.Launched.Bytes) != strconv.Itoa(i+1) || one.From.Exists {
			t.Errorf("launch %d is %+v", i+1, one)
		}
	}
	if err != nil || len(all) != 11 {
		t.Errorf("%d launches (%v), want 11", len(all), err)
	}
}

// WHAT A RUN THAT IS OVER LEFT IN A FILE GOES, by what is recorded or by its form, and each outcome has an answer of its own:
// the scripts write, or say, by that alone. Nothing it wrote is ever said, nor any word of a file that doesn't read.
//
// Mutations, each red: leave out the box's own launches, or those over a path it held before; answer a file that doesn't
// read as one with nothing in it; say the entry's value; say it where nobody asked.
func TestASettingsFileLeftBehindIsAnsweredFor(t *testing.T) {
	const home, own, token = "a = 1\n", "b = 2\n", "0123456789abcdef"
	const old = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/b/" + token + "\"\n"
	const formed = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/mcp/crewlet_rt1." + token + "\"\n"
	const other = "[mcp_servers.tracker]\nurl = \"https://example.com/" + token + "\"\n"
	for name, c := range map[string]struct {
		now, records, say, out string
		code                   int
		said                   string
	}{
		"nothing of a run's":        {home + own, "wrote", "FILE", "-", exitDone, ""},
		"by the file's records":     {home + own + old, "wrote", "FILE", home + own, exitSettingsOut, ""}, // as its launch wrote it
		"by the box's own":          {home + own + old, "of.mine", "FILE", home + own, exitSettingsOut, ""},
		"by those it held before":   {home + own + old, "of" + settingsTurned + "/wrote", "FILE", home + own, exitSettingsOut, ""},
		"by its form":               {home + own + formed, "", "FILE", home + own, exitSettingsOut, "crewlet: FILE held what a run that is over had written there, which is taken out: mcp_servers.crewlet\n"},
		"nobody asked":              {home + own + formed, "", "", home + own, exitSettingsOut, ""},
		"a server nobody can place": {home + own + other, "wrote", "FILE", "-", exitSettingsStood, ""},
		"that beside a run's":       {home + other + formed, "wrote", "", home + other, exitSettingsOver, ""},
		"it does not read":          {home + "x = " + token + " {", "wrote", "FILE", "-", exitError, "notehelper: looking for what a run left in a codex settings file: does not read\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSettings(t, dir+"/own", home)
			writeSettings(t, dir+"/now", c.now)
			if c.records != "" {
				writeSettings(t, dir+"/"+c.records+"/1/from", home)
				writeSettings(t, dir+"/"+c.records+"/1/launched", home+old)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-left", "-harness", "codex", "-home", dir, "-now", dir + "/now", "-out", dir + "/out",
				"-kept", dir + "/own", "-say", c.say, "-mine", dir + "/of.mine", "-wrote", dir + "/wrote"}, nil, nil, nil, &stderr)
			if out := readSettings(dir + "/out"); !once || code != c.code || out != c.out || stderr.String() != c.said {
				t.Errorf("settings-left = %d (%v), want %d, -out %q, want %q, saying %q, want %q", code, once, c.code, out, c.out, stderr.String(), c.said)
			}
		})
	}
}

// WHAT STOOD AT A PATH BEFORE A SAVE THERE IS HELD TO THE RESULT, though no look took it up: that save was made from what a
// launch wrote there since, so what both have reads as the home's own, which the link's file never had. It is kept and named.
//
// Mutation, red: leave it out of the check.
func TestWhatStoodAtAPathBeforeASaveIsKept(t *testing.T) {
	const own, stood = "a = 1\nc = 1\n", "a = 1\nc = 1\nz = 1\n"
	const ours = "model = \"m\"\n"
	for name, c := range map[string]struct{ saved, out, kept string }{
		"one made from a launch's text":   {"a = 10\nc = 1\nz = 1\n" + ours, "a = 10\nc = 1\n", stood},
		"one that has it by its own text": {"a = 10\nc = 1\nz = 1\n", "a = 10\nc = 1\nz = 1\n", ""},
		"the same text":                   {stood, stood, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base, held, path := dir+"/base", dir+"/held", dir+"/path.toml"
			over := settingsRan + "/" + settingsOver + "1/"
			for at, text := range map[string]string{base: own, base + ".now": own, base + settingsRan + "/launched": own, base + settingsRan + "/from": own, base + settingsRan + "/whole": "",
				base + over + "path": path + "\n", base + over + "text": c.saved, base + over + "launched": own, base + over + "from": own, base + over + settingsSeen: own,
				held + settingsTurned + "/path": path + "\n", held + settingsTurned + "/own": own, held + settingsTurned + "/text": stood,
				held + settingsTurned + "/wrote/1/from": stood, held + settingsTurned + "/wrote/1/launched": stood + ours} {
				writeSettings(t, at, text)
			}
			var stderr bytes.Buffer
			code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-mine", held + settingsMine, "-kept", base,
				"-none", base + settingsNone, "-now", base + ".now", "-out", dir + "/out", "-file", dir + "/config.toml", "-say", "config.toml"}, nil, nil, nil, &stderr)
			kept, err := filepath.Glob(dir + "/config.toml" + settingsKept + "*")
			if err != nil || code != exitSettingsOut || readSettings(dir+"/out") != c.out || len(kept) != map[bool]int{true: 1}[c.kept != ""] {
				t.Fatalf("settings-back = %d, -out %q, want %q, kept %q (%v), saying %q", code, readSettings(dir+"/out"), c.out, kept, err, stderr.String())
			}
			if c.kept != "" && (readSettings(kept[0]) != c.kept || !strings.Contains(stderr.String(), kept[0]) || !strings.Contains(stderr.String(), ": z. ")) {
				t.Errorf("kept %q, want %q, saying %q", readSettings(kept[0]), c.kept, stderr.String())
			}
		})
	}
}

// A SAVE MADE WHERE ONE STOOD THAT DOES NOT READ is held to what that one was, and the run's end isn't stopped by somebody's slip. A
// launch's own record that does not read still stops it.
//
// Mutations, each red: hold it to the slip; go one step back alone; have none to hold it to where the slip's record is gone; take a launch's
// for a slip; take the first such slip, not the nearest before; say of one put right since that the file is given back;
// have the save know what was changed in the file; take the same slip at another path.
func TestASaveOverOneThatDoesNotReadCounts(t *testing.T) {
	const own, changed, slip, other = "a = 1\nc = 1\n", "a = 9\nc = 1\n", "a = 1\nc = 1\nb = [\n", "a = 1\nc = 1\nb = {\n"
	const ours = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.x\"\n"
	const first, last = settingsOver + "0.7", settingsOver + "7"
	type save struct{ text, launched, from, seen string }
	for name, c := range map[string]struct {
		saves map[string]save // by record, those of one path ending alike
		out   string          // "-", none, for held
		file  string          // what the file has by then, "" for what the launch wrote
	}{
		"after a slip":               {map[string]save{first: {slip + ours, own + ours, own, ""}, last: {"a = 2\n" + ours, slip + ours, slip + ours, slip + ours}}, "a = 2\n", ""},
		"after two":                  {map[string]save{settingsOver + "0.7": {slip + ours, own + ours, own, ""}, settingsOver + "0z.7": {other + ours, slip + ours, slip + ours, slip + ours}, last: {"a = 2\n" + ours, other + ours, other + ours, other + ours}}, "a = 2\n", ""},
		"after a change and a slip":  {map[string]save{first: {"a = 1\nc = 3\n" + ours, own + ours, own, ""}, settingsOver + "0z.7": {slip + ours, "a = 1\nc = 3\n" + ours, "a = 1\nc = 3\n" + ours, "a = 1\nc = 3\n" + ours}, last: {"a = 2\nc = 3\n" + ours, slip + ours, slip + ours, slip + ours}}, "a = 2\nc = 3\n", ""},
		"after the same slip twice":  {map[string]save{first: {slip + ours, own + ours, own, ""}, settingsOver + "0z.7": {"z = 1\n" + own + ours, slip + ours, slip + ours, slip + ours}, settingsOver + "0zz.7": {slip + ours, "z = 1\n" + own + ours, "z = 1\n" + own + ours, "z = 1\n" + own + ours}, last: {"a = 2\nc = 1\n" + ours, slip + ours, slip + ours, slip + ours}}, "a = 2\nc = 1\n", ""},
		"before the same slip again": {map[string]save{first: {"z = 1\n" + own + ours, slip + ours, slip + ours, slip + ours}, last: {slip + ours, "z = 1\n" + own + ours, "z = 1\n" + own + ours, "z = 1\n" + own + ours}}, own + "z = 1\n", ""},
		"after the same slip at two paths": {map[string]save{first: {slip + ours, own + ours, own, ""}, settingsOver + "0.2": {changed + ours, own + ours, own, ""},
			settingsOver + "0z.2": {slip + ours, changed + ours, changed + ours, changed + ours}, last: {"a = 1\nc = 5\n" + ours, slip + ours, slip + ours, slip + ours},
			settingsOver + "2": {changed + ours, slip + ours, slip + ours, slip + ours}}, "a = 9\nc = 5\n", ""},
		"after a slip, the file changed too":  {map[string]save{first: {slip + ours, own + ours, own, ""}, last: {"a = 2\nc = 1\n" + ours, slip + ours, slip + ours, slip + ours}}, "a = 2\nc = 1\n", "a = 5\nc = 1\n" + ours},
		"after a slip with no record":         {map[string]save{last: {"a = 2\n" + ours, slip + ours, slip + ours, slip + ours}}, "a = 2\n", ""},
		"after a launch's that does not read": {map[string]save{last: {"a = 2\n" + ours, slip + ours, own, ""}}, "-", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base := dir + "/base"
			at := base + settingsRan + "/"
			records := map[string]string{base: own, base + ".now": own + ours, at + "launched": own + ours, at + "from": own, at + "whole": ""}
			if c.file != "" {
				records[base+".now"] = c.file
			}
			for over, s := range c.saves {
				path := dir + "/path" + filepath.Ext(over) + ".toml"
				over = at + over + "/"
				records[over+"path"], records[over+"text"], records[over+"launched"], records[over+"from"] = path+"\n", s.text, s.launched, s.from
				if s.seen != "" {
					records[over+settingsSeen], records[over+settingsAfter] = s.seen, ""
				}
			}
			for name, text := range records {
				writeSettings(t, name, text)
			}
			var stderr bytes.Buffer
			code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-kept", base,
				"-none", base + settingsNone, "-now", base + ".now", "-out", dir + "/out", "-file", dir + "/config.toml", "-say", "config.toml"}, nil, nil, nil, &stderr)
			if out := readSettings(dir + "/out"); (code == exitSettingsHeld) != (c.out == "-") || code == exitError || out != c.out ||
				strings.Contains(stderr.String(), "a record of what a run's launch wrote there") != (c.out == "-") ||
				strings.Contains(stderr.String(), "saved from a text older") || strings.Contains(stderr.String(), "What was saved at ") != (c.file != "") ||
				strings.Contains(stderr.String(), "given back") != strings.HasPrefix(c.saves[last].text, slip) {
				t.Errorf("settings-back = %d, -out %q, want %q, saying %q", code, out, c.out, stderr.String())
			}
		})
	}
}

// WHAT CAN'T BE KEPT BESIDE THE FILE IS NOT TAKEN OUT OF IT, by a file saved over a link that may have been made anew.
//
// Mutation, red: take it out all the same.
func TestNothingGoesThatCannotBeKept(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	for at, text := range map[string]string{"": "a = 1\nc = 1\n", ".now": "a = 1\nc = 1\nb = 1\n", settingsRan + "/from": "a = 1\nc = 1\n", settingsRan + "/launched": "a = 1\nc = 1\nb = 1\n", settingsRan + "/whole": "",
		settingsRan + "/" + settingsOver + "1/path": dir + "/path.toml\n", settingsRan + "/" + settingsOver + "1/text": "a = 1\nd = 4\n",
		settingsRan + "/" + settingsOver + "1/launched": "a = 1\nc = 1\nb = 1\n", settingsRan + "/" + settingsOver + "1/from": "a = 1\nc = 1\n"} {
		writeSettings(t, base+at, text)
	}
	var stderr bytes.Buffer
	code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-kept", base, "-none", base + ".none",
		"-now", base + ".now", "-file", dir + "/gone/config.toml", "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
	if out := readSettings(base + ".out"); code != exitSettingsOut || out != "a = 1\nc = 1\nd = 4\n" || !strings.HasSuffix(stderr.String(), "never have held that: c\n") {
		t.Errorf("settings-back = %d with -out %q, saying %q", code, out, stderr.String())
	}
}

// A LOOK THAT HAS NO ROOM TO WRITE COSTS NOBODY A CHANGE. Without its note what it takes out is named and the change is
// taken up; without its answer nothing is, which it says, and the next look does it.
//
// Mutations, each red: answer as for a helper that failed, for the note or for the answer; leave the note's beginning
// there; say what was taken up though it was not.
func TestALookThatCannotWriteLosesNoChange(t *testing.T) {
	const own = "a = 1\n"
	const now = own + "b = 2\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1/mcp/crewlet_rt1.one\"\n"
	const named = "crewlet: FILE was saved with what a run had written there, which is taken out: mcp_servers.crewlet\n"
	for blocked, c := range map[string]struct {
		code int
		said string
	}{settingsTold + ".new": {exitSettingsOut, named}, ".out": {exitSettingsHeld, "crewlet: FILE was not put back: "}} {
		t.Run(blocked, func(t *testing.T) {
			dir := t.TempDir()
			base := dir + "/copy"
			writeSettings(t, base, own)
			writeSettings(t, base+".now", now)
			if err := os.Mkdir(base+blocked, 0o700); err != nil { // no file can be written there
				t.Fatal(err)
			}
			look := func() (int, string) {
				var stderr bytes.Buffer
				code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-kept", base,
					"-none", base + ".none", "-now", base + ".now", "-file", dir + "/file", "-say", "FILE", "-out", base + ".out"}, nil, nil, nil, &stderr)
				return code, stderr.String()
			}
			code, said := look()
			if code != c.code || !strings.HasPrefix(said, c.said) || strings.Contains(said, named) != (c.said == named) {
				t.Errorf("settings-back = %d, want %d, saying %q, want %q", code, c.code, said, c.said)
			}
			if _, err := os.Stat(base + settingsTold + ".new"); c.said == named && !os.IsNotExist(err) {
				t.Errorf("what could not be noted is there: %v", err)
			}
			if err := os.RemoveAll(base + blocked); err != nil {
				t.Fatal(err)
			}
			if code, said := look(); code != exitSettingsOut || said != named || readSettings(base+".out") != own+"b = 2\n" {
				t.Errorf("the next look = %d, saying %q, -out holding %q", code, said, readSettings(base+".out"))
			}
		})
	}
}

// WHAT A RUN HAD WRITTEN GOES NEVER UNSAID, where no launch has written the file since the hold: one said as the hold began is
// said no more while the file has it as it had it then, and one that came since is, until a look that said so is through.
//
// Mutations, each red: say none before a launch; say each at every look; go by an entry's name alone; have it said as the look begins.
func TestARunsEntrySavedAfterTheHoldBeganIsNamed(t *testing.T) {
	const own = "a = 1\n"
	server := func(name, token string) string {
		return "[mcp_servers." + name + "]\nurl = \"http://127.0.0.1/mcp/crewlet_rt1." + token + "\"\n"
	}
	const once = "crewlet: FILE was saved with what a run had written there, which is taken out: "
	for name, c := range map[string]struct{ told, now, out, said string }{
		"saved since":                    {"", own + server("crewlet", "one"), "-", once + "mcp_servers.crewlet\n"},
		"saved since, with a change":     {"", own + "b = 2\n" + server("crewlet", "one"), own + "b = 2\n", once + "mcp_servers.crewlet\n"},
		"as the hold found it":           {own + server("crewlet", "one"), own + server("crewlet", "one"), "-", ""},
		"as it found it, and a change":   {own + server("crewlet", "one"), own + "b = 2\n" + server("crewlet", "one"), own + "b = 2\n", ""},
		"another run's by the same name": {own + server("crewlet", "one"), own + server("crewlet", "two"), "-", once + "mcp_servers.crewlet\n"},
		"another beside it":              {own + server("crewlet", "one"), own + server("crewlet", "one") + server("tools", "two"), "-", once + "mcp_servers.tools\n"},
		"what was said does not read":    {own + "x = {", own + server("crewlet", "one"), "-", once + "mcp_servers.crewlet\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base := dir + "/copy"
			writeSettings(t, base, own)
			writeSettings(t, base+".now", c.now)
			if c.told != "" {
				writeSettings(t, base+settingsTold, c.told)
			}
			look := func() (int, string) {
				var stderr bytes.Buffer
				code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", dir, "-base", base, "-kept", base,
					"-none", base + ".none", "-now", base + ".now", "-file", dir + "/file", "-say", "FILE", "-out", base + ".out"}, nil, nil, nil, &stderr)
				if !once {
					t.Fatal("settings-back is no adapter")
				}
				return code, stderr.String()
			}
			want := exitDone
			if c.out != "-" {
				want = exitSettingsOut
			}
			for range 2 { // a look killed behind the first says it again
				if code, said := look(); code != want || said != c.said || readSettings(base+".out") != c.out {
					t.Fatalf("settings-back = %d, want %d, -out %q, want %q, saying %q, want %q", code, want, readSettings(base+".out"), c.out, said, c.said)
				}
			}
			if _, err := os.Stat(base + settingsTold + ".new"); (err == nil) != (c.said != "") {
				t.Fatalf("what is said by now is noted: %v, want that %v", err == nil, c.said != "")
			} else if err == nil {
				if err := os.Rename(base+settingsTold+".new", base+settingsTold); err != nil {
					t.Fatal(err)
				}
			}
			if _, said := look(); said != "" {
				t.Errorf("once that look is through the next says %q", said)
			}
		})
	}
}

// A FILE KEPT BESIDE THE SETTINGS LEADS INTO NO RUN, one whose launch isn't on record among them: the address of its bridge is starred out,
// in a text saved over a link and in the file as it stood. All else is in it as it was, and nothing more is said of it.
//
// A value of theirs that an earlier launch wrote as well is among that.
//
// Mutations, each red: star it out of neither; star out what is the person's; go by what the launches were made over alone.
func TestAKeptFileLeadsIntoNoRun(t *testing.T) {
	const (
		home   = "own = 1\nlast = 1\n[mcp_servers.srv]\ncommand = \"a\"\n[mcp_servers.srv.env]\nMINE = \"of-the-person\"\n"
		bridge = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.gone\"\n"
	)
	saved := func(own, more string) string { return strings.Replace(home, "own = 1", "own = "+own, 1) + more }
	for name, c := range map[string]struct{ home, now, over, kept, before string }{ // before: what an earlier launch was made over, writing home
		"in the text saved over a link": {home, saved("20", ""), saved("10", bridge), "own = 10", ""},
		"theirs, once a launch's":       {home, saved("20", ""), saved("10", bridge), "own = 10", "own = 1\nlast = 1\n"},
		"in one that does not read":     {home, saved("20", ""), saved("10", bridge+"x = {\n"), "own = 10", ""},
		"in the file as it stood":       {home + bridge, home + bridge, strings.TrimPrefix(home, "own = 1\n"), "own = 1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			base, file := filepath.Join(dir, "base"), filepath.Join(dir, "there", "config.toml")
			at := base + settingsRan + "/"
			over := at + settingsOver + "1/"
			for path, text := range map[string]string{base: c.home, base + ".now": c.now, base + settingsTimes: "200 200\n", at + "launched": c.home, at + "from": c.home, at + "whole": "",
				over + "path": filepath.Dir(file) + "/path\n", over + "text": c.over, over + "launched": c.home, over + "from": c.home, over + settingsWhen: "0\n100 100\n"} {
				writeSettings(t, path, text)
			}
			if c.before != "" {
				writeSettings(t, base+settingsWrites+"/1/launched", c.home)
				writeSettings(t, base+settingsWrites+"/1/from", c.before)
			}
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"), "-base", base, "-kept", base,
				"-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			kept, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "*"+settingsKept+"*"))
			if !once || code < exitSettingsOut || code > exitSettingsOver || len(kept) != 1 {
				t.Fatalf("it answered %d (%v), keeping %q and saying %q, want one kept", code, once, kept, &stderr)
			}
			got := readSettings(kept[0])
			if strings.Contains(got, "crewlet_rt1.") || !strings.Contains(got, c.kept) || !strings.Contains(got, "of-the-person") || !strings.Contains(got, "[mcp_servers.crewlet]") {
				t.Errorf("the kept file is\n%s\nwant all of it but the run's address", got)
			}
		})
	}
}

// A TEXT WHOSE RUN'S PART NOBODY CAN TELL IS KEPT NOWHERE, and that is said: a launch's record that doesn't read tells of nothing it wrote.
//
// Mutations, each red: keep it as it stands, saved over a link or in the file's place; say nothing of it.
func TestATextWhoseRunsPartCannotBeToldIsNotKept(t *testing.T) {
	const slip, launched = "a = 1\nb = [\n", "a = = 1\n[mcp_servers.docs]\nurl = \"https://made-up.example.com/mcp\"\n"
	dir := t.TempDir()
	file := filepath.Join(dir, "config.toml")
	run := homesettings.Run{Form: homesettings.TOML}
	keep := keeping{file, filepath.Join(dir, "home.toml"), homesettings.Text{Bytes: []byte("a = 1\n"), Exists: true}, homesettings.TOML}
	texts := homesettings.Texts{Home: keep.own, From: homesettings.Text{Bytes: []byte(slip), Exists: true},
		Launched: homesettings.Text{Bytes: []byte(launched), Exists: true}, Now: homesettings.Text{Bytes: []byte("own = 2\n" + launched), Exists: true}}
	saved, err := keep.save(overText{path: dir + "/path", texts: texts}, run, "both were changed")
	if want := "both were changed. What " + dir + "/path had is not kept, since the run's own entries could not be taken out of it for sure"; err != nil || len(saved) != 1 || saved[0] != want {
		t.Errorf("of the one saved over a link it says %q (%v), want %q", saved, err, want)
	}
	stood, err := keep.asItStands(file, run, texts, "it does not read")
	if want := "it does not read. What stood there is not kept, since the run's own entries could not be taken out of it for sure"; err != nil || stood != want {
		t.Errorf("of the one in the file's place it says %q (%v), want %q", stood, err, want)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("it left %v (%v), want nothing kept", left, err)
	}
}

// WHAT AN EARLIER LOOK TOOK UP IS NOT THE HOME'S OWN where a text is kept: that copy can hold what a launch wrote, and the home's is the
// one from before every look.
//
// Mutation, red: go by the copy as that look left it.
func TestAKeptTextIsHeldToTheHomeBeforeAnyLook(t *testing.T) {
	const own, docs = "a = 1\nc = 1\n", "[mcp_servers.docs]\nurl = \"https://made-up.example.com/mcp\"\n"
	dir := t.TempDir()
	base, file := filepath.Join(dir, "base"), filepath.Join(dir, "config.toml")
	at := base + settingsRan + "/"
	over := at + settingsOver + "1/"
	for path, text := range map[string]string{base: own + docs, at + settingsFirst: own, base + ".now": "a = 20\nc = 1\n" + docs, base + settingsTimes: "200 200\n",
		at + "launched": own + docs, at + "from": own, at + "whole": "", over + "path": dir + "/path\n", over + "text": "a = 10\nc = 1\n" + docs,
		over + "launched": own + docs, over + "from": own, over + settingsWhen: "0\n100 100\n"} {
		writeSettings(t, path, text)
	}
	writeSettings(t, file, readSettings(base+".now"))
	var stderr bytes.Buffer
	code, once := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
		"-base", base, "-kept", base, "-none", base + ".none", "-now", base + ".now", "-file", file, "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
	kept, _ := filepath.Glob(file + settingsKept + "*")
	if !once || code != exitSettingsOut || len(kept) != 1 {
		t.Fatalf("it answered %d (%v), keeping %q and saying %q, want one kept", code, once, kept, &stderr)
	}
	if got := readSettings(kept[0]); !strings.HasPrefix(got, "a = 10\nc = 1\n") || strings.Contains(got, "made-up.example") {
		t.Errorf("the kept file is\n%s\nwant it without what the launch wrote", got)
	}
}

// A SAVE OLDER THAN THE FILE ITS PATH NOW LEADS TO SAYS NOTHING OF THAT FILE: it is held to what the path led to till then. One saved
// since was made from the file, as is one whose time can't be told, and one a launch has written the text of is held to that launch. Where the
// file has something otherwise than that link led to, it counts, and what an older save has otherwise there is named, and that text kept.
func TestASaveOlderThanTheFileIsHeldToWhatItsPathLedTo(t *testing.T) {
	t.Parallel()
	const first, file, saved = "a = 1\nc = 1\n", "a = 7\nc = 1\n", "a = 1\nb = 1\nc = 1\n"
	for name, tc := range map[string]struct {
		over, file, seen string // the times of the save and of the file, and what a launch wrote since
		none             bool   // the path led to nothing till then
		want             []string
		text, stands     string // the save and the file where they are others
		says             string // what the file was changed in since, and the save has otherwise
		launched         string // what the path led to as a launch had written it, where one had
	}{
		"before the file":                           {"100 100\n", "200 200\n", "", false, []string{"a = 7", "b = 1", "c = 1"}, "", "", "a", ""},
		"after it":                                  {"300 300\n", "200 200\n", "", false, []string{"a = 1", "b = 1", "c = 1"}, "", "", "", ""},
		"in one second":                             {"200 200\n", "200 200\n", "", false, []string{"a = 1", "b = 1", "c = 1"}, "", "", "", ""},
		"where no time is told":                     {"\n", "\n", "", false, []string{"a = 1", "b = 1", "c = 1"}, "", "", "", ""},
		"before it, a launch having it":             {"100 100\n", "200 200\n", saved, false, []string{"a = 7", "c = 1"}, "", "", "", ""},
		"before it, from a link to nothing":         {"100 100\n", "200 200\n", "", true, []string{"a = 7", "b = 1", "c = 1"}, "", "", "a", ""},
		"before it, by a file with no times":        {"100 100\n", "", "", false, []string{"a = 1", "b = 1", "c = 1"}, "", "", "", ""},
		"before it, with the file's own text":       {"100 100\n", "200 200\n", "", false, []string{"a = 7", "b = 1", "c = 1", "d = 1"}, "a = 7\nb = 1\nc = 1\n", "a = 7\nc = 1\nd = 1\n", "d", ""},
		"before it, all of that otherwise":          {"100 100\n", "200 200\n", "", false, []string{"a = 7", "b = 1", "c = 1", "d = 1"}, "", "a = 7\nc = 1\nd = 1\n", "a, d", ""},
		"before it, the file as the link led to":    {"100 100\n", "200 200\n", "", false, []string{"a = 1", "b = 1", "c = 1"}, "", first, "", ""},
		"before it, the same changed at both":       {"100 100\n", "200 200\n", "", false, []string{"a = 7", "c = 1"}, "a = 5\nc = 1\n", "", "a", ""},
		"before it, back to what a launch replaced": {"100 100\n", "200 200\n", "", false, []string{"a = 7", "b = 1", "c = 1"}, "", "", "a", "a = 9\nc = 1\n"},
		"before it, in a text a launch added its own to": {"100 100\n", "200 200\n", "", false, []string{"a = 7", "c = 1", `developer_instructions = "Ours."`}, `a = 1
c = 1
developer_instructions = "Ours.\n\nRuns."
`, `a = 7
c = 1
developer_instructions = "Mine.\n\nRuns."
`, "a", `a = 1
c = 1
developer_instructions = "Mine.\n\nRuns."
`},
		"before it, one taken out that the file was changed in": {"100 100\n", "200 200\n", "", false, []string{"a = 5", "c = 1"}, "c = 1\n", "a = 5\nc = 1\n", "a", ""},
		"before it, one taken out of the file":                  {"100 100\n", "200 200\n", "", false, []string{"a = 1", "b = 1"}, "", "a = 1\n", "c", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			base := filepath.Join(dir, "base")
			over := base + settingsRan + "/" + settingsOver + "1/"
			stands, text := cmp.Or(tc.stands, file), cmp.Or(tc.text, saved)
			records := map[string]string{base: stands, over + "path": dir + "/path\n", over + "text": text, over + settingsWhen: "1\n" + tc.over,
				over + "launched": stands, over + "from": stands,
				over + settingsBefore + "/when": tc.file}
			if !tc.none {
				records[over+settingsBefore+"/launched"], records[over+settingsBefore+"/from"] = cmp.Or(tc.launched, first), first
				if strings.Contains(tc.launched, "Mine.") {
					records[over+settingsBefore+"/from"] += "developer_instructions = \"Mine.\"\n"
				}
			}
			if tc.seen != "" {
				records[over+"launched"], records[over+"from"], records[over+settingsSeen] = tc.seen, tc.seen, tc.seen
			}
			for path, text := range records {
				writeSettings(t, path, text)
			}
			var stderr bytes.Buffer
			code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
				"-base", base, "-kept", base, "-none", base + ".none", "-now", "", "-file", filepath.Join(dir, "config.toml"), "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
			out := readSettings(base + ".out")
			if code == exitDone {
				out = stands
			}
			lines := strings.Fields(strings.ReplaceAll(out, " = ", "="))
			slices.Sort(lines)
			if got := strings.ReplaceAll(strings.Join(lines, ","), "=", " = "); got != strings.Join(tc.want, ",") {
				t.Errorf("it answered %d, giving %q, want %q; it said %q", code, got, tc.want, stderr.String())
			}
			said := stderr.String()
			if strings.Contains(said, "what it lacks") { // was taken out there, the file as it was before beside it, or left there
				t.Errorf("it says %q, want no word of what the file was changed in since but the one below", said)
			}
			if _, kept, named := strings.Cut(said, "or has it otherwise: "+tc.says+". What "); named != (tc.says != "") || !named && strings.Contains(said, "has it otherwise") {
				t.Errorf("it said %q, want %q named as what was changed since", said, tc.says)
			} else if named {
				_, kept, _ = strings.Cut(kept, " had is ")
				if kept, _, _ = strings.Cut(kept, ", "); readSettings(kept) != text {
					t.Errorf("%q reads %q, want the save's text", kept, readSettings(kept))
				}
			}
		})
	}
}

// WHAT SOMEBODY CHANGED AGAIN AT THAT PATH IS NO LOSS: an older save there of the same entry isn't named, and their last one counts.
// Mutation: name it all the same.
func TestAnOlderSaveChangedAgainAtItsPathIsNotNamed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	over := base + settingsRan + "/" + settingsOver
	const first, file = "a = 1\nc = 1\n", "a = 7\nc = 1\n"
	for path, text := range map[string]string{base: file,
		over + "1/path": dir + "/path\n", over + "1/text": "a = 5\nc = 1\n", over + "1/" + settingsWhen: "1\n100 100\n", over + "1/launched": file, over + "1/from": file,
		over + "1/" + settingsBefore + "/launched": first, over + "1/" + settingsBefore + "/from": first, over + "1/" + settingsBefore + "/when": "200 200\n",
		over + "2/path": dir + "/path\n", over + "2/text": "a = 9\nc = 1\n", over + "2/" + settingsWhen: "1\n300 300\n", over + "2/launched": file, over + "2/from": file} {
		writeSettings(t, path, text)
	}
	var stderr bytes.Buffer
	code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
		"-base", base, "-kept", base, "-none", base + ".none", "-now", "", "-file", filepath.Join(dir, "config.toml"), "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
	if got := readSettings(base + ".out"); got != "a = 9\nc = 1\n" || strings.Contains(stderr.String(), "has it otherwise") {
		t.Errorf("it answered %d, giving %q and saying %q, want the last save there and the older one not named", code, got, stderr.String())
	}
}

// A RECORD THAT CAN'T BE READ IS NEVER "nobody changed it": the file is left as it stands, for the next to look.
// Mutation: pass over the error.
func TestARecordOfWhatAPathLedToThatDoesNotReadLeavesTheFile(t *testing.T) {
	t.Parallel()
	for _, unread := range []string{"launched", "from", "when"} {
		dir := t.TempDir()
		base := filepath.Join(dir, "base")
		over := base + settingsRan + "/" + settingsOver + "1/"
		before := over + settingsBefore + "/"
		const file, first = "a = 7\n", "a = 1\n"
		for path, text := range map[string]string{base: file, over + "path": dir + "/path\n", over + "text": first + "b = 1\n", over + settingsWhen: "1\n100 100\n",
			over + "launched": file, over + "from": file, before + "launched": first, before + "from": first, before + "when": "200 200\n"} {
			if path == before+unread {
				path += "/directory"
			}
			writeSettings(t, path, text)
		}
		var stderr bytes.Buffer
		code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", filepath.Join(dir, "home"),
			"-base", base, "-kept", base, "-none", base + ".none", "-now", "", "-file", filepath.Join(dir, "config.toml"), "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
		if _, err := os.Stat(base + ".out"); code != exitSettingsHeld || !errors.Is(err, os.ErrNotExist) || !strings.Contains(stderr.String(), before+unread) {
			t.Errorf("%s: it answered %d (%v), saying %q, want %d, nothing written and that record named", unread, code, err, stderr.String(), exitSettingsHeld)
		}
	}
}

// A TEXT THAT GOES BY A LATER SAVE HAS TO STAND SOMEWHERE FIRST: with no place for it nothing is put back, and that is said.
// Mutation: go on without keeping it.
func TestALaterSaveWaitsWhereTheOtherTextFindsNoPlace(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	dir := t.TempDir()
	base, beside, home := filepath.Join(dir, "base"), filepath.Join(dir, "beside"), filepath.Join(dir, "home")
	over := base + settingsRan + "/" + settingsOver + "1/"
	const file, first = "a = 7\n", "a = 1\n"
	for path, text := range map[string]string{base: file, over + "path": beside + "/path\n", over + "text": first + "b = 1\n", over + settingsWhen: "1\n100 100\n", over + "launched": file, over + "from": file,
		over + settingsBefore + "/launched": first, over + settingsBefore + "/from": first, over + settingsBefore + "/when": "200 200\n"} {
		writeSettings(t, path, text)
	}
	for _, shut := range []string{beside, home} {
		if err := os.Mkdir(shut, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	code, _ := runOnce(t.Context(), []string{"-adapter", "settings-back", "-harness", "codex", "-home", home, "-base", base, "-kept", base, "-none", base + ".none", "-now", "",
		"-mine", home + "/config.toml" + settingsMine, "-file", beside + "/config.toml", "-say", "config.toml", "-out", base + ".out"}, nil, nil, nil, &stderr)
	if _, err := os.Stat(base + ".out"); code != exitSettingsHeld || !errors.Is(err, os.ErrNotExist) || !strings.Contains(stderr.String(), "was not put back: ") {
		t.Errorf("it answered %d (%v), saying %q, want %d, nothing written and that said", code, err, stderr.String(), exitSettingsHeld)
	}
}
