package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// hermesSpec is the spec a Hermes run's launch gives the core
// (internal/sandbox/executor's hermesCheckouts): no slot or skill directory
// of its own, every checkout answered for by the gate, its copies in skills.
func hermesSpec(skills string) checkoutSpec {
	return checkoutSpec{Gated: true, Skills: skills, Copied: filepath.Join(filepath.Dir(skills), "copied"),
		Reserved: []string{"crewlet"}}
}

// hermesLaunch runs checkout-launch over r's workspace under Hermes's
// spec and budget, own the run's own text (nil for no file) and bytes the
// bound, handed gate on stdin: what it said on stderr.
func (r repoRun) hermesLaunch(t *testing.T, own []byte, bytes int, gate checkoutGate) string {
	t.Helper()
	ownFile := filepath.Join(t.TempDir(), "system.md")
	if own != nil {
		if err := os.WriteFile(ownFile, own, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, checkoutSpec: hermesSpec(r.skills),
		Budget: &launchBudget{Form: budgetHermes, Own: []string{ownFile}, Bytes: bytes}})
	config := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(gate)
	var errs strings.Builder
	if err := checkoutLaunch(t.Context(), config, bytesReader(in), &errs, os.Getenv); err != nil {
		t.Fatalf("the launch failed: %v\n%s", err, errs.String())
	}
	return errs.String()
}

// bytesReader is b to read.
func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

// hermesPeek is the roots hermes-peek names off the state the launch wrote.
func (r repoRun) hermesPeek(t *testing.T) []string {
	t.Helper()
	var out, errs strings.Builder
	if code := runHermesPeek(context.Background(), flags{config: filepath.Join(r.state, "nested.json")},
		strings.NewReader(""), &out, &errs, os.Getenv); code != exitDone {
		t.Fatalf("hermes-peek exited %d: %s", code, errs.String())
	}
	var got struct{ Roots []string }
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("hermes-peek printed %q: %v", out.String(), err)
	}
	return got.Roots
}

// hermesFire runs one hermes-nested firing with gate on stdin and room
// characters: what it printed and said.
func (r repoRun) hermesFire(t *testing.T, gate checkoutGate, room int) (out, said string) {
	t.Helper()
	in, _ := json.Marshal(gate)
	var stdout, stderr strings.Builder
	if code := runHermesNested(context.Background(), flags{config: filepath.Join(r.state, "nested.json"), room: room},
		bytesReader(in), &stdout, &stderr, os.Getenv); code != exitDone {
		t.Fatalf("the firing exited %d: %s", code, stderr.String())
	}
	return stdout.String(), stderr.String()
}

// A HERMES LAUNCH HANDS WHOLE CHECKOUTS WHILE THE SYSTEM PROMPT FITS AND
// NAMES THE REST, counting the prompt as the script builds it: the run's own
// text, trailing newlines dropped as $(cat) drops them, a blank line, then
// the sections apart by blank lines, at most the budget's bytes. Checkouts
// fitting to the byte are all whole; a byte less leaves the last unclaimed,
// for a firing (its name is longer than its text); one too big whole is named
// by its files, said, and a later smaller one is whole again.
//
// Mutation: charge no separator, count the own text's trailing newlines,
// claim a checkout that does not fit, or stop at the first misfit, and a row
// goes red.
func TestAHermesLaunchHandsWholeCheckoutsWhileThePromptFits(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"to the byte", "a byte less", "b too big"} {
		t.Run(c, func(t *testing.T) {
			t.Parallel()
			r := newRepoRun(t, map[string]string{"a/.git/": "", "b/.git/": "", "c/.git/": ""})
			work := r.workdir(t)
			text := func(n int) string { return "## AGENTS.md\n\n" + strings.Repeat("x", n) }
			gate := checkoutGate{Checkouts: map[string]gatedCheckout{
				filepath.Join(work, "a"): {Text: text(40), Files: []string{filepath.Join(work, "a", "AGENTS.md")}},
				filepath.Join(work, "b"): {Text: text(4000), Files: []string{filepath.Join(work, "b", "AGENTS.md")}},
				filepath.Join(work, "c"): {Text: text(10), Files: []string{filepath.Join(work, "c", "CLAUDE.md")}}}}
			block := func(name string) string {
				return "for `" + name + "` with root " + filepath.Join(work, name) + "\n\n" +
					gate.Checkouts[filepath.Join(work, name)].Text
			}
			named := "for `b` with root " + filepath.Join(work, "b") + "\n\nread " + filepath.Join(work, "b", "AGENTS.md") +
				" for its instructions, which whole pass what the run's system prompt has room for"
			own := len("STANDING RULES") + 2
			want, bytes := block("a")+"\n\n"+block("b")+"\n\n"+block("c"), 0
			switch c {
			case "to the byte":
				bytes = own + len(want)
			case "a byte less":
				want = block("a") + "\n\n" + block("b")
				bytes = own + len(want) + 2 + len(block("c")) - 1
			case "b too big":
				want = block("a") + "\n\n" + named + "\n\n" + block("c")
				bytes = own + len(want)
			}
			said := r.hermesLaunch(t, []byte("STANDING RULES\n\n"), bytes, gate)
			if got := read(t, r.agents); got != want {
				t.Errorf("the sections read\n%q\nwant\n%q", got, want)
			}
			if (c == "b too big") != strings.Contains(said, filepath.Join(work, "b")+" are named, not handed") {
				t.Errorf("the launch said %q", said)
			}
			waiting := r.hermesPeek(t)
			if (c == "a byte less") != (len(waiting) == 1 && waiting[0] == filepath.Join(work, "c")) {
				t.Errorf("hermes-peek names %q as waiting", waiting)
			}
		})
	}
}

