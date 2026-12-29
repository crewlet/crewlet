package module

import (
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/words"
)

// Access is what an agent may do at the vendor, as the company document says it
// for each one beside `enabled`, and who makes its account there.
type Access struct {
	// By is [ByProgram] where the program makes and changes the account. Empty is
	// a person, who fills in what it signs in with.
	By By

	// Company is whether an agent may work as the company in place of an account of its
	// own, and what one does that nobody chose for. Empty is that none may.
	Company CompanyUse

	// Levels are least first, each holding what the ones before it hold: an
	// agent whose level is unsaid has the first, and a later one is more.
	Levels []Level

	// Listed says that the program lists the levels, which are then the vendor's
	// own: nobody here knows which of two is more.
	Listed bool

	// Permissions are what an agent is given one by one, in place of levels. One that is
	// given none holds none.
	Permissions []Permission

	// Always is what the vendor puts into every credential beside those, which nobody
	// chooses and a request for one has to say all the same.
	Always map[string]PermissionLevel

	// Scope is nil for a module whose agents all reach the same.
	Scope *Scope

	// Grants is nil for a module that gives an agent nothing beside its level.
	Grants *Grants

	// Rotates says that a person may ask for a new credential.
	Rotates bool

	// Changes are the sentences of each change's steps, in the order they are
	// taken, by the change's name ([Changes]). A change that has none here has
	// the engine's one. Of an account that a person makes they are what that person
	// has to do, one for each of [personsChanges].
	Changes map[string][]ChangeStep

	// Never are the permissions, in the vendor's own words, that what an agent signs in
	// with is refused with, whatever its level. A person who makes it reads them beside
	// those of its level ([Level.Permissions]).
	Never []string

	// Trips are what a person is sent to the vendor for, in the file's order.
	Trips []Trip
}

// CompanyUse is whether agents may work as the company, of a module whose program makes each
// an account.
type CompanyUse string

const (
	// CompanyDefault has an agent work as the company until somebody chooses its own account.
	CompanyDefault CompanyUse = "default"

	// CompanyAllowed has an agent work with its own account until somebody chooses the company's.
	CompanyAllowed CompanyUse = "allowed"
)

// CompanyUses is every one.
var CompanyUses = []CompanyUse{CompanyDefault, CompanyAllowed}

// Valid reports whether u is one this build knows.
func (u CompanyUse) Valid() bool { return slices.Contains(CompanyUses, u) }

// Scope is what an agent may be narrowed to: zones, projects, repositories.
type Scope struct {
	// Label is what they are, One a single one of them, and Empty what an agent
	// that names none reaches.
	Label string
	One   string
	Empty string

	Shape *Shape

	// Required says that an agent which names none reaches nothing.
	Required bool
}

// hasPart reports a part of an entry that the scope's pattern has a name for.
func (s *Scope) hasPart(name string) bool {
	return slices.Contains(s.Shape.parts(), name)
}

// Part is the part of an entry that the pattern names so, or all of the entry where it
// has none: the vendor refuses that, and an entry left out of a list would be no limit.
func (s *Scope) Part(entry, name string) string {
	if part, ok := s.Shape.part(entry, name); ok {
		return part
	}
	return entry
}

// Given is what a request's place names of what an agent was given, and false for a
// place that names none of it. A scope that names nothing is left out of what is sent,
// where that reaches what the file says it does. named is the scope in the order that a person
// wrote it, which alone says what the first of it is.
func (d *Definition) Given(place string, held map[string]PermissionLevel, scope, named []string) (any, bool) {
	if !d.IsGiven(place) {
		return nil, false
	}
	name, part, _ := strings.Cut(strings.TrimPrefix(place, agentHalf.String()+"."), ".")
	if name == givenPermissions {
		out := map[string]any{}
		for key, level := range d.Carries(held) {
			out[key] = string(level)
		}
		return out, true
	}
	if part == firstOfScope {
		for _, entry := range slices.Concat(named, scope) {
			if entry = strings.TrimSpace(entry); slices.Contains(scope, entry) {
				return entry, true
			}
		}
		return nil, false
	}
	reach, out := d.Reach(), make([]any, 0, len(scope))
	for _, entry := range scope {
		out = append(out, reach.Part(entry, part))
	}
	return out, len(out) > 0 || reach.Required
}

