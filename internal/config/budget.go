package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// TokenBudget is the AUTHORED form of a token budget: a `token_budget:`
// mapping with a ceiling per calendar window it caps (`day`, `week`,
// `month`), on the company and on any agent seat.
//
// Each window reopens on its own (day at the company's local midnight, week
// on Monday, month on the 1st, all on the `timezone` clock, ADR-0018); a turn
// is admitted only while every capped window has room.
//
// An absent key is no ceiling and 0 is refused: 0 reads as "unlimited" to
// some and "nothing may be spent" to others, so a window is uncapped only by
// leaving its key out (the pointers tell the two apart). [TokenBudget.Ceilings]
// is what the engine reads; [org.TokenCeilings] carries it, pointer-free.
type TokenBudget struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty" js:"min=1" desc:"Most tokens one day may spend, local midnight to midnight on the company clock. Absent = no daily ceiling; 0 is refused."`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty" js:"min=1" desc:"Most tokens one ISO week (from Monday, on the company clock) may spend. Absent = no weekly ceiling; 0 is refused."`
	Month *int `yaml:"month,omitempty" json:"month,omitempty" js:"min=1" desc:"Most tokens one calendar month (on the company clock) may spend. Absent = no monthly ceiling; 0 is refused."`
}

// byPeriod is the authored ceilings in [period.Periods] order.
func (b TokenBudget) byPeriod() [len(period.Periods)]*int { return windowCeilings(b).byPeriod() }

// Ceilings is the budget as the engine reads it: each capped window's
// ceiling, keyed by period. A window the document leaves out is absent, and a
// budget that caps nothing is nil.
//
// It returns what was written, a refused value included: [Company.Validate]
// is what stands between a 0 and a running company, and a Ceilings that
// quietly dropped one would turn a refused document into an uncapped one
// wherever a caller built the org without validating.
func (b TokenBudget) Ceilings() org.TokenCeilings { return windowCeilings(b).ceilings() }

// UnmarshalYAML reads a token budget ([windowCeilings.readYAML]).
func (b *TokenBudget) UnmarshalYAML(node *yaml.Node) error {
	return (*windowCeilings)(b).readYAML(node, countsTokens)
}

// UnmarshalJSON reads a token budget ([windowCeilings.readJSON]).
func (b *TokenBudget) UnmarshalJSON(data []byte) error {
	return (*windowCeilings)(b).readJSON(data, countsTokens)
}

// A custom unmarshaler is matched structurally, so a signature that drifts by
// one character would stop being called with nothing saying so.
var (
	_ yaml.Unmarshaler = (*TokenBudget)(nil)
	_ json.Unmarshaler = (*TokenBudget)(nil)
)

// windowCeilings is a ceiling per calendar window, the one shape a budget is
// written in, whatever it counts. Each budget is a type of its own, as
// [TokenBudget] is, for its words in the schema; its words in a refusal are its
// [counts].
type windowCeilings struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty"`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty"`
	Month *int `yaml:"month,omitempty" json:"month,omitempty"`
}

// counts is what a budget counts, in the words of its refusals and its advice.
type counts struct {
	org.Counted
	// day and month are ceilings a refusal shows, for a line an author can paste.
	day, month int
	// refused is what a ceiling that is reached refuses.
	refused string
	// limit is one of its ceilings as a warning's Item names it ([limitItem]).
	limit string
}

// countsTokens is a token budget's words.
var countsTokens = counts{Counted: org.CountedTokens, day: 2_000_000, month: 40_000_000,
	refused: "a turn", limit: "limit"}

// shape is the refusal of a budget that is neither a mapping nor a number, in
// both encodings.
func (c counts) shape() string {
	return fmt.Sprintf("%[1]s must be a mapping of ceilings per calendar window "+
		"(`day`, `week` and `month`, each optional), e.g. `%[1]s: {day: %[2]d}`", c.Key, c.day)
}

