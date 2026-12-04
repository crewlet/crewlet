package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/textcut"
)

// THE LEDGER is what the engine itself recorded in a conversation, told
// beside every question and every plan step's run: each change proposed and
// how it ended, each plan's cards, checks and the person's moves on it, and
// each browser run's start and end with the outcome the plan recorded and
// whether the step's file came. Never the model's prose, a revision's reason,
// a run's line or a page's label, which read_conversation hands over fenced.
// A plan or a change written after outside text is named by the engine's
// identifiers alone (a plan's id, a change's tool), never its title or
// target, which are its author's; any other title is held to an allowlist
// ([ledgerTitle]), so none closes its quotes or adds a record. Newest first,
// within [LedgerEvents] and [LedgerBytes], saying what it left out.

// ledgerHeader leads the block.
const ledgerHeader = "What the engine recorded in this conversation, newest first, on the " +
	"company's clock. It is the engine's own record of what happened, which an earlier " +
	"answer, yours included, never outweighs:"

// ledgerTitle is a title the ledger names, a change's or a plan's: quoted,
// holding only the check words' characters ([allowedText]) and a title's
// punctuation, none of which closes the quotes, cut to one line of the drawer.
func ledgerTitle(v string) string {
	return "“" + textcut.Within(allowedText(v, wordPunctuation+"',()&"), ledgerTitleBytes) + "”"
}

// ledgerTitleBytes bounds a title the ledger names: one line of the drawer.
const ledgerTitleBytes = 120

// ledgerEvent is one record with when it was made: its words, which name an
// earlier time (a change's proposal, a run's start) between before and after
// where inner is set.
type ledgerEvent struct {
	at            time.Time
	before, after string
	inner         time.Time
	// apps are the apps of the cards the record was built from.
	apps []string
}

// said is e on zone's clock; a standing record, which has no time, as it is.
func (e ledgerEvent) said(zone *time.Location) string {
	line := e.before
	if !e.inner.IsZero() {
		line += e.inner.In(zone).Format(ledgerTime)
	}
	if e.at.IsZero() {
		return line + e.after
	}
	return e.at.In(zone).Format(ledgerTime) + ": " + line + e.after
}

// ledger is a conversation's records as one reader may be told them.
type ledger struct {
	// standing is where the person took each plan, which the plan keeps
	// without when; events are the dated records.
	standing []ledgerEvent
	events   []ledgerEvent
	// hidden counts records over an app the reader no longer holds.
	hidden int
}

// ledgerPlan is a plan as its records name it: by its latest card the reader
// may read, with the apps of every such card and when the newest was drawn.
type ledgerPlan struct {
	name   string
	apps   []string
	latest wire.PlanCard
	drawn  time.Time
}

// ledgerOf is t's ledger for reader: a record built from a card they may no
// longer read is counted, never told.
func ledgerOf(t assistantdomain.Transcript, reader iam.Principal) ledger {
	var l ledger
	var order []uuid.UUID
	plans := map[uuid.UUID]*ledgerPlan{}
	at := map[uuid.UUID]time.Time{}
	for _, m := range t.Messages {
		at[m.ID] = m.CreatedAt
	}
	for _, c := range t.Cards {
		p := c.Card.Plan
		if p == nil {
			continue
		}
		if _, ok := cards.Visible(c.Apps, c.Card, reader); !ok {
			l.hidden++
			continue
		}
		named := plans[p.PlanID]
		if named == nil {
			named = &ledgerPlan{}
			plans[p.PlanID] = named
			order = append(order, p.PlanID)
		}
		named.apps, named.drawn = append(named.apps, c.Apps...), at[c.Message]
		if p.Revision >= named.latest.Revision {
			named.latest, named.name = *p, planName(*p)
		}
		l.events = append(l.events, ledgerEvent{at: at[c.Message], before: revisionLine(*p),
			apps: c.Apps})
	}
	l.proposals(t, reader, plans)
	l.runs(t, plans)
	slices.SortStableFunc(order, func(a, b uuid.UUID) int { return plans[b].drawn.Compare(plans[a].drawn) })
	for _, id := range order {
		l.plan(plans[id], t.Plans[id])
	}
	for id, st := range t.Plans {
		if plans[id] == nil {
			l.plan(nil, st)
		}
	}
	slices.SortStableFunc(l.events, func(a, b ledgerEvent) int { return b.at.Compare(a.at) })
	return l
}

