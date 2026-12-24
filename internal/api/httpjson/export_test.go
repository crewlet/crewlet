package httpjson

import (
	"maps"
	"slices"
)

// UnauthorizedReasons are the reasons `unauthorized` has a sentence of its own
// for, so the gate in this package's tests can hold them to the authority
// table's reasons in both directions.
func UnauthorizedReasons() []string { return slices.Sorted(maps.Keys(refusals)) }

// GrantCures reports whether `unauthorized` reads the grants beside reason as a
// way past the rule, so the gate in this package's tests can hold the table to
// internal/authz's own partition of the reasons.
func GrantCures(reason string) bool { return refusals[reason].grantCures }
