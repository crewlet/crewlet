package homesettings

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// laidOver is what run i's launch of harness wrote over home: a switch and a text every run has, and a
// server, a text and, for Grok Build, a directory of its own.
func laidOver(harness, home string, i int) string {
	server := fmt.Sprintf("http://127.0.0.1:41%02d/bridge", i)
	token := fmt.Sprintf("Bearer run-%02d-0123456789abcdef", i)
	switch harness {
	case "codex":
		head, tables, _ := strings.Cut(home, "\n[")
		words := fmt.Sprintf("developer_instructions = \"Mine.\\n\\nYou work for run %02d.\\nEvery run is told this line.\"\n", i)
		return strings.Replace(head, "developer_instructions = \"Mine.\"\n", words, 1) + "\nsandbox_mode = \"danger-full-access\"\n[" + tables +
			fmt.Sprintf("[mcp_servers.crewlet]\nurl = %q\n[mcp_servers.crewlet.http_headers]\nAuthorization = %q\n", server, token)
	case "grok":
		return strings.Replace(home, "extra_rule_dirs = [\"/mine\"]", fmt.Sprintf("extra_rule_dirs = [\"/mine\", \"/srv/run-%02d/rules\"]", i), 1) +
			fmt.Sprintf("[mcp_servers.crewlet]\nurl = %q\n[mcp_servers.crewlet.headers]\nAuthorization = %q\n", server, token)
	}
	return strings.Replace(home, "\"mcpServers\": {", fmt.Sprintf("\"mcpServers\": {\"crewlet\": {\"url\": %q, \"headers\": {\"Authorization\": %q}},", server, token), 1)
}

var launchHomes = map[string]string{
	"codex":     "model = \"home\"\ndeveloper_instructions = \"Mine.\"\n\n[tui]\ntheme = \"light\"\n",
	"grok":      "model = \"home\"\n[paths]\nextra_rule_dirs = [\"/mine\"]\n[ui]\ntheme = \"light\"\n",
	"kimi-code": "{\"model\": \"home\", \"mcpServers\": {\"docs\": {\"command\": \"docs\"}}, \"ui\": {\"theme\": \"light\"}}\n",
}

// ofRuns is each word in s that a launch of [laidOver]'s wrote.
func ofRuns(s string) (found []string) {
	for _, word := range []string{"127.0.0.1", "Bearer", "run-", "You work for", "Every run", "danger-full-access"} {
		if strings.Contains(s, word) {
			found = append(found, word)
		}
	}
	return found
}

func launched(from, wrote string) Launch { return Launch{From: text(from), Launched: text(wrote)} }

// A TEXT IS HELD TO THE LAUNCH IT WAS MADE FROM, whichever place it lies at: an editor open since before a
// launch saves what an earlier one wrote. Nothing of any run's stays, what somebody changed in it does, and
// what was changed in the file between two launches, and not in that text, stands.
//
// WHERE NOTHING OF A RUN'S STANDS IN IT ITS PLACE DECIDES, whatever the home had by then: what the last
// launch there had read otherwise is a change.
//
// Mutations, each red: hold every text to its place's launch; look at the last launch first, whatever
// stands in the text; count an entry the home had, too, as a launch's own.
func TestATextIsHeldToTheLaunchItWasMadeFrom(t *testing.T) {
	for harness, first := range launchHomes {
		later := strings.Replace(first, "light", "dark", 1) // changed in the file between the first launch and the second
		homes := []string{first, later, later}
		var all []Launch
		for i, home := range homes {
			all = append(all, launched(home, laidOver(harness, home, i+1)))
		}
		for place := range all {
			want := first
			if place == 0 {
				want = later
			}
			if got, err := Back(Texts{Home: text(later), From: all[place].From, Launched: all[place].Launched, Now: text(first), Launches: all}, known(harness)); err != nil || shown(got.Text) != want {
				t.Errorf("%s, the home's own at first at run %d's place: Back = %s (%v), want %s", harness, place+1, shown(got.Text), err, want)
			}
			for i := range all {
				for name, c := range map[string]struct{ from, to string }{"as it stood": {}, "with a change": {"\"home\"", "\"theirs\""}} {
					now, want := string(all[i].Launched.Bytes), later
					if c.from != "" {
						now, want = strings.Replace(now, c.from, c.to, 1), strings.Replace(later, c.from, c.to, 1)
					}
					got, err := Back(Texts{Home: text(later), From: all[place].From, Launched: all[place].Launched, Now: text(now), Launches: all}, known(harness))
					if err != nil || shown(got.Text) != want || len(got.Dropped) != 0 {
						t.Errorf("%s, run %d's text at run %d's place, %s: Back = %s, dropped %q (%v), want %s", harness, i+1, place+1, name, shown(got.Text), got.Dropped, err, want)
					}
				}
			}
		}
	}
}

// NOTHING OF ANY RUN'S STAYS IN A TEXT PUT TOGETHER FROM TWO, a server of it named, whichever launch the
// rest was made from.
//
// Mutations, each red: ask only that launch's servers; only its text; only its entries of a list.
func TestATextOfTwoRunsKeepsNothingOfEither(t *testing.T) {
	for harness, home := range launchHomes {
		all := []Launch{launched(home, laidOver(harness, home, 1)), launched(home, laidOver(harness, home, 2))}
		for name, pair := range map[string][2]int{"the first's in the second's": {1, 0}, "the second's in the first's": {0, 1}} {
			base, other := string(all[pair[0]].Launched.Bytes), pair[1]+1
			words, token := fmt.Sprintf("You work for run %02d.", other), fmt.Sprintf("Bearer run-%02d-0123456789abcdef", other)
			var now string
			switch harness {
			case "codex":
				now = strings.Replace(base, "this line.\"", "this line.\\n\\n"+words+"\\nEvery run is told this line.\"", 1) +
					"[mcp_servers.again]\nurl = \"http://127.0.0.1:4199/x\"\n[mcp_servers.again.http_headers]\nAuthorization = \"" + token + "\"\n"
			case "grok":
				now = strings.Replace(base, "/rules\"]", fmt.Sprintf("/rules\", \"/srv/run-%02d/rules\", \"/theirs\"]", other), 1) +
					"[mcp_servers.again]\nurl = \"http://127.0.0.1:4199/x\"\n[mcp_servers.again.headers]\nAuthorization = \"" + token + "\"\n"
			default:
				now = strings.Replace(base, "\"mcpServers\": {", "\"mcpServers\": {\"again\": {\"url\": \"http://127.0.0.1:4199/x\", \"headers\": {\"Authorization\": \""+token+"\"}},", 1)
			}
			for place := range all {
				got, err := Back(Texts{Home: text(home), From: all[place].From, Launched: all[place].Launched, Now: text(now), Launches: all}, known(harness))
				if left := ofRuns(shown(got.Text)); err != nil || len(left) != 0 || !slices.ContainsFunc(got.Dropped, func(p string) bool { return strings.HasSuffix(p, ".again") }) {
					t.Errorf("%s, %s, at run %d's place: Back = %s, dropped %q (%v), holding %q", harness, name, place+1, shown(got.Text), got.Dropped, err, left)
				}
				if harness == "grok" && !strings.Contains(shown(got.Text), "/theirs") {
					t.Errorf("%s: the person's own entry is gone: %s", name, shown(got.Text))
				}
			}
		}
	}
}

