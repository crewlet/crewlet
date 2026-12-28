package seataccess_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// googleCloudView is a Google Cloud offer: DNS Read in Read, Zone Settings Write in
// Configure, Origin Rules: Edit lacking at the connection.
func googleCloudView(readAt time.Time) seataccess.Options {
	return seataccess.Options{Lane: seataccess.LaneGoogleCloud, Live: true, ReadAt: readAt,
		Levels: []seataccess.Level{{ID: "read", Name: "Read"}, {ID: "operate", Name: "Operate"},
			{ID: "configure", Name: "Configure"}, {ID: "secure", Name: "Secure"}},
		Grants: []seataccess.GrantEntry{
			{ID: "DNS Read", Name: "DNS Read", Group: "Zone", ScopeKind: "zone", InLevel: "read"},
			{ID: "Origin Read", Name: "Origin Rules: Read", Group: "Zone", ScopeKind: "zone"},
			{ID: "Origin Write", Name: "Origin Rules: Edit", Group: "Zone", ScopeKind: "zone", Write: true,
				Unavailable: "The provisioner token does not hold Origin Rules: Edit",
				Missing:     []string{"Origin Rules: Edit"},
				ActionURL:   "https://console.cloud.google.com/iam-admin/iam"},
			{ID: "Workers Scripts Write", Name: "Workers Scripts Write", Group: "Account",
				ScopeKind: seataccess.GrantScopeAccount, Write: true},
			{ID: "Zone Settings Write", Name: "Zone Settings Write", Group: "Zone", ScopeKind: "zone",
				Write: true, InLevel: "configure"},
		},
		GrantScope: []string{"example.com", "example.org"},
		GrantWhole: "every zone the company's agents reach", GrantAccount: "the account"}
}

// googleCloudAnswer is one SRE on Google Cloud, as the access route answers it.
func googleCloudAnswer(offer seataccess.Options, want seataccess.Desired,
	have seataccess.Observed) seataccess.Answer {
	return seataccess.Answer{Kind: integration.KindGoogleCloud, Options: []seataccess.Options{offer},
		Seats: []seataccess.SeatAnswer{{Handle: "sre", Name: "Site Reliability Engineer",
			Lanes: map[seataccess.Lane]seataccess.LaneAnswer{seataccess.LaneGoogleCloud: {
				Desired: want, Observed: have, Tool: seataccess.ToolLive, Plan: []seataccess.Step{}}}}}}
}

