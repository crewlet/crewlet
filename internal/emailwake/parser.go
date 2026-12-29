package emailwake

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
)

var log = logging.Get("emailwake")

// The metadata keys a wake carries: what the prompt says of the email, and what tells it
// among all of them ([AboutOf]).
const (
	emailField    = "email_id"
	threadField   = "email_thread"
	stateField    = "email_state"
	rewritesField = "email_rewrites"
	whyField      = "email_why"
	answerField   = "email_answer"
	atField       = "email_at"
	answerByField = "email_answer_by"
	whoField      = "email_who"
	addressField  = "email_address"
	nameField     = "email_name"
	seatField     = "email_seat"
	accountField  = "email_account"
	proofField    = "email_proof"
	doubtField    = "email_doubt"
	strayField    = "email_stray"
	originalField = "email_original"
	taskField     = "email_task"
	unreadField   = "email_unread"

	begunField        = "email_begun"
	begunSubjectField = "email_begun_subject"
	begunTextField    = "email_begun_text"
	begunOrderField   = "email_begun_order"
)

// Parser turns one request into the wake of the agent it names. Where the company has no
// such agent it wakes nobody, and the email waits in the book for the fixed sentence.
type Parser struct{}

var _ notify.Parser = Parser{}

// Source implements [notify.Parser].
func (Parser) Source() string { return Source }

// Parse implements [notify.Parser]: one wake, its id from [WakeID] and its instant the
// email's own, the same on every copy.
//
// NOTHING IS STATED OF IT AS A COMMENT OR A HAPPENING ([notify.Inbound.Comment]), which
// would let it into a run that is under way, and that can work for somebody else: an email
// waits for a turn of its own thread.
func (Parser) Parse(_ context.Context, w types.RawWebhook, reg *notify.Registry) ([]notify.Routed, error) {
	r, err := Decode(w)
	if err != nil {
		return nil, err
	}
	if reg != nil {
		if party, ok := reg.ByHandle(r.Agent); !ok || party.Human {
			log.Info("email_reaches_nobody", "agent", r.Agent, "email", r.Email.String(),
				"detail", "the company has no agent with this handle")
			return nil, nil
		}
	}
	in := notify.Inbound{
		Source: Source, EventType: r.event(), Subject: Subject, Body: r.Text, Metadata: r.metadata(),
		Origin: types.TriggerOrigin{Kind: types.OriginEmail, ID: r.Email.String(), Reason: r.reason()},
	}
	r.stateWriter(&in)
	return []notify.Routed{{
		Inbound: in, To: notify.Recipient{Handle: r.Agent}, WakeID: WakeID(r), WakeAt: r.At,
		// By the budgets of email, and by the book, which hands an agent three of its new
		// writers at a time.
		Bounded: true,
	}}, nil
}

// Subject is the one line an email's wake is named by, the same words on every one
// ([Prompt.SubjectIsLabel]). The subject of the email is a stranger's, and stands with the
// rest of what they wrote.
const Subject = "Email"

// event is what happened: an email came, or how one of the agent's own stands now.
func (r Request) event() string {
	if r.told() {
		return "email." + string(r.State)
	}
	return "email.received"
}

// reason is why the email reached its agent: who wrote it, or what became of the agent's own.
func (r Request) reason() string {
	if r.told() {
		return string(r.State)
	}
	return string(r.Who)
}

// stateWriter says who wrote what the turn is given, and whom it works for.
//
// AN OUTSIDER IS NO WRITER OF THE COMPANY'S. So the engine states their email, for them, and
// the sender says whose words it holds. A system or a site has no sender: nobody hears back. What
// is told of the agent's own email the engine states too, and names no author of it: an
// outsider's words may stand in what the agent wrote.
func (r Request) stateWriter(in *notify.Inbound) {
	switch {
	case r.told():
		in.Writer = notify.FirstPartyWriter(iam.ActorSystem, "", nil, r.worksFor())
		in.Metadata[notify.BodySourceField] = string(provenance.SourceEmailDraft)
	case r.Who == email.WhoPerson:
		in.Writer, in.Sender = notify.FirstPartyWriter(iam.ActorHuman, r.Seat, nil, nil), r.Seat
		in.Metadata[notify.BodyAuthorField] = r.Seat
		in.Metadata[notify.BodyAuthorKindField] = string(iam.ActorHuman)
	default:
		in.Writer = notify.FirstPartyWriter(iam.ActorSystem, "", nil, r.worksFor())
		if r.Who == email.WhoOutsider {
			in.Sender = r.Address
		}
		in.Metadata[notify.BodyAuthorField] = r.Address
	}
}

