package builtin_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/tools"
)

// keepsOf is agent-cto's past with the email in: the session of the turn that it started, one in chat that read it,
// and a follow-up that such a turn planned, each saying what it holds as the executor log keeps it.
func (m *mails) keepsOf(in email.Message) []executordomain.Session {
	m.Helper()
	conversation := types.EmailConversation(in.Thread)
	var out []executordomain.Session
	for _, key := range []string{conversation, "chat:room/earlier"} {
		row := m.kept.keep(m.T, "agent-cto", key, "It was about "+in.Subject)
		row.Emails, row.AskExcerpt = executorkeep.EmailHeld(conversation), "Answer "+in.Subject
		m.kept.replace("agent-cto", row.Turn, &row)
		out = append(out, row)
	}
	m.plans.mu.Lock()
	defer m.plans.mu.Unlock()
	m.plans.pending["agent-cto"] = append(m.plans.pending["agent-cto"], executordomain.FollowUp{ID: uuid.New(), Handle: "agent-cto",
		Turn: out[1].Turn, ConversationKey: "chat:room/earlier", Task: "Ask again about " + in.Subject, Next: followUpsAt, Until: followUpsAt,
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}, Emails: executorkeep.EmailHeld(conversation)})
	return out
}

// past is every way into its past that agent-cto has in turn, to these sessions.
func (m *mails) past(turn *turnctx.Turn, kept ...executordomain.Session) map[string]tools.Result {
	m.Helper()
	hits := executordomain.SearchPage{Complete: true, Exhausted: true, Scanned: len(kept)}
	for _, s := range kept {
		hits.Hits = append(hits.Hits, executordomain.SearchHit{Session: s, Snippet: s.AskExcerpt})
	}
	m.kept.mu.Lock()
	m.kept.found = hits
	m.kept.mu.Unlock()
	out := map[string]tools.Result{"the list": m.call(turn, builtin.ListSessionsTool, nil),
		"its search":     m.call(turn, builtin.ListSessionsTool, map[string]any{"query": "subject"}),
		"its follow-ups": m.call(turn, builtin.ListFollowUpsTool, nil)}
	for _, s := range kept {
		out["the session of "+s.Turn] = m.call(turn, builtin.ReadSessionTool, map[string]any{"turn_id": s.Turn})
	}
	return out
}

func (m *mails) pastShows(turn *turnctx.Turn, in email.Message, kept ...executordomain.Session) {
	m.Helper()
	turn.RunID = uuid.NewString()
	for way, res := range m.past(turn, kept...) {
		if res.Failed || !strings.Contains(res.Output, in.Subject) {
			m.Errorf("%s answers %+v, want what it holds of %q", way, res, in.Subject)
		}
	}
	if got := m.rows.of(turn.RunID); got != executorkeep.EmailHeld(types.EmailConversation(in.Thread)) {
		m.Errorf("a run that read its past's email says that it holds %q, want that conversation", got)
	}
}

// pastHides holds every way to what it answers where there is no such session: the very words, and not that one is
// kept from the turn.
func (m *mails) pastHides(turn *turnctx.Turn, in email.Message, kept ...executordomain.Session) {
	m.Helper()
	turn.RunID = uuid.NewString()
	nobodys := uuid.NewString()
	want := m.call(turn, builtin.ReadSessionTool, map[string]any{"turn_id": nobodys})
	for way, res := range m.past(turn, kept...) {
		of, isSession := strings.CutPrefix(way, "the session of ")
		switch {
		case strings.Contains(res.Output, in.Subject), strings.Contains(res.Output, "email:"):
			m.Errorf("%s answers %+v, and it holds emails that this turn may not see", way, res)
		case !isSession && res.Failed:
			m.Errorf("%s is refused: %+v, want what else there is", way, res)
		case isSession && (tools.RefusalOf(res) != tools.RefusalNotFound ||
			strings.ReplaceAll(res.Output, of, "T") != strings.ReplaceAll(want.Output, nobodys, "T")):
			m.Errorf("%s is answered %q, and one that nobody has %q", way, res.Output, want.Output)
		}
	}
	if got := m.rows.of(turn.RunID); got != executorkeep.EmailNone {
		m.Errorf("a run that was shown nothing says that it holds %q", got)
	}
}

func (m *mails) pastCantTell(turn *turnctx.Turn, kept ...executordomain.Session) {
	m.Helper()
	for way, res := range m.past(turn, kept...) {
		if tools.RefusalOf(res) != tools.RefusalUnavailable || !strings.Contains(res.Output, "Try again shortly.") {
			m.Errorf("where nobody can tell who may see it, %s answers %+v, want nothing for now", way, res)
		}
	}
}

