package door

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestOnlyWhatIsSentHereNowIsSentHereNow takes from an email that Dana sent to Maya a minute ago one
// thing after another that says so. A signature holds on every copy of it, and SPF says no more
// than which server brought one.
//
// Mutations, each red: leave out any part of the rule.
func TestOnlyWhatIsSentHereNowIsSentHereNow(t *testing.T) {
	t.Parallel()
	const dana, maya, ben = "dana@example.com", "maya@" + domain, "ben@" + domain
	now := time.Now()
	date := []mailproof.Line{mailproof.LineDate}
	to := func(list ...string) (line []mailread.Recipient) {
		for _, a := range list {
			line = append(line, mailread.Recipient{Address: address(a)})
		}
		return line
	}
	for _, c := range []struct {
		what     string
		returns  string
		came     []string // for whom it was brought
		to, cc   []mailread.Recipient
		date     time.Time
		unproven []mailproof.Line
		want     email.Doubt
	}{
		{"as she sent it", dana, []string{maya}, to(maya), nil, now, nil, ""},
		{"with other lines that nobody signed", dana, []string{maya}, to(maya), nil, now, []mailproof.Line{mailproof.LineTo, mailproof.LineContentType}, ""},

		{"her address in capitals", "Dana@Example.COM", []string{maya}, to(maya), nil, now, nil, ""},
		{"with her company's tag in front", "prvs=0123abcdef=dana@example.com", []string{maya}, to(maya), nil, now, nil, ""},
		{"with such a tag in capitals", "PRVS=0123ABCDEF=Dana@example.com", []string{maya}, to(maya), nil, now, nil, ""},
		{"with such a tag and another's name", "prvs=0123abcdef=omar@example.com", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},
		{"with half such a tag", "prvs=dana@example.com", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},
		{"another mailbox at her company", "help@example.com", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},
		{"her name at another domain", "dana@mail.example.com", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},
		{"an address of hers with a tag behind", "dana+maya=agents.example.com@example.com", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},
		{"no return address", "", []string{maya}, to(maya), nil, now, nil, email.DoubtReturn},

		{"with Maya on Cc", dana, []string{maya}, to(ben), to(maya), now, nil, ""},
		{"with Maya in capitals", dana, []string{maya}, to("Maya@Agents.Example.Com"), nil, now, nil, ""},
		{"to two who are both named", dana, []string{maya, ben}, to(ben), to(maya), now, nil, ""},
		{"to two of whom one is named", dana, []string{maya, ben}, to(ben), nil, now, nil, email.DoubtReceiver},
		{"to another agent", dana, []string{maya}, to(ben), nil, now, nil, email.DoubtReceiver},
		{"to nobody", dana, []string{maya}, nil, nil, now, nil, email.DoubtReceiver},

		{"nearly a week ago", dana, []string{maya}, to(maya), nil, now.Add(-7*24*time.Hour + time.Hour), nil, ""},
		{"over a week ago", dana, []string{maya}, to(maya), nil, now.Add(-7*24*time.Hour - time.Hour), nil, email.DoubtDate},
		{"by a clock that runs ahead", dana, []string{maya}, to(maya), nil, now.Add(23 * time.Hour), nil, ""},
		{"in a day and an hour", dana, []string{maya}, to(maya), nil, now.Add(25 * time.Hour), nil, email.DoubtDate},
		{"without a date", dana, []string{maya}, to(maya), nil, time.Time{}, nil, email.DoubtDate},
		{"with a date that nobody signed", dana, []string{maya}, to(maya), nil, now, date, email.DoubtDate},
	} {
		var came []recipient
		for _, a := range c.came {
			came = append(came, recipient{address: address(a)})
		}
		proof := mailproof.Result{Writer: address(dana), Unproven: c.unproven}
		if got := doubt(proof, address(c.returns), came, mailread.Header{To: c.to, Cc: c.cc, Date: c.date}); got != c.want {
			t.Errorf("%s: what speaks against it is %q, want %q", c.what, got, c.want)
		}
	}
}

// TestTheirOwnServerBringsItForThem: a server that the writer's domain lists, whatever the return
// address is, since many an honest one is made for that email alone. Only where the address is a
// colleague's who isn't seen to have sent it that server can be sending it on, and another return
// address says so.
//
// Mutations, each red: ask SPF alone; ask the return address of everybody; ask it alone.
func TestTheirOwnServerBringsItForThem(t *testing.T) {
	t.Parallel()
	const dana, another = "dana@example.com", "bounces+17@example.com"
	unlisted := mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictSoftFail, Aligned: mailproof.Yes}
	for _, c := range []struct {
		spf     mailproof.Proof
		returns string
		doubt   email.Doubt
		want    bool
	}{
		{holds("example.com"), dana, "", true}, {holds("example.com"), another, "", true}, {unlisted, dana, "", false},
		{holds("example.com"), dana, email.DoubtReceiver, true}, {holds("example.com"), another, email.DoubtReturn, false},
		{unlisted, dana, email.DoubtProof, false},
	} {
		if got := isFromOwn(mailproof.Result{Writer: address(dana), SPF: c.spf}, address(c.returns), email.Party{Doubt: c.doubt}); got != c.want {
			t.Errorf("with %+v, the return address %s and the doubt %q her own server brought it for her: %v", c.spf, c.returns, c.doubt, got)
		}
	}
}