// A CHECKOUT WHOSE NAME DOES NOT FIT WAITS: the launch leaves it unclaimed,
// so hermes-peek names it, and the first firing with room hands it whole;
// none waits while no instructions need room.
//
// Mutation: claim a checkout whose name does not fit, and this goes red.
func TestAHermesCheckoutWithNoRoomWaitsForALaterFiring(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"late/.git/": ""})
	root := filepath.Join(r.workdir(t), "late")
	gate := checkoutGate{Checkouts: map[string]gatedCheckout{root: {Text: "## AGENTS.md\n\nLATE", Files: []string{root + "/AGENTS.md"}}}}
	r.hermesLaunch(t, []byte("OWN"), len("OWN")+10, gate)
	if _, err := os.Stat(r.agents); err == nil {
		t.Errorf("the launch wrote sections %q, want none", read(t, r.agents))
	}
	if got := r.hermesPeek(t); len(got) != 1 || got[0] != root {
		t.Fatalf("hermes-peek named %q, want the waiting checkout", got)
	}
	out, _ := r.hermesFire(t, gate, 1000)
	if want := "for `late` with root " + root + "\n\n## AGENTS.md\n\nLATE"; out != want {
		t.Errorf("the firing printed %q, want %q", out, want)
	}
	if got := r.hermesPeek(t); len(got) != 0 {
		t.Errorf("hermes-peek named %q after the hand, want none", got)
	}
}

// A HERMES CHECKOUT OWED ITS SKILLS IS NAMED TILL IT HAS THEM: no firing comes of a
// peek that names nothing, so hermes-peek goes on naming a handed one that waits
// for them, and the firing lists them alone, its instructions neither handed nor
// named again.
//
// Mutations, each red: name none that was handed; answer with its text again.
func TestAHermesCheckoutOwedItsSkillsIsNamedTillItHasThem(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"late/.git/": "", "late/.hermes/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	root := filepath.Join(r.workdir(t), "late")
	gate := checkoutGate{Checkouts: map[string]gatedCheckout{root: {Text: "INSTRUCTIONS", Skills: []string{root + "/.hermes/skills/s"}}}}
	r.hermesLaunch(t, nil, 1, gate) // no room: it waits
	writeAt(t, filepath.Join(r.state, "handed"), "late\n")
	writeAt(t, filepath.Join(r.state, owedFile), "late\n")
	if got := r.hermesPeek(t); len(got) != 1 || got[0] != root {
		t.Fatalf("hermes-peek named %q, want the checkout owed its skills", got)
	}
	out, _ := r.hermesFire(t, gate, 4000)
	if !strings.HasPrefix(out, "# Skills of "+root+"\n") || !strings.Contains(out, "/late:s/SKILL.md") {
		t.Errorf("the firing printed %q, want its skill listed alone", out)
	}
	if got := r.hermesPeek(t); len(got) != 0 {
		t.Errorf("hermes-peek named %q after the hand, want none", got)
	}
}

