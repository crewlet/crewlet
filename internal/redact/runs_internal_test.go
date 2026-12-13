package redact

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"math"
	"math/bits"
	"math/rand/v2"
	"strings"
	"testing"
)

// runKey is a key a rule with a value reads, as a text writes it, and the
// marker its rule writes for the value.
type runKey struct{ text, marker string }

// runKeys is every spelling of every key a rule with a value reads ([rules]):
// each password key in three cases, and each AWS secret's after its prefix. A
// rule with a value that is neither fails the test that asks, so a new one is
// spelled here.
func runKeys(t testing.TB) []runKey {
	t.Helper()
	var keys []runKey
	aws := 0
	for _, r := range rules() {
		switch {
		case r.value == nil:
		case r.read:
			for _, w := range r.keyed.words {
				for _, s := range []string{w, strings.ToUpper(w[:1]) + w[1:], strings.ToUpper(w)} {
					keys = append(keys, runKey{s, r.with})
				}
			}
		default:
			if aws >= len(awsSecretKeys) || r.pattern.String() != awsSecret(awsSecretKeys[aws].key, awsSecretKeys[aws].what).pattern.String() {
				t.Fatalf("a rule with a value, %s, is no password's and no AWS secret's: spell its keys here", r.pattern)
			}
			for _, s := range keySpellings(awsSecretKeys[aws].key) {
				prefix := "aws_s"
				if s[0] >= 'A' && s[0] <= 'Z' {
					prefix = "AWS_S"
				}
				keys = append(keys, runKey{prefix + s, r.with})
			}
			aws++
		}
	}
	return keys
}

// logGutter is what a log writes before each of its lines: the key's line's
// and a body line's for the line's number.
type logGutter struct {
	name      string
	key, body func(n int) string
}

func sameGutter(name string, g func(n int) string) logGutter { return logGutter{name, g, g} }

// padded is a gutter a log writes on a message's first line alone, the
// message's later lines padded to its width, as journald's short output does.
func padded(name, stamp string) logGutter {
	return logGutter{name, func(int) string { return stamp }, func(int) string { return strings.Repeat(" ", len(stamp)) }}
}

// runGutters are the gutters a value written over several lines is read
// under.
var runGutters = []logGutter{
	sameGutter("none", func(int) string { return "" }),
	sameGutter("a line number and a tab", func(n int) string { return fmt.Sprintf("%6d\t", n) }),
	sameGutter("a line number and an arrow", func(n int) string { return fmt.Sprintf("%6d→", n) }),
	sameGutter("a quote", func(int) string { return "> " }),
	sameGutter("a timestamp", func(n int) string {
		if n%3 == 0 {
			return fmt.Sprintf("2026-11-21T10:%02d:%02dZ ", n/60%60, n%60)
		}
		return fmt.Sprintf("2026-11-21T10:%02d:%02d.%dZ ", n/60%60, n%60, n%7+1)
	}),
	sameGutter("a diff's line", func(int) string { return "+" }),
	sameGutter("grep's match", func(n int) string { return fmt.Sprintf("conf/app.yml:%d:", n) }),
	sameGutter("grep's context", func(n int) string { return fmt.Sprintf("conf/app.yml-%d-", n) }),
	{"grep's match over its context", func(n int) string { return fmt.Sprintf("conf/app.yml:%d:", n) },
		func(n int) string { return fmt.Sprintf("conf/app.yml-%d-", n) }},
	sameGutter("a container's name", func(int) string { return "web-1  | " }),
	padded("journald's short output", "Dec 11 10:00:01 host app[4242]: "),
	padded("journald's verbose output", "    MESSAGE="),
}

// runShape is how a key's line opens a value written over several lines: what
// follows the key's `:`, and whether its lines are a sequence's items.
type runShape struct {
	name, header string
	seq          bool
}

var runShapes = []runShape{
	{"a literal block", " |", false},
	{"a folded block", " >", false},
	{"a stripped block", " |-", false},
	{"a kept block, indented", " >+2", false},
	{"an indented block, kept", " |2+", false},
	{"a tagged block", " !!str |", false},
	{"an anchored block", " &a >", false},
	{"a tagged and anchored block", " !x &a |-", false},
	{"an anchored and tagged block", " &a !!binary |", false},
	{"a block and a comment", " | # rotated", false},
	{"a plain value", "", false},
	{"a plain value and a comment", "  # rotated", false},
	{"a sequence", "", true},
}

// runBody is line i of a value: forty bytes, which an AWS secret's key
// takes whatever they hold ([awsSecretWhole]).
func runBody(i int) string {
	return "Xk9Q2vL8wR4tY7uIXk9Q2vL8wR4tY7uIXk9Q2vL" + string(rune('a'+i))
}

// runLines is how many lines each value in the table runs to: from line 95 or
// 995, the line numbers gain a digit inside it.
const runLines = 7

// runCase is a text holding a value written over several lines under g, its
// key at line at, and what [Secrets] writes for it: each line's content its
// marker, the rest as written. between is what is written between the key's
// line and the value's first, a line at a time.
func runCase(g logGutter, at int, k runKey, sh runShape, between []string) (text, want string) {
	var t, w strings.Builder
	line := func(s, r string) {
		t.WriteString(s + "\n")
		w.WriteString(r + "\n")
	}
	for n := 1; n < at; n++ {
		line(g.key(n)+"starting job", g.key(n)+"starting job")
	}
	key := g.key(at) + k.text + ":" + sh.header
	line(key, key)
	n := at + 1
	for _, b := range between {
		line(g.body(n)+b, g.body(n)+b)
		n++
	}
	indent := "  "
	if sh.seq {
		indent = "  - "
	}
	for i := range runLines {
		line(g.body(n)+indent+runBody(i), g.body(n)+indent+k.marker)
		n++
	}
	line(g.key(n)+"user: bob", g.key(n)+"user: bob")
	line(g.key(n+1)+"done", g.key(n+1)+"done")
	return t.String(), w.String()
}

// jsonQuoted is s written in a JSON string, a logger's line.
func jsonQuoted(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `{"log":"` + r.Replace(s) + `"}` + "\n"
}

// runLevels are the ways a text is written: as it is, and logged in a JSON
// string once and twice, its line breaks escaped.
var runLevels = []struct {
	name  string
	write func(string) string
}{
	{"as written", func(s string) string { return s }},
	{"logged once", jsonQuoted},
	{"logged twice", func(s string) string { return jsonQuoted(jsonQuoted(s)) }},
}

// A RUN'S LINES ARE WRITTEN BY THE RUN ALONE: a reading of the key's string
// from its quote or its line's start that overlaps the run, or lies between
// the key and it, widens it by no gutter, bullet or byte ([readValuePlain]),
// and a quoted word in the gutter is no string's opening ([stringOpening]):
// written as it is and logged once and twice, whole, by a stream, by what
// Settled settles and by a second pass alike.
//
// Mutation: let such a reading widen the run or join it as a second range,
// read a run a pass wrote as no run, or open a string at any escaped quote,
// and a row hides a gutter or a bullet, shows a value, or changes twice.
func TestARunsLinesAreWrittenByTheRunAlone(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 13))
	m := passwordMarker
	for _, c := range []struct{ name, text, want string }{
		{"a sequence's first item", "password:\n  - abc1\n  - def2\n", "password:\n  - " + m + "\n  - " + m + "\n"},
		{
			"under a timestamp", "12:00:01 password:\n12:00:01   abc1\n12:00:01   def2\n12:00:01 ",
			"12:00:01 password:\n12:00:01   " + m + "\n12:00:01   " + m + "\n12:00:01 ",
		},
		{
			"before a line of the gutter alone", "12:00:01 password:\n12:00:01     abc1\n12:00:01 ",
			"12:00:01 password:\n12:00:01     " + m + "\n12:00:01 ",
		},
		{"under a quoted word", "\"hi\" password:\n\"hi\"   abc1\n", "\"hi\" password:\n\"hi\"   " + m + "\n"},
	} {
		for _, lv := range runLevels {
			text, want := lv.write(c.text), lv.write(c.want)
			name := lv.name + ", " + c.name
			if got := Secrets(text); got != want {
				t.Errorf("%s: %s", name, parted(got, want))
				continue
			}
			if again := Secrets(want); again != want {
				t.Errorf("%s: a second pass changed %q to %q", name, want, again)
			}
			streamAgrees(t, r, name, text, want, false)
			settlesWhole(t, name, text, want)
		}
	}
}