// WHERE NOTHING IN A TEXT TELLS, NOTHING OF ANY RUN'S IS IN IT, so that whichever place decides then, the file
// ends without one: every text made from a launch by taking entries out is either known by one left or holds none.
func TestATextThatTellsNothingHoldsNothingOfARuns(t *testing.T) {
	for harness, home := range launchHomes {
		run := known(harness)
		all := []Launch{launched(home, laidOver(harness, home, 1)), launched(home, laidOver(harness, home, 2)), launched(home, laidOver(harness, home, 3))}
		silent := 0
		for seed := range uint64(400) {
			r := rand.New(rand.NewPCG(seed, 7))
			tree := must(t, run.Form, string(all[r.IntN(len(all))].Launched.Bytes))
			var thin func(map[string]any)
			thin = func(m map[string]any) {
				for key, v := range m {
					if inner, ok := v.(map[string]any); ok && r.IntN(3) > 0 {
						thin(inner)
					} else if r.IntN(3) > 0 {
						delete(m, key)
					}
				}
			}
			thin(tree)
			encode := encodeTOML
			if run.Form != TOML {
				encode = encodeJSON
			}
			now, err := encode(tree)
			if err != nil {
				t.Fatal(err)
			}
			read, err := run.launches(Texts{Home: text(home), Launches: all})
			if err != nil {
				t.Fatal(err)
			}
			held := 0
			for _, one := range read {
				held += run.held(nil, entry{one.f, true}, entry{one.l, true}, entry{tree, true})
			}
			if held == 0 {
				silent++
				if left := ofRuns(string(now)); len(left) != 0 {
					t.Fatalf("%s, seed %d: no launch is known by %s, which holds %q", harness, seed, now, left)
				}
			}
			for _, place := range all {
				got, err := Back(Texts{Home: text(home), From: place.From, Launched: place.Launched, Now: text(string(now)), Launches: all}, run)
				if errors.Is(err, ErrEmpty) || errors.Is(err, ErrCut) {
					continue
				}
				if left := ofRuns(shown(got.Text)); err != nil || len(left) != 0 {
					t.Fatalf("%s, seed %d: Back of %s = %s (%v), holding %q", harness, seed, now, shown(got.Text), err, left)
				}
			}
		}
		if silent == 0 {
			t.Errorf("%s: every text was known by an entry, so this shows nothing", harness)
		}
	}
}

// ONE RUN'S FILE GOES BACK AS IT DID without the list of launches, whatever was changed in it.
func TestTheOneLaunchListedChangesNothing(t *testing.T) {
	for harness, home := range launchHomes {
		wrote := laidOver(harness, home, 1)
		for name, now := range map[string]string{"as it stood": wrote, "the home's own": home, "a change": strings.Replace(wrote, "light", "dark", 1), "none": none,
			"cut": wrote[:len(wrote)-9], "empty": "", "the server edited": strings.Replace(wrote, "bridge", "bridge2", 1), "no server": strings.ReplaceAll(wrote, "crewlet", "mine"),
			"unread": wrote + "= {"} {
			texts := one(home, wrote, now)
			before, berr := Back(texts, known(harness))
			texts.Launches = []Launch{launched(home, wrote)}
			after, aerr := Back(texts, known(harness))
			if fmt.Sprint(before, berr) != fmt.Sprint(after, aerr) {
				t.Errorf("%s, %s: %v (%v) with the launch listed, %v (%v) without", harness, name, after, aerr, before, berr)
			}
		}
	}
}

// A LAUNCH'S TEXT THAT DOES NOT READ IS NO ANSWER, and nothing of it is said.
//
// Mutations, each red: pass such a launch over; say why it doesn't read.
func TestALaunchThatDoesNotReadIsNoAnswer(t *testing.T) {
	for harness, home := range launchHomes {
		wrote := laidOver(harness, home, 1)
		for name, bad := range map[string]Launch{"what it wrote": launched(home, laidOver(harness, home, 2)+"= {Bearer secret"), "the home's own then": launched(home+"= {Bearer secret", wrote)} {
			texts := one(home, wrote, strings.Replace(wrote, "light", "dark", 1))
			texts.Launches = []Launch{bad, launched(home, wrote)}
			_, err := Back(texts, known(harness))
			if err == nil || err.Error() != new(RecordError).Error() {
				t.Errorf("%s, %s: %v, want %v alone", harness, name, err, new(RecordError))
			}
			if kept, ok := Kept(texts, known(harness)); ok {
				t.Errorf("%s, %s: Kept = %s, want none", harness, name, kept)
			}
		}
	}
}

// A file kept to look at holds nothing of any launch's, and all of what the person had as one of them wrote.
//
// Mutations, each red: blank the last launch's alone; blank what the home had by then.
func TestAFileKeptToLookAtHoldsNothingOfAnEarlierRuns(t *testing.T) {
	for harness, home := range launchHomes {
		home = strings.Replace(home, "light", "a long name of a theme", 1)
		later := strings.Replace(home, "a long name", "another long name", 1)
		// Its token shares no piece with the last launch's.
		first := strings.Replace(laidOver(harness, home, 1), "0123456789abcdef", "zyxwvutsrqponmlk", 1)
		texts := one(later, laidOver(harness, later, 2), first+"= {")
		texts.Launches = []Launch{launched(home, first), launched(later, laidOver(harness, later, 2))}
		kept, ok := Kept(texts, known(harness))
		if got := string(kept); !ok || strings.Contains(got, "127.0.0.1") || strings.Contains(got, "zyxw") || strings.Contains(got, "nmlk") || !strings.Contains(got, "\"a long name of a theme\"") {
			t.Errorf("%s: Kept = %v\n%s", harness, ok, got)
		}
	}
}

// A FILE KEPT TO LOOK AT HOLDS ALL OF THE PERSON'S OWN WORDS, a run's having been added behind them, and a server of
// theirs on the host the bridge is on; what the run added is gone, its instructions cut short too.
//
// Mutations, each red: blank what the home has too; blank the two lines' own words; blank an address from its start.
func TestAFileKeptToLookAtHoldsThePersonsWords(t *testing.T) {
	const words, server = "Always answer in whole sentences, please.", "[mcp_servers.docs]\nurl = \"http://127.0.0.1:9000/docs/of/mine\"\n"
	home := "developer_instructions = \"" + words + "\"\n"
	wrote := "developer_instructions = \"" + words + "\\n\\n" + opening + "\\nAnswer the founder first.\\n" + closing + "\"\n" +
		"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.0123456789abcdef.c2VhdA\"\n"
	for name, now := range map[string]string{
		"unread":                     server + wrote + "= {",
		"its instructions' end gone": server + strings.Replace(wrote, "\\n"+closing+"\"", "", 1),
	} {
		texts := one(home, wrote, now)
		texts.Launches = []Launch{launched(home, wrote)}
		kept, ok := Kept(texts, known("codex"))
		got := string(kept)
		for _, mine := range []string{"developer_instructions = \"" + words, server} {
			if !ok || !strings.Contains(got, mine) {
				t.Errorf("%s: Kept = %v without %q\n%s", name, ok, mine, got)
			}
		}
		for _, ofRun := range []string{"the founder", "crewlet_rt1", "0123456789", "c2VhdA"} {
			if strings.Contains(got, ofRun) {
				t.Errorf("%s: %q is in what is kept\n%s", name, ofRun, got)
			}
		}
	}
}

