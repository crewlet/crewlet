package door

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// longest is the longest contact that a company can name (`email.contact`).
var longest = "https://example.com/" + strings.Repeat("c", 254-len("https://example.com/"))

// full is a verdict in which all is said that there can be.
func full(o Outcome) verdict {
	v := verdict{Outcome: o, until: time.Date(2027, time.September, 30, 23, 59, 0, 0, time.UTC)}
	if o == Stopped {
		v.ref = email.Ref(returned)
	}
	return v
}

// The outcomes by what the other mail server does then. They are written out here, and not
// taken from the lines: a no that became a "later" is brought again for days, and a "later"
// that became a no is an email that is lost.
var (
	yeses  = []Outcome{Open, Silent, Accepted, Held, Automatic, Returned, Again, Dropped}
	laters = []Outcome{Closed, PrivateClient, NoProxyLine, UnlistedProxy, Busy, NetworkBusy, Alone, LaterDirectory, LaterChecks, LaterBook, LaterServer,
		LaterPlace, LaterRoom, LaterDNS, LaterClosed, LaterWord, LaterFault, Unfinished}
	noes = []Outcome{NoSuchAddress, Broken, TooLong, NoWriter, FromHere, Unproven, OtherDomain, OwnDomain, Program, Script, Macros,
		LockedArchive, SealedArchive, Bulk, ShutOut, NoRoom, Stopped}
)

// TestEveryOutcomeIsAYesALaterOrANo as it stands above, each once. A budget that is used up for
// weeks is a no among them, or its sender would learn after days of trying what is known now.
func TestEveryOutcomeIsAYesALaterOrANo(t *testing.T) {
	t.Parallel()
	for class, list := range map[int][]Outcome{2: yeses, 4: laters, 5: noes} {
		for _, o := range list {
			if a := full(o).answer(""); a.Code/100 != class || full(o).isNo() != (class == 5) {
				t.Errorf("%s is answered with %d, want a %dyz", o, a.Code, class)
			}
		}
	}
	// Which of them are of a connection, so that nobody counts one as an email.
	connection := []Outcome{Open, Silent, Closed, PrivateClient, NoProxyLine, UnlistedProxy, Busy, NetworkBusy}
	for _, o := range Outcomes() {
		if o.OfConnection() != slices.Contains(connection, o) {
			t.Errorf("%s is of a connection: %t", o, o.OfConnection())
		}
	}
	all := slices.Sorted(slices.Values(slices.Concat(yeses, laters, noes)))
	if got := slices.Sorted(slices.Values(Outcomes())); !slices.Equal(got, all) {
		t.Errorf("the outcomes are\n%v\nand here stand\n%v", got, all)
	}
}

// TestARefusalSpeaksOfTheMessageAndNamesTheContact: whoever is turned away learns why, and
// where a person is. A mailing service that reads something about an address in it could
// stop writing to that agent for good.
func TestARefusalSpeaksOfTheMessageAndNamesTheContact(t *testing.T) {
	t.Parallel()
	address := regexp.MustCompile(`(?i)address|mailbox|recipient|account|user|unknown|exist`)
	const contact = "help@example.com"
	for _, o := range Outcomes() {
		if a := full(o).answer(contact); strings.Contains(a.Text, " Contact: "+contact) == (a.Code == yes) {
			t.Errorf("%s names where to turn, or doesn't and should: %s", o, a.Text)
		}
	}
	for _, o := range noes {
		a := full(o).answer(contact)
		if o == NoSuchAddress {
			if a.Code != 550 || a.Enhanced != "5.1.1" {
				t.Errorf("an address that isn't there is answered %d %s", a.Code, a.Enhanced)
			}
			continue
		}
		if !strings.HasPrefix(a.Text, "Message not accepted") || address.MatchString(strings.Replace(a.Text, contact, "", 1)) {
			t.Errorf("%s does not speak of the message: %s", o, a.Text)
		}
		if strings.HasPrefix(a.Enhanced, "5.1.") || strings.HasPrefix(a.Enhanced, "5.2.") {
			t.Errorf("%s has the code %s, which is about an address", o, a.Enhanced)
		}
	}
	// The same for spam and for an attack, and with what finds the email again.
	v := full(Stopped)
	if a := v.answer(contact); a.Text != "Message not accepted by our automatic check. Wrong? Contact: "+contact+" Ref "+v.ref {
		t.Errorf("the check's refusal is: %s", a.Text)
	}
}

