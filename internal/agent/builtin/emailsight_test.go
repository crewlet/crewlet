package builtin_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/tools"
)

// heldRows is what each run says on its row that it holds of emails, and whose words from outside the company
// came with its work.
type heldRows struct {
	mu    sync.Mutex
	runs  map[string]executorkeep.EmailHeld
	words map[string]string
}

func (h *heldRows) holds(_ context.Context, run string, held executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = map[string]executorkeep.EmailHeld{}
	}
	h.runs[run] = h.runs[run].With(held)
	return h.runs[run], nil
}

func (h *heldRows) of(run string) executorkeep.EmailHeld {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runs[run]
}

func (h *heldRows) came(_ context.Context, run, of string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.words == nil {
		h.words = map[string]string{}
	}
	h.words[run] = of
	return nil
}

func (h *heldRows) wordsOf(run string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.words[run]
}

// emailPastOver is what the tools ask about an agent's past in a company whose founder leads agent-cto
// and agent-ceo, where rows has what each run holds.
func emailPastOver(rows *heldRows) builtin.EmailPast {
	return builtin.EmailPast{Holds: rows.holds, Words: rows.came, EmailRights: builtin.EmailRights{Clock: fleettime.New(nil, nil),
		Chart: artifactChart{leads: map[string][]string{"founder": {"agent-cto", "agent-ceo"}}}}}
}

// WHICH EMAILS OF ITS AGENT'S A TURN SEES GOES BY WHOM THAT TURN WORKS FOR, WHOEVER'S CALL THE ENGINE ASKS IT IN: the
// call that one colleague makes of its own work, which nothing bounds, asks for a turn of another that works for somebody
// who may read none, and a call for somebody bound asks for a turn that nothing bounds.
//
// Mutation: decide by the ceiling that is bound to the call ([builtin.OutsideAnyTurn]), and the first sees all.
func TestWhichEmailsATurnSeesGoesByWhomItWorksFor(t *testing.T) {
	t.Parallel()
	rights := emailPastOver(&heldRows{}).EmailRights
	rights.Requesters = requesters{"founder": founderPrincipal(),
		"ops": {Kind: iam.KindPerson, Login: "ops@example.com", Seat: "ops", Stage: iam.StageActive}}
	for name, tc := range map[string]struct {
		whom string
		want executorkeep.EmailScope
	}{
		"its own work":                 {want: executorkeep.EmailsAll},
		"one who leads the agent":      {whom: "founder", want: executorkeep.EmailsAll},
		"one who doesn't, a colleague": {whom: "ops", want: executorkeep.EmailsNone},
	} {
		turn := turnFor(t, "agent-cto")
		if tc.whom != "" {
			turn.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: tc.whom}
		}
		for of, ctx := range map[string]context.Context{"by itself": t.Context(), "in a call of its own work": builtin.OutsideAnyTurn(t.Context())} {
			if got, err := builtin.EmailSightOf(ctx, turn, rights); err != nil || got.Scope != tc.want {
				t.Errorf("a turn for %s, asked %s, sees %+v (%v), want %s", name, of, got, err, tc.want)
			}
		}
	}
}

// A RUN SAYS THAT IT HOLDS EMAILS BEFORE IT GETS ONE: its kept session has them word for word, and one
// that didn't say so would show them to everybody. It says which conversation, that there are several,
// or that it has what a site sent. In the conversation that an email started the key says so by itself.
//
// Mutation: drop the word of one tool, or say it after the answer.
func TestARunSaysThatItHoldsEmailsBeforeItGetsOne(t *testing.T) {
	t.Parallel()
	const text = "The offer of Example Parts."
	for name, c := range map[string]struct {
		turn func(m *mails, a, b email.Message) *turnctx.Turn
		call string
		args func(a email.Message) map[string]any
		want func(a, b email.Message) executorkeep.EmailHeld
	}{
		"a list of two conversations": {call: builtin.ListEmailsTool,
			want: func(_, _ email.Message) executorkeep.EmailHeld { return executorkeep.EmailOfMany }},
		"one conversation, by its name": {call: builtin.ReadEmailTool,
			args: func(a email.Message) map[string]any { return map[string]any{"conversation": a.Thread.String()} },
			want: func(a, _ email.Message) executorkeep.EmailHeld {
				return executorkeep.EmailOf(types.EmailConversation(a.Thread))
			}},
		"one conversation, where its work was handed on": {call: builtin.ReadEmailTool,
			turn: func(m *mails, a, _ email.Message) *turnctx.Turn {
				turn := m.turnOf(a)
				turn.ConversationKey = "worklet:ENG-1"
				return turn
			}, want: func(a, _ email.Message) executorkeep.EmailHeld {
				return executorkeep.EmailOf(types.EmailConversation(a.Thread))
			}},
		"the conversation that started the turn": {call: builtin.ReadEmailTool,
			turn: func(m *mails, a, _ email.Message) *turnctx.Turn { return m.turnOf(a) },
			want: func(_, _ email.Message) executorkeep.EmailHeld { return executorkeep.EmailNone }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMails(t)
			a, b := m.comes(email.WhoOutsider, text), m.comes(email.WhoOutsider, "Another matter.")
			turn := m.workOf("Look after your emails.")
			if c.turn != nil {
				turn = c.turn(m, a, b)
			}
			args := map[string]any{}
			if c.args != nil {
				args = c.args(a)
			}
			m.failing("Holds", errors.New("no row can be written"))
			if c.want(a, b) != executorkeep.EmailNone {
				res := m.call(turn, c.call, args)
				if tools.RefusalOf(res) != tools.RefusalUnavailable || strings.Contains(res.Output, text) || strings.Contains(res.Output, a.Subject) {
					t.Errorf("where it can't say so, %s answers %+v, want nothing for now", c.call, res)
				}
				m.failing("", nil)
			}
			if res := m.call(turn, c.call, args); res.Failed || !strings.Contains(res.Output, a.Subject) {
				t.Fatalf("%s answers %+v, want the conversation", c.call, res)
			}
			if got, want := m.rows.of(turn.RunID), c.want(a, b); got != want {
				t.Errorf("the run says that it holds %q, want %q", got, want)
			}
		})
	}
}