// AN AGENT'S GRANTS, ITS OWN REQUESTS AND WHAT THE CONNECTION LACKS ARE WORDED.
// Mutation: drop the seat filter or the action URL and this fails.
func TestALaneViewSaysTheGrantsTheRequestsAndWhatTheConnectionLacks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	readAt := now.Add(-40 * time.Second)
	want := seataccess.Desired{Enabled: true, Level: "read", Grants: []seataccess.Grant{
		{ID: "gaaaaaaaaaa", Permission: "Workers Scripts Write", ExpiresAt: lapseAt(now.Add(2 * time.Hour)),
			GrantedBy: "Jane Founder", GrantedAt: now.Add(-2 * time.Hour), Reason: "deploy the route",
			Request: "zyxwv98765"},
		{ID: "gbbbbbbbbbb", Permission: "Origin Read", Scope: []string{"example.com"},
			GrantedBy: "Jane Founder", GrantedAt: now.Add(-time.Hour), Reason: "read the rules"},
	}}
	have := seataccess.Observed{Exists: true, Enabled: true, Level: "read", Grants: []seataccess.Grant{
		{Permission: "Workers Scripts Write"}}}
	asked := seataccess.GrantRequest{ID: "abcde12345", Kind: integration.KindGoogleCloud,
		Lane: seataccess.LaneGoogleCloud, Handle: "sre", Permission: "Origin Write",
		Scope: []string{"example.com"}, Hours: 4, Reason: "add the origin rule", Item: "ENG-58",
		Ask: "ada", AskedAt: now.Add(-10 * time.Minute)}
	other := asked
	other.ID, other.Handle, other.Permission = "fghij67890", "qa", "DNS Read"

	view, ok := seataccess.ViewOf(googleCloudAnswer(googleCloudView(readAt), want, have), "sre",
		seataccess.LaneGoogleCloud, seataccess.ViewQuery{Requests: []seataccess.GrantRequest{other, asked},
			Fleet: clockAt(now)})
	if !ok {
		t.Fatal("the agent's lane was not found")
	}
	for _, said := range []string{
		"Origin Rules: Read on example.com for good, granted by Jane Founder on 2026-11-15 " +
			"(not on its credential yet: the next sync adds it)",
		"Workers Scripts Write on the account until 2026-11-15 18:00 UTC, granted by Jane Founder " +
			"on 2026-11-15 for the agent's request zyxwv98765",
	} {
		if !strings.Contains(view.Grants, said) {
			t.Errorf("grants = %q\nwant it to say %q", view.Grants, said)
		}
	}
	if strings.Count(view.Grants, "; ") != 1 || strings.Contains(view.Grants, "zyxwv98765 (not") {
		t.Errorf("grants = %q, want two sentences and the held one not waiting on a sync", view.Grants)
	}
	wantRequest := "request abcde12345 asks for Origin Rules: Edit on example.com for 4 hours, on ENG-58 " +
		"on 2026-11-15; its question grants it with grant-rabcde12345-t (for 4 hours) or " +
		"grant-rabcde12345-p (for good)"
	if view.Requests != wantRequest {
		t.Errorf("requests = %q\nwant %q", view.Requests, wantRequest)
	}
	if view.Grantable != "Google Cloud offers 4 permissions beside this agent's level; the company's "+
		"connection lacks 1 of them" || !view.CatalogueReadAt.Equal(readAt) {
		t.Errorf("grantable = %q read at %v, want 4 beside the Read level, 1 lacking, read at %v",
			view.Grantable, view.CatalogueReadAt, readAt)
	}
	for _, said := range []string{
		"Workers Scripts Write (Account, changes things, in no level): the company's connection can grant it",
		"Origin Rules: Read (Zone, read-only, in no level): the company's connection can grant it",
		"Origin Rules: Edit (Zone, changes things, in no level): The provisioner token does not hold " +
			"Origin Rules: Edit; a person adds Origin Rules: Edit to the company's connection at " +
			"https://console.cloud.google.com/iam-admin/iam",
	} {
		if !strings.Contains(view.Permissions, said) {
			t.Errorf("permissions = %q\nwant it to say %q", view.Permissions, said)
		}
	}
	if strings.Contains(view.Requests+view.Permissions, "fghij67890") ||
		strings.Contains(view.Permissions, "Zone Settings") || strings.Contains(view.Permissions, "DNS Read") {
		t.Errorf("the view words a request of another agent or a permission nothing named: %q / %q",
			view.Requests, view.Permissions)
	}
}

