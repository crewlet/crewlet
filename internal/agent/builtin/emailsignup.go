package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// signUpEmail lets an agent sign up by itself at a site that the company listed: it has the
// address for it, and what the site sends there (docs/concepts/email.md).
//
// IT TAKES TWO CALLS, since the agent has to type the address in before an email can come. The
// first of a run answers at once, and each later one for that site waits. What nobody takes
// starts a turn of its own, so an agent that doesn't wait loses nothing.
type signUpEmail struct{ deps EmailDeps }

var _ tools.SeatCallable = (*signUpEmail)(nil)

func (t *signUpEmail) Name() string { return SignUpEmailTool }

// OutputUnkept is true: the address and a code that came are credentials, so the turn has them
// and no record.
func (t *signUpEmail) OutputUnkept() bool { return true }

func (t *signUpEmail) Description() string {
	return fmt.Sprintf("Get the email address to sign up at a site with, and then what the site sends there. It works for the "+
		"sites that the company's settings list. The first call of a turn answers with the address at once: enter it at "+
		"the site. Call again with the same site, and the call waits up to %s for the email with its code or its link. "+
		"What you don't wait for starts a turn of its own %s after it came. The address is yours for this one site: write "+
		"it nowhere else. You have no password and no money, so a site that needs one of them doesn't work: sign up "+
		"where a code or a link is enough, and otherwise tell whoever asked.",
		statelog.Spoken(waitCallBound), statelog.Spoken(book.TakenWithin))
}

func (t *signUpEmail) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"site": map[string]any{
				"type":        "string",
				"description": "The site as the company's settings name it, such as `tool.example.com`.",
			},
		},
		"required": []any{"site"},
	}
}

// signUpAnswer is one answer of [SignUpEmailTool].
type signUpAnswer struct {
	Status  string `json:"status"`
	Said    string `json:"said"`
	Site    string `json:"site"`
	Address string `json:"address"`
	// Since is what a later call of the turn goes by: an email that started a turn of its own
	// after it is news, and one from before it is not.
	Since time.Time `json:"since"`
	// Email is what came, and Marks how to read what a program made of it.
	Email *signUpMail `json:"email,omitempty"`
	Marks string      `json:"how_to_read,omitempty"`
}

// signUpMail is an email of the site's.
type signUpMail struct {
	From    string    `json:"from" untrusted:"name"`
	At      time.Time `json:"at"`
	Subject string    `json:"subject,omitempty" untrusted:"name"`
	Text    string    `json:"text" untrusted:"fence"`
}

func (t *signUpEmail) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *signUpEmail) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	const tool = SignUpEmailTool
	waiting, stop := context.WithTimeout(ctx, waitCallBound)
	defer stop()
	seat, err := turn.RequireSeat()
	if err != nil {
		return notInATurn(tool), nil
	}
	if !t.deps.serves() || t.deps.SignUp == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable: this node has no book of emails."), nil
	}
	agent, site := seat.Handle(), strings.ToLower(strings.TrimSpace(argString(args, "site")))
	if site == "" {
		return failedArg("site", tool+": `site` is empty. Name the site's domain there."), nil
	}
	since, again := askedBefore(turn, site)
	answer := signUpAnswer{Site: site, Since: since}
	for {
		// ASKED EACH TIME, since a run keeps the tools it began with, and both can change under it.
		if off := t.deps.On(); off != nil {
			return refused(tools.RefusalForbidden, tool+" gives nothing now: the company's email is off at the moment, so no "+
				"site can write to you. Go on without it."), nil
		}
		address, sites, err := t.deps.SignUp(ctx, agent, site)
		if err != nil {
			return nodeFailure(ctx, tool, err, "Could not look up your address for this site", "Nothing was changed."), nil
		}
		if address == "" {
			return failedArg("site", tool+": the company's settings don't list this site, so you have no address for it. "+
				listedSites(sites)+" An administrator adds a site with `email.signups`."), nil
		}
		answer.Address = address
		if res, ends, err := t.came(ctx, turn, agent, answer); ends {
			return res, err
		}
		if !again {
			answer.Status = "address"
			answer.Said = "Enter this address at the site. Then call again with the same site, and the call waits for the " +
				"email that the site sends."
			return jsonResult(answer)
		}
		select {
		case <-waiting.Done():
			answer.Status = "nothing_yet"
			answer.Said = "No email of this site has come. Call again to wait on. One that comes later starts a turn of its own."
			return jsonResult(answer)
		case <-time.After(isOnEvery):
		}
	}
}

