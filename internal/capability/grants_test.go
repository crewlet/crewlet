package capability_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/crewlet/crewlet/internal/aws" // registers a lane that takes grants
	"github.com/crewlet/crewlet/internal/capability"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	_ "github.com/crewlet/crewlet/internal/googlecloud" // registers a lane that takes grants
	_ "github.com/crewlet/crewlet/internal/scaleway"    // registers a lane that takes grants
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A SEAT IS TOLD THE GRANTS ITS CREDENTIAL HOLDS, each with where it applies,
// when it lapses and the one change it was asked for, and how to ask for one
// more instead of asking a person to
// edit the token by hand; a grant stored and not held yet is not said. The
// grant arriving and leaving is told once each, and a baseline from before
// grants were told takes none of them as a change. Mutation: build the lines
// from the stored grants and an unapplied grant is told as held.
func TestASeatIsToldTheGrantsItsCredentialHolds(t *testing.T) {
	t.Parallel()
	lapse := time.Date(2026, 11, 15, 18, 0, 0, 0, time.UTC)
	c := company()
	c.Roles[0].Integrations.Scaleway.Grants = []config.SeatGrant{
		{ID: "gaaaaaaaaaa", Permission: "SecretManagerFullAccess", Scope: []string{"11111111-1111-4111-8111-111111111111"}, ExpiresAt: config.SeatGrantLapseIn(fleettime.New(func() time.Time { return lapse }, nil), 0),
			Target: "api.example.com"},
		{ID: "gbbbbbbbbbb", Permission: "DomainsDNSFullAccess"},
	}
	in := input(c)
	scaleway := in.Observed[seataccess.LaneScaleway]
	scaleway.Grants = []seataccess.Grant{{Permission: "SecretManagerFullAccess", Scope: []string{"11111111-1111-4111-8111-111111111111"}}}
	in.Observed[seataccess.LaneScaleway] = scaleway
	now := capability.Take(in)
	text := capability.YourAccess(now, []string{toolname.RequestAccess})
	for _, want := range []string{
		"Beside it: SecretManagerFullAccess on 11111111-1111-4111-8111-111111111111 until 2026-11-15 18:00 UTC, for one change to api.example.com.",
		"When Scaleway refuses a call for a permission you lack (403 `permissions_denied`, or `AccessDenied` from Object Storage), ask for " +
			"that one permission with request_access",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Your access lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "DomainsDNSFullAccess") {
		t.Errorf("a grant the token does not hold yet was told:\n%s", text)
	}

	before := capability.Take(input(company()))
	var kinds []capability.ChangeKind
	for _, ch := range capability.Diff(before, now) {
		kinds = append(kinds, ch.Kind)
	}
	if !slices.Contains(kinds, capability.ChangeGrantAdded) {
		t.Errorf("changes %v, want the grant told as added", kinds)
	}
	var back []capability.ChangeKind
	for _, ch := range capability.Diff(now, before) {
		back = append(back, ch.Kind)
	}
	if !slices.Contains(back, capability.ChangeGrantRemoved) {
		t.Errorf("changes %v, want the grant told as removed", back)
	}
	old := before
	old.V = 3
	for _, ch := range capability.Diff(old, now) {
		if ch.Kind == capability.ChangeGrantAdded {
			t.Errorf("a baseline from before grants were told took one as a change: %+v", ch)
		}
	}
}

// "YOUR ACCESS" NAMES REQUEST_ACCESS ONLY TO A SEAT OFFERED IT, as a seat of a
// company running no Worklet is not: the way to more access, and to the one
// permission a vendor refused, is the tool where the seat holds it and a
// message to an administrator where it does not, read from the seat's offer,
// never from its snapshot.
//
// Mutation: name the tool whatever the offer, in the opening or in a lane's
// line, and this goes red.
func TestYourAccessNamesRequestAccessOnlyToASeatOfferedIt(t *testing.T) {
	t.Parallel()
	snap := capability.Take(input(company()))
	refused := "When Scaleway refuses a call for a permission you lack (403 `permissions_denied`, or `AccessDenied` from Object Storage), "
	for name, tc := range map[string]struct {
		offered []string
		named   bool
		want    []string
	}{
		"a seat offered it": {[]string{toolname.CommentOnWorkItem, toolname.RequestAccess}, true, []string{
			"the grant an administrator sets for you, whatever a vendor's own settings say: ask one for more with " +
				"`request_access`. This is current",
			refused + "ask for that one permission with request_access: `integration` is `scaleway`, `permission` is a permission set, " +
				"such as `KubernetesFullAccess`, or `ObjectStorageBucketsWrite` for a bucket's ACL, and `scope` project IDs, " +
				"else your own projects.",
		}},
		"a seat offered no request_access": {[]string{toolname.SubmitWork}, false, []string{
			"the grant an administrator sets for you, whatever a vendor's own settings say: ask one for more in a " +
				"message. This is current",
			refused + "ask an administrator for that one permission in a message; never ask a person to " +
				"change your credential at Scaleway by hand.",
		}},
	} {
		text := capability.YourAccess(snap, tc.offered)
		if strings.Contains(text, toolname.RequestAccess) != tc.named {
			t.Errorf("%s: names %s: %v, want %v:\n%s", name, toolname.RequestAccess, !tc.named, tc.named, text)
		}
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: Your access lacks %q:\n%s", name, want, text)
			}
		}
	}
}

// A SEAT IS TOLD EACH OF ITS LANES IN THAT VENDOR'S OWN WORDS: what refuses a
// missing permission, what a grant names and what its scope is, so an agent
// refused at any of them knows to ask, and in what terms.
//
// Mutation: write one vendor's words into the sentence, or leave a term out,
// and the others go unnamed.
func TestYourAccessSpeaksEachGrantLanesOwnWords(t *testing.T) {
	t.Parallel()
	lanes := seataccess.GrantLanes(nil)
	if len(lanes) < 3 {
		t.Fatalf("grant lanes %v, want Scaleway, AWS and Google Cloud", lanes)
	}
	for _, lane := range lanes {
		terms := seataccess.GrantTermsOf(nil, lane)
		text := capability.YourAccess(capability.Snapshot{Integrations: []capability.Integration{
			{Kind: string(lane.Kind()), Lane: string(lane), On: true}}}, []string{toolname.RequestAccess})
		for _, want := range []string{terms.Refusal, terms.Permission, terms.Scope} {
			if !strings.Contains(text, want) {
				t.Errorf("a seat with %s is not told %q:\n%s", lane, want, text)
			}
		}
	}
}