// settlesWhole reports, by t, where what Settled settles of text, cut after
// each of its lines, redacts to other than the start of want, the whole
// text's redaction, or the rest to other than its end.
func settlesWhole(t *testing.T, name, text, want string) {
	t.Helper()
	for c := 0; c < len(text); {
		if j := strings.IndexByte(text[c:], '\n'); j >= 0 {
			c += j + 1
		} else {
			c = len(text)
		}
		s := SettledByBoth(t, text[:c])
		if head := Secrets(text[:s]); !strings.HasPrefix(want, head) || head+Secrets(text[s:]) != want {
			t.Errorf("%s: settled %d of %d writes %q, then %q", name, s, c, head, Secrets(text[s:]))
			return
		}
	}
}

// streamAgrees reports, by t, where a [Stream] fed text in each of the ways a
// text arrives writes other than want: in pieces of 1, 3 and 7 bytes where
// every is set, at random cuts, and whole.
func streamAgrees(t *testing.T, r *rand.Rand, name, text, want string, every bool) {
	t.Helper()
	plans := [][]int{nil}
	if every {
		for _, n := range []int{1, 3, 7} {
			var cuts []int
			for c := n; c < len(text); c += n {
				cuts = append(cuts, c)
			}
			plans = append(plans, cuts)
		}
	}
	for range 2 {
		var cuts []int
		for c := r.IntN(len(text)/4 + 1); c < len(text); c += 1 + r.IntN(len(text)/4+1) {
			cuts = append(cuts, c)
		}
		plans = append(plans, cuts)
	}
	for _, cuts := range plans {
		if got := streamed(text, cuts); got != want {
			t.Errorf("%s, streamed in %d pieces: %s", name, len(cuts)+1, parted(got, want))
			return
		}
	}
}

// liveAgrees reports, by t, where a live stream written text a line at a time,
// flushed after each, shows a byte that is not want's, or ends otherwise.
func liveAgrees(t *testing.T, name, text, want string) {
	t.Helper()
	var out bytes.Buffer
	s := NewLiveStream(&out)
	for _, line := range strings.SplitAfter(text, "\n") {
		_, _ = s.Write([]byte(line))
		final, _, err := s.Flush()
		if err != nil {
			t.Errorf("%s: Flush: %v", name, err)
			return
		}
		if got := out.String()[:final]; !strings.HasPrefix(want, got) {
			t.Errorf("%s, live: a flush showed %d bytes that are not Secrets' start: %s", name, final, parted(got, want[:min(len(want), len(got))]))
			return
		}
	}
	if err := s.Close(); err != nil {
		t.Errorf("%s: Close: %v", name, err)
	}
	if got := out.String(); got != want {
		t.Errorf("%s, live: %s", name, parted(got, want))
	}
}

// EVERY LINE OF A VALUE WRITTEN OVER SEVERAL LINES IS HIDDEN, each line's
// content its marker and its gutter, indent and break as written: for every
// key a rule with a value reads ([runKeys]), under every header a block takes
// and as a plain value and a sequence ([runShapes]), under every gutter
// ([runGutters]), with the key near a text's start and where its value's line
// numbers gain a digit, written as it is and logged in a JSON string once and
// twice. A stream writes it so in pieces of every size, and a live stream
// never shows a byte the whole text does not.
//
// Mutation: drop the header, its properties, the run past its first line,
// the gutter carried from the first line, or a padded gutter's key column
// ([runState]), and a row shows a line of its value.
func TestEveryLineOfAValueWrittenOverSeveralLinesIsHidden(t *testing.T) {
	t.Parallel()
	keys := runKeys(t)
	r := rand.New(rand.NewPCG(2546, 1))
	i := 0
	for _, g := range runGutters {
		for _, sh := range runShapes {
			for _, lv := range runLevels {
				k := keys[i%len(keys)]
				at := []int{1, 95, 995}[i%3]
				i++
				plain, plainWant := runCase(g, at, k, sh, nil)
				text, want := lv.write(plain), lv.write(plainWant)
				name := fmt.Sprintf("%s, %s, %s under %s at line %d", lv.name, k.text, sh.name, g.name, at)
				if got := Secrets(text); got != want {
					t.Errorf("%s: %s", name, parted(got, want))
					continue
				}
				if twice := Secrets(want); twice != want {
					t.Errorf("%s: a second pass changed it: %s", name, parted(twice, want))
				}
				streamAgrees(t, r, name, text, want, at < 995)
				if lv.name == "as written" {
					liveAgrees(t, name, text, want)
				}
			}
		}
	}
	if i < len(keys) {
		t.Fatalf("the table reads %d keys of %d: every key is read", i, len(keys))
	}
}

// BLANK LINES BEFORE A VALUE'S FIRST LINE ARE WRITTEN AS THEY STAND, and the
// value's gutter is the first line's after them: an empty line, a line of the
// gutter alone and one of the gutter and spaces, under every gutter, written
// as it is and logged once and twice, the key first in the text or not, by a
// stream and by what Settled settles alike. A reading of the key's string from
// its quote or its line's start widens no run by its gutter or header.
//
// Mutation: fix the gutter on a blank line, and the lines after it end the
// run; or let a reading the run overlaps widen it, and a key first in a
// logged string has its run's gutters written under one marker.
func TestBlankLinesBeforeAValuesFirstLineFixNothing(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 12))
	k := runKey{"password", passwordMarker}
	for _, lv := range runLevels {
		for _, g := range runGutters {
			for _, at := range []int{1, 12} {
				for _, between := range [][]string{{""}, {"", ""}, {"   "}, {"", "  "}} {
					plain, plainWant := runCase(g, at, k, runShapes[0], between)
					text, want := lv.write(plain), lv.write(plainWant)
					name := fmt.Sprintf("%s, %q under %s at line %d", lv.name, between, g.name, at)
					if got := Secrets(text); got != want {
						t.Errorf("%s: %s", name, parted(got, want))
						continue
					}
					streamAgrees(t, r, name, text, want, false)
					settlesWhole(t, name, text, want)
				}
			}
		}
	}
}

// A VALUE'S LINES ARE READ AGAINST ITS KEY'S COLUMN, measured past the gutter
// and past nothing else: a `- ` item's indicators before the key are its
// indent, and a sibling at the key's column ends the value; a key in the
// middle of a line is at its column.
//
// Mutation: take the key's column from the line's leading spaces, count a
// `- ` as the gutter's, keep the blank run after a timestamp in the gutter, or
// pass over a line as a gutter the run does not read ([runGutterOnly]), and a
// row runs into the sibling, opens nothing or shows a line.
func TestAValuesLinesAreReadAgainstItsKeysColumn(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	for name, c := range map[string][2]string{
		"at the line's start": {
			"password: |\n  abc\n  def\nnext: x\n", "password: |\n  " + m + "\n  " + m + "\nnext: x\n",
		},
		"indented": {
			"db:\n  password: |\n    abc\n    def\n  next: x\n", "db:\n  password: |\n    " + m + "\n    " + m + "\n  next: x\n",
		},
		"in a sequence's item": {
			"- password: |\n    abc\n    def\n  next: x\n", "- password: |\n    " + m + "\n    " + m + "\n  next: x\n",
		},
		"in an item of an item": {
			"- - password: |\n      abc\n      def\n    next: x\n", "- - password: |\n      " + m + "\n      " + m + "\n    next: x\n",
		},
		"in the middle of a line": {
			"x: 1, password: |\n         abc\n         def\n      next: y\n",
			"x: 1, password: |\n         " + m + "\n         " + m + "\n      next: y\n",
		},
		"a line a gutter the key's line lacks would be all of": {
			"password:\n  10→\n  abc\nnext: x\n", "password:\n  " + m + "\n  " + m + "\nnext: x\n",
		},
		"a line the head of the key's word would be all of": {
			// The read's gutter is DB_, the run's none: the line is a value's.
			"DB_PASSWORD: |\n  DB_\n  abc\nnext: x\n", "DB_PASSWORD: |\n  " + m + "\n  " + m + "\nnext: x\n",
		},
		"under a timestamp": {
			"12:00:01 password: |\n12:00:02   abc\n12:00:03   def\n12:00:04 next: x\n",
			"12:00:01 password: |\n12:00:02   " + m + "\n12:00:03   " + m + "\n12:00:04 next: x\n",
		},
		"under a timestamp, in an item": {
			"10:00:01 - password: |\n10:00:02     abc\n10:00:03   next: x\n",
			"10:00:01 - password: |\n10:00:02     " + m + "\n10:00:03   next: x\n",
		},
	} {
		if got := Secrets(c[0]); got != c[1] {
			t.Errorf("%s: %s", name, parted(got, c[1]))
		}
	}
}