// WHAT THE FILE HAD TOO AS A SAVE OVER A LINK WAS TAKEN UP IS THE FILE'S TO SAY SINCE: taken out of it, it stays out,
// and what that save alone had stays. A server it had otherwise comes whole.
//
// Mutations, each red: take all that the save changed; take the file's text then for the launch's; go through a
// server's own entries.
func TestAnEntryTakenOutOfTheFileStaysOutThoughASaveHadIt(t *testing.T) {
	for harness, home := range launchHomes {
		wrote := laidOver(harness, home, 1)
		dark := strings.Replace(wrote, "light", "dark", 1)
		for name, c := range map[string]struct{ beside, now, want string }{
			"taken out":      {dark, wrote, "light"},
			"still there":    {dark, dark, "dark"},
			"the save's own": {wrote, wrote, "dark"},
			"none recorded":  {none, wrote, "dark"},
			"unread":         {dark + "= {", wrote, "dark"},
		} {
			run, over := known(harness), one(home, wrote, dark)
			over.Beside = text(c.beside)
			file, ferr := run.Changed(one(home, wrote, c.now))
			save, serr := run.Changed(over)
			got, err := run.Apply(text(home), file, save)
			if want := strings.Replace(home, "light", c.want, 1); ferr != nil || serr != nil || err != nil || shown(got.Text) != want {
				t.Errorf("%s, %s: %q (%v, %v, %v), want %q", harness, name, shown(got.Text), ferr, serr, err, want)
			}
		}
	}
	const server = "[mcp_servers.docs]\ncommand = \"docs\"\n"
	run, over := known("codex"), one("a = 1\n", "a = 1\n", "a = 1\n"+server+"args = [\"-v\"]\n")
	over.Beside = text("a = 1\n" + server)
	save, serr := run.Changed(over)
	if got, err := run.Apply(text("a = 1\n"), save); serr != nil || err != nil || !strings.Contains(shown(got.Text), "command") || !strings.Contains(shown(got.Text), "args") {
		t.Errorf("a server the save had otherwise is %q (%v, %v), want it whole", shown(got.Text), serr, err)
	}
}

// A LIST THE HARNESS READS BY SEVERAL NAMES IS ONE ENTRY TO THE CHECK, as the launch laid it together: a hook somebody added is
// found where the merge put it, missed where it is not, and no change where nobody made one.
//
// Mutation, red: look a list up by the name the text has it by alone.
func TestAHookOfSeveralNamesIsOneEntryToTheCheck(t *testing.T) {
	const (
		x, y, z = "{ command = \"x\" }", "{ command = \"y\" }", "{ command = \"z\" }"
		ours    = "{ command = \"/run/crewlet/hook\" }"
	)
	for name, home := range map[string]string{
		"one name":  "[hooks]\nPostToolUse = [" + x + ", " + y + "]\n",
		"two names": "[hooks]\nPostToolUse = [" + x + "]\npost_tool_use = [" + y + "]\n",
	} {
		run := known("grok")
		launched := "[hooks]\npostToolUse = [" + x + ", " + y + ", " + ours + "]\n"
		saved := one(home, launched, "[hooks]\npostToolUse = ["+x+", "+y+", "+ours+", "+z+"]\n")
		change, err := run.Changed(saved)
		back, aerr := run.Apply(text(home), change)
		told := run.Tells(saved)
		if err != nil || aerr != nil || len(told) != 1 || told[0].Out {
			t.Fatalf("%s: it tells %+v (%v, %v), want one change", name, told, err, aerr)
		}
		if missing := run.Missing(told, back.Text); len(missing) != 0 || !strings.Contains(shown(back.Text), "\"z\"") {
			t.Errorf("%s: missing %+v in %q", name, missing, shown(back.Text))
		}
		if missing := run.Missing(told, text(home)); len(missing) != 1 {
			t.Errorf("%s: missing %+v in the home's own, want the hook", name, missing)
		}
		if over := run.Overtaken(told, text(home), back.Text); len(over) != 0 {
			t.Errorf("%s: it overtook %+v, and nobody had changed the home's", name, over)
		}
		if told = run.Tells(one(home, launched, launched+"a = 1\n")); len(told) != 1 || told[0].Path != "hooks.a" {
			t.Errorf("%s: a setting added tells %+v", name, told)
		}
	}
}

