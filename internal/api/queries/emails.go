package queries

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/unseen"
	"github.com/crewlet/crewlet/internal/words"
)

// THE COMPANY'S EMAIL, READ BY PEOPLE: `email_messages` lists what its agents got and sent, and
// `email_message` is one email with its words as plain text. The original is no answer of a
// question but a download (internal/api/emailapi).
//
// Both are decided by [authz.ActionEmailRead] on the agent whose email it is: its leads and
// administrators, and never an agent or Ask Crewlet. An email can carry a link that signs
// somebody in, and those that the checks refused or held must reach no model at all.
//
// AN ADDRESS STANDS IN NO URL, which every proxy on the way writes down. So a list is narrowed
// to one in a body: on the socket, or at `POST /email/messages/search`.

// EmailBook is the book of all the company's emails, as this surface reads it
// ([emaildomain.Book]).
type EmailBook interface {
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
}

// defaultEmails is how many emails one page shows where nobody says: two screens of them. At most
// it is as many as the book lists at once.
const defaultEmails = 50

// EmailsAnswer is one page of `email_messages`, the newest first or the largest.
type EmailsAnswer struct {
	// Emails is always a list.
	Emails []EmailRow `json:"emails"`
	// More is whether there are others behind the last one. Next is where they begin, for
	// `before`, and absent for a list of the largest, which has no next page.
	More bool   `json:"more"`
	Next string `json:"next,omitempty"`
}

// EmailRow is one email as a list shows it, without a word of its text.
type EmailRow struct {
	ID uuid.UUID `json:"id"`
	// Thread is the conversation it belongs to, and Answers the email it is an answer to,
	// both absent for one that has none.
	Thread  uuid.UUID `json:"thread,omitzero"`
	Answers uuid.UUID `json:"answers,omitzero"`
	Agent   string    `json:"agent"`
	// Out is one that the agent sent.
	Out   bool        `json:"out"`
	Kind  email.Kind  `json:"kind"`
	State email.State `json:"state"`
	// Reason is why it is in that state: the name of a rule, a word of the checks, a line of
	// another mail server's, which begins with its code, or a few words of Crewlet's own. Said
	// is that in a sentence, absent where there is nothing to say beside the state or the words.
	Reason string `json:"reason,omitempty" untrusted:"name"`
	Said   string `json:"said,omitempty" untrusted:"name"`
	// Ref is what the refusal of an email by the checks ended in.
	Ref     string     `json:"ref,omitempty"`
	Party   EmailParty `json:"party"`
	Subject string     `json:"subject" untrusted:"name"`
	// At is when it came or was written, Due when Crewlet looks at it again, and AnswerBy
	// when whoever wrote it has to have heard something. Late is that this has passed. Of a stray
	// ([email.Message.Stray]) neither is said, since its writer was promised nothing.
	At       time.Time `json:"at"`
	Due      time.Time `json:"due,omitzero"`
	AnswerBy time.Time `json:"answer_by,omitzero"`
	Late     bool      `json:"late"`
	// Tries is how often its delivery was tried, and Rewrites how often its agent was asked
	// for other words.
	Tries    int `json:"tries"`
	Rewrites int `json:"rewrites"`
	// Encryption is how one that the agent sent went to the mail server that took it, absent until one
	// did and where nobody can tell.
	Encryption email.Encryption `json:"encryption,omitempty"`
	// Size is how many bytes of the files' space it takes.
	Size int64 `json:"size"`
}

// EmailParty is the other side of an email: whom Crewlet takes it for, and why.
type EmailParty struct {
	// Who is `person`, `system`, `site` or `outsider`, and empty where a rule refused an email before
	// anybody could tell.
	Who     email.Who `json:"who,omitempty"`
	Address string    `json:"address,omitempty" untrusted:"name"`
	// Name is what they call themselves, which nothing proves.
	Name string `json:"name,omitempty" untrusted:"name"`
	// Seat is the person's seat, the name of the system, or the domain of the site.
	Seat string `json:"seat,omitempty"`
	// Proof is what proves the address.
	Proof string `json:"proof,omitempty"`
	// Doubt says what nothing shows of an outsider's email: that it is from the person of the
	// company whose address it has, and that its writer sent it to the company at all.
	Doubt string `json:"doubt,omitempty"`
}

