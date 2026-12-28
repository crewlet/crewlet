package book

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/period"
)

// The counters. Each is counted for the whole company, and those of a budget for the agent
// whose email it is as well.
const (
	// CounterReceived is the emails that a model was asked about or that were taken, each
	// once however often it is brought. One that comes under another name is another question
	// to the models, and one that is asked about again after its word has run out is asked
	// about twice. CounterReceivedNew is those of new writers.
	CounterReceived    = "received"
	CounterReceivedNew = CounterReceived + ofNew
	// CounterSent is the emails that went out, each once however often it is tried, and
	// CounterSentNew the answers to who was a new writer when he wrote.
	CounterSent    = "sent"
	CounterSentNew = CounterSent + ofNew
	// CounterFirst is the emails to outsiders who had not written first.
	CounterFirst = "first"
	// CounterLines is the rows of what no model read.
	CounterLines = "lines"
	// CounterBytes is what the files of all emails take now, and CounterBytesNew those of
	// new writers.
	CounterBytes    = "bytes"
	CounterBytesNew = CounterBytes + ofNew
	// CounterDays is on how many days the sending domain has sent, with the last of them.
	CounterDays = "days"
)

// ofNew ends the name of a counter and of a limit that new writers have for themselves.
const ofNew = "_new"

// The limits, as [email.Room] names them.
const (
	LimitReceived      = "received"
	LimitAgentReceived = "agent_received"
	LimitSent          = "sent"
	LimitAgentSent     = "agent_sent"
	// The half of each of those that new writers may use.
	LimitNew          = LimitReceived + ofNew
	LimitAgentNew     = LimitAgentReceived + ofNew
	LimitSentNew      = LimitSent + ofNew
	LimitAgentSentNew = LimitAgentSent + ofNew

	LimitWriter = "writer_day"
	LimitDomain = "domain_day"
	LimitThread = "thread_day"
	LimitFirst  = "first_day"
	// LimitUnanswered is a first email to somebody who has not answered the last one, and
	// LimitUnsent one to somebody to whom the last one has not left: its check wants other words.
	LimitUnanswered = "first_unanswered"
	LimitUnsent     = "first_unsent"
	// LimitShutOut is a writer whose emails the check stopped too often.
	LimitShutOut = "shut_out"
	LimitSpace   = "space"
	// LimitSpaceNew is the half of the space that new writers may use.
	LimitSpaceNew = LimitSpace + ofNew
	// LimitWord is no room at all: the check gave no word.
	LimitWord = "no_word"
	// LimitLeaving is none either: the email that came back is leaving at this moment.
	LimitLeaving = "leaving"
)

// scopeOf is where the numbers of an agent stand, or those of the whole company, whose
// handle is empty.
func scopeOf(agent string) string {
	if agent == "" {
		return coord.OrgScope
	}
	return agentScope + agent
}

const agentScope = "agent:"

// AgentOf is the agent whose numbers stand at scope, if they are an agent's.
func AgentOf(scope string) (handle string, is bool) { return strings.CutPrefix(scope, agentScope) }

func domainScope(domain string) string { return "domain:" + domain }

// company is the whole company alone, among those whose an email is ([numbers.add]).
var company = []string{""}

type counter struct{ scope, name string }

// numbers are the counters that one decision reads and moves.
type numbers struct {
	v     View
	l     Limits
	found map[counter][]Count
	moved []counter
}

func (n *numbers) of(c counter) ([]Count, error) {
	if counts, ok := n.found[c]; ok {
		return counts, nil
	}
	counts, err := n.v.Counts(c.scope, c.name)
	if err != nil {
		return nil, err
	}
	if n.found == nil {
		n.found = map[counter][]Count{}
	}
	n.found[c] = counts
	return counts, nil
}

func (n *numbers) set(c counter, counts []Count) {
	n.found[c] = counts
	if !slices.Contains(n.moved, c) {
		n.moved = append(n.moved, c)
	}
}

// changed is every number that was moved, as it is now.
func (n *numbers) changed() []Count {
	var all []Count
	for _, c := range n.moved {
		all = append(all, n.found[c]...)
	}
	return all
}

// tally is a counter of the windows that are open now.
func (n *numbers) tally(c counter) (coord.Tally, error) {
	counts, err := n.of(c)
	if err != nil {
		return coord.Tally{}, err
	}
	var t coord.Tally
	for _, k := range counts {
		if i := slices.Index(period.Periods[:], k.Period); i >= 0 && !n.l.unopened(i, k.Label) {
			t.Slots[i] = coord.Slot{Label: k.Label, Used: int(k.Used)}
		}
	}
	return t.Roll(n.l.Windows), nil
}

