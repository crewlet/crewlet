package email_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/iam"
)

// AN AGENT'S ADDRESS IS ITS HANDLE AT THE COMPANY'S DOMAIN, the domain in lower case as
// every other part of the engine's email writes it, and what is no handle or no domain
// gives no address rather than one that leads somewhere else.
//
// Mutation: put the two together without reading them, and every refusal goes green.
func TestAnAgentsAddressIsItsHandleAtTheCompanysDomain(t *testing.T) {
	t.Parallel()
	got, err := email.Address("backend-dev", "Agents.Example.com")
	if err != nil || got.String() != "backend-dev@agents.example.com" {
		t.Errorf("the address = %q (%v), want backend-dev@agents.example.com", got, err)
	}
	for _, tc := range [][2]string{{"", "agents.example.com"}, {"maya", ""}, {"maya", "localhost"},
		{"maya@example.com", "agents.example.com"}, {"maya", "x@example.com"}, {"maya hall", "agents.example.com"}} {
		if got, err := email.Address(tc[0], tc[1]); !errors.Is(err, mailtext.ErrAddress) || !got.IsZero() {
			t.Errorf("Address(%q, %q) = %q (%v), want it refused", tc[0], tc[1], got, err)
		}
	}
}

// EVERY HANDLE HAS AN ADDRESS AT EVERY DOMAIN A COMPANY MAY SET, the longest of each
// included: a handle is at most what an address may have before its @, and a domain of
// one byte more leaves the longest handle without one.
//
// Mutation: raise [email.MaxDomain] by one, and the longest pair is refused.
func TestTheLongestHandleHasAnAddressAtTheLongestDomain(t *testing.T) {
	t.Parallel()
	if iam.MaxLogin != mailtext.MaxLocal {
		t.Fatalf("a handle may be %d bytes, and an address takes %d before its @", iam.MaxLogin, mailtext.MaxLocal)
	}
	handle := strings.Repeat("m", iam.MaxLogin)
	if !iam.ValidSeatHandle(handle) {
		t.Fatalf("%q is no handle, so this shows nothing", handle)
	}
	label := strings.Repeat("d", 60) + "."
	domain := strings.Repeat(label, 4)
	longest := domain[len(domain)-email.MaxDomain+len("com"):] + "com"
	if len(longest) != email.MaxDomain {
		t.Fatalf("the domain is %d bytes, want %d", len(longest), email.MaxDomain)
	}
	if _, err := email.Address(handle, longest); err != nil {
		t.Errorf("the longest handle has no address at the longest domain: %v", err)
	}
	if _, err := email.Address(handle, "d"+longest); err == nil {
		t.Error("a domain one byte longer gave an address no mail server takes")
	}
}

// THE NAMES NO AGENT MAY HAVE ARE HANDLES, as a chart writes them: one in another case, or
// with a sign no handle has, would hold nobody back.
func TestTheNamesNoAgentMayHaveAreHandles(t *testing.T) {
	t.Parallel()
	want := []string{"postmaster", "abuse", "mailer-daemon", "noreply", "engine"}
	if !slices.Equal(email.ReservedNames, want) {
		t.Errorf("the reserved names are %q, want %q", email.ReservedNames, want)
	}
	for _, name := range email.ReservedNames {
		if !iam.ValidSeatHandle(name) || !email.Reserved(name) {
			t.Errorf("%q is no handle, or is not reserved", name)
		}
	}
	for _, name := range []string{"", "maya", "engineer", "post-master"} {
		if email.Reserved(name) {
			t.Errorf("%q is reserved, and no rule wants it", name)
		}
	}
}
