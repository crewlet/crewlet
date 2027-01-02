package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// WHAT A TEAM MAY USE. An administrator writes the defaults and the teams at the
// top of the chart that differ ([Limits]); whoever leads a team shares that out
// on the teams below it ([Unit.TokenBudget]) and its agents.
//
// EACH NUMBER HAS ONE PLACE ([Company.validateTeamLimits]), or two people would
// each be shown a limit the other one overrules. NOBODY RAISES THEIR OWN TEAM: a
// changed key on a team reaches the team ABOVE it ([limiting]), and `limits` is
// a setting. The engine reads [org.Organization.LimitsOn].

// Limits is what teams may use, as an administrator writes it.
type Limits struct {
	Teams    TeamsLimit    `yaml:"teams,omitempty" json:"teams,omitzero" desc:"The limit of every team at the top of the org chart that differ does not name."`
	OwnTeams OwnTeamsLimit `yaml:"own_teams,omitempty" json:"own_teams,omitzero" desc:"The limit of every team that is a person's own."`

	// Differ is keyed by the unit's KEY ([Unit.IdentityKey]), as every
	// reference to a unit is.
	Differ map[string]TeamLimit `yaml:"differ,omitempty" json:"differ,omitempty" desc:"The teams at the top of the org chart whose limit is another one, keyed by the team's id. A key written here replaces that key of teams whole."`
}

// IsZero reports limits that say nothing, an emptied `differ` included, so a
// document that clears its last exception stores no empty block.
func (l Limits) IsZero() bool {
	return l.Teams == (TeamsLimit{}) && l.OwnTeams == (OwnTeamsLimit{}) && len(l.Differ) == 0
}

// TeamsLimit is the default for a team at the top of the chart: an amount for
// the team, or one for each person in it, never both, since a reader of two
// amounts cannot say which one holds.
type TeamsLimit struct {
	TokenBudget          TokenBudget          `yaml:"token_budget,omitempty" json:"token_budget,omitzero" desc:"Token ceilings for each team as a whole, per calendar window on the company clock: day, week and month, each optional. Absent = no ceiling. Not together with token_budget_per_person."`
	TokenBudgetPerPerson TokenBudgetPerPerson `yaml:"token_budget_per_person,omitempty" json:"token_budget_per_person,omitzero" desc:"Token ceilings for each person in the team and in the teams below it, per calendar window on the company clock: day, week and month, each optional. A team's ceiling is this amount times its people, at least one. Absent = no ceiling. Not together with token_budget."`
}

// OwnTeamsLimit is the limit of each team that is a person's own.
type OwnTeamsLimit struct {
	TokenBudget TokenBudget `yaml:"token_budget,omitempty" json:"token_budget,omitzero" desc:"Token ceilings for each person's own team, per calendar window on the company clock: day, week and month, each optional. What it uses counts for the team its person is in as well. Absent = no ceiling."`
}

// TeamLimit is one team's own limit, in place of the default's.
//
// A POINTER, because a key left out keeps the default and one that is there
// replaces it whole.
type TeamLimit struct {
	TokenBudget *TeamTokenBudget `yaml:"token_budget,omitempty" json:"token_budget,omitempty" desc:"This team's token ceilings in place of the default's, whole: per calendar window on the company clock, day, week and month, each optional; or none, for no ceiling. Absent = the default holds."`
}

// NoLimit is the word that lifts a default for one team.
const NoLimit = "none"