// WHAT IS NO PART OF A VALUE STAYS AS WRITTEN: the line after it at the key's
// column or left of it, the key's siblings, a keyed rule's key on a line of a
// plain value (redacted as its own rule reads it), a map or a schema under
// the key, a sequence of maps, a block header after any separator but `:`, a
// line of another source and the key it names (read afresh), and prose.
//
// Mutation: read a map's line quote-blind, or as one past a blank; read a
// keyed key's line as a value's; read `=` and a `|` as a block; or take a
// line of another source as the value's, and a row hides what is no value.
func TestWhatIsNoPartOfAValueStaysAsWritten(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	aws := Marker + "secret-access-key]"
	for name, c := range map[string][2]string{
		"a dedent": {"password: |\n  abc\nuser: bob\n", "password: |\n  " + m + "\nuser: bob\n"},
		"siblings": {
			"db:\n  password: |\n    abc\n  user: bob\n  host: db\n", "db:\n  password: |\n    " + m + "\n  user: bob\n  host: db\n",
		},
		"a keyed key on a plain value's line": {
			"pwd:\n  abc1\n  password: hunter2x9\n", "pwd:\n  " + m + "\n  password: " + m + "\n",
		},
		"a keyed key with `=` on a plain value's line": {
			"pwd:\n  abc1\n  password=hunter2x9\n", "pwd:\n  " + m + "\n  password=" + m + "\n",
		},
		"an AWS key on a plain value's line": {
			"pwd:\n  abc1\n  aws_secret_access_key: " + keyValue + "\n", "pwd:\n  " + m + "\n  aws_secret_access_key: " + aws + "\n",
		},
		"a schema under the key": {
			"password:\n  type: string\n  minLength: 8\n", "password:\n  type: string\n  minLength: 8\n",
		},
		"a quoted map key under the key": {
			"password:\n  \"a b\": c\n", "password:\n  \"a b\": c\n",
		},
		"a sequence of maps under the key": {
			"password:\n  - name: a\n    value: b\n", "password:\n  - name: a\n    value: b\n",
		},
		"a sequence a map ends": {
			"password:\n  - abc\n  - name: a\n  - def\n", "password:\n  - " + m + "\n  - name: a\n  - def\n",
		},
		"a block after `=`":  {"password= |\n  abc\n  def\n", ""},
		"a block after `:=`": {"password := |\n  abc\n  def\n", ""},
		"a block after `=>`": {"password => |\n  abc\n  def\n", ""},
		"another source's line and key": {
			"web-1 | password: |\nweb-1 |   abc\ndb-1 | password: hunter2x9\nweb-1 |   def\n",
			"web-1 | password: |\nweb-1 |   " + m + "\ndb-1 | password: " + m + "\nweb-1 |   def\n",
		},
		"another source's line first": {
			"web-1 | password:\ndb-1 | ready\nweb-1 |   abc\n", "web-1 | password:\ndb-1 | ready\nweb-1 |   abc\n",
		},
		"a pod's ordinal": {
			"app-0 | password: |\napp-1 |   abc\napp-2 |   def\n", "app-0 | password: |\napp-1 |   " + m + "\napp-2 |   " + m + "\n",
		},
		"prose": {"Note: set the password:\nhunter2x9\nthen restart\n", "Note: set the password:\n" + m + "\nthen restart\n"},
	} {
		got := Secrets(c[0])
		switch {
		case c[1] == "" && strings.Contains(got, "  def"):
		case c[1] == "":
			t.Errorf("%s: the line after the first was read as the value's: %q", name, got)
		case got != c[1]:
			t.Errorf("%s: %s", name, parted(got, c[1]))
		}
	}
}

// A KEY THAT NAMES NOTHING SHOWS THE KEYED KEY BELOW IT, WHOSE OWN RULE TAKES
// ITS VALUE: a password's key with nothing after it, over a line holding any
// keyed rule's key ([runKeys]), names no value, so the key below and its
// separator are shown and its value carries its own rule's marker, in the
// whole text and in a live stream.
//
// Mutation: take a keyed rule's key for a value below a password's key, and
// the key below is hidden under the password's marker.
func TestAKeyThatNamesNothingShowsTheKeyedKeyBelowIt(t *testing.T) {
	t.Parallel()
	for _, k := range runKeys(t) {
		for _, sep := range []string{": ", "="} {
			for _, g := range []logGutter{runGutters[0], runGutters[1], runGutters[4]} {
				text := g.key(1) + "password:\n" + g.key(2) + k.text + sep + keyValue + "\n" + g.key(3) + "done\n"
				want := g.key(1) + "password:\n" + g.key(2) + k.text + sep + k.marker + "\n" + g.key(3) + "done\n"
				name := fmt.Sprintf("%q under %s", k.text+sep, g.name)
				if got := Secrets(text); got != want {
					t.Errorf("%s: %s", name, parted(got, want))
					continue
				}
				liveAgrees(t, name, text, want)
			}
		}
	}
}

// AN AWS SECRET'S VALUE OVER SEVERAL LINES IS HELD TO ITS INLINE VALUE'S TEST
// on its first line: a placeholder there is shown in every form, and the next
// key is read afresh.
//
// Mutation: open the run without the first line's test, and the placeholder's
// block is hidden; drop the AWS secret's run, and a passing block shows its
// second line.
func TestAnAWSSecretsValueOverSeveralLinesIsHeldToItsInlineTest(t *testing.T) {
	t.Parallel()
	aws := Marker + "secret-access-key]"
	session := Marker + "session-token]"
	for _, sh := range runShapes {
		indent := "  "
		if sh.seq {
			indent = "  - "
		}
		text := "aws_secret_access_key:" + sh.header + "\n" + indent + "changeme\n" + indent + "secondline\n" +
			"aws_session_token: " + keyValue + "\n"
		want := "aws_secret_access_key:" + sh.header + "\n" + indent + "changeme\n" + indent + "secondline\n" +
			"aws_session_token: " + session + "\n"
		if got := Secrets(text); got != want {
			t.Errorf("a placeholder, %s: %s", sh.name, parted(got, want))
		}
		text = "aws_secret_access_key:" + sh.header + "\n" + indent + keyValue + "\n" + indent + "short\n" + "next: x\n"
		want = "aws_secret_access_key:" + sh.header + "\n" + indent + aws + "\n" + indent + aws + "\n" + "next: x\n"
		if got := Secrets(text); got != want {
			t.Errorf("a value, %s: %s", sh.name, parted(got, want))
		}
	}
}

// A KEY'S LINE IS HELD UNTIL THE LINE THAT ENDS ITS VALUE: written over
// several lines, the value is decided where a line ends it, so [Settled]
// holds the key's line and every line of the value until then; an AWS
// secret's key too, whose value is no longer on its line alone. Values here
// are shaped like no key's body, which a back hold keeps ([backHold]); an AWS
// secret's is, so its lines are followed by the lines that release that hold.
//
// Mutation: decide the run at its first line, or hold no AWS secret's key,
// and a row settles a line the next can still change.
func TestAKeysLineIsHeldUntilTheLineThatEndsItsValue(t *testing.T) {
	t.Parallel()
	release := []string{"a", "b", "c", "d", "e"}
	for name, c := range map[string]struct {
		lines []string
		// open is how many lines are written while the value is still
		// open, the key's line held; the lines after them all settle.
		open int
	}{
		"a block":          {[]string{"password: |", "  abc one!", "  def two!", "", "next: x"}, 4},
		"a plain value":    {[]string{"pwd:", "  abc one!", "next: x"}, 2},
		"a sequence":       {[]string{"pwd:", "  - abc one!", "  - def two!", "next: x"}, 3},
		"an AWS secret's":  {append([]string{"aws_secret_access_key:", "  " + keyValue, "next: x"}, release...), 2},
		"an AWS key alone": {append([]string{"aws_secret_access_key:", "next: x"}, release...), 1},
	} {
		var text string
		for i, line := range c.lines {
			text += line + "\n"
			got := Settled(text)
			switch {
			case i < c.open && got != 0:
				t.Errorf("%s, %d lines written: Settled = %d; want the key's line held", name, i+1, got)
			case i == len(c.lines)-1 && got != len(text):
				t.Errorf("%s, every line written: Settled = %d; want %d", name, got, len(text))
			}
		}
	}
}