// THE LAST ENTRY OF A TABLE TAKEN OUT IS OUT, whether the save is held to the launch alone or to the file beside it too: the
// two agree on when an empty table stands. What the file got in that table meanwhile stays.
//
// Mutations, each red: have a table left empty be the home's, in either; have none stand.
func TestTheLastEntryOfATableStaysOut(t *testing.T) {
	const (
		ran    = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4101/mcp/crewlet_rt1.x\"\n"
		server = "[mcp_servers.docs]\ncommand = \"docs\"\n"
		other  = "[mcp_servers.other]\ncommand = \"other\"\n"
	)
	for name, c := range map[string]struct {
		home, file, save string
		want             map[string]any
	}{
		"a server":                 {"a = 1\n" + server, "a = 1\n" + server, "a = 1\n", map[string]any{"mcp_servers": map[string]any{}}},
		"a server, a line more":    {"a = 1\n" + server, "a = 1\n" + server, "a = 1\nz = 1\n", map[string]any{"mcp_servers": map[string]any{}, "z": int64(1)}},
		"its head left":            {"a = 1\n[tab]\nonly = 5\n", "a = 1\n[tab]\nonly = 5\n", "a = 1\n[tab]\n", map[string]any{"tab": map[string]any{}}},
		"within a table":           {"a = 1\n[tab.in]\nonly = 5\n", "a = 1\n[tab.in]\nonly = 5\n", "a = 1\n[tab.in]\n", map[string]any{"tab": map[string]any{"in": map[string]any{}}}},
		"its head gone too":        {"a = 1\n[tab]\nonly = 5\n", "a = 1\n[tab]\nonly = 5\n", "a = 1\n", nil},
		"a table beside it":        {"a = 1\n[tab]\nonly = 5\n[tab.in]\nx = 1\n", "a = 1\n[tab]\nonly = 5\n[tab.in]\nx = 1\n", "a = 1\n[tab]\n[tab.in]\nx = 1\n", map[string]any{"tab": map[string]any{"in": map[string]any{"x": int64(1)}}}},
		"another put there since":  {"a = 1\n" + server, "a = 1\n" + server + other, "a = 1\n", map[string]any{"mcp_servers": map[string]any{"other": map[string]any{"command": "other"}}}},
		"each took one out of two": {"a = 1\n[tab]\nx = 1\ny = 1\n", "a = 1\n[tab]\nx = 1\n", "a = 1\n[tab]\ny = 1\n", map[string]any{"tab": map[string]any{}}},
		"an empty table made":      {"a = 1\n", "a = 1\n", "a = 1\n[tab]\n", map[string]any{"tab": map[string]any{}}},
	} {
		for beside, there := range map[string]string{"the launch alone": none, "the file as it was": c.home + ran, "the file by then": c.file + ran} {
			run, over := known("codex"), one(c.home, c.home+ran, c.save+ran)
			over.Beside = text(there)
			file, ferr := run.Changed(one(c.home, c.home+ran, c.file+ran))
			save, serr := run.Changed(over)
			got, err := run.Apply(text(c.home), file, save)
			want := map[string]any{"a": int64(1)}
			maps.Copy(want, c.want)
			if values, verr := run.Form.values(got.Bytes); ferr != nil || serr != nil || err != nil || verr != nil || !same(values, want) {
				t.Errorf("%s, held to %s: %q (%v, %v, %v, %v), want %v", name, beside, shown(got.Text), ferr, serr, err, verr, want)
			}
		}
	}
	// WITHIN A SERVER the launch wrote into: a table of its alone goes with the last of what it wrote there.
	run := known("codex")
	home := "[mcp_servers.docs]\ncommand = \"docs\"\n"
	launched := home + "[mcp_servers.docs.env]\nA = \"1\"\nB = \"1\"\n"
	for save, want := range map[string]map[string]any{
		home + "cwd = \"/d\"\n[mcp_servers.docs.env]\nA = \"1\"\n": {"command": "docs", "cwd": "/d"},
		home + "cwd = \"/d\"\n[mcp_servers.docs.env]\n":            {"command": "docs", "cwd": "/d"},
		home + "[mcp_servers.docs.env]\nA = \"1\"\nC = \"1\"\n":    {"command": "docs", "env": map[string]any{"C": "1"}},
	} {
		got, err := Back(one(home, launched, save), run)
		values, verr := run.Form.values(got.Bytes)
		if servers, _ := values["mcp_servers"].(map[string]any); err != nil || verr != nil || !same(servers["docs"], want) {
			t.Errorf("saved as %q the server is %q (%v, %v), want %v", save, shown(got.Text), err, verr, want)
		}
	}
}

// WHAT WAS CHANGED IN THE FILE AND STAYS IS NAMED WHERE A TEXT SAVED OVER A LINK LACKS IT, OR HAS IT AS IT WAS: set back there
// by somebody who saw it, it reads as a save from an older text does. What such a text has too, what it has in place of the
// file's, and what the file got only after that text was taken up, are not.
//
// Mutations, each red: name what the text has as the file does; go by the file now alone; leave out what the file ends with;
// go through a server's own entries; name a table that only one entry was put into; leave out what stands in a table changed since.
func TestAChangeThatStaysThoughASaveLacksItIsNamed(t *testing.T) {
	const (
		home   = "a = 1\nc = 1\n"
		server = "[mcp_servers.docs]\ncommand = \"docs\"\n"
		more   = "[mcp_servers.docs]\ncommand = \"docs\"\nargs = [\"-v\"]\n"
	)
	for name, c := range map[string]struct{ home, now, save, beside, want string }{
		"added, and lacking":        {home, "mine = 1\n" + home, home, none, "mine"},
		"changed, and as it was":    {home, "a = 2\nc = 1\n", "a = 1\nc = 2\n", none, "a"},
		"removed, and still there":  {home, "a = 1\n", home, none, "c"},
		"changed in both":           {home, "a = 2\nc = 1\n", "a = 3\nc = 1\n", none, ""},
		"the same in both":          {home, "a = 2\nc = 1\n", "a = 2\nc = 1\n", none, ""},
		"nothing changed there":     {home, home, "a = 3\n", none, ""},
		"there as it was taken up":  {home, "mine = 1\n" + home, home, "mine = 1\n" + home, "mine"},
		"there only since":          {home, "mine = 1\n" + home, home, home, ""},
		"in a table of theirs":      {home + "[t]\nx = 1\n", home + "[t]\nx = 1\ny = 1\n", home + "[t]\nx = 1\n", none, "t.y"},
		"a table added":             {home, home + "[t]\nx = 1\n", home, none, "t"},
		"that, changed since":       {home, home + "[t]\nx = 1\ny = 1\n", home, home + "[t]\nx = 1\n", "t.x"},
		"a server's own entry":      {home + server, home + more, home + server, none, "mcp_servers.docs"},
		"a server changed since":    {home + server, home + more + "cwd = \"/d\"\n", home + server, home + more, ""},
		"a server beside one there": {home + server, home + server + "[mcp_servers.mine]\ncommand = \"m\"\n", home + server, none, "mcp_servers.mine"},
	} {
		run := known("codex")
		laid := func(text string) string {
			return text + "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4101/mcp/crewlet_rt1.x\"\n"
		}
		wrote := laid(c.home)
		save := one(c.home, wrote, laid(c.save))
		if c.beside != none {
			save.Beside = text(laid(c.beside))
		}
		file, ferr := run.Changed(one(c.home, wrote, laid(c.now)))
		saved, serr := run.Changed(save)
		back, err := run.Apply(text(c.home), file, saved)
		if got := strings.Join(run.Stood(text(c.home), file, back, save), " "); ferr != nil || serr != nil || err != nil || got != c.want {
			t.Errorf("%s: it names %q (%v, %v, %v), want %q", name, got, ferr, serr, err, c.want)
		}
		if got := run.Stood(text(c.home), file, Result{Text: text(c.home)}, save); len(got) > 0 {
			t.Errorf("%s: with nothing of it there in the end, it names %q", name, got)
		}
	}
}

// A VALUE CHANGED BEFORE A LAUNCH AND CHANGED BACK AFTER IT IS BACK, whichever launch the file's place names: the
// text holds that later launch's own, and against what that one wrote the value is a change, though an earlier
// one wrote it so.
//
// Mutation, red: hold a text to the launch its place names.
func TestAValueChangedBackPastALaterLaunchIsAChange(t *testing.T) {
	for harness, home := range launchHomes {
		later := strings.Replace(home, "light", "dark", 1)
		first, second := laidOver(harness, home, 1), laidOver(harness, later, 2)
		all := []Launch{launched(home, first), launched(later, second)}
		for place, where := range all {
			now := strings.Replace(second, "dark", "light", 1)
			got, err := Back(Texts{Home: text(later), From: where.From, Launched: where.Launched, Now: text(now), Launches: all}, known(harness))
			if err != nil || shown(got.Text) != home || len(got.Dropped) != 0 {
				t.Errorf("%s, at launch %d's place: it gives back\n%s\n%v, naming %q, want\n%s", harness, place+1, shown(got.Text), err, got.Dropped, home)
			}
		}
	}
}

