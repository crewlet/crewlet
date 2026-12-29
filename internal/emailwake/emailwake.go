// Package emailwake turns an email of the company's book into a turn of its agent: the
// inbound source `email`, its request, its parser and its prompt, and what is still asked of
// the book right before such a turn starts. The loop of a mail server asks for each wake
// (internal/engine), and the book says when one is due (internal/email/book).
//
// # Two things wake an agent
//
// AN EMAIL THAT CAME for it. The turn gets the reading copy whole and as the check read it,
// in the engine's fence, and before it what the engine knows: who wrote and what proves it,
// whether nothing shows that they sent it here, whom the turn works for and what they may get,
// until when they wait for an answer, and where the company's people open the email as it
// came. Of an email that goes on in a thread only that one is given, since its conversation
// goes on as well. One from a system that the company listed has the job on top that the
// company gave the agent for it: that is the company's word, and the email below it is nobody's
// order.
//
// AN EMAIL OF ITS OWN that needs it once more ([Told]): the check wants other words, or it
// will not leave or did not arrive. The reason is one of a closed list and said in the
// engine's words, never in those of a model or of the other mail server.
//
// WHERE THE AGENT BEGAN THE CONVERSATION, the turn that hears of an answer never had it: what the
// agent wrote and who had asked it to stands in the session of other work. So the wake brings both
// ([Begun]), until the agent has answered once.
//
// # An email starts one turn at most
//
// The wake of an email that came has the email's own id, so every copy of it is that one
// wake, whichever server sent it and however often. One email of the agent's can have
// several things to tell, so the id of such a wake is made of the email, its state and how
// often other words were asked for ([WakeID]).
//
// SEVERAL OF ONE THREAD THAT WAIT TOGETHER ARE ONE TURN, since one answer is for all of them.
// The last is told in full, and beside each earlier one stands what holds for it alone: what
// proves its writer, until when they wait and where the original is ([Prompt.DigestNote]).
//
// # Whom the turn works for
//
// Of an email that came, and of what became of an answer to one, whoever is on the other side of
// the thread: one of the company's people as in chat, an outsider by the thread they wrote in
// ([types.OutsiderOf]), and for a system or a site that the company listed the agent itself.
//
// WHAT BECAME OF AN EMAIL THAT ANSWERS NOBODY IS FOR WHOEVER ASKED FOR IT, within what the turn
// held that wrote it ([Request.For]), and for the agent itself where nobody had. Whoever it went
// to has not written yet, and their apps are not what the agent goes by as it looks for another
// way. One that doesn't say who asked is told as a stranger's.
//
// The conversation is the thread in each case ([types.EmailConversation]).
package emailwake

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Source is the inbound source an email's wake is delivered under.
const Source = types.EmailSource

// Told are the states of an email of an agent's that it is woken with.
var Told = []email.State{
	email.StateRewrite, email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped,
}

// Request is one wake that a mail server asks for: the delivery's body.
type Request struct {
	// Agent is the handle of the agent it is for.
	Agent string `json:"agent"`
	// Email is the email it is about, and Thread the conversation that is in.
	Email  uuid.UUID `json:"email"`
	Thread uuid.UUID `json:"thread"`
	// State is where the email stood: one of [Told] for the agent's own, and accepted for
	// one that came, also where its agent is woken again.
	State email.State `json:"state"`
	// Rewrites is how often other words were asked for.
	Rewrites int `json:"rewrites,omitempty"`
	// Why is the reason of a state that is told, and empty where there is none to say.
	Why Why `json:"why,omitempty"`
	// Answer is whether the agent's own email answers one that came.
	Answer bool `json:"answer,omitempty"`
	// At is when the email came or was written, and AnswerBy until when whoever wrote it
	// waits for an answer, zero where nobody does.
	At       time.Time `json:"at"`
	AnswerBy time.Time `json:"answer_by,omitzero"`

	// The other side of the thread, as [email.Party] has it.
	Who     email.Who `json:"who"`
	Address string    `json:"address,omitempty"`
	Name    string    `json:"name,omitempty" untrusted:"name"`
	Seat    string    `json:"seat,omitempty"`
	Proof   string    `json:"proof,omitempty"`
	// Doubt is why an outsider with a colleague's address is one ([email.Party.Doubt]).
	Doubt email.Doubt `json:"doubt,omitempty"`
	// Stray is one that came of which nothing shows that its writer sent it to the company
	// ([email.Message.Stray]). It can be answered until AnswerBy, which nobody was promised.
	Stray bool `json:"stray,omitempty"`
	// For is whom an email of the agent's was written for that answers none ([email.Message.For]).
	For *types.WorkingFor `json:"for,omitempty"`
	// Account is that of the person whom the turn works for, as the wake was asked for. By the
	// time the turn starts they can have left, and their seat can be somebody else's.
	Account string `json:"account,omitempty"`

	// Task is the agent's job with an email of a system that the company listed, in the words of
	// the company's settings as they are when the wake is asked for.
	Task string `json:"task,omitempty"`

	// Text is what the email says: the reading copy of one that came, and the agent's own
	// words of one it wrote. Unread is one whose text can't be read, and that is empty then.
	Text   string `json:"text" untrusted:"fence"`
	Unread bool   `json:"unread,omitempty"`
	// Original is where the company's people open the email as it came, with its files.
	// Empty on a node that knows no address of the dashboard's.
	Original string `json:"original,omitempty"`

	// Begun is the agent's own email that the conversation began with. It is zero where
	// somebody wrote to the agent first, and once the agent has answered in it.
	Begun Begun `json:"begun,omitzero"`
}