// boundCase is a text with a run under `12:00:01 password: |` whose line
// holding `abcdef` begins its content at MaxReach-back bytes past the key
// line's start, and what Secrets makes of it: the content hidden up to the
// bound ([runBound]), the bytes past it and every later line read fresh.
func boundCase(back int) (text, want string) {
	const key, first = "12:00:01 password: |\n", "12:00:02   abc\n"
	gutter := "12:00:03   "
	// The long line's content fills the room to the line holding abcdef.
	long := MaxReach - back - len(key) - len(first) - 2*len(gutter) - 1
	tail := "12:00:05 user: bob\n" + "12:00:06   ghi\n"
	text = key + first + gutter + strings.Repeat("z", long) + "\n" + gutter + "abcdef\n" + tail
	m := passwordMarker
	line := gutter + "abcdef\n"
	if back > 0 {
		line = gutter + m + "abcdef"[back:] + "\n"
	}
	return text, key + "12:00:02   " + m + "\n" + gutter + m + "\n" + line + tail
}

// A RUN ENDS AT [MaxReach] PAST ITS KEY LINE'S START: a line whose content
// begins a byte before the bound is hidden to the bound and read fresh past
// it, one whose content begins at the bound is read fresh whole, and a first
// line whose content begins past it opens no run, in the whole text, in a
// stream at every window and live.
//
// Mutation: measure the bound from the key rather than its line, or drop it,
// and the line at the bound is hidden.
func TestARunEndsAtMaxReachPastItsKeysLine(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 2))
	for _, back := range []int{1, 0} {
		text, want := boundCase(back)
		name := fmt.Sprintf("content %d bytes before the bound", back)
		if i := strings.Index(text, "abcdef"); i+back != MaxReach {
			t.Fatalf("%s: the case's arithmetic puts abcdef at %d", name, i)
		}
		if got := Secrets(text); got != want {
			t.Errorf("%s: %s", name, parted(got, want))
			continue
		}
		streamAgrees(t, r, name, text, want, false)
		liveAgrees(t, name, text, want)
		at := strings.Index(text, "abcdef")
		for _, c := range []int{at - 1, at, at + 1, MaxReach, at + 4} {
			// A piece ending at, just before or just past the bound.
			if got := streamed(text, []int{c}); got != want {
				t.Errorf("%s, streamed cut at %d: %s", name, c, parted(got, want))
			}
		}
	}
	for _, key := range []string{"password: |\n", "password: #abc1\n"} {
		for _, at := range []int{MaxReach, MaxReach - 2} {
			// A first line beginning at the bound, and one whose content does:
			// no run opens, and a value on the key's line stays hidden.
			filler := strings.Repeat(" \n", (at-len(key))/2)
			past := key + filler + "   abc\n   def\nnext\n"
			if i := strings.Index(past, "   abc"); i != at {
				t.Fatalf("the case's arithmetic puts the first line at %d", i)
			}
			got := Secrets(past)
			if strings.Contains(got, passwordMarker+"\n   "+passwordMarker) || strings.Contains(got, "#abc1") {
				t.Errorf("%q over a first line at %d: %q ... %q", key, at, got[:min(len(got), 40)], got[max(0, len(got)-80):])
			}
		}
	}
}

// A READ BEGUN INSIDE A RUN AGREES WITH THE WHOLE TEXT: over a run longer
// than [LookBack], a read begun at a line start holding LookBack before it
// (checkrun's tail of a log) and one begun at any byte with LookBack of lead
// (liveredact's end of a frame) show, through [SettledEnd], an end of what
// Secrets of the whole text does, at every start near the key, the bound and
// LookBack past the key's line, and at a stride between. The bound is what
// makes this hold: a line the run hides begins within MaxReach of its key's
// line, which LookBack holds ([TestLookBackHoldsARunsKey]).
//
// Mutation: drop the bound, and a read begun past LookBack shows the run's
// later lines.
func TestAReadBegunInsideARunAgreesWithTheWholeText(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("compiling a package of the build\n", 40)
	const key = "12:00:01 password: |\n"
	var body strings.Builder
	for n := 0; body.Len() < LookBack+MaxReach; n++ {
		fmt.Fprintf(&body, "12:00:02   value%06d\n", n)
	}
	text := head + key + body.String() + "12:00:03 user: bob\n" + strings.Repeat("ok\n", 50)
	whole := Secrets(text)
	if strings.Contains(whole[:len(head)+MaxReach-64], "value0") {
		t.Fatal("the run's lines within the bound show in the whole text; the case needs a run")
	}
	k := len(head)
	near := func(i int) bool {
		for _, p := range []int{k, k + MaxReach, k + LookBack} {
			if i > p-30 && i < p+30 {
				return true
			}
		}
		return (i-k)%16411 == 0
	}
	for at := k + 1; at < len(text)-30; at++ {
		if !near(at) {
			continue
		}
		from := max(0, at-LookBack)
		if text[at-1] == '\n' {
			end, _ := SettledEnd(text[from:], at-from)
			if end == "" || !strings.HasSuffix(whole, end) {
				t.Fatalf("a tail read from line start %d (%d past the key's line) shows %d bytes opening %q, "+
					"no end of the whole text's", at, at-k, len(end), end[:min(len(end), 60)])
			}
		}
		end, _ := SettledEnd(text[from:], LookBack)
		if !strings.HasSuffix(whole, end) {
			t.Fatalf("a frame's end read from byte %d (%d past the key's line) shows %d bytes opening %q, "+
				"no end of the whole text's", from, from-k, len(end), end[:min(len(end), 60)])
		}
	}
}

// LOOKBACK HOLDS A RUN'S KEY: LookBack, keyBehind + 4*stageReach, is at least
// [MaxReach], the farthest a run's key line begins before a line the run
// hides ([runBound]), with a key's whole line before that.
//
// Mutation: shrink LookBack below MaxReach plus a line, and this goes red.
func TestLookBackHoldsARunsKey(t *testing.T) {
	t.Parallel()
	if LookBack < MaxReach+stageReach {
		t.Errorf("LookBack is %d, short of MaxReach %d and a stage's reach %d past it", LookBack, MaxReach, stageReach)
	}
}

// A TEXT CUT WHERE SETTLED SAYS IS REDACTED AS THE WHOLE: for a run ended by
// a line indented no deeper than its key, by a map's line, by a line holding
// a key of its own, and at its bound, a text cut at what [Settled] answers for
// each of its line ends redacts in its two pieces as it does whole.
//
// Mutation: let Settled pass a key whose run is open, or decide a run's key
// before the bound, and a cut parts from the whole.
func TestATextCutWhereSettledSaysIsRedactedAsTheWhole(t *testing.T) {
	t.Parallel()
	atBound, _ := boundCase(1)
	for name, text := range map[string]string{
		"ended by a dedent":         "12:00:01 password: |\n12:00:02   abc\n\n12:00:03   def\n12:00:04 done\n12:00:05 more\n",
		"ended by a map's line":     "password:\n  abc\n  def\nuser: bob\nok\n",
		"ended by a key of its own": "password:\n  abc\n  def\n  aws_secret_access_key: Xk9Q2vL8wR4tY7uIXk9Q2vL8wR4tY7uIXk9Q2vLa\nok\n",
		"ended at its bound":        atBound,
	} {
		whole := Secrets(text)
		for i := range len(text) {
			if text[i] != '\n' {
				continue
			}
			s := Settled(text[:i+1])
			if got := Secrets(text[:s]) + Secrets(text[s:]); got != whole {
				t.Errorf("%s, cut at %d of %d: %s", name, s, i+1, parted(got, whole))
				break
			}
		}
	}
}