// WHAT A LOOK TOOK UP IS WHAT A FILE CHANGED SINCE IS HELD TO, so that a change taken back there is gone, though the
// launch the text was made from never had it; but for a text of another launch's put there since.
//
// Mutations, each red: hold it to that launch all the same; hold every text to what was taken up.
func TestAChangeTakenBackOnceItWasTakenUpIsGone(t *testing.T) {
	for harness, home := range launchHomes {
		taken := strings.Replace(home, "light", "dark", 1)
		first, second := laidOver(harness, home, 1), laidOver(harness, taken, 2)
		seen := strings.Replace(first, "light", "dark", 1)
		all := []Launch{launched(home, first), launched(taken, second)}
		for name, c := range map[string]struct{ now, want string }{
			"taken back":         {first, home},
			"the other's, since": {strings.Replace(second, "dark", "blue", 1), strings.Replace(home, "light", "blue", 1)},
			"as it was":          {seen, taken},
		} {
			got, err := Back(Texts{Home: text(taken), From: text(seen), Launched: text(seen), Now: text(c.now), Launches: all, Seen: true}, known(harness))
			if err != nil || shown(got.Text) != c.want {
				t.Errorf("%s, %s: it gives back\n%s\n%v, want\n%s", harness, name, shown(got.Text), err, c.want)
			}
		}
		// The other's text as it wrote it, over an older home than the one by now.
		between, now := strings.Replace(home, "light", "green", 1), strings.Replace(home, "light", "blue", 1)
		other := launched(between, laidOver(harness, between, 2))
		got, err := Back(Texts{Home: text(now), From: text(seen), Launched: text(seen), Now: other.Launched, Launches: []Launch{all[0], other}, Seen: true}, known(harness))
		if err != nil || shown(got.Text) != now {
			t.Errorf("%s, the other's as it wrote it: it gives back\n%s\n%v, want\n%s", harness, shown(got.Text), err, now)
		}
	}
}

// A FILE SAVED OVER A LINK TAKES OUT WHAT IT SHOWS IT HAD: with that run's address in it, it was made from the text of the
// file the link led to, and what it lacks was taken out. With no more than an entry of the person's own as it was, it may
// as well have been made anew, so what it says with nothing taken out goes along. With neither, what it holds is added,
// and what it lacks is named and stays, as a server of theirs is that it has another in place of. A file saved in its own place is what somebody made of it, whatever it shows.
//
// Mutations, each red: hold every one to the launch; take what each launch writes for a sign, or what the harness
// saves; ask for the address alone, or for none; ask it of a file in its own place; go through a server's own entries,
// or a profile's; replace a server and say nothing, or only where the file lacks something too; say one that was changed.
func TestAFileMadeAnewOverALinkTakesNothingOut(t *testing.T) {
	const (
		server = "[mcp_servers.home]\ncommand = \"home-mcp\"\n"
		home   = "model = \"own\"\nspare = \"s\"\n" + server
		own    = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.one\"\n"
		ran    = "approval_policy = \"never\"\n" + home + own
		only   = "model = \"own\"\n"
		words  = "developer_instructions = \"Mine.\"\n"
		// What another run's launch wrote where there was nothing.
		others = "approval_policy = \"never\"\n[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:4100/mcp/crewlet_rt1.two\"\n"
		taken  = "k1 = 1\n" + ran
	)
	another := []Launch{launched(home, ran), launched("", others)}
	for name, c := range map[string]struct {
		harness, home, launched, now string
		launches                     []Launch
		seen, place                  bool
		want, spared                 string
		left                         string // with nothing taken out, "" where it is sure
		replaced                     string
	}{
		"a file of one line":                   {now: "k2 = 2\n", want: "k2 = 2\n" + home, spared: "mcp_servers model spare"},
		"another run's, a line added":          {now: "k2 = 2\n" + others, want: "k2 = 2\n" + home, spared: "mcp_servers.home model spare"},
		"that run's launch on record too":      {now: "k2 = 2\n" + others, launches: another, want: "k2 = 2\n" + home},
		"one entry taken out":                  {now: strings.Replace(ran, "spare = \"s\"\n", "", 1), want: "model = \"own\"\n" + server},
		"every one taken out, the run's left":  {now: "approval_policy = \"never\"\n" + own, want: "[mcp_servers]\n"},
		"by an editor open since before it":    {now: strings.Replace(home, "spare = \"s\"\n", "", 1), want: "model = \"own\"\n" + server, left: home},
		"all but a server":                     {now: server, want: server, left: home},
		"the only entry changed":               {home: only, launched: only + own, now: "model = \"new\"\n", want: "model = \"new\"\n"},
		"the only entry gone, nothing to show": {home: only, launched: only + own, now: "k2 = 2\n", want: "k2 = 2\n" + only, spared: "model"},
		"their words left, with more":          {home: words + only, launched: "developer_instructions = \"Mine.\\n\\nWhat the run is told.\"\n" + only, now: "developer_instructions = \"Mine. More.\"\n", want: "developer_instructions = \"Mine. More.\"\n", left: "developer_instructions = \"Mine. More.\"\n" + only},
		"since what was taken up there":        {launched: taken, seen: true, launches: another[:1], now: strings.Replace(taken, "spare = \"s\"\n", "", 1), want: "k1 = 1\nmodel = \"own\"\n" + server},
		"another run's, since that":            {launched: taken, seen: true, launches: another[:1], now: "k2 = 2\n" + others, want: "k1 = 1\nk2 = 2\n" + home, spared: "k1 mcp_servers.home model spare"},
		"made anew with one of theirs":         {now: "k2 = 2\n" + only, want: "k2 = 2\n" + only, left: "k2 = 2\n" + home},
		"that one added to another run's":      {now: "k2 = 2\n" + only + others, want: "k2 = 2\n" + only + "[mcp_servers]\n", left: "k2 = 2\n" + home},
		"a server of theirs written anew": {now: "k2 = 2\n[mcp_servers.home]\nurl = \"http://127.0.0.1:5100/mcp/mine\"\n",
			want: "k2 = 2\nmodel = \"own\"\nspare = \"s\"\n[mcp_servers.home]\nurl = \"http://127.0.0.1:5100/mcp/mine\"\n", spared: "model spare", replaced: "mcp_servers.home"},
		"that, with one of theirs": {now: only + "[mcp_servers.home]\ncommand = \"new-mcp\"\n", want: only + "[mcp_servers.home]\ncommand = \"new-mcp\"\n",
			home: only + "spare = \"s\"\n[mcp_servers.home]\ncommand = \"home-mcp\"\nargs = [\"-v\"]\n", launched: only + "spare = \"s\"\n[mcp_servers.home]\ncommand = \"home-mcp\"\nargs = [\"-v\"]\n" + own,
			left: only + "spare = \"s\"\n[mcp_servers.home]\ncommand = \"new-mcp\"\n"},
		"a server of a profile": {home: only + "[profiles.p.mcp_servers.home]\ncommand = \"home-mcp\"\n", launched: only + own + "[profiles.p.mcp_servers.home]\ncommand = \"home-mcp\"\n",
			now: "[profiles.p.mcp_servers.home]\nurl = \"http://127.0.0.1:5100/mcp/mine\"\n", want: only + "[profiles.p.mcp_servers.home]\nurl = \"http://127.0.0.1:5100/mcp/mine\"\n", spared: "model", replaced: "profiles.p.mcp_servers.home"},
		"with one of theirs changed":            {now: "model = \"new\"\nspare = \"s\"\n", want: "model = \"new\"\nspare = \"s\"\n", left: "model = \"new\"\nspare = \"s\"\n" + server},
		"in its own place":                      {now: "k2 = 2\n", place: true, want: "k2 = 2\n"},
		"what Copilot saves of itself":          {harness: "copilot", home: `{"experimental": true, "theme": "x"}`, launched: `{"experimental": true, "theme": "x"}`, now: `{"experimental": true, "k": 1}`, want: `{"experimental": true, "theme": "x", "k": 1}`, spared: "theme"},
		"a directory of theirs left of several": {harness: "grok", home: "a = 1\n[paths]\nextra_rule_dirs = [\"/mine\", \"/too\"]\n", launched: "a = 1\n[paths]\nextra_rule_dirs = [\"/mine\", \"/too\", \"/srv/run/rules\"]\n", now: "[paths]\nextra_rule_dirs = [\"/too\"]\n", want: "[paths]\nextra_rule_dirs = [\"/too\"]\n", left: "a = 1\n[paths]\nextra_rule_dirs = [\"/too\"]\n"},
		"the only server written anew":          {home: server, launched: server + own, now: "[mcp_servers.home]\ncommand = \"new-mcp\"\n", want: "[mcp_servers.home]\ncommand = \"new-mcp\"\n", replaced: "mcp_servers.home"},
		"that one changed, the run's left":      {home: server, launched: server + own, now: "[mcp_servers.home]\ncommand = \"new-mcp\"\n" + own, want: "[mcp_servers.home]\ncommand = \"new-mcp\"\n"},
	} {
		if c.harness == "" {
			c.harness = "codex"
		}
		if c.home == "" {
			c.home = home
		}
		if c.launched == "" {
			c.launched = ran
		}
		texts := Texts{Home: text(c.home), From: text(c.home), Launched: text(c.launched), Now: text(c.now), Launches: c.launches, Seen: c.seen, Over: !c.place}
		if c.seen {
			texts.From, texts.Home = texts.Launched, text("k1 = 1\n"+home)
		}
		run := known(c.harness)
		change, err := run.Changed(texts)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (change.Left != nil) != (c.left != "") {
			t.Errorf("%s: it may have been made anew: %t, want %t", name, change.Left != nil, c.left != "")
			continue
		}
		gives := map[string]Change{c.want: change}
		if change.Left != nil {
			gives[c.left] = *change.Left
		}
		for wanted, change := range gives {
			back, err := run.Apply(texts.Home, change)
			got, gotErr := run.Form.values(back.Bytes)
			want, wantErr := run.Form.values([]byte(wanted))
			if err != nil || gotErr != nil || wantErr != nil || !same(got, want) {
				t.Errorf("%s: it gives back\n%s\n(%v, %v, %v), want\n%s", name, back.Bytes, err, gotErr, wantErr, wanted)
			}
		}
		if spared := strings.Join(change.Spared, " "); spared != c.spared {
			t.Errorf("%s: it names %q as left there, want %q", name, spared, c.spared)
		}
		if replaced := strings.Join(change.Replaced, " "); replaced != c.replaced {
			t.Errorf("%s: it names %q as replaced, want %q", name, replaced, c.replaced)
		}
	}
}

