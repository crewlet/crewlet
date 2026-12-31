package redact

import (
	"bytes"
	"math/rand/v2"
	"regexp/syntax"
	"strings"
	"testing"
	"unicode"
)

// keyValue is the value every joined text names: forty characters, so an AWS
// secret's key takes it whatever it holds ([awsSecretWhole]).
const keyValue = "Xk9Q2vL8wR4tY7uIXk9Q2vL8wR4tY7uIXk9Q2vL8"

// keyedText is a key as a text writes it, what of it the rule's match begins with,
// and the separators its rule reads after it.
type keyedText struct {
	text, spelling string
	separators     []string
}

// keyedTexts is every key every rule with a value reads, as written: each AWS
// secret's spelling after its prefix and first letter, which its rule does not
// read, and each password key in three cases.
func keyedTexts(t *testing.T) []keyedText {
	t.Helper()
	var all []keyedText
	for _, k := range awsSecretKeys {
		for _, s := range keySpellings(k.key) {
			prefix := "aws_s"
			if unicode.IsUpper(rune(s[0])) {
				prefix = "AWS_S"
			}
			all = append(all, keyedText{prefix + s, s, []string{"=", " ", ": ", `":"`}})
		}
	}
	for _, w := range passwordKeys {
		for _, s := range []string{w, strings.ToUpper(w[:1]) + w[1:], strings.ToUpper(w)} {
			all = append(all, keyedText{s, s, []string{"=", ": ", ":=", " = ", "=>", "_="}})
		}
	}
	return all
}

// A TOKEN ENDS WHERE A KEY IT RAN INTO BEGINS ([keyCut]): every token's rule,
// joined to every key every rule with a value reads and each of its
// separators, leaves the value redacted, the key and separator as written,
// and the token's bytes before the key redacted; and a stream, cut anywhere
// about the key or a byte at a time, and a live stream flushed after every
// piece, write what [Secrets] does. The tokens and the keys are the table's
// own, so a rule added to either is held here.
//
// Mutation: return end from [cutToken], and every value here is published.
func TestATokenEndsWhereAKeyItRanIntoBegins(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2399, 1))
	keys := keyedTexts(t)
	tokens := 0
	for _, rl := range rules() {
		if rl.value != nil {
			continue
		}
		tokens++
		sample := ruleSample(t, rl)
		for ki, k := range keys {
			for si, sep := range k.separators {
				text := "x " + sample + k.text + sep + keyValue + " end"
				got := Secrets(text)
				if strings.Contains(got, keyValue) {
					t.Errorf("%s then %q%q: its value published: %q", rl.with, k.text, sep, got)
					continue
				}
				if !strings.Contains(got, k.spelling) {
					t.Errorf("%s then %q%q: its key not left for its rule: %q", rl.with, k.text, sep, got)
				}
				if strings.Contains(got, sample[len(sample)-16:]) {
					t.Errorf("%s then %q%q: the token published: %q", rl.with, k.text, sep, got)
				}
				if s := streamed(text, []int{r.IntN(len(text) + 1)}); s != got {
					t.Errorf("%s then %q%q, streamed: %s", rl.with, k.text, sep, parted(s, got))
				}
				if ki%7 != 0 || si != 0 {
					continue
				}
				at := 2 + len(sample)
				for c := at - keyHeads().reach - 2; c <= at+len(k.text)+len(sep)+2; c++ {
					if s := streamed(text, []int{c}); s != got {
						t.Fatalf("%s then %q%q, streamed cut at %d: %s", rl.with, k.text, sep, c, parted(s, got))
					}
				}
				var out bytes.Buffer
				live := NewLiveStream(&out)
				for i := range len(text) {
					_, _ = live.Write([]byte{text[i]})
					_, _, _ = live.Flush()
				}
				_ = live.Close()
				if out.String() != got {
					t.Errorf("%s then %q%q, live a byte at a time: %s", rl.with, k.text, sep, parted(out.String(), got))
				}
			}
		}
	}
	if tokens < 10 {
		t.Fatalf("%d token rules in the table; the test reads it wrong", tokens)
	}
}