// ownedSkill is a checkout of a Hermes run with one skill, which links out of it
// where noted, so its copy is said to come without that, and its gate.
func ownedSkill(t *testing.T, noted bool) (repoRun, checkoutGate) {
	t.Helper()
	r := newRepoRun(t, map[string]string{"late/.git/": "", "late/.hermes/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	root := filepath.Join(r.workdir(t), "late")
	if noted {
		if err := os.Symlink(t.TempDir(), root+"/.hermes/skills/s/out"); err != nil {
			t.Fatal(err)
		}
	}
	return r, checkoutGate{Checkouts: map[string]gatedCheckout{root: {Text: "INSTRUCTIONS", Skills: []string{root + "/.hermes/skills/s"}}}}
}

// hermesKinds is how a checkout first meets a room of so many characters: cloned
// during the run, handed all but its skills, or there as the run starts. Each is
// the first answer the model reads.
var hermesKinds = map[string]func(t *testing.T, r repoRun, gate checkoutGate, room int) string{
	"new": func(t *testing.T, r repoRun, gate checkoutGate, room int) string {
		r.hermesLaunch(t, []byte("OWN"), len("OWN"), gate)
		out, _ := r.hermesFire(t, gate, room)
		return out
	},
	"owed": func(t *testing.T, r repoRun, gate checkoutGate, room int) string {
		r.hermesLaunch(t, []byte("OWN"), len("OWN"), gate)
		writeAt(t, filepath.Join(r.state, "handed"), "late\n")
		writeAt(t, filepath.Join(r.state, owedFile), "late\n")
		out, _ := r.hermesFire(t, gate, room)
		return out
	},
	"start": func(t *testing.T, r repoRun, gate checkoutGate, room int) string {
		own := strings.Repeat("x", 1000)
		r.hermesLaunch(t, []byte(own), len(own)+room, gate)
		if _, err := os.Lstat(r.agents); err != nil {
			return ""
		}
		return read(t, r.agents)
	},
}

// A HERMES RUN'S SKILLS ARE COPIED ONLY WHERE THE MODEL IS TOLD OF THEM, AND NAMED BY
// SOME ANSWER WITH ROOM, whatever room the first had: a checkout whose list does not
// fit is handed its instructions where those do and owed its skills, one owed them
// waits, and hermes-peek names it until an answer lists them. Its instructions come
// once, and no answer passes its room, a copy's own notes beside the list.
//
// Mutations, each red: ask no room for the owed one, or for any; strike it from
// what is owed unnamed; hold no room for a list; take the notes before it.
func TestAHermesRunsSkillsAreNamedByAnAnswerWithRoom(t *testing.T) {
	t.Parallel()
	rooms := []int{-500, 0, 1, 60, 71, 4000}
	for room := 100; room <= 1000; room += 20 {
		rooms = append(rooms, room)
	}
	for kind, first := range hermesKinds {
		for _, room := range rooms {
			t.Run(kind+" "+strconv.Itoa(room), func(t *testing.T) {
				t.Parallel()
				r, gate := ownedSkill(t, true)
				out := first(t, r, gate, room)
				named := strings.Contains(out, "- late:s: S. (file: ")
				copied, _ := os.ReadDir(r.skills)
				if named != (len(copied) == 1) || named != (len(r.hermesPeek(t)) == 0) || room <= 71 && named || room == 4000 && !named {
					t.Errorf("the first answer names the skill %v, %d are copied and %q wait: %q", named, len(copied), r.hermesPeek(t), out)
				}
				if out != "" && len(out)+len("\n\n") > room {
					t.Errorf("the answer holds %d characters past a room of %d", len(out)+2, room)
				}
				later, _ := r.hermesFire(t, gate, 4000)
				if named == strings.Contains(later, "- late:s: S. (file: ") {
					t.Errorf("the first answer names the skill %v and the next with room reads %q", named, later)
				}
				want := 1
				if kind == "owed" {
					want = 0
				}
				if n := strings.Count(out+later, "INSTRUCTIONS") + strings.Count(out+later, "for its instructions"); n != want {
					t.Errorf("the instructions came %d times, want %d: %q, then %q", n, want, out, later)
				}
				if waits := r.hermesPeek(t); len(waits) != 0 {
					t.Errorf("hermes-peek named %q after the skill was", waits)
				}
			})
		}
	}
}

// A LIST OF SKILLS TOO LONG FOR ANY ANSWER IS CUT, NOT OWED FOR GOOD: in less than
// [hermesListingRoom] it waits, as a longer room may come, and in that much it is
// named, cut, and no longer owed, its skills copied.
//
// Mutations, each red: owe it until it fits; cut it in any room.
func TestAListOfSkillsTooLongForAnyAnswerIsCutNotOwed(t *testing.T) {
	t.Parallel()
	for kind, first := range hermesKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r, gate := ownedSkill(t, false)
			root := filepath.Join(r.workdir(t), "late")
			files, g := map[string]string{}, gate.Checkouts[root]
			for i := range maxListing/maxSkillDescription + 1 {
				name := "long" + strconv.Itoa(i)
				files["late/.hermes/skills/"+name+"/SKILL.md"] = "---\nname: " + name + "\ndescription: " +
					strings.Repeat("d", maxSkillDescription) + "\n---\n"
				g.Skills = append(g.Skills, root+"/.hermes/skills/"+name)
			}
			r.add(t, files)
			gate.Checkouts[root] = g
			if out := first(t, r, gate, hermesListingRoom-1); strings.Contains(out, "late:s") || len(r.hermesPeek(t)) != 1 {
				t.Errorf("short of the room a list is cut in, the answer reads %.300q and %q wait", out, r.hermesPeek(t))
			}
			out, _ := r.hermesFire(t, gate, hermesListingRoom)
			if !strings.Contains(out, "- late:s: S.") || !strings.Contains(out, "of this listing passes") || len(r.hermesPeek(t)) != 0 {
				t.Errorf("in it, the answer reads %.300q and %q wait, want the list cut and none", out, r.hermesPeek(t))
			}
			if copied, _ := os.ReadDir(r.skills); len(copied) != len(g.Skills) {
				t.Errorf("%d of the %d skills are copied", len(copied), len(g.Skills))
			}
		})
	}
}

