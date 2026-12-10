package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// arithmetic is a $(( … )) expression of a script, at the offset of its $((.
type arithmetic struct {
	at   int
	expr string
}

// arithmeticIn is every $(( … )) expression in script, its parentheses
// matched.
func arithmeticIn(script string) []arithmetic {
	var found []arithmetic
	for i := strings.Index(script, "$(("); i >= 0; {
		depth, j := 2, i+3
		for ; j < len(script) && depth > 0; j++ {
			switch script[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		found = append(found, arithmetic{at: i, expr: script[i+3 : max(i+3, j-2)]})
		next := strings.Index(script[j:], "$((")
		if next < 0 {
			break
		}
		i = j + next
	}
	return found
}

var (
	// offWc is a numeric test of a size straight off wc.
	offWc = regexp.MustCompile(`\[ "\$\([^"]*\bwc\b[^"]*\)" -(gt|ge|lt|le|eq|ne) `)
	// wcCount is a shell variable set to a byte count off wc.
	wcCount = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)=\$\([^)]*\bwc -c\b`)
	// bigNumber is a number of ten digits or more.
	bigNumber = regexp.MustCompile(`[0-9]{10,}`)
)

// sizesUnheld is what script does that a shell of 32-bit integers would get
// wrong of a size ([TestEveryBoxScriptHoldsItsSizesInAShellOf32BitIntegers]).
func sizesUnheld(script string) []string {
	var unheld []string
	exprs := arithmeticIn(script)
	for _, a := range exprs {
		if strings.Contains(a.expr, "*") || strings.Contains(a.expr, "$(") && strings.Contains(a.expr, "wc -c") {
			unheld = append(unheld, "$(("+a.expr+")) multiplies, or reads a size straight off wc")
		}
	}
	for _, cmp := range offWc.FindAllString(script, -1) {
		unheld = append(unheld, "compares a size straight off wc: "+cmp)
	}
	for _, n := range bigNumber.FindAllString(script, -1) {
		if v, err := strconv.ParseInt(n, 10, 64); err != nil || v >= 1<<31 {
			unheld = append(unheld, "is handed "+n+", past what 2³¹ holds")
		}
	}
	counts := map[string]bool{}
	for _, m := range wcCount.FindAllStringSubmatch(script, -1) {
		counts[m[1]] = true
	}
	for v := range counts {
		set := regexp.MustCompile(`(^|[^A-Za-z0-9_#{])` + v + `=`)
		named := regexp.MustCompile(`\b` + v + `\b`)
		guarded := func(at int) bool {
			from := 0
			for _, loc := range set.FindAllStringIndex(script[:at], -1) {
				from = loc[1]
			}
			return strings.Contains(script[from:at], "${#"+v+"}")
		}
		for _, a := range exprs {
			if named.MatchString(a.expr) && !guarded(a.at) {
				unheld = append(unheld, "$(("+a.expr+")) sums the count "+v+" off wc unheld to its digits")
			}
		}
		cmp := regexp.MustCompile(`"?\$\{?` + v + `\}?"? -(gt|ge|lt|le|eq|ne) | -(gt|ge|lt|le|eq|ne) "?\$\{?` + v + `\b`)
		for _, loc := range cmp.FindAllStringIndex(script, -1) {
			if !guarded(loc[0]) {
				unheld = append(unheld, "compares the count "+v+" off wc unheld to its digits: "+script[loc[0]:loc[1]])
			}
		}
	}
	return unheld
}

// EVERY BOX SCRIPT HOLDS ITS SIZES IN A SHELL OF 32-BIT INTEGERS: a box's sh
// may be mksh, whose integers wrap at 2³¹, so a size of 2 GiB or more compared
// or summed as it reads would wrap into one a bound holds. Every script that
// reads a size (each harness's packs, a run's, one on demand, one beside a
// working harness and a save, the run's measure of OpenCode's context,
// Copilot's relaunch, a read of a box's files and of a chat's point)
// multiplies nothing in its shell, sums and compares no count off wc but
// after a test of its digits ([sizePast], [sizeWithin], [sizeBelow]), and is
// handed no number of 2³¹ or more; and every file whose scripts read a size
// off wc has its scripts read here.
//
// Mutation: compare a size off wc in a test again, multiply the save's need
// in the shell, read OpenCode's context page as $((ctxsize)), or Copilot's
// attempt from $((so + 1)), and a script goes red.
func TestEveryBoxScriptHoldsItsSizesInAShellOf32BitIntegers(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b"
	staged, dest := p.SessionPackStaging("t"), p.SessionPackHeld("t")
	scripts := map[string]string{"OpenCode's context": openCodeContext(p, openCodeTimes{}),
		"Copilot's attempts": copilotAttempts(p, "copilot"), "a read of a box's files": boxFilesCommand([]string{"a"}),
		"a chat's point": chatPointScript(p, chatPointRead{context: true})}
	for name, c := range map[string]interface {
		carrier
		saver
	}{"Claude Code": ClaudeCode{}, "Codex": Codex{}, "Copilot": Copilot{},
		"Gemini CLI": GeminiCLI{}, "Grok": Grok{}, "Hermes": Hermes{}, "Kimi": Kimi{}, "Muse": Muse{},
		"OpenCode": OpenCode{}, "Pi": Pi{}, "Qwen Code": QwenCode{}} {
		save, err := c.PackSave(p, sessionRecord{id: id, release: openCodeCountReleases[0]}, staged, dest)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		scripts[name+"'s pack"] = c.Pack(p, id, staged, dest, false)
		scripts[name+"'s pack beside a working harness"] = c.Pack(p, id, staged, dest, true)
		scripts[name+"'s save"] = save
	}
	scripts["OpenCode's own capture"] = openCodeCapture(p, openCodeTimes{})
	for which, script := range scripts {
		for _, unheld := range sizesUnheld(script) {
			t.Errorf("%s %s", which, unheld)
		}
	}
	// The files whose scripts the case reads: a new one reading a size off wc
	// joins them, its scripts above.
	read := map[string]bool{"boxread.go": true, "chatpoint.go": true, "claudecode.go": true, "copilotrepo.go": true,
		"grok.go": true, "opencode.go": true, "trim.go": true, "trimwhole.go": true}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "wc -c") && !read[name] {
			t.Errorf("%s reads a size off wc in a script this case does not read", name)
		}
	}
}

