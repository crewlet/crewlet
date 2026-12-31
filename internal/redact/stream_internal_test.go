package redact

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"math/rand/v2"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// StreamText is [streamText] for the package's external tests.
var StreamText = streamText

// StageAdvance is [stageAdvance], where a rule's stage's first window's
// decisions end and its next resumes, and StageStep [stageStep], how far its
// first window reads, for the package's external tests.
const (
	StageAdvance = stageAdvance
	StageStep    = stageStep
)

// KeysBytes is [keysBytes], for the package's external tests.
const KeysBytes = keysBytes

// KeysBufferMost is the largest buffer a [Stream]'s keys' stage reads from
// while text is written to it 64 KiB at a time, for the package's external
// tests.
func KeysBufferMost(text []byte) int {
	s, most := NewStream(io.Discard), 0
	for at := 0; at < len(text); at += 64 << 10 {
		_, _ = s.Write(text[at:min(len(text), at+64<<10)])
		if s.p != nil {
			most = max(most, cap(s.p.keys.in.buf))
		}
	}
	_ = s.Close()
	return most
}

// StreamBuffers is the most a [Stream]'s stages allocate to read from
// ([feed.reserve]) where its keys' stage never waits on its claims, for the
// package's external tests: every rule's and claims stage's input at its
// bound, and the keys' stage's doubled from a piece to [keysBytes], under
// twice it summed, each allocation in the runtime's whole 8 KiB pages.
var StreamBuffers = sync.OnceValue(func() int {
	const page = 8 << 10
	p := newPipeline(&endSink{}, true, holdBytes())
	n := 2*keysBytes + (bits.Len(uint(keysBytes/pieceBytes))+1)*page
	for _, f := range p.feeds() {
		if f != &p.keys.in {
			n += (f.bound + page - 1) / page * page
		}
	}
	return n
})

// NewPoisonedStream is [NewStream] with every stage's input poisoned ([feed]),
// for the package's external tests.
func NewPoisonedStream(w io.Writer) *Stream {
	s := NewStream(w)
	s.poison = true
	return s
}

