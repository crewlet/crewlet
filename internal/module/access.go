package module

import "slices"

// Access is what an agent may do at the vendor, as the company document says it
// for each one beside `enabled`.
type Access struct {
	// Levels are least first, each holding what the ones before it hold: an
	// agent whose level is unsaid has the first, and a later one is more.
	Levels []Level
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
}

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

func (a at) access() *Access {
	var acc Access
	values, said := map[string]bool{}, map[string]bool{}
	a.object(keys{
		"levels": func(v at) {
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
	}, "levels")
	return &acc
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
		"is": func(v at) {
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

// settleAccess holds the levels and the check to each other.
//
// A LEVEL THE ENGINE CANNOT READ BACK IS NOT OFFERED. A person makes the
// account, so one that was given more than was chosen, or less, would show the
// chosen level all the same.
func (r *reader) settleAccess(agent *Agent) {
	if agent == nil {
		return
	}
	reads := agent.Check != nil && !agent.Check.Level.IsZero()
	switch {
	case agent.Access != nil && !reads:
		r.access.fail("has levels, and nothing says which one an account holds: write level under the agent's check")
	case agent.Access == nil && reads:
		r.level.fail("says which level an account holds, and the agent has none: write them under access")
	}
}