// A KEY'S ARMOUR AND ITS MARKER END A RUN AT ONE LINE: the claims read a
// run in the text as written, where a key's armour stands, and the rule in the
// text the keys' blocks leave, where its marker does ([runFrame]), so each
// ends the run at the line the other does, wherever on the line it stands;
// the run's lines above it are hidden and its lines below read afresh, whole,
// in a stream and live.
//
// Mutation: end a run at an armour only at a line's start, or at a marker
// only where it is the whole line, and a row parts the two readings.
func TestAKeysArmourAndItsMarkerEndARunAtOneLine(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	r := rand.New(rand.NewPCG(2546, 4))
	const armour = "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n-----END RSA PRIVATE KEY-----"
	st := lineRun{form: runBlock}
	for _, before := range []string{"  ", "  xyz ", "  - "} {
		text := "password: |\n  abc\n" + before + armour + "\n  def\nnext: x\n"
		want := "password: |\n  " + m + "\n" + before + keyMarker + "\n  def\nnext: x\n"
		name := fmt.Sprintf("an armour after %q", before)
		for _, line := range []string{before + armour, before + keyMarker} {
			if fate, _ := runLine(st, line, 0); fate != runEnds {
				t.Errorf("%s: the line %.30q goes on with the run", name, line)
			}
		}
		if got := Secrets(text); got != want {
			t.Errorf("%s: %s", name, parted(got, want))
			continue
		}
		streamAgrees(t, r, name, text, want, false)
		liveAgrees(t, name, text, want)
	}
}

// A `#` VALUE ON A KEY'S LINE IS HIDDEN, AND A RUN BELOW IT OPENS TOO: YAML
// reads `pwd: #abc1` as a comment and the rule as a value, so it is hidden as
// on one line, and lines below that a plain value would hold are its run's
// ([hashValue]); a true comment, `# ` or `#` alone, is shown over the run.
//
// Mutation: open no run under a `#` value, or start it past the `#` value,
// and a row shows a line of the value.
func TestAHashValueIsHiddenAndARunBelowItOpens(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	r := rand.New(rand.NewPCG(2546, 5))
	for name, c := range map[string][2]string{
		"alone":              {"pwd: #abc1\nnext: x\n", "pwd: " + m + "\nnext: x\n"},
		"over lines":         {"pwd: #abc1\n  def\n  ghi\nnext: x\n", "pwd: " + m + "\n  " + m + "\n  " + m + "\nnext: x\n"},
		"over a sequence":    {"pwd: #abc1\n  - def\nnext: x\n", "pwd: " + m + "\n  - " + m + "\nnext: x\n"},
		"a comment":          {"pwd: # rotated\n  def\nnext: x\n", "pwd: # rotated\n  " + m + "\nnext: x\n"},
		"a `#` at its end":   {"pwd: #\n  def\nnext: x\n", "pwd: #\n  " + m + "\nnext: x\n"},
		"over a map's lines": {"pwd: #abc1\n  a: b\n", "pwd: " + m + "\n  a: b\n"},
	} {
		if got := Secrets(c[0]); got != c[1] {
			t.Errorf("%s: %s", name, parted(got, c[1]))
			continue
		}
		streamAgrees(t, r, name, c[0], c[1], true)
		liveAgrees(t, name, c[0], c[1])
	}
}

// A SEQUENCE'S ITEM GOES ON PAST ITS INDENT: a line under a `- ` item
// indented past the key is the item's, unless it is a map's line, which ends
// the run as it ends a plain value's, the lines after it read afresh.
//
// Mutation: end a sequence at a line that is no item, or run it on through a
// map's line, and a row writes otherwise.
func TestASequencesItemGoesOnPastItsIndent(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	for name, c := range map[string][2]string{
		"an item's next line": {
			"password:\n  - abc\n    def\n  - ghi\nnext: x\n",
			"password:\n  - " + m + "\n    " + m + "\n  - " + m + "\nnext: x\n",
		},
		"a map's line under an item": {
			"password:\n  - abc\n    name: x\n  - ghi\n",
			"password:\n  - " + m + "\n    name: x\n  - ghi\n",
		},
	} {
		if got := Secrets(c[0]); got != c[1] {
			t.Errorf("%s: %s", name, parted(got, c[1]))
		}
	}
}

// A STREAM CLOSED INSIDE A RUN'S LINE ENDS: a stream, plain or live, closed
// mid-line inside a run, in a string or after a backslash it has yet to
// decide, decides that line as the text's end and returns, writing Secrets,
// wherever its pieces were cut.
//
// Mutation: end a run at the last line its text breaks ([runOn]), and the
// line the text ends inside is published.
func TestAStreamClosedInsideARunsLineEnds(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 8))
	m := passwordMarker
	for text, want := range map[string]string{
		// A last line the text ends inside is hidden to the text's end: no
		// break follows to say a carriage return or a backslash is not its.
		"password: |\n  abc\n  de":           "password: |\n  " + m + "\n  " + m,
		"password: |\n  abc\n":               "password: |\n  " + m + "\n",
		"password: |\n  abc\n\n":             "password: |\n  " + m + "\n\n",
		"password: |\r\n  abc\r\n  de\r":     "password: |\r\n  " + m + "\r\n  " + m,
		`{"log": "password: |\n  abc\n  de`:  `{"log": "password: |\n  ` + m + `\n  ` + m,
		`{"log": "password: |\n  abc\n  de\`: `{"log": "password: |\n  ` + m + `\n  ` + m,
		`{"log": "password: |\n  abc\`:       `{"log": "password: |\n  ` + m,
	} {
		if got := Secrets(text); got != want {
			t.Errorf("%q: %s", text, parted(got, want))
			continue
		}
		streamAgrees(t, r, fmt.Sprintf("%q", text), text, want, true)
		for c := 1; c < len(text); c++ {
			// The piece before the close ends anywhere in the run.
			var out bytes.Buffer
			s := NewLiveStream(&out)
			_, _ = s.Write([]byte(text[:c]))
			if _, _, err := s.Flush(); err != nil {
				t.Errorf("%q, live: Flush: %v", text, err)
			}
			_, _ = s.Write([]byte(text[c:]))
			if err := s.Close(); err != nil || out.String() != want {
				t.Errorf("%q, live cut at %d: Close answered %v: %s", text, c, err, parted(out.String(), want))
				break
			}
		}
	}
}

// A RUN'S GUTTER HASH IS FNV-1a: the hash a run carries for its gutter is
// hash/fnv's New64a over the gutter's shapes and markers ([runGutter]).
func TestARunsGutterHashIsFNV1a(t *testing.T) {
	t.Parallel()
	prefix, content := "2026-11-21T10:00:01Z [REDACTED:api-key] ", "2026-11-21T10:00:02Z [REDACTED:api-key]   abc"
	n, at := gutterLen(content, prefix)
	count, got, _, _ := runGutter(content, prefix, n, at, 0)
	h := fnv.New64a()
	for i, k := 0, uint32(0); k < count; k++ {
		shape, next, marker, _ := runToken(content, i, 0)
		if marker {
			_, _ = h.Write([]byte(content[i:next]))
		} else {
			_, _ = h.Write([]byte{shape})
		}
		i = next
	}
	if want := h.Sum64(); got != want || count == 0 {
		t.Errorf("%d tokens hashed to %#x; hash/fnv has %#x", count, got, want)
	}
}

// A LOGGED STRING'S VALUE OVER SEVERAL LINES IS HIDDEN LINE BY LINE: its
// lines are the string's escaped ones, each its own marker, the escaped
// breaks between them as written, in the whole text and a stream alike.
//
// Mutation: read a line no deeper than the key's as the value's, and the
// string's `next: x` is hidden too.
func TestALoggedStringsValueOverSeveralLinesIsReadAsWritten(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	r := rand.New(rand.NewPCG(2546, 7))
	for name, c := range map[string][2]string{
		"a block": {
			`{"log": "password: |\n  abc1\n  def2\nnext: x\n"}` + "\n",
			`{"log": "password: |\n  ` + m + `\n  ` + m + `\nnext: x\n"}` + "\n",
		},
		"a plain value": {
			`{"log": "password:\n  abc1\n  def2\nnext: x\n"}` + "\n",
			`{"log": "password:\n  ` + m + `\n  ` + m + `\nnext: x\n"}` + "\n",
		},
	} {
		if got := Secrets(c[0]); got != c[1] {
			t.Errorf("%s: %s", name, parted(got, c[1]))
			continue
		}
		streamAgrees(t, r, name, c[0], c[1], true)
	}
}

// A LOGGED STRING'S RUN ONLY ITS DECODED READING READS IS HIDDEN: under a key
// the string's escaped quotes close, the text's own reading takes the `|` for
// the value, and the decoded reading's run hides the lines below it, in the
// whole text and a stream alike ([readValue] hides what either reading names).
//
// Mutation: let the decoded reading give up a value written over several
// lines, and abc1 and def2 are shown.
func TestALoggedStringsRunOnlyItsDecodedReadingReadsIsHidden(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 9))
	for _, text := range []string{
		`{"log": "\"password\": |\n  abc1\n  def2\nnext: x"}` + "\n",
		`{"log": "\"password\": |\n  - abc1\n  - def2\n"}` + "\n",
	} {
		want := Secrets(text)
		if strings.Contains(want, "abc1") || strings.Contains(want, "def2") || !strings.HasPrefix(want, `{"log": "\"password\": `) {
			t.Errorf("%q: %q", text, want)
			continue
		}
		streamAgrees(t, r, fmt.Sprintf("%q", text), text, want, true)
	}
}

