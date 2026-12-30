package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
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
// A TITLE IS THE COMPANY'S ON A SURFACE OF THE ENGINE'S ALONE: a vendor's app doesn't say who wrote one. A TEXT IS AN
// ORDER THERE ONLY WHERE WHOEVER CAUSED THE NOTICE WROTE IT, AND AN AGENT'S ONLY WHERE IT HAS JUST DONE SO
// ([notify.SalientMessage]): a ticket that is handed on may be anybody's, or an agent's from work with an outsider's
// words, and what is looked up is the work of whoever acted, as they did ([types.ExternalNotification.SentFor]).
//
// WHAT AN AGENT WROTE AT WORK THAT CAME WITH AN OUTSIDER'S WORDS IS NO ORDER (ADR-0109), whoever's change woke
// the turn: its message, the title it gave, the reason of the wait it set. A colleague who assigns such an
// item orders what they wrote themselves. Where evs say nothing the turn has its feed line.
func wokeBy(evs []*events.Event, prompts notify.Prompts, parties notify.Parties, turn *turnctx.Turn) builtin.Woke {
	var ours, others []string
	for _, ev := range evs {
		if ev == nil {
			continue
		}
		n, ok := events.DataAs[*types.ExternalNotification](ev)
		if !ok || n == nil {
			if part, says := eventAsk(prompts, parties, turn.Handle(), ev); says {
				lead, words := apartFromOutside(ev, part, turn.Handle())
				ours, others = append(ours, lead...), append(others, words...)
			}
			continue
		}
		if title := strings.TrimSpace(n.Subject); title != "" && !n.SubjectIsLabel {
			if n.Writer != nil && !n.SubjectFromOutside {
				ours = append(ours, title)
			} else {
				others = append(others, title)
			}
		}
		_, came := writtenForIn(n).OutsidersWords()
		for _, m := range notify.SalientMessages(prompts, *n, parties, turn.Handle()) {
			switch by := m.Label.Authors; {
			case m.Label.Trust == provenance.TrustExternal, m.Label.Trust == provenance.TrustPage:
				others = append(others, m.Text)
			case came && !peopleWrote(by), n.Writer == nil && !m.Said && (!m.ByActor || !peopleWrote(by)):
				others = append(others, seatLead(by, "")+m.Text)
			default:
				ours = append(ours, seatLead(by, turn.Requester)+m.Text)
			}
		}
	}
	if len(ours) == 0 && len(others) == 0 {
		return builtin.Woke{Ours: turn.Title}
	}
	return builtin.Woke{Ours: strings.Join(ours, "\n\n"), Others: strings.Join(others, "\n\n")}
}

// apartFromOutside is part, what ev asks of handle's seat, as the engine's words and what is no order: the
// reason of a wait that was set at work with an outsider's words, and in a meet at such work what anybody says
// but one of the company's people.
func apartFromOutside(ev *events.Event, part prefetch.AskPart, handle string) (ours, others []string) {
	if pickup, ok := events.DataAs[*types.WorkPickup](ev); ok && pickup != nil {
		if pickup.WaitFromOutside {
			return []string{pickup.Lead()}, []string{part.Text}
		}
	} else if _, came := workingForIn([]*events.Event{ev}, handle).OutsidersWords(); came &&
		(part.Label == nil || !peopleWrote(part.Label.Authors)) {
		return []string{part.Lead}, []string{part.Text}
	}
	return []string{prefetch.Ask{part}.Text()}, nil
}

// peopleWrote reports whether the company's people wrote it, and nobody else: not where nothing says who did.
func peopleWrote(by []provenance.Author) bool {
	return len(by) > 0 && !slices.ContainsFunc(by, func(a provenance.Author) bool { return a.Kind != iam.ActorHuman })
}

// seatLead is the one seat that wrote it, before its words: nothing for the seat known, and where it is not one's.
func seatLead(by []provenance.Author, known string) string {
	if len(by) != 1 || by[0].Seat == "" || by[0].Seat == known {
		return ""
	}
	return by[0].Seat + ": "
}

// saidSince is [runSteers.said] on this node.
func (e *Engine) saidSince(ctx context.Context, turn string) ([]builtin.Said, error) {
	return e.runSteers.said(ctx, turn, e.leads)
}

// said is what was written to turnID's run since that began ([builtin.SaidSince]), read off its record
// at each call: the answers to its questions, as leads opens them, then the notes to it and the messages
// that joined it, in the order they were filed. A run with no record was written nothing, and what this
// node can't open is left out, which the run's own reads of it say.
//
// A NOTE IS AN ORDER, for only who leads the seat or runs the company files one. A MESSAGE IS ONE OF
// WHOEVER THE RUN WORKS FOR AND OF A LEAD, and never where it was written for somebody outside: what
// another agent hands on for them is their words. WHAT SOMEBODY CHOSE OF AN APPROVAL IS NO WORD
// ([sandbox.LeadAnswer.Chosen]): it lets a call, a step or a plan go on, or doesn't, and orders nothing else.
// NOR IS WHAT NO PERSON SAYS WITH IT: a delegate, the engine, or the agent as it withdraws its question.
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
		if len(by) == 0 || a.ByKind == iam.ActorAgent || a.ByKind == iam.ActorSystem || a.Refused != nil || a.Words == "" {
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
