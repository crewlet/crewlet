package mailproof_test

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The library looks for each line that a signature names among all it is given, so a header
// with as many lines and names as fit would take it many seconds.
func TestTheLibraryGetsTheSignedLinesAndNoOther(t *testing.T) {
	lines := []string{"DKIM-Signature: the first\r\n", "Subject: one\r\n", "From: ada@example.com\r\n", "X-Other: x\r\n",
		"SUBJECT: two\r\n", "dkim-signature: the second\r\n", "Subject:  three\r\n four\r\n"}
	for _, c := range []struct {
		at     int
		signed []string
		want   []int
	}{
		{0, []string{"from", "subject"}, []int{0, 2, 6}},
		{0, []string{"subject", "from", "subject", "x-missing"}, []int{0, 2, 4, 6}},
		{0, []string{"from", "dkim-signature", "dkim-signature"}, []int{0, 2, 5}},
		{5, []string{"from", "dkim-signature"}, []int{5, 0, 2}},
	} {
		want := ""
		for _, i := range c.want {
			want += lines[i]
		}
		if got := mailproof.Over(strings.Join(lines, "")+"\r\nHello\r\n", c.at, c.signed...); got != want+"\r\n" {
			t.Errorf("the signature at %d over %q gets %q, want %q", c.at, c.signed, got, want)
		}
	}

	full := "DKIM-Signature: x\r\n" + strings.Repeat("a:\r\n", (mailtext.MaxHeader-20)/4)
	if got := strings.Count(mailproof.Over(full, 0, slices.Repeat([]string{"a"}, 200)...), "\r\n"); got != 202 {
		t.Errorf("of a header with %d lines, the library gets %d for 200 names", strings.Count(full, "\r\n"), got)
	}
	// And the signature that names them all is refused before anybody asks for its key.
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	r := check(t, z, from(""), signature{names: "From:Subject" + strings.Repeat(":a", 12_000)}.on("From: ada@example.com\r\n"+strings.Repeat("a:\r\n", 12_000)+"\r\n"))
	if len(r.Signatures) != 1 || r.Signatures[0].Verdict != mailproof.VerdictPolicy || slices.Contains(z.asked, "TXT s1._domainkey.example.com.") {
		t.Errorf("%+v after %q", r, z.asked)
	}
}

// What the library finds signed has to be what was read here, or two readers have read two
// signatures.
func TestAPassForSomethingElseThanWasReadIsNone(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	message := signature{names: "From:Subject"}.on(letter)
	for _, c := range []struct {
		domain string
		signed []string
		want   mailproof.Verdict
	}{
		{"example.com", []string{"from", "subject"}, mailproof.VerdictPass},
		{"example.org", []string{"from", "subject"}, mailproof.VerdictNeutral},
		{"example.com", []string{"from", "subject", "subject"}, mailproof.VerdictNeutral},
		{"example.com", []string{"from"}, mailproof.VerdictNeutral},
		{"example.com", []string{"from", "to"}, mailproof.VerdictNeutral},
	} {
		if got := mailproof.Verify(t.Context(), z, message, c.domain, c.signed...); got != c.want {
			t.Errorf("read as %s over %q: %q, want %q", c.domain, c.signed, got, c.want)
		}
	}
	if got := mailproof.Verify(t.Context(), z, letter, "example.com", "from", "subject"); got != mailproof.VerdictNeutral {
		t.Errorf("without a signature: %q", got)
	}
}

// The library is given the body in one piece, which costs it the least.
func TestABodyTakesMemoryByItsLengthHoweverItIsMade(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	for _, form := range []string{"simple", "relaxed"} {
		for name, row := range map[string]string{"empty lines": "\r\n", "spaces": "a" + strings.Repeat(" ", 60) + "\r\n", "text": strings.Repeat("a", 76) + "\r\n"} {
			message := []byte(signature{form: form}.on("From: ada@example.com\r\n\r\n" + strings.Repeat(row, (1<<20)/len(row)) + "The end.\r\n"))
			least := ^uint64(0)
			for range 3 {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				r, err := mailproof.Check(t.Context(), z, from(""), message)
				runtime.ReadMemStats(&after)
				if err != nil || r.Proven != mailproof.Yes {
					t.Fatalf("%s, %s: %+v, %v", form, name, r, err)
				}
				least = min(least, after.TotalAlloc-before.TotalAlloc)
			}
			// Measured: seven times the length for empty lines in the relaxed form, and
			// twice for all else.
			if times := float64(least) / float64(len(message)); times > 12 {
				t.Errorf("%s, %s: a check takes %.1f times the message's length", form, name, times)
			}
		}
	}
}

// RFC 5321 section 4.5.3.1.2 ends the name of a server at 255 characters. A record can
// write it out again and again.
func TestANameOfAServerThatIsTooLongIsNone(t *testing.T) {
	for length, asked := range map[int]bool{255: true, 256: false} {
		z := dns(map[string][]string{"TXT example.com": {"v=spf1 exists:%{h1}.example.org -all"}})
		check(t, z, envelope(client, strings.Repeat("a", length-2)+".b", "ada@example.com"), letter)
		if slices.Contains(z.asked, "A b.example.org.") != asked {
			t.Errorf("a name of %d characters: asked %q", length, z.asked)
		}
	}
}

// BenchmarkWorst is what the package's doc says a stranger can make a check cost. Whatever
// he can make long is as long as it may be.
func BenchmarkWorst(b *testing.B) {
	const most = 25 << 20 // bytes in the longest message that mail services take
	keys, signatures := map[string][]string{}, ""
	for i := range mailproof.MaxSignatures {
		keys[fmt.Sprintf("TXT s1._domainkey.d%d.example.net", i)] = []string{rsaKey().record}
		signatures += fmt.Sprintf("DKIM-Signature: v=1; a=rsa-sha256; c=relaxed/relaxed; d=d%d.example.net; s=s1; h=from:subject; bh=AAAA; b=AAAA\r\n", i)
	}
	macros, name := map[string][]string{}, "example.com"
	for i := range 11 {
		macros["TXT "+name] = []string{fmt.Sprintf("v=spf1 include:%%{l%s1}.i%d.example.com", strings.Repeat("0", 8_100), i)}
		name = fmt.Sprintf("ada.i%d.example.com", i)
	}
	body := func(row string) string {
		return signatures + "From: ada@example.com\r\n\r\n" + strings.Repeat(row, most/len(row)) + "The end.\r\n"
	}
	for _, c := range []struct {
		name    string
		records map[string][]string
		message string
	}{
		{"empty lines", keys, body("\r\n")},
		{"text", keys, body(strings.Repeat("a", 76) + "\r\n")},
		{"macros", macros, letter},
		{"wide letters", nil, "From: \"" + strings.Repeat("\ufdfa", 34_000) + "\" <ada@example.com>\r\n\r\n"},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if r, err := mailproof.Check(b.Context(), dns(c.records), from("ada@example.com"), []byte(c.message)); err != nil || r.Proven != mailproof.No {
					b.Fatalf("%+v, %v", r, err)
				}
			}
		})
	}
}