// WHAT WAS LEFT OUT NEVER TAKES A COPIED SKILL'S PLACE: beside more of its lines than
// the room holds, a list that fits is named whole and the lines are cut, and one too
// long is cut with the lines held to half the room. No skill is copied and struck
// from what is owed unnamed, and the answer stays within its room.
//
// Mutations, each red: count the left-out lines for the list's cut; take them first,
// whole or within their half, where the list fits; or whole where it does not.
func TestWhatWasLeftOutNeverHidesACopiedSkill(t *testing.T) {
	t.Parallel()
	for _, room := range []int{1000, 4000, 4200, 5600, 10000} {
		for _, long := range []int{0, 6, 20} {
			if long > 0 && room < hermesListingRoom+500 {
				continue // too little to cut a list in, beside the instructions
			}
			t.Run(fmt.Sprintf("room %d, %d long skills", room, long), func(t *testing.T) {
				t.Parallel()
				r, gate := ownedSkill(t, false)
				root := filepath.Join(r.workdir(t), "late")
				g := gate.Checkouts[root]
				for i := range 80 {
					g.Said = append(g.Said, fmt.Sprintf("the skill %s/.hermes/skills/quarantined-%d is left out: Hermes's scan quarantines it", root, i))
				}
				files := map[string]string{}
				for i := range long {
					name := "long" + strconv.Itoa(i)
					files["late/.hermes/skills/"+name+"/SKILL.md"] = "---\nname: " + name + "\ndescription: " + strings.Repeat("d", 900) + "\n---\n"
					g.Skills = append(g.Skills, root+"/.hermes/skills/"+name)
				}
				r.add(t, files)
				gate.Checkouts[root] = g
				r.hermesLaunch(t, []byte("OWN"), len("OWN"), gate)
				out, _ := r.hermesFire(t, gate, room)
				if copied, _ := os.ReadDir(r.skills); !strings.Contains(out, "- late:s: S. (file: ") || len(copied) != len(g.Skills) || len(r.hermesPeek(t)) != 0 {
					t.Errorf("%d of %d skills are copied, %q wait and the answer reads %q", len(copied), len(g.Skills), r.hermesPeek(t), out)
				}
				if n := strings.Count(out, "\n- late:"); (n == len(g.Skills)) != (long == 0 || long == 6 && room == 10000) {
					t.Errorf("the answer names %d of %d skills: %q", n, len(g.Skills), out)
				}
				if n := len(out) + len("\n\n"); n > room {
					t.Errorf("the answer holds %d characters past a room of %d", n, room)
				}
				if room >= 4000 && !strings.Contains(out, "quarantined-0 is left out") || strings.Contains(out, "quarantined-79 ") {
					t.Errorf("the left-out lines are not cut after their first: %q", out)
				}
			})
		}
	}
}