// IsGiven reports a place that names what an agent was given.
func (d *Definition) IsGiven(place string) bool {
	half, name, _ := strings.Cut(place, ".")
	name, _, _ = strings.Cut(name, ".")
	return half == agentHalf.String() &&
		(name == givenPermissions && len(d.Permissions()) > 0 || name == givenScope && d.Reach() != nil)
}

// Grants are the words around a permission given beside a level. The program
// lists which there are.
type Grants struct {
	// Whole is where one that names no entry of the scope holds, and Account
	// where one for the whole connection does.
	Whole   string
	Account string

	// Permission is what an agent asks for one by ("a permission group, such as
	// `Origin Write`"), and Refusal how the vendor says that it lacks one. Where they
	// are empty the engine says both in general words.
	Permission string
	Refusal    string
}

// ChangeStep is one step of a change, as a person reads it before it is taken.
type ChangeStep struct {
	// Say may name {level}, {scope}, {account} and {agent}. Where permissions are given
	// one by one, {level} is each one that changes and what it becomes.
	Say  Template
	Note string

	// Verb is one of [Verbs], and empty for the change's own.
	Verb string
}

// Changes are the changes to an agent's account that a program is asked for, in the
// words of internal/seataccess, which this package cannot import. A test there holds
// the two to each other, and [Verbs] as well.
var Changes = []string{"create", "enable", "level", "scope", "grants", "mint", "disable", "revoke", "remove", "rotate", "retire"}

// Verbs are what a step may be drawn as.
var Verbs = []string{
	"create", "grant", "mint", "enable", "rerole", "scope", "disable", "revoke", "remove", "rotate", "restore", "ungrant",
}

// personsChanges are the changes a person makes to an account of their making, which the
// file can say how to do.
var personsChanges = []string{"level", "scope", "grants"}

// sentencePlaces are what a [ChangeStep] may name.
var sentencePlaces = []string{"level", "scope", "account", "agent"}

// Makes reports whether the program makes an agent's account.
func (d *Definition) Makes() bool { return d.Agent != nil && d.Agent.Access.makes() }

func (a *Access) makes() bool { return a != nil && a.By == ByProgram }

// AsCompany reports a module whose agents have no account there of their own: nobody looks
// one up, and nothing signs in for one of them alone. All they do there is done as the
// company, and the engine alone tells one from another. It gives each the tools its level
// has ([Tool.From]), and tells the program what the agent that calls may reach.
func (d *Definition) AsCompany() bool {
	a := d.Agent
	return a == nil || a.Check == nil && !a.Access.makes() && len(a.Keeps) == 0 &&
		!slices.ContainsFunc(a.Settings, func(s Setting) bool { return s.Kind == SettingSecret })
}

// CompanyOr is whether each agent there works as the company or with an account of its own, as
// somebody chooses for it, and which it is where nobody did. Empty is that nobody can choose.
func (d *Definition) CompanyOr() CompanyUse {
	if !d.Makes() {
		return ""
	}
	return d.Agent.Access.Company
}

// OfAgent reports a place of what an agent alone has: an answer that somebody gave for it, or a
// value kept of its account. Its handle and names are what the engine knows of every agent.
func (d *Definition) OfAgent(place string) bool {
	setting, kept := d.Find(place)
	return strings.HasPrefix(place, agentHalf.String()+".") && (setting != nil || kept != nil)
}

// NeedsOwn reports a tool whose request names or signs with what an agent alone has: made as the
// company, it would still act on the agent's own account, whose record stays. A program says of
// each request what it signs as, and is told nothing that is kept of the agent.
func (d *Definition) NeedsOwn(t *Tool) bool {
	return t.By != ByProgram && (d.signsWithOwn(t.Request.As) || slices.ContainsFunc(t.Request.Places(), d.OfAgent))
}

