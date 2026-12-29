package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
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
			code: exitSettingsOut, out: "[shell_environment_policy]\nexclude = [\"E\", \"N\"]\n", kept: none},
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
			code: exitSettingsOut, out: "a = 3\n", said: "whose own counts: a", kept: none},
		"one server's fields in both": {home: "[mcp_servers.s]\ncommand = \"c\"\n", from: "[mcp_servers.s]\ncommand = \"c\"\n", launched: "[mcp_servers.s]\ncommand = \"c\"\n",
			now: "[mcp_servers.s]\ncommand = \"c\"\nargs = [\"v\"]\n", over: "[mcp_servers.s]\ncommand = \"c\"\ncwd = \"/d\"\n",
			code: exitSettingsOut, out: "[mcp_servers.s]\ncommand = \"c\"\ncwd = \"/d\"\n", said: "whose own counts: mcp_servers.s", kept: none},
		"a server from a text before its last change": {home: "[mcp_servers.s]\nurl = \"u\"\n", from: "[mcp_servers.s]\ncommand = \"c\"\n", launched: "[mcp_servers.s]\ncommand = \"c\"\n",
			now: "[mcp_servers.s]\ncommand = \"c\"\nargs = [\"v\"]\n", code: exitSettingsOut, out: "[mcp_servers.s]\nargs = [\"v\"]\ncommand = \"c\"\n",
			said: "saved from a text older than that change, whose own counts: mcp_servers.s", kept: none},
		"the same in both": {home: "a = 1\n", from: "a = 1\n", launched: "a = 1\nb = 1\n", now: "a = 2\nb = 1\n", over: "a = 2\nb = 1\n",
			code: exitSettingsOut, out: "a = 2\n", kept: none},
		"removed in one, changed in the other": {home: "a = 1\nc = 1\n", from: "a = 1\nc = 1\n", launched: "a = 1\nc = 1\n", now: "c = 1\n", over: "a = 1\nc = 2\n",
			code: exitSettingsOut, out: "c = 2\n", said: ", or has it as it was before. That change was kept there: a", kept: none},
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
		"changed where it leads too": {strings.Replace(ran, "a = 1", "a = 2", 1), strings.Replace(first, "a = 1", "a = 3", 1), "a = 3\nc = 1\nk = 1\n", "whose own counts: a"},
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
			if both := "the link at DIR/path.toml or DIR/other.toml leads"; strings.Contains(said, "whose own counts") && other == "2" && !strings.Contains(said, both) {
				t.Errorf("%s, another link's save beside it: it said %q, want it to name %q", name, said, both)
			}
			lines := strings.SplitAfter(out, "\n")
			slices.Sort(lines)
			if !once || code == exitError || code == exitSettingsHeld || strings.Join(lines, "") != want || (said == "") != (tc.said == "") || !strings.Contains(said, tc.said) {
				t.Errorf("%s, another link's save %q: it answered %d (%v), giving\n%s\nwant\n%s\nit said %q, want it to say %q", name, other, code, once, out, want, said, tc.said)
			}
		}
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
// Mutations, each red: leave out the box's own launches; answer a file that doesn't read as one with nothing in it; say
// the entry's value; say it where nobody asked.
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
		"by the box's own":          {home + own + old, "mine", "FILE", home + own, exitSettingsOut, ""},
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
				"-kept", dir + "/own", "-say", c.say, "-mine", dir + "/mine", "-wrote", dir + "/wrote"}, nil, nil, nil, &stderr)
			if out := readSettings(dir + "/out"); !once || code != c.code || out != c.out || stderr.String() != c.said {
				t.Errorf("settings-left = %d (%v), want %d, -out %q, want %q, saying %q, want %q", code, once, c.code, out, c.out, stderr.String(), c.said)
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