// Begun is an email that an agent wrote to somebody who had not written to it, or to a colleague.
type Begun struct {
	At      time.Time `json:"at"`
	Subject string    `json:"subject,omitempty" untrusted:"name"`
	// Text is what the agent wrote, and empty in a wake that tells of this very email.
	Text string `json:"text,omitempty" untrusted:"fence"`
	// Order is who asked for it and for what ([email.Body]).
	Order string `json:"order,omitempty" untrusted:"fence"`
}

// maxBegun is how much of what the agent wrote a wake brings: more than a person writes to somebody
// they don't know, and a small part of what a turn reads. The agent's tool reads the rest.
const maxBegun = 8 << 10

// BegunWith is what a conversation of the agent's own began with: the email m, which says body. In a
// wake about m itself its text stands already.
func BegunWith(m email.Message, body email.Body, itself bool) Begun {
	b := Begun{At: m.At, Subject: m.Subject, Order: body.Order}
	if !itself {
		b.Text = textcut.Within(body.Text, maxBegun)
	}
	return b
}

// Of is the wake for m, whose Text is text. original is where people open it, if anywhere.
// Whoever asks for the wake adds the Account, as it is by then.
func Of(m email.Message, text, original string) Request {
	r := Request{
		Agent: m.Agent, Email: m.ID, Thread: m.Thread, State: m.State, At: m.At, AnswerBy: m.AnswerBy,
		Who: m.Party.Who, Address: m.Party.Address.String(), Name: m.Party.Name, Seat: m.Party.Seat, Proof: m.Party.Proof, Doubt: m.Party.Doubt,
		Text: text, Original: original,
	}
	if m.Out {
		r.Rewrites, r.Why, r.Answer, r.For = m.Rewrites, whyOf(m), m.Kind == email.KindAnswer, m.For
		// Its party is whom it went to. Nothing they said is in it, nothing was proven, and
		// nobody sent an original.
		r.Name, r.Proof, r.Doubt, r.Original = "", "", "", ""
	} else {
		r.State, r.Stray = email.StateAccepted, m.Stray
	}
	return r
}

// told is whether r is about an email of the agent's own.
func (r Request) told() bool { return slices.Contains(Told, r.State) }

// forItsAsker is whether it tells of one that answers nobody, and so works for whoever asked for it.
func (r Request) forItsAsker() bool { return r.told() && !r.Answer }

// ErrNotARequest is a delivery under [Source] that carries no wake this build can read.
var ErrNotARequest = errors.New("emailwake: the delivery is no wake of an email")

// errNoWord is a request with a state or a kind of writer that this build has no word for.
var errNoWord = fmt.Errorf("%w that this version knows", ErrNotARequest)

// check refuses a request that no turn could be made of.
func (r Request) check() error {
	switch {
	case r.Agent == "":
		return fmt.Errorf("%w: it names no agent", ErrNotARequest)
	case r.Email == uuid.Nil || r.Thread == uuid.Nil:
		return fmt.Errorf("%w: it names no email or no thread", ErrNotARequest)
	case r.State == "" || r.Who == "":
		return fmt.Errorf("%w: it does not say where email %s stands or who is on the other side", ErrNotARequest, r.Email)
	case r.Who == email.WhoPerson && (r.Seat == "" || r.Account == "" && !r.forItsAsker()):
		return fmt.Errorf("%w: it names no seat or no account for the person of email %s", ErrNotARequest, r.Email)
	case r.At.IsZero():
		return fmt.Errorf("%w: it does not say when email %s came", ErrNotARequest, r.Email)
	case r.Why != "" && !r.Why.Valid():
		return fmt.Errorf("%w: it gives a reason for email %s that is none of the list", ErrNotARequest, r.Email)
	case r.State != email.StateAccepted && !r.told():
		return fmt.Errorf("%w: nobody is woken with email %s where it stands", errNoWord, r.Email)
	case !r.Who.Valid():
		return fmt.Errorf("%w: the other side of email %s is none of those it can be", errNoWord, r.Email)
	}
	return nil
}

