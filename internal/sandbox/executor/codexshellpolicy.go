package executor

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/tomltext"
)

// codexShellPolicyKey is the table of Codex's configuration that says which
// variables the commands its model runs start with. THE PERSON'S OWN HOLDS:
// Codex 0.171.0 starts from what `inherit` keeps, takes out what `exclude`
// matches, lays `set` over the rest and, given an `include_only`, keeps only
// what it matches (read, protocol/src/shell_environment.rs), and everything is
// inherited where nobody says.
const codexShellPolicyKey = "shell_environment_policy"

// codexServerLogNames are the variables the run's script sets for the
// app-server ([codexRetryLog]) that a program the model runs would read as its
// own: its commands start without them, or with the box's own
// ([codexLogHandedBack]). The note helper's routes are not among them: they
// are in the helper's environment alone ([codexStartHelper]), never Codex's.
func codexServerLogNames() []string { return []string{"RUST_LOG", "LOG_FORMAT"} }

// codexShellPolicyMerged is the one policy Codex 0.171.0 makes of layers,
// lowest first (read, config/src/merge.rs): a table merges by key, a list is
// replaced whole, and a layer written in one form, the `filters` table or the
// `exclude` and `include_only` arrays, drops the other form of those below.
func codexShellPolicyMerged(layers ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, layer := range layers {
		switch _, excludes, includes := codexPolicyForms(layer); {
		case layer["filters"] != nil:
			delete(out, "exclude")
			delete(out, "include_only")
		case excludes || includes:
			delete(out, "filters")
		}
		for key, value := range layer {
			table, ok := value.(map[string]any)
			if !ok {
				if value != nil {
					out[key] = value
				}
				continue
			}
			under, _ := out[key].(map[string]any)
			merged := maps.Clone(under)
			if merged == nil {
				merged = map[string]any{}
			}
			for name, v := range table {
				if key == "filters" {
					maps.DeleteFunc(merged, func(have string, _ any) bool { return strings.EqualFold(have, name) })
				}
				merged[name] = v
			}
			out[key] = merged
		}
	}
	return out
}

// codexPolicyForms is which of its patterns' fields policy holds.
func codexPolicyForms(policy map[string]any) (filters, excludes, includes bool) {
	return policy["filters"] != nil, policy["exclude"] != nil, policy["include_only"] != nil
}

// codexShellPolicyOver is a home's shell policy as the run's copy holds it:
// [codexServerLogNames] excluded, and handed set where neither it nor a layer
// below sets the name. THE FORM IS THE HOME'S, ELSE THE ONE THE SETTINGS BELOW
// IT ALREADY USE: `exclude`, with what the array it replaces holds, over arrays
// or where a layer was not read, the filters known then written as arrays too;
// else `filters`, which a repository's own add to. A policy of a shape Codex does not read is left as it is, for Codex to refuse.
func codexShellPolicyOver(policy map[string]any, layers codexLayers, handed map[string]string) map[string]any {
	if policy == nil {
		policy = map[string]any{}
	}
	below := layers.shellPolicy()
	if len(handed) > 0 {
		set, ok := policy["set"].(map[string]any)
		if !ok && policy["set"] != nil {
			return policy
		}
		merged := make(map[string]any, len(handed)+len(set))
		for name, value := range handed {
			merged[name] = value
		}
		maps.Copy(merged, set)
		policy["set"] = merged
	}
	filtered, excludes, includes := codexPolicyForms(policy)
	_, belowExcludes, belowIncludes := codexPolicyForms(below)
	if excludes || includes || !filtered && (!layers.read || belowExcludes || belowIncludes) {
		from := policy["exclude"]
		if from == nil {
			from = below["exclude"]
		}
		list, ok := from.([]any)
		if from != nil && !ok {
			return policy
		}
		list = slices.Clone(list)
		if !excludes && !includes {
			var kept []any
			under, _ := below["filters"].(map[string]any)
			for _, pattern := range slices.Sorted(maps.Keys(under)) {
				if under[pattern] == "include" {
					kept = append(kept, pattern)
				} else {
					list = append(list, pattern)
				}
			}
			if len(kept) > 0 {
				policy["include_only"] = kept
			}
		}
		for _, name := range codexServerLogNames() {
			list = append(list, name)
		}
		policy["exclude"] = list
		return policy
	}
	filters, ok := policy["filters"].(map[string]any)
	if !ok && filtered {
		return policy
	}
	if filters == nil {
		filters = map[string]any{}
	}
	under, _ := below["filters"].(map[string]any)
	for _, name := range codexServerLogNames() {
		if pattern, ok := codexFreePattern(name, filters, under); ok {
			filters[pattern] = "exclude"
		}
	}
	policy["filters"] = filters
	return policy
}

