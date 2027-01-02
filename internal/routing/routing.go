// Package routing is who a committed record concerns, and which of them it
// wakes: the one rule every native domain routes its notices by. The work
// tracker and the knowledge base each declare their own reasons for telling
// somebody about a change; this package is what those reasons are applied
// by, so "who hears about this, and why" has one answer however many domains
// ask it, rather than a copy per domain that drifts.
//
// # Two functions, and why the answer is never one
//
// A domain's candidate function offers its record's mentions and routing
// snapshot to a [Builder]. Where the domain's APPLIER writes a notice row per
// candidate, as the tracker's does, that function is PURE OVER ITS RECORD:
// it reads no clock, no organization, no registry and no actor, because the
// applier calls it inside its transaction, where the determinism rules
// forbid anything a second data node could answer differently, and the wake
// path calls it again on another node minutes later and must get the same
// set.
//
// [Route] is the post-filter, and it needs the ONE fact a record cannot
// carry: who the company employs RIGHT NOW. Who made the change IS on the
// record, which is why an applier takes Route's actor step too
// ([Candidate.Hears]) and leaves only the roster to the wake. Splitting the
// roster out is what makes an applier's notice rows a complete record of
// everyone a change concerned but its author, while the wake goes only to
// the people still there.
//
// # One reason per handle, and the order is the precedence
//
// The first reason that names a handle is the one that handle hears under,
// and every later offer of the same handle is dropped — [Builder]'s add-once
// rule. A person who is mentioned AND watching is told they were mentioned:
// the stronger fact, and the one they will act on. So the order a domain
// OFFERS its reasons in IS its precedence, decided in the one function that
// offers them.
//
// A domain that also declares its reasons as a LIST in that order, for the
// surfaces that print and filter by reason (the tracker's Reasons is one),
// has written the precedence twice. It holds the list to its candidate
// function with a test: for every kind it routes, with a different handle in
// every field it routes from, the candidates come back in the list's order.
// A reordered arm and a reordered list then both fail. A list held only by a
// comment saying it matches drifts, and nothing fails.
//
// EVERY OFFER IS HELD TO THE RULE, a notice about another subject than the
// record's own included, because a record reaches one handle ONCE in both
// places that keep what it reached: a domain's notice row is keyed on the
// record and the recipient, and a wake's id is derived from the same two, so
// a second notice to one person on one record collapses into the first and
// is never delivered. A domain with news for somebody about ANOTHER subject
// writes it on a record of that subject's own, which reaches them under its
// own reason and answers for itself afterwards: the tracker's unblocked
// repair tells a dependent's assignee in a commit on the dependent, not on
// the task whose close freed it. A domain whose ONE record carries several
// subjects' news by construction — Gitlet's, which folds pushes from
// unrelated clients into one record and lands several queue entries in one —
// keys both on the subject too, and offers each subject's news to a Builder
// of its own (internal/gitlet's Concerns and NoticeID).
//
// # Words wake only the seats they address (ADR-0113)
//
// Who a change CONCERNS and who it WAKES are two answers, and every domain
// draws the second one by one rule. A standing arrangement (following a room
// or a thread, having spoken in a thread, being a task's owner or watcher, the
// other side of a direct conversation) wakes a seat only for words that ask
// something and are addressed to nobody in particular. Words that name a seat,
// ask one or answer one wake the seats they address; an agent's words ask
// something only where the agent says so; and a seat still owing an answer in
// a thread is woken by what is said there. Each domain reads those facts from
// its own structured records (the tracker's asks and answers, the chat's
// `asks` statement and receipts), never from prose, and a reason whose wake
// turns on who the handle is offers it through [Builder.AddWaking].
//
// Whom a woken turn works for is not routing's: an agent's record names whom
// it was written for (ADR-0109) and its wake carries that to the turn, while
// who is woken is decided by [Route]'s steps exactly as before.
//
// # The fallback is a chain
//
// A domain offers a lead to fall back on when nobody ordinary hears a change,
// and offers it as an ORDERED LIST ([Builder.Fallback]) rather than one
// handle, for one common case: a lead filing an unattended item into their
// own team. With one candidate, the actor drop removes it and the change
// reaches NOBODY; with the chain, the unit's lead is dropped as the actor and
// the next lead hears. And only the lowest-ranked fallback that survives is
// woken, never the whole chain: waking every lead in it for every unattended
// change is how a fallback becomes something people filter out.
//
// # Told and woken are two answers
//
// Every candidate a [Builder] keeps is TOLD — an applier writes it a notice
// row — and [Candidate.Wakes] says whether its notice also STARTS A TURN. A
// domain that draws that line hands the builder its rule
// ([Builder.StartsTurn]); one that does not wakes everybody it tells. The
// tracker draws it, because on a live company most of the turns its notices
// started were for changes that asked their seat nothing: a watcher reading
// another agent's status note, an assignee reading a colleague's
// acknowledgement. Those stay in the inbox, read when the seat next opens the
// task.
//
// THE FIRST REASON IS WHAT A HANDLE IS TOLD, AND ANY ORDINARY REASON WAKES IT.
// Precedence decides which fact a recipient reads, and a stronger fact that
// starts no turn must not swallow a weaker one that does: the reporter of a
// task who also wrote in the thread a reply lands in is told "a task you
// reported", and is still woken, because the reply is to something they
// wrote. So a later offer of a handle the builder already holds still adds
// its wake to that candidate, though never its reason: [Candidate.WakesAs] says
// which role the turn is for. A fallback's or an inbox-only offer's does not:
// neither is an ordinary reason to hear. The exception is a notice that says what
// a handle is NOT any more ([Builder.Notice]).
//
// AND WHO IS WOKEN IS DECIDED AFTER THE FALLBACK. A candidate told and not
// woken still heard about the change, so it keeps the fallback quiet as any
// ordinary survivor does: filtering it out first would turn every quiet
// change on a watched item into a lead's page, which is the noise the line
// exists to remove.
//
// # Reasons stay the domain's
//
// This package declares no reason. A domain's reasons are its own closed set
// — a named string type with a Valid method — and [Candidate] is generic over
// that type, so a domain's [Builder] accepts only its own reasons, and a
// candidate's reason is still that type when the domain's own predicates
// read it back: which reasons wake the actor, which oblige an answer. A
// reason field of plain string would accept any string at the offer and need
// a conversion at every read. The knowledge base is the degenerate case: two
// reasons, a one-link chain, and no reason that wakes its actor — and,
// writing no notice rows, it takes that one link from the org chart its
// parser holds rather than from the record.
//
// # Who a record reached, as a reader can say it afterwards
//
// A domain that keeps one row per recipient can be asked, record by record,
// who each one reached. An EMPTY answer is three facts rather than one — the
// routing resolved to nobody, a retention sweep took the rows, or there is
// nothing to date the absence against — and each sends a reader somewhere
// different, so [DeliveryOf] answers a [Delivery] rather than a boolean.
//
// # Values only
//
// The standard library and nothing else. A domain's applier runs a [Builder]
// inside its transaction and every domain imports this package, so it opens
// no store, reads no clock and no configuration, and holds no roster. The
// one thing that would differ between two nodes, the roster, is passed in by
// the caller that has it, as [Route]'s registry; the actor passed beside it
// is the record's own, the same on every node that reads the record.
package routing

