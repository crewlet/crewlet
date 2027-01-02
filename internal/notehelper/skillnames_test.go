package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nestedAnswer is an adapter's answer to a firing as text its model reads, and what its
// bound holds of it.
type nestedAnswer func(t *testing.T, handed []handedCheckout, skipped []string) (answer string, used, bound int)

// nestedAnswers is every nested adapter's answer ([oneShots]), nil for one that copies no
// skill.
var nestedAnswers = map[string]nestedAnswer{
	"agy-nested":      nil, // a clone's skills are read from it, a root of the next start
	"claude-nested":   listedWithin(maxListing, claudeNestedContext),
	"codex-nested":    listedWithin(maxListing, codexNestedContext),
	"copilot-nested":  listedWithin(maxListing, copilotNestedListing),
	"kimi-nested":     listedWithin(maxListing, kimiNestedText),
	"opencode-nested": listedWithin(maxListing, openCodeNestedText),
	"qwen-nested":     listedWithin(maxListing, qwenNestedContext),
	"grok-nested": func(_ *testing.T, handed []handedCheckout, skipped []string) (string, int, int) {
		answer := grokNestedContext(handed, skipped)
		return answer, units(answer), grokNestedChars
	},
	"hermes-nested": func(_ *testing.T, handed []handedCheckout, skipped []string) (string, int, int) {
		const left = 22_000
		room := newNestedRoom(left)
		for _, h := range handed {
			room.take(h, &skips{stderr: os.Stderr})
		}
		answer := hermesAnswer(handed, skipped, room)
		return answer, units(answer) + len("\n\n"), left
	},
	"muse-nested": func(t *testing.T, handed []handedCheckout, skipped []string) (string, int, int) {
		answer, _ := museNestedAnswer(handed, skipped)
		return museContext(t, answer), len(answer), museAnswerBytes
	},
}

// listedWithin is an answer whose listings alone bound holds.
func listedWithin(bound int, answer func([]handedCheckout, []string) string) nestedAnswer {
	return func(_ *testing.T, handed []handedCheckout, skipped []string) (string, int, int) {
		files := slices.Clone(handed)
		for i := range files {
			files[i].skills = nil
		}
		got := answer(handed, skipped)
		return got, len(got) - len(answer(files, nil)), bound
	}
}

// A COPIED SKILL IS NAMED WHATEVER WAS LEFT OUT, by every harness's answer: beside 500
// lines on what was left out, more than any answer holds, and an instruction file of any
// length, the skill is named whole, the first line, an instruction file's, is kept, the
// rest is cut, and the answer stays within its bound. An adapter with no row fails.
//
// Mutations, each red: take the left-out lines first; hand a file whole in the skills'
// room; leave an adapter out of the table.
func TestEveryAnswerNamesACopiedSkillWhateverWasLeftOut(t *testing.T) {
	t.Parallel()
	for name := range oneShots {
		if _, listed := nestedAnswers[name]; strings.HasSuffix(name, "-nested") && !listed {
			t.Errorf("%s has no row: nothing holds its answer to naming the skills it copies", name)
		}
	}
	const root, last = "/home/user/workspace/app", "some-other-skill-499 "
	skill := handedSkill{name: "app:release", description: "Cut a release.", path: "/home/user/.x/skills/app:release/SKILL.md"}
	skipped := []string{"the instruction file " + root + "/OTHER.md is left out"}
	for i := range 500 {
		skipped = append(skipped, fmt.Sprintf("the skill %s/.agents/skills/some-other-skill-%d is left out: "+
			"its name is taken by one of the skills of the home, which the run keeps", root, i))
	}
	for name, answer := range nestedAnswers {
		if answer == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for size := 100; size <= 17_000; size += 100 {
				text := strings.Repeat("x", size)
				handed := []handedCheckout{{name: "app", root: root, text: text, skills: []handedSkill{skill},
					parts: []instructionPart{{path: root + "/AGENTS.md", text: text}}}}
				for _, lines := range [][]string{nil, skipped[:2], skipped[:11], skipped[:41], skipped} {
					got, used, bound := answer(t, handed, lines)
					end := got[max(len(got)-300, 0):]
					switch {
					case !strings.Contains(got, "\n- app:release: Cut a release. (file: "+skill.path+")"):
						t.Fatalf("a file of %d and %d lines hide the skill: ...%s", size, len(lines), end)
					case len(lines) > 0 && !strings.Contains(got, "\n- "+lines[0]):
						t.Fatalf("a file of %d and %d lines hide the first line: ...%s", size, len(lines), end)
					case len(lines) == len(skipped) && strings.Contains(got, last):
						t.Fatalf("the premise: an answer of %d holds every line", used)
					case used > bound:
						t.Fatalf("a file of %d and %d lines take %d of a bound of %d", size, len(lines), used, bound)
					}
				}
			}
		})
	}
}