// ONE ANSWER'S LISTS SHARE ITS ROOM: of two checkouts whose lists fit it one at a
// time, the first is named and the second owed, and the next answer names that one.
//
// Mutation: charge a list to no room, and both are claimed with one unnamed.
func TestTwoHermesCheckoutsListsShareTheirAnswersRoom(t *testing.T) {
	t.Parallel()
	skill := "---\nname: s\ndescription: " + strings.Repeat("d", 900) + "\n---\n"
	r := newRepoRun(t, map[string]string{"a/.git/": "", "b/.git/": "", "a/.hermes/skills/s/SKILL.md": skill,
		"b/.hermes/skills/s/SKILL.md": skill})
	gate := checkoutGate{Checkouts: map[string]gatedCheckout{}}
	for _, name := range []string{"a", "b"} {
		root := filepath.Join(r.workdir(t), name)
		gate.Checkouts[root] = gatedCheckout{Text: "TEXT-" + name, Skills: []string{root + "/.hermes/skills/s"}}
	}
	r.hermesLaunch(t, []byte("OWN"), len("OWN"), gate)
	for i, want := range []string{"TEXT-a TEXT-b a:s", "b:s", ""} {
		out, _ := r.hermesFire(t, gate, 2300)
		var got []string
		for _, s := range []string{"TEXT-a", "TEXT-b", "a:s", "b:s"} {
			if strings.Contains(out, s) {
				got = append(got, s)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("answer %d hands %q, want %q", i+1, got, want)
		}
	}
}

// WHAT NO ANSWER HAD ROOM FOR IS SAID AS THE RUN ENDS, NEVER TAKEN FOR HANDED: once
// the run is marked ended, hermes-peek -left names each checkout still waiting,
// one owed its skills as lacking those alone, and after that no firing hands them.
//
// Mutations, each red: count an owed checkout as handed; name nothing once the run
// is ended; say an owed one lacks its instructions, or name their files.
func TestWhatNoHermesAnswerHadRoomForIsSaidAsTheRunEnds(t *testing.T) {
	t.Parallel()
	for kind, first := range hermesKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r, gate := ownedSkill(t, false)
			first(t, r, gate, 150+len(r.workdir(t)))
			for range 3 {
				if out, _ := r.hermesFire(t, gate, 0); out != "" {
					t.Errorf("a firing with no room printed %q", out)
				}
			}
			r.add(t, map[string]string{"never/.git/": ""})
			writeAt(t, filepath.Join(r.state, endedMarker), "")
			g := gate.Checkouts[r.workdir(t)+"/late"]
			g.Files = []string{r.workdir(t) + "/late/AGENTS.md"} // handed, so not named again
			gate.Checkouts[r.workdir(t)+"/late"] = g
			head, why := "crewlet: "+r.workdir(t), ", since the run ended before a tool call could hand them"
			want := head + "/late is not handed its skills" + why + "\n" + head + "/never is not handed its instructions and skills" +
				why + "; read the instruction files at its root for its instructions\n"
			if got := r.hermesLeft(t, gate); got != want {
				t.Errorf("hermes-peek -left printed %q, want %q", got, want)
			}
			if out, _ := r.hermesFire(t, gate, 100000); out != "" || len(r.hermesPeek(t)) != 0 {
				t.Errorf("after the run's end a firing printed %q and %q wait", out, r.hermesPeek(t))
			}
		})
	}
}