// worksFor is whom the turn works for: whoever asked for an email that answers nobody, as they are
// kept with it, and else the other side of the thread. Nil is a system or a site, whose turn is the
// agent's own.
//
// NOBODY NAMED IS A STRANGER, never the receiver and never the agent: what isn't said must not read
// as somebody who may use something.
func (r Request) worksFor() *types.WorkingFor {
	switch {
	case r.forItsAsker() && r.For == nil:
		return &types.WorkingFor{Kind: types.WorkingForStranger}
	case r.forItsAsker():
		return r.For
	case r.Who == email.WhoOutsider:
		return types.OutsiderOf(r.Thread)
	case r.Who == email.WhoPerson:
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: r.Seat}
	}
	return nil
}

// metadata is r without what the email says.
func (r Request) metadata() map[string]string {
	out := map[string]string{
		emailField: r.Email.String(), threadField: r.Thread.String(), stateField: string(r.State),
		atField: r.At.UTC().Format(time.RFC3339), whoField: string(r.Who),
	}
	for key, value := range map[string]string{
		whyField: string(r.Why), addressField: r.Address, nameField: r.Name, seatField: r.Seat,
		accountField: r.Account, proofField: r.Proof, doubtField: string(r.Doubt), originalField: r.Original, taskField: r.Task,
		begunSubjectField: r.Begun.Subject, begunTextField: r.Begun.Text, begunOrderField: r.Begun.Order,
	} {
		if value != "" {
			out[key] = value
		}
	}
	if r.Rewrites > 0 {
		out[rewritesField] = strconv.Itoa(r.Rewrites)
	}
	if r.Answer {
		out[answerField] = "true"
	}
	if r.Stray {
		out[strayField] = "true"
	}
	if r.Unread {
		out[unreadField] = "true"
	}
	if !r.AnswerBy.IsZero() {
		out[answerByField] = r.AnswerBy.UTC().Format(time.RFC3339)
	}
	if !r.Begun.At.IsZero() {
		out[begunField] = r.Begun.At.UTC().Format(time.RFC3339)
	}
	return out
}

// About is which email a delivered wake is about, how that stood when it was asked for, and
// who was on the other side of it then.
type About struct {
	Email    uuid.UUID
	State    email.State
	Rewrites int

	Who email.Who
	// Seat is what the company calls a person, a system or a site ([email.Party]).
	Seat string
	// For is whom the turn works for that tells of an email which answers nobody ([Request.For]), and
	// nil in every other wake, whose turn is the other side's.
	For *types.WorkingFor
	// Account is that of the person whom the turn works for, as the wake was made.
	Account string
}

// AboutOf is what n is about, false where it is no email's wake.
func AboutOf(n *types.ExternalNotification) (About, bool) {
	if n == nil || n.NotificationSource != Source {
		return About{}, false
	}
	id, err := uuid.Parse(n.Metadata[emailField])
	if err != nil {
		return About{}, false
	}
	rewrites, _ := strconv.Atoi(n.Metadata[rewritesField]) // Absent for none.
	about := About{Email: id, State: email.State(n.Metadata[stateField]), Rewrites: rewrites,
		Who: email.Who(n.Metadata[whoField]), Seat: n.Metadata[seatField], Account: n.Metadata[accountField]}
	if slices.Contains(Told, about.State) && n.Metadata[answerField] == "" && n.Writer != nil {
		about.For = n.Writer.WorkingFor
	}
	return about, true
}

// Stands is whether a turn is still to start for the wake, m being the email as the book has
// it now. There is none for an email whose writer has got the fixed sentence, which nothing
// goes after, or has waited so long that they get it next, or an answer that is ready, nor for a stray
// whose day is over as well. There is none for one of a site that a run took while it signed up there,
// or that the company lists no more. And there is none for one whose other words were written meanwhile
// or are wanted no longer.
//
// The rows that m was read from can be a moment behind the wake. They count fewer rewrites
// then, and the turn starts: one that was thrown away here would be told nobody again.
func (a About) Stands(m email.Message) bool {
	if a.State == email.StateRewrite {
		return m.Rewrites < a.Rewrites || m.Rewrites == a.Rewrites && m.State == a.State
	}
	return !m.Late && !slices.Contains([]string{book.ReasonSentence, book.ReasonStray, book.ReasonTaken, book.ReasonUnlisted}, m.Reason)
}