// TeamTokenBudget is a token budget in place of a default: its ceilings, or
// the word [NoLimit], which lifts the default.
//
// THE WORD, never an empty mapping, which reads as "nothing written yet" and
// would lift a limit without saying so ([Company.validateTeamLimits] refuses
// one).
type TeamTokenBudget struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty" js:"min=1" desc:"Most tokens one day may spend, local midnight to midnight on the company clock. Absent = no daily ceiling; 0 is refused."`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty" js:"min=1" desc:"Most tokens one ISO week (from Monday, on the company clock) may spend. Absent = no weekly ceiling; 0 is refused."`
	Month *int `yaml:"month,omitempty" json:"month,omitempty" js:"min=1" desc:"Most tokens one calendar month (on the company clock) may spend. Absent = no monthly ceiling; 0 is refused."`

	// None is the word written in place of the ceilings.
	None bool `yaml:"-" json:"-"`
}

// Budget is the ceilings written, none where the word is.
func (b TeamTokenBudget) Budget() TokenBudget {
	return TokenBudget{Day: b.Day, Week: b.Week, Month: b.Month}
}

// UnmarshalYAML reads the word, or a token budget ([windowCeilings.readYAML]).
func (b *TeamTokenBudget) UnmarshalYAML(node *yaml.Node) error {
	written := node
	for written.Kind == yaml.AliasNode && written.Alias != nil {
		written = written.Alias
	}
	if written.Kind == yaml.ScalarNode && written.ShortTag() == "!!str" {
		if written.Value != NoLimit {
			return nodeFault(written, teamBudgetWord(written.Value))
		}
		*b = TeamTokenBudget{None: true}
		return nil
	}
	var read windowCeilings
	if err := read.readYAML(node, countsTokens); err != nil {
		return err
	}
	*b = TeamTokenBudget{Day: read.Day, Week: read.Week, Month: read.Month}
	return nil
}

// UnmarshalJSON reads the word, or a token budget ([windowCeilings.readJSON]).
func (b *TeamTokenBudget) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '"' {
		var word string
		if err := json.Unmarshal(trimmed, &word); err != nil {
			return fmt.Errorf("token_budget: %w", err)
		}
		if word != NoLimit {
			return fmt.Errorf("%s", teamBudgetWord(word))
		}
		*b = TeamTokenBudget{None: true}
		return nil
	}
	var read windowCeilings
	if err := read.readJSON(data, countsTokens); err != nil {
		return err
	}
	*b = TeamTokenBudget{Day: read.Day, Week: read.Week, Month: read.Month}
	return nil
}

// teamBudgetWord is the refusal of a word that is not [NoLimit].
func teamBudgetWord(word string) string {
	return fmt.Sprintf("%q is not a token budget: write `token_budget: %s` for no limit, or a "+
		"ceiling per calendar window, e.g. `token_budget: {month: %d}`", word, NoLimit, countsTokens.month)
}

// MarshalYAML writes the word, or the ceilings.
func (b TeamTokenBudget) MarshalYAML() (any, error) { return b.written(), nil }

// MarshalJSON writes the word, or the ceilings.
func (b TeamTokenBudget) MarshalJSON() ([]byte, error) { return json.Marshal(b.written()) }

// written is b as a document holds it.
func (b TeamTokenBudget) written() any {
	if b.None {
		return NoLimit
	}
	return windowCeilings{Day: b.Day, Week: b.Week, Month: b.Month}
}

// TokenBudgetPerPerson is a [TokenBudget] of one person's share of a team: a
// type of its own for the key its refusals name.
type TokenBudgetPerPerson struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty" js:"min=1" desc:"Most tokens one day may spend for each person, local midnight to midnight on the company clock. Absent = no daily ceiling; 0 is refused."`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty" js:"min=1" desc:"Most tokens one ISO week (from Monday, on the company clock) may spend for each person. Absent = no weekly ceiling; 0 is refused."`
	Month *int `yaml:"month,omitempty" json:"month,omitempty" js:"min=1" desc:"Most tokens one calendar month (on the company clock) may spend for each person. Absent = no monthly ceiling; 0 is refused."`
}

// countsPersonTokens is a token budget's words where it is one person's share.
var countsPersonTokens = counts{
	Counted: org.Counted{Unit: "token", Key: "token_budget_per_person"},
	day:     200_000, month: 4_000_000, refused: "a turn", limit: "limit",
}

// Ceilings is the budget as the engine reads it ([TokenBudget.Ceilings]).
func (b TokenBudgetPerPerson) Ceilings() org.TokenCeilings { return windowCeilings(b).ceilings() }

// UnmarshalYAML reads the budget ([windowCeilings.readYAML]).
func (b *TokenBudgetPerPerson) UnmarshalYAML(node *yaml.Node) error {
	return (*windowCeilings)(b).readYAML(node, countsPersonTokens)
}