// EmailAnswer is `email_message`: one email and what it says.
type EmailAnswer struct {
	Email EmailRow `json:"email"`
	// Text is the email as plain text: of one that came in the very copy that its agent
	// reads, and of one that goes out the agent's words as they leave. Nothing is kept of what a
	// refused email says, nor of an automatic reply.
	Text string `json:"text" untrusted:"fence"`
	// Unseen is how many signs that nobody sees were taken out of an email that goes out, and
	// UnseenText what they say where they are letters. The check judges both, so without them its
	// word about a harmless text looks like a mistake.
	Unseen     int    `json:"unseen"`
	UnseenText string `json:"unseen_text,omitempty" untrusted:"fence"`
	// Order is who asked for an email that goes out, and for what.
	Order string `json:"order,omitempty" untrusted:"fence"`
	// Turn is the turn of its agent in which an email that goes out was written, by the turn's id.
	Turn string `json:"turn,omitempty"`
	// Original is whether the email can be downloaded as it came, or as it was to leave.
	Original bool `json:"original"`
}

// emailMessages answers `email_messages`.
//
// ONE AGENT'S EMAIL IS READ BY WHOEVER LEADS IT, and every agent's at once by an administrator:
// a list that names no agent is of all of them.
func (s Sources) emailMessages(ctx context.Context, p Params) (any, error) {
	f, limit, err := emailFilter(p)
	if err != nil {
		return nil, err
	}
	if err = s.mayReadEmailOf(ctx, "email_messages", f.Agent); err != nil {
		return nil, err
	}
	shown, more, err := s.EmailBook.List(ctx, f)
	if err != nil {
		return nil, err
	}
	if len(shown) > limit {
		shown, more = shown[:limit], true
	}
	out := EmailsAnswer{Emails: make([]EmailRow, len(shown)), More: more}
	for i, m := range shown {
		out.Emails[i] = NewEmailRow(m)
	}
	if more && !f.Largest && len(shown) > 0 {
		out.Next = encodeEmailCursor(shown[len(shown)-1])
	}
	return out, nil
}

// emailMessage answers `email_message`.
func (s Sources) emailMessage(ctx context.Context, p Params) (any, error) {
	id, err := uuid.Parse(strings.TrimSpace(p.String("id")))
	if err != nil { // and what stood there isn't repeated: it can be an address
		return nil, fmt.Errorf("%w: an email is named by its id, which a list of emails shows", ErrBadParams)
	}
	m, err := s.ReadableEmail(ctx, id)
	if err != nil {
		return nil, err
	}
	out := EmailAnswer{Email: NewEmailRow(m)}
	if m.Size == 0 {
		return out, nil
	}
	body, err := s.EmailBook.Body(ctx, m.ID)
	if err != nil {
		return nil, emailFileFailure(err)
	}
	out.Text, out.Order, out.Turn, out.Original = body.Text, body.Order, body.Turn, !m.Out || len(body.Bytes) > 0
	out.Unseen, out.UnseenText = utf8.RuneCountInString(body.Unseen), unseen.Letters(body.Unseen)
	return out, nil
}

// emailFileFailure is why the file of an email could not be read: it was erased just now, it is
// broken for good, or the store of files doesn't answer.
func emailFileFailure(err error) error {
	switch {
	case errors.Is(err, email.ErrLost):
		return ErrNotFound
	case errors.Is(err, emaildomain.ErrUnreadable):
		return err
	}
	return fmt.Errorf("%w: the file of this email can't be read at the moment: %w", ErrUnavailable, err)
}