// unopened is whether the window called label can't be open yet for any clock that is
// right, so that one which ran ahead has counted in it. A [coord.Tally] never goes back to
// an earlier window, so without this a budget of a month would stay used up until the
// month that the clock had reached. The price is one allowance more.
func (l Limits) unopened(i int, label string) bool {
	return label > l.Windows[i].Label && l.ahead(l.Windows[i].End)
}

// add counts one email, for each whose it is: the company, an agent, or both. One of a new
// writer counts among theirs as well.
func (n *numbers) add(name string, whose []string, isNew bool) error {
	for _, agent := range whose {
		if err := n.raise(counter{scopeOf(agent), name}); err != nil {
			return err
		}
		if !isNew {
			continue
		}
		if err := n.raise(counter{scopeOf(agent), name + ofNew}); err != nil {
			return err
		}
	}
	return nil
}

// raise counts one in the windows that are open now.
func (n *numbers) raise(c counter) error {
	t, err := n.tally(c)
	if err != nil {
		return err
	}
	t = t.Add(1, n.l.Now)
	counts := make([]Count, len(period.Periods))
	for i, p := range period.Periods {
		counts[i] = Count{Scope: c.scope, Counter: c.name, Period: p, Label: t.Slots[i].Label, Used: int64(t.Slots[i].Used)}
	}
	n.set(c, counts)
	return nil
}

// total is a counter that runs through all time.
func (n *numbers) total(c counter) (int64, error) {
	counts, err := n.of(c)
	if err != nil || len(counts) == 0 {
		return 0, err
	}
	return counts[0].Used, nil
}

// move adds by to a counter that runs through all time, or takes it away. It never falls
// below nothing.
func (n *numbers) move(c counter, by int64) error {
	total, err := n.total(c)
	if err != nil || by == 0 {
		return err
	}
	n.set(c, []Count{{Scope: c.scope, Counter: c.name, Used: max(0, total+by)}})
	return nil
}

// store counts the file of a row, or takes it out of the count again.
func (n *numbers) store(r Row, by int64) error {
	if err := n.move(counter{coord.OrgScope, CounterBytes}, by); err != nil || !r.New {
		return err
	}
	return n.move(counter{coord.OrgScope, CounterBytesNew}, by)
}

// sent counts an email that goes out, and the day for the domain it goes out from. For an
// agent that has gone nobody counts any more. isNew is one to who was a new writer.
func (n *numbers) sent(agent string, isNew bool) error {
	whose := company
	if agent != "" {
		whose = []string{"", agent}
	}
	if err := n.add(CounterSent, whose, isNew); err != nil {
		return err
	}
	days, today, err := n.days()
	if err != nil || today {
		return err
	}
	c := counter{domainScope(n.l.Domain), CounterDays}
	n.set(c, []Count{{Scope: c.scope, Counter: c.name, Period: period.Day, Label: n.l.Windows[0].Label, Used: days + 1}})
	return nil
}

// days is on how many days the sending domain has sent, and whether today is one of them.
func (n *numbers) days() (days int64, today bool, err error) {
	counts, err := n.of(counter{domainScope(n.l.Domain), CounterDays})
	if err != nil || len(counts) == 0 {
		return 0, false, err
	}
	last := counts[0].Label
	return counts[0].Used, last >= n.l.Windows[0].Label && !n.l.unopened(0, last), nil
}

// sentCaps is the ceilings of what the whole company may send, and whether that of a day is a
// young domain's in place of the company's own.
func (n *numbers) sentCaps() (caps coord.Caps, slow bool, err error) {
	days, today, err := n.days()
	if err != nil {
		return nil, false, err
	}
	if today { // which is none on which it had sent when it began: the ceiling must not rise at noon
		days--
	}
	ceiling, over := slowly(days)
	if over {
		return n.l.Sent, false, nil
	}
	if own, capped := n.l.Sent[period.Day]; capped && own < ceiling {
		return n.l.Sent, false, nil
	}
	if caps = maps.Clone(n.l.Sent); caps == nil {
		caps = coord.Caps{}
	}
	caps[period.Day] = ceiling
	return caps, true, nil
}

// slowly is what a domain that has sent on so many days may send in one, and whether its
// slow start is over.
func slowly(days int64) (ceiling int, over bool) {
	ceiling = slowStart
	for range days / slowDays {
		if ceiling = ceiling * 3 / 2; ceiling >= slowTop {
			return slowTop, true
		}
	}
	return ceiling, false
}

// halves is caps for new writers alone: half of each, rounded up.
func halves(caps coord.Caps) coord.Caps {
	half := coord.Caps{}
	for p, ceiling := range caps {
		half[p] = (ceiling + 1) / 2
	}
	return half
}

