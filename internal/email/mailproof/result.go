package mailproof

import (
	"reflect"
	"slices"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Answer is yes, no, or that nobody can tell now.
type Answer string

// The answers. Unknown is for what a later try may settle: a DNS server that did not
// answer is that, and a domain without a record is not.
const (
	Yes     Answer = "yes"
	No      Answer = "no"
	Unknown Answer = "unknown"
)

// Answers is the closed set.
var Answers = []Answer{Yes, No, Unknown}

// Valid reports whether a is one of [Answers].
func (a Answer) Valid() bool { return slices.Contains(Answers, a) }

// and is whether both a and b are so. One no settles it, whatever nobody can tell.
func (a Answer) and(b Answer) Answer {
	switch {
	case a == No || b == No:
		return No
	case a == Unknown || b == Unknown:
		return Unknown
	}
	return Yes
}

// or is whether a or b is so. One yes settles it, whatever nobody can tell.
func (a Answer) or(b Answer) Answer {
	switch {
	case a == Yes || b == Yes:
		return Yes
	case a == Unknown || b == Unknown:
		return Unknown
	}
	return No
}

// Verdict is how one proof came out, in the words of RFC 8601 section 2.7, which are
// SPF's own too.
type Verdict string

// The verdicts. Only a pass proves anything.
const (
	// VerdictPass is a server that the domain lists, or a signature that holds.
	VerdictPass Verdict = "pass"
	// VerdictNone is no SPF record, or no domain to look for one at.
	VerdictNone Verdict = "none"
	// VerdictNeutral is an SPF record that says nothing about this server, or a
	// signature that cannot be read.
	VerdictNeutral Verdict = "neutral"
	// VerdictSoftFail is an SPF record that doubts this server.
	VerdictSoftFail Verdict = "softfail"
	// VerdictFail is an SPF record that refuses this server, or a signature that does
	// not hold: the message was changed, or another key signed it.
	VerdictFail Verdict = "fail"
	// VerdictPolicy is a signature that does not count, whether it holds or not: it is not
	// over all of the body, or not over every line that it has to be, it uses another
	// algorithm than rsa-sha256 and ed25519-sha256, or it names more lines than an honest
	// one. In a body with half a line end none counts.
	VerdictPolicy Verdict = "policy"
	// VerdictTempError is a DNS server that did not answer.
	VerdictTempError Verdict = "temperror"
	// VerdictPermError is an SPF record that is broken or asks too much, or a
	// signature that is past its time, or whose key is missing, withdrawn, broken or
	// too short.
	VerdictPermError Verdict = "permerror"
)

// Verdicts is the closed set.
var Verdicts = []Verdict{VerdictPass, VerdictNone, VerdictNeutral, VerdictSoftFail, VerdictFail,
	VerdictPolicy, VerdictTempError, VerdictPermError}

// Valid reports whether v is one of [Verdicts].
func (v Verdict) Valid() bool { return slices.Contains(Verdicts, v) }

// holds is whether a proof that came out like this holds.
func (v Verdict) holds() Answer {
	switch v {
	case VerdictPass:
		return Yes
	case VerdictTempError:
		return Unknown
	}
	return No
}

// Reason is why a writer is not proven.
type Reason string

// The reasons.
const (
	// ReasonBrokenHeader is a no: the header lines are not ones ([mailtext.ErrHeader]).
	ReasonBrokenHeader Reason = "broken_header"
	// ReasonNoFrom is a no: there is no From line, or no address on it.
	ReasonNoFrom Reason = "no_from"
	// ReasonSeveralFrom is a no: there is more than one From line.
	ReasonSeveralFrom Reason = "several_from"
	// ReasonBrokenFrom is a no: something on the From line is no address.
	ReasonBrokenFrom Reason = "broken_from"
	// ReasonSeveralWriters is a no: there is more than one address on the From line.
	ReasonSeveralWriters Reason = "several_writers"
	// ReasonPrivateClient is that nobody can tell: the client's address is not one on the
	// public internet, so what stands between it and the engine has put its own in place
	// of the other server's.
	ReasonPrivateClient Reason = "private_client"

	// ReasonUnproven is a no: nothing proves anything.
	ReasonUnproven Reason = "unproven"
	// ReasonOtherDomain is a no: what is proven is another domain than the writer's.
	ReasonOtherDomain Reason = "other_domain"
	// ReasonNoAnswer is that nobody can tell: a DNS server did not answer.
	ReasonNoAnswer Reason = "no_dns_answer"
	// ReasonTooManyQuestions is that nobody can tell: the message takes more than
	// [MaxQuestions].
	ReasonTooManyQuestions Reason = "too_many_questions"
)

// early are the reasons for which nobody looks at the proofs.
var early = []Reason{ReasonBrokenHeader, ReasonNoFrom, ReasonSeveralFrom, ReasonBrokenFrom, ReasonSeveralWriters, ReasonPrivateClient}

// Reasons is the closed set.
var Reasons = append(slices.Clip(early), ReasonUnproven, ReasonOtherDomain, ReasonNoAnswer, ReasonTooManyQuestions)

// Valid reports whether r is one of [Reasons].
func (r Reason) Valid() bool { return slices.Contains(Reasons, r) }

// Policy is what a domain asks to be done with a message in its name that is not proven.
type Policy string

// The policies.
const (
	PolicyNone       Policy = "none"
	PolicyQuarantine Policy = "quarantine"
	PolicyReject     Policy = "reject"
)

// Policies is the closed set, from the mildest.
var Policies = []Policy{PolicyNone, PolicyQuarantine, PolicyReject}

// Valid reports whether p is one of [Policies].
func (p Policy) Valid() bool { return slices.Contains(Policies, p) }

// Line is the name of a header line, in lower case.
type Line string

// The lines that a message has once at most (RFC 5322 section 3.6, RFC 2045 section 3, RFC
// 2183) and a reader goes by, but for From and Subject: a signature that counts is over
// those.
const (
	LineCc                      Line = "cc"
	LineContentDisposition      Line = "content-disposition"
	LineContentTransferEncoding Line = "content-transfer-encoding"
	LineContentType             Line = "content-type"
	LineDate                    Line = "date"
	LineInReplyTo               Line = "in-reply-to"
	LineMessageID               Line = "message-id"
	LineMIMEVersion             Line = "mime-version"
	LineReferences              Line = "references"
	LineReplyTo                 Line = "reply-to"
	LineSender                  Line = "sender"
	LineTo                      Line = "to"
)

// Lines is the closed set.
var Lines = []Line{LineCc, LineContentDisposition, LineContentTransferEncoding, LineContentType, LineDate, LineInReplyTo,
	LineMessageID, LineMIMEVersion, LineReferences, LineReplyTo, LineSender, LineTo}

// Valid reports whether l is one of [Lines].
func (l Line) Valid() bool { return slices.Contains(Lines, l) }

// DMARC is the record that speaks for the writer's domain.
type DMARC struct {
	// Domain is where the record stands: at the writer's domain, or above it.
	Domain string `json:"domain"`
	// Policy is what the record asks for. It is reported and decides nothing.
	Policy Policy `json:"policy"`
	// StrictSPF and StrictDKIM are whether the record takes such a proof from the
	// writer's very domain only, and from no other of the same owner.
	StrictSPF  bool `json:"strict_spf,omitempty"`
	StrictDKIM bool `json:"strict_dkim,omitempty"`
}

// Proof is one thing that may prove a writer, and how it came out.
type Proof struct {
	// Domain is whose word it is: who lists the server, or who signed. It is empty
	// where none can be read.
	Domain  string  `json:"domain,omitempty"`
	Verdict Verdict `json:"verdict"`
	// Aligned is whether Domain speaks for the writer's (RFC 9989 section 4.4). The DNS
	// is not asked about it for a proof that failed, so there it may be [Unknown].
	Aligned Answer `json:"aligned"`
}

// Proves is whether p proves the writer: it holds, and its domain speaks for the writer's.
func (p Proof) Proves() Answer { return p.Verdict.holds().and(p.Aligned) }

// valid is whether p is one that there can be for a writer at that domain. relaxed is
// whether his DMARC record takes a proof from another domain of his owner's.
func (p Proof) valid(writer string, relaxed bool) bool {
	domain, err := mailtext.ParseDomain(p.Domain)
	known := related(p.Domain, writer)
	return p.Verdict.Valid() && p.Aligned.Valid() && (p.Domain == "" && p.Verdict.holds() == No || err == nil && domain == p.Domain) &&
		(p.Aligned == known || known == Unknown && (p.Aligned != Yes || relaxed))
}

// Result is what [Check] found out about one message.
type Result struct {
	// Writer is the address on the From line, proven or not. It is none where the
	// message has not exactly one, and where nobody looked ([ReasonPrivateClient]).
	Writer mailtext.Address `json:"writer,omitzero"`
	// Name is the name beside that address, without the characters nobody can see.
	Name string `json:"name,omitempty" untrusted:"name"`
	// Shown, Sender and ReplyTo are other addresses, which a reader may take for the
	// writer's: the first one on the From line itself, on a Sender line and on a
	// Reply-To line. They are signs, and decide nothing.
	Shown   mailtext.Address `json:"shown,omitzero"`
	Sender  mailtext.Address `json:"sender,omitzero"`
	ReplyTo mailtext.Address `json:"reply_to,omitzero"`

	// Proven is whether the writer's domain stands behind the message, and Reason is
	// why that is not a yes.
	Proven Answer `json:"proven"`
	Reason Reason `json:"reason,omitempty"`
	// Domain is the writer's domain where Proven is a yes, and empty where it is not.
	Domain string `json:"domain,omitempty"`
	// Both is whether SPF and a signature each prove the writer without the other.
	Both Answer `json:"both"`
	// Unproven is which of the [Lines] in the message may be somebody else's, though a
	// signature proves the writer: none that does is over them. Whoever has such a message
	// can send it on with a new date and ID, or with a Content-Type that has a reader find
	// other words in the body that was signed. SPF CHANGES NOTHING ABOUT THAT: it says which
	// server brought the message, and that one may be sending it on. Where no signature
	// proves the writer there is nothing that one leaves open, and this is empty.
	Unproven []Line `json:"unproven,omitempty"`

	// SPF and Signatures are the proofs, none where nobody looked at them. The
	// signatures are the first [MaxSignatures] from the top.
	SPF        Proof   `json:"spf,omitzero"`
	Signatures []Proof `json:"signatures,omitempty"`
	// DMARC is none where there is no such record, where the one there is applies to no
	// mail (RFC 9989 section 4.10.1), and where the DNS did not say.
	DMARC DMARC `json:"dmarc,omitzero"`
}

// unread is the result for a message whose proofs nobody looks at, for an [early] reason.
func unread(why Reason) Result {
	answer := No
	if why == ReasonPrivateClient {
		answer = Unknown
	}
	return Result{Proven: answer, Reason: why, Both: answer}
}

// Signed is whether a signature proves the writer.
func (r Result) Signed() Answer {
	signed := No
	for _, s := range r.Signatures {
		signed = signed.or(s.Proves())
	}
	return signed
}

// sum is r with what its proofs come to. spent is whether the message took more questions
// than there are.
func (r Result) sum(spent bool) Result {
	signed := r.Signed()
	elsewhere := slices.ContainsFunc(append([]Proof{r.SPF}, r.Signatures...), func(p Proof) bool { return p.Verdict == VerdictPass })
	r.Proven, r.Both = r.SPF.Proves().or(signed), r.SPF.Proves().and(signed)
	r.Reason, r.Domain = "", ""
	switch {
	case r.Proven == Yes:
		r.Domain = r.Writer.Domain()
	case r.Proven == Unknown && spent:
		r.Reason = ReasonTooManyQuestions
	case r.Proven == Unknown:
		r.Reason = ReasonNoAnswer
	case elsewhere:
		r.Reason = ReasonOtherDomain
	default:
		r.Reason = ReasonUnproven
	}
	return r
}

// unproven is what [Result.Unproven] says of a message with these header lines, whose
// signatures are over the ones called over.
func (r Result) unproven(header mailtext.Header, over [][]string) (open []Line) {
	if r.Signed() != Yes {
		return nil
	}
	for _, line := range Lines {
		_, found := header.First(string(line))
		for i, s := range r.Signatures {
			found = found && (s.Proves() != Yes || !slices.Contains(over[i], string(line)))
		}
		if found {
			open = append(open, line)
		}
	}
	return open
}

// Valid reports whether r holds together: its words are ones there are, its parts fit each
// other, and its sum is what they come to. It is for whoever gets r from the process that
// read the message, since a stranger wrote what that process reads. That the parts are true
// it does not say: whoever has taken the process over can make up some that fit.
func (r Result) Valid() bool {
	if slices.Contains(early, r.Reason) {
		return reflect.DeepEqual(r, unread(r.Reason))
	}
	writer, record := r.Writer.Domain(), r.DMARC != DMARC{}
	others := []string{r.Shown.Key(), r.Sender.Key(), r.ReplyTo.Key()}
	unproven := slices.DeleteFunc(slices.Clone(Lines), func(l Line) bool { return !slices.Contains(r.Unproven, l) })
	return !r.Writer.IsZero() && len(r.Name) <= maxName && r.Name == visible(r.Name) && !slices.Contains(others, r.Writer.Key()) &&
		r.SPF.valid(writer, record && !r.DMARC.StrictSPF) && r.SPF.Verdict != VerdictPolicy && len(r.Signatures) <= MaxSignatures &&
		!slices.ContainsFunc(r.Signatures, func(s Proof) bool {
			return !s.valid(writer, record && !r.DMARC.StrictDKIM) || s.Verdict == VerdictNone || s.Verdict == VerdictSoftFail
		}) &&
		(!record || r.DMARC.Policy.Valid() && mailtext.IsWithin(writer, r.DMARC.Domain)) &&
		slices.Equal(r.Unproven, unproven) && (len(unproven) == 0 || r.Signed() == Yes) &&
		reflect.DeepEqual(r, r.sum(r.Reason == ReasonTooManyQuestions))
}