// UnmarshalJSON reads the budget ([windowCeilings.readJSON]).
func (b *TokenBudgetPerPerson) UnmarshalJSON(data []byte) error {
	return (*windowCeilings)(b).readJSON(data, countsPersonTokens)
}

// A custom unmarshaler is matched structurally, so a signature that drifts by
// one character would stop being called with nothing saying so.
var (
	_ yaml.Unmarshaler = (*TeamTokenBudget)(nil)
	_ json.Unmarshaler = (*TeamTokenBudget)(nil)
	_ yaml.Marshaler   = TeamTokenBudget{}
	_ json.Marshaler   = TeamTokenBudget{}
	_ yaml.Unmarshaler = (*TokenBudgetPerPerson)(nil)
	_ json.Unmarshaler = (*TokenBudgetPerPerson)(nil)
)

// limits is the block as the engine reads it.
func (l Limits) limits() org.Limits {
	out := org.Limits{
		Teams:          l.Teams.TokenBudget.Ceilings(),
		TeamsPerPerson: l.Teams.TokenBudgetPerPerson.Ceilings(),
		OwnTeams:       l.OwnTeams.TokenBudget.Ceilings(),
	}
	for key, team := range l.Differ {
		if team.TokenBudget == nil {
			continue
		}
		if out.Differ == nil {
			out.Differ = map[string]org.TokenCeilings{}
		}
		out.Differ[key] = team.TokenBudget.Budget().Ceilings()
	}
	return out
}

// teamCeiling is one budget of a team's as the document holds it: where, what
// it caps, its words, and whose it is as a sentence names it.
//
// id is the budget wherever it is written: a unit's by its key, since a unit
// that moves takes another path with it.
type teamCeiling struct {
	id     string
	path   Path
	budget windowCeilings
	of     counts
	whose  string
}

// teamCeilings is every token budget of a team in the document: the defaults,
// the teams that differ in key order, then the teams inside others. One list for
// every rule about them, so no rule reads one place and forgets another.
func (c *Company) teamCeilings() []teamCeiling {
	block := field("limits")
	out := []teamCeiling{
		{id: "teams", path: at(block, "teams.token_budget"), budget: windowCeilings(c.Limits.Teams.TokenBudget),
			of: countsTokens, whose: "the default for every team"},
		{id: "teams per person", path: at(block, "teams.token_budget_per_person"),
			budget: windowCeilings(c.Limits.Teams.TokenBudgetPerPerson),
			of:     countsPersonTokens, whose: "the default for each person of a team"},
		{id: "own teams", path: at(block, "own_teams.token_budget"), budget: windowCeilings(c.Limits.OwnTeams.TokenBudget),
			of: countsTokens, whose: "the limit of every person's own team"},
	}
	for _, key := range slices.Sorted(maps.Keys(c.Limits.Differ)) {
		if budget := c.Limits.Differ[key].TokenBudget; budget != nil {
			out = append(out, teamCeiling{id: "team " + key,
				path:   at(entry(at(block, "differ"), key), "token_budget"),
				budget: windowCeilings(budget.Budget()), of: countsTokens,
				whose: fmt.Sprintf("team %q", key)})
		}
	}
	for unit, path := range c.EachUnit() {
		// A team at the top has none of its own, and an empty one here would
		// stand in for what `differ` says of it under the same id.
		if unit.TokenBudget == (TokenBudget{}) {
			continue
		}
		out = append(out, teamCeiling{id: "team " + unit.IdentityKey(), path: at(path, "token_budget"),
			budget: windowCeilings(unit.TokenBudget), of: countsTokens,
			whose: fmt.Sprintf("team %q", unit.IdentityKey())})
	}
	return out
}

// validateTeamCeilings refuses a ceiling of a team's below one token, a
// RUNNABLE rule as a seat's and the company's are: the counter refuses a charge
// judged against one, which would stop every agent the team pays for.
func (c *Company) validateTeamCeilings() error {
	var p problems
	for _, team := range c.teamCeilings() {
		p.wrap(team.budget.validate(team.path, team.of))
	}
	return p.err()
}