// ServerNeedsOwn reports the same of a server.
func (d *Definition) ServerNeedsOwn(s *Server) bool {
	return d.signsWithOwn(s.As) || slices.ContainsFunc(append(s.URL.Places(), placesOf(s.Meta)...), d.OfAgent)
}

// signsWithOwn reports whether the auth called name has something that an agent alone has.
func (d *Definition) signsWithOwn(name string) bool {
	return slices.ContainsFunc(d.Auths, func(a Auth) bool { return a.Name == name && slices.ContainsFunc(a.Places(), d.OfAgent) })
}

// Looks reports whether the program says what an agent's account is and holds.
func (d *Definition) Looks() bool {
	return d.Makes() || d.Agent != nil && d.Agent.Check != nil && d.Agent.Check.By == ByProgram
}

// SaysWho reports whether anything says which account is an agent's: the program, or the
// answer to the agent's check.
func (d *Definition) SaysWho() bool {
	return d.Looks() || d.Agent != nil && d.Agent.Check != nil && d.Agent.Check.Account != nil
}

// Reach is what an agent may be narrowed to, nil where all reach the same.
func (d *Definition) Reach() *Scope {
	if d.Agent == nil || d.Agent.Access == nil {
		return nil
	}
	return d.Agent.Access.Scope
}

// Offers reports whether what an agent can be given is the program's to say.
func (d *Definition) Offers() bool {
	return d.ListsLevels() || d.Reach() != nil || d.Grantable() != nil || d.CompanyOr() != "" ||
		d.Makes() && len(d.Levels())+len(d.Permissions()) > 0
}

// ListsLevels reports whether the levels are the program's to list.
func (d *Definition) ListsLevels() bool {
	return d.Agent != nil && d.Agent.Access != nil && d.Agent.Access.Listed
}

// Grantable is the words around a grant, nil where there are none.
func (d *Definition) Grantable() *Grants {
	if d.Agent == nil || d.Agent.Access == nil {
		return nil
	}
	return d.Agent.Access.Grants
}

// Level is one of them.
type Level struct {
	Value string
	Label string
	Note  string

	// Administers marks a level that administers the account at the vendor,
	// which nobody gives without signing in again.
	Administers bool

	// Is is what the vendor calls it, where [Check.Level] reads.
	Is []string

	// Permissions are what to tick at the vendor for it, in the vendor's own words, where
	// a person makes the account there. The file has what a level adds to the one before
	// it, and here is all of it.
	Permissions []string

	// Scopes are what the company's sign-in has to be allowed for it, beside what every
	// one is ([SignIn.Scopes]): all of it, for one that writes often takes the place of
	// one that reads.
	Scopes []string
}

// maxPermissions is more than any vendor's page of them has (DigitalOcean's has some 200),
// and maxPermission bounds one.
const (
	maxPermissions = 400
	maxPermission  = 80
)

// maxLevels bounds the levels to what a menu shows whole.
const maxLevels = 12

// Level is the level of that value. An empty one is the first, and false is one
// the module does not have.
func (a *Access) Level(value string) (Level, bool) {
	if a == nil || len(a.Levels) == 0 {
		return Level{}, false
	}
	if value == "" {
		return a.Levels[0], true
	}
	i := slices.IndexFunc(a.Levels, func(l Level) bool { return l.Value == value })
	if i < 0 {
		return Level{}, false
	}
	return a.Levels[i], true
}

// Levels are the levels an agent may have, least first, and none for a module
// whose agents are on or off and no more.
func (d *Definition) Levels() []Level {
	if d.Agent == nil || d.Agent.Access == nil {
		return nil
	}
	return d.Agent.Access.Levels
}

// The places that an agent's steps may name of its level: what the level is called, what to
// tick at the vendor for it, and what to leave unticked.
const (
	placeLevel       = "level"
	placePermissions = "permissions"
	placeNever       = "never"
)

func (d *Definition) levelPlaces() []string {
	levels := d.Levels()
	switch {
	case len(levels) == 0:
		return nil
	case levels[0].Permissions == nil:
		return []string{placeLevel}
	}
	return []string{placeLevel, placePermissions, placeNever}
}