// oneNumber is the refusal of `<key>: <number>`, in both encodings: the
// author's own number in the example when it could be a ceiling, so the line to
// write is one they can paste — a 0 or a negative was never a ceiling, and
// echoing it would suggest one.
func (c counts) oneNumber(value string) string {
	example := c.month
	if n, err := strconv.Atoi(value); err == nil && n >= 1 {
		example = n
	}
	return fmt.Sprintf("%[1]s is a ceiling per calendar window, not one number: one "+
		"number would be a ceiling for the life of the deployment, which no window is. "+
		"Write it under the window it should reset on, e.g. `%[1]s: {month: %[2]d}`. "+
		"`day`, `week` and `month` are each optional, and a window with no key has no "+
		"ceiling", c.Key, example)
}

// byPeriod is the authored ceilings in [period.Periods] order.
//
// AN ARRAY SIZED BY THE PERIOD LIST, so a fourth period added there stops
// this compiling until it has a key here, rather than becoming a window every
// company silently leaves uncapped because no document can name it.
func (w windowCeilings) byPeriod() [len(period.Periods)]*int {
	return [...]*int{w.Day, w.Week, w.Month}
}

// ceilings is each capped window's ceiling, or nil ([TokenBudget.Ceilings]).
func (w windowCeilings) ceilings() map[period.Period]int {
	var out map[period.Period]int
	for i, ceiling := range w.byPeriod() {
		if ceiling == nil {
			continue
		}
		if out == nil {
			out = map[period.Period]int{}
		}
		out[period.Periods[i]] = *ceiling
	}
	return out
}

// readYAML accepts the mapping, through the strict decoder, and refuses every
// other shape by what the author should write instead.
//
// It EXISTS FOR THE REFUSAL. The accepted shape is exactly the struct's, which
// is why the schema needs no hand-written fragment for it; what yaml's own
// decoder would say about `token_budget: 10000000` names a Go type, and the
// person reading it needs the line to write instead.
func (w *windowCeilings) readYAML(node *yaml.Node, of counts) error {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	switch {
	case node.Tag == "!!null":
		*w = windowCeilings{}
		return nil
	case node.Kind == yaml.MappingNode:
		var fields windowCeilings
		// Strictly: `token_budget: {dya: 5}` must not read as a budget
		// that caps nothing.
		if err := decodeKnown(node, &fields); err != nil {
			return err
		}
		*w = fields
		return nil
	case node.Kind == yaml.ScalarNode && node.ShortTag() == "!!int":
		return nodeFault(node, of.oneNumber(node.Value))
	default:
		return nodeFault(node, of.shape())
	}
}

// readJSON is [windowCeilings.readYAML] for the JSON door: a document reaches
// the engine through it as well — a `PUT /config` body, a stored revision — and
// encoding/json's own word on `"token_budget": 10000000` names a Go type rather
// than the line to write.
//
// LENIENT ABOUT A KEY IT DOES NOT KNOW, where the YAML reader is strict, for
// [DecodeCompany]'s reason: a stored revision is read by peers on other
// builds, and refusing a window a newer build added would make a mixed fleet
// an outage in the older direction. Strictness is the import's, which reads
// YAML. A 0 decodes, as it does from YAML, and [Company.Validate] refuses it
// at the key.
func (w *windowCeilings) readJSON(data []byte, of counts) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")):
		*w = windowCeilings{}
		return nil
	case trimmed[0] == '{':
		var fields windowCeilings
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			// NAMED AT THE KEY, and never at the decoding type: the
			// library's own word for `{"day": "many"}` names a struct
			// nobody wrote.
			var typed *json.UnmarshalTypeError
			if errors.As(err, &typed) && typed.Field != "" {
				return fmt.Errorf("%s.%s must be a whole number of %ss, got a JSON %s",
					of.Key, typed.Field, of.Unit, typed.Value)
			}
			return fmt.Errorf("%s: %w", of.Key, err)
		}
		*w = fields
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return errors.New(of.oneNumber(n.String()))
	}
	return errors.New(of.shape())
}

// validate refuses a ceiling below one token, at the key to remove.
//
// THE COMPANY'S OWN BLOCK ONLY, and through internal/org's one rule
// ([org.CeilingFaults]), which a seat's budget is held to as well — by
// [org.Role.Validate], which [Company.Validate] runs over every seat. A seat's
// block is not checked here too: it would report the same key twice, once in
// each package's words.
func (b TokenBudget) validate(path Path) error {
	return windowCeilings(b).validate(path, countsTokens)
}