// NEITHER LISTING HIDES THE OTHER WHERE BOTH ARE TOO LONG: beside a list of skills that
// passes every answer, the left-out lines hold at most half, so each is named from its
// first on, and the answer stays within its bound.
//
// Mutation: take the left-out lines whole beside such a list.
func TestAnAnswerOfTwoLongListingsNamesOfBoth(t *testing.T) {
	t.Parallel()
	h := handedCheckout{name: "app", root: "/w/app"}
	var skipped []string
	for i := range 700 {
		h.skills = append(h.skills, handedSkill{name: fmt.Sprintf("app:s%d", i), description: strings.Repeat("d", 100), path: "/h/s/SKILL.md"})
		skipped = append(skipped, fmt.Sprintf("the skill /w/app/.agents/skills/other-%d is left out: %s", i, strings.Repeat("w", 100)))
	}
	for name, answer := range nestedAnswers {
		if answer == nil {
			continue
		}
		got, used, bound := answer(t, []handedCheckout{h}, skipped)
		if !strings.Contains(got, "\n- app:s0: ") || !strings.Contains(got, "/other-0 is left out") || used > bound {
			t.Errorf("%s: %d of a bound of %d, the first skill named %v, the first line %v", name, used, bound,
				strings.Contains(got, "\n- app:s0: "), strings.Contains(got, "/other-0 is left out"))
		}
	}
}

// SKILLS AN ANSWER CANNOT NAME BESIDE THE REST WAIT FOR ONE THAT CAN: of two clones whose
// lists fit an answer one at a time, one firing names the one whole and the next the
// other, all of them copied in the end; a list longer than any answer is cut, saying so,
// in an answer that names nothing else, and never waits for good.
//
// Mutations, each red: list what does not fit beside the rest; charge a list to no
// room; owe one too long for any answer again.
func TestSkillsAnAnswerCannotNameWaitForTheNext(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		bound int
		start func(t *testing.T, r repoRun)
		fire  func(t *testing.T, r repoRun) string
	}{
		"codex": {maxListing, func(t *testing.T, r repoRun) { r.launch(t, nil) }, func(t *testing.T, r repoRun) string { return r.fire(t) }},
		"opencode": {maxListing, func(t *testing.T, r repoRun) { r.openCodeLaunch(t) },
			func(t *testing.T, r repoRun) string { out, _ := r.openCodeFire(t); return out }},
		"grok": {grokNestedChars, func(t *testing.T, r repoRun) { r.grokLaunch(t) },
			func(t *testing.T, r repoRun) string { return r.grokFire(t, grokMainCall) }},
		"muse": {museAnswerBytes, func(t *testing.T, r repoRun) { r.museLaunch(t, "") },
			func(t *testing.T, r repoRun) string { return museContext(t, r.museFire(t, "s", "s")) }},
	} {
		for tenths, long := range map[int]bool{6: false, 13: true} {
			t.Run(fmt.Sprintf("%s, lists of %d tenths of an answer", name, tenths), func(t *testing.T) {
				t.Parallel()
				r := newRepoRun(t, nil)
				c.start(t, r)
				each := c.bound * tenths / 10 / 700
				files := map[string]string{}
				for _, clone := range []string{"a", "b"} {
					files[clone+"/.git/"], files[clone+"/AGENTS.md"] = "", "OF "+clone+"\n"
					for i := range each {
						files[fmt.Sprintf("%s/.agents/skills/s%03d/SKILL.md", clone, i)] =
							fmt.Sprintf("---\nname: s%03d\ndescription: %s\n---\n", i, strings.Repeat("d", 600))
					}
				}
				r.add(t, files)
				var answers []string
				for out := c.fire(t, r); out != "" && len(answers) < 5; out = c.fire(t, r) {
					answers = append(answers, out)
				}
				if len(answers) < 2 || len(answers) > 3 || !strings.Contains(answers[0], "OF a") || !strings.Contains(answers[0], "OF b") {
					t.Fatalf("%d answers, the first %.300q; want both clones' instructions in it, and the lists over two or three",
						len(answers), answers)
				}
				for _, clone := range []string{"a", "b"} {
					var in []int // the answers that name its skills
					for i, answer := range answers {
						n := strings.Count(answer, "(file: "+filepath.Join(r.skills, clone+":s"))
						if n == 0 {
							continue
						}
						in = append(in, i)
						if cut := strings.Contains(answer, "(The rest of this listing passes"); cut != long || !long && n != each {
							t.Errorf("answer %d names %d of %d skills of %s, cut %v", i, n, each, clone, cut)
						}
					}
					if len(in) != 1 {
						t.Errorf("the skills of %s are named in the answers %v, want one", clone, in)
					}
					if copied, _ := filepath.Glob(filepath.Join(r.skills, clone+":s*")); len(copied) != each {
						t.Errorf("%d of %d skills of %s are copied in the end", len(copied), each, clone)
					}
				}
			})
		}
	}
}