// AND BEFORE IT WRITES ONE: what it writes to somebody is an email of its agent's like any other, told
// apart from one that it read, since whoever asked for it knows of it. FOR A COLLEAGUE'S EMAIL IT IS PART
// OF THEIR CONVERSATION, where nobody else writes: a turn that said more there would be shown to no other
// turn of it, and the agent would know nothing at their next email of what it had done for them.
//
// Mutation: say the same wherever it writes.
func TestARunSaysThatItHoldsTheEmailThatItWrites(t *testing.T) {
	t.Parallel()
	const asks = "Write to ben@client.example that the offer stands."
	for name, c := range map[string]struct {
		turn func(m *mails) *turnctx.Turn
		want executorkeep.EmailHeld
	}{
		"in chat": {func(m *mails) *turnctx.Turn { return m.askedBy("founder", asks) }, executorkeep.EmailWritten},
		"in chat, beside one that it read": {func(m *mails) *turnctx.Turn {
			in := m.comes(email.WhoOutsider, "What does a rung cost?")
			turn := m.askedBy("founder", asks)
			if res := m.call(turn, builtin.ReadEmailTool, map[string]any{"conversation": in.Thread.String()}); res.Failed {
				t.Errorf("premise: read_email answers %+v", res)
			}
			return turn
		}, executorkeep.EmailOfMany},
		"in a colleague's email": {func(m *mails) *turnctx.Turn { return m.turnOf(m.comes(email.WhoPerson, asks)) },
			executorkeep.EmailNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newMails(t)
				turn, args := c.turn(m), firstTo("ben@client.example", "It stands.")
				if c.want != executorkeep.EmailNone {
					m.failing("Holds", errors.New("no row can be written"))
					if res := m.call(turn, builtin.SendEmailTool, args); tools.RefusalOf(res) != tools.RefusalUnavailable || len(m.ours()) != 0 {
						t.Fatalf("where the run can't say so, send_email answers %+v, and the book holds %+v", res, m.ours())
					}
					m.failing("", nil)
				}
				m.arrives(turn, args)
				if got := m.rows.of(turn.RunID); got != c.want {
					t.Errorf("the run says that it holds %q, want %q", got, c.want)
				}
			})
		})
	}
}

// WHAT A SITE SENT IS TOLD APART, since it is for no other turn: the address is as private as the code.
//
// Mutation: say `email` for a site's, or say it once the email came.
func TestARunSaysThatItHoldsWhatASiteSent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newMails(t)
		turn := m.workOf("Sign up at tool.example.com.")
		m.failing("Holds", errors.New("no row can be written"))
		if res := m.call(turn, builtin.SignUpEmailTool, map[string]any{"site": "tool.example.com"}); tools.RefusalOf(res) != tools.RefusalUnavailable ||
			strings.Contains(res.Output, "@agents.example.com") {
			t.Errorf("where the run can't say so, sign_up_email answers %+v", res)
		}
		m.failing("", nil)
		m.signsUp(turn, "tool.example.com")
		if got := m.rows.of(turn.RunID); got != executorkeep.EmailOfSite {
			t.Errorf("the run says that it holds %q, want what a site sent", got)
		}
	})
}
