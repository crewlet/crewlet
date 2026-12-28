package mailout

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/textcut"
)

// MaxText is how long an agent's words may be, in bytes. The check reads all of them, and
// this is as much as it reads of an email that came in (internal/email/mailread).
const MaxText = 100 << 10

// maxSubject is how much of a subject goes out, in bytes: a quarter of what a header line
// may hold (RFC 5322 section 2.1.1), and more than a mail program shows.
const maxSubject = 255

// House is the company an email leaves, as far as the email says something of it.
type House struct {
	// Company is its name, which stands on top of every email.
	Company string
	// Domain is what stands behind the @ of its agents' addresses.
	Domain string
	// Agent is the name of an agent by its handle, which stands beside its address. Where
	// this is nil or knows none, the handle does.
	Agent func(handle string) string
	// Contact is where somebody turns whom email can't help: an https address, or an email
	// address outside Domain.
	Contact string
	// Footer is the company's details, which stand below every email. It may be empty.
	Footer string
}

// Compose makes the finished email of what an agent wrote, before it is signed: the same
// bytes each time for the same email. Of m it takes the id ([email.MessageID] says which one
// that is), the agent, the kind, the receiver, the date, the subject, which in a thread is the
// other side's, and in Refers the messages of the thread before it, the one that it answers
// last. An error says what of these is missing or can't be used, and repeats nothing that
// anybody wrote.
func Compose(h House, m email.Message, text string) ([]byte, error) {
	from, err := email.Address(m.Agent, h.Domain)
	if err != nil {
		return nil, fmt.Errorf("mailout: the address of the agent that writes: %w", err)
	}
	company, subject := oneLine(h.Company), subjectOf(m)
	text = plainText(text)
	switch {
	case !slices.Contains([]email.Kind{email.KindAnswer, email.KindSentence, email.KindFirst, email.KindColleague}, m.Kind):
		return nil, errors.New("mailout: this is no kind of email that goes out")
	case m.ID == uuid.Nil || m.At.IsZero():
		return nil, errors.New("mailout: the email has no id or no date, and its bytes are made of both")
	case m.Party.Address.IsZero():
		return nil, errors.New("mailout: the email has no receiver")
	case company == "":
		return nil, errors.New("mailout: House.Company is empty, and every email says whose agent wrote it")
	case subject == "" || text == "":
		return nil, errors.New("mailout: the email has no subject or no text")
	case len(text) > MaxText:
		return nil, fmt.Errorf("mailout: the text has %d bytes, and at most %d go out", len(text), MaxText)
	}
	name := m.Agent
	if h.Agent != nil {
		if called := oneLine(h.Agent(m.Agent)); called != "" {
			name = called
		}
	}

	var out strings.Builder
	line := func(name, value string) { out.WriteString(name + ": " + value + "\r\n") }
	line("From", mailbox("From", name, from))
	line("To", m.Party.Address.String())
	line("Subject", unstructured("Subject", subject))
	line("Date", m.At.UTC().Format(time.RFC1123Z))
	line("Message-ID", "<"+email.MessageID(m.ID, from.Domain())+">")
	if ids := thread(m.Refers); len(ids) > 0 {
		line("In-Reply-To", ids[len(ids)-1])
		line("References", strings.Join(ids, "\r\n "))
	}
	if m.Kind == email.KindSentence {
		line("Auto-Submitted", "auto-replied")
	}
	line("MIME-Version", "1.0")
	line("Content-Type", "text/plain; charset=utf-8")
	line("Content-Transfer-Encoding", "quoted-printable")
	out.WriteString("\r\n")

	text = "I am an AI agent of " + strings.TrimSuffix(company, ".") + ".\n\n" + text + "\n"
	if footer := plainText(h.Footer); footer != "" {
		text += "\n-- \n" + footer + "\n"
	}
	quotedPrintable(&out, text)
	return []byte(out.String()), nil
}

// Sentence is the text of an [email.KindSentence]: what whoever wrote hears where no
// answer of an agent's goes out. It is empty for a system and a site, which nobody answers.
func Sentence(h House, to email.Party) string {
	const no = "I can't help with this by email."
	switch {
	case to.Who == email.WhoPerson:
		return no + " Please ask me in chat."
	case to.Who == email.WhoOutsider && h.Contact != "":
		// Without a full stop, which some mail programs take for a part of the address.
		return no + " Please contact " + h.Contact
	case to.Who == email.WhoOutsider:
		return no
	}
	return ""
}

// Envelope is what the other mail server is told of m before its text: the name of the
// server that sends it, whom a notice of failure goes back to, and the receiver. AN
// AUTOMATIC REPLY HAS NO RETURN ADDRESS, so that no other program answers it.
func Envelope(server string, m email.Message) smtptalk.Delivery {
	d := smtptalk.Delivery{Name: server, From: m.Return, To: m.Party.Address}
	if m.Kind == email.KindSentence {
		d.From = mailtext.Address{}
	}
	return d
}

// subjectOf is what the Subject line of m says. One in a thread begins as a mail program
// begins an answer, since some keep a thread together by its subject too.
func subjectOf(m email.Message) string {
	subject := oneLine(m.Subject)
	inThread := m.Kind == email.KindAnswer || m.Kind == email.KindSentence
	if inThread && !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = strings.TrimSpace("Re: " + subject)
	}
	return textcut.Within(subject, maxSubject)
}

// maxThread is how long a header line that names the thread may be, once it is unfolded (RFC
// 5537 section 3.4.4) and as it stands (RFC 5322 section 2.1.1).
const maxThread = 998

// thread is the ids that may stand on a header line, in their brackets. Of too many the
// first one stays, which began the thread, and the last ones, which the email answers.
// Strangers wrote them, so there can be many, and long ones.
func thread(ids []string) []string {
	var kept []string
	for _, id := range ids {
		if isID(id) {
			kept = append(kept, "<"+id+">")
		}
	}
	room := maxThread - len("In-Reply-To:") // the longer one of the two names
	if len(kept) > 0 && len(" "+kept[len(kept)-1]) > room {
		return nil
	}
	from := len(kept)
	for ; from > 1 && len(" "+kept[0])+len(" "+kept[from-1]) <= room; from-- {
		room -= len(" " + kept[from-1])
	}
	switch {
	case from <= 1:
		return kept
	case from == len(kept): // the last one leaves no room for the first
		return kept[from-1:]
	}
	return append(kept[:1], kept[from:]...)
}

// isID is whether id can stand between the brackets of a message id. A stranger wrote it.
func isID(id string) bool {
	return id != "" && isPlain(id) && !strings.ContainsAny(id, " <>")
}

// oneLine is text on one line, with one blank for each line end, control character and
// run of blanks in it.
func oneLine(text string) string {
	return strings.Join(strings.FieldsFunc(legible(text), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

// plainText is text as an email has it: a line ends in an LF, no blank line stands before
// the first or behind the last, and control characters are left out.
func plainText(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(legible(text)))
	return strings.TrimRightFunc(strings.TrimLeft(text, "\n"), unicode.IsSpace)
}

// legible is text with a sign that says so for what is no character in it, and without the
// signs that nobody sees and nothing needs: they could carry past everybody's eyes what the
// agent knows.
func legible(text string) string {
	var before rune
	return strings.Map(func(r rune) rune {
		needless := mailtext.IsUnseen(r) && !mailtext.IsNeeded(before, r)
		if before = r; needless {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, string(utf8.RuneError)))
}