// streamText is a text of about size bytes of every shape a stage carries
// across its window, drawn from r: a token's run through long base64 and
// base64url, a Google token's dots and an SSH certificate's padding, an AWS
// secret's value and its separator's spaces, a password's value through
// escaped breaks and backslashes, an address's user and password, either a
// token or longer than a window, a token run into a key, chains of keys,
// keys' blocks forward and back and on one line, a token's run inside a
// block, values below keys at [MaxReach] and a byte past it, and the words
// and punctuation between them.
// Its lengths run around a reach and around a stage's advance, so what a
// window decides falls on every side of where it ends.
func streamText(r *rand.Rand, size int) string {
	const (
		b64    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		b64url = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
		line   = "MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun"
		begin  = "-----BEGIN RSA PRIVATE KEY-----"
		end    = "-----END RSA PRIVATE KEY-----"
	)
	run := func(alphabet string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	long := func() int {
		switch r.IntN(4) {
		case 0:
			return 20 + r.IntN(200)
		case 1:
			return MaxReach - 600 + r.IntN(1200)
		case 2:
			return stageAdvance - 2000 + r.IntN(4000)
		}
		return r.IntN(3 * stageAdvance)
	}
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	shapes := []func() string{
		func() string { return "sk-" + run(b64url, long()) },
		func() string { return "sk-proj-" + run(b64url, long()) + end },
		func() string {
			return "ya29." + run(b64url, 30) + strings.Repeat(".", long()) + pick("a", " ", end, "")
		},
		func() string { return "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ4In0." + run(b64url, long()) },
		func() string { return "eyJ" + run(b64url, long()) + ".eyJ" + run(b64url, 20) + "." + run(b64url, 10) },
		func() string {
			return "ssh-ed25519-cert-v01@openssh.com " + run(b64, long()) + strings.Repeat("=", r.IntN(5))
		},
		func() string { return "aws_secret_access_key = " + run(b64, long()) },
		func() string {
			return "SessionToken" + strings.Repeat(" ", long()) + pick("= ", "x", "") + run(b64, 50)
		},
		func() string { return "SessionToken\"" + strings.Repeat(" ", long()) + pick("=", "x", "") },
		func() string { return "AKIA" + run("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", 16) },
		func() string { return "crewlet_rt1.Tq0d_8-x.subj.1792927401." + run(b64url, 43) },
		func() string { return "ghp_" + run("abcdefABCDEF0123456789", 36+r.IntN(long()+1)) },
		func() string { return "pwd=" + run(b64, long()) },
		func() string {
			return "https://" + pick("", "tom", "sk-") + run(b64url, r.IntN(2)*long()) + ":" + pick("", "sk-", "p@ss.", "80/", "ab/", "ab/sk-") +
				run(b64url, long()) + pick("@h.example.com/a", "@", ";pwd=x@h", "/x@y", " x@y", end, "")
		},
		func() string {
			return pick("sk-", "ya29.", "ssh-ed25519-cert-v01@openssh.com ", "ghp_") + run(b64url, long()) +
				pick("password", "Pwd_", "aws_session_token", "AWS_SECRET_ACCESS_KEY") + pick("=", ": ", " ", "==") + run(b64, 40)
		},
		func() string {
			return "password: " + run(b64, 10) + `\n` + run(b64, long()) + strings.Repeat(`\`, r.IntN(3)*long()) + pick(`\n"`, `\nabc`, " ", "")
		},
		func() string { return "pwd=x" + strings.Repeat(`\`, long()) + pick(`\n"`, `\nabc`, "x") },
		func() string {
			return "Password:" + strings.Repeat("\n", r.IntN(3)) + strings.Repeat(" ", long()) + "\nhunter2"
		},
		func() string {
			return "password:" + strings.Repeat(" ", long()) + `\n` + strings.Repeat(`\n `, r.IntN(100))
		},
		func() string { return strings.Repeat("pwd= ", 1+r.IntN(2000)) + "x" },
		func() string { return begin + "\n" + strings.Repeat(line+"\n", 1+r.IntN(30)) + end },
		func() string { return `"` + begin + `\n` + strings.Repeat(line+`\n`, 1+r.IntN(30)) + end + `\n"` },
		func() string { return strings.Repeat(line+"\n", 1+r.IntN(40)) + end },
		func() string { return begin + "\n" + run(b64, long()) },
		func() string { return begin + " " + line + " " + line + " " + end },
		func() string { return begin + "\n" + line + "\nsk-" + run(b64url, long()) + "\n" + line + "\n" + end },
		func() string {
			return "sk-AAAAAAAAAAAAAAAAAAAAAAAA Password:\nsk-" + run(b64url, long()) + " \nsk-AAAAAAAAAAAAAAAAAAAAAAAA hunter2\n" + end
		},
		func() string {
			return "Password:" + strings.Repeat("\n", 1+r.IntN(3)) + strings.Repeat(" ", MaxReach-30+r.IntN(60)) + "hunter2"
		},
		func() string { return `echo "Password:" >> f` + "\n" + `echo "hunter2" >> f` },
		func() string { return "| Password: |\n| hunter2 |" },
		func() string { return run(b64, long()) },
		func() string { return run(b64url, long()) },
		func() string { return strings.Repeat(" ", long()) },
		func() string { return strings.Repeat(`\n`, long()/2) },
	}
	words := []string{"the", "a", "file", "pwd", "ok", "done", "{", "}", `"`, ":", "=", "-", "\t", " ", "\n", `\n`, Marker + "api-key]", "-----", "PRIVATE KEY"}
	var b strings.Builder
	for b.Len() < size {
		if r.IntN(3) == 0 {
			for n := r.IntN(40); n > 0; n-- {
				b.WriteString(words[r.IntN(len(words))])
				b.WriteByte(' ')
			}
		} else {
			b.WriteString(shapes[r.IntN(len(shapes))]())
		}
		b.WriteString(pick("\n", `\n`, " ", "", "\n\n", "\t"))
	}
	return b.String()
}

// streamed is text written to a [Stream] in the pieces cuts end, in order.
func streamed(text string, cuts []int) string {
	var out bytes.Buffer
	s := NewStream(&out)
	at := 0
	for _, c := range append(cuts, len(text)) {
		_, _ = s.Write([]byte(text[at:c]))
		at = c
	}
	_ = s.Close()
	return out.String()
}

// parted is where got and want part, and each around it.
func parted(got, want string) string {
	j := 0
	for j < len(got) && j < len(want) && got[j] == want[j] {
		j++
	}
	lo := max(0, j-80)
	return fmt.Sprintf("at byte %d (%d against %d bytes):\n got  …%q…\n want …%q…", j, len(got), len(want),
		got[lo:min(len(got), j+80)], want[lo:min(len(want), j+80)])
}

// staged is text redacted by the stages fed it whole, a piece at a time: what a
// [Stream] writes for it, every stage read past its first window.
//
// Where the text holds no key's armour, no block is read and no claim asked
// of, so the rules over it are all the stages there are: the keys' stage
// writes the text as it is handed it, and the claims are read by nothing.
func staged(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	p := newPipeline(&endSink{w: &b}, strings.Contains(text, keyArmour), holdBytes())
	for at := 0; at < len(text); at += pieceBytes {
		p.write([]byte(text[at:min(len(text), at+pieceBytes)]))
	}
	p.close()
	return b.String()
}

// A TEXT LONGER THAN A WINDOW IS REDACTED BY ITS STAGES AS IT IS WHOLE: fed
// whole, the stages write what [Secrets] writes, every rule's decisions
// trusted only where the window holds what they read, every run read on past
// it, and the keys' blocks read once the rules' claims are decided; so does a
// [Stream] with every stage.
//
// Mutation: trust a value whose end the window read back over backslashes only
// ([ruleStage.trusted]), write a value's backslashes before an escaped break
// ([ruleStage.carryValue]) or at another layer than its key's string's, let
// the keys' stage read a block before the claims are decided
// ([keyStage.step]), or read a token's held dots as its body
// ([ruleStage.carryToken]), and texts here part.
func TestALongTextIsRedactedByItsStagesAsWhole(t *testing.T) {
	t.Parallel()
	// Each text is its own subtest, run beside the others.
	check := func(name, text string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := Secrets(text)
			if got := staged(text); got != want {
				t.Fatalf("%s, %d bytes: the stages wrote another redaction than the passes over it whole %s", name, len(text), parted(got, want))
			}
			if got := streamed(text, nil); got != want {
				t.Fatalf("%s, %d bytes: a stream wrote another redaction than the passes over it whole %s", name, len(text), parted(got, want))
			}
		})
	}
	r := rand.New(rand.NewPCG(1170, 1))
	for i := range 6 {
		check(fmt.Sprintf("text %d", i), streamText(r, wholeBytes+r.IntN(4*stageAdvance)))
	}
	// And the runs whose end a window decides by reading past it, each set
	// at every place a stage's window can end inside or beside it: a
	// password's value whose backslashes an escaped break ends it before or
	// reads on across, a Google token's dots, and a value a reach below its
	// key that runs on past the next window.
	b64 := strings.Repeat("Ab3+", 3*stageStep/4)
	filler := strings.Repeat("the build passed\n", 2*stageStep/17)
	for name, run := range map[string]string{
		"backslashes a break reads on across":     "pwd=x" + strings.Repeat(`\`, 3*stageReach/2) + `\n` + strings.Repeat("!", MaxReach) + "abc ",
		"a string's backslashes a break reads on": `\"pwd=x` + strings.Repeat(`\`, 3*stageReach/2+2) + "n" + strings.Repeat("!", MaxReach) + "abc ",
		"backslashes a break ends it before":      "password: " + strings.Repeat("x", 2*stageStep) + strings.Repeat(`\`, stageStep) + `\n" `,
		"a Google token's dots":                   "ya29." + strings.Repeat("a", 30) + strings.Repeat(".", 3*stageReach/2) + "a ",
		"a value a reach below its key":           "Password:\n" + strings.Repeat(" ", MaxReach-100) + b64 + "\n",
	} {
		for at := stageAdvance - stageReach; at < stageAdvance+stageReach; at += stageReach / 3 {
			check(fmt.Sprintf("%s %d bytes in", name, at), filler[:at]+run+filler)
		}
	}
}

// A SHAPE IS REDACTED ALIKE AT EVERY BYTE A WINDOW CAN END BESIDE IT: the
// shapes whose reads run furthest, each set so the end of the first window of a
// rule's stage and of the keys' stage ([stageAdvance]) falls a byte or two past
// where it is read from, or at it: a run token whose subject is [MaxReach]
// long, an AWS secret's quoted key with nearly that many spaces, a key's block
// read forward from its BEGIN, alone and holding a token's run, and one read
// back from its END. Random texts place none of these to the byte.
// Mutation: take the margin out of [stageReach], look for an armour in the
// keys' window no further than it reads ([keyStage.step]), or keep a block's
// reach behind the writes shorter than a block ([keyReach]).
func TestAShapeIsRedactedAlikeAtEveryByteAWindowCanEndBesideIt(t *testing.T) {
	t.Parallel()
	const (
		line  = "MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun"
		begin = "-----BEGIN RSA PRIVATE KEY-----"
		end   = "-----END RSA PRIVATE KEY-----"
	)
	b64 := strings.Repeat("Ab3+", 16)
	b64url := strings.Repeat("Ab3_x-9Z", stageReach/8)
	// Each shape, and where in it the read that decides it begins.
	shapes := map[string]string{
		"a run token's longest subject": "crewlet_rt1.Tq0d_8-x." + strings.Repeat("s", MaxReach-2) + ".1792927401." + strings.Repeat("S", 43) + " ",
		"an AWS key's quoted spaces":    "SessionToken\"" + strings.Repeat(" ", MaxReach-5) + "= " + b64 + " ",
		"a key's block":                 begin + "\n" + strings.Repeat(line+"\n", 20) + end + "\n",
		"a key's block holding a token": begin + "\n" + line + "\nsk-" + b64url + "\n" + line + "\n" + end + "\n",
		"a key's block read back":       strings.Repeat(line+"\n", 30) + end + "\n",
	}
	filler := strings.Repeat("the build passed ok\n", 2*stageStep/20)
	for name, shape := range shapes {
		from := strings.Index(shape, end)
		if strings.HasPrefix(shape, begin) || !strings.Contains(shape, end) {
			from = 0
		}
		for _, d := range []int{-2, -1, 0} {
			at := stageAdvance + d - from
			text := filler[:at] + shape + filler
			if got, want := staged(text), Secrets(text); got != want {
				t.Errorf("%s, a window's end %d bytes past its start: the stages wrote another redaction than the passes over it whole %s", name, -d, parted(got, want))
			}
		}
	}
}

// A RUN OF BYTES THAT BEGIN NO RUNE IS DECIDED WINDOW BY WINDOW, as any text
// is: invalid UTF-8 longer than a window, each byte of it a place a scan reads
// alone, is written on as the window decides it ([ruleStage.commit]), and what
// stands past it is redacted as in the whole text.
//
// Mutation: move a cut back to where a rune begins over every byte that
// continues one, and a window inside the run decides nothing.
func TestARunOfBytesThatBeginNoRuneIsDecidedWindowByWindow(t *testing.T) {
	t.Parallel()
	filler := strings.Repeat("ok done\n", 2*stageStep/8)
	for _, run := range []string{"\x80", "\xbf\x80\x9f"} {
		text := "pwd=hunter2x9 the build passed\n" + strings.Repeat(run, 3*stageStep/len(run)) +
			"\nsk-" + strings.Repeat("A", 40) + " Password: hunter3x9\n" + filler
		if got, want := staged(text), Secrets(text); got != want {
			t.Errorf("%q a window's length and more: the stages wrote another redaction than the passes over it whole %s", run, parted(got, want))
		}
	}
}

// A TOKEN'S RUN IS READ ON AS ITS PATTERN READS IT ([tokenRunOf]): for every
// rule whose match runs on, and every byte, the byte continues the run past the
// window exactly where the pattern's match goes on through it, a byte the run
// may not end on is held ([tokenRun.held]), and the padding after it is the
// pattern's. Derived from the pattern rather than spelled again, and held to it
// here byte by byte.
//
// Mutation: derive a run from a bounded repeat, or drop the held byte, and a
// rule here parts from its pattern.
func TestATokensRunIsReadOnAsItsPatternReadsIt(t *testing.T) {
	t.Parallel()
	runs := 0
	for _, rule := range rules() {
		if rule.value != nil {
			continue
		}
		run := rule.run
		// A match long enough that its every bound part is behind it:
		// the rule's first match in a long run of its own bytes.
		sample := ruleSample(t, rule)
		if run == nil {
			if loc := rule.pattern.FindStringIndex(sample + strings.Repeat("A", 4*MaxReach)); loc != nil && loc[1]-loc[0] > 2*MaxReach {
				t.Errorf("%s: its match runs on past %d bytes, but no run is read on for it", rule.with, 2*MaxReach)
			}
			continue
		}
		runs++
		anchored := regexp.MustCompile(`^(?:` + rule.pattern.String() + `)`)
		for c := range 256 {
			loc := anchored.FindStringIndex(sample + string([]byte{byte(c)}) + "|")
			if loc == nil {
				t.Fatalf("%s: its sample is no match", rule.with)
			}
			through := loc[1] > len(sample)
			if c == int(run.pad) && run.padMax > 0 {
				continue
			}
			if c == int(run.held) && run.held != 0 {
				if !run.in[c] || through {
					t.Errorf("%s: %q is held, but the pattern reads it as %v", rule.with, rune(c), through)
				}
				continue
			}
			if through != run.in[c] {
				t.Errorf("%s: after its run the pattern's match goes on through %q: %v; the run read on: %v", rule.with, rune(c), through, run.in[c])
			}
		}
	}
	if runs == 0 {
		t.Fatal("no rule's match runs on; the table lost its runs")
	}
}

// ruleSample is a match of rule whose bounded parts are all behind it and whose
// last byte is one its run ends on.
func ruleSample(t *testing.T, rule rule) string {
	t.Helper()
	for _, s := range []string{
		"crewlet_rt1.Tq0d_8-x.subj.1792927401." + strings.Repeat("S", 43),
		"cwl_pat_019948a2-7c1e-7000-8000-0123456789ab_17_" + strings.Repeat("a", 100),
		"ya29." + strings.Repeat("a", 100),
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ4In0." + strings.Repeat("a", 100),
		"1//0g" + strings.Repeat("a", 100), "GOCSPX-" + strings.Repeat("a", 100),
		"sk-proj-" + strings.Repeat("a", 100), "sk-ant-" + strings.Repeat("a", 100), "sk-" + strings.Repeat("a", 100),
		"xoxb-" + strings.Repeat("a", 100), "AKIAABCDEFGHIJKLMNOP", "ASIAABCDEFGHIJKLMNOP",
		"ghp_" + strings.Repeat("a", 100), "github_pat_" + strings.Repeat("a", 100),
		"glpat-" + strings.Repeat("a", 100), "glrt-" + strings.Repeat("a", 100),
		"dop_v1_" + strings.Repeat("a", 100), "doo_v1_" + strings.Repeat("a", 100), "dor_v1_" + strings.Repeat("a", 100),
		"-cert-v01@openssh.com " + strings.Repeat("a", 100),
	} {
		if loc := rule.pattern.FindStringIndex(s); loc != nil && loc[0] == 0 && loc[1] == len(s) {
			return s
		}
	}
	t.Fatalf("%s: no sample is its match whole", rule.with)
	return ""
}

// A VALUE WRITTEN A STRETCH AT A TIME IS WRITTEN AS IT IS WHOLE ([valueWriter]):
// a marker for each piece between its escaped breaks of the layer it was read
// at, the breaks as they stand, however the value is cut: inside a break's
// spelling at any layer, inside the `\r` before one, or between two
// backslashes.
//
// Mutation: hold back no `\r` at a stretch's end, or a run of backslashes cut
// short of its layer, and a cut value is written otherwise.
func TestAValueWrittenAStretchAtATimeIsWrittenAsWhole(t *testing.T) {
	t.Parallel()
	for layer := range 4 {
		for _, value := range []string{
			`abc`, `a\nb`, `a\r\nb`, `\nab\n`, `\r\n\r\n`, `a\\nb`, `a\\\nb`, `\\\\`, `ab\r`, `ab\r\`, `\r\nx\r`, `x\\r\nb`,
			`a\\r\\nb`, `a\\\\nb`, `a\\\\r\\\\nb`, `a\r\\nb`, `a\\r\nb`, `ab\\r\\`, strings.Repeat(`\`, 13) + "n" + strings.Repeat(`\`, 9),
		} {
			var whole strings.Builder
			writeValue(&whole, passwordMarker, value, layer)
			for cut := 0; cut <= len(value); cut++ {
				for cut2 := cut; cut2 <= len(value); cut2++ {
					var b strings.Builder
					w := valueWriter{with: passwordMarker, layer: layer}
					w.write(&b, value[:cut])
					w.write(&b, value[cut:cut2])
					w.write(&b, value[cut2:])
					w.close(&b)
					if b.String() != whole.String() {
						t.Errorf("%q at layer %d cut at %d and %d: written %q, whole %q", value, layer, cut, cut2, b.String(), whole.String())
					}
				}
			}
		}
	}
}

// A VALUE IS WRITTEN APART AT THE BREAKS OF THE LAYER IT WAS READ AT
// ([writeValue]): a break of that layer is written as it stands, its whole
// spelling outside the markers, and a break of another layer is the value's
// text, under one; at layer 0, which a read that knows none hands, the value
// is one piece.
//
// Mutation: write it apart at a break's last backslash and `n` whatever the
// run before them, or at any layer, and a row writes a backslash or a break
// otherwise.
func TestAValueIsWrittenApartAtItsOwnLayersBreaks(t *testing.T) {
	t.Parallel()
	m := passwordMarker
	for _, c := range []struct {
		value string
		layer int
		want  string
	}{
		{`ab\ncd`, 1, m + `\n` + m},
		{`ab\ncd`, 2, m},
		{`ab\ncd`, 0, m},
		{`ab\\ncd`, 1, m},
		{`ab\\ncd`, 2, m + `\\n` + m},
		{`ab\\\ncd`, 1, m + `\n` + m},
		{`ab\\\\ncd`, 3, m + `\\\\n` + m},
		{`ab\\\\ncd`, 2, m},
		{`ab\r\ncd\n`, 1, m + `\r\n` + m + `\n`},
		{`ab\\r\\ncd\\n`, 2, m + `\\r\\n` + m + `\\n`},
		{`ab\r\\ncd`, 1, m},
		{`ab\r\\ncd`, 2, m + `\\n` + m},
		{`\\nab`, 2, `\\n` + m},
		{`ab\\\\\\ncd`, 2, m + `\\n` + m},
	} {
		var b strings.Builder
		writeValue(&b, m, c.value, c.layer)
		if got := b.String(); got != c.want {
			t.Errorf("%q at layer %d: written %q, want %q", c.value, c.layer, got, c.want)
		}
	}
}

// streamHeld is what a pipeline's stages hold between two writes: the buffers
// their inputs are read from, at their capacity, and the runs they read on,
// and beside them the entries they keep (values, edits, claims and blocks,
// the edits a stage hands on at the capacity it keeps for them) at the bytes
// each takes; and the most any one rule's stage holds of input, and of edits;
// and rooms, the room the claims stages keep for the edits they hand on, each
// room counted once however many stages share it ([handedEdits]).
type streamHeld struct {
	text, entries, stageText, stageEdits, rooms int
}

// held is what p's stages hold.
func (p *pipeline) held() streamHeld {
	var h streamHeld
	rooms := map[*[]edit]bool{}
	var walk func(s sink)
	walk = func(s sink) {
		switch st := s.(type) {
		case *ruleStage:
			h.text += cap(st.in.buf) + len(st.run.head) + len(st.run.w.pending)
			h.stageText = max(h.stageText, cap(st.in.buf))
			h.entries += 16*len(st.prior) + capBytes(st.outEdits)
			if st.handed != nil && !rooms[st.handed] {
				rooms[st.handed] = true
				h.rooms += capBytes(*st.handed)
			}
			if st.raw != nil {
				h.entries += editBytes()*len(st.raw.edits) + st.src.list.bytes() + st.src.runs.bytes()
				h.stageEdits = max(h.stageEdits, len(st.raw.edits))
			}
			if st.to != nil {
				walk(st.to)
			}
		case fanout:
			for _, r := range st {
				walk(r)
			}
		}
	}
	walk(p.rules)
	h.text += cap(p.carry)
	if p.keys != nil {
		walk(p.claims)
		h.text += cap(p.keys.in.buf)
		h.entries += 16*(len(p.keys.pending)+len(p.keys.forward)) + 8*len(p.keys.closed) + 32*(len(p.keys.early)+len(p.keys.beginsEarly)) + 16*len(p.keys.decided)
	}
	h.entries += h.rooms
	return h
}

// A STREAM HOLDS NO MORE THAN ITS STAGES' WINDOWS, whatever the text and
// however it is cut: each rule's stage a buffer no larger than [streamWindow]
// and edits no more than the markers that fit in it, all together no more
// than [streamBound] derives between every two writes, and, closing, one
// window at a time. Over texts of every shape, the densest entries (a JSON Web
// Token every fifteen bytes), values that run on past a window (one of escaped
// breaks), and runs a stage counts rather than holds, each a MiB long; texts
// held past the windows are TestNoTextHoldsAStreamPastItsWindowsAndItsHold's.
// Mutation: hand output a step at a time ([ruleStage.pass]), write counted runs
// at once ([ruleStage.repeat]), grow a buffer past its bound ([feed.reserve]),
// free one past the next stage's close ([ruleStage.close]), keep edits behind
// the resume ([rawMap.prune]), or give each claims stage a room ([newPipeline]).
func TestAStreamHoldsNoMoreThanItsStagesWindows(t *testing.T) {
	t.Parallel()
	boundText, boundEntries := streamBound()
	marker := longestMarker()
	boundEdits := (stageStep+pieceBytes+2*marker)/15 + 1
	r := rand.New(rand.NewPCG(1170, 2))
	// Each stage trails its input by a step, so a text reaches the last of
	// them only past the stages' steps together: each text runs some steps
	// past that.
	size := (len(rules()) + 3) * stageStep
	dense := func(unit string) string { return strings.Repeat(unit, size/len(unit)) }
	texts := map[string]string{
		"every shape": streamText(r, size),
		"jwts":        dense("eyJaaaaaaaa.eyJaaaaaaaa.!"),
		"values a reach below their keys": dense("Password:\n" + strings.Repeat(" ", MaxReach-100) +
			strings.Repeat("Ab3+", stageStep/2) + "\n"),
		"a Google token's dots": "ya29." + strings.Repeat("a", 30) + strings.Repeat(".", 1<<20) + " \n" +
			dense("the build passed\n")[:1<<20],
		"backslashes a break ends a value before": "pwd=x" + strings.Repeat(`\`, 1<<20) + `\n" ` + "\n" +
			dense("the build passed\n")[:1<<20],
		"a value of escaped breaks": "pwd=x" + strings.Repeat(`\n`, 1<<20) + " \n" + dense("the build passed\n")[:1<<20],
	}
	for name, text := range texts {
		s := NewStream(io.Discard)
		var most streamHeld
		closing := -1
		for at := 0; at < len(text); {
			n := 1 + r.IntN(64<<10)
			_, _ = s.Write([]byte(text[at:min(len(text), at+n)]))
			at += n
			if s.p == nil {
				continue
			}
			if closing < 0 {
				closing = 0
				atEnd(s.p, func(p *pipeline) { closing = p.buffered() })
			}
			h := s.p.held()
			most = most.atLeast(h)
		}
		_ = s.Close()
		if closing > streamWindow() {
			t.Errorf("%s: as the last stage closed, the stages held %d KiB of buffers, more than one window: each closed holding its input", name, closing>>10)
		}
		switch {
		case most.stageText > streamWindow():
			t.Errorf("%s: a stage held %d bytes of its input, past the %d of its window", name, most.stageText, streamWindow())
		case most.stageEdits > boundEdits:
			t.Errorf("%s: a stage kept %d edits, past the %d markers that fit past where it resumes", name, most.stageEdits, boundEdits)
		case most.rooms > editBytes()*handedEdits():
			t.Errorf("%s: the claims stages kept %d KiB of room for the edits they hand on, past the %d KiB of the one room they share", name, most.rooms>>10, editBytes()*handedEdits()>>10)
		case most.text > boundText || most.entries > boundEntries:
			t.Errorf("%s: the stages held %d bytes of text and %d of entries, past the %d and %d derived", name, most.text, most.entries, boundText, boundEntries)
		}
		t.Logf("%s: held %d KiB of text, %d KiB of entries; a stage at most %d KiB and %d edits; %d KiB at the last close", name, most.text>>10, most.entries>>10, most.stageText>>10, most.stageEdits, closing>>10)
	}
	t.Logf("bound: %d KiB of text, %d KiB of entries; a stage %d KiB and %d edits", boundText>>10, boundEntries>>10, streamWindow()>>10, boundEdits)
}

// atLeast is the most of m and h, figure by figure.
func (m streamHeld) atLeast(h streamHeld) streamHeld {
	return streamHeld{max(m.text, h.text), max(m.entries, h.entries), max(m.stageText, h.stageText),
		max(m.stageEdits, h.stageEdits), max(m.rooms, h.rooms)}
}

// THE END WRITES A MARKER WITHOUT ALLOCATING ([endSink]): a string longer than
// its scratch, and a run of one byte, to a writer with no WriteString of its
// own, each a write or a few of what it copies to its scratch.
//
// Mutation: write a string through io.WriteString, which copies it to the
// heap for such a writer, and every marker allocates.
func TestTheEndWritesAMarkerWithoutAllocating(t *testing.T) {
	e := &endSink{w: struct{ io.Writer }{io.Discard}}
	marker := strings.Repeat(passwordMarker, 40)
	if n := testing.AllocsPerRun(100, func() { e.putString(marker) }); n != 0 {
		t.Errorf("writing a marker of %d bytes allocated %v times", len(marker), n)
	}
	if n := testing.AllocsPerRun(100, func() { e.putRepeat('*', 2000) }); n != 0 {
		t.Errorf("writing a run of 2000 bytes allocated %v times", n)
	}
}

// buffered is the capacity of every buffer p's stages read from.
func (p *pipeline) buffered() int {
	n := cap(p.carry)
	for _, f := range p.feeds() {
		n += cap(f.buf)
	}
	return n
}

// closeProbe is a stage that calls at as it is closed, before it closes.
type closeProbe struct {
	sink
	at func()
}

func (c closeProbe) close() {
	c.at()
	c.sink.close()
}

// atEnd calls at with p as the last of p's stages closes its end, every stage
// having stepped through the rest of its input.
func atEnd(p *pipeline, at func(*pipeline)) {
	for st, ok := p.rules.(*ruleStage); ok; st, ok = st.to.(*ruleStage) {
		if _, last := st.to.(*endSink); last {
			st.to = closeProbe{st.to, func() { at(p) }}
			return
		}
	}
}

// A STREAM HANDS ITS STAGES THE SAME PIECES HOWEVER THE TEXT IS CUT: after
// every write, its stages have been handed the text up to the last offset
// that is a multiple of [pieceBytes] and no further, a piece of exactly that
// length at a time, and the stream carries the rest ([pipeline.feed]); and
// every later stage has taken as many stretches, to the same end, each at most
// a piece and a marker ([pieceBytes]). So where each stage's input ends when
// it is handed a piece, and what it holds when it steps, is the text's alone,
// whether it arrives a byte at a time, in pieces of any size, or whole.
//
// Mutation: cut each write into pieces from the write's own start
// ([pipeline.feed]), and the stages are handed other stretches; or have a
// stage hand on its input two pieces at a time ([ruleStage.pass]), and longer.
func TestAStreamHandsItsStagesTheSamePiecesHoweverTheTextIsCut(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1170, 6))
	text := streamText(r, wholeBytes+5*pieceBytes+r.IntN(pieceBytes))
	taken := func(p *pipeline) (got [][2]int) {
		for _, f := range p.feeds() {
			got = append(got, [2]int{f.end, f.takes})
			if f.largest > pieceBytes+longestMarker() {
				t.Fatalf("a stage took a stretch of %d bytes, past a piece and a marker", f.largest)
			}
		}
		return got
	}
	var first [][2]int
	for _, most := range []int{1, 4 << 10, pieceBytes - 1, pieceBytes + 1, 3 * pieceBytes, len(text)} {
		var out bytes.Buffer
		s := NewStream(&out)
		written := 0
		for written < len(text) {
			n := min(len(text)-written, 1+r.IntN(most))
			_, _ = s.Write([]byte(text[written : written+n]))
			written += n
			if s.p == nil {
				continue
			}
			handed := written - written%pieceBytes
			for name, in := range map[string]*feed{"the keys' stage": &s.p.keys.in, "the first claims stage": &s.p.claims.in} {
				if in.end != handed {
					t.Fatalf("pieces of at most %d bytes, %d written: %s was handed %d bytes, not the %d up to the last multiple of a piece", most, written, name, in.end, handed)
				}
				if in.takes*pieceBytes != in.end {
					t.Fatalf("pieces of at most %d bytes, %d written: %s took %d stretches for %d bytes, not pieces of %d", most, written, name, in.takes, in.end, pieceBytes)
				}
			}
			if len(s.p.carry) != written-handed {
				t.Fatalf("pieces of at most %d bytes, %d written: the stream carries %d bytes, not the %d past the last multiple of a piece", most, written, len(s.p.carry), written-handed)
			}
		}
		if got := taken(s.p); first == nil {
			first = got
		} else if !slices.Equal(got, first) {
			t.Fatalf("pieces of at most %d bytes: the stages took (end, stretches) %v, where a byte at a time they took %v", most, got, first)
		}
		_ = s.Close()
		if got, want := out.String(), Secrets(text); got != want {
			t.Fatalf("pieces of at most %d bytes: %s", most, parted(got, want))
		}
	}
}

// A STAGE HANDS ON AT MOST A PIECE AND A MARKER HOWEVER DENSE ITS MATCHES
// ([ruleStage.replace]): every rule's shortest text, and a key's block,
// written back to back and a byte apart over two pieces to rule stages
// that keep no edit map, as every stream's but a piece stream's, takes no
// stretch past a piece and a marker in any stage, so every input stays within
// its bound. Closed, a stage decides all it holds in one step, the most it
// can write at once.
//
// Mutation: hand on a replacement at a piece only where the stage keeps an
// edit map, and the stage after a match written back to back takes it all.
func TestAStageHandsOnAPieceAndAMarkerHoweverDenseItsMatches(t *testing.T) {
	t.Parallel()
	for _, rt := range ruleTexts(t) {
		for _, sep := range []string{"", " "} {
			unit := rt.text + sep
			text := []byte(strings.Repeat(unit, 2*pieceBytes/len(unit)+1))
			p := newPipeline(&endSink{w: io.Discard}, false, holdBytes())
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s, %q apart by %q: %v", rt.with, rt.text, sep, r)
					}
				}()
				for at := 0; at < len(text); at += pieceBytes {
					p.write(text[at:min(len(text), at+pieceBytes)])
				}
				p.close()
			}()
			for i, f := range p.feeds() {
				if f.largest > pieceBytes+longestMarker() {
					t.Fatalf("%s, %q apart by %q: stage input %d took a stretch of %d bytes, past a piece and a marker (%d)",
						rt.with, rt.text, sep, i, f.largest, pieceBytes+longestMarker())
				}
			}
		}
	}
}

