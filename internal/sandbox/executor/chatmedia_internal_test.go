package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// inlineData is an `inlineData` object of mime whose data is n bytes of
// base64, its data first where first says so, as a read_file answer writes
// one (an MCP tool's writes its mimeType first).
func inlineData(mime string, n int, first bool) string {
	data := `"data":"` + strings.Repeat("A", n) + `"`
	if first {
		return `{"inlineData":{` + data + `,"mimeType":"` + mime + `"}}`
	}
	return `{"inlineData":{"mimeType":"` + mime + `",` + data + `}}`
}

// made is what each of makers builds, in order.
func made(makers []func() string) []string {
	out := make([]string, len(makers))
	for i, m := range makers {
		out[i] = m()
	}
	return out
}

// qwenMediaLines are Qwen Code chat-file records holding media of n bytes in
// every place 0.28.4 writes it that a person's read, a collection's and the
// count read alike: a person's part and a reply's, either member first; a
// tool's answer carrying it; and a compression's kept history holding it.
func qwenMediaLines(n int) []string { return made(qwenMediaLineMakers(n)) }

// qwenMediaLineMakers builds each of [qwenMediaLines] alone.
func qwenMediaLineMakers(n int) []func() string {
	return []func() string{
		func() string { return qwenRecord("user", `{"text":"look"}`, inlineData("image/png", n, false)) },
		func() string {
			return qwenRecord("assistant", inlineData("application/pdf", n, true), `{"text":"read"}`)
		},
		func() string {
			return qwenRecord("tool_result", `{"functionResponse":{"id":"c1","name":"read_file","response":{"output":"o"},`+
				`"parts":[`+inlineData("image/jpeg", n, true)+`]}}`)
		},
		func() string {
			return qwenCompression(`{"info":{"newTokenCount":500},"compressedHistory":[{"role":"user","parts":[{"text":` +
				`"<state_snapshot>s</state_snapshot>"}]},{"role":"model","parts":[{"text":"Got it."}]},{"role":"user",` +
				`"parts":[` + inlineData("image/png", n, false) + `]}],"summaryPrefixLength":2}`)
		},
	}
}

// qwenCountMediaLines are the lines the count reads alike, and a person's read
// shows otherwise: an answer whose response carries media, and a text that is
// a data URL.
func qwenCountMediaLines(n int) []string { return made(qwenCountMediaLineMakers(n)) }

// qwenCountMediaLineMakers builds each of [qwenCountMediaLines] alone.
func qwenCountMediaLineMakers(n int) []func() string {
	return []func() string{
		func() string {
			return qwenRecord("tool_result", `{"functionResponse":{"id":"c1","response":{"media":`+
				inlineData("image/png", n, true)+`}}}`)
		},
		func() string { return qwenRecord("user", `{"text":"`+imageURL(n)+`"}`) },
	}
}

// chatMediaKB is the size of the media the differentials' lines hold.
const chatMediaKB = 3 << 10

// A CHAT LINE PAST THE BOUND ON ITS MEDIA IS READ, IT PASSED: each harness's
// count, the meter and a collection's read read a line whose media run to 12
// MiB, past the count's 8 MiB bound, in every place it writes it, and a line
// of 100 MiB of media to the count, as does its summary's read of a
// compaction's kept history; their figures are those of the same line
// holding a kibibyte, but where a medium's size is the count's (an answer's,
// which the walk measures as the oracle does).
//
// Mutation: count media against the bound, or drop the pass: a case fails.
func TestAChatLinePastTheBoundOnItsMediaIsReadItPassed(t *testing.T) {
	t.Parallel()
	// ONE READ OF [atBound] FOR THE WHOLE: its stages hold four lines of 40
	// MiB at once, and a 100 MiB medium with its copies (#2474).
	atBound.read(t, func() { chatLinePastTheBoundOnItsMedia(t) })
}

