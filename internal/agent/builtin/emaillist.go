package builtin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
)

// listEmails shows an agent its own conversations by email, in work that no email started.
//
// WHAT IT LEAVES OUT IT DOESN'T MENTION: not an email that [shownToAgent] hides, and not that there
// is a conversation of which nothing is shown.
type listEmails struct{ deps EmailDeps }

var _ tools.SeatCallable = (*listEmails)(nil)

func (t *listEmails) Name() string { return ListEmailsTool }

func (t *listEmails) Description() string {
	return "List your own conversations by email, the newest first: with whom, about what and how each stands. `" + ReadEmailTool +
		"` reads one. What a site sent for a sign-up is in neither. It works in a turn that no email started. Where somebody " +
		"asked you for something, it shows them only if that person may read your email, as those who lead you may."
}

func (t *listEmails) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"from": map[string]any{
				"type":        "string",
				"description": "To go on where an answer ended: its `next`.",
			},
		},
	}
}

// emailTalks is one answer of [ListEmailsTool].
type emailTalks struct {
	Conversations []emailTalk `json:"conversations"`
	// Next is where the rest begins, and empty where all has been shown.
	Next string `json:"next,omitempty"`
	// Older is set at the end, where the agent has more emails than one call looks through.
	Older string `json:"older,omitempty"`
}

// emailTalk is one conversation, as its newest email has it.
type emailTalk struct {
	Conversation uuid.UUID `json:"conversation"`
	With         string    `json:"with" untrusted:"name"`
	Name         string    `json:"name,omitempty" untrusted:"name"`
	// Colleague is the seat of one of the company's own people.
	Colleague string    `json:"colleague,omitempty"`
	Subject   string    `json:"subject,omitempty" untrusted:"name"`
	At        time.Time `json:"at"`
	// From is who wrote the newest one: they, the agent or the company.
	From     string    `json:"newest_from"`
	Stands   string    `json:"stands"`
	AnswerBy time.Time `json:"answer_by,omitzero"`
}

const (
	// talksShown is how many conversations one answer lists at most: more than anybody goes through
	// for one question, and the next ones are a call away.
	talksShown = 50
	// talkLooks is how many lists of the book one call goes through to find them, each of 500 emails
	// (internal/emaildomain) and on many a node a question to another one. Only what the agent may see
	// is among them. Of that a company that sets no budget receives 200 a day (internal/config), so
	// 2,000 are five days of an agent that gets and answers all of it. Nobody has measured it.
	talkLooks = 4
)

func (t *listEmails) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *listEmails) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	const tool = ListEmailsTool
	if no := t.deps.maySee(ctx, turn, tool); no != nil {
		return *no, nil
	}
	if t.deps.isOff() {
		return refused(tools.RefusalForbidden, tool+" shows nothing: the company's email is off at the moment."), nil
	}
	newest, more, err := t.newest(ctx, turn.Handle())
	if err != nil {
		return nodeFailure(ctx, tool, err, "Could not look up your emails", ""), nil
	}
	if from := strings.TrimSpace(argString(args, "from")); from != "" {
		i := slices.IndexFunc(newest, func(m email.Message) bool { return m.Thread.String() == from })
		if i < 0 {
			return failedArg("from", tool+": `from` is no `next` of an earlier answer, or that conversation is there no more. Leave "+
				"it out to begin with the newest one."), nil
		}
		newest = newest[i:]
	}
	build := func(k int) (*foreignRead, any) {
		read, page := newForeignRead(turn, turn.Handle()), emailTalks{Conversations: []emailTalk{}}
		for _, m := range newest[:k] {
			page.Conversations = append(page.Conversations, asTalk(m))
			if m.Party.Who == email.WhoPerson {
				read.attribute([]provenance.Author{{Kind: iam.ActorHuman, Seat: m.Party.Seat}}, false)
			} else { // never by the rule of a colleague's words, which one that names nobody would get
				read.adopt(provenance.Label{Source: provenance.SourceEmail, Trust: provenance.TrustExternal})
			}
		}
		switch {
		case k < len(newest):
			page.Next = newest[k].Thread.String()
		case more:
			page.Older = "Only your newest emails were looked through for this."
		}
		return read, page
	}
	_, rendered, err := fitLabelled(min(len(newest), talksShown), build)
	if err != nil {
		return labelFault(ctx, tool, err), nil
	}
	return compactAnswer(rendered, "Go on with `from`.")
}