// AN EDIT IS COUNTED AT ITS OWN SIZE: the bound's term for one is what an
// edit takes, and an edit is the five ints that term was argued for, so a
// field added to it turns this red even where the bound's slack would hide it.
//
// Mutation: count an edit at 32 bytes.
func TestAnEditIsCountedAtItsOwnSize(t *testing.T) {
	t.Parallel()
	if got, want := editBytes(), int(unsafe.Sizeof(edit{})); got != want || got != 5*strconv.IntSize/8 {
		t.Errorf("the bound counts an edit at %d bytes; it takes %d, five ints %d", got, want, 5*strconv.IntSize/8)
	}
	e := reflect.TypeFor[edit]()
	if e.NumField() != 5 {
		t.Errorf("an edit has %d fields; the bound counts five", e.NumField())
	}
	for i := range e.NumField() {
		if f := e.Field(i); f.Type.Kind() != reflect.Int {
			t.Errorf("an edit's %s is %s; the bound counts every field an int", f.Name, f.Type)
		}
	}
}

// A STAGE'S INPUT IS HELD TO ITS BOUND ([feed.reserve]): a put that fits what
// it holds within the bound is taken, and one a byte past it, or of any length
// a sum would wrap, is refused before a buffer is sized for it.
//
// Mutation: drop the guard, and the puts past the bound are allocated for.
func TestAStagesInputIsHeldToItsBound(t *testing.T) {
	t.Parallel()
	const bound = 128
	for name, tc := range map[string]struct {
		held, n int
		refused bool
	}{
		"at the bound":           {held: 100, n: 28},
		"a byte past the bound":  {held: 100, n: 29, refused: true},
		"past it alone":          {n: bound + 1, refused: true},
		"of a length that wraps": {held: 1, n: math.MaxInt, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &feed{bound: bound}
			f.put(make([]byte, tc.held))
			// Refused by the guard, never by a slice's bounds after it.
			refused := func() (refused bool) {
				defer func() {
					p := recover()
					_, slice := p.(runtime.Error)
					refused = p != nil && !slice
				}()
				_ = f.reserve(tc.n)
				return false
			}()
			if refused != tc.refused {
				t.Errorf("a put of %d bytes beside %d held, bound %d: refused %v, want %v", tc.n, tc.held,
					bound, refused, tc.refused)
			}
			if len(f.buf) > bound {
				t.Errorf("the input's buffer is %d bytes, past its bound of %d", len(f.buf), bound)
			}
		})
	}
}