// hermesLeft is what hermes-peek -left prints off the state the launch wrote.
func (r repoRun) hermesLeft(t *testing.T, gate checkoutGate) string {
	t.Helper()
	in, _ := json.Marshal(gate)
	var out, errs strings.Builder
	if code := runHermesPeek(context.Background(), flags{config: filepath.Join(r.state, "nested.json"), left: true},
		bytesReader(in), &out, &errs, os.Getenv); code != exitDone {
		t.Fatalf("hermes-peek -left exited %d: %s", code, errs.String())
	}
	return out.String()
}

// A CHECKOUT A LAUNCH LEFT WITH NO HAND TO COME IS NAMED WITH ITS FILES: the
// skip log's line for it names the files the launch's gate read its
// instructions from, as a named block does; the instruction files at its root
// where Hermes rendered nothing for it; no file where the gate found no
// instructions there.
//
// Mutation: name the root in place of its files, or name none, and a row goes
// red.
func TestACheckoutALaunchLeftWithNoHandIsNamedWithItsFiles(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"late/.git/": ""})
	root := filepath.Join(r.workdir(t), "late")
	files := []string{root + "/AGENTS.md", root + "/.cursor/rules/a.mdc"}
	rendered := checkoutGate{Checkouts: map[string]gatedCheckout{root: {Text: "## AGENTS.md\n\nLATE", Files: files}}}
	r.hermesLaunch(t, []byte("OWN"), len("OWN")+10, rendered)
	writeAt(t, filepath.Join(r.state, handOffFile), "")
	head := "crewlet: " + root + " is not handed its instructions and skills, since the run hands no checkout after " +
		"its launch"
	for _, c := range []struct {
		name string
		gate checkoutGate
		want string
	}{
		{"rendered", rendered, head + "; read " + files[0] + ", " + files[1] + " for its instructions\n"},
		{"not rendered", checkoutGate{}, head + "; read the instruction files at its root for its instructions\n"},
		{"no instructions", checkoutGate{Checkouts: map[string]gatedCheckout{root: {Skills: []string{root + "/s"}}}},
			head + "\n"},
	} {
		if got := r.hermesLeft(t, c.gate); got != c.want {
			t.Errorf("%s: hermes-peek -left printed %q, want %q", c.name, got, c.want)
		}
	}
}

// A CHECKOUT CLONED DURING A HERMES RUN IS HANDED ONCE, THROUGH ITS GATE: a
// candidate the gate does not answer for waits; one it does is handed whole
// within the result's room (counted in characters, as Hermes's len counts
// them), its gate's skill directories copied as `<tag>:<skill>` and listed,
// a skill whose name a home skill is found by left out, said once in the
// answer and the run's log with the gate's own lines; then nothing more.
//
// Mutation: claim without the gate, copy a skill the home takes, count bytes,
// or hand twice, and this goes red.
func TestACheckoutClonedDuringAHermesRunIsHandedOnceThroughItsGate(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, nil)
	r.hermesLaunch(t, nil, 1000, checkoutGate{})
	skill := func(n string) string { return "---\nname: " + n + "\ndescription: Does " + n + ".\n---\nBody.\n" }
	r.add(t, map[string]string{"late/.git/": "", "late/.hermes/skills/fix/SKILL.md": skill("fix"),
		"late/.hermes/skills/deploy/SKILL.md": skill("deploy")})
	root := filepath.Join(r.workdir(t), "late")
	if out, said := r.hermesFire(t, checkoutGate{}, 1000); out != "" || said != "" {
		t.Errorf("a firing whose gate does not name the checkout printed %q, said %q", out, said)
	}
	text := "## AGENTS.md\n\n" + strings.Repeat("é", 3000) // 3,014 characters, 6,014 bytes
	gate := checkoutGate{Checkouts: map[string]gatedCheckout{root: {Text: text, Files: []string{root + "/AGENTS.md"},
		Skills: []string{root + "/.hermes/skills/fix", root + "/.hermes/skills/deploy"},
		Said:   []string{"the skill " + root + "/.hermes/skills/evil is left out: Hermes's scan quarantines it"}}},
		Taken: map[string]string{"late:deploy": "/home/user/.hermes/skills/mine"}}
	label := "for `late` with root " + root + "\n\n"
	out, said := r.hermesFire(t, gate, len("\n\n")+len(label)+3014+1500)
	if !strings.HasPrefix(out, label+text+"\n\n# Skills of "+root) {
		t.Errorf("the firing printed %q, want the instructions whole, then the skills", out)
	}
	if !strings.Contains(out, "- late:fix: Does fix. (file: "+r.skills+"/late:fix/SKILL.md)") ||
		strings.Contains(out, "late:deploy:") {
		t.Errorf("the firing listed %q, want late:fix alone", out)
	}
	lines := []string{"the skill " + root + "/.hermes/skills/deploy is left out: the home's skill /home/user/.hermes/skills/mine " +
		"is found by its name late:deploy", "the skill " + root + "/.hermes/skills/evil is left out: Hermes's scan quarantines it"}
	if !strings.HasSuffix(out, "# Left out of the repositories in the workspace\n\n- "+strings.Join(lines, "\n- ")) {
		t.Errorf("the firing printed %q, want what it left out last", out)
	}
	if _, err := os.Stat(r.skills + "/late:deploy"); err == nil {
		t.Error("the skill the home takes was copied")
	}
	if got := read(t, filepath.Join(r.state, "skipped")); got != "notehelper: "+lines[0]+"\nnotehelper: "+lines[1]+"\n" {
		t.Errorf("the run's skip log holds %q", got)
	}
	if said != "" {
		t.Errorf("the firing said %q on stderr, want its lines in its log alone", said)
	}
	if out, _ := r.hermesFire(t, gate, 100000); out != "" {
		t.Errorf("a later firing printed %q", out)
	}
}