// planName is a plan as the ledger names it: by its title, or by its id
// where it was written after outside text, as the conversation's card
// summary names it too ([planSummary]).
func planName(p wire.PlanCard) string {
	what := "the plan"
	if p.Source == wire.PlanFromSetup {
		what = "the setup plan"
	}
	if p.Taint != "" {
		return what + " " + p.PlanID.String() + " (written after outside text)"
	}
	return what + " " + ledgerTitle(p.Title)
}

// revisionLine is one of a plan's cards: drawn, or what its revision changed
// by step id, never the reason the model gave.
func revisionLine(p wire.PlanCard) string {
	name := planName(p)
	if p.Revision <= 1 || p.Revised == nil {
		return fmt.Sprintf("%s was drawn with %d steps", name, len(p.Steps))
	}
	var parts []string
	if len(p.Revised.Added) > 0 {
		parts = append(parts, "added "+strings.Join(p.Revised.Added, ", "))
	}
	if len(p.Revised.Edited) > 0 {
		parts = append(parts, "changed "+strings.Join(p.Revised.Edited, ", "))
	}
	var dropped []string
	for _, d := range p.Revised.Dropped {
		if d.Revision == p.Revision {
			dropped = append(dropped, d.ID)
		}
	}
	if len(dropped) > 0 {
		parts = append(parts, "dropped "+strings.Join(dropped, ", "))
	}
	line := fmt.Sprintf("%s was revised to revision %d", name, p.Revision)
	if len(parts) > 0 {
		line += ": " + strings.Join(parts, "; ")
	}
	return line
}

// proposals adds every change proposed in t, at its last move: a browser
// call is no change, and a read of the screen proposes nothing.
func (l *ledger) proposals(t assistantdomain.Transcript, reader iam.Principal,
	plans map[uuid.UUID]*ledgerPlan) {

	apps := map[uuid.UUID][]string{}
	for _, c := range t.Cards {
		if c.Card.Proposal != nil {
			apps[c.Card.Proposal.ProposalID] = c.Apps
		}
	}
	steps, of := map[uuid.UUID]string{}, map[uuid.UUID]*ledgerPlan{}
	for id, st := range t.Plans {
		for step, p := range st.Prepared {
			if named, ok := plans[id]; ok {
				steps[p], of[p] = " for step "+step+" of "+named.name, named
			}
		}
	}
	for _, p := range t.Proposals {
		if p.Scope == wire.ScopeBrowser || p.Tool == catalog.ReadScreenTool || p.Card.Proposal == nil {
			continue
		}
		if _, ok := cards.Visible(apps[p.ID], p.Card, reader); !ok {
			l.hidden++
			continue
		}
		e := ledgerEvent{at: cmp.Or(p.SettledAt, p.DecidedAt, p.CreatedAt),
			before: "the change " + changeName(p.Tool, *p.Card.Proposal) + steps[p.ID] + ", proposed ",
			inner:  p.CreatedAt, after: ", " + proposalWords(p.State), apps: apps[p.ID]}
		if named := of[p.ID]; named != nil {
			e.apps = slices.Concat(e.apps, named.apps)
		}
		l.events = append(l.events, e)
	}
}

