package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// alnumRun is n letters and digits from seed: a run of either base64
// alphabet that a token's rule reads whole.
func alnumRun(seed uint64, n int) string {
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = alnum[r.IntN(len(alnum))]
	}
	return string(b)
}

// repeatTo is unit(i) for i = 0, 1, … until n bytes, cut at n.
func repeatTo(n int, unit func(i int) string) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		b.WriteString(unit(i))
	}
	return b.String()[:n]
}

var _ = holdsScrubTerm("payloads", "TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds")

// A RUN'S COPY IS HELD WITHIN WHAT THE STREAM ITSELF HOLDS (D1116): a unit
// kept as text whose run a stage reads as one match still being read (GitHub,
// Slack and DigitalOcean tokens, `sk-` keys, an `sk-ant-` key, random
// base64url) is cut where the shape pass had handed it once the copy would
// pass [textCopyMaxBytes]: what was written stays as it came, listed, and the
// rest is one [undecidedMarker]. A run no stage stalls on is kept whole. The
// copies stay within their room at every write, and a token's class is held
// in the room the JSON way held a string's in: one term, "payloads".
//
// Mutation: keep no bound on the copy, cut a run past what the shape pass had
// handed, list no part written, or hold a token's class in a room of its own.
func TestARunsCopyIsHeldWithinWhatTheStreamItselfHolds(t *testing.T) {
	t.Parallel()
	room, figure := textCopyMaxBytes(), termFigure(t, "payloads", 0, 0)
	n := int(room) + 4<<20
	url := func(seed byte) string {
		raw := make([]byte, n/4*3+3)
		rand.NewChaCha8([32]byte{seed}).Read(raw)
		return base64.RawURLEncoding.EncodeToString(raw)[:n]
	}
	tokens := func(head, tail string, length int) string {
		return repeatTo(n, func(i int) string { return head + alnumRun(uint64(i), length) + tail })
	}
	head := `{"type":"user","cost":NaN,"data":"`
	cutWritten := false
	for _, tc := range []struct {
		name  string
		run   func() string
		stall bool
	}{
		{"GitHub tokens", func() string { return tokens("gh"+"p_", "_", 1<<20) }, true},
		{"Slack tokens", func() string { return tokens("xo"+"xb-", "_", 1<<20) }, true},
		{"DigitalOcean tokens", func() string {
			return repeatTo(n, func(int) string { return "do" + "p_v1_" + strings.Repeat("ab12", 1<<18) + "_" })
		}, true},
		{"sk- keys", func() string { return tokens("s"+"k-", "_", 1<<20) }, true},
		{"an sk-ant- key", func() string { return "s" + "k-ant-" + alnumRun(7, n-len("sk-ant-")) }, true},
		{"words handed back, then a token to the run's end", func() string {
			return alnumRun(8, 6<<20) + "-" + "gh" + "p_" + alnumRun(9, n+4<<20-6<<20-len("-ghp_"))
		}, true},
		{"random base64url", func() string { return url(110) }, true},
		{"standard base64", func() string { return mediaPayload(111, n) }, false},
		{"AWS key ids every 20 bytes", func() string {
			return repeatTo(n, func(i int) string { return "AK" + "IA" + strings.ToUpper(alnumRun(uint64(i), 16)) })
		}, false},
	} {
		run := tc.run()
		if !tc.stall && strings.Contains(run, "-") {
			t.Fatalf("%s: the premise: a run no stage stalls on spells no `-`", tc.name)
		}
		line := []byte(head + run + "\"}\n")
		plan := &mediaPlan{on: true, allowance: math.MaxInt64}
		s := newScrubber(nil).finding(plan)
		var str jsonStringWriter
		var span payloadSpan
		if err := str.begin(&rewriteOut{}, 0); err != nil {
			t.Fatal(err)
		}
		str.finding(&span)
		p := s.payloadText(&str, &span, &plan.room)
		uri := []byte("data:image/png;base64," + mediaPayload(112, 2*mediaMinBytes))
		for at := 0; at < len(uri); at += textWholeBytes {
			if _, err := p.Write(uri[at:min(at+textWholeBytes, len(uri))]); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.Close(); err != nil || cap(plan.room) < textTokenHeldBytes {
			t.Fatalf("the premise: the JSON way held a payload's class in the plan's room (%v, %d)", err,
				cap(plan.room))
		}
		shared := &plan.room[:1][0]
		var out bytes.Buffer
		m := s.mediaText(&out)
		most := int64(0)
		for at := 0; at < len(line); at += 32 << 10 {
			if _, err := m.Write(line[at:min(at+32<<10, len(line))]); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			copies := m.w.chunks * copyChunkBytes
			most = max(most, copies)
			if copies > room || int64(max(cap(plan.room), cap(m.held)))+copies > figure {
				t.Fatalf("%s: the copies hold %d bytes beside %d of room, past their %d or the term's %d",
					tc.name, copies, max(cap(plan.room), cap(m.held)), room, figure)
			}
			if len(m.held) > 0 && &m.held[:1][0] != shared {
				t.Fatalf("%s: a token's class is held in room of its own, not the one both ways share", tc.name)
			}
		}
		if err := m.Close(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := out.String()
		if !tc.stall {
			if got != string(line) || len(plan.found) != 1 || plan.found[0].n != int64(len(run)) {
				t.Errorf("%s: a run no stage stalls on is not kept whole, listed once (%d listed)", tc.name,
					len(plan.found))
			}
			continue
		}
		prefix, rest, cut := strings.Cut(strings.TrimPrefix(got, head), undecidedMarker)
		switch {
		case !cut || rest != "\"}\n" || strings.Contains(prefix, "[REDACTED:"):
			t.Errorf("%s: the run is not what was written of it and one marker: %.120q", tc.name, got)
		case prefix != run[:len(prefix)]:
			t.Errorf("%s: what was written of the run is not the run as it came", tc.name)
		case len(prefix) > len(run)-int(room)+3*copyChunkBytes:
			t.Errorf("%s: %d bytes of the run were written, past the %d the shape pass can have handed: the "+
				"marker stands for less than the copy's room", tc.name, len(prefix), len(run)-int(room)+3*copyChunkBytes)
		case most < room-3*copyChunkBytes:
			t.Errorf("%s: the copy held at most %d bytes, so it was cut short of its %d", tc.name, most, room)
		case len(prefix) > 0 && (len(plan.found) != 1 || plan.texts[0].sum != sha256.Sum256([]byte(prefix))):
			t.Errorf("%s: what was written of the run is not listed as its payload", tc.name)
		case len(prefix) == 0 && len(plan.found) != 0:
			t.Errorf("%s: a run of which nothing was written is listed", tc.name)
		}
		cutWritten = cutWritten || len(prefix) > 0
		t.Logf("%s: %d bytes written of %d, copies at most %d KiB", tc.name, len(prefix), len(run), most>>10)
	}
	if !cutWritten {
		t.Error("no run was cut with part of it written, so what lists that part goes untested")
	}
}