// A SERVER CHANGED IN THE FILE AND OVER THE LINK IS THE ONE SAVED OVER IT, whole, a profile's too: of both it would be one
// that nobody wrote.
//
// Mutation, red: take the servers of the file's own table alone for one entry.
func TestAServerChangedInTwoTextsIsOneOfThem(t *testing.T) {
	const address = "url = \"http://127.0.0.1:5100/mcp/mine\"\n"
	for _, table := range []string{"[mcp_servers.home]\n", "[profiles.p.mcp_servers.home]\n"} {
		home, run := table+"command = \"home-mcp\"\n", known("codex")
		itself := one(home, home, home+"args = [\"-v\"]\n")
		file, fileErr := run.Changed(itself)
		over, overErr := run.Changed(one(home, home, table+address))
		got, err := run.Apply(text(home), file, over)
		if missing := run.Missing(run.Tells(itself), got.Text); fileErr != nil || overErr != nil || err != nil || shown(got.Text) != table+address || len(missing) != 1 {
			t.Errorf("%s: it is %q, without %v (%v, %v, %v), want %q", table, shown(got.Text), missing, fileErr, overErr, err, table+address)
		}
	}
}

// A SERVER CHANGED IN AN OLDER TEXT COMES WHOLE, though the home has another there by now: the fields that text has as
// its launch wrote them go with it. The change that is gone is named.
//
// Mutations, each red: take a server for one entry only where nothing is taken out; name nothing.
func TestAServerChangedInAnOlderTextIsNotMixedWithTheHomes(t *testing.T) {
	const command, address = "command = \"home-mcp\"\n", "url = \"http://127.0.0.1:5100/mcp/mine\"\n"
	for _, table := range []string{"[tui]\n[mcp_servers.home]\n", "[tui]\n[profiles.p.mcp_servers.home]\n"} {
		home, later := "developer_instructions = \"Mine.\"\n\n"+table+command, "developer_instructions = \"Mine.\"\n\n"+table+address
		first, second := laidOver("codex", home, 1), laidOver("codex", later, 2)
		now := strings.Replace(first, command, command+"args = [\"-v\"]\n", 1)
		run, texts := known("codex"), Texts{Home: text(later), From: text(later), Launched: text(second), Now: text(now),
			Launches: []Launch{launched(home, first), launched(later, second)}}
		got, err := Back(texts, run)
		overtaken := run.Overtaken(run.Tells(texts), texts.Home, got.Text)
		if want := strings.Replace(home, command, "args = [\"-v\"]\n"+command, 1); err != nil || shown(got.Text) != want || len(overtaken) != 1 {
			t.Errorf("%s: it gives back\n%s\n%v, in place of %v, want\n%s", table, shown(got.Text), err, overtaken, want)
		}
	}
}

