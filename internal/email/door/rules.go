package door

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// writer holds an email to who wrote it. domain is the agents' mail domain, and own are the
// company's own ones. It returns nothing where the email may go on.
func writer(p mailproof.Result, domain string, own []string) Outcome {
	switch p.Reason {
	case mailproof.ReasonBrokenHeader:
		return Broken
	case mailproof.ReasonNoFrom, mailproof.ReasonSeveralFrom, mailproof.ReasonBrokenFrom, mailproof.ReasonSeveralWriters:
		return NoWriter
	case mailproof.ReasonPrivateClient:
		return PrivateClient
	}
	from := p.Writer.Domain()
	// What an agent wrote is signed, and the signature holds wherever somebody sends the
	// email again. SPF can hold too, where other programs send from the same address.
	if within(from, []string{domain}) {
		return FromHere
	}
	switch p.Proven {
	case mailproof.Yes:
	case mailproof.No:
		if p.Reason == mailproof.ReasonOtherDomain {
			return OtherDomain
		}
		return Unproven
	default:
		return LaterDNS
	}
	if !within(from, own) {
		return ""
	}
	// One proof alone is one that others can bring about for a company's domain: SPF from
	// a mail service that it shares with them, and DKIM with an old email of the company's.
	switch p.Both {
	case mailproof.Yes:
		return ""
	case mailproof.No:
		return OwnDomain
	default:
		return LaterDNS
	}
}

// within is whether domain is one of list, or a name below one.
func within(domain string, list []string) bool {
	return slices.ContainsFunc(list, func(d string) bool {
		return strings.HasSuffix("."+strings.ToLower(domain), "."+strings.ToLower(d))
	})
}

// unlocked are the archives that go on where mailread couldn't look into them, which the check and
// the agent read: those that can have no password, and a zip, whose password it sees. OF ANY OTHER
// NOBODY CAN TELL whether it has one. That is a RAR, a 7z, and whatever is an archive by its name
// alone, since what opens a RAR looks for its beginning further in.
var unlocked = []string{
	"application/zip", "application/gzip", "application/x-bzip2", "application/x-xz", "application/zstd", "application/x-tar",
	"application/x-lzh-compressed", "application/vnd.ms-cab-compressed", "application/x-iso9660-image", "application/ms-tnef",
}

// files holds an email to what it carries. What a file is comes from its content, and from
// inside an archive.
func files(list []mailread.File) Outcome {
	for _, f := range list {
		switch f.Kind {
		case mailread.KindProgram:
			return Program
		case mailread.KindScript:
			return Script
		case mailread.KindMacros:
			return Macros
		case mailread.KindLockedArchive:
			return LockedArchive
		case mailread.KindArchive:
			if f.Closed && !slices.Contains(unlocked, f.Shown) {
				return SealedArchive
			}
		}
	}
	return ""
}

// isAutomatic is whether a program answered for somebody who is away: it says so (RFC 3834,
// section 5), or came with an empty return address. That one is for what must never be
// answered (RFC 5321, section 4.5.5), and Exchange's replies are told by nothing else.
func isAutomatic(h mailread.Header, from mailtext.Address) bool {
	return from.IsZero() || word(h.AutoSubmitted) == "auto-replied" || word(h.Precedence) == "auto_reply"
}

// isBulk is whether a program sent an email to many, or without being asked.
func isBulk(h mailread.Header) bool {
	submitted := word(h.AutoSubmitted)
	return submitted != "" && submitted != "no" || h.ListID != "" || h.ListUnsubscribe != "" ||
		slices.Contains([]string{"bulk", "list", "junk"}, word(h.Precedence))
}

// word is the first word of a header line, in lower case. A parameter or a comment may
// stand behind it.
func word(line string) string {
	return strings.ToLower(line[:strings.IndexAny(line+" ", " ;(")])
}

// refers are the emails that one says it goes on from, the one it answers last. Some programs
// name that one in In-Reply-To alone.
func refers(h mailread.Header) []string {
	list := h.References
	for _, id := range h.InReplyTo {
		if !slices.Contains(list, id) {
			list = append(list, id)
		}
	}
	return list
}

// isReport is whether an email is a mail server's report about another one (RFC 3464). At a
// return address an automatic reply may stand as well, and who takes that for a report
// tells the agent that its email never arrived.
func isReport(list []mailread.File) bool {
	return slices.ContainsFunc(list, func(f mailread.File) bool {
		return f.Stated == "message/delivery-status" || f.Stated == "message/global-delivery-status"
	})
}

// recipient is an address the door took, and whom it stands for.
type recipient struct {
	address mailtext.Address
	target  email.Target
}

// inOrder are whom an email is for, each agent once, in the order in which the first is to
// answer: as the email names them in To, then as in Cc, and then as the other server did.
func inOrder(to []recipient, h mailread.Header) []email.Target {
	var list []email.Target
	add := func(t email.Target) {
		if !slices.Contains(list, t) {
			list = append(list, t)
		}
	}
	for _, named := range slices.Concat(h.To, h.Cc) {
		for _, r := range to {
			if r.address.Key() == named.Address.Key() {
				add(r.target)
			}
		}
	}
	for _, r := range to {
		add(r.target)
	}
	return list
}