// validate is [TokenBudget.validate] of a budget of anything.
func (w windowCeilings) validate(path Path, of counts) error {
	var p problems
	for _, f := range org.CeilingFaults(w.ceilings(), of.Counted) {
		p.add(at(path, string(f.Window)), ErrOutOfRange, "%s", f.Error())
	}
	return p.err()
}

// windowPairs is every pair of windows one scope can cap together, shorter
// first, with what bounds the longer window's spend in terms of the shorter.
//
// `most` is the largest number of shorter windows one longer window can
// overlap: a week is seven days, the longest month is 31, and a month
// overlaps at most six ISO weeks (a 30-day month that begins on a Sunday is a
// one-day week, four whole weeks and another one-day week). `inside`
// says whether every shorter window lies wholly inside one longer window — a
// day always does, and a week does not, because a week can straddle two
// months.
var windowPairs = []struct {
	short, long period.Period
	most        int
	spans       string
	inside      bool
}{
	{period.Day, period.Week, 7, "a week is 7 days", true},
	{period.Day, period.Month, 31, "the longest month is 31 days", true},
	{period.Week, period.Month, 6, "a month overlaps at most 6 ISO weeks", false},
}

// warnings is [windowCeilings.warnings] of a token budget.
func (b TokenBudget) warnings(path Path, whose string) []Warning {
	return windowCeilings(b).warnings(path, whose, countsTokens)
}

// warnings is every ceiling in this one budget that another ceiling in it
// makes unable to refuse anything, located at the key that does nothing; whose
// is the budget's holder as its Item names it ("company", or empty on a
// seat's, which the warning names apart).
//
// PAIRWISE, and each warning names the one pair it is about, because what an
// author does next is decided by that pair: lower the idle ceiling, or remove
// it. A ceiling made idle only by two others at once is not reported.
func (w windowCeilings) warnings(path Path, whose string, of counts) []Warning {
	ceilings := w.ceilings()
	var out []Warning
	for _, pair := range windowPairs {
		short, hasShort := ceilings[pair.short]
		long, hasLong := ceilings[pair.long]
		if !hasShort || !hasLong || short < 1 || long < 1 {
			// Refused, or not a pair: validate owns a ceiling below one.
			continue
		}
		var found Warning
		switch {
		case short >= long && pair.inside:
			found = idleInsideAdvice.raise(at(path, string(pair.short)), fmt.Sprintf(
				"%s.%s (%d) is at or above %s.%s (%d), so it "+
					"can never refuse %s: a %s lies inside one %s, whose "+
					"ceiling is reached first. Remove it, or lower it below %d to "+
					"hold one %s to a share of the %s",
				of.Key, pair.short, short, of.Key, pair.long, long, of.refused,
				pair.short, pair.long, long, pair.short, pair.long))
			found.Item = limitItem(whose, pair.short, of.limit)
		case short >= long:
			found = idleStraddleAdvice.raise(at(path, string(pair.short)), fmt.Sprintf(
				"%s.%s (%d) is at or above %s.%s (%d), so it "+
					"can refuse %s only in a %s that straddles two %ss: "+
					"inside one %s, the %s's ceiling is reached first. Lower it "+
					"below %d, or check the two are not swapped",
				of.Key, pair.short, short, of.Key, pair.long, long, of.refused,
				pair.short, pair.long, pair.long, pair.long, long))
			found.Item = limitItem(whose, pair.short, of.limit)
		// Divided rather than multiplied, so a ceiling near the int
		// range cannot overflow into a warning that is not true:
		// most × short <= long exactly when short <= long / most.
		case short <= long/pair.most:
			full := pair.most * short
			found = idleLongAdvice.raise(at(path, string(pair.long)), fmt.Sprintf(
				"%s.%s (%d) can never refuse %s: %s, and %d at "+
					"%s.%s (%d) is %d, which it does not exceed. Remove "+
					"it, or lower it below %d to hold a %s to less than %d full %ss",
				of.Key, pair.long, long, of.refused, pair.spans, pair.most, of.Key,
				pair.short, short, full, full, pair.long, pair.most, pair.short))
			found.Item = limitItem(whose, pair.long, of.limit)
		default:
			continue
		}
		out = append(out, found)
	}
	return out
}

