package mailout_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// signingKey is made once for all tests, since that takes a while.
var signingKey = sync.OnceValue(func() crypto.Signer {
	text, err := mailout.NewKey()
	if err != nil {
		panic(err)
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		panic(err)
	}
	return key
})

// The server that the company's domain lists, and another one. Both are public addresses, since
// mailproof judges no other.
const listed, unlisted = "93.184.216.10", "93.184.216.99"

// published is the DNS of a company that has entered what it was told to.
func published(t testing.TB) *zone {
	t.Helper()
	selector, err := mailout.Selector(signingKey().Public())
	if err != nil {
		t.Fatal(err)
	}
	record, err := mailout.KeyRecord(signingKey().Public())
	if err != nil {
		t.Fatal(err)
	}
	return &zone{records: map[string][]string{
		"TXT " + selector + "._domainkey.agents.example.com": {record},
		"TXT agents.example.com":                             {"v=spf1 ip4:" + listed + " -all"},
		"TXT _dmarc.agents.example.com":                      {"v=DMARC1; p=reject"},
	}}
}

func sign(t testing.TB, message []byte, at time.Time) []byte {
	t.Helper()
	signed, err := mailout.Sign(message, "agents.example.com", signingKey(), at)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return signed
}

// proof is what the receiver's side finds out about a message that came from client with
// our own return address.
func proof(t testing.TB, client string, message []byte) mailproof.Result {
	t.Helper()
	result, err := mailproof.Check(t.Context(), published(t), mailproof.Envelope{
		Client: netip.MustParseAddr(client), Helo: "mx.agents.example.com", From: letter(email.KindAnswer).Return,
	}, message)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// holds is whether the signature on top of a message is good, by the library alone: our own
// proof doesn't look at the signature of a message that has no writer, or two.
func holds(t testing.TB, message string) bool {
	t.Helper()
	found, err := dkim.VerifyWithOptions(strings.NewReader(message), &dkim.VerifyOptions{
		LookupTXT: func(name string) ([]string, error) { return published(t).LookupTXT(t.Context(), name) },
	})
	if err != nil || len(found) != 1 {
		t.Fatalf("%d signatures were found, %v", len(found), err)
	}
	return found[0].Err == nil
}

// OUR OWN PROOF TAKES WHAT WE SIGN, so a strict receiver does. It reads with the library
// that most Go programs check signatures with, and the signature is not made by it.
func TestOurOwnProofAcceptsWhatWeSign(t *testing.T) {
	t.Parallel()
	for name, message := range map[string][]byte{
		"an answer":  compose(t, house, letter(email.KindAnswer), "Plan B costs €49.\n\n\n  Two  blanks,\tand a tab."),
		"a sentence": compose(t, house, letter(email.KindSentence), "I can't help with this by email."),
		"a long one": compose(t, house, letter(email.KindFirst), strings.Repeat("Größe und Preis = zwei Dinge. ", 3_000)+"Ende."),
	} {
		signed := sign(t, message, time.Now())
		if !bytes.HasSuffix(signed, message) {
			t.Errorf("%s: signing changed the email", name)
		}
		result := proof(t, listed, signed)
		if result.Proven != mailproof.Yes || result.Both != mailproof.Yes || result.Writer.Domain() != "agents.example.com" {
			t.Errorf("%s: %+v", name, result)
		}
		// From an address that the domain doesn't list, the signature alone proves it, and it
		// is over every line that a reader goes by.
		if result = proof(t, unlisted, signed); result.Proven != mailproof.Yes || result.Both != mailproof.No || len(result.Unproven) > 0 {
			t.Errorf("%s from another address: %+v", name, result)
		}
	}
}

// NOTHING THAT SOMEBODY READS CAN BE CHANGED ON THE WAY, and nothing can be put beside it. A
// second From or Subject would be shown by some programs, and the signature would hold for
// the first one only.
func TestASignatureHoldsForWhatWasSignedAlone(t *testing.T) {
	t.Parallel()
	signed := string(sign(t, compose(t, house, letter(email.KindSentence), "Plan B costs 49 euros."), time.Now()))
	if !holds(t, signed) {
		t.Fatal("the signature doesn't hold for what was signed")
	}
	header, _, err := mailtext.ReadHeader([]byte(signed))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range header[1:] {
		value := field.Value
		if !strings.Contains(signed, "\r\n"+field.Name+": "+value) { // it is folded
			value = strings.Fields(value)[0]
		}
		if changed := strings.Replace(signed, "\r\n"+field.Name+": "+value, "\r\n"+field.Name+": x"+value, 1); changed == signed || holds(t, changed) {
			t.Errorf("the line %s can be changed", field.Name)
		}
		if holds(t, strings.Replace(signed, "\r\n"+field.Name+":", "\r\nX-"+field.Name+":", 1)) {
			t.Errorf("the line %s can be taken away", field.Name)
		}
	}
	for _, name := range append([]mailproof.Line{"from", "subject", "auto-submitted"}, mailproof.Lines...) {
		more := string(name) + ": x@evil.example\r\n"
		top, rest, _ := strings.Cut(signed, "\r\nFrom: ")
		if holds(t, more+signed) || holds(t, top+"\r\n"+more+"From: "+rest) {
			t.Errorf("a line %s can be put beside ours", name)
		}
	}
	if holds(t, strings.Replace(signed, "49", "94", 1)) || holds(t, signed+"One more line.\r\n") {
		t.Error("the text can be changed")
	}
}

// A SIGNATURE IS OVER THE BYTES AS THE STANDARD READS THEM, also where a line stands twice or
// blanks and empty lines stand where nobody expects them.
func TestASignatureHoldsForAnyMessage(t *testing.T) {
	t.Parallel()
	const header = "From: maya@agents.example.com\r\nTo: one@customer.example\r\nSubject:\r\n  Plan  B \t\r\nto: two@customer.example\r\n"
	for _, body := range []string{
		"", "\r\n", "\r\n\r\n\r\n", "text", "text\r\n", "text  \r\n \t \r\nmore\t\r\n\r\n", " \r\n\r\ntext\r\n \r\n", "\t text \t of  words\r\n",
	} {
		signed := string(sign(t, []byte(header+"\r\n"+body), time.Now()))
		if !holds(t, signed) {
			t.Errorf("the signature over the body %q doesn't hold", body)
		}
		for _, changed := range []string{
			strings.Replace(signed, "one@", "six@", 1), strings.Replace(signed, "two@", "six@", 1), signed + "\r\nmore",
		} {
			if holds(t, changed) {
				t.Errorf("with the body %q it holds for another message too", body)
			}
		}
	}
}

// A SIGNATURE'S LINES ARE SHORT, since a server on the way may break a long one in the
// middle of a word.
func TestTheLinesOfASignatureAreShort(t *testing.T) {
	t.Parallel()
	signed := sign(t, compose(t, house, letter(email.KindAnswer), "Hello"), time.Now())
	signature, _, _ := strings.Cut(string(signed), "\r\nFrom: ")
	for line := range strings.SplitSeq(signature, "\r\n") {
		if len(line) > 78 {
			t.Errorf("a line has %d characters: %q", len(line), line)
		}
	}
}

// A SERVER ON THE WAY MAY FOLD A LINE ANEW AND PUT ITS OWN ON TOP, which RFC 5322 allows,
// and the signature holds. So it does where one turns a tab into a blank.
func TestASignatureOutlivesTheWay(t *testing.T) {
	t.Parallel()
	m := letter(email.KindAnswer)
	m.Subject = "Plan B, order 4711 and the broken lamp that arrived on Tuesday in a box without a lid or a bill"
	signed := sign(t, compose(t, house, m, "one\ttab,  two blanks\n\nand an end"), time.Now())
	head, body, _ := strings.Cut(string(signed), "\r\n\r\n")
	for what, changed := range map[string]string{
		"on one line each": regexp.MustCompile(`\r\n[ \t]+`).ReplaceAllString(head, " ") + "\r\n\r\n" + body,
		"folded at every blank but the first": regexp.MustCompile(`([;,:.a-z0-9>]) ([a-zA-Z0-9<])`).ReplaceAllString(
			strings.ReplaceAll(head, ": ", ":\x00"), "$1\r\n\t$2"),
		"with lines on top": "Received: from a by b;\r\n\tSun, 27 Dec 2026 12:00:00 +0000\r\nReturn-Path: <x@y.example>\r\n" + string(signed),
		"with other blanks": head + "\r\n\r\n" + strings.ReplaceAll(body, "\t", " ") + "\r\n\r\n",
	} {
		if !strings.Contains(changed, "\r\n\r\n") {
			changed = strings.ReplaceAll(changed, "\x00", " ") + "\r\n\r\n" + body
		}
		if verdict := proof(t, unlisted, []byte(changed)).Signatures[0].Verdict; verdict != mailproof.VerdictPass {
			t.Errorf("%s the signature is %q:\n%s", what, verdict, changed)
		}
	}
}

// A SIGNATURE ENDS AFTER TWO DAYS, since it holds on a copy that anybody sends on, and is
// the same bytes for the same moment.
func TestASignatureEndsAfterTwoDays(t *testing.T) {
	t.Parallel()
	message := compose(t, house, letter(email.KindAnswer), "Hello")
	now := time.Now()
	for age, want := range map[time.Duration]mailproof.Verdict{
		0: mailproof.VerdictPass, 47 * time.Hour: mailproof.VerdictPass, 49 * time.Hour: mailproof.VerdictPermError,
	} {
		signed := sign(t, message, now.Add(-age))
		if verdict := proof(t, unlisted, signed).Signatures[0].Verdict; verdict != want {
			t.Errorf("a signature %s old is %q, want %q", age, verdict, want)
		}
		if !bytes.Equal(signed, sign(t, message, now.Add(-age))) {
			t.Error("one email signed twice for one moment is two emails")
		}
	}
	if bytes.Equal(sign(t, message, now), sign(t, message, now.Add(time.Minute))) {
		t.Error("the moment is not in the signature")
	}
}

// ANOTHER KEY HAS ANOTHER NAME, so a company whose key was lost gets an entry in the DNS
// that is missing, and not one that is wrong.
func TestAKeyIsNamedByItself(t *testing.T) {
	t.Parallel()
	text, err := mailout.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := mailout.ParseKey(text)
	if err != nil {
		t.Fatal(err)
	}
	names, records := map[string]bool{}, map[string]bool{}
	for _, key := range []crypto.Signer{signingKey(), other, signingKey()} {
		if bits := key.Public().(*rsa.PublicKey).N.BitLen(); bits != 2048 {
			t.Errorf("a key has %d bits", bits)
		}
		name, err := mailout.Selector(key.Public())
		if err != nil || !regexp.MustCompile(`^crewlet-[0-9a-f]{8}$`).MatchString(name) {
			t.Errorf("a key is called %q, %v", name, err)
		}
		record, err := mailout.KeyRecord(key.Public())
		if err != nil || !strings.HasPrefix(record, "v=DKIM1; k=rsa; p=MII") {
			t.Errorf("its entry is %q, %v", record, err)
		}
		der, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(record, "v=DKIM1; k=rsa; p="))
		if sum := sha256.Sum256(der); err != nil || name != "crewlet-"+hex.EncodeToString(sum[:])[:8] {
			t.Errorf("the name %q is not made of the key in the entry, %v", name, err)
		}
		names[name], records[record] = true, true
	}
	if len(names) != 2 || len(records) != 2 {
		t.Errorf("two keys have the names %v and %d entries", names, len(records))
	}
}