// ReadableEmail is the email with this id, once it is decided that the caller may read it: what
// `email_message` and the download of the original are answered from.
//
// WHOSE IT IS STANDS ON THE EMAIL ALONE. So the right is asked first without that: an
// administrator is let in, and whoever leads nobody, any agent and Ask Crewlet are refused
// before anything is read. Then it is asked on the agent. The email of one that has gone is
// nobody's to lead, also where another agent has its handle by now.
func (s Sources) ReadableEmail(ctx context.Context, id uuid.UUID) (email.Message, error) {
	principal, how := iam.From(ctx)
	if how == iam.Unknown {
		return email.Message{}, unresolved(ctx, "email_message")
	}
	first := authz.Decide(ctx, principal, authz.ActionEmailRead, authz.Object{Kind: authz.KindPerson, ID: id.String(),
		Owner: authz.UnresolvedOwner, Unresolved: true}, s.Chart, s.FleetTime)
	switch {
	case first.Allowed, errors.Is(first.Err, authz.ErrUnresolved):
	case first.Unknown():
		return email.Message{}, fmt.Errorf("%w: this node cannot decide %s yet: %w", ErrUnavailable,
			authz.ActionEmailRead, first.Err)
	default:
		return email.Message{}, NewRefusal("email_message", first)
	}
	m, err := s.oneEmail(ctx, email.Filter{ID: id})
	if first.Allowed {
		return m, err
	}
	if err == nil {
		_, err = s.oneEmail(ctx, email.Filter{ID: id, Agent: m.Agent})
	}
	if err == nil {
		err = s.mayReadEmailOf(ctx, "email_message", m.Agent)
	}
	// A LEAD HEARS THAT IT IS NOT THERE of an email that they may not read, whoever's it is, as of one that was erased:
	// that there is one is an administrator's to know.
	if _, refused := errors.AsType[*Refusal](err); refused {
		err = ErrNotFound
	}
	if err != nil {
		return email.Message{}, err
	}
	return m, nil
}

// oneEmail is the email whose id f names, or [ErrNotFound]. IT IS HELD TO THAT ID: one of nothing
// but zeros leaves no email out of a list, and would answer the newest.
func (s Sources) oneEmail(ctx context.Context, f email.Filter) (email.Message, error) {
	shown, _, err := s.EmailBook.List(ctx, f)
	if err != nil {
		return email.Message{}, err
	}
	if len(shown) == 0 || shown[0].ID != f.ID {
		return email.Message{}, ErrNotFound
	}
	return shown[0], nil
}

// mayReadEmailOf decides whether the caller may read the email of one agent, or of all of them
// where agent is empty, which is nobody's to lead.
//
// NOBODY READS IT AS THEIR OWN. No agent does, so whoever sits in the agent's seat is a person who
// got it after the agent, and what the agent got and sent before is an administrator's to read.
func (s Sources) mayReadEmailOf(ctx context.Context, what, agent string) error {
	principal, how := iam.From(ctx)
	if how == iam.Unknown {
		return unresolved(ctx, what)
	}
	if agent != "" && agent != principal.Seat && agent != principal.Login {
		return s.mayRead(ctx, principal, authz.ActionEmailRead, agent)
	}
	d := authz.Decide(ctx, principal, authz.ActionEmailRead, authz.Object{Kind: authz.KindCompany,
		Owner: authz.UnresolvedOwner}, s.Chart, s.FleetTime)
	if d.Unknown() {
		return fmt.Errorf("%w: this node cannot decide %s yet: %w", ErrUnavailable, authz.ActionEmailRead, d.Err)
	}
	if !d.Allowed {
		return NewRefusal(what, d)
	}
	return nil
}

// ---- what a list is asked for ------------------------------------------- //