// A LOOKUP FINDS A PERMISSION BY PART OF ITS NAME, judged for the level, and is
// bounded. Mutation: match the id only, or answer every match, and this fails.
func TestALookupFindsAPermissionByPartOfItsNameAndIsBounded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	want := seataccess.Desired{Enabled: true, Level: "read"}
	have := seataccess.Observed{Exists: true, Enabled: true, Level: "read"}
	view := func(t *testing.T, offer seataccess.Options, lookup string) seataccess.LaneView {
		t.Helper()
		v, ok := seataccess.ViewOf(googleCloudAnswer(offer, want, have), "sre", seataccess.LaneGoogleCloud,
			seataccess.ViewQuery{Lookup: lookup, Fleet: clockAt(now)})
		if !ok {
			t.Fatal("the agent's lane was not found")
		}
		return v
	}

	found := view(t, googleCloudView(now), "origin RULES")
	wantFound := []seataccess.LookupEntry{
		{ID: "Origin Read", Name: "Origin Rules: Read", Group: "Zone", Level: "No level", Grantable: "Yes"},
		{ID: "Origin Write", Name: "Origin Rules: Edit", Group: "Zone", Write: true, Level: "No level",
			Grantable: "The provisioner token does not hold Origin Rules: Edit",
			Missing:   "Origin Rules: Edit", ActionURL: "https://console.cloud.google.com/iam-admin/iam"},
	}
	if !slices.Equal(found.Lookup, wantFound) || found.LookupMore || found.LookupNote != "" {
		t.Errorf("lookup = %+v (more %v, note %q)\nwant %+v", found.Lookup, found.LookupMore,
			found.LookupNote, wantFound)
	}
	if found.Permissions != "" {
		t.Errorf("a lookup was worded into the agent's own permissions: %q", found.Permissions)
	}
	for lookup, level := range map[string]string{"zone settings": "Configure and above",
		"dns": "Already in this agent's level"} {
		if got := view(t, googleCloudView(now), lookup).Lookup; len(got) != 1 || got[0].Level != level {
			t.Errorf("lookup %q = %+v, want one entry held at %q", lookup, got, level)
		}
	}
	if none := view(t, googleCloudView(now), "billing"); len(none.Lookup) != 0 ||
		none.LookupNote != `No permission in Google Cloud's catalogue matches "billing"` {
		t.Errorf("lookup = %+v note %q, want the lookup said as matching nothing", none.Lookup, none.LookupNote)
	}

	many := googleCloudView(now)
	many.Grants = nil
	for i := range seataccess.MaxLookup + 8 {
		name := fmt.Sprintf("Thing %02d Read", i)
		many.Grants = append(many.Grants, seataccess.GrantEntry{ID: name, Name: name, Group: "Zone",
			ScopeKind: "zone"})
	}
	if bounded := view(t, many, "thing"); len(bounded.Lookup) != seataccess.MaxLookup || !bounded.LookupMore {
		t.Errorf("a broad lookup answered %d entries (more %v), want %d and more", len(bounded.Lookup),
			bounded.LookupMore, seataccess.MaxLookup)
	}
}

// A LAPSED GRANT IS SAID AS LAPSED, and an unread catalogue is never worded.
func TestALapsedGrantAndAnUnreadCatalogueAreSaidAsSuch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	want := seataccess.Desired{Enabled: true, Level: "read", Grants: []seataccess.Grant{
		{ID: "gaaaaaaaaaa", Permission: "Origin Read", ExpiresAt: lapseAt(now.Add(-time.Minute)),
			GrantedBy: "Jane Founder", GrantedAt: now.Add(-4 * time.Hour), Reason: "read the rules"}}}
	have := seataccess.Observed{Exists: true, Enabled: true, Level: "read",
		Grants: []seataccess.Grant{{Permission: "Origin Read"}}}
	unread := googleCloudView(time.Time{})
	unread.Grants = nil
	view, ok := seataccess.ViewOf(googleCloudAnswer(unread, want, have), "sre", seataccess.LaneGoogleCloud,
		seataccess.ViewQuery{Lookup: "origin", Fleet: clockAt(now)})
	if !ok {
		t.Fatal("the agent's lane was not found")
	}
	if view.Grants != "Origin Read on every zone the company's agents reach, lapsed at 2026-11-15 15:59 UTC, "+
		"granted by Jane Founder on 2026-11-15 (still on its credential until the next sync takes it off)" {
		t.Errorf("grants = %q", view.Grants)
	}
	if view.Grantable != "" || view.Permissions != "" || !view.CatalogueReadAt.IsZero() ||
		len(view.Lookup) != 0 {
		t.Errorf("an unread catalogue was worded: %q / %q / %v / %+v", view.Grantable, view.Permissions,
			view.CatalogueReadAt, view.Lookup)
	}
	if view.LookupNote != "Google Cloud's catalogue of single permissions could not be read just now" {
		t.Errorf("lookup note = %q, want the catalogue said as unread", view.LookupNote)
	}
}