// TestEveryStagesInputIsBoundWithinFeedMost holds [feedMost] to what it
// restates, the larger of a rule's stage's bound and the keys' stage's at the
// stream's own hold, and every input of every kind of pipeline within it, its
// growth too; and a feed given a bound past it refuses to make a buffer that
// large.
//
// Mutation: set feedMost below a real bound, or drop the check before the
// buffer is made, and a case goes red.
func TestEveryStagesInputIsBoundWithinFeedMost(t *testing.T) {
	t.Parallel()
	if want := max(stageBytes(), keysBytes+holdBytes()); feedMost != want {
		t.Errorf("feedMost is %d, but the largest bound a stage's input is given is %d", feedMost, want)
	}
	for name, p := range map[string]*pipeline{
		"plain":           newPipeline(&endSink{}, true, holdBytes()),
		"without keys":    newPipeline(&endSink{}, false, holdBytes()),
		"of pieces":       newPipeline(&endSink{pieces: &pieceMap{}}, true, holdBytes()),
		"at a test's own": newPipeline(&endSink{}, true, 256<<10),
	} {
		for _, f := range p.feeds() {
			if f.bound > feedMost || f.grow > feedMost {
				t.Errorf("%s: an input bound to %d, growing to %d, past feedMost of %d", name, f.bound, f.grow, feedMost)
			}
		}
	}
	f := &feed{bound: feedMost + 1}
	refused := func() (refused bool) {
		defer func() {
			_, ok := recover().(*pastBound)
			refused = ok
		}()
		_ = f.reserve(feedMost + 1)
		return false
	}()
	if !refused || len(f.buf) > feedMost {
		t.Errorf("a feed bound past feedMost made a buffer of %d bytes (refused %v)", len(f.buf), refused)
	}
}

