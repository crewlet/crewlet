package redact_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// laterLineWraps are a line's wrapping, opening and closing: strings,
// concatenations, logged JSON, an echo, a list, a table, a quote, a reader's
// number, a timestamp, a diff, a comment.
var laterLineWraps = [][2]string{
	{`"`, `\n" +`}, {`"`, `\n",`}, {`"`, `"`}, {`"`, `" +`}, {`{"text": "> `, `"}`}, {`{"text": "> `, `\n"}`},
	{`{"log": "`, `"}`}, {`{"log": "`, `\n"}`}, {`echo "`, `" >> k`}, {`echo "`, `"`}, {`echo "`, `\n" >> k`},
	{`- "`, `"`}, {`- "`, `\n"`}, {`| `, ` |`}, {`| `, ``}, {`> `, ``}, {`  `, ``}, {`1. `, ``}, {`# `, ``},
	{``, ``}, {`    10→`, ``}, {`+`, ``}, {`2026-11-21T10:00:00Z `, ``}, {`"`, `\n"`}, {`'`, `\n'`},
}

var (
	laterLineKeys = []string{
		`Password:`, `password:`, `passwd: `, `pwd=`, `Password: `, `password="`, `"password": "`, `PASSWORD=`,
		`Retype password:`, `db_password: `, `Password:\n`, `password = `, `Enter password`, `> Password:`,
	}
	laterLineKeyTails = []string{
		``, ``, ` `, `\n"`, `\n" +`, `\n",`, `\n"}`, `\n`, `\n\n`, `\r\n"`, `"`, `" >> k`, `"}`, ` |`,
		`\n" >> k`, `\n"\n"}`, `\n\"`, `\n"\n- "`, `\n"\necho "`, `\n" + "`, `\n\n"`, `\\n`, `\n"\n"`,
	}
	laterLineLeads = []string{`q8Zr4TfL2w== `, `user=bob `, `> `, `"`, `{"a": 1} `, `ok; `}
)

// laterLineTexts is n texts, each one or two keys whose value a line below may
// give (a key's line whose pieces hold no value, its wrapping's lines between,
// a value on a later line in the same or another wrapping), and the texts
// that showed such a value as they settled.
func laterLineTexts(n int) []string {
	texts := []string{
		"{\"text\": \"> Password:\\n\"\\n\"}\n- \"passwd: \n- \"hunter2x9\\n\"}\n",
		"\"passwd: \\n\"hunter2x9\nhunter2x9\" >> k\necho \"Password:\\n\"\\necho \"\necho \"hunter2x9\"}\n| Password:\n  hunter2x9\"}\n| Password:\n",
		"{\"text\": \"> Password:\\n\"\\n\"}\n- \"hunter2x9\"}\n",
		"echo \"Password:\\n\"\\necho \"\necho \"hunter2x9\"}\n",
		"{\"log\": \"passwd: \\n\"\\n\"\\n\"}\n{\"log\": \"placeholder9x\\n\"}\n\n",
	}
	r := rand.New(rand.NewPCG(1819, 1778))
	pick := func(s []string) string { return s[r.IntN(len(s))] }
	value := func() string {
		return pick([]string{"hunter2x9", "Xy7!pq9Lm", "placeholder9x", "s3cr3tPass", "P@ss!w0rd42"})
	}
	snippet := func(b *strings.Builder) {
		nl := "\n"
		if r.IntN(6) == 0 {
			nl = "\r\n"
		}
		w := laterLineWraps[r.IntN(len(laterLineWraps))]
		for range r.IntN(3) {
			b.WriteString(pick([]string{w[0] + "starting job" + w[1], w[0] + value() + w[1], w[0] + w[1], "ok"}))
			b.WriteString(nl)
		}
		b.WriteString(w[0])
		if r.IntN(5) == 0 {
			b.WriteString(pick(laterLineLeads))
		}
		b.WriteString(pick(laterLineKeys) + pick(laterLineKeyTails))
		if r.IntN(3) == 0 {
			b.WriteString(w[1])
		}
		b.WriteString(nl)
		lines, valued := 1+r.IntN(5), false
		for i := range lines {
			k := r.IntN(11)
			if i == lines-1 && !valued {
				k = 4
			}
			v := w
			if r.IntN(4) == 0 {
				v = laterLineWraps[r.IntN(len(laterLineWraps))]
			}
			switch k {
			case 1:
				b.WriteString(w[0] + w[1])
			case 2:
				b.WriteString(w[0] + `\n` + w[1])
			case 3:
				b.WriteString(w[0] + `"`)
			case 4:
				b.WriteString(v[0] + value() + v[1])
				valued = true
			case 5:
				b.WriteString(v[0] + "  " + value() + v[1])
				valued = true
			case 6:
				b.WriteString(v[0] + value() + `\n"`)
				valued = true
			case 7:
				b.WriteString(w[0] + "ok then" + w[1])
			case 8:
				b.WriteString(w[0] + pick(laterLineKeys) + " " + value() + w[1])
			case 9:
				b.WriteString(pick([]string{`"}`, `" +`, `",`, `" >> k`, `|`, `\n"`}))
			case 10:
				b.WriteString(v[0] + `\"` + value() + `\"` + v[1])
				valued = true
			}
			if r.IntN(8) == 0 {
				b.WriteString(nl)
			}
			if i < lines-1 || r.IntN(12) != 0 {
				b.WriteString(nl)
			}
		}
	}
	for range n {
		var b strings.Builder
		snippet(&b)
		if r.IntN(5) == 0 {
			snippet(&b)
		}
		texts = append(texts, b.String())
	}
	return texts
}