// chatLinePastTheBoundOnItsMedia is the body of
// [TestAChatLinePastTheBoundOnItsMediaIsReadItPassed].
func chatLinePastTheBoundOnItsMedia(t *testing.T) {
	for _, h := range chatCountHarnesses(t) {
		lines, sized := h.media, h.sized
		small := append(lines(1<<10), sized(1<<10)...)
		for i, line := range append(lines(12<<20), sized(12<<20)...) {
			record := h.base + "\n" + line + "\n" + h.base + "\n"
			walk := h.walk()
			marks, err := countChat(h.release, h.release, func() error {
				return chatFileLines(t.Context(), strings.NewReader(record), walk, new(passBudget))
			})
			if err != nil {
				t.Errorf("%s line %d: the count fails: %v", h.name, i, err)
				continue
			}
			want := h.whole()
			wantMarks, wantErr := countWholeOf(t.Context(), want, []byte(h.base+"\n"+small[i]+"\n"+h.base+"\n"),
				h.release, h.release)
			got, wanted := walk.count(marks, 0), want.count(wantMarks, 0)
			measured := i >= len(lines(0)) || strings.Contains(line, "functionResponse")
			if !measured && (wantErr != nil || !sameCount(got, wanted)) {
				t.Errorf("%s line %d: counts %s, want the kibibyte's %s (%v)", h.name, i, countString(got),
					countString(wanted), wantErr)
			}
		}
	}
	h := chatCountHarnessOf(t, "qwen")
	record := h.base + "\n" + qwenRecord("user", inlineData("image/png", 100<<20, true)) + "\n"
	if _, err := countChat(h.release, h.release, func() error {
		return chatFileLines(t.Context(), strings.NewReader(record), h.walk(), new(passBudget))
	}); err != nil {
		t.Errorf("a 100 MiB medium fails the count: %v", err)
	}
	var s summaryRead
	if _, err := qwenNotesHeld(t.Context(), strings.NewReader(qwenMediaLines(12 << 20)[3]+"\n"), nil, nil, 0, maxLineBytes,
		&s); err != nil || s.reading().Unread != "" || s.reading().Text == "" {
		t.Errorf("a Qwen Code compaction holding media reads its summary %+v (%v), want it read", s.reading(), err)
	}
	for _, line := range qwenMediaLines(40 << 20) {
		note := `{"type":"user","subtype":"mid_turn_user_message","message":{"role":"user","parts":[{"text":` +
			boundedQuoted("\n"+qwenNoteFraming+"one") + `}]}}`
		record := line + "\n" + note + "\n" + qwenRecord("assistant", `{"text":"ok"}`) + "\n"
		held, err := qwenNotesHeld(t.Context(), strings.NewReader(record), noteOne, nil, 0, maxLineBytes, nil)
		if err != nil || len(held) != 1 {
			t.Errorf("a Qwen Code collection holds %v (%v) past %.60q, want the note", held, err, line)
		}
	}
}

// A PERSON'S READ OF A CHAT LINE PAST THE BOUND ON ITS MEDIA IS READ: a line of
// 40 MiB of media in every place Qwen Code writes it, past the 32 MiB a
// read reads, makes the entries its text makes, the medium shown nowhere it
// was shown before, and a response holding one shows it as its place.
//
// Mutation: count media against the bound, or keep a response's medium as
// written: a case fails.
func TestAPersonsReadOfAChatLinePastTheBoundOnItsMediaIsRead(t *testing.T) {
	t.Parallel()
	n := 40 << 20
	type read struct {
		name    string
		carrier carrier
		// members builds the read's members inside [atBound], so a waiting
		// read holds none of its 40 MiB (#2474).
		members func() []boundedMember
		want    string
	}
	var reads []read
	qwen := qwenMediaLineMakers(n)
	for i, line := range qwen {
		reads = append(reads, read{fmt.Sprintf("qwen line %d", i), QwenCode{},
			func() []boundedMember { return qwenMembers([]string{line()}) }, ""})
	}
	// Each read is its own subtest, run beside the others.
	for _, c := range append(reads, []read{
		{"qwen", QwenCode{}, func() []boundedMember { return qwenMembers([]string{qwen[0]()}) }, "brief: look"},
		{"qwen answer", QwenCode{}, func() []boundedMember {
			return qwenMembers([]string{qwenRecord("assistant",
				`{"functionCall":{"id":"c1","name":"read_file","args":{}}}`), qwenCountMediaLineMakers(n)[0]()})
		}, `tool_result: {"media":{"inlineData":{"data":"[inline data of 40.0 MiB]","mimeType":"image/png"}}}`},
	}...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			atBound.read(t, func() {
				page, err := transcriptOf(t, c.carrier, boundedArchiveOf(t, c.members()...))
				if got := texts(page); err != nil || !strings.Contains(got, c.want) || strings.Contains(got, "AAAA") ||
					strings.Contains(got, "unread") {
					t.Errorf("%s: read\n%.400s\n(%v), want it to hold %q", c.name, got, err, c.want)
				}
			})
		})
	}
}

// A MEDIUM'S PLACE NAMES IT AS IT IS: a data URL of an image as an image, of
// any other medium by its type as written, and an inline medium, whose type
// its text need not name first, as data; each sized.
//
// Mutation: show every data URL as an image, or drop its size: a case fails.
func TestAMediumsPlaceNamesItAsItIs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		head string
		want string
	}{
		{"data:image/png;base64,", "[an image of 2 KiB]"},
		{"data:IMAGE/png;base64,", "[an image of 2 KiB]"},
		{"data:application/pdf;base64,", "[inline application/pdf of 2 KiB]"},
		{"data:text/plain;charset=utf-8;base64,", "[inline text/plain of 2 KiB]"},
		{"", "[inline data of 2 KiB]"},
	} {
		head := []byte(c.head)
		if c.head == "" {
			head = nil
		}
		if got := mediaPlaceholder(head, 2<<10); got != c.want {
			t.Errorf("%q: placed as %q, want %q", c.head, got, c.want)
		}
	}
	var out bytes.Buffer
	a := asWrittenImages{w: &out}
	_, _ = a.Write([]byte(`{"a":"data:application/pdf;base64,AAAA","inlineData":{"data":"AAAA","mimeType":"m"},` +
		`"b":{"data":"AAAA"},"c":["inlineData",{"data":"AAAA"}],"d":"x"}`))
	if want := `{"a":"[inline application/pdf of 32 bytes]","inlineData":{"data":"[inline data of 4 bytes]",` +
		`"mimeType":"m"},"b":{"data":"AAAA"},"c":["inlineData",{"data":"AAAA"}],"d":"x"}`; out.String() != want {
		t.Errorf("a value as written reads\n%s\nwant\n%s", out.String(), want)
	}
}