// SKILLS THAT WAIT ARE NOT COPIED YET: of two clones whose lists fit an answer one at
// a time, no skill of the one that the first answer leaves waiting lies in the home.
//
// Mutation: copy the skills of a clone whose list waits.
func TestSkillsThatWaitAreNotCopiedYet(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, nil)
	r.openCodeLaunch(t)
	files := map[string]string{}
	for _, clone := range []string{"a", "b"} {
		files[clone+"/.git/"] = ""
		for i := range maxListing * 6 / 10 / 700 {
			files[fmt.Sprintf("%s/.agents/skills/s%03d/SKILL.md", clone, i)] =
				fmt.Sprintf("---\nname: s%03d\ndescription: %s\n---\n", i, strings.Repeat("d", 600))
		}
	}
	r.add(t, files)
	named := func(out, clone string) bool { return strings.Contains(out, "\n- "+clone+":s000: ddd") }
	first, _ := r.openCodeFire(t)
	if !named(first, "a") || named(first, "b") {
		t.Fatalf("the first answer names a's skills %v and b's %v, want a's alone", named(first, "a"), named(first, "b"))
	}
	if copied, _ := filepath.Glob(filepath.Join(r.skills, "b:s*")); len(copied) != 0 {
		t.Errorf("%d skills of b are copied and nothing named them", len(copied))
	}
	if second, _ := r.openCodeFire(t); !named(second, "b") {
		t.Errorf("the next answer does not name the skills that waited: %.300q", second)
	}
	if out, _ := r.openCodeFire(t); out != "" {
		t.Errorf("a later firing answers %.200q", out)
	}
}

// A MUSE LISTING ALONE FILLS THE CEILING TO THE BYTE, no gap charged before it: one whose
// answer is 16,384 bytes is whole, and one a byte longer is cut.
//
// Mutation: charge the first block a gap before it.
func TestAMuseListingAloneFillsMusesCeilingToTheByte(t *testing.T) {
	t.Parallel()
	answer := func(n int) string {
		out, _ := museNestedAnswer([]handedCheckout{{name: "x", root: "/r",
			skills: []handedSkill{{name: "x:s", description: strings.Repeat("d", n), path: "/s"}}}}, nil)
		return out
	}
	n := museAnswerBytes - len(answer(1)) + 1
	if whole := answer(n); len(whole) != museAnswerBytes || strings.Contains(whole, museNestedListingCut) {
		t.Errorf("a listing of the ceiling is %d bytes: ...%s", len(whole), whole[max(len(whole)-200, 0):])
	}
	if cut := answer(n + 1); !strings.Contains(cut, museNestedListingCut) || len(cut) > museAnswerBytes {
		t.Errorf("a listing a byte past the ceiling is %d bytes: ...%s", len(cut), cut[max(len(cut)-200, 0):])
	}
}
