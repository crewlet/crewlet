package mailproof

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// maxWalk is how many of a longer name's labels a walk goes up through (RFC 9989 section
// 4.10). With the name itself that makes eight questions at most.
const maxWalk = 7

// record is one DMARC record, as far as it is used here.
type record struct {
	domain string // where it stands
	psd    string // y at a public suffix, n at an owner's topmost domain
	policy Policy // for the domain itself
	below  Policy // for the names below it, those that do not exist (np) too

	strictSPF, strictDKIM bool
	// void is whether the record applies to no mail: it has a policy that does not exist,
	// and names no place for reports (section 4.10.1). It counts all the same where the
	// owner of a name is looked for.
	void bool
}

// author is the writer's domain, with the record that speaks for it.
type author struct {
	domain string
	record record
	// found is whether there is one, and silent whether nobody said.
	found, silent bool
}

// author finds the record for the writer's domain: its own, else the one of the domain
// that stands for its owner, else the one of the public suffix (RFC 9989 section 4.10.1).
func (q *questions) author(ctx context.Context, domain string) author {
	r, found, err := q.record(ctx, domain)
	if !found && err == nil {
		var above []record
		above, err = q.walk(ctx, domain)
		if found = len(above) > 0; found {
			owner := organization(domain, above)
			at := slices.IndexFunc(above, func(r record) bool { return r.domain == owner })
			if at < 0 {
				at = len(above) - 1 // the suffix's
			}
			r = above[at]
		}
	}
	if err != nil {
		return author{domain: domain, silent: true}
	}
	return author{domain: domain, record: r, found: found && !r.void}
}

// Published is the DMARC record that speaks for a domain, which is in lower case, as [Check]
// finds it for a writer's: the domain's own, or one above it. The zero value is that there is
// none, and an error that nobody could say.
func Published(ctx context.Context, dns Resolver, domain string) (DMARC, error) {
	a := newQuestions(dns).author(ctx, domain)
	if a.silent {
		return DMARC{}, errSilent
	}
	return a.report(), nil
}

// report is the record as the result shows it.
func (a author) report() DMARC {
	if !a.found {
		return DMARC{}
	}
	policy := a.record.policy
	if a.record.domain != a.domain {
		policy = a.record.below
	}
	return DMARC{Domain: a.record.domain, Policy: policy, StrictSPF: a.record.strictSPF, StrictDKIM: a.record.strictDKIM}
}

// aligned is whether domain speaks for the writer's: it is the same, or both belong to one
// owner and the writer's record does not insist on the same (RFC 9989 section 4.4). It
// asks the DNS only where that matters.
func (q *questions) aligned(ctx context.Context, a author, domain string, strict, matters bool) Answer {
	known := related(domain, a.domain)
	switch {
	case known != Unknown:
		return known
	case a.silent:
		return Unknown
	case !a.found || strict:
		return No
	case !matters:
		return Unknown
	}
	his, err := q.walk(ctx, a.domain)
	if err != nil {
		return Unknown
	}
	owner := organization(a.domain, his)
	if !mailtext.IsWithin(domain, owner) {
		return No // whatever its records say
	}
	theirs, err := q.walk(ctx, domain)
	if err != nil {
		return Unknown
	}
	if organization(domain, theirs) != owner {
		return No
	}
	return Yes
}

// related is as much of whether domain speaks for the writer's as the two names say. Two
// customers of one public suffix never do for each other, nor do two of a service that shares
// its domain out, whatever a record above them says. The service itself may for each of them.
func related(domain, writer string) Answer {
	isService := mailtext.IsShared(domain) && mailtext.IsWithin(writer, domain)
	switch {
	case domain == writer:
		return Yes
	case mailtext.Registered(domain) != mailtext.Registered(writer):
		return No
	case mailtext.Owner(domain) != mailtext.Owner(writer) && !isService:
		return No
	}
	return Unknown
}