// A RUN IS DECIDED INSIDE THE WINDOW THAT OPENS IT. A run is read to the line
// that ends it, at the latest [MaxReach] past its key line's start
// ([runBound]), which is at or before the key: so it is decided within
// MaxReach of its key. A stage opens a value it cannot decide only where its
// window holds two reaches past the key ([ruleStage.scan]), and trusts one
// decided a reach before the window's end ([ruleStage.trusted]): while
// MaxReach <= stageReach every run is trusted there and written whole
// ([ruleStage.writeRun]), and a run read on past a window panics. Under keys
// gaps into their lines, to the bound, in streams cut at several sizes.
//
// Mutation: put the bound two reaches past the key line's start, and a run is
// read on past the window.
func TestARunIsDecidedInsideTheWindowThatOpensIt(t *testing.T) {
	t.Parallel()
	if MaxReach > stageReach {
		t.Fatalf("MaxReach %d is past stageReach %d: a run outlives the window that opens it", MaxReach, stageReach)
	}
	m := passwordMarker
	for _, gap := range []int{0, 9, 4000, 30000} {
		gutter := ""
		if gap > 0 {
			gutter = strings.Repeat("x", gap-1) + " "
		}
		var b strings.Builder
		b.WriteString(gutter + "password: |\n")
		for i := 0; b.Len() < MaxReach+2*len(gutter)+64; i++ {
			fmt.Fprintf(&b, "%s  v%06d\n", gutter, i)
		}
		text := b.String() + "next: x\n"
		want := Secrets(text)
		if !strings.Contains(want, gutter+"  "+m+"\n") {
			t.Fatalf("gap %d: no run opened: %q", gap, want[:min(len(want), 120)])
		}
		for _, size := range []int{1 << 10, 4096, 16384, 65536} {
			var cuts []int
			for c := size; c < len(text); c += size {
				cuts = append(cuts, c)
			}
			if got := streamed(text, cuts); got != want {
				t.Errorf("gap %d, pieces of %d: %s", gap, size, parted(got, want))
			}
		}
	}
}

// A LINE WITH NO BLANK, `-` OR BACKSLASH OPENS NO RUN: read whole, it is
// neither indented past its key nor an item, whatever the key's column or
// the gutter it shares, so a read below a key stops at it without reading a
// run there ([valueRead.runBelow]), deciding what that reading would.
//
// Mutation: open a plain value's run on a line no deeper than its key
// ([runLine]), and these lines open one.
func TestALineWithNoBlankItemOrBackslashOpensNoRun(t *testing.T) {
	t.Parallel()
	lines := []string{"abc", "pwd=", "x:y", "#c", "a\r", "|", "INFO", "10→x", `"q"`, `"`, "a/b", "[1]x"}
	for _, line := range lines {
		text := line + "\n  def\n"
		for _, form := range []runForm{runPlain, runBlock} {
			for _, quote := range []uint32{0, 1} {
				states := map[string]lineRun{
					"at the key's column":   {quote: quote},
					"under a shared gutter": runState(line[:min(2, len(line))], 0, 0, 0, line, quote),
				}
				for name, st := range states {
					if _, ok := openLines(form, st, text, 0); ok {
						t.Errorf("%q, form %d, quote %d, %s: opens a run", line, form, quote, name)
					}
				}
			}
		}
	}
	// What the reasoning leans on, so the cases above can fail: an indent or
	// an item opens one.
	for _, line := range []string{"  abc", "- abc"} {
		if _, ok := openLines(runPlain, lineRun{}, line+"\n", 0); !ok {
			t.Errorf("%q opens no run", line)
		}
	}
}

// A WRAPPER'S GUTTER ENDS IN ITS STRING'S QUOTE: a read below a key takes
// a line with no quote under a key whose line [valueRead.gutter] reads
// nothing before for a line that opens no run ([valueRead.runBelow]),
// which holds only while no line without a quote can open with the
// wrapper's gutter ([valueRead.gutterIn]). The table pins what the gutter
// of each key's line is, crossed or not.
//
// Mutation: leave the opening quote out of the wrapper.
func TestAWrappersGutterEndsInItsStringsQuote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		bare [2]bool // uncrossed, crossed
	}{
		{"password:\nabc\n", [2]bool{true, true}},
		{"  password:\nabc\n", [2]bool{true, true}},
		{"# password:\n#\n", [2]bool{false, false}},
		{"log | password:\nabc\n", [2]bool{false, false}},
		{`{"m":"x\npassword:\nabc"}` + "\n", [2]bool{true, false}},
		{`{"m":"x\n  password:\nabc"}` + "\n", [2]bool{true, false}},
		{`{"m":"x\nuser password:\nabc"}` + "\n", [2]bool{false, false}},
		{`say "password:\nabc"` + "\n", [2]bool{true, false}},
		{`x = "a" + "password:\nabc"` + "\n", [2]bool{true, false}},
	} {
		i, e := keyedIndexEnd(passwordRule(), c.text)
		if i < 0 {
			t.Fatalf("%q: no key", c.text)
		}
		for n, crossed := range []bool{false, true} {
			r := &valueRead[string]{text: c.text, whole: c.text, start: i, end: e, from: e}
			if gutter := r.gutter(crossed); (len(gutter) == 0) != c.bare[n] {
				t.Errorf("%q, crossed %v: gutter %q, want bare %v", c.text, crossed, gutter, c.bare[n])
			}
			if w := r.wrapper; len(w) != 0 && w[len(w)-1] != '"' {
				t.Errorf("%q: wrapper %q ends in no quote", c.text, w)
			}
		}
	}
}

// AN EMPTY ITEM AND A TAB OPEN A RUN AS A BLANK DOES: a line that is `-`
// alone is an item, so it opens a sequence, and a line a tab indents is
// indented past its key, so it opens a plain value. Neither is the line with
// no blank, item or backslash that a read below a key takes for one that
// opens no run ([flatLineAt]).
//
// Mutation: read a line with a `-` and no blank, or a tab and no space, as
// one that opens no run, and a row shows a line of its value.
func TestAnEmptyItemAndATabOpenARunAsABlankDoes(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 7))
	for _, c := range []struct{ text, want string }{
		{"password:\n-\n- abc1\nnext: x\n", "password:\n-\n- " + passwordMarker + "\nnext: x\n"},
		{"password:\n-\n  abc1\nnext: x\n", "password:\n-\n  " + passwordMarker + "\nnext: x\n"},
		{"password:\n\tabc1\n\tdef2\nnext: x\n", "password:\n\t" + passwordMarker + "\n\t" + passwordMarker + "\nnext: x\n"},
	} {
		if got := Secrets(c.text); got != c.want {
			t.Errorf("%q: %s", c.text, parted(got, c.want))
			continue
		}
		streamAgrees(t, r, fmt.Sprintf("%q", c.text), c.text, c.want, true)
	}
}

