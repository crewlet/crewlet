package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notice"
)

// The engine's callback before and after its address moved.
const (
	movedFrom = "https://old-tunnel.example.com/webhooks/mcp-oauth"
	movedTo   = "https://crewlet.example.com/webhooks/mcp-oauth"
)

// A GRANT KEEPS THE REDIRECT ITS SIGN-IN CAME BACK THROUGH, in either family:
// the only proof of what a client a person registered lists.
//
// Mutation: leave Redirect off the record CompleteSignIn writes, and both
// grants read "".
func TestAGrantKeepsTheRedirectItsSignInCameBackThrough(t *testing.T) {
	t.Parallel()
	v := newOAuthVendor(t)
	a, b := oauthNodes(t, v, "dcr")
	signIn(t, v, a, b)
	if got := mustGrant(t, a).Redirect; got != movedTo {
		t.Errorf("the MCP grant's redirect = %q, want %q", got, movedTo)
	}

	club := newClubVendor(t)
	ca, cb, _ := clubNodes(t, club)
	clubSignIn(t, club, ca, cb, "club")
	grant, found, err := ca.backends.Fleet.OAuthGrant(t.Context(), coord.IntegrationGrantFamily, "club")
	if err != nil || !found || grant.Redirect != movedTo {
		t.Errorf("the module's grant's redirect = %q (found %t, %v), want %q", grant.Redirect, found, err, movedTo)
	}
}

