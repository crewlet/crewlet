package book

import (
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/period"
)

// The counters. Each is counted for the whole company, and those of a budget for the agent
// whose email it is as well.
const (
	// CounterReceived is the emails that a model was asked about or that were taken, each
	// once however often it is brought, and CounterReceivedNew those of new writers.
	CounterReceived    = "received"
	CounterReceivedNew = "received_new"
	// CounterSent is the emails that went out, each once however often it is tried.
	CounterSent = "sent"
	// CounterFirst is the emails to outsiders who had not written first.
	CounterFirst = "first"
	// CounterLines is the rows of what no model read.
	CounterLines = "lines"
	// CounterBytes is what the files of all emails take now, and CounterBytesNew those of
	// new writers.
	CounterBytes    = "bytes"
	CounterBytesNew = "bytes_new"
	// CounterDays is on how many days the sending domain has sent, with the last of them.
	CounterDays = "days"
)

// The limits, as [email.Room] names them.
const (
	LimitReceived      = "received"
	LimitAgentReceived = "agent_received"
	// LimitNew and LimitAgentNew are the half of either that new writers may use.
	LimitNew       = "received_new"
	LimitAgentNew  = "agent_received_new"
	LimitSent      = "sent"
	LimitAgentSent = "agent_sent"
	LimitWriter    = "writer_day"
	LimitDomain    = "domain_day"
	LimitThread    = "thread_day"
	LimitFirst     = "first_day"
	// LimitUnanswered is a first email to somebody who has not answered the last one.
	LimitUnanswered = "first_unanswered"
	// LimitShutOut is a writer whose emails the check stopped too often.
	LimitShutOut = "shut_out"
	LimitSpace   = "space"
	// LimitSpaceNew is the half of the space that new writers may use.
	LimitSpaceNew = "space_new"
	// LimitWord is no room at all: the check gave no word.
	LimitWord = "no_word"
)

func agentScope(handle string) string  { return "agent:" + handle }
func domainScope(domain string) string { return "domain:" + domain }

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

// add counts one email in the windows that are open now.
func (n *numbers) add(c counter) error {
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

// sent counts an email that goes out, and the day for the domain it goes out from.
func (n *numbers) sent(agent string) error {
	if err := n.add(counter{coord.OrgScope, CounterSent}); err != nil {
		return err
	}
	if agent != "" { // or it has gone, and nobody counts for it any more
		if err := n.add(counter{agentScope(agent), CounterSent}); err != nil {
			return err
		}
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

// sentCaps is the ceilings of what the whole company may send, those of a young domain
// among them.
func (n *numbers) sentCaps() (coord.Caps, error) {
	days, today, err := n.days()
	if err != nil {
		return nil, err
	}
	if today { // which is none on which it had sent when it began: the ceiling must not rise at noon
		days--
	}
	slow, over := slowly(days)
	if over {
		return n.l.Sent, nil
	}
	caps := maps.Clone(n.l.Sent)
	if caps == nil {
		caps = coord.Caps{}
	}
	if own, capped := caps[period.Day]; !capped || slow < own {
		caps[period.Day] = slow
	}
	return caps, nil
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

// budget is whether one more email fits under caps, beside what t counted and the places
// that are held for answers still to come.
func (l Limits) budget(limit string, t coord.Tally, held int, caps coord.Caps) email.Room {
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

// toReceive is whether the budgets have room for one more email to an agent. New writers
// may use half of each, so that they never take the last of it from everybody else.
func (n *numbers) toReceive(agent string, isNew bool) (email.Room, error) {
	own, _ := n.l.Agent(agent)
	limits := []struct {
		limit string
		counter
		caps coord.Caps
	}{
		{LimitReceived, counter{coord.OrgScope, CounterReceived}, n.l.Received},
		{LimitAgentReceived, counter{agentScope(agent), CounterReceived}, own},
	}
	if isNew {
		limits = append(limits, limits[0], limits[1])
		for i, limit := range []string{LimitNew, LimitAgentNew} {
			half := &limits[2+i]
			half.limit, half.name, half.caps = limit, CounterReceivedNew, halves(half.caps)
		}
	}
	rooms := make([]email.Room, len(limits))
	for i, l := range limits {
		t, err := n.tally(l.counter)
		if err != nil {
			return email.Room{}, err
		}
		rooms[i] = n.l.budget(l.limit, t, 0, l.caps)
	}
	return worst(rooms...), nil
}

// received counts one email to an agent.
func (n *numbers) received(agent string, isNew bool) error {
	names := []string{CounterReceived}
	if isNew {
		names = append(names, CounterReceivedNew)
	}
	for _, name := range names {
		for _, scope := range []string{coord.OrgScope, agentScope(agent)} {
			if err := n.add(counter{scope, name}); err != nil {
				return err
			}
		}
	}
	return nil
}

// toSend is whether the budgets have room for one more email from an agent, beside all the
// answers that a place is held for. So answers go before everything else. Of an agent that
// has gone only the company's budget is asked.
func (n *numbers) toSend(agent string) (email.Room, error) {
	company, its, err := n.v.Held(agent)
	if err != nil {
		return email.Room{}, err
	}
	all, err := n.tally(counter{coord.OrgScope, CounterSent})
	if err != nil {
		return email.Room{}, err
	}
	caps, err := n.sentCaps()
	if err != nil {
		return email.Room{}, err
	}
	room := n.l.budget(LimitSent, all, company, caps)
	if agent == "" {
		return room, nil
	}
	own, err := n.tally(counter{agentScope(agent), CounterSent})
	if err != nil {
		return email.Room{}, err
	}
	_, ownCaps := n.l.Agent(agent)
	return worst(room, n.l.budget(LimitAgentSent, own, its, ownCaps)), nil
}

// toStore is whether there is room for so many bytes more.
func (n *numbers) toStore(bytes int64, isNew bool) (email.Room, error) {
	total, err := n.total(counter{coord.OrgScope, CounterBytes})
	if err != nil {
		return email.Room{}, err
	}
	if total+bytes > n.l.Space {
		return later(LimitSpace, time.Time{}), nil
	}
	if !isNew {
		return roomy, nil
	}
	if total, err = n.total(counter{coord.OrgScope, CounterBytesNew}); err != nil {
		return email.Room{}, err
	}
	if total+bytes > n.l.Space/2 {
		return later(LimitSpaceNew, time.Time{}), nil
	}
	return roomy, nil
}