// TestEveryWordFitsOneLine holds each to what one line of SMTP can carry (RFC 5321, section
// 4.5.3.1.5), with the longest contact there can be, and to what every mail server can show.
func TestEveryWordFitsOneLine(t *testing.T) {
	t.Parallel()
	answers := map[Outcome]smtptalk.Answer{"a good client": goodClient, "a good sender": goodSender, "a good recipient": goodRecipient}
	for _, o := range Outcomes() {
		answers[o] = full(o).answer(longest)
	}
	for o, a := range answers {
		said := strconv.Itoa(a.Code) + " " + a.Enhanced + " " + a.Text + "\r\n"
		if len(said) > 512 {
			t.Errorf("%s takes %d bytes: %s", o, len(said), said)
		}
		if strings.ContainsFunc(a.Text, func(r rune) bool { return r < ' ' || r > '~' }) {
			t.Errorf("%s is not printable ASCII on one line: %q", o, a.Text)
		}
		if strings.Contains(a.Text, "UNTIL") {
			t.Errorf("%s leaves something out: %s", o, a.Text)
		}
		if a.Code != yes && len(a.Text) <= len(" Contact: ")+len(longest) {
			t.Errorf("%s has no words", o)
		}
	}
}

// TestEveryOutcomeHasItsOwnLine: each is counted under a name of its own, and its two codes
// say the same (RFC 2034, section 4).
func TestEveryOutcomeHasItsOwnLine(t *testing.T) {
	t.Parallel()
	seen, shape := map[Outcome]bool{}, regexp.MustCompile(`^[245]\.\d{1,3}\.\d{1,3}$`)
	for _, w := range words {
		if seen[w.outcome] || !w.outcome.Valid() || !regexp.MustCompile(`^[a-z_]+$`).MatchString(string(w.outcome)) {
			t.Errorf("%q stands there twice, or is no name", w.outcome)
		}
		seen[w.outcome] = true
		if class := strconv.Itoa(w.code / 100); !shape.MatchString(w.enhanced) || w.enhanced[:1] != class {
			t.Errorf("%s has the codes %d and %s", w.outcome, w.code, w.enhanced)
		}
		if w.code != yes && (w.code < 400 || w.code > 599) {
			t.Errorf("%s has the code %d, which is neither a yes nor a no", w.outcome, w.code)
		}
	}
	for _, o := range []Outcome{"", "ok", "Accepted"} {
		if o.Valid() || (verdict{Outcome: o}).answer("").Code == yes {
			t.Errorf("%q is taken for an outcome", o)
		}
	}
}

// TestADayIsNamedWithItsZone: whoever reads it may be anywhere.
func TestADayIsNamedWithItsZone(t *testing.T) {
	t.Parallel()
	berlin := time.FixedZone("CET", 3600)
	v := verdict{Outcome: NoRoom, until: time.Date(2027, time.February, 1, 0, 0, 0, 0, berlin)}
	if said := v.answer("").Text; !strings.HasSuffix(said, "until 31 January 2027 23:00 UTC.") {
		t.Errorf("a month that ends at midnight in Berlin is said to end so: %s", said)
	}
	if said := (verdict{Outcome: NoRoom}).answer("").Text; !strings.HasSuffix(said, " for now.") {
		t.Errorf("an end that nobody knows is said so: %s", said)
	}
}
