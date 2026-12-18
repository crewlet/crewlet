package executor

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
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

// skipDouble is where the double-quoted text of s that goes on at j ends.
func skipDouble(s string, j int) int {
	for j < len(s) {
		switch {
		case s[j] == '\\':
			j += 2
		case s[j] == '"':
			return j + 1
		case s[j] == '$' && j+1 < len(s) && (s[j+1] == '(' || s[j+1] == '{'):
			j = skipGroup(s, j+1)
		default:
			j++
		}
	}
	return len(s)
}

// skipGroup is where the group of s opening at j, a ( or a {, ends, its
// quotes and expansions read as a shell reads them.
func skipGroup(s string, j int) int {
	open, closing := s[j], byte(')')
	if open == '{' {
		closing = '}'
	}
	for depth := 0; j < len(s); {
		switch c := s[j]; {
		case c == '\\':
			j += 2
			continue
		case c == '\'':
			k := strings.IndexByte(s[j+1:], '\'')
			if k < 0 {
				return len(s)
			}
			j += k + 2
			continue
		case c == '"':
			j = skipDouble(s, j+1)
			continue
		case c == open:
			depth++
		case c == closing:
			if depth--; depth == 0 {
				return j + 1
			}
		}
		j++
	}
	return len(s)
}

// shellWord is the shell word of s opening at i, and where it ends: at the
// first blank or operator no quote or expansion holds.
func shellWord(s string, i int) (string, int) {
	j := i
	for j < len(s) {
		switch c := s[j]; {
		case strings.IndexByte(" \t\n;&|)<>", c) >= 0:
			return s[i:j], j
		case c == '\\':
			j += 2
		case c == '\'':
			k := strings.IndexByte(s[j+1:], '\'')
			if k < 0 {
				return s[i:], len(s)
			}
			j += k + 2
		case c == '"':
			j = skipDouble(s, j+1)
		case c == '$' && j+1 < len(s) && (s[j+1] == '(' || s[j+1] == '{'):
			j = skipGroup(s, j+1)
		default:
			j++
		}
	}
	return s[i:], len(s)
}

// wordsFrom is the words of s from i to the end of its command.
func wordsFrom(s string, i int) []string {
	var words []string
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		w, end := shellWord(s, i)
		if w == "" {
			return words
		}
		words, i = append(words, w), end
	}
	return words
}

// operandAt is an operand of a script's arithmetic or numeric test, and where
// it stands.
type operandAt struct {
	word string
	at   int
}

// numericOps are the operators of a numeric test.
var numericOps = map[string]bool{"-gt": true, "-ge": true, "-lt": true, "-le": true, "-eq": true, "-ne": true}

// numericTests is both operands of every numeric test of script, `[ a -gt b ]`.
func numericTests(s string) []operandAt {
	var found []operandAt
	for i := 0; ; {
		k := strings.Index(s[i:], "[ ")
		if k < 0 {
			return found
		}
		at := i + k
		i = at + 2
		if at > 0 && strings.IndexByte(" \t\n;&|({!", s[at-1]) < 0 {
			continue
		}
		words := wordsFrom(s, at+2)
		if end := slices.Index(words, "]"); end >= 0 {
			words = words[:end]
		}
		for n, w := range words {
			if numericOps[w] && n > 0 && n+1 < len(words) {
				found = append(found, operandAt{words[n-1], at}, operandAt{words[n+1], at})
			}
		}
	}
}

// arithOperands is every operand of the arithmetic expression e: each
// variable, parameter, expansion and number, as written.
func arithOperands(e string) []string {
	var ops []string
	for i := 0; i < len(e); {
		c := e[i]
		j := i + 1
		switch {
		case c == '$' && j < len(e) && (e[j] == '(' || e[j] == '{'):
			j = skipGroup(e, j)
		case c == '$':
			for j < len(e) && (isNameByte(e[j]) || j == i+1 && strings.IndexByte("?#$!", e[j]) >= 0) {
				j++
			}
		case c >= '0' && c <= '9':
			for j < len(e) && e[j] >= '0' && e[j] <= '9' {
				j++
			}
		case isNameByte(c):
			for j < len(e) && isNameByte(e[j]) {
				j++
			}
		default:
			i = j
			continue
		}
		ops, i = append(ops, e[i:j]), j
	}
	return ops
}

func isNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