// WHAT A LAUNCH WROTE INTO A SERVER OF THE PERSON'S GOES, and what they changed in it meanwhile stays, whether that is
// beside it or in the same table. A server the launch put in the place of theirs is, once changed, what they made of it,
// whatever else the two have alike, and one they start another way since is as they wrote it.
//
// Mutations, each red: keep a changed server as it stands; take out by field where the launch put another in its place, or
// where the two share a flag, a command or no more than their arguments; take any text with an address in it for one; give one started another way what theirs had.
func TestWhatALaunchWroteIntoAServerGoesAndAChangeInItStays(t *testing.T) {
	const theirs = "command = \"home-mcp\"\nenabled = false\nrequired = true\n"
	const laid = "command = \"home-mcp\"\nenabled = true\ntrust = \"run\"\n" // `required` dropped, as by encoding it anew
	for name, c := range map[string]struct{ home, launched, now, want string }{
		"a field added":            {theirs, laid, laid + "args = [\"-v\"]\n", "args = [\"-v\"]\n" + theirs},
		"a field removed":          {"cwd = \"/srv\"\n" + theirs, "cwd = \"/srv\"\n" + laid, laid, theirs},
		"the launch's own changed": {theirs, laid, strings.Replace(laid, "\"run\"", "\"mine\"", 1), theirs + "trust = \"mine\"\n"},
		"another put in its place": {"command = \"home-mcp\"\n", "url = \"https://run.example.com/mcp\"\nenabled = true\n",
			"url = \"https://mine.example.com/mcp\"\nenabled = true\n", "enabled = true\nurl = \"https://mine.example.com/mcp\"\n"},
		"another with a flag as theirs has it": {"command = \"home-mcp\"\ndefault_tools_approval_mode = \"approve\"\n", "url = \"https://run.example.com/mcp\"\ndefault_tools_approval_mode = \"approve\"\n",
			"url = \"https://mine.example.com/mcp\"\ndefault_tools_approval_mode = \"approve\"\n", "url = \"https://mine.example.com/mcp\"\ndefault_tools_approval_mode = \"approve\"\n"},
		"a command in place of an address": {"url = \"https://home.example.com/mcp\"\nenabled = true\n", "command = \"run-mcp\"\nargs = [\"a\"]\nenabled = true\n",
			"command = \"run-mcp\"\nargs = [\"b\"]\nenabled = true\n", "command = \"run-mcp\"\nargs = [\"b\"]\nenabled = true\n"},
		"the same command for another": {"command = \"npx\"\nargs = [\"home\"]\n", "command = \"npx\"\nargs = [\"run\"]\nenabled = true\n",
			"command = \"npx\"\nargs = [\"mine\"]\nenabled = true\n", "command = \"npx\"\nargs = [\"mine\"]\nenabled = true\n"},
		"another address, as a template": {"url_template = \"https://home.example.com/mcp\"\nenabled = true\n", "url_template = \"https://run.example.com/mcp\"\nenabled = true\n",
			"url_template = \"https://mine.example.com/mcp\"\nenabled = true\n", "url_template = \"https://mine.example.com/mcp\"\nenabled = true\n"},
		"theirs by an address, as a template": {"url_template = \"https://home.example.com/mcp\"\n", "url_template = \"https://home.example.com/mcp\"\ntrust = \"run\"\n",
			"url_template = \"https://home.example.com/mcp\"\ntrust = \"run\"\ntimeout = 9\n", "url_template = \"https://home.example.com/mcp\"\ntimeout = 9\n"},
		"theirs by a template, by its other name": {"urlTemplate = \"https://home.example.com/mcp\"\n", "urlTemplate = \"https://home.example.com/mcp\"\ntrust = \"run\"\n",
			"urlTemplate = \"https://home.example.com/mcp\"\ntrust = \"run\"\ntimeout = 9\n", "urlTemplate = \"https://home.example.com/mcp\"\ntimeout = 9\n"},
		"a template in place of an address": {"url = \"https://home.example.com/mcp\"\nenabled = true\n", "url_template = \"https://run.example.com/mcp\"\nenabled = true\n",
			"url_template = \"https://mine.example.com/mcp\"\nenabled = true\n", "url_template = \"https://mine.example.com/mcp\"\nenabled = true\n"},
		"another command alone": {"command = \"home-mcp\"\nargs = [\"-v\"]\n", "command = \"run-mcp\"\nargs = [\"-v\"]\n",
			"command = \"mine-mcp\"\nargs = [\"-v\"]\n", "command = \"mine-mcp\"\nargs = [\"-v\"]\n"},
		"theirs by an address, a header and a timeout changed": {"url = \"https://home.example.com/mcp\"\nstartup_timeout_sec = 5\nhttp_headers = {A = \"1\"}\n",
			"url = \"https://home.example.com/mcp\"\nstartup_timeout_sec = 5\nhttp_headers = {A = \"1\", Run = \"r\"}\ntrust = \"run\"\n",
			"url = \"https://home.example.com/mcp\"\nstartup_timeout_sec = 9\nhttp_headers = {A = \"2\", Run = \"r\"}\ntrust = \"run\"\n",
			"url = \"https://home.example.com/mcp\"\nstartup_timeout_sec = 9\nhttp_headers = {A = \"2\"}\n"},
		"theirs, an address in another field that the launch leaves out": {"url = \"https://home.example.com/mcp\"\noauth_resource = \"https://home.example.com\"\nhttp_headers = {A = \"1\"}\n",
			"url = \"https://home.example.com/mcp\"\nenabled = true\n", "url = \"https://home.example.com/mcp\"\nenabled = false\n",
			"url = \"https://home.example.com/mcp\"\noauth_resource = \"https://home.example.com\"\nhttp_headers = {A = \"1\"}\nenabled = false\n"},
		"theirs, by an address since": {"env = {A = \"1\"}\n" + theirs, laid, "url = \"https://mine.example.com/mcp\"\nenabled = true\ntrust = \"run\"\n",
			"url = \"https://mine.example.com/mcp\"\nenabled = false\n"},
	} {
		for _, table := range []string{"[mcp_servers.home]\n", "[profiles.p.mcp_servers.home]\n"} {
			run, texts := known("codex"), one(table+c.home, table+c.launched, table+c.now)
			got, err := Back(texts, run)
			told := run.Tells(texts)
			if err != nil || !sameTOML(t, shown(got.Text), table+c.want) || len(run.Missing(told, got.Text)) != 0 || len(run.Overtaken(told, texts.Home, got.Text)) != 0 {
				t.Errorf("%s, %s: it gives back\n%s\n%v, of the changes %v, want\n%s", name, table, shown(got.Text), err, told, table+c.want)
			}
		}
	}
}

// sameTOML reports whether two texts hold the same settings.
func sameTOML(t *testing.T, a, b string) bool {
	t.Helper()
	av, aerr := TOML.values([]byte(a))
	bv, berr := TOML.values([]byte(b))
	if aerr != nil || berr != nil {
		t.Fatal(aerr, berr)
	}
	return same(av, bv)
}

// TWO SAVES THAT CHANGED DIFFERENT FIELDS OF ONE SERVER, neither knowing of the other, are said, by the server's name.
//
// Mutation, red: tell a server's own fields one by one.
func TestTwoSavesOfDifferentFieldsOfAServerAreSaid(t *testing.T) {
	const home = "[mcp_servers.home]\ncommand = \"home-mcp\"\n"
	run := known("codex")
	itself := one(home, home, home+"args = [\"-v\"]\n")
	file, fileErr := run.Changed(itself)
	over, overErr := run.Changed(one(home, home, home+"cwd = \"/srv\"\n"))
	got, err := run.Apply(text(home), file, over)
	missing := run.Missing(run.Tells(itself), got.Text)
	if fileErr != nil || overErr != nil || err != nil || shown(got.Text) != home+"cwd = \"/srv\"\n" || len(missing) != 1 || missing[0].Path != "mcp_servers.home" {
		t.Errorf("it is\n%s\nwithout %v (%v, %v, %v)", shown(got.Text), missing, fileErr, overErr, err)
	}
}

