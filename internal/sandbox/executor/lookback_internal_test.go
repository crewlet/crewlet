package executor

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// farBackShape is a stream whose line at at is decided by text far before it,
// what the whole redaction takes out there, and the log it ends on.
type farBackShape struct {
	name, text, secret, log string
	at                      int
}

// readsFarBack is cases whose line at at is decided by text up to
// [redact.LookBack] before it (a key's armour and the stages' reach), each
// after more text than that.
func readsFarBack() []farBackShape {
	filler := strings.Repeat("compiling a package of the build\n", 2*redact.LookBack/33+1)
	log := strings.Repeat("ok\n", 2000)
	var out []farBackShape
	const begin = "-----BEGIN RSA PRIVATE KEY-----\n"
	for _, x := range []int{1, 16, 24} {
		body := strings.Repeat(keyLine+"\n", 1007) + (keyLine + keyLine)[:48+x] + "\n"
		if len(begin)+len(body) != redact.MaxKeyBlockBytes+x {
			panic("the block's arithmetic")
		}
		head := filler + "a key:\n" + begin + body
		out = append(out, farBackShape{fmt.Sprintf("a key's block %d bytes past a block's reach", x),
			head + "Zq9XwV\n\nthe build went on\n" + log, "Zq9XwV", log, len(head)})
	}
	label := func(name, key, between, value string) {
		head := filler + key + between
		out = append(out, farBackShape{name, head + value + "\n" + log, "hunter2x9", log, len(head)})
	}
	a := strings.Repeat("a", 6000)
	label("a bold label over blank lines", "**"+a+" password:**\n", strings.Repeat("\n", 60000), "hunter2x9")
	label("a table's row over blank rows", "| "+a+" password: |\n", strings.Repeat("|  |\n", 12000),
		"| hunter2x9 |")
	label("a value read past the keys' stage's reach", "sk-"+strings.Repeat("A", 30)+" password:\n",
		strings.Repeat("sk-"+strings.Repeat("B", 50000)+"\n", 4), "sk-"+strings.Repeat("C", 30)+" hunter2x9")
	return out
}

// liveTextOf is what a live text shows of text written in pieces cut by mode,
// shown after each and closed once done.
func liveTextOf(r *rand.Rand, text, mode string) string {
	var pieces []string
	switch mode {
	case "whole":
		pieces = []string{text}
	case "lines":
		lines := strings.SplitAfter(text, "\n")
		for i := 0; i < len(lines); {
			k := 1 + r.IntN(max(1, len(lines)/3))
			pieces = append(pieces, strings.Join(lines[i:min(i+k, len(lines))], ""))
			i += k
		}
	default:
		for i := 0; i < len(text); {
			k := 1 + r.IntN(8192)
			pieces = append(pieces, text[i:min(i+k, len(text))])
			i += k
		}
	}
	t := newLiveText(nil)
	// All of it: a redaction's markers can make the text longer than it was.
	t.shown.keep = 2*len(text) + 1<<10
	var shown strings.Builder
	for _, piece := range pieces {
		t.write([]byte(piece))
		got, _ := t.take()
		shown.WriteString(got)
	}
	t.close()
	last, _ := t.take()
	return shown.String() + last
}

// followWhole is what the error stream's reading shows of text through
// [Runner.Follow] over a fake box, written in three parts, then done.
func followWhole(t *testing.T, text string) string {
	t.Helper()
	runner := NewClaudeCode()
	b := sandbox.NewFakeSandbox("box-far-back")
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	p := PathsFor(b)
	reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
	var shown strings.Builder
	at := 0
	for _, n := range []int{len(text) / 3, 2 * len(text) / 3, len(text)} {
		// GROWN IN PLACE, as its writer does: a Put is another file.
		if at == 0 {
			b.Put(p.Err(), text[:n])
		} else {
			b.AppendInPlace(p.Err(), []byte(text[at:n]))
		}
		at = n
		got, err := reading.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		shown.WriteString(got.Text)
	}
	b.Put(p.Done(), "0")
	// A READ STOPS ON TIME, so a slow machine's reading is still behind when
	// the job is done: read on until it has caught up.
	for {
		got, err := reading.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		shown.WriteString(got.Text)
		if got.Behind == 0 {
			if !got.Finished {
				t.Fatalf("a reading caught up on a done job answers %+v; want it finished", got)
			}
			return shown.String()
		}
	}
}

// A LIVE VIEW IS THE WHOLE STREAM'S REDACTION, a line decided far before it
// included ([readsFarBack]: a key's armour and the stages' reach, past any
// window a reading could begin in): the live text in three piecings and the
// error stream's reading through [Runner.Follow] each show exactly the whole
// stream redacted, and a failure's tail its end.
//
// Mutation: begin a reading inside the stream, or show what a flush wrote
// past what it made final, and the case goes red.
func TestALiveViewIsTheWholeStreamsRedaction(t *testing.T) {
	t.Parallel()
	for i, s := range readsFarBack() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			whole := redact.Secrets(s.text)
			if strings.Contains(whole, s.secret) || !strings.HasSuffix(whole, s.log) {
				t.Fatalf("the whole redaction keeps %q; the shape needs one that takes it out", s.secret)
			}
			r := rand.New(rand.NewPCG(1635, uint64(i)))
			for _, mode := range []string{"whole", "lines", "pieces"} {
				if shown := liveTextOf(r, s.text, mode); shown != whole {
					t.Errorf("the live text in %s shows %d bytes opening %.60q; want the whole redaction, %d bytes",
						mode, len(shown), shown, len(whole))
				}
			}
			if tail := failureTailOf(t, s.text, len(s.text)-s.at).shown; !strings.HasSuffix(whole, tail) ||
				strings.Contains(tail, s.secret) {
				t.Errorf("a failure's tail shows %.60q; want the end of the whole redaction", tail)
			}
			if shown := followWhole(t, s.text); shown != whole {
				t.Errorf("the error stream's reading shows %d bytes opening %.60q; want the whole redaction, %d bytes",
					len(shown), shown, len(whole))
			}
		})
	}
}