import (
	"cmp"
	"slices"
)

// Candidate is one handle a record concerns, and why.
//
// R is the domain's own reason type; see the package doc for why it is a
// parameter rather than a string.
type Candidate[R ~string] struct {
	// Handle is the seat the notice is for, in the spelling a record's
	// actor is written in — a person writes as the seat they hold
	// (iam.ActorFor) — which is what lets [Route] compare the two.
	Handle string

	// Reason is the one reason this handle hears under: the first its
	// domain offered for it.
	Reason R

	// Addressed marks a notice that asks something of its recipient — a
	// turn that must answer rather than absorb. The domain decides it per
	// reason and per record: a bulk gesture, for one, addresses nobody.
	Addressed bool

	// FallbackOnly marks a candidate kept only when no ordinary one
	// survives [Route], and FallbackRank is its place in the chain
	// [Builder.Fallback] offered, which orders those among themselves.
	FallbackOnly bool
	FallbackRank int

	// InboxOnly marks a candidate written to the inbox and never woken, but where
	// it is FallbackOnly too ([Builder.Notice]): then only the fallback wakes it,
	// and [Route] answers it without this mark.
	InboxOnly bool

	// Wakes marks a candidate whose notice starts a turn, as its domain's
	// rule decides ([Builder.StartsTurn]). One that does not is still told —
	// its notice row is written — and still counts as somebody who heard
	// about the change when [Route] decides whether the fallback is needed.
	//
	// FALSE IS "TOLD, NOT WOKEN", so a candidate is woken only where a
	// builder said so: every [Builder] sets it, true for every reason of a
	// domain that names no rule.
	Wakes bool

	// WakesAs is the reason whose turn the notice starts where a later offer of the
	// handle brought it, so a prompt can ask for what that role asks: Reason is what
	// the handle is told. Empty where Reason starts the turn itself.
	WakesAs R
}