// askedBefore is the Since of this run's last answer about site, now where there is none, and
// whether there is one.
func askedBefore(turn *turnctx.Turn, site string) (since time.Time, again bool) {
	earlier, _ := turn.Answers().Of(SignUpEmailTool) // the newest first
	for _, a := range earlier {
		var said signUpAnswer
		if json.Unmarshal([]byte(a.Output), &said) == nil && said.Site == site {
			return said.Since, true
		}
	}
	return time.Now().UTC(), false
}

// listedSites says which sites there are.
func listedSites(sites []string) string {
	if len(sites) == 0 {
		return "They list none any more."
	}
	return "They list " + words.And(sites) + "."
}

// came is the answer with the newest email of the site that still waits, or about one that
// starts a turn of its own, and whether there is an answer at all.
//
// READ FIRST AND THEN TAKEN: one that was taken and couldn't be shown would be lost, and one that
// was shown and couldn't be taken starts a turn too much.
func (t *signUpEmail) came(ctx context.Context, turn *turnctx.Turn, agent string, answer signUpAnswer) (_ tools.Result, ends bool, _ error) {
	const tool = SignUpEmailTool
	all, _, err := t.deps.Book.List(ctx, email.Filter{Agent: agent, States: []email.State{email.StateAccepted, email.StateClosed}})
	if err != nil {
		return nodeFailure(ctx, tool, err, "Could not look up whether an email came", "Call again: it waits."), true, nil
	}
	ofSite := slices.DeleteFunc(all, func(m email.Message) bool {
		return m.Out || m.Party.Who != email.WhoSite || !strings.EqualFold(m.Party.Seat, answer.Site)
	})
	for i, m := range ofSite {
		if m.State != email.StateAccepted {
			if m.Reason == book.ReasonSystem && m.At.After(answer.Since) {
				answer.Status, answer.Since = "starts_a_turn", m.At
				answer.Said = "An email of this site came, and it starts a turn of its own, since nobody waited for it. Go on there. " +
					"Where you have the site send another one, call again and wait for that."
				res, err := jsonResult(answer)
				return res, true, err
			}
			continue
		}
		body, err := t.deps.Book.Body(ctx, m.ID)
		if errors.Is(err, email.ErrLost) {
			continue // somebody deleted it
		}
		if err != nil {
			return nodeFailure(ctx, tool, err, "Could not read the email that came", "Call again: it waits."), true, nil
		}
		answer.Status, answer.Marks = "came", mailread.Marks
		answer.Said = "The site sent this. Use its code or its link for the sign-up that your work needs, and nothing else of it."
		if more := len(slices.DeleteFunc(slices.Clone(ofSite[i+1:]), func(m email.Message) bool { return m.State != email.StateAccepted })); more > 0 {
			answer.Said += " There is an older one too: call again for it."
		}
		answer.Email = &signUpMail{From: m.Party.Address.String(), At: m.At, Subject: m.Subject, Text: body.Text}
		read := newForeignRead(turn, agent)
		read.fenceAt(fieldPath{}.key("email").key("text"), provenance.SourceEmail, provenance.TrustExternal, nil, body.Text)
		rendered, err := read.render(answer)
		if err != nil {
			return labelFault(ctx, tool, err), true, nil
		}
		if len(rendered) > ToolAnswerBytes {
			answer.Email, answer.Marks, answer.Status = nil, "", "starts_a_turn"
			answer.Said = "An email of this site came that is too long for an answer here. It starts a turn of its own, so go on " +
				"there, and wait for none here."
			res, unsaid := jsonResult(answer)
			return res, true, unsaid
		}
		untaken := t.deps.Book.End(ctx, m.ID, "", email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken})
		switch {
		case errors.Is(untaken, email.ErrLost):
			answer.Email, answer.Marks = nil, ""
			continue // it starts a turn, or another call has it
		case untaken != nil:
			log.WarnContext(ctx, "sign_up_email_not_taken", "agent", agent, "email", m.ID.String(), "error", untaken.Error(),
				"detail", "the run was shown it all the same, so it may start a turn as well")
		}
		res, err := read.sent(rendered, "")
		return res, true, err
	}
	return tools.Result{}, false, nil
}