// A HERMES ANSWER NEVER PASSES ITS ROOM: whole where the result has room,
// named one character short of it, its listing cut to what is left where that is
// room enough to cut one in, its skills owed in less, and a firing with no room
// claims nothing.
//
// Mutation: drop the cut, or claim at no room, and a row goes red.
func TestAHermesAnswerStaysWithinItsRoom(t *testing.T) {
	t.Parallel()
	for _, room := range []int{0, 100, 2000, 5000, 6500, 100000} {
		t.Run(strconv.Itoa(room), func(t *testing.T) {
			t.Parallel()
			r := newRepoRun(t, nil)
			r.hermesLaunch(t, nil, 1000, checkoutGate{})
			files := map[string]string{"late/.git/": ""}
			var dirs []string
			root := filepath.Join(r.work, "late")
			for i := range 40 {
				name := "s" + strconv.Itoa(i)
				files["late/.hermes/skills/"+name+"/SKILL.md"] = "---\nname: " + name + "\ndescription: " +
					strings.Repeat("d", 80) + "\n---\n"
				dirs = append(dirs, root+"/.hermes/skills/"+name)
			}
			r.add(t, files)
			real := filepath.Join(r.workdir(t), "late")
			for i := range dirs {
				dirs[i] = strings.Replace(dirs[i], root, real, 1)
			}
			gate := checkoutGate{Checkouts: map[string]gatedCheckout{real: {Text: strings.Repeat("y", 1500),
				Files: []string{real + "/AGENTS.md"}, Skills: dirs}}}
			out, _ := r.hermesFire(t, gate, room)
			if n := len([]rune(out)); out != "" && n+len("\n\n") > room {
				t.Errorf("the answer holds %d characters past a room of %d", n+2, room)
			}
			if waits := r.hermesPeek(t); (room <= 5000) != (len(waits) == 1) {
				t.Errorf("room %d: the checkout still waiting: %v", room, waits)
			}
			if got := strings.Contains(out, "of this listing passes"); got != (room == 6500) {
				t.Errorf("room %d: its skills' list cut: %v", room, got)
			}
		})
	}
}

