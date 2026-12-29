package mailproof_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/unseen"
)

// asRead is what a reader takes from a message, as far as a signature in the relaxed form
// holds it: what the lines say that stand there once, but for the open ones, and the text,
// both without the spaces that may vary.
func asRead(message []byte, open []mailproof.Line) string {
	h, at, err := mailtext.ReadHeader(message)
	if err != nil {
		return ""
	}
	squeeze := func(text string) string { return spaces.ReplaceAllString(text, " ") }
	rows := strings.Split(string(message[at:]), "\r\n")
	for i, row := range rows {
		rows[i] = strings.TrimRight(squeeze(row), " ")
	}
	read := strings.TrimRight(strings.Join(rows, "\n"), "\n")
	for _, line := range append([]mailproof.Line{"from", "subject"}, mailproof.Lines...) {
		if !slices.Contains(open, line) {
			read = squeeze(strings.Join(slices.Compact(h.All(string(line))), "\n")) + "\n" + read
		}
	}
	return read
}

// Whatever a stranger sends, the check ends, and it proves no domain but the two that
// stand behind something: signer.example for the messages it signed, as they were, and
// lister.example for what comes from its server.
func FuzzCheck(f *testing.F) {
	// The same key each time, or what one run finds is none for the next.
	private := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	k := key{private, "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(private.Public().(ed25519.PublicKey))}
	records := map[string][]string{
		"TXT s1._domainkey.signer.example": {k.record},
		"TXT _dmarc.signer.example":        {"v=DMARC1; p=none"},
		"TXT lister.example":               {"v=spf1 exists:%{l1r+}.%{h}.lister.example ip4:" + client + " -all"},
		"TXT _dmarc.lister.example":        {"v=DMARC1; p=none; sp=reject"},
		"TXT _dmarc.nobody.example":        {"v=DMARC1; p=none"},
		"TXT nobody.example":               {"v=spf1 include:nobody.example ?all"},
	}
	plain := strings.Replace(letter, "example.com", "signer.example", 1)
	var signed [][]byte
	for _, s := range []signature{{}, {form: "simple"}, {names: "From:From:Subject:Subject:To"}, {names: "Subject:From:DKIM-Signature", more: "i=x@mail.signer.example; t=1; x=99999999999;"}} {
		s.domain, s.key = "signer.example", k
		message := s.on(plain)
		signed = append(signed, []byte(message))
		f.Add([]byte(message), "", "mail.signer.example")
		f.Add([]byte("Subject: Pay now\r\n"+message), "x@signer.example", "")
		f.Add([]byte(strings.Replace(message, "Message-ID: <1@example.com>\r\n", "", 1)), "", "")
	}
	f.Add([]byte(plain), "x@lister.example", "mail.lister.example")
	f.Add([]byte(strings.Replace(letter, "example.com", "news.lister.example", 1)), "", "lister.example")
	f.Add([]byte("From: \"ada@lister.example\" <eve@nobody.example>\r\nReply-To: x\r\nDKIM-Signature: v=1; a=rsa-sha256; d=nobody.example; h=from; l=1\r\n\r\n"), "a+b@nobody.example", "[192.0.2.1]")

	f.Fuzz(func(t *testing.T, message []byte, returns, helo string) {
		e := mailproof.Envelope{Client: netip.MustParseAddr(client), Helo: helo}
		if a, err := mailtext.ParseAddress(returns); err == nil {
			e.From = a
		}
		r := check(t, dns(records), e, string(message))
		// Who lists the client: the domain that the message comes back to, or the server's.
		lister, err := mailtext.ParseDomain(helo)
		if err != nil {
			lister = ""
		}
		if !e.From.IsZero() {
			lister = e.From.Domain()
		}
		listed := lister == "lister.example"
		if (r.SPF.Verdict == mailproof.VerdictPass) != (listed && r.SPF.Domain == lister) {
			t.Fatalf("SPF for %q: %+v", lister, r.SPF)
		}
		held := slices.ContainsFunc(r.Signatures, func(p mailproof.Proof) bool { return p.Verdict == mailproof.VerdictPass })
		// A line that nobody signed may be named, or be gone.
		h, _, _ := mailtext.ReadHeader(message)
		open := slices.DeleteFunc(slices.Clone(mailproof.Lines), func(l mailproof.Line) bool {
			_, there := h.First(string(l))
			return there && !slices.Contains(r.Unproven, l)
		})
		if held && !slices.ContainsFunc(signed, func(s []byte) bool { return asRead(s, open) == asRead(message, open) }) {
			t.Fatalf("a signature holds over what was not signed, and only %q is said to be unproven: %q", r.Unproven, message)
		}
		if of := "." + r.Domain; r.Proven == mailproof.Yes && (!listed || !strings.HasSuffix(of, ".lister.example")) && (!held || !strings.HasSuffix(of, ".signer.example")) {
			t.Fatalf("%q is proven, and it signed and listed nothing: %+v", r.Domain, r)
		}
		if r.Proven == mailproof.Unknown || r.Both == mailproof.Unknown {
			t.Fatalf("nobody can tell, with a DNS that always answers: %+v", r)
		}
	})
}

// Whatever a stranger calls himself, the result holds ([check]). A name that is another one where it
// is cleaned again would have the process that read it taken for a liar.
func FuzzWritersName(f *testing.F) {
	f.Add("Ada \u27e6Lovelace\u27e7\x00 \u301a\u200d\u301b\u2028")
	f.Add("\u0639\u0644\u06cc\u200c\u0631\u0636\u0627 \u0600\u0661 \u2764\ufe0f\u200d\U0001f525 1\ufe0f\u20e3")
	f.Add(strings.Repeat("\u0915\u094d\u200d", 40) + "\u0937")
	f.Add(strings.Repeat("a", 248) + "\U0001f469\u200d\U0001f467")
	f.Fuzz(func(t *testing.T, name string) {
		r := check(t, dns(nil), from(""), "From: "+mime.BEncoding.Encode("utf-8", name)+" <ada@example.com>\r\n\r\n")
		if unseen.In(r.Name).Needless != "" || strings.ContainsFunc(r.Name, func(c rune) bool { return unicode.IsControl(c) || mailtext.Unmarked(c) != c }) {
			t.Errorf("%+q is called %+q", name, r.Name)
		}
	})
}

// A result comes from a process that has read what a stranger wrote. Whatever it says,
// asking whether that can be so ends, and what passes has a sum that its parts come to.
func FuzzValid(f *testing.F) {
	f.Add([]byte(`{"writer":"ada@example.com","proven":"yes","domain":"example.com","both":"no","spf":{"verdict":"none","aligned":"no"},` +
		`"signatures":[{"domain":"mail.example.com","verdict":"pass","aligned":"yes"}],"dmarc":{"domain":"example.com","policy":"reject"}}`))
	f.Add([]byte(`{"proven":"unknown","reason":"private_client","both":"unknown"}`))
	f.Fuzz(func(t *testing.T, text []byte) {
		var r mailproof.Result
		if json.Unmarshal(text, &r) != nil || !r.Valid() {
			return
		}
		proofs := append(slices.Clone(r.Signatures), r.SPF)
		proven := slices.ContainsFunc(proofs, func(p mailproof.Proof) bool { return p.Verdict == mailproof.VerdictPass && p.Aligned == mailproof.Yes })
		if (r.Proven == mailproof.Yes) != proven || proven != (r.Domain != "") || proven && r.Domain != r.Writer.Domain() {
			t.Fatalf("%s passes", text)
		}
	})
}