// The words of [windowCeilings.warnings], one per way a ceiling of one budget
// leaves another idle.
var (
	idleInsideAdvice = says("Limits never reached before a longer one",
		"This limit is at or above a longer period's limit, which is reached first, so it never "+
			"holds anything back. Lower it or remove it.")
	idleStraddleAdvice = says("Weekly limits at or above the monthly one",
		"This weekly limit is at or above the monthly one, so it applies only in weeks that span "+
			"two months. Lower it or swap the two.")
	idleLongAdvice = says("Longer limits that are never reached",
		"This limit is at least what the shorter limit allows over its whole period, so it is "+
			"never reached. Lower it or remove it.")
)

// limitItem is a ceiling as a warning's Item names it: whose it is, where the
// warning does not name that apart, its window, and what it is a limit of ("company
// daily limit").
func limitItem(whose string, window period.Period, limit string) string {
	adjective := map[period.Period]string{period.Day: "daily", period.Week: "weekly",
		period.Month: "monthly"}[window]
	if whose == "" {
		return adjective + " " + limit
	}
	return whose + " " + adjective + " " + limit
}

// holds reports whether every window of period inner lies wholly inside one
// window of period outer: a window holds itself, and a day lies inside one
// week and one month. A week does not lie inside one month, because a week
// can straddle two.
func holds(outer, inner period.Period) bool {
	if outer == inner {
		return true
	}
	for _, pair := range windowPairs {
		if pair.short == inner && pair.long == outer {
			return pair.inside
		}
	}
	return false
}

// IdleCeiling is one seat ceiling the company's own budget makes unable to
// refuse the seat a turn: everything a seat spends is the company's spend too,
// so a company ceiling at or below the seat's, on a window that holds the
// seat's whole ([holds]), is always reached first.
type IdleCeiling struct {
	// Window is the seat's window, and Ceiling its ceiling there.
	Window  period.Period
	Ceiling int

	// Over is the company window that is reached first, and Limit its
	// ceiling: the smallest company ceiling that idles this one when several
	// do, because that is the one an author has to get under for the seat's
	// key to do anything.
	Over  period.Period
	Limit int
}

// IdleUnder is every ceiling in seat that this budget — the company's — leaves
// idle, in [period.Periods] order.
//
// ONE JUDGEMENT, read by [Company.Warnings] over the document's own two
// ceilings, so a write that leaves a seat's ceiling idle is told so in the
// answer that stored it. Kept as a method on the company's budget so the
// boundary cases the rule is about — an equal ceiling, a day under a month, a
// week that straddles two months — are decided in one place.
//
// A ceiling below one on either side is not judged: validation owns a ceiling
// that cannot be met, and a warning beside that refusal would be advice about
// a key that has to go anyway.
func (b TokenBudget) IdleUnder(seat org.TokenCeilings) []IdleCeiling {
	return idleUnder(b.Ceilings(), seat)
}

// idleUnder is [TokenBudget.IdleUnder] of two budgets of anything.
func idleUnder(company, seat map[period.Period]int) []IdleCeiling {
	var out []IdleCeiling
	for _, window := range period.Periods {
		ceiling, capped := seat[window]
		if !capped || ceiling < 1 {
			continue
		}
		var over period.Period
		limit := 0
		for _, outer := range period.Periods {
			o, held := company[outer]
			if !held || o < 1 || o > ceiling || !holds(outer, window) {
				continue
			}
			if limit == 0 || o < limit {
				over, limit = outer, o
			}
		}
		if limit == 0 {
			continue
		}
		out = append(out, IdleCeiling{Window: window, Ceiling: ceiling, Over: over, Limit: limit})
	}
	return out
}

// Sentence is what an author is told about an idle ceiling of the seat called
// handle: which company ceiling reaches first, and the two ways out.
func (i IdleCeiling) Sentence(handle string) string {
	return i.sentence(idleWords{key: fmt.Sprintf("seat %q's token_budget", handle),
		company: "token_budget", refused: "this seat a turn",
		counted: "everything a seat spends is the company's spend too", held: "this seat"})
}

