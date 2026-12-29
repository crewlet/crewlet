package door

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

const (
	// lately is how old an email is at most that somebody sends here now. Other servers try for
	// five days to bring one (RFC 5321, section 4.5.4.1), so nobody honest brings an older one.
	lately = 7 * 24 * time.Hour
	// ahead is how far ahead of this server's clock its writer's may be: no time zone that somebody
	// forgot to set is further off.
	ahead = 24 * time.Hour
)

// doubt is why nothing shows that whoever an email names as its writer sent it to an agent now, and
// nothing where the return address, its lines and the signatures say so. to is who is to answer it,
// the first of [inOrder]: any other agent gets a copy, which wakes nobody. Whether it is HIS at all
// is what [mailproof.Result.Both] says.
//
// NO LINE BUT THE DATE HAS TO BE SIGNED. Microsoft 365 signs neither To nor Cc, and Proton no
// Content-Type, so whoever asked for those would take all their users for strangers.
func doubt(p mailproof.Result, from, to mailtext.Address, h mailread.Header) email.Doubt {
	isAgent := func(a mailtext.Address) bool { return a.Key() == to.Key() }
	named, his := isNamed(h.To, isAgent) || isNamed(h.Cc, isAgent), linesOf(p, h)
	switch age := time.Since(h.Date); {
	case !isHis(from, p.Writer):
		return email.DoubtReturn
	case !named && (h.More || h.ToUnread || h.CcUnread):
		return email.DoubtUnread
	case !named:
		return email.DoubtReceiver
	case !isNamed(his.names, isAgent):
		return email.DoubtUnsigned
	case h.Date.IsZero() || age > lately || age < -ahead || slices.Contains(p.Unproven, mailproof.LineDate):
		return email.DoubtDate
	}
	return ""
}

// sentHere is whether anything shows that its writer sent an email to the company, whose domains own are.
// One of which nothing does is a stray. Two things do: a line of his names an address of the company's, or
// a server that his domain lists brought it under his own return address, as it does for whoever is on
// Bcc. NEITHER A SIGNATURE NOR SUCH A SERVER IS ENOUGH BY ITSELF. The first holds on every copy, and a mail
// service sends one customer's email on for another.
//
// Where more receivers stand on his lines than are read, the company may be among them.
func sentHere(p mailproof.Result, from mailtext.Address, own []string, h mailread.Header) mailproof.Answer {
	switch his := linesOf(p, h); {
	case his.more, isNamed(his.names, at(own)):
		return mailproof.Yes
	case !isHis(from, p.Writer):
		return mailproof.No
	}
	return p.SPF.Proves()
}

// lines are whom To and Cc name as far as those can be taken for the writer's own, and whether more
// stand there than were read.
type lines struct {
	names []mailread.Recipient
	more  bool
}

// linesOf are the lines of a writer whom p proves. WHERE A SIGNATURE IS OVER ONE OF THE TWO THE OTHER
// ONE COUNTS FOR NOTHING: whoever has an email to somebody else can put it on top. That costs whoever
// writes from iCloud, which signs To and not Cc, and names the company on Cc alone. Where it is over
// neither, as at Microsoft 365, both count. Of a To line that isn't there nobody can tell, so an open Cc
// line counts only beside an open To line. Which of the two holds more than was read nobody can tell
// either, so that counts only where both do.
//
// A LINE THAT CAN'T BE READ ISN'T ONE THAT HOLDS MORE. Whoever gets an email chooses the name and the
// address that stand there for him, and can choose ones that no program reads.
func linesOf(p mailproof.Result, h mailread.Header) lines {
	openTo, openCc := slices.Contains(p.Unproven, mailproof.LineTo), slices.Contains(p.Unproven, mailproof.LineCc)
	switch {
	case openCc && !openTo:
		return lines{names: h.To}
	case openTo && !openCc && (len(h.Cc) > 0 || h.CcUnread):
		return lines{names: h.Cc}
	}
	return lines{names: slices.Concat(h.To, h.Cc), more: h.More}
}

// isFromOwn is whether the writer's own server brought the email for him, as far as anybody can
// tell: one that his domain lists did. ANOTHER RETURN ADDRESS SAYS NOTHING AGAINST THAT, since a
// help desk, a shop or a listed system has one for each email. Only where a colleague writes it
// does, since such a server can be sending theirs on.
func isFromOwn(p mailproof.Result, w email.Party) bool {
	return p.SPF.Proves() == mailproof.Yes && w.Doubt != email.DoubtReturn
}

// isHis is whether a return address is the writer's own. Some companies put a tag in front of it on
// the way out, by which they know their own notices of failure (`prvs=TAG=dana@example.com`, BATV).
func isHis(from, writer mailtext.Address) bool {
	name := strings.ToLower(from.Local())
	if tagged, found := strings.CutPrefix(name, "prvs="); found {
		_, name, _ = strings.Cut(tagged, "=")
	}
	return name+"@"+from.Domain() == writer.Key()
}

// isNamed is whether a line names an address that is one of those.
func isNamed(line []mailread.Recipient, is func(mailtext.Address) bool) bool {
	return slices.ContainsFunc(line, func(r mailread.Recipient) bool { return is(r.Address) })
}

// at is whether an address is at one of some domains, or below one.
func at(domains []string) func(mailtext.Address) bool {
	return func(a mailtext.Address) bool { return within(a.Domain(), domains) }
}
