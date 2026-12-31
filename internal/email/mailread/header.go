package mailread

import (
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

// headerOf reads the header lines of the message that the engine needs. subjects are the
// first Subject and, where there are several, the last: some programs show the one, some
// the other.
func (r *reader) headerOf(h mailtext.Header) (head Header, subjects []string) {
	subject, _ := h.First("Subject")
	subject = mailtext.Words(subject)
	subjects = []string{textcut.Bytes(r.path(subject), maxLine)}
	if all := h.All("Subject"); len(all) > 1 {
		subjects = append(subjects, textcut.Bytes(r.words(all[len(all)-1]), maxLine))
		r.sign(SignSecondSubject, len(all)-1, subjects[1])
	}
	head = Header{
		InReplyTo: r.ids(h, "In-Reply-To"), References: r.ids(h, "References"), Date: r.date(h), Subject: repeatable(subject),
		AutoSubmitted: r.line(h, "Auto-Submitted"), Precedence: r.line(h, "Precedence"),
		ListID: r.line(h, "List-Id"), ListUnsubscribe: r.line(h, "List-Unsubscribe"),
	}
	if ids := r.ids(h, "Message-ID"); len(ids) > 0 {
		head.MessageID = ids[0]
	}
	room := maxPeople
	head.To, head.ToUnread = r.recipients(h, "To", MaxRecipients, &room, &head.More)
	head.Cc, head.CcUnread = r.recipients(h, "Cc", MaxRecipients-len(head.To), &room, &head.More)
	return head, subjects
}

// repeatable is a subject for an answer to repeat ([Header].Subject).
func repeatable(subject string) string {
	return textcut.Bytes(strings.Join(strings.Fields(repeated(subject)), " "), maxLine)
}

// words is free text of a header line, as a person sees it.
func (r *reader) words(line string) string { return r.path(mailtext.Words(line)) }

// line is the first line called name, as far as a line goes.
func (r *reader) line(h mailtext.Header, name string) string {
	value, _ := h.First(name)
	return textcut.Bytes(r.words(value), maxLine)
}

// date is when the writer says the message was sent.
func (r *reader) date(h mailtext.Header) time.Time {
	line, _ := h.First("Date")
	if line == "" {
		return time.Time{}
	}
	at, err := mail.ParseDate(line)
	// A year of five digits, which an hour before the end of 9999 has in another zone,
	// can't be written as JSON.
	if at = at.UTC(); err != nil || at.Year() < 1 || at.Year() > 9999 {
		r.sign(SignBrokenLine, 1, "Date")
		return time.Time{}
	}
	return at
}

// recipients are the first addresses of the lines called name: at most most of them, and no
// more than room holds in JSON. more is set where the lines name others too, and unread is whether
// one of them can't be read.
func (r *reader) recipients(h mailtext.Header, name string, most int, room *int, more *bool) (list []Recipient, unread bool) {
	for _, line := range h.All(name) {
		named, err := mailtext.ParseAddresses(line)
		if err != nil {
			r.sign(SignBrokenLine, 1, name)
			unread = true
			if last := mailtext.LastAddress(line); !last.IsZero() {
				named = []mailtext.Named{{Address: last}}
			}
		}
		for _, n := range named {
			one := Recipient{Name: r.name(n.Name, maxName), Address: n.Address}
			if *room -= one.weight(); *room < 0 || len(list) == most {
				*more = true
				return list, unread
			}
			list = append(list, one)
		}
	}
	return list, unread
}

// ids are the message IDs in the lines called name. Of too many the first stays, which
// began the thread, and the last ones, which the message answers.
func (r *reader) ids(h mailtext.Header, name string) (ids []string) {
	for _, line := range h.All(name) {
		if !strings.Contains(line, "<") {
			// Some programs forget the brackets. In-Reply-To once held phrases too.
			if line = strings.TrimSpace(line); isID(line) && strings.Contains(line, "@") {
				ids = append(ids, line)
			}
			continue
		}
		for line != "" {
			var id string
			_, line, _ = strings.Cut(line, "<")
			id, line, _ = strings.Cut(line, ">")
			if isID(id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) > MaxIDs {
		ids = slices.Concat(ids[:1], ids[len(ids)-MaxIDs+1:])
	}
	for weigh(ids) > maxIDs {
		ids = slices.Delete(ids, 1, 2)
	}
	return ids
}

// weigh is what ids come to in JSON.
func weigh(ids []string) (n int) {
	for _, id := range ids {
		n += kept.Len(id)
	}
	return n
}

// isID is whether id can stand between the brackets of a message ID on a header line that
// the engine writes.
func isID(id string) bool {
	return id != "" && len(id) <= maxID && !strings.ContainsFunc(id, func(c rune) bool {
		return c <= ' ' || c > '~' || c == '<' || c == '>'
	})
}