// AssistantSentence is [IdleCeiling.Sentence] for the ceiling every person's
// assistant spend is held to (`assistant.token_budget`), which the company's
// reaches first for the same reason a seat's does.
func (i IdleCeiling) AssistantSentence() string {
	return i.sentence(idleWords{key: "assistant.token_budget", company: "token_budget",
		refused: "a person's question",
		counted: "everything Ask Crewlet spends is the company's spend too", held: "each person"})
}

// idleWords is what an idle ceiling's sentence says of the budget it is in.
type idleWords struct {
	// key is the budget as an author writes it, and company the key of the one
	// that is reached first, a token budget's where it is empty.
	key, company string
	// over is whose budget that is, the company where it is empty.
	over string
	// refused is what the ceiling would refuse, counted why the company's counts
	// it too, and held who a lower ceiling holds to a share.
	refused, counted, held string
	// lower is what to do about it, "Remove it, or lower it" where it is empty.
	lower string
}

// sentence is the one wording of an idle ceiling.
func (i IdleCeiling) sentence(w idleWords) string {
	over := cmp.Or(w.over, "the company") + "'s"
	reason := fmt.Sprintf("%s (%d)", over, i.Limit)
	if i.Over != i.Window {
		reason = fmt.Sprintf("%s %s.%s (%d), and a %s lies inside one %s", over,
			cmp.Or(w.company, countsTokens.Key), i.Over, i.Limit, i.Window, i.Over)
	}
	return fmt.Sprintf(
		"%s.%s (%d) is at or above %s, so it can never refuse %s: %s, so "+
			"%s ceiling is reached first. %s below %d "+
			"to hold %s to a share of %s",
		w.key, i.Window, i.Ceiling, reason, w.refused, w.counted, over,
		cmp.Or(w.lower, "Remove it, or lower it"), i.Limit, w.held, over)
}

// budgetWarnings is every ceiling in the company that can never refuse a
// turn: one another ceiling in the same budget always reaches first (see
// [TokenBudget.warnings]), or a seat's ceiling at or above a company ceiling
// on a window that holds the seat's whole ([holds]), since everything a seat
// spends is the company's spend too.
//
// Warnings, not refusals: an idle ceiling runs as written but misleads (a
// seat shown 5M a day beside a company capped at 2M).
//
// The assistant's `assistant.token_budget` is judged the same two ways, as
// the Budgets screen judges it before save. Agent seats only: a human seat
// with a budget is refused as a conflict already.
func (c *Company) budgetWarnings() []Warning {
	out := c.TokenBudget.warnings(field("token_budget"), "company")
	assistant := at(field("assistant"), "token_budget")
	out = append(out, c.Assistant.TokenBudget.warnings(assistant, "Ask Crewlet")...)
	for _, idle := range c.TokenBudget.IdleUnder(c.Assistant.TokenBudget.Ceilings()) {
		w := assistantUnderCompanyAdvice.raise(at(assistant, string(idle.Window)), idle.AssistantSentence())
		w.Item = limitItem("", idle.Window, countsTokens.limit)
		out = append(out, w)
	}
	for role, path := range c.EachRole() {
		seat := role.Seat()
		if !seat.IsAgent() {
			continue
		}
		here := at(path, "token_budget")
		own := role.TokenBudget.warnings(here, "")
		for _, idle := range c.TokenBudget.IdleUnder(role.TokenBudget.Ceilings()) {
			w := seatUnderCompanyAdvice.raise(at(here, string(idle.Window)), idle.Sentence(seat.Handle()))
			w.Item = limitItem("", idle.Window, countsTokens.limit)
			own = append(own, w)
		}
		for i := range own {
			own[i].Seat = seat.Handle()
		}
		out = append(out, own...)
	}
	return out
}

// The words of a ceiling the company's own leaves idle ([TokenBudget.IdleUnder]):
// an agent's, and the one every person's Ask Crewlet spend is held to.
var (
	seatUnderCompanyAdvice = says("Agent limits at or above the company's",
		"The company's limit is always reached first, so this agent's limit never stops its "+
			"spending. Lower it below the company's or remove it.")
	assistantUnderCompanyAdvice = says("Ask Crewlet limits at or above the company's",
		"The company's limit is always reached first, so this Ask Crewlet limit never stops a "+
			"question. Lower it below the company's or remove it.")
)

