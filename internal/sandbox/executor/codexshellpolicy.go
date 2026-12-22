package executor

import (
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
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

// codexShellPolicyOver is a home's shell policy with [codexServerLogNames]
// excluded, in the form it already uses, since Codex refuses a table holding
// both: the `exclude` array of a policy written with the arrays, else the keyed
// `filters`, which a repository's own add to rather than replace. A policy of a
// shape Codex does not read is left as it is, for Codex to refuse.
func codexShellPolicyOver(policy map[string]any) map[string]any {
	if policy == nil {
		policy = map[string]any{}
	}
	_, excludes := policy["exclude"]
	_, includes := policy["include_only"]
	if excludes || includes {
		list, ok := policy["exclude"].([]any)
		if excludes && !ok {
			return policy
		}
		for _, name := range codexServerLogNames() {
			list = append(list, name)
		}
		policy["exclude"] = list
		return policy
	}
	filters, ok := policy["filters"].(map[string]any)
	if !ok && policy["filters"] != nil {
		return policy
	}
	if filters == nil {
		filters = map[string]any{}
	}
	for _, name := range codexServerLogNames() {
		// A PERSON'S OWN ENTRY FOR THE NAME STAYS: Codex refuses two that
		// differ in case alone, and one that includes it is what lets the box's
		// value through, so the server's is excluded by a pattern beside it.
		pattern := name
		for key := range filters {
			if strings.EqualFold(key, name) {
				pattern = name[:len(name)-1] + "?"
			}
		}
		filters[pattern] = "exclude"
	}
	policy["filters"] = filters
	return policy
}

// codexLogHandedBack is which of [codexServerLogNames] the model's commands are
// given at the box's own value, as they would inherit it from a server that set
// none: each but where the home's policy inherits less than everything,
// excludes the name, or sets it itself. What it includes alone is Codex's to
// hold, after `set`. None where the home's policy does not read.
func codexLogHandedBack(home string) []string {
	var config struct {
		Policy struct {
			Inherit string            `toml:"inherit"`
			Exclude []string          `toml:"exclude"`
			Filters map[string]string `toml:"filters"`
			Set     map[string]string `toml:"set"`
		} `toml:"shell_environment_policy"`
	}
	if _, err := toml.Decode(home, &config); err != nil {
		return nil
	}
	policy := config.Policy
	if policy.Inherit != "" && policy.Inherit != "all" {
		return nil
	}
	excluded := policy.Exclude
	for pattern, action := range policy.Filters {
		if action == "exclude" {
			excluded = append(excluded, pattern)
		}
	}
	return slices.DeleteFunc(codexServerLogNames(), func(name string) bool {
		_, set := policy.Set[name]
		return set || slices.ContainsFunc(excluded, func(pattern string) bool { return codexEnvPatternMatches(pattern, name) })
	})
}

// codexEnvPatternMatches reports whether pattern names the variable name as
// Codex matches one: `*` any run of characters, `?` any one, case aside, and
// nothing else special.
func codexEnvPatternMatches(pattern, name string) bool {
	expr := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(pattern))
	return regexp.MustCompile(`(?is)\A` + expr + `\z`).MatchString(name)
}
