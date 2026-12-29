package mailserver

import (
	"cmp"
	"crypto/tls"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// longName is a name of 253 characters, the longest there is, that begins with first.
func longName(first string) string {
	label := strings.Repeat("a", 63)
	name := first + "." + strings.Join([]string{label, label, label, label}, ".")
	return name[:253-len(".example.com")] + ".example.com"
}

// longAddress is one of 254 characters.
func longAddress(t testing.TB, first string) mailtext.Address {
	t.Helper()
	domain := longName("b")[12:]
	return address(t, first+strings.Repeat("x", 254-len(first)-1-len(domain))+"@"+domain)
}

// THE FULLEST THAT AN HONEST PROCESS SAYS IS NO LIE, or an email that has the most of
// everything would be refused as somebody's who got in.
func TestTheFullestIsNoLie(t *testing.T) {
	writer := longAddress(t, "ada")
	fails := func(first string) mailproof.Proof {
		return mailproof.Proof{Domain: longName(first), Verdict: mailproof.VerdictPermError, Aligned: mailproof.No}
	}
	proof := proving{Received: mostReceived, Result: &mailproof.Result{
		Writer: writer, Name: strings.Repeat(`"`, 254), Shown: longAddress(t, "shown"), Sender: longAddress(t, "sender"), ReplyTo: longAddress(t, "reply"),
		Proven: mailproof.Yes, Domain: writer.Domain(), Both: mailproof.No, Unproven: mailproof.Lines,
		SPF: mailproof.Proof{Domain: longName("c"), Verdict: mailproof.VerdictSoftFail, Aligned: mailproof.No},
		Signatures: []mailproof.Proof{{Domain: writer.Domain(), Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes},
			fails("d"), fails("e"), fails("f"), fails("g")},
		DMARC: mailproof.DMARC{Domain: writer.Domain(), Policy: mailproof.PolicyQuarantine, StrictSPF: true, StrictDKIM: true},
	}}
	if len(proof.Result.Signatures) != mailproof.MaxSignatures || !proof.Result.Valid() {
		t.Fatalf("this is no proof there can be: %+v", proof.Result)
	}

	full := mailread.Message{
		Text: "\u27e6subject\u27e7 Hello\n\n\u27e6text\u27e7\n" + strings.Repeat("\u20ac", 30_000),
		Header: mailread.Header{MessageID: strings.Repeat("m", 900), More: true, ToUnread: true, CcUnread: true, Date: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC), Subject: strings.Repeat(`"`, 900),
			AutoSubmitted: "auto-replied", Precedence: "bulk", ListID: "<list.example.com>", ListUnsubscribe: "<https://example.com/>"},
	}
	for n := range mailread.MaxIDs {
		full.Header.InReplyTo = append(full.Header.InReplyTo, fmt.Sprintf("%d@example.com", n))
		full.Header.References = append(full.Header.References, fmt.Sprintf("%d@example.org", n))
	}
	for n := range mailread.MaxRecipients {
		full.Header.To = append(full.Header.To, mailread.Recipient{Name: "somebody", Address: address(t, fmt.Sprintf("a%d@example.com", n))})
	}
	for range mailread.MaxFiles {
		full.Files = append(full.Files, mailread.File{Name: strings.Repeat("n", 80), Stated: strings.Repeat("s", 80), Shown: strings.Repeat("t", 80),
			Holds: strings.Repeat("h", 80), Size: mailread.MaxMessage, Kind: mailread.KindMessage, Closed: true})
	}
	for n := 1; n < len(full.Files); n++ {
		full.Files[n].In = 1
	}
	for _, kind := range []mailread.SignKind{mailread.SignNotShown, mailread.SignTransparent, mailread.SignTiny, mailread.SignNoRoom, mailread.SignOffPage,
		mailread.SignSameColor, mailread.SignLinkElsewhere, mailread.SignNoWidth, mailread.SignDirection, mailread.SignTagLetters, mailread.SignMixedLetters,
		mailread.SignUnknownSet, mailread.SignContradiction, mailread.SignSecondSubject, mailread.SignBrokenPart, mailread.SignBrokenLine} {
		full.Signs = append(full.Signs, mailread.Sign{Kind: kind, Count: 1, Example: "example"})
	}
	if err := full.Validate(); err != nil {
		t.Fatalf("this is no reading there can be: %v", err)
	}

	result := smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 450, Enhanced: "4.999.999", Text: strings.Repeat(`"`, 500), Encrypted: true}
	if !result.Valid() {
		t.Fatalf("this is no result there can be: %+v", result)
	}

	cipher := slices.MaxFunc(slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()), func(a, b *tls.CipherSuite) int { return cmp.Compare(len(a.Name), len(b.Name)) })
	mail := talking{What: askedMail, Helo: strings.Repeat(`"`, smtptalk.MaxHelo), Encryption: "TLS 1.2 " + cipher.Name, Address: longAddress(t, "ada")}

	for name, c := range map[string]struct {
		said, to any
		most     int
	}{
		"a question":         {&proving{Ask: &question{Kind: kindTXT, Name: longName("a") + "."}}, &proving{}, maxProving},
		"a proof":            {&proof, &proving{}, maxProving},
		"a reading":          {&reading{full}, &reading{}, mailread.MaxJSON},
		"a delivery":         {&delivering{Result: &result}, &delivering{}, maxDelivering},
		"an email of a talk": {&mail, &talking{}, maxAsking},
	} {
		text, err := jsonv2.Marshal(c.said)
		if err != nil {
			t.Fatal(err)
		}
		if err := strictly(text, c.to); err != nil || !reflect.DeepEqual(c.said, c.to) {
			t.Errorf("%s of %d bytes comes to %+v, %v", name, len(text), c.to, err)
		}
		if t.Logf("%s takes %d bytes of the %d that it may", name, len(text), c.most); len(text) > c.most*3/4 {
			t.Errorf("%s leaves no room for what else it may have to say some day", name)
		}
	}
}

// What a process says is held to its length and to how much is in it BEFORE the engine makes
// anything of it: an empty object is two bytes there, and a hundred here.
func TestAMessageIsHeldToItsSize(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		to   any
	}{
		"a proof that is too long":     {`{"result":null` + strings.Repeat(" ", maxProving) + `}`, &proving{}},
		"a delivery that is too long":  {`{"wants":true` + strings.Repeat(" ", maxDelivering) + `}`, &delivering{}},
		"a talk that is too long":      {`{"what":"message"` + strings.Repeat(" ", maxAsking) + `}`, &talking{}},
		"a reading that is too long":   {`{"text":"x"` + strings.Repeat(" ", mailread.MaxJSON) + `}`, &reading{}},
		"a reading of too many things": {`{"files":[` + strings.Repeat("{},", maxValues/2) + `{}]}`, &reading{}},
	} {
		if err := strictly([]byte(c.text), c.to); err == nil {
			t.Errorf("%s is read", name)
		}
	}
	most := `{"files":[` + strings.TrimSuffix(strings.Repeat("{},", (maxValues-5)/2), ",") + `]}`
	if err := strictly([]byte(most), &reading{}); err != nil {
		t.Errorf("one with as many things as may be is not read: %v", err)
	}
}