// ONE DETOUR UNDOES NO BOUND: what the agent read of its email in a chat with whoever leads it stands in that turn's
// session, and what it reads of that session later stands in the next one's. A colleague in the same chat gets it from
// neither, nor out of a follow-up that was planned on the way.
//
// Mutation: have read_session, list_sessions or list_followups hand out a row without saying so on the run's own.
func TestADetourThroughAChatsSessionShowsNoEmail(t *testing.T) {
	t.Parallel()
	for name, detour := range map[string]func(m *mails, turn *turnctx.Turn, was executordomain.Session) tools.Result{
		"its session": func(m *mails, turn *turnctx.Turn, was executordomain.Session) tools.Result {
			return m.call(turn, builtin.ReadSessionTool, map[string]any{"turn_id": was.Turn})
		},
		"the list of them": func(m *mails, turn *turnctx.Turn, _ executordomain.Session) tools.Result {
			return m.call(turn, builtin.ListSessionsTool, nil)
		},
		"a follow-up": func(m *mails, turn *turnctx.Turn, _ executordomain.Session) tools.Result {
			return m.call(turn, builtin.ListFollowUpsTool, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMails(t)
			in := m.comes(email.WhoOutsider, "The offer of Example Parts.")
			keep := func(turn *turnctx.Turn) executordomain.Session {
				row := m.kept.keepTurn(t, "agent-cto", turn.RunID, turn.ConversationKey, "It read of "+in.Subject)
				row.Emails, row.AskExcerpt = m.rows.of(turn.RunID), "What about "+in.Subject
				m.kept.replace("agent-cto", row.Turn, &row)
				return row
			}
			first := m.askedBy("founder", "What came in?")
			first.RunID = uuid.NewString()
			if res := m.call(first, builtin.ReadEmailTool, map[string]any{"conversation": in.Thread.String()}); res.Failed {
				t.Fatalf("read_email answers %+v", res)
			}
			if res := m.call(first, builtin.ScheduleFollowUpTool, map[string]any{"task": "Ask about " + in.Subject, "after": "2h"}); res.Failed {
				t.Fatalf("schedule_followup answers %+v", res)
			}
			planned := m.plans.written()
			if len(planned) != 1 || planned[0].Emails != executorkeep.EmailOf(types.EmailConversation(in.Thread)) {
				t.Fatalf("the follow-up says that it holds %+v, want the conversation that its turn read", planned)
			}
			m.plans.pending["agent-cto"] = []executordomain.FollowUp{{ID: planned[0].ID, Handle: "agent-cto", Turn: first.RunID,
				Task: planned[0].Task, Next: followUpsAt, Until: followUpsAt, Emails: planned[0].Emails, WorkingFor: planned[0].WorkingFor}}
			was := keep(first)

			second := m.askedBy("founder", "And what did you make of it?")
			second.RunID = uuid.NewString()
			if res := detour(m, second, was); res.Failed || !strings.Contains(res.Output, in.Subject) {
				t.Fatalf("premise: whoever leads the agent is shown it by %s: %+v", name, res)
			}
			m.pastHides(m.askedBy("lena", "What did the founder ask you?"), in, was, keep(second))
			m.pastHides(m.turnOf(m.comes(email.WhoOutsider, "Another matter.")), in, was, keep(second))
		})
	}
}

// WHAT CAN'T BE SAID ON THE RUN'S ROW IS NOT HANDED OUT, nor planned: a run that held an email and didn't say so would
// show it to everybody who comes after.
//
// Mutation: answer first and say so then, or plan a follow-up whose run's row could not be read.
func TestAPastThatCantBeNotedIsNotHandedOut(t *testing.T) {
	t.Parallel()
	m := newMails(t)
	in := m.comes(email.WhoOutsider, "The offer of Example Parts.")
	past := m.keepsOf(in)
	turn := m.askedBy("founder", "What came in?")
	m.failing("Holds", errors.New("no row can be written"))
	for way, res := range m.past(turn, past...) {
		if tools.RefusalOf(res) != tools.RefusalUnavailable || strings.Contains(res.Output, in.Subject) {
			t.Errorf("%s answers %+v, want nothing for now", way, res)
		}
	}
	if res := m.call(turn, builtin.ScheduleFollowUpTool, map[string]any{"task": "Ask again.", "after": "2h"}); tools.RefusalOf(res) != tools.RefusalUnavailable ||
		len(m.plans.written()) != 0 {
		t.Errorf("schedule_followup answers %+v and plans %+v, want nothing for now", res, m.plans.written())
	}
}

// AN AGENT'S OTHER SESSIONS ARE ITS OWN, WHOEVER ITS TURN WORKS FOR (ADR-0073): the decision is about its emails, and one
// that holds none is shown to a colleague's turn, a stranger's and an outsider's as before, and marks no run.
//
// Mutation: ask the decision of every session, or refuse the list where the turn sees no email.
func TestASessionThatHoldsNoEmailIsShownToEveryTurn(t *testing.T) {
	t.Parallel()
	m := newMails(t)
	plain := m.kept.keep(t, "agent-cto", "chat:room/earlier", "Fix the zebra deploy.")
	stranger := m.askedBy("", "What did you do?")
	stranger.Senders = []types.CanonicalIdentity{{ExternalID: "U0STRANGER"}}
	turns := map[string]*turnctx.Turn{"a colleague's": m.askedBy("lena", "What did you do?"), "a stranger's": stranger,
		"an outsider's": m.turnOf(m.comes(email.WhoOutsider, "What did you do?"))}
	for _, name := range slices.Sorted(maps.Keys(turns)) {
		turn := turns[name]
		turn.RunID = uuid.NewString()
		res := m.call(turn, builtin.ReadSessionTool, map[string]any{"turn_id": plain.Turn})
		if res.Failed || !strings.Contains(res.Output, "zebra deploy") {
			t.Errorf("%s turn reads it as %+v", name, res)
		}
		if res = m.call(turn, builtin.ListSessionsTool, nil); res.Failed || !strings.Contains(res.Output, plain.Turn) {
			t.Errorf("%s turn is listed %+v", name, res)
		}
		if got := m.rows.of(turn.RunID); got != executorkeep.EmailNone {
			t.Errorf("%s turn says that it holds %q", name, got)
		}
	}
}