// changeName is a change as the ledger names it: by its title and target, or
// by its tool where it was written after outside text, whose title and target
// may hold the values the text chose.
func changeName(tool string, c wire.ProposalCard) string {
	if c.Taint != "" {
		return "through " + tool + " (written after outside text)"
	}
	what := ledgerTitle(c.Title)
	if strings.TrimSpace(c.Target) != "" {
		what += " on " + ledgerTitle(c.Target)
	}
	return what
}

// proposalWords is how a proposal stands, in the engine's words.
func proposalWords(s wire.ProposalState) string {
	switch s {
	case wire.ProposalProposed:
		return "waits for the person's approval"
	case wire.ProposalApproved, wire.ProposalExecuting, wire.ProposalApplying:
		return "was approved and is being applied"
	case wire.ProposalApplied:
		return "was applied"
	case wire.ProposalFailed:
		return "was refused when it ran"
	case wire.ProposalUnknown:
		return "was sent, and its outcome could not be confirmed"
	case wire.ProposalDeclined:
		return "was declined, or its turn was stopped"
	case wire.ProposalExpired:
		return "expired with nobody deciding it"
	case wire.ProposalStale:
		return "was not applied: what it changes had moved since it was proposed"
	}
	return "is " + string(s)
}

// runs adds every plan step's run in the browser: when it began and, once
// over, how it ended, with the outcome the plan recorded where this run is
// the step's latest, and whether the file the step brings came.
func (l *ledger) runs(t assistantdomain.Transcript, plans map[uuid.UUID]*ledgerPlan) {
	for _, row := range t.Turns {
		if row.Browser == nil {
			continue
		}
		named, ok := plans[row.Browser.PlanID]
		if !ok {
			l.hidden++
			continue
		}
		step := row.Browser.Step
		e := ledgerEvent{at: row.StartedAt, before: "the browser run of step " + step + " of " + named.name,
			apps: named.apps}
		if !row.State.Final() {
			e.after = " began, and is under way"
			l.events = append(l.events, e)
			continue
		}
		e.at, e.before, e.inner = row.EndedAt, e.before+", begun ", row.StartedAt
		e.after = ", ended " + turnWords(row.State)
		if run, ok := t.Plans[row.Browser.PlanID].Runs[step]; ok && run.TurnID == row.ID {
			e.after += "; the plan recorded the step " + runWords(run.Outcome)
			if s, ok := plan.Step(named.latest, step); ok && s.Browser != nil &&
				s.Browser.Upload != "" && run.Outcome == wire.PlanRunDone {
				e.after += ", and the file for step " + s.Browser.Upload + " came from the browser"
			}
		}
		l.events = append(l.events, e)
	}
}

// turnWords is how a turn ended, in the engine's words.
func turnWords(s wire.TurnState) string {
	switch s {
	case wire.TurnCompleted:
		return "with its answer"
	case wire.TurnStopped:
		return "stopped"
	case wire.TurnFailed:
		return "on an error"
	case wire.TurnInterrupted:
		return "interrupted"
	case wire.TurnExpired:
		return "expired"
	case wire.TurnBudgetExhausted:
		return "on a spent budget"
	case wire.TurnSuperseded:
		return "replaced by a later question"
	}
	return strings.ReplaceAll(string(s), "_", " ")
}

// plan adds a plan's checks, dated, and where the person took it, which the
// plan keeps without when; a plan the reader may read no card of (named nil)
// has them counted as hidden.
func (l *ledger) plan(named *ledgerPlan, st assistantdomain.PlanState) {
	parts := standingParts(st)
	if named == nil {
		l.hidden += len(st.Checks) + min(len(parts), 1)
		return
	}
	for _, step := range slices.Sorted(maps.Keys(st.Checks)) {
		c := st.Checks[step]
		when, err := time.Parse(time.RFC3339, c.At)
		if err != nil {
			continue
		}
		l.events = append(l.events, ledgerEvent{at: when, apps: named.apps,
			before: "the check of step " + step + " of " + named.name + " read " + checkWords(c.Outcome)})
	}
	if len(parts) > 0 {
		l.standing = append(l.standing, ledgerEvent{before: named.name + ": " + strings.Join(parts, "; "),
			apps: named.apps})
	}
}