var (
	// digitsOnly is a number the engine wrote; lengthOf a length, which no
	// value a box holds wraps.
	digitsOnly = regexp.MustCompile(`^-?[0-9]+$`)
	lengthOf   = regexp.MustCompile(`^\$\{#[A-Za-z_0-9]+\}$`)
	// varRef is a variable's value, its default or trim beside it; positional
	// a positional parameter's; bareName a variable arithmetic names.
	varRef     = regexp.MustCompile(`^\$(?:\{([A-Za-z_][A-Za-z0-9_]*)(?:[-=+?#%:][^}]*)?\}|([A-Za-z_][A-Za-z0-9_]*))$`)
	positional = regexp.MustCompile(`^\$(?:([0-9])|\{([0-9]+)\})$`)
	bareName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// shellFuncDef is a function a script defines; expansion a ${…}.
	shellFuncDef = regexp.MustCompile(`(?:^|[\s;&|({])([A-Za-z_][A-Za-z0-9_]*)\(\) \{`)
	expansion    = regexp.MustCompile(`\$\{[^}]*\}`)
)

// shellNumbers reads a script's numbers as a shell of 32-bit integers would
// meet them ([TestEveryBoxScriptHoldsItsNumbersInAShellOf32BitIntegers]).
type shellNumbers struct {
	script string
	// commands is script with double-quoted text blanked too, where a
	// function's name stands as a command only ([shellNumbers.positionalHeld]).
	commands string
	funcs    []shellFunc
}

// shellFunc is a function a script defines, and its body's span.
type shellFunc struct {
	name     string
	from, to int
}

// shellText is script with the text of each single-quoted word blanked, its
// quotes kept, so an awk or sed program in it reads as no shell; with
// doubled, each double-quoted word's text too, so a message reads as none.
func shellText(script string, doubled bool) string {
	b := []byte(script)
	double := false
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case c == '\\':
			if i++; double && doubled && i < len(b) {
				b[i-1], b[i] = ' ', ' '
			}
		case c == '"':
			double = !double
		case c == '\'' && !double:
			for i++; i < len(b) && b[i] != '\''; i++ {
				b[i] = ' '
			}
		case double && doubled && c != '\n':
			b[i] = ' '
		}
	}
	return string(b)
}

func newShellNumbers(script string) *shellNumbers {
	n := &shellNumbers{script: shellText(script, false), commands: shellText(script, true)}
	script = n.script
	for _, m := range shellFuncDef.FindAllStringSubmatchIndex(script, -1) {
		n.funcs = append(n.funcs, shellFunc{name: script[m[2]:m[3]], from: m[1] - 1,
			to: skipGroup(script, m[1]-1)})
	}
	return n
}

// held reports whether op, standing at at, is a number no shell of 32-bit
// integers wraps: one the engine wrote within 2³¹, a length, a variable a digit
// test holds or the engine's own arithmetic sets ([shellNumbers.varHeld]).
func (n *shellNumbers) held(op string, at int, seen map[string]bool) bool {
	op = strings.Trim(op, `"`)
	switch {
	case op == "" || lengthOf.MatchString(op):
		return true
	case digitsOnly.MatchString(op):
		v, err := strconv.ParseInt(op, 10, 64)
		return err == nil && v > -1<<31 && v < 1<<31
	case op == "$?" || op == "$#" || op == "$$" || op == "$!":
		return true
	case strings.HasPrefix(op, "$((") && strings.HasSuffix(op, "))"):
		for _, o := range arithOperands(op[3 : len(op)-2]) {
			if !n.held(o, at, seen) {
				return false
			}
		}
		return true
	}
	if m := positional.FindStringSubmatch(op); m != nil {
		return n.positionalHeld(m[1]+m[2], at, seen)
	}
	if m := varRef.FindStringSubmatch(op); m != nil {
		return n.varHeld(m[1]+m[2], at, seen)
	}
	return bareName.MatchString(op) && n.varHeld(op, at, seen)
}

// assignment is where a script sets a variable, and to what.
type assignment struct {
	word string
	at   int
}

// assignments is every value the script sets v to: by an assignment, or as
// a for loop's words.
func (n *shellNumbers) assignments(v string) []assignment {
	var found []assignment
	set := regexp.MustCompile(`(?:^|[\s;&|({!])` + v + `=`)
	for _, loc := range set.FindAllStringIndex(n.script, -1) {
		if strings.HasSuffix(n.script[:loc[0]+1], "-v ") {
			continue
		}
		word, _ := shellWord(n.script, loc[1])
		found = append(found, assignment{word: word, at: loc[1]})
	}
	loop := regexp.MustCompile(`\bfor ` + v + ` in `)
	for _, loc := range loop.FindAllStringIndex(n.script, -1) {
		for _, w := range wordsFrom(n.script, loc[1]) {
			found = append(found, assignment{word: w, at: loc[1]})
		}
	}
	return found
}