// LevelWords is what the place of that name stands for of an agent with the level value,
// and false for one the module has not.
//
// WHAT A HIGHER LEVEL GIVES IS NOT TO BE TICKED EITHER, since what an agent signs in with
// may do no more than was chosen.
func (d *Definition) LevelWords(place, value string) (string, bool) {
	if !slices.Contains(d.levelPlaces(), place) {
		return "", false
	}
	level, there := d.Agent.Access.Level(value)
	switch {
	case !there:
		return "", false
	case place == placeLevel:
		return level.Label, true
	case place == placePermissions:
		return listed(level.Permissions), true
	}
	never := slices.Clone(d.Agent.Access.Never)
	for _, name := range d.Levels()[len(d.Levels())-1].Permissions {
		if !slices.Contains(level.Permissions, name) {
			never = append(never, name)
		}
	}
	return listed(never), true
}

// listed is permissions as a person looks for them: those of one thing together, where the
// vendor names them so (`droplet:read`).
func listed(names []string) string {
	var of []string
	may := map[string][]string{}
	for _, name := range slices.Sorted(slices.Values(names)) {
		thing, does, parted := strings.Cut(name, ":")
		if !parted {
			return strings.Join(slices.Sorted(slices.Values(names)), ", ")
		}
		if may[thing] == nil {
			of = append(of, thing)
		}
		may[thing] = append(may[thing], does)
	}
	for i, thing := range of {
		of[i] = thing + ": " + strings.Join(may[thing], ", ")
	}
	return strings.Join(of, "; ")
}

// AtLeast reports whether an agent at level has what is there from another level on.
func (d *Definition) AtLeast(level, from string) bool {
	if from == "" {
		return true
	}
	has, ok := d.level(level)
	least, _ := d.level(from)
	return ok && has >= least
}

// LevelLabel is what a person calls the level of that value, an empty one being the
// first.
func (d *Definition) LevelLabel(value string) string {
	if i, ok := d.level(value); ok {
		return d.Levels()[i].Label
	}
	return value
}

// level is where the level of that value stands among them, an empty one being the
// first.
func (d *Definition) level(value string) (int, bool) {
	levels := d.Levels()
	if value == "" {
		return 0, len(levels) > 0
	}
	i := slices.IndexFunc(levels, func(l Level) bool { return l.Value == value })
	return i, i >= 0
}

// Held is the level a check's answer says an account has: the most of those it
// names, since an account may hold several roles. It is false where the answer
// names none, which is no level and never the least.
func (a *Access) Held(said []string) (Level, bool) {
	if a == nil {
		return Level{}, false
	}
	for _, l := range slices.Backward(a.Levels) {
		if slices.ContainsFunc(l.Is, func(is string) bool { return slices.Contains(said, is) }) {
			return l, true
		}
	}
	return Level{}, false
}

// The most steps a change has, and the most that a sentence and a scope's words hold.
const (
	maxChangeSteps = 6
	maxChangeWords = 160
)