// newest is the newest email of each conversation of agent's, of those that it may see, and
// whether it has more emails than were looked through.
func (t *listEmails) newest(ctx context.Context, agent string) (newest []email.Message, more bool, err error) {
	seen := map[uuid.UUID]bool{}
	f := email.Filter{Agent: agent, States: slices.Concat(email.LetIn, shownOut), Kinds: shownKinds, UpToDate: true}
	for range talkLooks {
		var page []email.Message
		if page, more, err = t.deps.Book.List(ctx, f); err != nil {
			return nil, false, err
		}
		for _, m := range page {
			if !seen[m.Thread] && isLookedUp(m) {
				seen[m.Thread], newest = true, append(newest, m)
			}
		}
		if !more || len(page) == 0 {
			break
		}
		last := page[len(page)-1]
		f.Before, f.BeforeID, f.UpToDate = last.At, last.ID, false
	}
	return newest, more, nil
}

// isLookedUp is whether m is shown where the agent looks up its emails, by itself or for somebody.
// WHAT A SITE SENT IS NOT: it can hold the code of a sign-up, which is the agent's alone (ADR-0052). It
// has that from [SignUpEmailTool], whose answer no record keeps, or in the turn that the email started.
func isLookedUp(m email.Message) bool { return shownToAgent(m) && m.Party.Who != email.WhoSite }

// asTalk is the conversation whose newest email is m.
func asTalk(m email.Message) emailTalk {
	e := asRead(m)
	talk := emailTalk{Conversation: m.Thread, With: m.Party.Address.String(), Name: m.Party.Name, Subject: m.Subject, At: m.At,
		From: e.From, Stands: e.Stands, AnswerBy: e.AnswerBy}
	if m.Party.Who == email.WhoPerson {
		talk.Colleague = m.Party.Seat
	}
	return talk
}

// maySee is nil where a turn may look at the agent's conversations, and why not otherwise: in the
// agent's own work and a schedule's, and in work for a person who may read this agent's email
// themselves ([authz.ActionEmailRead]). WORK THAT AN EMAIL STARTED SEES ITS OWN CONVERSATION AND NO
// OTHER ONE, and an outsider's never does: what somebody else wrote is not theirs to hear of.
func (d EmailDeps) maySee(ctx context.Context, turn *turnctx.Turn, tool string) *tools.Result {
	no := func(why string) *tools.Result {
		r := refused(tools.RefusalForbidden, tool+" shows nothing here: "+why)
		return &r
	}
	undecided := func(err error) *tools.Result {
		r := refusedBy(tools.RefusalUnavailable, fmt.Errorf("%w: %w", ErrUndecidable, err), tool+" shows nothing now: whether "+
			"whoever this turn works for may see your emails can't be told. Try again shortly.")
		return &r
	}
	seat, err := turn.RequireSeat()
	if err != nil {
		r := notInATurn(tool)
		return &r
	}
	if !d.serves() {
		r := refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable: this node has no book of emails.")
		return &r
	}
	if _, _, isMail := mailThread(turn); isMail {
		return no(sentence("an email started this work, and in it you see that conversation and no other one.",
			ifOffers(ctx, ReadEmailTool, "`"+ReadEmailTool+"` without `conversation` shows it.")))
	}
	ceiling, err := ceilingOf(ctx, turn, seat.Handle(), d.Requesters)
	switch {
	case err != nil:
		return undecided(err)
	case ceiling.Kind == authz.CeilingNone:
		return nil
	case ceiling.Kind != authz.CeilingRequester:
		return no("somebody the company doesn't know started this turn.")
	}
	theirs := authz.Decide(ctx, ceiling.Principal, authz.ActionEmailRead,
		authz.Object{Kind: authz.KindPerson, ID: seat.Handle(), Owner: seat.Handle()}, d.Chart, d.Clock)
	switch {
	case theirs.Unknown():
		return undecided(theirs.Err)
	case !theirs.Allowed:
		return no("only the people who lead you may read your email, and this turn works for somebody else.")
	}
	return nil
}