// THE REDIRECT NOTICE NAMES EXACTLY THE CLIENTS A PERSON REGISTERED WHOSE LAST
// SIGN-IN CAME BACK ELSEWHERE: an MCP server's own client; never a dcr, cimd or
// service identity's, a grant recorded without a redirect, a server turned off,
// or a grant made as another client than the one configured now. A client clears
// once it signs in through the new address, and the notice once none is left.
//
// Mutation: drop the client ID check on an MCP grant, and the list is wrong.
func TestTheRedirectNoticeNamesEveryRegisteredClientSignedInElsewhere(t *testing.T) {
	t.Parallel()
	company := companyFor(t, `
name: Acme
mcp_servers:
  - name: own-stale
    transport: http
    url: https://own-stale.example.com/mcp
    oauth: {client: own, client_id: own-stale-client}
  - name: own-current
    transport: http
    url: https://own-current.example.com/mcp
    oauth: {client: own, client_id: own-current-client}
  - name: own-unrecorded
    transport: http
    url: https://own-unrecorded.example.com/mcp
    oauth: {client: own, client_id: own-unrecorded-client}
  - name: own-off
    transport: http
    url: https://own-off.example.com/mcp
    enabled: false
    oauth: {client: own, client_id: own-off-client}
  - name: own-replaced
    transport: http
    url: https://own-replaced.example.com/mcp
    oauth: {client: own, client_id: own-replaced-client}
  - name: by-dcr
    transport: http
    url: https://by-dcr.example.com/mcp
    oauth: {client: dcr}
  - name: by-cimd
    transport: http
    url: https://by-cimd.example.com/mcp
    oauth: {client: cimd}
  - name: service
    transport: http
    url: https://service.example.com/mcp
    oauth: {grant: client_credentials, client_id: service-client, client_secret: "${SERVICE_SECRET}"}
`)
	fleet := coordmem.NewFleet()
	e := &Engine{backends: &Backends{Fleet: fleet}, webhookBase: "https://crewlet.example.com"}
	e.epoch.current.Store(company)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	mcp := coord.MCPGrantFamily
	put := func(name, client, id, redirect string, when time.Time) {
		t.Helper()
		g := coord.OAuthGrant{Name: name, Grant: uuid.New(), Client: client, ClientID: id,
			Issuer: "https://issuer.example.com", Resource: "https://" + name + ".example.com/mcp",
			Redirect: redirect, By: "jane.doe", ByKind: iam.ActorHuman, At: when}
		if held, found, err := fleet.OAuthGrant(t.Context(), mcp, name); err != nil {
			t.Fatal(err)
		} else if found {
			g.Version = held.Version
			if _, wrote, err := fleet.UpdateOAuthGrant(t.Context(), mcp, g); err != nil || !wrote {
				t.Fatalf("update %s: %t, %v", name, wrote, err)
			}
			return
		}
		if _, created, err := fleet.CreateOAuthGrant(t.Context(), mcp, g); err != nil || !created {
			t.Fatalf("create %s: %t, %v", name, created, err)
		}
	}
	put("own-stale", "own", "own-stale-client", movedFrom, at)
	put("own-current", "own", "own-current-client", movedTo, at)
	put("own-unrecorded", "own", "own-unrecorded-client", "", at)
	put("own-off", "own", "own-off-client", movedFrom, at)
	put("own-replaced", "own", "an-earlier-client", movedFrom, at)
	put("by-dcr", "dcr", "registered-client", movedFrom, at)
	put("by-cimd", "cimd", "https://old-tunnel.example.com/webhooks/mcp-oauth/client-metadata.json",
		movedFrom, at)
	put("service", "own", "service-client", movedFrom, at)

	read := func() []notice.Notice {
		t.Helper()
		clients, err := e.RegisteredClients(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return notice.FromRedirects(e.CallbackURL(), clients)
	}
	got := read()
	if len(got) != 1 || got[0].Redirect == nil || got[0].Redirect.URI != movedTo {
		t.Fatalf("the notices are %+v, want one naming %s", got, movedTo)
	}
	want := []notice.RegisteredClient{
		{Vendor: notice.VendorMCP, ID: "own-stale-client", Label: "own-stale",
			Uses: []notice.ClientUse{{Name: "own-stale", Title: "own-stale"}}, Redirect: movedFrom, At: at},
	}
	if !slices.EqualFunc(got[0].Redirect.Clients, want, equalClient) {
		t.Errorf("the stale clients are\n%+v\nwant\n%+v", got[0].Redirect.Clients, want)
	}
	if got[0].Title != "Add the new redirect URI to 1 OAuth client" {
		t.Errorf("the title is %q", got[0].Title)
	}

	put("own-stale", "own", "own-stale-client", movedTo, at.Add(time.Hour))
	if got := read(); len(got) != 0 {
		t.Errorf("with every client signed in through %s the notices are %+v, want none", movedTo, got)
	}
}

func equalClient(a, b notice.RegisteredClient) bool {
	return a.Vendor == b.Vendor && a.ID == b.ID && a.Label == b.Label && slices.Equal(a.Uses, b.Uses) &&
		a.Redirect == b.Redirect && a.At.Equal(b.At)
}

// THE APP A MODULE'S SIGN-IN IS MADE AS is a client that a person registered: once the
// engine's address moved, its page is named, once for all that sign in as it, the one
// last signed in first, until any of them signs in through the new address.
//
// Mutation: read a shared app's first grant instead of its newest, and it is named still.
func TestTheRedirectNoticeNamesAModulesApp(t *testing.T) {
	t.Parallel()
	v := newClubVendor(t)
	a, b, clock := clubNodes(t, v)
	if clients, err := a.RegisteredClients(t.Context()); err != nil || len(clients) != 0 {
		t.Fatalf("before anybody signed in the clients are %+v, %v", clients, err)
	}
	clubSignIn(t, v, a, b, "club")
	clock.advance(time.Minute)
	clubSignIn(t, v, a, b, "club_shop")
	clients, err := a.RegisteredClients(t.Context())
	want := []notice.ClientUse{{Name: "club_shop", Title: "Acme Club Shop"}, {Name: "club", Title: "Acme Club"}}
	if err != nil || len(clients) != 1 || clients[0].Vendor != notice.VendorModule || clients[0].ID != "crewlet" ||
		clients[0].Label != "Acme Club" || clients[0].Redirect != a.CallbackURL() || !slices.Equal(clients[0].Uses, want) {
		t.Errorf("the clients are %+v, %v", clients, err)
	}
	stale := func() int {
		t.Helper()
		clients, err := a.RegisteredClients(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, no := range notice.FromRedirects(a.CallbackURL(), clients) {
			n += len(no.Redirect.Clients)
		}
		return n
	}
	for _, e := range []*Engine{a, b} {
		e.webhookBase, e.externalBase = "https://moved.example.com", "https://moved.example.com"
	}
	if n := stale(); n != 1 {
		t.Errorf("after the address moved %d apps are named, want the one", n)
	}
	clock.advance(time.Minute)
	clubSignIn(t, v, a, b, "club")
	if n := stale(); n != 0 {
		t.Errorf("after a sign-in through the new address %d apps are named", n)
	}
}

// ONE CLIENT ID AT TWO ISSUERS IS TWO CLIENTS: each issuer keeps its own list of
// redirects, so a sign-in through the new address at one says nothing of the other.
//
// Mutation: tell clients apart by their ID alone, and the second is never named.
func TestOneClientIDAtTwoIssuersIsTwoClients(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	got := sharedClients([]clientSignIn{
		{use: notice.ClientUse{Name: "club"}, id: "crewlet", issuer: "https://club.example.com"},
		{use: notice.ClientUse{Name: "club_eu"}, id: "crewlet", issuer: "https://eu.club.example.com"},
	}, map[string]coord.OAuthGrant{
		"club":    {ClientID: "crewlet", Redirect: movedTo, At: at.Add(time.Hour)},
		"club_eu": {ClientID: "crewlet", Redirect: movedFrom, At: at},
	})
	if len(got) != 2 || got[0].Redirect != movedTo || got[1].Redirect != movedFrom {
		t.Errorf("the clients are %+v, want each issuer's own", got)
	}
}