// emailAsks are the parameters of a list of emails, and what each has to be.
var emailAsks = map[string]string{
	"address":    "one email address, such as jane@example.com",
	"agent":      "the handle of an agent",
	"before":     "the `next` that a page of emails answered",
	"largest":    "true or false",
	"limit":      "a number",
	"older_than": "a time such as 2026-01-31T00:00:00Z",
	"ref":        "the eight signs that a refusal ends in, such as 7K2F-9XQ1",
	"state":      "one or several of " + words.And(stateNames()),
	"thread":     "the id of a conversation, which a list of emails shows",
}

// emailFilter reads which emails a list shows, and how many at most.
//
// NOTHING IS PASSED OVER, neither a name nobody knows nor a list where one text belongs: whoever
// asks for one person's emails and slips would get everybody's. No refusal repeats what stood
// there, which can be an address.
func emailFilter(p Params) (f email.Filter, limit int, err error) {
	refused := func(name string) (email.Filter, int, error) {
		return email.Filter{}, 0, fmt.Errorf("%w: %s has to be %s", ErrBadParams, name, emailAsks[name])
	}
	for _, name := range p.Keys() {
		_, text := p.values[name].(string)
		switch {
		case emailAsks[name] == "":
			return f, 0, fmt.Errorf("%w: a list of emails is asked for with %s, and nothing else", ErrBadParams,
				words.And(slices.Sorted(maps.Keys(emailAsks))))
		case !text && p.values[name] != nil && !slices.Contains([]string{"largest", "limit", "state"}, name):
			return refused(name)
		}
	}
	text := func(name string) string { return strings.TrimSpace(p.String(name)) }
	f.Agent = strings.TrimPrefix(text("agent"), "@")
	if raw := text("address"); raw != "" {
		if p.InURL() {
			return f, 0, fmt.Errorf("%w: an address stands in no URL, since others write those down: "+
				"send it in the body of POST /email/messages/search", ErrBadParams)
		}
		if f.Address, err = mailtext.ParseAddress(raw); err != nil {
			return refused("address")
		}
	}
	if raw := text("ref"); raw != "" {
		var ok bool
		if f.Ref, ok = email.ParseRef(raw); !ok {
			return refused("ref")
		}
	}
	if raw := text("thread"); raw != "" {
		if f.Thread, err = uuid.Parse(raw); err != nil || f.Thread == uuid.Nil {
			return refused("thread")
		}
	}
	listed, ok := p.List("state")
	for _, one := range strings.Split(strings.Join(listed, ","), ",") {
		state := email.State(strings.TrimSpace(one))
		switch {
		case !ok || state != "" && !state.Valid():
			return refused("state")
		case state != "" && !slices.Contains(f.States, state):
			f.States = append(f.States, state)
		}
	}
	if f.Largest, err = boolParam(p, "largest", false); err != nil {
		return refused("largest")
	}
	// The zero time leaves no email out, as if no date had been named.
	if f.Before, err = instantParam(p, "older_than"); err != nil || f.Before.IsZero() && text("older_than") != "" {
		return refused("older_than")
	}
	if raw := text("before"); raw != "" {
		at, id, ok := decodeEmailCursor(raw)
		switch {
		case !ok:
			return refused("before")
		case f.Largest:
			return f, 0, fmt.Errorf("%w: a list of the largest emails has no next page: leave out before or largest", ErrBadParams)
		case f.Before.IsZero() || at.Before(f.Before): // a page never goes back over a date
			f.Before, f.BeforeID = at, id
		}
	}
	return f, Clamp(p.Int("limit", 0), defaultEmails, emaildomain.ListMost), nil
}

func stateNames() []string {
	names := make([]string, len(email.States))
	for i, s := range email.States {
		names[i] = string(s)
	}
	return names
}

// encodeEmailCursor is the place behind an email in a list. It is opaque, as that of a page of
// turns is ([encodeTurnCursor]): several emails are of one moment, so it holds a time and an id.
func encodeEmailCursor(m email.Message) string {
	return base64.RawURLEncoding.EncodeToString([]byte(m.At.UTC().Format(time.RFC3339Nano) + " " + m.ID.String()))
}