// walk finds the DMARC records from domain upwards, the lowest first (RFC 9989 section
// 4.10).
func (q *questions) walk(ctx context.Context, domain string) ([]record, error) {
	var found []record
	for _, name := range upwards(domain) {
		r, ok, err := q.record(ctx, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		found = append(found, r)
		// What stands above it could only give the owner more names, and [related] lets
		// none of those through. The standard stops at a record with psd alone.
		if r.psd == "y" || r.psd == "n" || len(name) <= len(mailtext.Registered(domain)) {
			break
		}
	}
	return found, nil
}

// upwards is the names a walk asks at.
func upwards(domain string) []string {
	labels := strings.Split(domain, ".")
	names := []string{domain}
	for n := min(len(labels)-1, maxWalk); n > 0; n-- {
		names = append(names, strings.Join(labels[len(labels)-n:], "."))
	}
	return names
}

// organization is the domain that stands for the owner of domain, by the records that a
// walk from it found (RFC 9989 section 4.10.2): the topmost one's, or the name below it
// where that is a public suffix. A suffix that forgets to say so is taken for the owner
// of all below it, which is why [related] comes first (section 11.8).
func organization(domain string, found []record) string {
	if len(found) == 0 {
		return domain
	}
	top := found[len(found)-1]
	if top.psd != "y" || top.domain == domain {
		return top.domain
	}
	below := strings.TrimSuffix(domain, "."+top.domain)
	return below[strings.LastIndexByte(below, '.')+1:] + "." + top.domain
}

// record is the DMARC record at domain, if there is one. Several are none (RFC 9989
// section 4.10).
func (q *questions) record(ctx context.Context, domain string) (record, bool, error) {
	texts, err := q.LookupTXT(ctx, "_dmarc."+domain)
	if err != nil {
		return record{}, false, err
	}
	texts = slices.DeleteFunc(slices.Clone(texts), func(text string) bool { return !isRecord(text) })
	if len(texts) != 1 {
		return record{}, false, nil
	}
	_, rest, _ := strings.Cut(texts[0], ";")
	// What is broken in it is passed over (section 4.8): a second `rua` is no reason to
	// lose mail.
	tags, _ := readTags(strings.ToLower(rest))
	r := record{domain: domain, psd: tags["psd"], policy: PolicyNone, below: PolicyNone,
		strictSPF: tags["aspf"] == "s", strictDKIM: tags["adkim"] == "s"}
	if !sound(tags) {
		r.void = !reports(tags["rua"])
		return r, true, nil
	}
	r.policy = Policy(tags["p"])
	r.below = r.policy
	if below, ok := tags["sp"]; ok {
		r.below = Policy(below)
	}
	if tags["t"] == "y" {
		r.policy, r.below = r.policy.milder(), r.below.milder()
	}
	return r, true, nil
}

// sound is whether p, and sp and np where they stand, are policies that exist. If one does
// not, the record counts as p=none where it names a place for reports, and else not at all
// (RFC 9989 section 4.10.1).
func sound(tags map[string]string) bool {
	for _, name := range []string{"sp", "np"} {
		if p, ok := tags[name]; ok && !Policy(p).Valid() {
			return false
		}
	}
	return Policy(tags["p"]).Valid()
}

// reports is whether one of the places that reports should go to can be read.
func reports(uris string) bool {
	for uri := range strings.SplitSeq(uris, ",") {
		if u, err := url.Parse(strings.TrimSpace(uri)); err == nil && u.Scheme != "" {
			return true
		}
	}
	return false
}

// isRecord is whether text begins as a DMARC record does (RFC 9989 section 4.7).
func isRecord(text string) bool {
	first, _, _ := strings.Cut(text, ";")
	name, version, _ := strings.Cut(first, "=")
	return strings.EqualFold(strings.TrimRight(name, " \t"), "v") && strings.Trim(version, " \t") == "DMARC1"
}

// milder is what a domain that is only trying a policy out means by it (`t=y`).
func (p Policy) milder() Policy {
	return Policies[max(slices.Index(Policies, p)-1, 0)]
}
