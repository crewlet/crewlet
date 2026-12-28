package engine

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// askedOf is who asked for the work of the turn that req began, and for what: heard is what the chat
// thread of its trigger had said before ([builtin.AskedOf]).
func (e *Engine) askedOf(req Request, turn *turnctx.Turn, heard prefetch.Heard) types.TurnAsked {
	for _, ev := range req.Ask() {
		if fire, ok := events.DataAs[*types.TaskAssigned](ev); ok && fire != nil && fire.FollowUp != nil {
			return builtin.AskedOf(turn, builtin.Woke{}, heard, fire.FollowUp)
		}
	}
	return builtin.AskedOf(turn, wokeBy(req.Ask(), e.notifyPrompts(), e.liveParties(), turn), heard, nil)
}

// wokeBy is what evs, which woke turn, say, by who wrote it: each message by its label
// ([notify.SalientMessages]), under the name of a colleague who isn't the one that asked.
//
// A TITLE IS THE COMPANY'S ON A SURFACE OF THE ENGINE'S ALONE. A vendor's app doesn't say who wrote one, and a
// stranger's ticket is handed on with it. Where evs say nothing the turn has its feed line, the engine's.
func wokeBy(evs []*events.Event, prompts notify.Prompts, parties notify.Parties, turn *turnctx.Turn) builtin.Woke {
	var ours, others []string
	for _, ev := range evs {
		if ev == nil {
			continue
		}
		n, ok := events.DataAs[*types.ExternalNotification](ev)
		if !ok || n == nil {
			if part, says := eventAsk(prompts, parties, turn.Handle(), ev); says {
				ours = append(ours, prefetch.Ask{part}.Text())
			}
			continue
		}
		if title := strings.TrimSpace(n.Subject); title != "" && !n.SubjectIsLabel {
			if n.Writer != nil {
				ours = append(ours, title)
			} else {
				others = append(others, title)
			}
		}
		for _, m := range notify.SalientMessages(prompts, *n, parties, turn.Handle()) {
			switch by := m.Label.Authors; {
			case m.Label.Trust == provenance.TrustExternal, m.Label.Trust == provenance.TrustPage:
				others = append(others, m.Text)
			case len(by) == 1 && by[0].Seat != "" && by[0].Seat != turn.Requester:
				ours = append(ours, by[0].Seat+": "+m.Text)
			default:
				ours = append(ours, m.Text)
			}
		}
	}
	if len(ours) == 0 && len(others) == 0 {
		return builtin.Woke{Ours: turn.Title}
	}
	return builtin.Woke{Ours: strings.Join(ours, "\n\n"), Others: strings.Join(others, "\n\n")}
}

// said is what was written to turnID's run since that began ([builtin.SaidSince]), read off its record
// at each call: the answers to its questions, as leads opens them, then the notes to it and the messages
// that joined it, in the order they were filed. A run with no record was written nothing, and what this
// node can't open is left out, which the run's own reads of it say.
//
// A NOTE IS AN ORDER, for only who leads the seat or runs the company files one. A MESSAGE IS ONE OF
// WHOEVER THE RUN WORKS FOR AND OF A LEAD, and never where it was written for somebody outside: what
// another agent hands on for them is their words.
func (s *runSteers) said(ctx context.Context, turnID string, leads *sandbox.LeadSeal) ([]builtin.Said, error) {
	if s == nil {
		return nil, nil
	}
	run, found, err := s.store.Get(ctx, turnID)
	if err != nil || !found {
		return nil, err
	}
	kept, err := s.store.Leads(ctx, run)
	if err != nil {
		return nil, err
	}
	var out []builtin.Said
	for _, k := range kept.Kept {
		if k.Kind != sandbox.LeadKindAnswer {
			continue
		}
		lead, err := openLead(turnID, k, leads)
		if err != nil {
			continue
		}
		a := lead.Answer
		by := whoAnswered(a)
		if len(by) == 0 || a.Withdrawn || a.Refused != nil {
			continue
		}
		out = append(out, builtin.Said{By: by, Orders: true, Question: a.Question, Words: a.Words})
	}
	for _, n := range run.Steer.Notes {
		if n.For == "" {
			if note, ok := s.open(turnID, n); ok {
				out = append(out, builtin.Said{By: []string{note.By}, Orders: true, Words: note.Text})
			}
			continue
		}
		if end := n.WakeEnd(); end != types.JoinDelivered && end != types.JoinUnconfirmed {
			continue
		}
		for _, w := range s.openWakes(turnID, n) {
			if one, ok := wakeSaid(w); ok && !w.HandedBack {
				out = append(out, one)
			}
		}
	}
	return out, nil
}

// whoAnswered is who gave an answer that the engine keeps: whom it names, or else the seats that wrote it
// in chat. Nobody where one of them is not of the company.
func whoAnswered(a *sandbox.LeadAnswer) []string {
	if a.By != "" {
		return []string{a.By}
	}
	if a.Label == nil || a.Label.Trust != provenance.TrustColleague {
		return nil
	}
	var by []string
	for _, author := range a.Label.Authors {
		if author.Seat != "" {
			by = append(by, author.Seat)
		}
	}
	return by
}

// wakeSaid is what w says to the run it joined, and false where it is nobody else's words: a record of what
// happened, the engine's, or the agent's own.
func wakeSaid(w steer.Wake) (builtin.Said, bool) {
	said := builtin.Said{Words: w.Text}
	switch w.Relation {
	case steer.RelationRequester, steer.RelationLead:
		said.Orders = w.WritesFor.Kind != types.ActsAsOutsider
	case steer.RelationColleague, steer.RelationOutside:
	default:
		return builtin.Said{}, false
	}
	if w.By != "" {
		said.By = []string{w.By}
	}
	return said, w.Text != "" && w.Happened == nil
}
