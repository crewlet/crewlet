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
	named := isNamed(h.To, to) || isNamed(h.Cc, to)
	switch age := time.Since(h.Date); {
	case !isHis(from, p.Writer):
		return email.DoubtReturn
	case !named && h.More:
		return email.DoubtUnread
	case !named:
		return email.DoubtReceiver
	case !isNamedByHim(p, to, h):
		return email.DoubtUnsigned
	case h.Date.IsZero() || age > lately || age < -ahead || slices.Contains(p.Unproven, mailproof.LineDate):
		return email.DoubtDate
	}
	return ""
}

// isNamedByHim is whether To or Cc names somebody on a line that can be taken for the writer's own.
// WHERE A SIGNATURE IS OVER ONE OF THE TWO THE OTHER ONE COUNTS FOR NOTHING: whoever has an email to
// somebody else can put it on top. That costs whoever writes from iCloud, which signs To and not
// Cc, and names the agent on Cc alone. Where it is over neither, as at Microsoft 365, both count. Of
// a To line that isn't there nobody can tell, so an open Cc line counts only beside an open To line.
func isNamedByHim(p mailproof.Result, to mailtext.Address, h mailread.Header) bool {
	openTo := slices.Contains(p.Unproven, mailproof.LineTo)
	signedCc := len(h.Cc) > 0 && !slices.Contains(p.Unproven, mailproof.LineCc)
	if isNamed(h.To, to) && !(openTo && signedCc) {
		return true
	}
	return isNamed(h.Cc, to) && (openTo || signedCc)
}

// isFromOwn is whether the writer's own server brought the email for him, as far as anybody can
// tell: one that his domain lists did. ANOTHER RETURN ADDRESS SAYS NOTHING AGAINST THAT, since a
// help desk, a shop or a listed system has one for each email. It has to be the writer's own only
// where the address is a colleague's who isn't seen to have sent it (w has a [email.Party.Doubt]
// then): such a server can be sending it on.
func isFromOwn(p mailproof.Result, from mailtext.Address, w email.Party) bool {
	return p.SPF.Proves() == mailproof.Yes && (w.Doubt == "" || isHis(from, p.Writer))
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

// isNamed is whether a line names an address.
func isNamed(line []mailread.Recipient, a mailtext.Address) bool {
	return slices.ContainsFunc(line, func(r mailread.Recipient) bool { return r.Address.Key() == a.Key() })
}