// codexFreePattern is a pattern matching name that none of filters holds: name
// itself, else name with one character as `?`; false where all are taken. A
// PERSON'S OWN ENTRY FOR THE NAME STAYS: Codex refuses two that differ in case
// alone, and one that includes it is what lets the box's value through, so the
// server's is excluded by a pattern beside it.
func codexFreePattern(name string, filters ...map[string]any) (string, bool) {
	taken := func(pattern string) bool {
		return slices.ContainsFunc(filters, func(have map[string]any) bool {
			for key := range have {
				if strings.EqualFold(key, pattern) {
					return true
				}
			}
			return false
		})
	}
	if !taken(name) {
		return name, true
	}
	for i := len(name) - 1; i >= 0; i-- {
		if pattern := name[:i] + "?" + name[i+1:]; !taken(pattern) {
			return pattern, true
		}
	}
	return "", false
}

// codexCommandPolicy is a shell policy as it decides which of the server's
// variables a command starts with.
type codexCommandPolicy struct {
	// all is whether every variable is inherited, and defaults whether Codex's
	// own exclusions ([codexDefaultExcludes]) apply, which they do only where
	// asked for.
	all, defaults    bool
	exclude, include []string
	set              map[string]any
}

// codexDefaultExcludes is what `ignore_default_excludes = false` leaves out.
var codexDefaultExcludes = []string{"*KEY*", "*SECRET*", "*TOKEN*"}

// codexCommandPolicyOf reads policy, one Codex accepts ([codexGuard]).
func codexCommandPolicyOf(policy map[string]any) codexCommandPolicy {
	inherit, _ := policy["inherit"].(string)
	ignore, told := policy["ignore_default_excludes"].(bool)
	p := codexCommandPolicy{all: inherit == "" || inherit == "all", defaults: told && !ignore}
	p.set, _ = policy["set"].(map[string]any)
	patterns := func(key string) []string {
		list, _ := policy[key].([]any)
		var out []string
		for _, v := range list {
			if pattern, ok := v.(string); ok {
				out = append(out, pattern)
			}
		}
		return out
	}
	p.exclude, p.include = patterns("exclude"), patterns("include_only")
	filters, _ := policy["filters"].(map[string]any)
	for pattern, action := range filters {
		switch action {
		case "exclude":
			p.exclude = append(p.exclude, pattern)
		case "include":
			p.include = append(p.include, pattern)
		}
	}
	return p
}

// hides reports whether a pattern somebody wrote leaves name out, whatever is
// inherited or set.
func (p codexCommandPolicy) hides(name string) bool {
	return codexAnyMatches(p.exclude, name) || !p.includes(name)
}

// includes reports whether what the policy keeps alone, if anything, has name.
func (p codexCommandPolicy) includes(name string) bool {
	return len(p.include) == 0 || codexAnyMatches(p.include, name)
}

// reaches reports whether a command starts with name at all, inherited or set.
func (p codexCommandPolicy) reaches(name string) bool {
	return p.inherits(name) || p.sets(name) && p.includes(name)
}

// sets reports whether the policy gives name a value of its own.
func (p codexCommandPolicy) sets(name string) bool { _, ok := p.set[name]; return ok }

// inherits reports whether a command starts with the server's own value of a
// name that is none of Codex's core ones.
func (p codexCommandPolicy) inherits(name string) bool {
	return p.all && !p.sets(name) && !p.hides(name) &&
		(!p.defaults || !codexAnyMatches(codexDefaultExcludes, name))
}

// codexLogHandedBack is which of [codexServerLogNames] the model's commands are
// given at the box's own value, as they would inherit it from a server that set
// none. What p includes alone is Codex's to hold, after `set`.
func codexLogHandedBack(p codexCommandPolicy) []string {
	return slices.DeleteFunc(codexServerLogNames(), func(name string) bool { return !p.inherits(name) })
}

func codexAnyMatches(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool { return codexEnvPatternMatches(pattern, name) })
}

// codexEnvPatternMatches reports whether pattern names the variable name as
// Codex matches one: `*` any run of characters, `?` any one, case aside, and
// nothing else special.
func codexEnvPatternMatches(pattern, name string) bool {
	expr := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(pattern))
	return regexp.MustCompile(`(?is)\A` + expr + `\z`).MatchString(name)
}

// codexHomeShellPolicy is the shell policy of the home's own configuration,
// nil for none; one that does not read is refused elsewhere ([codexConfigOver]).
func codexHomeShellPolicy(home string) map[string]any {
	var config map[string]any
	if err := tomltext.Decode(home, &config); err != nil {
		return nil
	}
	policy, _ := config[codexShellPolicyKey].(map[string]any)
	return policy
}