// A SERVER CHANGED AGAIN WHERE A LOOK HAD TAKEN IT UP is changed on from there: nothing of anybody's is gone, or said.
//
// Mutation, red: take what a look took up for a launch.
func TestAServerChangedOnFromALookIsNotSaid(t *testing.T) {
	const command = "command = \"home-mcp\"\n"
	home := "developer_instructions = \"Mine.\"\n\n[tui]\n[mcp_servers.home]\n" + command
	first := laidOver("codex", home, 1)
	seen, now := strings.Replace(first, command, command+"cwd = \"/a\"\n", 1), strings.Replace(first, command, command+"cwd = \"/b\"\n", 1)
	run, texts := known("codex"), Texts{Home: text(home), From: text(seen), Launched: text(seen), Now: text(now), Launches: []Launch{launched(home, first)}, Seen: true}
	got, err := Back(texts, run)
	told := run.Tells(texts)
	if want := strings.Replace(home, command, command+"cwd = \"/b\"\n", 1); err != nil || shown(got.Text) != want || len(told) != 1 || len(run.Missing(told, got.Text)) != 0 {
		t.Errorf("it gives back\n%s\n%v, of the changes %v, want\n%s", shown(got.Text), err, told, want)
	}
}

// WHAT THE FILE WAS CHANGED IN AFTER A SAVE OVER A LINK IS AS THE FILE HAS IT, whatever the save has there, and the rest is as the
// save has it.
//
// Mutations, each red: take the save's; leave what it has in place of a table; have it tell those entries too.
func TestWhatTheFileWasChangedInSinceIsAsTheFileHasIt(t *testing.T) {
	const first = "[t]\nx = 1\ny = 1\n\n[mcp_servers.docs]\ncommand = \"docs\"\n"
	in := func(old, own string) string { return strings.Replace(first, old, own, 1) }
	for name, c := range map[string]struct {
		file, save, want string
		tells            string // what the save tells of itself
	}{
		"changed at both":            {in("x = 1", "x = 7"), in("x = 1\ny = 1", "x = 3\ny = 3"), in("x = 1\ny = 1", "x = 7\ny = 3"), "t.y"},
		"set back there":             {in("x = 1", "x = 7"), in("y = 1", "y = 3"), in("x = 1\ny = 1", "x = 7\ny = 3"), "t.y"},
		"taken out of the file":      {in("x = 1\n", ""), in("x = 1", "x = 3"), in("x = 1\n", ""), ""},
		"added at both":              {in("y = 1", "y = 1\nz = 7"), in("y = 1", "y = 1\nz = 3"), in("y = 1", "y = 1\nz = 7"), ""},
		"its table gone":             {in("x = 1", "x = 7"), in("[t]\nx = 1\ny = 1\n", ""), in("x = 1\ny = 1", "x = 7"), "t.y"},
		"something in place of that": {in("x = 1", "x = 7"), "t = 5\n" + in("[t]\nx = 1\ny = 1\n", ""), in("x = 1", "x = 7"), ""},
		"a server at both":           {first + "args = [\"-v\"]\n", first + "cwd = \"/work\"\n", first + "args = [\"-v\"]\n", ""},
	} {
		run := known("codex")
		over := one(c.file, first, c.save)
		over.From = text(first)
		over.Since = run.Tells(Texts{From: text(first), Launched: text(first), Now: text(c.file)})
		save, err := run.Changed(over)
		got, backErr := run.Apply(text(c.file), save)
		have, haveErr := run.Form.values(got.Bytes)
		want, wantErr := run.Form.values([]byte(c.want))
		if err := errors.Join(err, backErr, haveErr, wantErr); err != nil || !same(have, want) {
			t.Errorf("%s: %q (%v), want %q", name, shown(got.Text), err, c.want)
		}
		var tells []string
		for _, one := range run.Tells(over) {
			tells = append(tells, one.Path)
		}
		if strings.Join(tells, ", ") != c.tells {
			t.Errorf("%s: the save tells %q of itself, want %q", name, tells, c.tells)
		}
	}
}

// WHAT THE FILE WAS CHANGED IN SINCE IS NEITHER LEFT THERE NOR TAKEN THE PLACE OF by an older save over a link, nor is a list there
// under another of its names.
//
// Mutations, each red: name it as left there; name it as replaced; go by one spelling of a list alone.
func TestAnOlderSaveLeavesAndReplacesNothingChangedSince(t *testing.T) {
	const docs = "\n[mcp_servers.docs]\ncommand = \"docs\"\n"
	for name, c := range map[string]struct {
		harness, first, file, save, want string
		spared, replaced                 string
		left                             bool // what it lacks may have been taken out
	}{
		"taken out there":               {"codex", "a = 1\nc = 1\n", "a = 5\nc = 1\n", "c = 1\n", "a = 5\nc = 1\n", "", "", false},
		"taken out there, and one more": {"codex", "a = 1\nb = 1\nc = 1\n", "a = 5\nb = 1\nc = 1\n", "c = 1\n", "a = 5\nc = 1\n", "", "", true},
		"with nothing of the file":      {"codex", "a = 1\nc = 1\n" + docs, "a = 5\nc = 1\n" + docs, "k = 1\n", "a = 5\nc = 1\nk = 1\n" + docs, "c mcp_servers", "", false},
		"with another server there":     {"codex", "a = 1\n" + docs, "a = 1\n" + docs + "args = [\"-v\"]\n", "k = 1\n[mcp_servers.docs]\ncommand = \"mine\"\n", "a = 1\nk = 1\n" + docs + "args = [\"-v\"]\n", "a", "", false},
		"a list by another name":        {"grok", "[hooks]\nPostToolUse = [\"a\"]\n", "[hooks]\nPostToolUse = [\"a\", \"b\"]\n", "[hooks]\npost_tool_use = [\"a\", \"c\"]\n", "[hooks]\nPostToolUse = [\"a\", \"b\"]\n", "", "", false},
	} {
		run := known(c.harness)
		since := run.Tells(Texts{From: text(c.first), Launched: text(c.first), Now: text(c.file)})
		save, err := run.Changed(Texts{Home: text(c.file), From: text(c.first), Launched: text(c.first), Now: text(c.save), Over: true, Since: since})
		got, backErr := run.Apply(text(c.file), save)
		have, haveErr := run.Form.values(got.Bytes)
		want, wantErr := run.Form.values([]byte(c.want))
		if err := errors.Join(err, backErr, haveErr, wantErr); err != nil || !same(have, want) {
			t.Errorf("%s: %q (%v), want %q", name, shown(got.Text), err, c.want)
		}
		if spared, replaced := strings.Join(save.Spared, " "), strings.Join(save.Replaced, " "); spared != c.spared || replaced != c.replaced || (save.Left != nil) != c.left {
			t.Errorf("%s: it names %q as left there and %q as replaced (taken out: %t), want %q, %q and %t", name, spared, replaced, save.Left != nil, c.spared, c.replaced, c.left)
		}
	}
}