// WHAT IS NO KEY OF OURS IS SAID WITHOUT SHOWING IT, since the text may be somebody's secret
// all the same, and no email is signed with it.
func TestAKeyThatIsNoneIsRefusedUnseen(t *testing.T) {
	t.Parallel()
	good, err := mailout.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{
		"nothing":           "",
		"a password":        "hunter2-hunter2",
		"two keys":          good + good,
		"a key cut short":   good[:len(good)/2],
		"a broken key":      strings.Replace(good, "MII", "MIX", 1),
		"another PEM block": strings.ReplaceAll(good, "PRIVATE KEY", "PUBLIC KEY"),
	} {
		key, err := mailout.ParseKey(text)
		if err == nil || key != nil {
			t.Errorf("%s is taken for a key", what)
			continue
		}
		if len(text) > 0 && strings.Contains(err.Error(), text[:min(len(text), 12)]) {
			t.Errorf("%s: the error shows it: %v", what, err)
		}
	}
	curve, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mailout.Sign(compose(t, house, letter(email.KindAnswer), "Hello"), "agents.example.com", curve, time.Now()); err == nil {
		t.Error("an email is signed with a key that no DNS entry of ours can name")
	}
	if _, err := mailout.Sign([]byte("no header\r\n\r\ntext"), "agents.example.com", signingKey(), time.Now()); err == nil {
		t.Error("something that is no email is signed")
	}
	if _, err := mailout.Sign(compose(t, house, letter(email.KindAnswer), "Hello"), "a.example; d=b.example", signingKey(), time.Now()); err == nil {
		t.Error("a domain that is none is written into a signature")
	}
}