// TestAStreamAnswersAStageRunPastItsBoundAsItsError holds every kind of
// stream to answering a stage's input run past its bound as [ErrStageBound]
// from the Write or Close that met it and every call after, never as a
// panic, so a broken geometry fails the one text's stream and not the
// process that redacts it. Each stream is driven past bounds shrunk to what
// its inputs hold.
func TestAStreamAnswersAStageRunPastItsBoundAsItsError(t *testing.T) {
	t.Parallel()
	line := []byte("the quick brown fox jumps over the lazy dog\n")
	// Past the length a text is redacted whole, and past what a live stream
	// holds unsettled, so each write reaches the stages; not a whole number
	// of pieces, so Close has a rest to hand them.
	text := bytes.Repeat(line, (wholeBytes+2*liveHeldBytes)/len(line)+1)
	if len(text)%pieceBytes == 0 {
		t.Fatalf("the text is %d whole pieces, so Close hands the stages nothing", len(text)/pieceBytes)
	}
	for name, open := range map[string]func() *Stream{
		"plain": func() *Stream { return NewStream(io.Discard) },
		"live":  func() *Stream { return NewLiveStream(io.Discard) },
		"piece": func() *Stream { return NewPieceStream(discardPieces{}) },
	} {
		for via, past := range map[string]func(*Stream) error{
			"Write": func(s *Stream) error {
				_, err := s.Write(text)
				return err
			},
			"Close": (*Stream).Close,
		} {
			t.Run(name+"/"+via, func(t *testing.T) {
				t.Parallel()
				s := open()
				if _, err := s.Write(text); err != nil {
					t.Fatalf("the first write: %v", err)
				}
				if s.p == nil {
					t.Fatal("the first write built no stages")
				}
				for _, f := range s.p.feeds() {
					f.bound = f.end - f.base + f.staged
				}
				var err error
				func() {
					defer func() {
						if p := recover(); p != nil {
							t.Fatalf("%s past a stage's bound panicked: %v", via, p)
						}
					}()
					err = past(s)
				}()
				if !errors.Is(err, ErrStageBound) {
					t.Fatalf("%s past a stage's bound answered %v, want %v", via, err, ErrStageBound)
				}
				if _, err := s.Write(line); !errors.Is(err, ErrStageBound) && !errors.Is(err, errStreamClosed) {
					t.Errorf("a write after it answered %v, want %v", err, ErrStageBound)
				}
				if err := s.Close(); !errors.Is(err, ErrStageBound) {
					t.Errorf("Close after it answered %v, want %v", err, ErrStageBound)
				}
			})
		}
	}
}

// panickingWriter panics with what it holds at its first write.
type panickingWriter struct{ with any }

func (w panickingWriter) Write([]byte) (int, error) { panic(w.with) }

// TestAStreamLetsAnyOtherPanicGoOn holds a stream's methods to recovering
// only a stage run past its bound: any other panic is no state the stream
// can answer for, so it goes on to the caller as it was raised.
func TestAStreamLetsAnyOtherPanicGoOn(t *testing.T) {
	t.Parallel()
	own := errors.New("the writer's own panic")
	text := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\n"), 2*wholeBytes/44)
	s := NewStream(panickingWriter{with: own})
	got := func() (p any) {
		defer func() { p = recover() }()
		if _, err := s.Write(text); err != nil {
			t.Fatalf("the write: %v", err)
		}
		_ = s.Close()
		return nil
	}()
	if err, ok := got.(error); !ok || !errors.Is(err, own) {
		t.Errorf("a stream whose writer panicked with %v let %v (%T) go on", own, got, got)
	}
}