// varHeld reports whether the variable v, read at at, is held: a test of its
// digits stands between the last value set before at and at ([sizePast]), or
// every value the script sets it to is held, none read from a file or a
// command; a variable met again while its own values are read is held by
// those.
func (n *shellNumbers) varHeld(v string, at int, seen map[string]bool) bool {
	if seen[v] {
		return true
	}
	// FROM THE LAST VALUE SET BEFORE at that is no number the engine wrote,
	// nor the one at stands in: a digit test is what holds it there.
	set := n.assignments(v)
	from := 0
	for _, a := range set {
		if a.at <= at && !digitsOnly.MatchString(a.word) && a.word != "" && at >= a.at+len(a.word) {
			from = a.at
		}
	}
	if strings.Contains(n.script[from:at], "${#"+v+"}") {
		return true
	}
	if len(set) == 0 || regexp.MustCompile(`\bread\b[^;|&\n<]*\s`+v+`\b`).MatchString(n.script) {
		return false
	}
	seen = with(seen, v)
	for _, a := range set {
		if !n.held(a.word, a.at, seen) {
			return false
		}
	}
	return true
}

// positionalHeld reports whether the positional parameter p, read at at in a
// function, is held: a test of its digits stands before it, or every call of
// the function hands it a held word and nothing sets the parameters anew.
func (n *shellNumbers) positionalHeld(p string, at int, seen map[string]bool) bool {
	in := -1
	for i, f := range n.funcs {
		if f.from < at && at < f.to && (in < 0 || f.from > n.funcs[in].from) {
			in = i
		}
	}
	if in < 0 {
		return false
	}
	f := n.funcs[in]
	body := n.script[f.from:at]
	if set := strings.LastIndex(body, "set --"); set >= 0 {
		return strings.Contains(body[set:], "${#"+p+"}")
	}
	if strings.Contains(body, "${#"+p+"}") {
		return true
	}
	key := f.name + " $" + p
	if seen[key] {
		return true
	}
	seen = with(seen, key)
	arg, _ := strconv.Atoi(p)
	call := regexp.MustCompile(`(?m)(?:^|[;&|({!]|\b(?:if|then|else|elif|do|while|until))[ \t]*` + f.name +
		`(?:[ \t;]|$)`)
	for _, loc := range call.FindAllStringIndex(n.commands, -1) {
		if strings.HasPrefix(n.commands[loc[0]:], "(") && strings.HasSuffix(n.commands[:loc[0]], "(") {
			continue // $((…)) is arithmetic, no command
		}
		if args := wordsFrom(n.script, loc[1]); arg <= len(args) && !n.held(args[arg-1], loc[1], seen) {
			return false
		}
	}
	return true
}

// with is seen and key.
func with(seen map[string]bool, key string) map[string]bool {
	next := map[string]bool{key: true}
	maps.Copy(next, seen)
	return next
}

// numbersUnheld is what script does that a shell of 32-bit integers would
// get wrong ([TestEveryBoxScriptHoldsItsNumbersInAShellOf32BitIntegers]).
func numbersUnheld(script string) []string {
	n := newShellNumbers(script)
	said := map[string]bool{}
	var unheld []string
	say := func(s string) {
		if !said[s] {
			said[s] = true
			unheld = append(unheld, s)
		}
	}
	text := shellText(script, false)
	for _, a := range arithmeticIn(text) {
		if strings.Contains(expansion.ReplaceAllString(a.expr, ""), "*") {
			say("$((" + a.expr + ")) multiplies")
		}
		for _, o := range arithOperands(a.expr) {
			if !n.held(o, a.at, nil) {
				say("$((" + a.expr + ")) reads " + o + ", which no test of its digits holds")
			}
		}
	}
	for _, o := range numericTests(text) {
		if !n.held(o.word, o.at, nil) {
			say("compares " + o.word + ", which no test of its digits holds: " +
				script[o.at:min(len(script), o.at+80)])
		}
	}
	return unheld
}

// inShell is the script a command runs: the one `sh -c` or `sh -lc` is
// handed, quoted as the runner quotes it, else the command.
func inShell(cmd string) string {
	for _, prefix := range []string{"sh -c '", "sh -lc '"} {
		if quoted, ok := strings.CutPrefix(cmd, prefix); ok && strings.HasSuffix(quoted, "'") {
			return strings.ReplaceAll(strings.TrimSuffix(quoted, "'"), `'\''`, "'")
		}
	}
	return cmd
}