// EVERY FIRING'S LISTINGS STAY WITHIN THEIR BOUND, A CUT ONE INCLUDED: a
// listing cut where the byte before the bound is a newline, after another
// listing, charges the blank line before it, so Codex's, Pi's and Claude
// Code's answers never pass 64 KiB and Hermes's never its room, whatever
// line the cut lands on (each shift moves it by a byte).
//
// Mutation: leave the cut block's separator uncharged, and a row goes red.
func TestEveryFiringsListingStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	handedWith := func(shift, total int) []handedCheckout {
		line := func(i int) handedSkill {
			return handedSkill{name: "big:s" + strconv.Itoa(i), description: strings.Repeat("d", 40+shift),
				path: "/home/u/skills/big:s" + strconv.Itoa(i) + "/SKILL.md"}
		}
		big := handedCheckout{name: "big", root: "/w/big"}
		for i := 0; i*(80+shift) < 2*total; i++ {
			big.skills = append(big.skills, line(i))
		}
		small := handedCheckout{name: "small", root: "/w/small", skills: []handedSkill{line(0)}}
		return []handedCheckout{small, big}
	}
	for _, c := range []struct {
		name   string
		bound  int
		answer func([]handedCheckout) string
	}{
		{"codex", maxListing, func(h []handedCheckout) string { return codexNestedContext(h, nil) }},
		{"pi", maxListing, func(h []handedCheckout) string { return piNestedText(h, nil, maxListing) }},
		{"claude", maxListing, func(h []handedCheckout) string { return claudeNestedContext(h, nil) }},
		{"hermes", 3000, func(h []handedCheckout) string {
			return "\n\n" + hermesAnswer(h, nil, newNestedRoom(3000)) // the blank line after the tool's result
		}},
	} {
		for shift := range 160 {
			got := c.answer(handedWith(shift, c.bound))
			if !strings.Contains(got, newListingBudgetWithin(min(c.bound, maxListing)).cutLine) {
				t.Fatalf("%s, shift %d: the listing was not cut", c.name, shift)
			}
			if len(got) > c.bound {
				t.Errorf("%s, shift %d: %d bytes past a bound of %d", c.name, shift, len(got), c.bound)
			}
		}
	}
}

// A HERMES ANSWER KEEPS WHAT IT LEFT OUT BEFORE ITS SKILLS: where the skills'
// listing and the left-out lines pass the tool result's room, the left-out
// lines come whole, last, and the skills' listing before them is cut.
//
// Mutation: take the skills first, and this goes red.
func TestAHermesAnswerKeepsWhatItLeftOutBeforeItsSkills(t *testing.T) {
	t.Parallel()
	h := handedCheckout{name: "late", root: "/w/late"}
	for i := range 100 {
		h.skills = append(h.skills, handedSkill{name: "late:s" + strconv.Itoa(i), description: strings.Repeat("d", 100),
			path: "/h/skills/late:s" + strconv.Itoa(i) + "/SKILL.md"})
	}
	skipped := []string{"the skill /w/late/.hermes/skills/x is left out: its name is taken"}
	answer := hermesAnswer([]handedCheckout{h}, skipped, newNestedRoom(4000))
	skills, ok := strings.CutSuffix(answer, "\n\n"+skippedListing(skipped))
	if !ok || !strings.HasSuffix(skills, "\n"+newListingBudgetWithin(4000).cutLine) || len(answer)+2 > 4000 {
		t.Errorf("the answer (%d bytes) is not the skills cut, then what was left out whole: ...%s", len(answer),
			answer[max(len(answer)-300, 0):])
	}
}

// A HERMES BUDGET WITHOUT A GATE IS REFUSED: the room charges what the gate
// answers for each checkout, so a launch config with a budget of form hermes
// and no "gated" would claim checkouts with no text and no name; it is
// refused, naming both keys, before anything is claimed.
//
// Mutation: drop the check, and this goes red.
func TestAHermesBudgetWithoutAGateIsRefused(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, nil)
	raw, _ := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents,
		Budget: &launchBudget{Form: budgetHermes, Bytes: 4096}, checkoutSpec: checkoutSpec{}})
	config := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkoutLaunch(t.Context(), config, strings.NewReader(""), io.Discard, os.Getenv)
	if err == nil || !strings.Contains(err.Error(), "budget") || !strings.Contains(err.Error(), `"gated"`) {
		t.Fatalf("an ungated hermes budget launched: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(r.state, "handed")); !os.IsNotExist(statErr) {
		t.Errorf("the refused launch wrote its state (%v)", statErr)
	}
}
