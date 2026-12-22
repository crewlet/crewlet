// Package boxscripttest reads a POSIX shell script's numbers as a shell of 32-bit
// integers would meet them. mksh, a box image's /bin/sh as often as dash, wraps
// at 2³¹, so a size, a count or a clock reading compared as a number there can
// read as a small one: [Unheld] names each operand of a script's arithmetic and
// numeric tests that is neither a number the engine wrote under 2³¹, a length,
// nor a variable a test of its digits holds.
//
// A test's helper: every package that writes scripts for a box holds them to it
// in a test of its own, which also fails on a file of such scripts it does not
// read.
package boxscripttest

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
// meet them ([Unheld]).
type shellNumbers struct {
	script string
	// commands is script with double-quoted text blanked too, where a
	// function's name stands as a command only ([shellNumbers.positionalHeld]).
	commands string
	funcs    []shellFunc
	// sets, reads and calls are what the script says of a variable and of a
	// function, each read off it once: held asks again on every path that leads
	// to a name, and a script's paths grow far faster than its length.
	sets  map[string][]assignment
	reads map[string]bool
	calls map[string][]int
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
	n := &shellNumbers{script: shellText(script, false), commands: shellText(script, true),
		sets: map[string][]assignment{}, reads: map[string]bool{}, calls: map[string][]int{}}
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
	found, ok := n.sets[v]
	if ok {
		return found
	}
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
	n.sets[v] = found
	return found
}

// read reports whether a `read` of the script sets v: the command, never a
// message's word that opens with it ("read-only").
func (n *shellNumbers) read(v string) bool {
	is, ok := n.reads[v]
	if !ok {
		is = regexp.MustCompile(`\bread(?:\s[^;|&\n<]*)?\s` + v + `\b`).MatchString(n.script)
		n.reads[v] = is
	}
	return is
}

// callsOf is where the words of each call of the function name begin.
func (n *shellNumbers) callsOf(name string) []int {
	found, ok := n.calls[name]
	if ok {
		return found
	}
	call := regexp.MustCompile(`(?m)(?:^|[;&|({!]|\b(?:if|then|else|elif|do|while|until))[ \t]*` + name +
		`(?:[ \t;]|$)`)
	for _, loc := range call.FindAllStringIndex(n.commands, -1) {
		if strings.HasPrefix(n.commands[loc[0]:], "(") && strings.HasSuffix(n.commands[:loc[0]], "(") {
			continue // $((…)) is arithmetic, no command
		}
		found = append(found, loc[1])
	}
	n.calls[name] = found
	return found
}

// varHeld reports whether the variable v, read at at, is held: a test of its
// digits stands between the last value set before at and at, or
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
	if len(set) == 0 || n.read(v) {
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
	for _, words := range n.callsOf(f.name) {
		if args := wordsFrom(n.script, words); arg <= len(args) && !n.held(args[arg-1], words, seen) {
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

// Unheld is what script does that a shell of 32-bit integers would get wrong,
// one line each: arithmetic that multiplies, and each operand of its arithmetic
// and numeric tests that no test of its digits holds.
func Unheld(script string) []string {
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