// validateTeamLimits holds each team's limit to its one place: an amount for a
// team or one for each person, no key on a team at the top, nobody in `differ`
// who is inside another team, and nothing there that lifts a default without the
// word for it.
//
// A key of `differ` that names NO team is a warning
// ([Company.teamLimitAdvisories]): refused, no team that differs could be
// removed on its own.
func (c *Company) validateTeamLimits() error {
	var p problems
	teams := at(field("limits"), "teams")
	if c.Limits.Teams.TokenBudget != (TokenBudget{}) &&
		c.Limits.Teams.TokenBudgetPerPerson != (TokenBudgetPerPerson{}) {
		p.add(teams, ErrConflict, "token_budget and token_budget_per_person are both set, and a "+
			"team has one limit: keep token_budget for one amount for each team, or "+
			"token_budget_per_person for an amount that grows with its people")
	}
	inside := map[string]string{}
	for i := range c.Units {
		top := &c.Units[i]
		if top.TokenBudget != (TokenBudget{}) {
			p.add(at(idx(field("units"), i), "token_budget"), ErrConflict,
				"%q is at the top of the org chart, so its limit is an administrator's and stands in "+
					"limits.differ.%[1]s.token_budget. Write it there and remove it here",
				top.IdentityKey())
		}
		for unit := range eachUnitIn(top.Children, nil) {
			inside[unit.IdentityKey()] = top.IdentityKey()
		}
	}
	for _, key := range slices.Sorted(maps.Keys(c.Limits.Differ)) {
		here := entry(at(field("limits"), "differ"), key)
		if top, is := inside[key]; is {
			p.add(here, ErrConflict, "%q is a team inside %q, and only a team at the top of the org "+
				"chart is named here. An administrator has to remove this key. A limit for this team is "+
				"token_budget on the team itself, in units", key, top)
		}
		if budget := c.Limits.Differ[key].TokenBudget; budget != nil && !budget.None &&
			budget.Budget() == (TokenBudget{}) {
			p.add(at(here, "token_budget"), ErrMissing, "names no window: write `token_budget: %s` "+
				"for no limit, a ceiling under day, week or month, or remove the key to keep the "+
				"default", NoLimit)
		}
	}
	return p.err()
}

// validateTeamLimitsHeld refuses every limit of a team's: no counter of this
// build holds a team's use, so a limit written today would be believed and
// stop nothing.
func (c *Company) validateTeamLimitsHeld() error {
	var p problems
	refuse := func(path Path) {
		p.add(path, ErrConflict, "a team's limit isn't held by this version of Crewlet yet, so it "+
			"would stop nothing. Remove it, and limit the company or an agent with token_budget")
	}
	// A key on a team at the top is refused for its place, and told to move.
	misplaced := map[string]bool{}
	for i := range c.Units {
		misplaced[at(idx(field("units"), i), "token_budget").String()] = true
	}
	for _, team := range c.teamCeilings() {
		if team.budget != (windowCeilings{}) && !misplaced[team.path.String()] {
			refuse(team.path)
		}
	}
	return p.err()
}

// differNobodyAdvice is a key of `limits.differ` that names no team. Said, and
// not let lie: the next team of that id would take the limit over.
var differNobodyAdvice = says("Limits for teams that aren't in the chart",
	"No team has this id, so the limit holds nobody back, and a later team with the id would get "+
		"it. Correct the id or remove the limit.")

// teamUnderCompanyAdvice and teamUnderTeamAdvice are a team's limit that the
// company's, or that of a team it is in, leaves idle ([TokenBudget.IdleUnder]),
// and seatUnderTeamAdvice an agent's that its team's leaves idle.
var (
	teamUnderCompanyAdvice = says("Team limits at or above the company's",
		"The company's limit is always reached first, so this team's limit never stops its "+
			"spending. Lower it below the company's or remove it.")
	teamUnderTeamAdvice = says("Team limits above the team they are in",
		"The team above this one always reaches its limit first, so this limit never stops "+
			"anything. Lower it or remove it.")
	seatUnderTeamAdvice = says("Agent limits at or above their team's",
		"The agent's team always reaches its limit first, so this agent's limit never stops its "+
			"spending. Lower it or remove it.")
)