func (a at) access() *Access {
	var acc Access
	values, said := map[string]bool{}, map[string]bool{}
	a.object(keys{
		"by": func(v at) {
			if acc.By = oneOf(v, Bys); acc.By == ByProgram {
				v.asks(companyHalf, agentHalf)
			}
		},
		"company": func(v at) { acc.Company = oneOf(v, CompanyUses) },
		"levels": func(v at) {
			if v.node.Kind != yaml.SequenceNode {
				if acc.Listed = oneOf(v, Bys) == ByProgram; acc.Listed {
					v.asks()
				}
				return
			}
			v.list(maxLevels, func(v at) {
				l := v.level()
				if values[l.Value] && l.Value != "" {
					v.fail("is %q, which a level before it is", l.Value)
				}
				values[l.Value] = true
				for _, is := range l.Is {
					if said[is] {
						v.fail("is what the vendor calls %q, as a level before it is", is)
					}
					said[is] = true
				}
				acc.Levels = append(acc.Levels, l)
			})
		},
		"permissions": func(v at) { acc.Permissions = v.appPermissions() },
		"always":      func(v at) { acc.Always = v.always() },

		"scope": func(v at) { acc.Scope = v.scope() },
		"grants": func(v at) {
			g := &Grants{}
			v.object(keys{
				"whole":   func(v at) { g.Whole = v.phrase(maxLabel) },
				"account": func(v at) { g.Account = v.phrase(maxLabel) },

				"permission": func(v at) { g.Permission = v.phrase(maxHint) },
				"refusal":    func(v at) { g.Refusal = v.phrase(maxHint) },
			}, "whole", "account")
			v.asks()
			acc.Grants = g
		},
		"never":   func(v at) { acc.Never = v.permissions() },
		"rotates": func(v at) { acc.Rotates = v.flag() },
		"changes": func(v at) { acc.Changes = v.changes() },
		"trips": func(v at) {
			v.named(maxTrips, func(name string, v at) { acc.Trips = append(acc.Trips, v.trip(name)) })
		},
	})
	if acc.By == "" && acc.Levels == nil && !acc.Listed && acc.Permissions == nil && acc.Scope == nil && acc.Grants == nil && a.node.Kind == yaml.MappingNode {
		a.fail("says nothing an agent may do there: give it levels, a scope or grants, or by: %s", ByProgram)
	}
	return &acc
}

func (a at) scope() *Scope {
	s := &Scope{}
	a.object(keys{
		"label":    func(v at) { s.Label = v.phrase(maxLabel) },
		"one":      func(v at) { s.One = v.phrase(maxLabel) },
		"empty":    func(v at) { s.Empty = v.phrase(maxChangeWords) },
		"shape":    func(v at) { s.Shape = v.shape() },
		"required": func(v at) { s.Required = v.flag() },
	}, "label", "one")
	switch {
	case s.Required && s.Empty != "":
		a.fail("has words for an agent that names none, and every agent has to name one")
	case !s.Required && s.Empty == "" && a.node.Kind == yaml.MappingNode:
		a.fail("needs %q, what an agent that names none reaches, or required: true", "empty")
	case s.hasPart(firstOfScope):
		a.fail("has a group %q in its pattern, and {agent.scope.%s} is the first entry: name it otherwise", firstOfScope, firstOfScope)
	}
	return s
}

func (a at) changes() map[string][]ChangeStep {
	out := map[string][]ChangeStep{}
	known := keys{}
	for _, change := range Changes {
		known[change] = func(v at) {
			v.list(maxChangeSteps, func(v at) { out[change] = append(out[change], v.changeStep()) })
		}
	}
	a.object(known)
	return out
}

func (a at) changeStep() ChangeStep {
	var s ChangeStep
	say := func(v at) { s.Say = v.template(maxChangeWords, spot{own: sentencePlaces, shown: true}) }
	if !a.isMapping() {
		say(a)
		return s
	}
	a.object(keys{
		"say":  say,
		"note": func(v at) { s.Note = v.phrase(maxHint) },
		"verb": func(v at) { s.Verb = oneOf(v, Verbs) },
	}, "say")
	return s
}

func (a at) level() Level {
	var l Level
	a.object(keys{
		"value": func(v at) {
			if l.Value = v.phrase(MaxName); l.Value != "" && !IsName(l.Value) {
				v.fail("must be small letters, digits and single underscores, beginning with a letter")
			}
		},
		"label":       func(v at) { l.Label = v.phrase(maxLabel) },
		"note":        func(v at) { l.Note = v.phrase(maxHint) },
		"administers": func(v at) { l.Administers = v.flag() },
		"permissions": func(v at) { l.Permissions = v.permissions() },
		"scopes":      func(v at) { l.Scopes = v.scopes(); a.r.levelScopes = append(a.r.levelScopes, v) },
		"is": func(v at) {
			a.r.levelWords = append(a.r.levelWords, v)
			v.oneOrMore(maxOptions, func(v at) {
				if is := v.phrase(maxValue); is != "" {
					l.Is = append(l.Is, is)
				}
			})
		},
	}, "value", "label")
	if l.Is == nil && l.Value != "" {
		l.Is = []string{l.Value}
	}
	return l
}

