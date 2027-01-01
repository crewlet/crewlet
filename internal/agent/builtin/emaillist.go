package builtin

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
	// Only is why there is one conversation at most, where the turn sees no other.
	Only string `json:"only,omitempty"`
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
	one, no := t.deps.maySee(ctx, turn, tool)
	if no != nil {
		return *no, nil
	}
	if t.deps.isOff() {
		return refused(tools.RefusalForbidden, tool+" shows nothing: the company's email is off at the moment."), nil
	}
	newest, more, err := t.newest(ctx, turn.Handle(), one.thread)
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
	if no := t.deps.Past.hold(ctx, turn, heldOf(newest[:min(len(newest), talksShown)]), tool); no != nil {
		return *no, nil
	}
	build := func(k int) (*foreignRead, any) {
		read, page := newForeignRead(turn, turn.Handle()), emailTalks{Conversations: []emailTalk{}, Only: one.only}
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

// newest is the newest email of each conversation of agent's, of those that it may see, or of thread
// alone where that names one, and whether it has more emails than were looked through.
func (t *listEmails) newest(ctx context.Context, agent string, thread uuid.UUID) (newest []email.Message, more bool, err error) {
	seen := map[uuid.UUID]bool{}
	f := email.Filter{Agent: agent, Thread: thread, States: slices.Concat(email.LetIn, shownOut), Kinds: shownKinds, UpToDate: true}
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

// heldOf is what a run holds that was shown emails.
func heldOf(emails []email.Message) (held executorkeep.EmailHeld) {
	for _, m := range emails {
		switch {
		case !shownToAgent(m):
		case m.Party.Who == email.WhoSite:
			held = held.With(executorkeep.EmailOfSite)
		default:
			held = held.With(executorkeep.EmailOf(types.EmailConversation(m.Thread)))
		}
	}
	return held
}

// asTalk is the conversation whose newest email is m.
func asTalk(m email.Message) emailTalk {
	e := asRead(m)
	talk := emailTalk{Conversation: m.Thread, With: m.Party.Address.String(), Name: m.Party.Name, Subject: cmp.Or(e.Subject, m.About()),
		At: m.At, From: e.From, Stands: e.Stands, AnswerBy: e.AnswerBy}
	if m.Party.Who == email.WhoPerson {
		talk.Colleague = m.Party.Seat
	}
	return talk
}

// oneTalk is the one conversation that a turn may look up, and why no other. The zero one is all of them.
type oneTalk struct {
	thread uuid.UUID
	only   string
}

// maySee is which of the agent's conversations a turn may look up, by the one decision about them
// ([EmailSightOf]), or why none.
func (d EmailDeps) maySee(ctx context.Context, turn *turnctx.Turn, tool string) (oneTalk, *tools.Result) {
	if _, err := turn.RequireSeat(); err != nil {
		r := notInATurn(tool)
		return oneTalk{}, &r
	}
	if !d.serves() {
		r := refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable: this node has no book of emails.")
		return oneTalk{}, &r
	}
	sight, why, err := d.Past.sight(ctx, turn, ceilingOf)
	if err != nil {
		return oneTalk{}, undecided(tool, "your emails", err)
	}
	_, _, isMail := mailThread(turn)
	thread, isOne := types.EmailThread(sight.Conversation)
	switch {
	case sight.Scope == executorkeep.EmailsAll:
		return oneTalk{}, nil
	case sight.Scope == executorkeep.EmailsOfThread && isMail:
		why = sentence(why, ifOffers(ctx, ReadEmailTool, "`"+ReadEmailTool+"` without `conversation` shows it."))
	case sight.Scope == executorkeep.EmailsOfThread && isOne:
		return oneTalk{thread: thread, only: capitalize(why)}, nil
	}
	r := refused(tools.RefusalForbidden, tool+" shows nothing here: "+why)
	return oneTalk{}, &r
}