// A TOKEN'S RUN ENDS AT A KEY WHEREVER A STAGE'S WINDOW ENDS: a run read on
// across windows ([ruleStage.carryToken]) reads no further than the window
// decides, so it holds back its last bytes, and a key beginning among them or
// at the window's end ends it as it ends the whole text's match. The key
// begins about the second and third windows' ends, the first a run is carried
// in, in a token of each kind of run: a plain one, a Google token's (its dots
// held) and an SSH certificate's (its padding a separator). A reach of line
// breaks after it keeps each window whole.
//
// Mutation: return limit from [ruleStage.carryToken] while the run runs on,
// and a key the window ends inside panics its stage.
func TestATokenRunEndsAtAKeyWhereverAWindowEnds(t *testing.T) {
	t.Parallel()
	reach := keyHeads().reach
	tail := strings.Repeat("\n", stageReach)
	for _, head := range []string{"sk-", "ya29.", "ssh-ed25519-cert-v01@openssh.com "} {
		for _, edge := range []int{2 * stageAdvance, 3*stageAdvance - reach} {
			for _, d := range []int{-reach, -1, 0} {
				body := strings.Repeat("a", edge+d-len(head))
				keys := []string{"password="}
				if head == "sk-" {
					keys = append(keys, "aws_session_token ")
				}
				for _, key := range keys {
					text := head + body + key + keyValue + " end" + tail
					want := Secrets(text)
					if strings.Contains(want, keyValue) {
						t.Fatalf("%s with %q at %d: its value published", head, key, edge+d)
					}
					if got := streamed(text, nil); got != want {
						t.Fatalf("%s with %q at %d, streamed: %s", head, key, edge+d, parted(got, want))
					}
				}
			}
		}
	}
}

// A KEY ITS RULE WOULD NOT READ AFTER A MARKER DOES NOT CUT ITS TOKEN: one
// closed by a quote reads, once the token before it is a marker, as a name in a
// string the key is not its own ([quotedElsewhere]), so the cut would publish
// the key and leave its value as it was; the token is redacted whole.
//
// Mutation: read the key in [keyMatchesAt] with no refusal, as the whole text
// reads it where its name runs back to the string's quote, and the key is
// published.
func TestAKeyItsRuleRefusesAfterAMarkerDoesNotCutItsToken(t *testing.T) {
	t.Parallel()
	text := `{"sk-` + strings.Repeat("a", 40) + `password": "` + keyValue + `"}`
	got := Secrets(text)
	if strings.Contains(got, "password") {
		t.Fatalf("the key published from a token it did not end: %q", got)
	}
}