// Hears reports whether c is told of a change actor made.
//
// Everybody but the actor is. The actor is told only under a reason
// wakesActor says is news to them (the tracker's `unblocked`), and a nil
// wakesActor names none: telling somebody what they just did wastes a model
// round and clutters their inbox.
//
// THE ONE STEP OF [Route] A RECORD CAN TAKE ON ITS OWN: the author is on the
// record, so an applier writing notice rows, which holds no roster, asks this
// too.
func (c Candidate[R]) Hears(actor string, wakesActor func(R) bool) bool {
	return c.Handle != actor || (wakesActor != nil && wakesActor(c.Reason))
}

// Builder collects a record's candidates in its domain's precedence order:
// the first offer that names a handle is the one it hears under (see the
// package doc). The zero value is ready to use, and one builder serves one
// record.
type Builder[R ~string] struct {
	// StartsTurn is the domain's rule for which of its reasons start a turn
	// ([Candidate.Wakes]). Nil wakes every candidate the builder keeps: the
	// answer for a domain whose every notice is worth a turn, so a domain
	// draws the line only by naming it.
	StartsTurn func(R) bool

	out []Candidate[R]
	// named is where each handle's one candidate sits in out, so a later
	// ordinary offer of the same handle can still add its wake.
	named map[string]int
	// open are the handles whose notice leaves them every other role
	// ([Builder.Notice]).
	open map[string]bool

	// ranks is how many places [Builder.Fallback] has handed out.
	ranks int
}

// Add offers handle under reason. An empty handle adds nothing, because a
// snapshot field nothing filled is an empty handle, and a reason whose field
// went unfilled must route to nobody rather than to a recipient called "".
// A handle an earlier offer already named keeps that offer's reason, and
// gains this one's wake where both are ordinary offers (see the package doc,
// "Told and woken are two answers").
func (b *Builder[R]) Add(handle string, reason R, addressed bool) {
	b.AddWaking(handle, reason, addressed, b.wakes(reason))
}

// AddWaking offers handle as [Builder.Add] does, with whether its notice
// starts a turn decided by the caller for this one handle rather than by the
// reason: the case of a reason whose wake turns on who the handle is, such as
// a thread participant that still owes an answer in the thread (ADR-0113).
func (b *Builder[R]) AddWaking(handle string, reason R, addressed, wakes bool) {
	if i, ok := b.named[handle]; ok {
		held := &b.out[i]
		if b.open[handle] && wakes && !held.FallbackOnly {
			held.InboxOnly = false
		}
		if wakes && !held.Wakes && !held.FallbackOnly && !held.InboxOnly {
			held.Wakes, held.WakesAs = true, reason
		}
		return
	}
	b.claim(Candidate[R]{
		Handle: handle, Reason: reason, Addressed: addressed, Wakes: wakes,
	})
}

// AddAll offers each handle in turn, as [Builder.Add] does one.
func (b *Builder[R]) AddAll(handles []string, reason R, addressed bool) {
	for _, handle := range handles {
		b.Add(handle, reason, addressed)
	}
}

// InboxOnly offers handle as a candidate written to the inbox and never
// woken: the notice of a decision somebody else made about them, which a
// person reads and a seat is not turned for.
//
// IT CLAIMS ITS HANDLE like any other offer, so a stronger reason offered
// earlier keeps it, and nothing offered later outranks it.
func (b *Builder[R]) InboxOnly(handle string, reason R) {
	b.claim(Candidate[R]{Handle: handle, Reason: reason, InboxOnly: true})
}

// Notice offers handle as [Builder.InboxOnly] does and leaves it every other role it
// has: the notice that something is no longer its own, which must not cost it the turn
// of what it still is. A later offer that starts a turn makes it an ordinary candidate,
// and a place in the fallback's chain stays its place ([Builder.Fallback]), for [Route]
// to fall back to. An offer that starts none changes nothing: who is told of a loss
// is not thereby somebody who heard the change.
func (b *Builder[R]) Notice(handle string, reason R) {
	if _, ok := b.named[handle]; handle == "" || ok {
		return
	}
	b.InboxOnly(handle, reason)
	if b.open == nil {
		b.open = map[string]bool{}
	}
	b.open[handle] = true
}

