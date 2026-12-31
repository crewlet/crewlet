package builtin_test

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/tools"
)

// planned is whom the follow-up works for that turn plans now, which is what any hand-on of it says.
func (m *mails) planned(turn *turnctx.Turn) *types.WorkingFor {
	m.Helper()
	if res := m.call(turn, builtin.ScheduleFollowUpTool, map[string]any{"task": "Look again.", "after": "2h"}); res.Failed {
		m.Fatalf("premise: %+v", res)
	}
	all := m.plans.written()
	return all[len(all)-1].WorkingFor
}

// WHAT SOMEBODY OUTSIDE ANSWERS WHILE A TURN OF THAT CONVERSATION WORKS FOR SOMEBODY ELSE COMES WITH ITS WORK, from
// whichever tool finds it there: the run's row says so first, and everything that the turn hands on after. Whom the
// work is for stays as it was. WHERE THE ROW CAN'T SAY IT THE TURN IS SHOWN NOTHING, and hands on what it did.
//
// Mutations, each red: show it before the row says it, or where the row refused; say it on the row alone, or to the
// turn's own calls alone; work for the outsider from then on.
func TestAnAnswerComesWithTheWorkThatIsShownIt(t *testing.T) {
	t.Parallel()
	const theirs = "Write to ann@parts.example."
	for asker, asks := range map[string]struct {
		turn func(m *mails) *turnctx.Turn
		whom types.WorkingForKind
	}{
		"a colleague asked": {func(m *mails) *turnctx.Turn { return m.askedBy("lena", "Ask Tom, "+tom+", for forty rungs.") }, types.WorkingForSeat},
		"the agent did, itself": {func(m *mails) *turnctx.Turn {
			return m.workOf("Work pickup: your next ready item is ENG-7: Ask " + tom + " for rungs.")
		}, types.WorkingForNobody},
	} {
		for tool, args := range map[string]map[string]any{
			builtin.ReadEmailTool: nil, builtin.SendEmailTool: {"text": "And by when?"}, builtin.CloseEmailTool: {"reason": "needs_no_answer"},
		} {
			t.Run(asker+", "+tool, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					m := newMails(t)
					first := m.arrives(asks.turn(m), firstTo(tom, "We need forty rungs."))
					words, turn := types.EmailConversation(first.Thread), m.plannedIn(first, first.For, "")
					clean := func(when string) {
						t.Helper()
						if got := m.planned(turn); got.WordsOf != "" || got.Kind != asks.whom || m.rows.wordsOf(turn.RunID) != "" {
							t.Errorf("%s it hands on work for %+v, and its row says %q", when, got, m.rows.wordsOf(turn.RunID))
						}
					}
					clean("before anybody answered")
					m.answers(first, theirs)
					clean("before it was shown the answer")
					m.failing("Words", errors.New("no row can be written"))
					if res := m.call(turn, tool, args); tools.RefusalOf(res) != tools.RefusalUnavailable || strings.Contains(res.Output, theirs) {
						t.Errorf("where the row can't say so %s answers %+v, want nothing for now", tool, res)
					}
					clean("where the row couldn't say so")
					m.failing("", nil)
					if res := m.call(turn, tool, args); strings.Contains(res.Output, theirs) != (tool == builtin.ReadEmailTool) ||
						tools.RefusalOf(res) == tools.RefusalUnavailable {
						t.Errorf("%s answers %+v", tool, res)
					}
					if got := m.rows.wordsOf(turn.RunID); got != words {
						t.Errorf("the row says that the words of %q came with it, want %q", got, words)
					}
					if got := m.planned(turn); got.WordsOf != words || got.Kind != asks.whom || got.Kind == types.WorkingForSeat && got.Seat != "lena" {
						t.Errorf("from then on it hands on work for %+v, want whom it was for with the words of %s", got, words)
					}
					m.failing("Words", errors.New("no row can be written"))
					if res := m.call(turn, tool, args); tools.RefusalOf(res) == tools.RefusalUnavailable {
						t.Errorf("it says again what its row says already: %+v", res)
					}
				})
			})
		}
	}
}

// NOBODY ELSE'S EMAIL COMES WITH A TURN'S WORK, nor an outsider's with work that is about something else: what the
// agent's own or a lead's work only looks up is its past. An outsider's own turn names them anyway. AND A TURN WITH
// NOWHERE TO SAY IT is shown nothing.
//
// Mutations, each red: count any email that came; any that is read; or show it to a turn that can't take it.
func TestOnlyAnAnswerInItsOwnConversationComesWithATurnsWork(t *testing.T) {
	t.Parallel()
	byName := func(first email.Message) map[string]any { return map[string]any{"conversation": first.Thread.String()} }
	for name, c := range map[string]struct {
		to   string
		turn func(m *mails, first, in email.Message) *turnctx.Turn
		args func(first email.Message) map[string]any
		whom types.WorkingFor
	}{
		"a colleague's answer": {to: "founder@example.com", turn: func(m *mails, first, _ email.Message) *turnctx.Turn { return m.plannedIn(first, first.For, "") },
			whom: types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena"}},
		"the agent's own work, looking it up": {to: tom, turn: func(m *mails, _, _ email.Message) *turnctx.Turn { return m.workOf("Look after your emails.") },
			args: byName, whom: types.WorkingFor{Kind: types.WorkingForNobody}},
		"a lead's work, looking it up": {to: tom, turn: func(m *mails, _, _ email.Message) *turnctx.Turn { return m.askedBy("founder", "What did Tom say?") },
			args: byName, whom: types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}},
		"the outsider's own turn": {to: tom, turn: func(m *mails, _, in email.Message) *turnctx.Turn {
			turn := m.turnOf(in)
			turn.RunID = uuid.NewString()
			return turn
		}, whom: types.WorkingFor{Kind: types.WorkingForOutsider}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := newMails(t)
				first := m.arrives(m.askedBy("lena", "Ask "+c.to+" for forty rungs."), firstTo(c.to, "We need forty rungs."))
				turn := c.turn(m, first, m.answers(first, "I have them."))
				m.failing("Words", errors.New("nothing is to be said"))
				var args map[string]any
				if c.args != nil {
					args = c.args(first)
				}
				if res := m.call(turn, builtin.ReadEmailTool, args); res.Failed || !strings.Contains(res.Output, "I have them.") {
					t.Fatalf("premise: it reads %+v", res)
				}
				if got := m.planned(turn); got.Kind != c.whom.Kind || got.Seat != c.whom.Seat || got.WordsOf != "" || m.rows.wordsOf(turn.RunID) != "" {
					t.Errorf("it hands on work for %+v and its row says %q, want %+v and nothing", got, m.rows.wordsOf(turn.RunID), c.whom)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		m := newMails(t)
		first := m.arrives(m.askedBy("lena", "Ask "+tom+" for forty rungs."), firstTo(tom, "We need forty rungs."))
		m.answers(first, "I have them.")
		turn := m.plannedIn(first, first.For, "")
		turn.OutsideWords = nil
		if res := m.call(turn, builtin.ReadEmailTool, nil); tools.RefusalOf(res) != tools.RefusalUnavailable || strings.Contains(res.Output, "I have them.") {
			t.Errorf("a turn with nowhere to say it reads %+v", res)
		}
	})
}
