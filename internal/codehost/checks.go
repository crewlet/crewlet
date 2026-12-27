package codehost

import (
	"cmp"
	"slices"
	"strings"
)

// Required is a check that a branch requires before a merge.
type Required struct {
	Name string `json:"name" untrusted:"name"`

	// By is who has to report it, as the host names them, and empty for anybody.
	By string `json:"by,omitempty"`
}

// Result is what a report says of a check.
type Result string

const (
	// Passed is a check that finished well.
	Passed Result = "passed"

	// Failed is one that finished in any other way.
	Failed Result = "failed"

	// Pending is one that has not finished.
	Pending Result = "pending"

	// Skipped is one that decided nothing. A host lets it stand as passed.
	Skipped Result = "skipped"
)

// Results is every result.
var Results = []Result{Passed, Failed, Pending, Skipped}

// Valid reports whether r is a result this build knows.
func (r Result) Valid() bool { return slices.Contains(Results, r) }

// Report is the newest word of one reporter on one check of one commit.
type Report struct {
	Name string `json:"name" untrusted:"name"`

	// By is who reported it, and empty where the host does not say.
	By     string `json:"by,omitempty"`
	Result Result `json:"result"`
}

// Unread is a kind of report the credential may not read, by the host's name for the
// permission that is missing. Unnamed is one whose reports do not say who made them.
type Unread struct {
	Needs   string `json:"needs"`
	Unnamed bool   `json:"unnamed,omitempty"`
}

// Checks are what a branch requires before a merge, and what was reported on one
// commit by anybody who is not an agent of the company's.
type Checks struct {
	Required []Required `json:"required"`

	// Unsaid is a branch whose requirements the credential may not read, which is not
	// a branch that has none.
	Unsaid bool `json:"unsaid,omitempty"`

	Reports []Report `json:"reports"`
	Unread  []Unread `json:"unread,omitempty"`
}

// Standing is how a check stands on a commit.
type Standing string

const (
	// CheckPassed is every reporter's word that it finished well or was skipped.
	CheckPassed Standing = "passed"

	// CheckFailed is one reporter's word that it failed.
	CheckFailed Standing = "failed"

	// CheckPending is one that somebody has not finished, and nobody saw fail.
	CheckPending Standing = "pending"

	// CheckMissing is one that nobody reported.
	CheckMissing Standing = "missing"

	// CheckUnread is one that somebody may have reported where the credential may not
	// look. Missing is a fact about the commit and unread one about the credential,
	// which only a person can change.
	CheckUnread Standing = "unread"

	// CheckInconclusive is one the company declared itself that a reporter skipped:
	// the host would let it pass, and the company's rule does not.
	CheckInconclusive Standing = "inconclusive"
)

// Standings is every one.
var Standings = []Standing{CheckPassed, CheckFailed, CheckPending, CheckMissing, CheckUnread, CheckInconclusive}

// Valid reports whether s is one this build knows.
func (s Standing) Valid() bool { return slices.Contains(Standings, s) }

// Check is one check as it stands on a commit.
type Check struct {
	Required

	// Declared is one the company's own rule requires, where the host may enforce
	// nothing.
	Declared bool     `json:"declared,omitempty"`
	Standing Standing `json:"standing"`

	// Unread is each permission that is missing to read who else reported it.
	Unread []string `json:"unread,omitempty"`
}

// Judge is how every check the branch requires stands, and every one of declared,
// which the company's own rule requires, sorted by name.
//
// A check passes only when EVERY reporter it takes says so, since a host blocks a
// merge on any of them. One that the host binds to a reporter takes no other's word.
// One that is declared takes a report only where the host says who made it, and only
// passed counts: the rule stands in for a host that enforces nothing, so what nobody
// signed, or nobody ran, proves nothing. A name that both require is two checks.
func (c Checks) Judge(declared []string) []Check {
	var checks []Check
	for _, r := range c.Required {
		checks = append(checks, Check{Required: r})
	}
	for _, name := range declared {
		checks = append(checks, Check{Required: Required{Name: name}, Declared: true})
	}
	checks = slices.DeleteFunc(checks, func(k Check) bool { return strings.TrimSpace(k.Name) == "" })
	slices.SortFunc(checks, func(a, b Check) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.By, b.By), compareBools(a.Declared, b.Declared))
	})
	checks = slices.CompactFunc(checks, func(a, b Check) bool { return a.Required == b.Required && a.Declared == b.Declared })
	for i := range checks {
		c.judge(&checks[i])
	}
	return checks
}

// judge is how k stands.
func (c Checks) judge(k *Check) {
	named := k.Declared || k.By != ""
	for _, u := range c.Unread {
		if !named || !u.Unnamed {
			k.Unread = append(k.Unread, u.Needs)
		}
	}
	said := map[Result]bool{}
	for _, r := range c.Reports {
		if r.Name == k.Name && (k.By == "" || r.By == k.By) && (!k.Declared || r.By != "") {
			said[r.Result] = true
		}
	}
	switch {
	case said[Failed]:
		k.Standing = CheckFailed
	case len(k.Unread) > 0:
		k.Standing = CheckUnread
	case k.Declared && said[Skipped]:
		k.Standing = CheckInconclusive
	case said[Pending]:
		k.Standing = CheckPending
	case said[Passed], said[Skipped]:
		k.Standing = CheckPassed
	default:
		k.Standing = CheckMissing
	}
}

// compareBools orders false before true.
func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}