// A CHAT LINE WHOSE TEXT OUTSIDE ITS MEDIA PASSES THE BOUND IS STILL REFUSED by
// the count: the bound holds what the reader keeps.
//
// Mutation: pass every string as media: the count reads the line.
func TestAChatLineWhoseTextOutsideItsMediaPassesTheBoundIsRefused(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("w", codexRolloutLineMaxBytes)
	for _, h := range chatCountHarnesses(t) {
		for i, line := range h.media(1 << 20) {
			line = line[:len(line)-1] + `,"words":"` + words + `"}`
			_, err := countChat(h.release, h.release, func() error {
				return chatFileLines(t.Context(), strings.NewReader(h.base+"\n"+line+"\n"), h.walk(), new(passBudget))
			})
			if !errors.Is(err, errChatLine) {
				t.Errorf("%s line %d: the count reads the line (%v), want it refused", h.name, i, err)
			}
		}
	}
}

// A CHAT LINE OF THE BOUND BESIDE ITS MEDIA IS COUNTED, AND ONE BYTE PAST IT IS
// NOT, a medium after its words in flight as they reach the bound
// ([imageSlack]).
//
// Mutation: take no slack: a case fails.
func TestAChatLineOfTheBoundBesideItsMediaIsCountedAndOnePastItNot(t *testing.T) {
	t.Parallel()
	h := chatCountHarnessOf(t, "qwen")
	media := inlineData("image/png", 1<<20, false)
	data := 1 << 20
	for _, c := range []struct {
		name string
		kept int
		read bool
	}{{"at the bound", codexWalkBound, true}, {"a byte past it", codexWalkBound + 1, false}} {
		head, tail := `{"type":"user","message":{"role":"user","parts":[{"text":"`, `"},`+media+`]}}`
		line := head + strings.Repeat("x", c.kept-1-len(head)-len(tail)+data) + tail
		if got := len(line) + 1 - data; got != c.kept {
			t.Fatalf("%s: the line keeps %d bytes, want %d", c.name, got, c.kept)
		}
		_, err := countChat(h.release, h.release, func() error {
			return chatFileLines(t.Context(), strings.NewReader(h.base+"\n"+line+"\n"), h.walk(), new(passBudget))
		})
		if (err == nil) != c.read {
			t.Errorf("%s: the count reads it %v (%v)", c.name, err == nil, err)
		}
	}
}

// READING A CHAT LINE'S MEDIA HOLDS NONE OF IT: Qwen Code's count's, its
// collection's and a person's read's own allocation over media of 12 MiB and
// 48 MiB is within a mebibyte of its allocation over a kibibyte's, at its
// least of five runs.
//
// Mutation: hold a medium's bytes: an allocation grows with it.
func TestReadingAChatLinesMediaHoldsNoneOfIt(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	qwen := chatCountHarnessOf(t, "qwen")
	for _, r := range []struct {
		name string
		read func(ctx context.Context, n int) func() error
	}{
		{"Qwen Code's count", func(ctx context.Context, n int) func() error {
			body := []byte(qwen.base + "\n" + qwenMediaLines(n)[2] + "\n")
			return func() error {
				return chatFileLines(ctx, bytes.NewReader(body), qwen.walk(), new(passBudget))
			}
		}},
		{"Qwen Code's collection", func(ctx context.Context, n int) func() error {
			body := []byte(qwenMediaLines(n)[2] + "\n")
			return func() error {
				_, err := qwenNotesHeld(ctx, bytes.NewReader(body), noteOne, nil, 0, maxLineBytes, nil)
				return err
			}
		}},
		{"Qwen Code's person's read", func(ctx context.Context, n int) func() error {
			archive := boundedArchiveOf(t, qwenMembers([]string{qwenMediaLines(n)[0]})...)
			return func() error {
				_, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(ctx, QwenCode{},
					bytes.NewReader(archive))
				return err
			}
		}},
	} {
		small := leastAllocation(t, r.read(t.Context(), 1<<10))
		for _, size := range []int{12 << 20, 48 << 20} {
			if got := leastAllocation(t, r.read(t.Context(), size)); got > small+1<<20 {
				t.Errorf("%s allocates %d bytes over %d bytes of media, %d over a kibibyte's", r.name, got, size, small)
			}
		}
	}
}