func aDay(n int) coord.Caps { return coord.Caps{period.Day: n} }

// ---- rooms ---- //

var roomy = email.Room{May: email.MayYes}

// later is a limit that opens again within a day, or at a moment nobody knows.
func later(limit string, until time.Time) email.Room {
	return email.Room{May: email.MayLater, Limit: limit, Until: until}
}

// worst is the room of the limits together: a no before a later, and of two alike the one
// that stays shut longer.
func worst(rooms ...email.Room) email.Room {
	out := roomy
	for _, r := range rooms {
		a, b := slices.Index(email.Mays, r.May), slices.Index(email.Mays, out.May)
		if a > b || a == b && r.Until.After(out.Until) {
			out = r
		}
	}
	return out
}

// fits is whether one more email fits under caps, beside what t counted and the places that
// are held for answers still to come.
func (l Limits) fits(limit string, t coord.Tally, held int, caps coord.Caps) email.Room {
	if full := t.Refusing(1, caps); len(full) > 0 {
		shut := t.Refusal("", full, caps, l.Windows).RefusedWindow
		// A day's window opens again within a day, also where the clocks are set back in it.
		if shut.Period == period.Day || !shut.End.After(l.Now.Add(longestWait)) {
			return later(limit, shut.End)
		}
		return email.Room{May: email.MayNo, Limit: limit, Until: shut.End}
	}
	if len(t.Refusing(held+1, caps)) > 0 {
		// Each of those answers goes or is given up within a day, and nobody knows when.
		return later(limit, time.Time{})
	}
	return roomy
}

// budget is what one agent, or the whole company, may receive or send.
type budget struct {
	counter
	limit string
	caps  coord.Caps
	held  Places
}

// fits is whether one more email has room in all of some budgets, and one of a new writer in
// the half of each that they may use together: they never take the last of it from everybody
// else.
func (n *numbers) fits(isNew bool, budgets ...budget) (email.Room, error) {
	room := roomy
	for _, b := range budgets {
		t, err := n.tally(b.counter)
		if err != nil {
			return email.Room{}, err
		}
		if room = worst(room, n.l.fits(b.limit, t, b.held.All, b.caps)); !isNew {
			continue
		}
		if t, err = n.tally(counter{b.scope, b.name + ofNew}); err != nil {
			return email.Room{}, err
		}
		room = worst(room, n.l.fits(b.limit+ofNew, t, b.held.New, halves(b.caps)))
	}
	return room, nil
}

// toReceive is whether there is room for one more email in the budgets of those whose it is.
func (n *numbers) toReceive(whose []string, isNew bool) (email.Room, error) {
	budgets := make([]budget, len(whose))
	for i, agent := range whose {
		limit, caps := LimitReceived, n.l.Received
		if agent != "" {
			limit = LimitAgentReceived
			caps, _ = n.l.Agent(agent)
		}
		budgets[i] = budget{counter: counter{scopeOf(agent), CounterReceived}, limit: limit, caps: caps}
	}
	return n.fits(isNew, budgets...)
}

// toSend is whether the budgets have room for one more email from an agent, beside all the
// answers that a place is held for. So answers go before everything else. isNew is an answer
// to a new writer. Of an agent that has gone only the company's budget is asked.
func (n *numbers) toSend(agent string, isNew bool) (email.Room, error) {
	all, its, err := n.v.Held(agent)
	if err != nil {
		return email.Room{}, err
	}
	caps, _, err := n.sentCaps()
	if err != nil {
		return email.Room{}, err
	}
	budgets := []budget{{counter: counter{coord.OrgScope, CounterSent}, limit: LimitSent, caps: caps, held: all}}
	if agent != "" {
		_, own := n.l.Agent(agent)
		budgets = append(budgets, budget{counter: counter{scopeOf(agent), CounterSent}, limit: LimitAgentSent, caps: own, held: its})
	}
	return n.fits(isNew, budgets...)
}

// toStore is whether there is room for so many bytes more.
func (n *numbers) toStore(bytes int64, isNew bool) (email.Room, error) {
	total, err := n.total(counter{coord.OrgScope, CounterBytes})
	if err != nil {
		return email.Room{}, err
	}
	room := stores(LimitSpace, total+bytes, n.l.Space)
	if !isNew || room.May != email.MayYes {
		return room, nil
	}
	if total, err = n.total(counter{coord.OrgScope, CounterBytesNew}); err != nil {
		return email.Room{}, err
	}
	return stores(LimitSpaceNew, total+bytes, n.l.Space/2), nil
}

// stores is whether files of so many bytes together have room under ceiling.
func stores(limit string, bytes, ceiling int64) email.Room {
	if bytes > ceiling {
		return later(limit, time.Time{})
	}
	return roomy
}