// validateExecutorFloor refuses a token ceiling below the room an executor
// launch needs (turn_engine.executor_min_budget_tokens), on a seat's own
// `token_budget`, on each team's and on the company's.
//
// RUNNABLE, because such a seat never runs: a launch is refused while a
// window has less than the floor left, so it parks as starved at its first
// token, with nothing at run time saying why. The refusal is AT THE CEILING
// and names both remedies (raise it, or lower the floor, knowing one below a
// request admits runs that cannot finish round one). The company's is refused
// once, naming the first executor seat and the rest, and not with none; below
// one token is [TokenBudget.validate]'s. internal/engine's launchFloor holds a
// launch whose brief exceeds the room left, and none under a refused ceiling.
func (c *Company) validateExecutorFloor() error {
	floor := c.TurnEngine.ExecutorFloor()
	if floor <= 0 {
		return nil
	}
	var p problems
	first, seats := "", 0
	for seat := range c.executorSeats() {
		handle := seat.role.Seat().Handle()
		if seats == 0 {
			first = handle
		}
		seats++
		here := at(seat.path, "token_budget")
		ceilings := seat.role.TokenBudget.Ceilings()
		for _, window := range period.Periods {
			ceiling, capped := ceilings[window]
			if !capped || ceiling < 1 || ceiling >= floor {
				continue
			}
			p.add(at(here, string(window)), ErrConflict,
				"seat %q's token_budget.%s (%d) is below turn_engine.executor_min_budget_tokens "+
					"(%d), the room an executor launch needs: every launch is refused while a "+
					"window has less than that left, and this one never has more, so the seat "+
					"parks as starved before its first run and never launches one. Raise this "+
					"ceiling to at least %d, or lower turn_engine.executor_min_budget_tokens to "+
					"at most %d (0 turns the floor off for a launch whose session context is unknown)",
				handle, window, ceiling, floor, floor, ceiling)
		}
	}
	if seats == 0 {
		return p.err()
	}
	who := fmt.Sprintf("seat %q", first)
	switch {
	case seats == 2:
		who += " and 1 more seat"
	case seats > 2:
		who += fmt.Sprintf(" and %d more seats", seats-1)
	}
	company := c.TokenBudget.Ceilings()
	for _, window := range period.Periods {
		ceiling, capped := company[window]
		if !capped || ceiling < 1 || ceiling >= floor {
			continue
		}
		p.add(at(field("token_budget"), string(window)), ErrConflict,
			"token_budget.%s (%d) is below turn_engine.executor_min_budget_tokens (%d), the "+
				"room an executor launch needs: every seat that runs an executor is judged by "+
				"the company's ceilings too, and a launch is refused while a window has less "+
				"than the floor left, which this one always has, so %s would park as starved "+
				"before a first run and never launch one. Raise this ceiling to at least %d, "+
				"or lower turn_engine.executor_min_budget_tokens to at most %d (0 turns the "+
				"floor off for a launch whose session context is unknown)",
			window, ceiling, floor, who, floor, ceiling)
	}
	// EVERY TEAM'S, whoever is in it: a team pays for what its people ask of
	// any team's agent. An amount for each person is held to the floor as one
	// person's, since a team counts at least one.
	for _, team := range c.teamCeilings() {
		ceilings := team.budget.ceilings()
		for _, window := range period.Periods {
			ceiling, capped := ceilings[window]
			if !capped || ceiling < 1 || ceiling >= floor {
				continue
			}
			p.add(at(team.path, string(window)), ErrConflict,
				"%s: %s.%s (%d) is below turn_engine.executor_min_budget_tokens (%d), the room an "+
					"executor launch needs: a launch is refused while a window has less than the "+
					"floor left, which this one always has, so no agent would ever start work "+
					"this budget pays for. Raise this ceiling to at least %d, or lower "+
					"turn_engine.executor_min_budget_tokens to at most %d (0 turns the floor off "+
					"for a launch whose session context is unknown)",
				team.whose, team.of.Key, window, ceiling, floor, floor, ceiling)
		}
	}
	return p.err()
}