// permissions reads the vendor's own names, each once.
func (a at) permissions() []string {
	var out []string
	a.oneOrMore(maxPermissions, func(v at) {
		name := v.phrase(maxPermission)
		if slices.Contains(out, name) {
			v.fail("is %q, which is here already", name)
		}
		out = append(out, name)
	})
	return out
}

// settlePermissions gives each level what the ones before it have, and holds the lists of
// what a person ticks to each other: what a level gives is not what no agent may have.
func (r *reader) settlePermissions(acc *Access) {
	listed := slices.ContainsFunc(acc.Levels, func(l Level) bool { return l.Permissions != nil })
	switch {
	case !listed && acc.Never == nil:
		return
	case acc.makes():
		r.access.fail("lists permissions for a person to tick, and the program makes the account: leave out permissions and never")
		return
	case !listed:
		r.access.fail("says under never what no agent may have, and no level says under permissions what it gives")
		return
	}
	var all []string
	for i := range acc.Levels {
		l := &acc.Levels[i]
		if l.Permissions == nil {
			r.access.fail("says what some levels give, and not %q: write under permissions what it adds to the one before it", l.Value)
		}
		for _, name := range l.Permissions {
			if slices.Contains(all, name) {
				r.access.fail("gives %q at %q, and at a level before it already: write only what a level adds", name, l.Value)
			}
		}
		all = append(all, l.Permissions...)
		l.Permissions = slices.Clone(all)
	}
	for _, name := range acc.Never {
		if slices.Contains(all, name) {
			r.access.fail("gives %q at a level, and has it under never", name)
		}
	}
}

// settleAccess holds what an agent may do and who says that it does to each other.
//
// WHAT THE ENGINE CANNOT READ BACK IS NOT OFFERED. A person makes the account, so
// one that was given more than was chosen, or less, would show the choice all the
// same. The program reads all of it, and a check of the file's a level alone. Where agents
// have no account there is nothing to read ([reader.settleShared]).
func (r *reader) settleAccess(d *Definition) {
	agent := d.Agent
	if agent == nil {
		return
	}
	acc := agent.Access
	reads := agent.Check != nil && !agent.Check.Level.IsZero()
	looks := acc.makes() || agent.Check != nil && agent.Check.By == ByProgram
	if acc == nil {
		if reads {
			r.level.fail("says which level an account holds, and the agent has none: write them under access")
		}
		return
	}
	if acc.makes() && agent.Check != nil {
		r.named["agent.check"].fail("is made by the program, which makes the account and is asked about it: leave check out")
	}
	switch {
	case looks:
		for _, v := range r.levelWords {
			v.fail("is what the vendor calls the level, and the program answers with the level's own value: leave it out")
		}
	case d.AsCompany():
		r.settleShared(d, "and the agents have no account there of their own")
	case acc.Listed || acc.Scope != nil || acc.Grants != nil:
		r.access.fail("has what only the program can read back: write by: %s here, or under the agent's check", ByProgram)
	case len(acc.Levels) > 0 && !reads:
		r.access.fail("has levels, and nothing says which one an account holds: write level under the agent's check")
	}
	if acc.Company != "" {
		r.settleCompany(d)
	}
	if !acc.makes() {
		if acc.Rotates {
			r.access.fail("rotates a credential that a person makes: write by: %s if the program does", ByProgram)
		}
		if acc.Trips != nil {
			r.access.fail("sends a person there for an account that a person makes, and no step of it waits for them: "+
				"write by: %s if the program does", ByProgram)
		}
		for _, change := range slices.Sorted(maps.Keys(acc.Changes)) {
			// A PERSON'S STEP IS ONE, and it is there for as long as they have not taken it.
			if steps := acc.Changes[change]; !slices.Contains(personsChanges, change) || len(steps) != 1 || steps[0].Verb != "" {
				r.access.fail("has more than one sentence each for %s, of an account that a person makes and changes: write by: %s "+
					"if the program does", words.And(personsChanges), ByProgram)
				break
			}
		}
	}
	r.settlePermissions(acc)
	r.settleAppPermissions(acc)
	for change, there := range map[string]bool{
		"level": len(acc.Levels) > 0 || acc.Listed || acc.Permissions != nil, "scope": acc.Scope != nil, "grants": acc.Grants != nil, "rotate": acc.Rotates && agent.Brings(),
		"mint": agent.Brings(), "revoke": agent.Revocable(), "retire": agent.Brings(),
	} {
		if _, said := acc.Changes[change]; said && !there {
			r.access.fail("has a sentence for the change %q, which an agent of this module never has", change)
		}
	}
}