// A LINE THE KEY'S STRING'S OPENING ALONE SPELLS IS A BLANK LINE OF ITS
// WRAPPING: under a key in a string written over escaped breaks, a line that
// is `p="` alone, the key's line's opening, holds no value, and the run below
// it is read on. A stream writes what the whole text does.
//
// Mutation: take a line with a quote and nothing past it for one that opens
// no run ([flatLineAt]), and a row shows its value's last line.
func TestALineTheKeysStringsOpeningAloneSpellsIsBlank(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 8))
	for _, text := range []string{
		`p="password:\np="\n  abc1\n  def2"` + "\n",
		`{"m":"password:\n{"m":"\n  abc1\n  def2"}` + "\n",
		`x="y\npassword:\nx="\n  abc1\n  def2"` + "\n",
	} {
		got := Secrets(text)
		for _, line := range []string{"abc1", "def2"} {
			if strings.Contains(got, line) {
				t.Errorf("%q: shows %s: %q", text, line, got)
			}
		}
		streamAgrees(t, r, fmt.Sprintf("%q", text), text, got, true)
	}
}

// A LINE OF THE GUTTER AND AN ESCAPED SPACING IS BLANK AT EVERY DEPTH A RUN
// READS: the gutter alone, or `\t` or `\u0009` after it, written as it is and
// logged once and twice (`\\t`, `\\\\t`), is a blank line of the wrapping, and
// the value below it is hidden, a logged tab ending a line number's gutter as
// the tab did. A value on its key's line is read a layer down alone
// ([decodedReading]), so `\\t` written as it is is a word there.
//
// Mutation: read a run's spacing or a gutter's at one depth alone, a value's
// on its key's line at any depth, or an escape deeper than a run's breaks as
// a blank, and a row shows a line or hides the wrong word.
func TestAnEscapedSpacingLineIsBlankAtEveryDepthARunReads(t *testing.T) {
	t.Parallel()
	k := runKey{"password", passwordMarker}
	for _, lv := range runLevels {
		for _, g := range runGutters {
			for _, sp := range []string{"", `\t`, `\u0009`} {
				plain, plainWant := runCase(g, 12, k, runShapes[0], []string{sp})
				text, want := lv.write(plain), lv.write(plainWant)
				if got := Secrets(text); got != want {
					t.Errorf("%s, %s under %s: %s", lv.name, sp, g.name, parted(got, want))
				}
			}
		}
	}
	if got, want := Secrets(`password: \\t x`+"\n"), `password: `+passwordMarker+` x`+"\n"; got != want {
		t.Errorf("a value on its key's line: %s", parted(got, want))
	}
	// One layer deeper than the run's own breaks, `\\t` is a backslash and a
	// letter of the line's content, no blank ([blankLen]).
	deeper := `{"m":"password:\n  \\tabc1\n  \\tdef2\nnext: x"}` + "\n"
	if got, want := Secrets(deeper), `{"m":"password:\n  `+passwordMarker+`\n  `+passwordMarker+`\nnext: x"}`+"\n"; got != want {
		t.Errorf("a deeper escape: %s", parted(got, want))
	}
	if got := Secrets(`password: | \\t x` + "\n"); !strings.HasSuffix(got, " x\n") {
		t.Errorf("a value past its line's markup: %q hides the word after `\\\\t`", got)
	}
	if got, want := Secrets(`password: 1. \\t x`+"\n"), `password: `+passwordMarker+` x`+"\n"; got != want {
		t.Errorf("a list's number before a word: %s", parted(got, want))
	}
}

// A LOGGED TAB ENDS A LINE NUMBER'S GUTTER AS THE TAB DID: under `nl`'s gutter
// logged once and twice (`    12\t`, `    12\\t`), a line of the gutter alone
// is a blank line of the wrapping, so a block's lines below it and a value on
// the line after it are hidden, by the run and by the read of a value on one
// line alike ([gutterShapeAt]). A stream writes what the whole text does.
//
// Mutation: read the escape as punctuation and a letter, and a row shows a
// line of its value.
func TestALoggedTabEndsALineNumbersGutter(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 9))
	for _, plain := range []string{
		"    11\tstarting job\n    12\tpassword: |\n    13\t\n    14\t  abc1\n    15\t  def2\n    16\tuser: bob\n",
		"    11\tstarting job\n    12\tpassword:\n    13\t\n    14\tabc1\n    15\tuser: bob\n",
	} {
		for _, text := range []string{jsonQuoted(plain), jsonQuoted(jsonQuoted(plain))} {
			got := Secrets(text)
			for _, line := range []string{"abc1", "def2"} {
				if strings.Contains(got, line) {
					t.Errorf("%q: shows %s: %q", text, line, got)
				}
			}
			streamAgrees(t, r, fmt.Sprintf("%q", text), text, got, true)
		}
	}
}

// A BREAK SPELLED AT TWO LAYERS AT ONCE IS NO BREAK: `\r\\n` escapes its `\r`
// at one layer and its `\n` at the next, so the key's line goes on past it
// and what follows the key there is its value, the `|` included
// ([layeredAt]). A stream writes what the whole text does.
//
// Mutation: read every run of backslashes as one layer's, and the `|` opens a
// block and shows.
func TestABreakSpelledAtTwoLayersIsNoBreak(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 10))
	text := `{"m":"password: |\r\\n  abc1\n  def2\nuser: bob"}` + "\n"
	got := Secrets(text)
	for _, word := range []string{"|", "abc1", "def2"} {
		if strings.Contains(got, word) {
			t.Errorf("%q: shows %s: %q", text, word, got)
		}
	}
	streamAgrees(t, r, fmt.Sprintf("%q", text), text, got, true)
}