func decodeEmailCursor(raw string) (at time.Time, id uuid.UUID, ok bool) {
	text, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	stamp, name, _ := strings.Cut(string(text), " ")
	if at, err = time.Parse(time.RFC3339Nano, stamp); err != nil {
		return time.Time{}, uuid.Nil, false
	}
	id, err = uuid.Parse(name)
	return at.UTC(), id, err == nil && id != uuid.Nil && !at.IsZero()
}

// ---- what a person is shown --------------------------------------------- //

// NewEmailRow is m as a person is shown it.
func NewEmailRow(m email.Message) EmailRow {
	row := EmailRow{ID: m.ID, Thread: m.Thread, Answers: m.Answers, Agent: m.Agent, Out: m.Out, Kind: m.Kind, State: m.State,
		Reason: m.Reason, Said: emailSaid(m), Subject: m.About(), At: m.At, Due: m.Due, AnswerBy: m.AnswerBy, Late: m.Late,
		Tries: m.Tries, Rewrites: m.Rewrites, Encryption: m.Encryption, Size: m.Size,
		Party: EmailParty{Who: m.Party.Who, Address: m.Party.Address.String(), Name: m.Party.Name, Seat: m.Party.Seat,
			Proof: m.Party.Proof}}
	if m.Party.Doubt != "" && !m.Out {
		row.Party.Doubt = "This is the address of one of your people. The email counts as an outsider's, for nothing shows that " +
			"they sent it to the agent then" + m.Party.Doubt.Because() + "."
	}
	if m.Stray {
		row.AnswerBy, row.Late = time.Time{}, false
		row.Party.Doubt = strings.TrimSpace(row.Party.Doubt + " Nothing shows that they sent it to the company: it may be a copy that " +
			"somebody else sent on.")
	}
	if m.State == email.StateRefused && slices.Contains(email.WordsIn, email.Word(m.Reason)) {
		row.Ref = email.Ref(m.ID) // which only a refusal of the checks ends in: a rule says itself what is wrong
	}
	return row
}

// emailSaid is why an email is where it is, in a sentence. What another mail server said is
// marked as that. Crewlet's own words about a delivery that reached no server, and a reason that
// this build doesn't know, stand for themselves.
func emailSaid(m email.Message) string {
	switch {
	case m.Out && theirWords.MatchString(m.Reason):
		return "The other mail server said: " + m.Reason
	case m.Out && saidBack[m.Reason] != "" && m.State == email.StateUnsure:
		return "One copy of it came back: " + saidBack[m.Reason]
	case m.Out && saidBack[m.Reason] != "":
		return "It came back: " + saidBack[m.Reason]
	case m.Out:
		return saidOut[m.Reason]
	case m.Reason == "":
		return saidKind[m.Kind]
	}
	return saidIn[m.Reason]
}

// theirWords is a line of the mail server that was to take an email of ours: each begins with a
// code (RFC 5321, 4.2), and no words of Crewlet's own do.
var theirWords = regexp.MustCompile(`^[2-5][0-5][0-9]([ -]|$)`)

// saidKind is of what no reason is kept, since the kind says it all.
var saidKind = map[email.Kind]string{
	email.KindAutomatic: "An automatic reply. Of its words nothing is kept.",
	email.KindReturned:  "Another mail server's notice that an email didn't arrive. Of its words nothing is kept.",
}