// A REQUEST IS KEPT FOR ANY INTEGRATION AN AGENT HAS ACCESS AT, a module's connection
// as one of the engine's own, and read back as it was asked. One at a name that no
// connection may have, or at one integration's lane and another's kind, is neither.
//
// Mutation: hold the lane to the engine's own again, and no agent can ask for a
// permission at a module's.
func TestARequestIsKeptForAModulesConnectionToo(t *testing.T) {
	t.Parallel()
	requests, err := seataccess.NewCoordRequests(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	at := func(kind integration.Kind, lane seataccess.Lane) seataccess.GrantRequest {
		r := askedRequest("aaaaa11111", now)
		r.Kind, r.Lane = kind, lane
		return r
	}
	for lane, kind := range map[seataccess.Lane]integration.Kind{
		robots: robotsKind, "robots_eu": "robots_eu", seataccess.LaneSSH: integration.KindSSH,
		seataccess.LaneJira: integration.KindAtlassian,
	} {
		if err := requests.Put(t.Context(), at(kind, lane)); err != nil {
			t.Errorf("a request at %s was not kept: %v", lane, err)
			continue
		}
		if got, err := requests.Request(t.Context(), "aaaaa11111"); err != nil || got.Lane != lane || got.Kind != kind {
			t.Errorf("a request at %s was read back as %+v (%v)", lane, got, err)
		}
	}
	for lane, kind := range map[seataccess.Lane]integration.Kind{
		"": "", "Not a name": "Not a name", "robots": integration.KindSSH, seataccess.LaneSSH: robotsKind,
	} {
		if err := requests.Put(t.Context(), at(kind, lane)); err == nil {
			t.Errorf("a request at %q of %q was kept", lane, kind)
		}
	}
}

// THE OPEN REQUESTS ARE EVERY READABLE ONE STILL OPEN, OLDEST FIRST BY THE
// REGISTER'S STAMP: each asker's AskedAt here runs the other way, and orders
// nothing.
func TestTheOpenRequestsAreEveryOneStillOpen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	register := now
	fleet := memory.NewFleet()
	fleet.Clock = func() time.Time { return register }
	requests, err := seataccess.NewCoordRequests(fleet)
	if err != nil {
		t.Fatal(err)
	}
	for id, age := range map[string]time.Duration{"aaaaa11111": time.Hour, "bbbbb22222": 3 * time.Hour,
		"ccccc33333": seataccess.RequestTTL + time.Hour} {
		register = now.Add(-age)
		if err := requests.Put(t.Context(), askedRequest(id, now.Add(age))); err != nil {
			t.Fatal(err)
		}
	}
	if err := fleet.PutGrantRequest(t.Context(), "ddddd44444", []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	register = now
	open, err := requests.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || open[0].ID != "bbbbb22222" || open[1].ID != "aaaaa11111" {
		t.Fatalf("open = %+v, want the two within the month, oldest first", open)
	}
}

// A REQUEST LAPSES ON THE REGISTER'S CLOCK, NEVER ITS ASKER'S: an asker two
// hours behind wrote an AskedAt a month and an hour old when the register has
// held the request a month less an hour, so judging AskedAt would delete a
// request with an hour to run. It lapses at the month, to the instant.
func TestARequestLapsesOnTheRegistersClockNotItsAskers(t *testing.T) {
	t.Parallel()
	took := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	register := took
	fleet := memory.NewFleet()
	fleet.Clock = func() time.Time { return register }
	requests, err := seataccess.NewCoordRequests(fleet)
	if err != nil {
		t.Fatal(err)
	}
	if err := requests.Put(t.Context(), askedRequest("aaaaa11111", took.Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	held := func(when string, want bool) {
		t.Helper()
		open, err := requests.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if listed := len(open) == 1; listed != want {
			t.Errorf("%s: open = %+v, want it listed %v", when, open, want)
		}
		if err := requests.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := requests.Request(t.Context(), "aaaaa11111"); (err == nil) != want {
			t.Errorf("%s: after the sweep the request reads %v, want it kept %v", when, err, want)
		}
	}
	register = took.Add(seataccess.RequestTTL - time.Hour)
	held("a month less an hour on", true)
	register = took.Add(seataccess.RequestTTL - time.Nanosecond)
	held("a nanosecond short of the month", true)
	register = took.Add(seataccess.RequestTTL)
	held("the month on", false)
}

// A REGISTER CLOCK NOBODY COULD READ LAPSES NOTHING: the sweep, which deletes
// for good, deletes nothing, not even a request it cannot read, and the open
// requests are every readable one, the month-old included.
func TestAnUnreadRegisterClockLapsesNoRequest(t *testing.T) {
	t.Parallel()
	took := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	register := took
	fleet := memory.NewFleet()
	fleet.Clock = func() time.Time { return register }
	requests, err := seataccess.NewCoordRequests(unreadClock{fleet})
	if err != nil {
		t.Fatal(err)
	}
	if err := requests.Put(t.Context(), askedRequest("aaaaa11111", took)); err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutGrantRequest(t.Context(), "bbbbb22222", []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	register = took.Add(2 * seataccess.RequestTTL)
	if err := requests.Sweep(t.Context()); err == nil {
		t.Error("a sweep with no clock reading reported nothing wrong")
	}
	if listed, err := fleet.GrantRequests(t.Context()); err != nil || len(listed) != 2 {
		t.Fatalf("after a sweep with no clock reading the register holds %d requests (%v), want both",
			len(listed), err)
	}
	open, err := requests.Open(t.Context())
	if err != nil || len(open) != 1 || open[0].ID != "aaaaa11111" {
		t.Fatalf("open = %+v, %v; want the readable request, lapsed or not", open, err)
	}
}

// unreadClock is a register whose clock no read reaches.
type unreadClock struct{ *memory.Fleet }

func (unreadClock) StoreClock(context.Context, coord.BucketClock) (time.Time, error) {
	return time.Time{}, errors.New("the register's leader did not answer")
}

// askedRequest is a valid request asked at asked on its asker's clock.
func askedRequest(id string, asked time.Time) seataccess.GrantRequest {
	return seataccess.GrantRequest{ID: id, Kind: robotsKind, Lane: robots,
		Handle: "sre", Permission: "Origin Write", Hours: 4, Reason: "add the rule", Item: "ENG-58",
		Ask: "ada", AskedAt: asked}
}

// WHAT TO ADD AT THE VENDOR IS ONE STEP: each permission the connection lacks,
// once, at the catalogue's address; none where nothing is missing.
func TestWhatToAddAtTheVendorIsOneStepFromTheCatalogue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	want := seataccess.Desired{Enabled: true, Level: "read"}
	have := seataccess.Observed{Exists: true, Enabled: true, Level: "read"}
	asked := seataccess.GrantRequest{ID: "abcde12345", Kind: integration.KindGoogleCloud,
		Lane: seataccess.LaneGoogleCloud, Handle: "sre", Permission: "Origin Write", Hours: 4,
		Reason: "add the origin rule", Item: "ENG-58", Ask: "jane-founder", AskedAt: now}
	view, ok := seataccess.ViewOf(googleCloudAnswer(googleCloudView(now), want, have), "sre",
		seataccess.LaneGoogleCloud, seataccess.ViewQuery{Requests: []seataccess.GrantRequest{asked},
			Lookup: "origin", Fleet: clockAt(now)})
	if !ok {
		t.Fatal("the agent's lane was not found")
	}
	wantStep := &seataccess.VendorStep{Label: "Add to the company's connection at Google Cloud",
		Add: []string{"Origin Rules: Edit"}, URL: "https://console.cloud.google.com/iam-admin/iam"}
	if !reflect.DeepEqual(view.AtVendor, wantStep) {
		t.Errorf("at the vendor = %+v, want %+v", view.AtVendor, wantStep)
	}
	held, _ := seataccess.ViewOf(googleCloudAnswer(googleCloudView(now), want, have), "sre",
		seataccess.LaneGoogleCloud, seataccess.ViewQuery{Lookup: "workers", Fleet: clockAt(now)})
	if held.AtVendor != nil {
		t.Errorf("a step at the vendor for permissions the connection holds: %+v", held.AtVendor)
	}
}