// A KEY WHOSE VALUE A LATER LINE GIVES HOLDS THAT LINE AS IT SETTLES: over keys
// whose value a reading of the key's string can take from a line below, what is
// shown as the text settles, asked at every line's end and in pieces of any
// size, is the whole text redacted ([redact.Settled]'s promise: the text past
// what it settles reads as one that starts there).
//
// Mutation: hold a key only for the reading that found its value, and a text cut
// before the line a second reading takes the value from settles that line, and
// the value is shown.
func TestAKeyWhoseValueALaterLineGivesHoldsThatLineAsItSettles(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1819, 7))
	for i, text := range laterLineTexts(3000) {
		want := redact.Secrets(text)
		for _, sizes := range [][]int{{1}, {1 + r.IntN(40), 1 + r.IntN(200)}} {
			if got, _ := settle(t, text, sizes); got != want {
				t.Fatalf("text %d, in pieces of %v:\ntext %q\n got %q\nwant %q", i, sizes, text, got, want)
			}
		}
	}
}

// A LIVE STREAM WRITES A VALUE A LATER LINE GIVES AS THE WHOLE TEXT DOES: the
// same texts written a line at a time to a [redact.NewLiveStream], flushed at
// every line's end, write [redact.Secrets], and Close answers nil.
//
// Mutation: as [TestAKeyWhoseValueALaterLineGivesHoldsThatLineAsItSettles]'s,
// and a flush writes the value's line before the line that decides it.
func TestALiveStreamWritesAValueALaterLineGivesAsTheWholeTextDoes(t *testing.T) {
	t.Parallel()
	for i, text := range laterLineTexts(3000) {
		var out bytes.Buffer
		s := redact.HeldToTheLoop(t, redact.NewLiveStream(&out))
		for line := range strings.SplitAfterSeq(text, "\n") {
			_, _ = s.Write([]byte(line))
			if _, _, err := s.Flush(); err != nil {
				t.Fatalf("text %d: Flush: %v", i, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatalf("text %d: Close: %v\ntext %q", i, err, text)
		}
		if got, want := out.String(), redact.Secrets(text); got != want {
			t.Fatalf("text %d:\ntext %q\n got %q\nwant %q", i, text, got, want)
		}
	}
}

// WHAT SETTLED SETTLES IS THE WHOLE REDACTION'S START, however a caller takes
// it: over the same texts, at every line's end c, Secrets of the text up to
// s = Settled(text[:c]) opens Secrets of the whole, as a caller showing only
// the settled lines takes it (an assistant's turn, a box's kept output, a
// run's title and its head, a frame's end read from its start), and Secrets
// of the rest closes it, as a live stream showing each settled piece does.
//
// Mutation: as [TestAKeyWhoseValueALaterLineGivesHoldsThatLineAsItSettles]'s,
// and a prefix ends in the line a second reading takes the value from, shown.
func TestWhatSettledSettlesIsTheWholeRedactionsStart(t *testing.T) {
	t.Parallel()
	for i, text := range laterLineTexts(3000) {
		want := redact.Secrets(text)
		for c := 0; c < len(text); {
			if j := strings.IndexByte(text[c:], '\n'); j >= 0 {
				c += j + 1
			} else {
				c = len(text)
			}
			s := redact.SettledByBoth(t, text[:c])
			if head := redact.Secrets(text[:s]); !strings.HasPrefix(want, head) || head+redact.Secrets(text[s:]) != want {
				t.Fatalf("text %d, settled %d of %d:\ntext %q\nhead %q\nwant %q", i, s, c, text, head, want)
			}
			if end, _ := redact.SettledEnd(text[:s], 0); !strings.HasPrefix(want, end) {
				t.Fatalf("text %d, settled %d of %d, its end:\ntext %q\n end %q\nwant %q", i, s, c, text, end, want)
			}
		}
	}
}

// SETTLED STILL REACHES THE END OF A TEXT WHOSE KEYS ARE DECIDED: ordinary
// lines, and keys whose value stands on their own line, plain, in a logged
// string, a concatenated one and an echo, settle whole once their line ends;
// and a key whose string's readings find nothing below holds no further than
// they read, [redact.MaxReach] past it, and the text past that settles.
//
// Mutation: hold a key's line to the text's end while a reading is pending,
// and none of these settle.
func TestSettledStillReachesTheEndOfATextWhoseKeysAreDecided(t *testing.T) {
	t.Parallel()
	ok := strings.Repeat("build step ok\n", 64)
	for _, text := range []string{
		ok,
		"password: hunter2x9\n" + ok,
		`{"log": "password: hunter2x9\n"}` + "\n" + ok,
		`"password: hunter2x9\n" +` + "\n" + ok,
		`echo "Password: hunter2x9" >> k` + "\n" + ok,
		`{"log": "Password: hunter2x9"}` + "\r\n" + ok,
	} {
		if got := redact.SettledByBoth(t, text); got != len(text) {
			t.Errorf("Settled %d of %d:\n%q", got, len(text), text[:min(len(text), 120)])
		}
	}
	past := strings.Repeat("build step ok\n", redact.MaxReach/14+64)
	text := `{"log": "Password:\n"}` + "\n" + past
	if got := redact.SettledByBoth(t, text); got != len(text) {
		t.Errorf("a key whose readings find nothing below: Settled %d of %d", got, len(text))
	}
}

// NO POINT SETTLES BETWEEN A KEY AND ITS SEPARATOR: a password key may cross a
// line break before its separator (`pwd\n:`), and a cut there leaves no key, so
// the value below the separator is shown. Over keys crossing a line or not,
// trails of breaks after the separator, and one to three records with and
// without values, a token before them, at every line's end Settled settles
// where Secrets of the head and of the rest is Secrets of the whole, the sweep
// held to the loop; and a live stream flushed after each write of every size to
// 24 writes Secrets, of these and past wholeBytes, where a stream showed the
// value of "pwd\n:\\n\r Zq7Kx0 pwd\n:\\n\r pwd\n:\\n\r " at every size.
//
// Mutation: drop the bar an unread hold stands up to its separator's line
// with, or stand it where the hold is not unread only, and the value is shown.
func TestNoPointSettlesBetweenAKeyAndItsSeparator(t *testing.T) {
	t.Parallel()
	const shown = "pwd\n:\\n\r Zq7Kx0 pwd\n:\\n\r pwd\n:\\n\r "
	var texts []string
	for _, key := range []string{"pwd", "Password"} {
		for _, gap := range []string{"", "\n", "\r\n", " \n"} {
			for _, sep := range []string{":", "=", ": "} {
				for _, trail := range []string{"", `\n`, "\\n\r", "\r", "\n", `\n `, "\\n\r ", "\r ", "\n "} {
					for n := 1; n <= 3; n++ {
						for values := range 1 << n {
							var b strings.Builder
							for i := range n {
								b.WriteString(key + gap + sep + trail)
								if values&(1<<i) != 0 {
									fmt.Fprintf(&b, "Zq7Kx%d ", i)
								}
							}
							texts = append(texts, b.String())
						}
					}
				}
			}
		}
	}
	if !slices.Contains(texts, shown) {
		t.Fatalf("the texts hold no %q", shown)
	}
	live := func(text, want string) {
		t.Helper()
		for size := 1; size <= 24; size++ {
			var out bytes.Buffer
			s := redact.HeldToTheLoop(t, redact.NewLiveStream(&out))
			for at := 0; at < len(text); at += size {
				_, _ = s.Write([]byte(text[at:min(len(text), at+size)]))
				_, _, _ = s.Flush()
			}
			if err := s.Close(); err != nil || out.String() != want {
				t.Errorf("%q written %d bytes at a time, each flushed: Close answered %v, and the stream wrote another text than Secrets", text[max(0, len(text)-60):], size, err)
				return
			}
		}
	}
	// Past wholeBytes, where the stages are handed what settles; and lines
	// after a token its marker is shorter than, which settle and move the key
	// in the text the password's rule reads.
	long := strings.Repeat("build step ok\n", redact.WholeBytes/14+10) + shown
	token := "github_pat_" + strings.Repeat("Zz9", 20)
	texts = append(texts, token+"\nok\nok\nok\n"+shown, token+" ok\nok\n"+shown)
	for _, text := range []string{long, long + "more\n"} {
		live(text, redact.Secrets(text))
	}
	for _, text := range texts {
		want := redact.Secrets(text)
		for c := 0; c < len(text); {
			if j := strings.IndexByte(text[c:], '\n'); j >= 0 {
				c += j + 1
			} else {
				c = len(text)
			}
			if s := redact.SettledByBoth(t, text[:c]); redact.Secrets(text[:s])+redact.Secrets(text[s:]) != want {
				t.Errorf("%q settled %d of %d: Secrets of its pieces is not Secrets of the whole %q", text, s, c, want)
			}
		}
		live(text, want)
	}
}