// Encode is the inbound delivery one wake is published as.
//
// FIRST-PARTY, so a node of a build that has no parser for this source hands it to a peer
// that has one, and does not acknowledge it away ([types.RawWebhook.FirstParty]).
func Encode(r Request) (types.RawWebhook, error) {
	if err := r.check(); err != nil {
		return types.RawWebhook{}, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return types.RawWebhook{}, fmt.Errorf("emailwake: encode the wake of email %s: %w", r.Email, err)
	}
	return types.RawWebhook{BodyRaw: raw, FirstParty: true}, nil
}

// Decode is the wake that a delivery carries. Its error quotes nothing of it, which is a
// stranger's text.
//
// A WORD THAT THIS BUILD DOESN'T KNOW IS A NEWER ONE'S. Without a reason all the rest is still
// told. Any other word decides what the agent is told, so the wake waits for a server that
// knows it ([notify.Deferral]): thrown away here it would be lost to all of them, and one about
// the agent's own email is sent once.
func Decode(w types.RawWebhook) (Request, error) {
	var r Request
	if err := json.Unmarshal(w.BodyRaw, &r); err != nil {
		return Request{}, fmt.Errorf("%w: it does not read as one", ErrNotARequest)
	}
	if !r.Why.Valid() {
		r.Why = ""
	}
	err := r.check()
	if errors.Is(err, errNoWord) {
		err = notify.Defer(notify.DeferNewerRecord, err)
	}
	return r, err
}

// WakeID is the id of the wake that r is, the same on every copy of it: the email's own for
// one that came, and one made of the email, its state and its count of rewrites for one of
// the agent's.
func WakeID(r Request) uuid.UUID {
	if !r.told() {
		return r.Email
	}
	return toldID(r.Email, r.State, r.Rewrites)
}

func toldID(id uuid.UUID, state email.State, rewrites int) uuid.UUID {
	return uuid.NewSHA1(id, []byte(string(state)+" "+strconv.Itoa(rewrites)))
}

// OriginalPath is where, below the company's own address, people open an email as it came.
func OriginalPath(id uuid.UUID) string { return "/email/messages/" + id.String() + "/original" }

// Why is why an agent is told of an email of its own. The list is closed, since what the
// book keeps as a reason can be the words of another mail server.
type Why string

// WhyAddress is an address that does not exist, WhyTried one whose mail server never took the
// email, WhyTwice one whose server took it twice and gave no answer, WhyLeft one that was a
// colleague's and is none's any more, WhyUnfit an email that Crewlet itself could not send, and
// WhyUnread one that it could not read. WhyFull, WhySpam and
// WhyUnsaid are of one of which a mail server took a copy and sent it back. Every other reason is
// a word of the check ([email.Rewrites]), or one of the book's own.
const (
	WhyAddress Why = book.ReasonGone
	WhyFull    Why = book.ReasonFull
	WhySpam    Why = book.ReasonSpam
	WhyUnsaid  Why = book.ReasonUnsaid
	WhyTried   Why = book.ReasonTries
	WhyTwice   Why = book.ReasonTwice
	WhyLeft    Why = book.ReasonLeft
	WhyUnfit   Why = book.ReasonUnfit
	WhyUnread  Why = book.ReasonUnread
	WhyStopped Why = book.ReasonStopped
	WhySilent  Why = book.ReasonSilent
	WhyBroken  Why = book.ReasonBroken
	WhyDomain  Why = book.ReasonDomain
)

// Valid reports a reason of the list.
func (w Why) Valid() bool {
	return email.Word(w).Rewrite() ||
		slices.Contains([]Why{WhyAddress, WhyFull, WhySpam, WhyUnsaid, WhyTried, WhyTwice, WhyLeft, WhyUnfit, WhyUnread,
			WhyStopped, WhySilent, WhyBroken, WhyDomain}, w)
}

// whyOf is why m stands where it does, and nothing where that would be somebody else's words.
func whyOf(m email.Message) Why {
	if why := Why(m.Reason); why.Valid() {
		return why
	}
	return ""
}