// A RUN OF BACKSLASHES ESCAPES AT THE LAYER ONE DECODE STEP AT A TIME REACHES
// ([escapeStep]): a run of n escapes the byte after it at the first layer
// where what is left of it is odd, so a break or a spacing escape spelled at
// a layer is read at that layer alone ([layeredAt], [escapedBlankLen]), and a
// run that is even at every layer escapes nothing.
//
// Mutation: escape at an even run, or at every run at once, and a row reads
// at another layer.
func TestARunOfBackslashesEscapesAtTheLayerItsDecodingReaches(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text         string
		layer        int
		brk, spacing int
	}{
		{`\n`, 1, 2, 0},
		{`\\n`, 2, 3, 0},
		{`\\\n`, 1, 4, 0},
		{`\\\\n`, 3, 5, 0},
		{`\\\\\\n`, 2, 7, 0},
		{`\r\n`, 1, 4, 0},
		{`\\r\\n`, 2, 6, 0},
		{`\r\\n`, 1, 0, 2},
		{`\\r\n`, 2, 0, 3},
		{`\t`, 1, 0, 2},
		{`\\t`, 2, 0, 3},
		{`\\\t`, 1, 0, 4},
		{`\\\\u0009`, 3, 0, 9},
		{`\\\\\\\\x`, 4, 0, 0},
	} {
		n := len(c.text) - len(strings.TrimLeft(c.text, `\`))
		if got := escapeLayer(n); got != c.layer {
			t.Errorf("%q: a run of %d escapes at layer %d, want %d", c.text, n, got, c.layer)
		}
		if got := layeredAt(c.text, 0, escapedBreaks[:]); got != c.brk {
			t.Errorf("%q: a break of %d bytes, want %d", c.text, got, c.brk)
		}
		if got := escapedBlankLen(c.text, 0); got != c.spacing {
			t.Errorf("%q: spacing of %d bytes, want %d", c.text, got, c.spacing)
		}
	}
}

// keyLineFormRead is [keyLineForm] read in full, with no one-byte answer:
// the reference its tests hold that answer to.
func keyLineFormRead[T textual](text T, start, sep, lead int, colon bool) runForm {
	rest := text[sep:]
	switch {
	case colon && blockHeader(rest, lead):
		if tableRowClose(text, start, sep, lead) {
			return runNone
		}
		return runBlock
	case lineDone(rest, lead) || hashValue(rest, lead) > 0:
		return runPlain
	}
	return runNone
}

// A KEY LINE'S FORM ANSWERED FROM ONE BYTE IS THE FULL READ'S: [keyLineForm]
// answers none from the byte lineDone decides on, and at every byte there,
// absent or before each way a line ends or a comment opens, after each run
// of the spaces, tabs and carriage returns [skipSpaces] skips, from a lead
// before them and past them, with the separator a bare `:` and not, it gives
// what [keyLineFormRead] gives.
//
// Mutation: drop `#` or `\` from the one-byte answer, or skip without `\r`
// there, and a comment, an escaped break or a CRLF line opens no run.
func TestAKeyLineFormAnsweredFromOneByteIsTheFullReads(t *testing.T) {
	t.Parallel()
	ends := []string{"", "\n", "\r\n", `\n`, `\r\n`, `\\n`, "n", `r\n`, " ", "# ", "#", "#x", " #", "|", "x"}
	for _, sep := range []string{"=", ":", ": ", "=>"} {
		for _, pad := range []string{"", " ", "\t", "\r", " \r", "\r ", " \t "} {
			for b := -1; b < 256; b++ {
				mid := ""
				if b >= 0 {
					mid = string([]byte{byte(b)})
				}
				for _, end := range ends {
					line := "pwd" + sep + pad + mid + end
					at := len("pwd") + len(sep)
					for _, lead := range []int{0, skipSpaces(line[at:], 0)} {
						for _, colon := range []bool{false, true} {
							got, want := keyLineForm(line, 0, at, lead, colon), keyLineFormRead(line, 0, at, lead, colon)
							if got != want {
								t.Errorf("%q, lead %d, colon %v: form %d, the full read's %d", line, lead, colon, got, want)
							}
						}
					}
				}
			}
		}
	}
}

// FuzzAKeyLineFormAnsweredFromOneByteIsTheFullReads holds [keyLineForm] to
// [keyLineFormRead] on whole lines, seeded from the scrub's gate shapes: the
// separator ends at the first `=` or `:`, the lead at it and past its spaces,
// read as a bare `:` and not.
func FuzzAKeyLineFormAnsweredFromOneByteIsTheFullReads(f *testing.F) {
	for _, s := range []string{"pwd=x ", "pwd=\n", "pwd=x\n", `pwd=\n`, "pwd=; ", "password: x ",
		"password: |\n  x\n", "| Password: |\n", "pwd: # c\r\n", "pwd= \r\n", "pwd: #abc1\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		at := strings.IndexAny(line, "=:") + 1
		if at == 0 {
			return
		}
		for _, lead := range []int{0, skipSpaces(line[at:], 0)} {
			for _, colon := range []bool{false, true} {
				if got, want := keyLineForm(line, 0, at, lead, colon), keyLineFormRead(line, 0, at, lead, colon); got != want {
					t.Errorf("%q, lead %d, colon %v: form %d, the full read's %d", line, lead, colon, got, want)
				}
			}
		}
	})
}

// EVERY LAYER FITS A BYTE: a value keeps its ranges' layers as uint8
// ([aValue]), and [keyLayer] returns only a layer [escapeLayer] or
// [quoteLayer] gives, or 0. Each is asked at the runs that give its most: one
// whose only set bit is an int's highest, one of every bit set, and, for the
// key, the longest run of backslashes its reach holds before a quote.
//
// Mutation: open quoteLayer at a layer past 192, and a run of every bit set
// reads a layer past a byte.
func TestEveryLayerOfEscapingFitsAByte(t *testing.T) {
	t.Parallel()
	top := 1 << (bits.UintSize - 2)
	run := strings.Repeat(`\`, MaxReach-1)
	for _, c := range []struct {
		name  string
		layer int
	}{
		{"escape after the highest bit", escapeLayer(top)},
		{"escape after every bit", escapeLayer(math.MaxInt)},
		{"quote after the highest bit", quoteLayer(top)},
		{"quote after every bit", quoteLayer(math.MaxInt)},
		{"the key after the longest run", keyLayer(run+`"pwd=x`, len(run)+1, nil)},
	} {
		if c.layer < 0 || c.layer > math.MaxUint8 {
			t.Errorf("%s: layer %d, past a byte's %d", c.name, c.layer, math.MaxUint8)
		}
	}
}

// A STREAM PAST THE TEXT IT REDACTS WHOLE WRITES A VALUE AS SECRETS DOES: a
// text longer than [wholeBytes] is decided by each stage in its window, and
// the stage writes a run's lines each, gutters kept ([ruleStage.writeRun]),
// and a value on one line apart at its string's breaks ([writeRule]). The
// values stand past a filler that puts the key at two offsets in a window.
//
// Mutation: have the stage write a run as one range, or a value at no
// layer, and a row's stream writes a gutter or an escaped break as the value.
func TestAStreamPastWholeTextWritesAValueAsSecretsDoes(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2546, 9))
	fill := strings.Repeat("ok\n", wholeBytes/3)
	for _, text := range []string{
		"12:00:01 password: |\n12:00:01   abc1\n12:00:01   def2\n12:00:01 next: x\n",
		`{"m": "{\"log\": \"password:\n    abc1\nnext: x\"}"}` + "\n",
	} {
		for _, lead := range []string{fill, fill[:len(fill)-stageAdvance/2]} {
			all := lead + text + fill
			want := Secrets(all)
			if strings.Contains(want, "abc1") {
				t.Errorf("%q: Secrets shows the value: %q", text, want[len(lead):len(want)-len(fill)])
				continue
			}
			streamAgrees(t, r, fmt.Sprintf("%q after %d bytes", text, len(lead)), all, want, false)
		}
	}
}

// A LINE IS FLAT ONLY TO A BREAK OF THE FIRST LAYER: the refusal that ends a
// read below a key ([flatLineAt]) ends a line at a real break or a `\n`, and
// leaves any other backslash's line, a deeper layer's break or an escaped
// spacing, to the reader below, which reads it whole. A line of a carriage
// return alone is blank.
//
// Mutation: end the line at any backslash, or call a line of no byte flat,
// and a row reads otherwise.
func TestALineIsFlatOnlyToABreakOfTheFirstLayer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		flat bool
	}{
		{"abc1\nnext", true},
		{`abc1\nnext`, true},
		{"abc1\r\nnext", true},
		{"abc1", true},
		{`abc1\tdef2\nnext`, false},
		{`abc1\r\nnext`, false},
		{`abc1\\nnext`, false},
		{`abc1\\tdef2\\nnext`, false},
		{"\nabc1", false},
		{"\r\nabc1", false},
		{"abc1 def2\n", false},
		{"-abc1\n", false},
		{`"abc1` + "\n", false},
	} {
		if got := flatLineAt(c.text, 0); got != c.flat {
			t.Errorf("%q: flat %v, want %v", c.text, got, c.flat)
		}
	}
}

// AN ESCAPE LAYER IS ESCAPESTEP REPEATED: for every run of backslashes up to
// [MaxReach] of them, none included, and a run of each power of two and one
// less past it, [escapeLayer] is the layer at which undoing a string's
// escaping one layer at a time ([escapeStep]) first leaves the byte after the
// run escaped, or 0 where it never does.
//
// Mutation: count the layer off by one at any run length, or give a run of
// none a layer, and a length reads otherwise.
func TestAnEscapeLayerIsEscapeStepRepeated(t *testing.T) {
	t.Parallel()
	runs := make([]int, 0, MaxReach+128)
	for n := 0; n <= MaxReach; n++ {
		runs = append(runs, n)
	}
	for k := 17; k < 63; k++ {
		runs = append(runs, 1<<k, 1<<k-1)
	}
	for _, n := range runs {
		want := 0
		for layer, left := 1, n; left > 0; layer++ {
			var escapes bool
			if left, escapes = escapeStep(left); escapes {
				want = layer
				break
			}
		}
		if got := escapeLayer(n); got != want {
			t.Errorf("a run of %d backslashes: layer %d, want %d", n, got, want)
		}
	}
}