// EVERY BOX SCRIPT HOLDS ITS NUMBERS IN A SHELL OF 32-BIT INTEGERS: mksh wraps
// at 2³¹. Each operand of the arithmetic and numeric tests of every script a box
// runs (each harness's runs, packs and save among them) is a number the engine
// wrote under 2³¹, a length, a variable a test of its digits holds ([sizePast],
// [sizeBelow], [countHeld]) or the engine's own arithmetic sets, or the seconds
// since a clock reading ([sinceShell]): never a size, line count or line number
// off wc, grep or awk, a number off a file's name, nor the clock, which passes
// 2³¹ on 2038-01-19. No script multiplies; every file holding one is read here.
//
// Mutation: read a line count off wc -l, a line number off grep -n, a
// rotation's number off its name, a release's part or the clock in a deadline
// unheld again, and a script goes red.
func TestEveryBoxScriptHoldsItsNumbersInAShellOf32BitIntegers(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id, fresh = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b", "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	staged, dest := p.SessionPackStaging("t"), p.SessionPackHeld("t")
	scripts := map[string]string{"OpenCode's context": openCodeContext(p, openCodeTimes{}),
		"Copilot's attempts": copilotJournalAtLaunch() + copilotAttempts(p, "copilot"), "a read of a box's files": boxFilesCommand([]string{"a"}),
		"a chat's point":                   chatPointScript(p, chatPointRead{version: "qwen --version"}),
		"OpenCode's own capture":           openCodeCapture(p, openCodeTimes{}),
		"a harness memory listing's files": memoryListEach(), "a memory clear's listing": memoryNameEach(),
		"a listing of sub-agents' records": spawnedListCommand("/home/user/s/", []string{"'agent-a1.jsonl'"})}
	servers := map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", AlwaysLoaded: true}, "github": {Name: "github"}}
	// The release a saver that judges its record's saves on; the others read none.
	savedRelease := map[string]string{OpenCodeName: openCodeCountReleases[0], AntigravityCLIName: agySupported()}
	for _, h := range Registered() {
		req := sandbox.RunRequest{Brief: "x", Model: "m", MCPServers: servers, Limits: sandbox.Limits{MaxTurns: 3}}
		scripts[h.Name()+"'s fresh run"] = inShell(h.Command(req, h.Session(req), p, ""))
		req.Resume = id
		scripts[h.Name()+"'s continued run"] = inShell(h.Command(req, Session{ID: id, Continues: true, Fresh: fresh,
			Replaces: true}, p, ""))
		c, ok := h.(interface {
			carrier
			saver
		})
		if !ok {
			continue
		}
		save, err := c.PackSave(p, sessionRecord{id: id, release: savedRelease[h.Name()]}, staged, dest)
		if err != nil {
			t.Fatalf("%s: %v", h.Name(), err)
		}
		scripts[h.Name()+"'s pack"] = c.Pack(p, id, staged, dest, false)
		scripts[h.Name()+"'s pack beside a working harness"] = c.Pack(p, id, staged, dest, true)
		scripts[h.Name()+"'s save"] = save
	}
	for _, which := range slices.Sorted(maps.Keys(scripts)) {
		for _, unheld := range numbersUnheld(scripts[which]) {
			t.Errorf("%s %s", which, unheld)
		}
	}
	// The files whose scripts the case reads: a new one whose scripts read a
	// number joins them, its scripts above.
	read := map[string]bool{"boxread.go": true, "carry.go": true, "chatcarry.go": true, "chatpoint.go": true,
		"chattrim.go": true, "claudecode.go": true, "claudeguard.go": true, "codex.go": true, "codexcarry.go": true, "codexsubagents.go": true,
		"codexguard.go": true, "copilot.go": true, "copilotrepo.go": true, "end.go": true,
		"grok.go": true, "grokside.go": true, "harnesscarry.go": true, "hermes.go": true,
		"hermesrepo.go": true, "kimi.go": true,
		"kimicarry.go": true, "muse.go": true, "musetrim.go": true, "opencode.go": true, "opencodeended.go": true,
		"pi.go": true, "planshed.go": true, "qwenrecall.go": true, "qwenusage.go": true, "spawned.go": true, "threadscount.go": true, "trim.go": true,
		"trimwhole.go": true}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	numeric := regexp.MustCompile(`\$\(\(| -(gt|ge|lt|le|eq|ne) |\bwc -[cl]\b`)
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if numeric.Match(src) && !read[name] {
			t.Errorf("%s holds a script reading a number this case does not read", name)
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
	bound := trimAt().plain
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
