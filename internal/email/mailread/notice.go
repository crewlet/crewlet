package mailread

import (
	"bytes"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Notice is what a mail server says in its notice of a message that it could not deliver
// (RFC 3464). None of its words are among it.
type Notice struct {
	// Why is what its codes say of the reason.
	Why mailtext.Failure `json:"why"`
	// To is the address that it could not deliver to, where it names one. It is there to be
	// compared with the one that was written to, and to be shown to nobody.
	To mailtext.Address `json:"to,omitzero"`
}

// notFailed is what a report says of a message that is still tried, that arrived, or that went on
// to where no reports are sent (RFC 3464, section 2.3.3).
var notFailed = []string{"delayed", "delivered", "relayed", "expanded"}

// report is the part of a message in which a mail server's program tells another one what
// became of a message. One in a message that this one carries is about something else.
func (p *part) report() *part {
	if p.kind == "message/delivery-status" || p.kind == "message/global-delivery-status" {
		return p
	}
	for _, child := range p.parts {
		if found := child.report(); found != nil {
			return found
		}
	}
	return nil
}

// notice is what a message says of another one that came back, or nil where it is no such
// notice. WHAT CAN'T BE READ IS A FAILURE WITHOUT A REASON, since most reports are of one, and
// one that is not says so.
func (r *reader) notice(p *part) *Notice {
	report := p.report()
	if report == nil {
		return nil
	}
	data, fine := r.data(report), false
	// Lines about the report come first, and then some about each address, with an empty one
	// between them. An email of the engine's goes to one address, so what header lines may
	// take is plenty.
	for group := range bytes.SplitSeq(inCRLF(data[:min(len(data), mailtext.MaxHeader)]), []byte("\r\n\r\n")) {
		lines, _, err := mailtext.ReadHeader(slices.Concat(bytes.Trim(group, "\r\n"), crlf))
		if err != nil {
			continue
		}
		action, is := lines.First("Action")
		if action, _, _ = strings.Cut(action, " "); slices.Contains(notFailed, strings.ToLower(action)) {
			fine = true
			continue
		}
		if to, names := lines.First("Final-Recipient"); is || names {
			return &Notice{Why: whyOf(lines), To: addressOf(to)}
		}
	}
	if fine {
		return nil
	}
	return &Notice{Why: mailtext.Unsaid}
}

// whyOf is the reason in the lines about one address: by the status, or where that says none by
// the code in the last answer that the message got. Exim writes the status 5.0.0 whatever that
// answer was.
func whyOf(lines mailtext.Header) mailtext.Failure {
	status, _ := lines.First("Status")
	for _, text := range []string{status, answered(lines)} {
		code, _ := mailtext.CutStatus(text)
		if why := mailtext.FailureOf(code); why != mailtext.Unsaid {
			return why
		}
	}
	return mailtext.Unsaid
}

// answered is what stands in such an answer behind its number.
func answered(lines mailtext.Header) string {
	value, _ := lines.First("Diagnostic-Code")
	kind, answer, _ := strings.Cut(value, ";")
	const number = len("550 ")
	if answer = strings.TrimSpace(answer); !strings.EqualFold(strings.TrimSpace(kind), "smtp") || len(answer) < number {
		return ""
	}
	return answer[number:]
}

// addressOf is the address in such a line, behind the word that says what kind of one it is.
func addressOf(line string) mailtext.Address {
	address, _ := mailtext.ParseAddress(strings.Trim(line[strings.LastIndexByte(line, ';')+1:], " \t<>"))
	return address
}