// standingParts is where the person took a plan, which it keeps without when.
func standingParts(st assistantdomain.PlanState) []string {
	var parts []string
	switch st.Mode {
	case wire.PlanAuto:
		chose := "the person chose “" + wire.PlanLabelAuto + "”"
		if st.Proceeded > 0 {
			chose += fmt.Sprintf(" on revision %d", st.Proceeded)
		}
		parts = append(parts, chose)
	case wire.PlanGuide:
		parts = append(parts, "the person chose “"+wire.PlanLabelGuide+"”")
	}
	if len(st.Skipped) > 0 {
		parts = append(parts, "skipped "+strings.Join(st.Skipped, ", "))
	}
	if len(st.AwaitPress) > 0 {
		parts = append(parts, "waits for the person's press on "+strings.Join(st.AwaitPress, ", "))
	}
	for _, step := range slices.Sorted(maps.Keys(st.Reopened)) {
		parts = append(parts, fmt.Sprintf("step %s made current again %d times", step, st.Reopened[step]))
	}
	if st.Stopped {
		parts = append(parts, "stopped by the person")
	}
	return parts
}

// checkWords is what a check came to, in the engine's words.
func checkWords(o wire.PlanCheckOutcome) string {
	switch o {
	case wire.PlanCheckDone:
		return "done"
	case wire.PlanCheckMissing:
		return "still missing"
	case wire.PlanCheckUnchecked:
		return "not seen from Crewlet"
	case wire.PlanCheckPending:
		return "still in progress at the vendor"
	case wire.PlanCheckUnread:
		return "not read just now"
	case wire.PlanCheckAttested:
		return "done, as the person said"
	}
	return string(o)
}

// ledgerTold is the ledger as a turn is told it: the block, and the apps of
// the records it tells.
type ledgerTold struct {
	block string
	apps  []string
}

// told is the ledger as the turn is told it, its times on zone's clock,
// within [LedgerBytes]: where the person took at most [LedgerStandingLines]
// plans, the newest first, then the newest [LedgerEvents] dated records, then
// a count of what was left out. An empty block for a conversation with
// nothing recorded.
func (l ledger) told(zone *time.Location) ledgerTold {
	var out ledgerTold
	if len(l.standing) == 0 && len(l.events) == 0 && l.hidden == 0 {
		return out
	}
	if zone == nil {
		zone = time.UTC
	}
	var b strings.Builder
	b.WriteString(ledgerHeader)
	room := func(line string) bool { return b.Len()+len(line)+1 <= LedgerBytes-ledgerTailBytes }
	tell := func(e ledgerEvent, line string) {
		b.WriteString(line)
		out.apps = append(out.apps, e.apps...)
	}
	if len(l.standing) > 0 {
		head := "\nWhere the person took each plan now (a plan keeps where it stands, not when it moved):"
		if room(head) {
			b.WriteString(head)
		}
	}
	left, standing := 0, 0
	for _, e := range l.standing {
		if line := "\n- " + e.said(zone) + "."; standing < LedgerStandingLines && room(line) {
			tell(e, line)
			standing++
		} else {
			left++
		}
	}
	told := 0
	for _, e := range l.events {
		line := "\n- " + e.said(zone) + "."
		if told == LedgerEvents || !room(line) {
			left++
			continue
		}
		tell(e, line)
		told++
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n(%d older records are left out.)", left)
	}
	if l.hidden > 0 {
		fmt.Fprintf(&b, "\n(%d records are hidden: they were built from access the person no "+
			"longer has.)", l.hidden)
	}
	out.block = b.String()
	return out
}

// ledgerTime is how a record's time is said, on the company's clock.
const ledgerTime = "2 January 15:04"

// ledgerTailBytes is the room kept for the block's closing counts.
const ledgerTailBytes = 160