// NO TOKEN'S CLASS HOLDS A SEPARATOR: the bytes a token's match can end in,
// within the reach a key it ran into spans ([keyHeads]), are ASCII and none of
// what a key's separator or the quotes of its close are written in. That is
// what makes [keyCut] sound: a key's rule matches its separator, so a key
// that begins inside a token and is read by its rule runs past the token's
// end, and the token's bytes it publishes are the key's spelling and no more.
// A token's padding ([tokenRun.pad]) may be one, and is read past
// ([cutToken]).
//
// Mutation: add `=` or `:` to a token's class, and this fails.
func TestNoTokenClassHoldsASeparator(t *testing.T) {
	t.Parallel()
	const separators = ":= \t\n\r\f\v\\\"'`"
	reach := keyHeads().reach
	for _, rl := range rules() {
		if rl.keyed == addressRule() {
			// What opens an address is a separator itself.
			continue
		}
		if rl.value != nil {
			if rl.keyHead == nil || rl.keyed == nil && rl.keyAt == nil {
				t.Errorf("%s: a rule with a value and no key head to cut a token at", rl.with)
			}
			continue
		}
		re, err := syntax.Parse(rl.pattern.String(), syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		subs := []*syntax.Regexp{re}
		if re.Op == syntax.OpConcat {
			subs = re.Sub
		}
		last := subs[len(subs)-1]
		if last.Op == syntax.OpRepeat && last.Sub[0].Op == syntax.OpLiteral && rl.run != nil && rl.run.padMax == last.Max && rl.run.pad == byte(last.Sub[0].Rune[0]) {
			subs = subs[:len(subs)-1]
		}
		checked := 0
		for i, dist := len(subs)-1, 0; i >= 0 && dist < reach; i-- {
			walkBytes(subs[i], func(lo, hi rune) {
				checked++
				if hi >= 0x80 {
					t.Errorf("%s: %v ends a match in a byte past ASCII", rl.with, subs[i])
				}
				for _, c := range separators {
					if lo <= c && c <= hi {
						t.Errorf("%s: %v ends a match in %q, which a separator is written in", rl.with, subs[i], c)
					}
				}
			})
			dist += minBytes(subs[i])
		}
		if checked == 0 {
			t.Errorf("%s: no byte its match ends in was read", rl.with)
		}
	}
}

// walkBytes calls f with each range of runes re's literals and classes take.
func walkBytes(re *syntax.Regexp, f func(lo, hi rune)) {
	switch re.Op {
	case syntax.OpLiteral:
		for _, c := range re.Rune {
			f(c, c)
		}
	case syntax.OpCharClass:
		for i := 0; i < len(re.Rune); i += 2 {
			f(re.Rune[i], re.Rune[i+1])
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		f(0, unicode.MaxRune)
	}
	for _, sub := range re.Sub {
		walkBytes(sub, f)
	}
}

// minBytes is the fewest bytes re matches.
func minBytes(re *syntax.Regexp) int {
	n := 0
	switch re.Op {
	case syntax.OpLiteral:
		return len(string(re.Rune))
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return minBytes(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * minBytes(re.Sub[0])
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			n += minBytes(sub)
		}
	case syntax.OpAlternate:
		n = minBytes(re.Sub[0])
		for _, sub := range re.Sub[1:] {
			n = min(n, minBytes(sub))
		}
	}
	return n
}

// A LIVE VIEW HOLDS A KEY A TOKEN RAN INTO UNTIL ITS SEPARATOR COMES: a
// password's key may wait for its separator across line breaks, and once it
// comes the token ends at the key ([keyCut]), so a line whose token holds a
// key with nothing but whitespace after it is held back ([pendingInToken]),
// though the text as the password's rule reads it shows no key there. A live
// stream flushed after every byte writes what [Secrets] does, the value never
// shown on the way.
//
// Mutation: drop the hold from [holding], and the value is shown.
func TestALiveViewHoldsAKeyATokenRanIntoUntilItsSeparator(t *testing.T) {
	t.Parallel()
	for _, head := range []string{"sk-", "GOCSPX-", "glpat-", "xoxb-", "ya29."} {
		for _, gap := range []string{"\n", "\n\n", " \n ", "_\n"} {
			text := "x " + head + "a-b-c-d-e-f-g-h-i-j-k-" + "password" + gap + "= " + keyValue + "\nmore\n"
			want := Secrets(text)
			if strings.Contains(want, keyValue) {
				t.Fatalf("%s with %q: its value published whole", head, gap)
			}
			var out bytes.Buffer
			live := NewLiveStream(&out)
			for i := range len(text) {
				_, _ = live.Write([]byte{text[i]})
				_, _, _ = live.Flush()
			}
			_ = live.Close()
			if out.String() != want {
				t.Errorf("%s with %q, live: %s", head, gap, parted(out.String(), want))
			}
		}
	}
}

// A CUT PUBLISHES NO MORE OF A TOKEN THAN A KEY'S SPELLING ([cutToken]): of
// every token the table makes, joined to every key and separator, no byte
// before the key is published and the value is redacted; and an exact-length
// token whose own last bytes spell the head of a key a separator follows, an
// AWS key's id and a run token's signature, publishes that head and not the
// byte before it.
//
// Mutation: cut a token where [keyCut]'s reach begins rather than where the
// key does, and this fails.
func TestACutPublishesNoMoreOfATokenThanAKeysSpelling(t *testing.T) {
	t.Parallel()
	for _, rl := range rules() {
		if rl.value != nil {
			continue
		}
		sample := ruleSample(t, rl)
		for _, k := range keyedTexts(t) {
			for _, sep := range k.separators {
				got := Secrets("x " + sample + k.text + sep + keyValue + " end")
				if strings.Contains(got, keyValue) || strings.Contains(got, sample[len(sample)-4:]) {
					t.Errorf("%s then %q%q: more published than the key: %q", rl.with, k.text, sep, got)
				}
			}
		}
	}
	for _, c := range []struct {
		name, head, tail string
		published        int
	}{
		{"an AWS key's id", "AKIA" + strings.Repeat("Q", 9) + "PASSWOR", "D=", len("PASSWOR")},
		{"a run token's signature", "crewlet_rt1.Tq0d_8-x.subj.1792927401." + strings.Repeat("S", 27) + "secret_access_ke", "y=", len("ecret_access_ke")},
	} {
		got := Secrets("x " + c.head + c.tail + keyValue + " end")
		head := c.head[len(c.head)-c.published:]
		if strings.Contains(got, keyValue) || !strings.Contains(got, "]"+head+c.tail) {
			t.Errorf("%s: not its key's head alone published, its value redacted: %q", c.name, got)
		}
	}
}