// Fallback offers chain as the ordered fallback, under reason.
//
// A HANDLE'S RANK IS ITS PLACE IN THE CHAIN — counted across every Fallback
// call on this builder — and an empty link or an already-named one keeps its
// place while adding nothing, so the second lead is ranked second whether or
// not there is a first. [Route] keeps the lowest-ranked fallback that
// survives, and only when no ordinary candidate did.
func (b *Builder[R]) Fallback(reason R, chain ...string) {
	for _, handle := range chain {
		rank := b.ranks
		b.ranks++
		if i, ok := b.named[handle]; ok && b.open[handle] && b.out[i].InboxOnly && !b.out[i].FallbackOnly {
			held := &b.out[i]
			held.FallbackOnly, held.FallbackRank = true, rank
			held.Wakes, held.WakesAs = b.wakes(reason), reason
			continue
		}
		b.claim(Candidate[R]{
			Handle: handle, Reason: reason, FallbackOnly: true, FallbackRank: rank,
			Wakes: b.wakes(reason),
		})
	}
}

// Candidates is every candidate the builder kept, in the order offered — which
// is the domain's precedence. Nil when nothing was kept.
func (b *Builder[R]) Candidates() []Candidate[R] { return b.out }

// claim adds c unless its handle is empty or already named — the add-once
// rule every offer is held to.
func (b *Builder[R]) claim(c Candidate[R]) {
	if _, ok := b.named[c.Handle]; c.Handle == "" || ok {
		return
	}
	if b.named == nil {
		b.named = map[string]int{}
	}
	b.named[c.Handle] = len(b.out)
	b.out = append(b.out, c)
}

// wakes is the domain's rule for reason, and true where it names none.
func (b *Builder[R]) wakes(reason R) bool {
	return b.StartsTurn == nil || b.StartsTurn(reason)
}

// Route is the post-filter: which of a record's candidates are woken. Steps,
// in order: (1) drop inbox-only candidates, but for one the fallback may wake
// ([Builder.Notice]); (2) drop the actor unless
// wakesActor says it is news to them ([Candidate.Hears]); (3) drop handles
// registry says are no longer employed (nil admits all), which keep their
// notice row; (4) if no ordinary candidate survived, keep only the
// LOWEST-RANKED fallback still employed; (5) keep candidates whose notice
// starts a turn ([Candidate.Wakes]), AFTER the fallback is decided.
//
// THE REGISTRY IS ASKED ONLY ABOUT A HANDLE WHOSE ANSWER COULD CHANGE THE
// RESULT (a lookup is counted and paid per handle): never the actor (the author
// iam.ActorFor records), an inbox-only candidate or a fallback while an
// ordinary one survives; the chain in rank order, stopping at the first employed.
func Route[R ~string](candidates []Candidate[R], registry func(string) bool,
	actor string, wakesActor func(R) bool) []Candidate[R] {

	return Waking(Heard(candidates, registry, actor, wakesActor))
}

// Heard is [Route] without its fifth step: every candidate told of the change,
// woken or not. Those it holds and [Route] drops are the change's held wakes.
func Heard[R ~string](candidates []Candidate[R], registry func(string) bool,
	actor string, wakesActor func(R) bool) []Candidate[R] {

	employed := func(handle string) bool { return registry == nil || registry(handle) }
	var ordinary, fallback []Candidate[R]
	for _, c := range candidates {
		if c.InboxOnly && !c.FallbackOnly || !c.Hears(actor, wakesActor) {
			continue
		}
		if c.FallbackOnly {
			// NOT ASKED ABOUT YET: a link is a question only once nobody
			// ordinary survives, which the loop has not finished saying.
			fallback = append(fallback, c)
			continue
		}
		if employed(c.Handle) {
			ordinary = append(ordinary, c)
		}
	}
	if len(ordinary) > 0 {
		return ordinary
	}
	// THE RANK DECIDES, never the place in the slice a caller assembled —
	// stable, so two links a caller gave one rank keep the order it gave.
	slices.SortStableFunc(fallback, func(a, b Candidate[R]) int {
		return cmp.Compare(a.FallbackRank, b.FallbackRank)
	})
	for _, c := range fallback {
		if employed(c.Handle) {
			c.InboxOnly = false
			return []Candidate[R]{c}
		}
	}
	return nil
}

// Held is the candidates heard that are not among woken, in heard's order.
func Held[R ~string](heard, woken []Candidate[R]) []Candidate[R] {
	reached := make(map[string]bool, len(woken))
	for _, c := range woken {
		reached[c.Handle] = true
	}
	var out []Candidate[R]
	for _, c := range heard {
		if !reached[c.Handle] {
			out = append(out, c)
		}
	}
	return out
}

// Waking is [Route]'s fifth step: the candidates whose notice starts a turn,
// in the order given, and nil when none does.
func Waking[R ~string](heard []Candidate[R]) []Candidate[R] {
	var out []Candidate[R]
	for _, c := range heard {
		if c.Wakes {
			out = append(out, c)
		}
	}
	return out
}
