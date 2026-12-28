package seataccess

import "github.com/crewlet/crewlet/internal/config"

// GrantTerms is how an agent reads one lane's grants, in the vendor's own
// terms: what the vendor answers a call the credential lacks a permission for,
// what a grant names, and what its scope entries are. A seat's access note and
// the question a request asks a person are written from it, so neither names a
// vendor itself.
type GrantTerms struct {
	// Refusal is the vendor's answer to a missing permission, as an agent
	// meets it: `403 "request is not authorized"`.
	Refusal string

	// Permission is what a grant names, with an example: "a permission
	// group, such as `Origin Write`".
	Permission string

	// Scope is what a scope entry is and what none means; empty where a
	// grant takes no scope.
	Scope string

	// Whole is where a scoped grant naming no entry applies ("every zone the
	// company's agents reach", "its own projects"), and Account where one on
	// the whole connection does ("the account", "the Organization").
	Whole, Account string
}

// GrantTermsOf is lane's [GrantTerms] for c, whose connections have what their
// modules say; zero for a lane that takes no grants or that has no vendor here.
func GrantTermsOf(c *config.Company, lane Lane) GrantTerms {
	v, ok := VendorOf(c, lane.Kind())
	if !ok {
		return GrantTerms{}
	}
	spec, ok := v.Catalog().Lane(lane)
	if !ok || !spec.Grants {
		return GrantTerms{}
	}
	return spec.GrantTerms
}