// settleShared holds what the engine alone gives agents that work there as the company
// ([Definition.AsCompany]) to what holds them to it: a level to the tools it has, and a
// scope to the program, which is told it at each call. An account's own is refused.
func (r *reader) settleShared(d *Definition, none string) {
	acc := d.Agent.Access
	r.settleHeld(d, none)
	for _, part := range []struct {
		what  string
		there bool
	}{
		{"permissions", acc.Never != nil || slices.ContainsFunc(acc.Levels, func(l Level) bool { return l.Permissions != nil })},
		{"changes", len(acc.Changes) > 0},
	} {
		if part.there {
			r.access.fail("has %s, which are an account's, %s: leave them out", part.what, none)
		}
	}
	for _, v := range r.levelWords {
		v.fail("is what the vendor calls the level, %s: leave it out", none)
	}
	for i, l := range acc.Levels {
		if i > 0 && d.Program == nil && !slices.ContainsFunc(d.Tools, func(t Tool) bool { return t.From == l.Value }) {
			r.access.fail("has the level %q, which gives an agent nothing: say of a tool that it is from there on", l.Value)
		}
	}
	if acc.Scope != nil && d.Program == nil {
		r.access.fail("has a scope, and nobody to hold an agent to it: a program is told it with each call")
	}
}

// settleCompany holds a module whose agents may work as the company to what holds one that
// does: the engine and the program, and no account of its own at the vendor.
func (r *reader) settleCompany(d *Definition) {
	if !d.Makes() {
		r.access.fail("says that agents may work as the company, which is a choice only where the program makes each "+
			"an account: write by: %s, or leave company out", ByProgram)
		return
	}
	const none = "and an agent that works as the company has no account there of its own"
	r.settleHeld(d, none)
	if d.Agent.Access.Permissions != nil {
		r.access.fail("has permissions, which are an account's, %s: leave them out", none)
	}
	if d.Jobs.Chat != nil || d.Jobs.CodeHost != nil {
		r.access.fail("says that agents may work as the company, and a chat or a code host knows each by an account of its own: leave company out")
	}
	if d.Program.AsAgents {
		r.access.fail("says that agents may work as the company, and by program.looks_as the company has no account there: leave company out")
	}
}

// settleHeld refuses what nobody can hold an agent to that has no account of its own.
func (r *reader) settleHeld(d *Definition, none string) {
	acc := d.Agent.Access
	for _, part := range []struct {
		what  string
		there bool
	}{{"levels that the program lists", acc.Listed}, {"grants", acc.Grants != nil}} {
		if part.there {
			r.access.fail("has %s, which are an account's, %s: leave them out", part.what, none)
		}
	}
	if acc.Scope == nil {
		return
	}
	for i, t := range d.Tools {
		if t.By != ByProgram {
			r.tools[i].fail("is made whatever the scope of the agent that calls it, %s: write by: %s", none, ByProgram)
		}
	}
}

// Brings reports whether the program brings an agent a secret of its own.
func (g *Agent) Brings() bool { return slices.ContainsFunc(g.Keeps, Keep.Brought) }

// Revocable reports whether an agent that is turned off has one to lose.
func (g *Agent) Revocable() bool { return slices.ContainsFunc(g.Keeps, Keep.Revocable) }
