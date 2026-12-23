package advisor

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/config"
)

// WHAT THE MODEL FOUND REACHES THE PAGE (ADR-0166). A finding the model
// proposes stands on its numbers: each is checked against what it read, and a
// number not there drops it. Its words and its fix are another matter. A fix
// the engine cannot build leaves the finding listed with no fix, and a plain
// line saying what a person would do. Words the wording rule refuses are
// mended: the deep run is told the rule's reason in the same run and rewrites
// them (a bounded number of times), and what still breaks the rule is said by
// the engine from the finding's own facts. Each finding listed after a repair
// is counted by the repair, as each one dropped is by why.

// Repair is how a submitted finding was mended to be listed.
type Repair string

// The repairs.
const (
	// RepairNoFix is a finding listed without the fix the model asked for,
	// which the engine could not build: a plain line says what to do.
	RepairNoFix Repair = "fix_not_built"
	// RepairReworded is a finding the model rewrote in the same run, told
	// why the wording rule refused its words.
	RepairReworded Repair = "reworded"
	// RepairEngineWords is a finding whose words the rule still refused,
	// said by the engine from its own facts.
	RepairEngineWords Repair = "worded_by_engine"
	// RepairSubject is a finding about a seat the chart does not hold, said
	// about the company.
	RepairSubject Repair = "subject_widened"
)

// Repairs is every repair, as a run's record counts them.
func Repairs() []Repair {
	return []Repair{RepairNoFix, RepairReworded, RepairEngineWords, RepairSubject}
}

// Wording is the rule the words of a run of the model's are held to: one plain line within
// its bound, that leads nowhere. The run read what anybody wrote and its words are read as the
// Advisor's own, so it names an address or a telephone number no more than a look may
// ([Shown.Check]), but for those the engine's own words say.
type Wording struct{ shown *Shown }

// Wording is the rule over g, whose company's settings and rules' findings may be named, and
// the numbers cited said.
func (g Grounding) Wording(cited ...int64) Wording {
	var said []string
	for _, f := range g.Rules {
		said = append(said, string(f.Class), f.Title, f.Headline, f.Why, f.Item, f.Subject.Name)
	}
	w := wordingOver(g.Company, said...)
	for _, n := range cited {
		w.shown.number(float64(n), true)
	}
	return w
}

// wordingOver is the rule where the settings of c, and what the engine's own words in said
// name, may be named.
func wordingOver(c *config.Company, said ...string) Wording {
	shown := NewShown(c, nil, nil)
	for _, each := range said {
		shown.Engine(each)
	}
	return Wording{shown}
}

// leadsTo is the first address or telephone number s names, "" where it names none: a number
// too long for a count, which nothing of the engine's own says, is one.
func (w Wording) leadsTo(s string) string {
	read := asRead(s)
	return cmp.Or(w.shown.address(read), w.shown.telephone(read), w.shown.long(read))
}

// Problem is why s breaks the rule for a line of at most limit characters, "" where it does
// not.
func (w Wording) Problem(s string, limit int) string {
	switch {
	case utf8.RuneCountInString(s) > limit:
		return fmt.Sprintf("is longer than %d characters", limit)
	case strings.Contains(s, "://"):
		return "holds a link"
	case strings.ContainsAny(s, "<>`[]"):
		return "holds markup (<, >, `, [ or ])"
	case strings.ContainsFunc(s, breaksLine):
		return "holds a line break or a control character"
	}
	if at := w.leadsTo(s); at != "" {
		return fmt.Sprintf("names %s, which reads as an address or a telephone number: say what it is instead", at)
	}
	return ""
}

// breaksLine reports whether r ends a line, or is a control character.
func breaksLine(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }

// Precheck is every way sub breaks the wording rule, each in words a model
// rewrites it by ("title is longer than 120 characters"): what the deep run is
// told before its findings are taken, so it mends them itself.
func Precheck(sub Submitted, g Grounding) []string {
	var out []string
	values := make([]int64, 0, len(sub.Facts))
	for _, c := range sub.Facts {
		values = append(values, c.Value)
	}
	rule := g.Wording(values...)
	for _, w := range []struct {
		field, text string
		limit       int
	}{{"headline", sub.Headline, MaxAnalystTitle}, {"title", sub.Title, MaxAnalystTitle},
		{"why", sub.Why, MaxAnalystWhy}, {"item", sub.Item, MaxAnalystTitle}} {
		if p := rule.Problem(w.text, w.limit); p != "" {
			out = append(out, w.field+" "+p)
		}
	}
	if strings.TrimSpace(sub.Title) == "" {
		out = append(out, "title is empty")
	}
	if sub.Severity != SeverityCosts && sub.Severity != SeverityNote {
		out = append(out, "severity is costs or note")
	}
	for _, c := range sub.Facts {
		switch {
		case strings.TrimSpace(c.Label) == "":
			out = append(out, fmt.Sprintf("the fact %s has no label", c.Key))
		case rule.Problem(c.Label, MaxAnalystFactLabel) != "":
			out = append(out, fmt.Sprintf("the fact %s's label %s", c.Key, rule.Problem(c.Label, MaxAnalystFactLabel)))
		}
		if (g.Units && c.Unit == "") || (c.Unit != "" && !c.Unit.Valid()) {
			out = append(out, fmt.Sprintf("the fact %s says no unit of %s", c.Key, unitsSaid()))
		}
	}
	if g.Headlines && sub.Headline != "" {
		if n, ok := headlineStray(sub.Headline, values); ok {
			out = append(out, fmt.Sprintf("headline says %s, which no fact cites", n))
		}
	}
	return out
}

// unitsSaid is every unit, as a model is told them.
func unitsSaid() string {
	words := make([]string, 0, len(Units()))
	for _, u := range Units() {
		words = append(words, string(u))
	}
	return strings.Join(words, ", ")
}

// Said is s as the rule keeps it: control characters as spaces, no markup, nothing
// that leads somewhere, and at most limit characters, cut at a word with an
// ellipsis; "" where nothing of it is left. Whatever s holds, the rule finds no
// more in what it answers.
func (w Wording) Said(s string, limit int) string {
	mapped := strings.Map(func(r rune) rune {
		switch {
		case breaksLine(r):
			return ' '
		case strings.ContainsRune("<>`[]", r):
			return -1
		}
		return r
	}, s)
	if runes := []rune(mapped); len(runes) > maxMended*limit {
		mapped = string(runes[:maxMended*limit])
	}
	kept := slices.DeleteFunc(strings.Fields(mapped), func(word string) bool { return w.leadsTo(word) != "" })
	out := strings.Join(kept, " ")
	// SEVERAL WORDS LEAD SOMEWHERE TOGETHER (a telephone number, evil (dot) example), so all are
	// asked at once, and a space is left where they stood, or what is around them would join.
	for rounds := 0; ; rounds++ {
		at := w.leadsTo(out)
		if at == "" {
			break
		}
		if rounds == maxMended*limit {
			return ""
		}
		out = strings.Join(strings.Fields(strings.Replace(asRead(out), at, " ", 1)), " ")
	}
	runes := []rune(out)
	if len(runes) <= limit {
		return out
	}
	out = string(runes[:limit-1])
	if at := strings.LastIndex(out, " "); at > limit/2 {
		out = strings.TrimRight(out[:at], " ,;:")
	}
	// A NAME CUT SHORT MAY BE A HOST'S (evil.example of evil.example.txt), so it goes whole.
	for w.leadsTo(out) != "" {
		out = strings.TrimRight(out[:max(strings.LastIndex(out, " "), 0)], " ,;:")
	}
	if out == "" {
		return ""
	}
	return out + "…"
}

// maxMended is how many times over its bound a text is mended before it is cut: what stands
// behind that would hardly be kept, and a run may submit as much as it likes.
const maxMended = 4