// teamLimitAdvisories is every key of `differ` that names no team, and every
// limit of a team, and of an agent beside its team's, that can never stop
// anything: what [Company.budgetWarnings] says of the company's and a seat's.
//
// AN AMOUNT FOR EACH PERSON is judged as one person's, the least it is ever
// worth: how many people a team has is no fact of this document alone.
func (c *Company) teamLimitAdvisories() []Warning {
	o, x := c.organization()
	var out []Warning
	for _, key := range slices.Sorted(maps.Keys(c.Limits.Differ)) {
		if o.Unit(key) == nil {
			w := differNobodyAdvice.raise(entry(field("limits.differ"), key), fmt.Sprintf(
				"limits.differ names %q, which is no team in the org chart: the limit holds "+
					"nobody back, and a team added with that id would get it", key))
			w.Item = key
			out = append(out, w)
		}
	}
	company := c.TokenBudget.Ceilings()
	for _, team := range c.teamCeilings() {
		out = append(out, team.budget.warnings(team.path, "team", team.of)...)
		for _, idle := range idleUnder(company, team.budget.ceilings()) {
			w := teamUnderCompanyAdvice.raise(at(team.path, string(idle.Window)), idle.sentence(idleWords{
				key: team.whose + ": " + team.of.Key, over: "the company", refused: "work", counted: "everything a team spends is the company's spend too",
				held: "the team"}))
			w.Item = limitItem("team", idle.Window, team.of.limit)
			out = append(out, w)
		}
	}
	for unit, path := range c.EachUnit() {
		levels := o.LimitsOn(unit.IdentityKey(), countsOne)
		if len(levels) < 2 {
			continue
		}
		for _, idle := range idleUnderTeams(levels[:len(levels)-1], unit.TokenBudget.Ceilings()) {
			w := teamUnderTeamAdvice.raise(at(at(path, "token_budget"), string(idle.Window)),
				idle.sentence(idleWords{key: fmt.Sprintf("team %q: token_budget", unit.IdentityKey()),
					over: fmt.Sprintf("team %q", idle.team), refused: "work",
					counted: "everything a team spends is the spend of the team above it too",
					held:    "the team"}))
			w.Item = limitItem("team", idle.Window, countsTokens.limit)
			out = append(out, w)
		}
	}
	for role := range o.AllRoles() {
		team := o.UnitFor(role)
		if !role.IsAgent() || team == nil {
			continue
		}
		// THE TEAM AT THE TOP ALONE: an agent is counted where a team above
		// its own pays as well, and then its own team is not.
		levels := o.LimitsOn(team.Key(), countsOne)
		for _, idle := range idleUnderTeams(levels[:1], role.TokenBudget) {
			w := seatUnderTeamAdvice.raise(at(at(x.seats[role], "token_budget"), string(idle.Window)),
				idle.sentence(idleWords{key: fmt.Sprintf("seat %q's token_budget", role.Handle()),
					over: fmt.Sprintf("team %q", idle.team), refused: "this seat a turn",
					counted: "everything a seat's own token_budget counts is its team's spend too",
					held:    "this seat"}))
			w.Item = limitItem("", idle.Window, countsTokens.limit)
			w.Seat = role.Handle()
			out = append(out, w)
		}
	}
	return out
}

// countsOne has one person in every team ([Company.teamLimitAdvisories]).
func countsOne(*org.Unit) int { return 1 }

// teamIdle is an [IdleCeiling] and the team whose ceiling is reached first.
type teamIdle struct {
	IdleCeiling
	team string
}

// idleUnderTeams is every window of under that one of levels always reaches
// first, each once, with the outermost team that does. An amount for each person
// idles nothing: with more people it is a larger one.
func idleUnderTeams(levels []org.TeamLimit, under org.TokenCeilings) []teamIdle {
	var out []teamIdle
	told := map[period.Period]bool{}
	for _, level := range levels {
		if level.PerPerson {
			continue
		}
		for _, idle := range idleUnder(level.Tokens, under) {
			if !told[idle.Window] {
				told[idle.Window] = true
				out = append(out, teamIdle{idle, level.Team.Key()})
			}
		}
	}
	return out
}