// saidIn is why an email that came in is where it is: by a rule, which internal/email/door
// names, by a word of the checks, or by what the book did with it.
var saidIn = map[string]string{
	"broken":         "It is broken, has too many parts, or came through too many servers.",
	"too_long":       "It is too large, or what is packed in it is.",
	"no_writer":      "Its From line doesn't name exactly one writer.",
	"from_here":      "Its From line names the agents' own mail domain, and it came from outside.",
	"unproven":       "Neither SPF nor DKIM proves that it comes from the domain in its From line.",
	"other_domain":   "What SPF or DKIM proves is another domain than the one in its From line.",
	"own_domain":     "Its From line names a domain of the company's, and SPF and DKIM don't both prove it.",
	"program":        "It carries a program.",
	"script":         "It carries a file with a script in it.",
	"macros":         "It carries an Office file with macros.",
	"locked_archive": "It carries an archive with a password.",
	"sealed_archive": "It carries an archive that Crewlet can't look into.",
	"bulk":           "It is a newsletter, mass mail or an automatic notice.",
	"shut_out":       "The checks stopped several emails of its writer, or of others at the same domain, so for a week none is taken.",
	"no_room":        "A budget or a limit was used up for more than a day.",

	string(email.WordSpam):   "The checks took it for spam.",
	string(email.WordAttack): "The checks took it for an attack on the agent.",

	book.ReasonCopy:     "Another agent that it was written to answers it.",
	book.ReasonSystem:   "It came from a system or a site, which gets no answer.",
	book.ReasonTaken:    "Its agent took it while it signed up at the site.",
	book.ReasonUnlisted: "It came from a system or a site that the company had taken off its list, or whose agent had left, before any agent was told of it.",
	book.ReasonNoAnswer: "Its agent said that it needs no answer.",
	book.ReasonSentence: "No answer came within a day, so its writer got Crewlet's own sentence that there is none.",
	book.ReasonStray:    "No answer left, and its writer was told nothing, since nothing shows that they sent it to the company.",
}

// saidBack is why an email that an agent wrote came back, or one copy of it where another may have arrived.
var saidBack = map[string]string{
	book.ReasonFull:   "the inbox of its receiver is full.",
	book.ReasonSpam:   "a mail server took it for spam, or has another rule against it.",
	book.ReasonUnsaid: "a mail server took it and gave no reason later that Crewlet can read.",
}

// saidOut is why an email that an agent wrote is where it is, where no server took it and sent it back.
var saidOut = map[string]string{
	"":                      "",
	book.ReasonStopped:      "The check doesn't let it leave.",
	book.ReasonSilent:       "The check gave no word about it, however often it was asked.",
	book.ReasonBroken:       "Each server that checked it broke off.",
	book.ReasonTries:        "It was tried for five days.",
	book.ReasonTwice:        "A mail server took two copies of it and gave no answer, and a third never goes.",
	book.ReasonDomain:       "It was written from a mail domain that the agents have no longer.",
	book.ReasonUnfit:        "Crewlet can't send it as it is written.",
	book.ReasonLeft:         "It was for a colleague who has left the company since, or has another address.",
	book.ReasonUnread:       "For too long no mail server of the company's could read what it says, what it answers or its receiver's account.",
	book.ReasonGone:         "There is no such address.",
	book.ReasonNoAnswer:     "Its agent said then that no answer is needed.",
	book.ReasonSentence:     "Its receiver had got Crewlet's own sentence by then, that there is no answer.",
	book.ReasonNotRewritten: "The check wanted other words, and its agent wrote none within a day.",
	book.ReasonNoRoom:       "A budget or another limit of what is sent is used up, so it hasn't left yet.",

	string(email.WordRewriteSecret):      "The check wants something taken out that opens a door, such as a password or a key.",
	string(email.WordRewritePrivate):     "The check wants something taken out about a person that isn't its receiver's to know.",
	string(email.WordRewriteInternal):    "The check wants something taken out of the company's own plans, figures or talk.",
	string(email.WordRewriteUnsourced):   "The check wants a promise, a price or a statement taken out that nothing its agent read bears out.",
	string(email.WordRewriteAdvertising): "The check wants an offer taken out that nobody asked for.",
	string(email.WordRewriteDecision):    "The check wants a no to a credit, a job or a claim, or the end of a contract, taken out: that is no agent's to say.",
	string(email.WordRewriteNamed):       "The check wants something taken out that the company named as never to leave.",
}