// unitOf is the unit a fact counts, read off its path and label where the
// model said none: tokens, turns, hours, minutes, items, a share, or a count.
func unitOf(c CitedFact) Unit {
	words := strings.ToLower(c.From + " " + c.Label + " " + c.Key)
	for _, u := range []struct {
		unit  Unit
		words []string
	}{{UnitTokens, []string{"token"}}, {UnitTurns, []string{"turn"}}, {UnitMinutes, []string{"minute"}},
		{UnitHours, []string{"hour"}}, {UnitPercent, []string{"percent", "share", "%"}},
		{UnitBytes, []string{"bytes", "memory"}}, {UnitItems, []string{"item", "task"}}} {
		if slices.ContainsFunc(u.words, func(w string) bool { return strings.Contains(words, w) }) {
			return u.unit
		}
	}
	return UnitCount
}

// labelOf is a fact's key as words, for a fact the model gave no label.
func labelOf(key string) string {
	s := strings.TrimSpace(strings.NewReplacer("_", " ", "-", " ", ".", " ").Replace(key))
	if s == "" {
		return "Number"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// headlineFrom is a headline the engine says from facts: its first fact's
// label and number, which the facts cite.
func (w Wording) headlineFrom(facts []Fact) string {
	if len(facts) == 0 {
		return ""
	}
	f := facts[0]
	n := groupedInt(f.Value)
	if f.Counts() == UnitTokens {
		n = tokensSaid(f.Value)
	}
	return w.Said(fmt.Sprintf("%s: %s.", f.Said(), n), MaxAnalystTitle)
}

// fixWords is the plain line a finding says where the engine could not build
// the fix its model asked for: what a person would do instead. A seat the chart
// does not hold is not named, since what the model called it is no name.
func (w Wording) fixWords(c *config.Company, f SubmittedFix) string {
	seat := "the seat"
	if role, _ := roleOf(c, f.Seat); role != nil && role.Name != "" {
		seat = role.Name
	}
	switch f.Builder {
	case BuildRoundCap:
		return fmt.Sprintf("No change could be built: check %s's round cap (sandbox.max_turns) on its page.", seat)
	case BuildTokenBudget:
		return fmt.Sprintf("No change could be built: check %s's token budget on its page.", seat)
	case BuildOpenItem:
		if f.Target != "" {
			return fmt.Sprintf("Open %s and decide what it needs.", cmp.Or(w.Said(f.Target, 40), "the item"))
		}
	case BuildOpenSeat:
		if f.Target != "" {
			return fmt.Sprintf("Open %s's page and decide what it needs.", cmp.Or(w.Said(f.Target, 40), "the seat"))
		}
	}
	return "Nothing to send: read its numbers and the records it names, and decide what to change."
}

// HeadlineGrounded reports whether every number headline says is one of
// values, a day of a month aside.
func HeadlineGrounded(headline string, values []int64) bool {
	_, stray := headlineStray(headline, values)
	return !stray
}

// headlineStray is the first number headline says that values do not hold,
// as written, and whether there is one.
func headlineStray(headline string, values []int64) (string, bool) {
	headline = asRead(headline)
	for _, m := range headlineNumber().FindAllStringSubmatchIndex(headline, -1) {
		said := headline[m[2]:m[3]]
		n, err := strconv.ParseInt(strings.ReplaceAll(said, ",", ""), 10, 64)
		if err != nil {
			return said, true
		}
		if rest := strings.TrimSpace(headline[m[1]:]); n >= 1 && n <= 31 && monthAhead(rest) {
			continue
		}
		if !slices.Contains(values, n) {
			return said, true
		}
	}
	return "", false
}

// headlineNumber is a number as a headline says it, thousands grouped or not.
// Compiled at first use, not at init: Gitlet's push hook is this binary.
var headlineNumber = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b(\d[\d,]*)\b`)
})

// monthAhead reports whether s starts with a month's name or its first three letters.
func monthAhead(s string) bool {
	for _, m := range []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"} {
		if strings.HasPrefix(s, m) {
			return true
		}
	}
	return false
}