// A SIZE OF ANY DIGITS IS HELD TO ITS BOUND: [sizePast], [sizeWithin] and
// [sizeBelow] read a count of more digits than the bound's as past it without
// comparing it, so a size past 2³¹ that mksh would wrap into the bound (2³² +
// 5), and one past a 64-bit shell's integers (10²⁰, which dash refuses to
// compare), are past; and a count that is empty or no number is neither.
//
// Mutation: compare the count without its digits first, and 10²⁰ reads as
// within the bound.
func TestASizeOfAnyDigitsIsHeldToItsBound(t *testing.T) {
	t.Parallel()
	bound := trimAt.plain
	b := strconv.FormatInt(bound, 10)
	for _, tc := range []struct {
		n            string
		past, within bool
	}{
		{"0", false, true}, {b, false, true}, {strconv.FormatInt(bound+1, 10), true, false},
		{"2147483649", true, false}, {"4294967301", true, false}, {"500000000000000000", true, false},
		{"100000000000000000000", true, false}, {"", false, false}, {"12a", false, false},
	} {
		script := `n=` + tc.n + `; if ` + sizePast("n", bound) + ` 2> /dev/null; then echo past; fi; if ` +
			sizeWithin("n", bound) + ` 2> /dev/null; then echo within; fi`
		out, errText, code := codexShell(t, t.TempDir(), script)
		var want []string
		if tc.past {
			want = append(want, "past")
		}
		if tc.within {
			want = append(want, "within")
		}
		if got := strings.Fields(out); code != 0 || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%q held to %d: the box says %q (%d, %s), want %q", tc.n, bound, got, code, errText, want)
		}
	}
	for _, tc := range []struct {
		a, b  string
		below bool
	}{
		{"5", "7", true}, {"7", "5", false}, {"7", "7", false}, {b, "4294967301", true},
		{"4294967301", b, false}, {"100000000000000000000", "5", false}, {"5", "100000000000000000000", true},
		{"4294967301", "4294967302", false}, {"", "5", false}, {"5", "", false},
	} {
		script := `a=` + tc.a + ` c=` + tc.b + `; if ` + sizeBelow("a", "c") + ` 2> /dev/null; then echo below; fi`
		out, errText, code := codexShell(t, t.TempDir(), script)
		if got := strings.TrimSpace(out) == "below"; code != 0 || got != tc.below {
			t.Errorf("%q below %q: the box says %q (%d, %s), want %v", tc.a, tc.b, out, code, errText, tc.below)
		}
	}
}

// A PACK BESIDE A WORKING HARNESS SUMS NO SIZE PAST ITS BOUND: each file's
// size is added only where it has no more digits than the scrub's bound and
// the sum is still within it ([claudeHeldTar]), so a size a 64-bit shell's sum
// would wrap under the bound (2⁶³ − 1 after a byte) is refused as past it, as
// one that brings the sum to the bound is not.
//
// Mutation: add each size unguarded, and the wrapped sum is packed.
func TestAPackBesideAWorkingHarnessSumsNoSizePastItsBound(t *testing.T) {
	t.Parallel()
	wc, err := exec.LookPath("wc")
	if err != nil {
		t.Fatalf("the case runs the box's wc: %v", err)
	}
	for _, tc := range []struct {
		size string
		past bool
	}{
		{"9223372036854775807", true},
		{strconv.FormatInt(heldPlainMax-1, 10), false},
	} {
		dir := t.TempDir()
		cfg, staged, bin := filepath.Join(dir, "cfg"), filepath.Join(dir, "staged"), filepath.Join(dir, "bin")
		for _, d := range []string{cfg, staged, bin} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range []string{"a.jsonl", "b.jsonl"} {
			if err := os.WriteFile(filepath.Join(cfg, f), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The box's wc, as find runs it on the files: a byte for the first it
		// lists, then tc.size.
		fake := "#!/bin/sh\nif [ \"$1\" = -c ] && [ $# -gt 1 ]; then shift; n=1; for f; do echo \"$n $f\"; " +
			"n=" + tc.size + "; done; exit 0; fi\nexec " + wc + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "wc"), []byte(fake), 0o755); err != nil { //nolint:gosec // the box's stand-in
			t.Fatal(err)
		}
		script := `PATH=` + bin + `:$PATH; export PATH; set -- a.jsonl b.jsonl; ` + claudeHeldTar(cfg, staged)
		_, errText, _ := codexShell(t, dir, script)
		said, _ := os.ReadFile(filepath.Join(staged, "error"))
		refused := strings.Contains(string(said), "a kept session's scrub reads, so it would be refused once packed")
		if refused != tc.past {
			t.Errorf("a byte, then %s bytes: refused as past the bound %v, want %v (%q, %s)", tc.size, refused,
				tc.past, said, errText)
		}
	}
}
