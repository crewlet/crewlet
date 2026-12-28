package homesettings

import (
	"errors"
	"fmt"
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
