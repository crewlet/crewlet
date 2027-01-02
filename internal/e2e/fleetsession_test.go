package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PERSON'S SESSION IS THE FLEET'S, NOT THE NODE'S THAT MINTED IT.
//
// Only a fleet exercises what makes this work: every member signs and verifies
// under ONE keyring and resolves the cookie against its OWN identity estate,
// reached only through the identity log. In order: a Tier A token invites a
// person, who signs in on one member; THE SAME COOKIE reads on the other, which
// waits or answers 503 while catching up, never 401 (a browser throws the cookie
// away on it); a cookie WRITE there is AUTHORED BY THE PERSON; the socket opens
// with the deployment's Origin and a foreign one is refused; signing out
// everywhere reaches back to the minting member, and ends the browser she turned
// notifications on in; last, a member that lost its copy serves her through
// another. One start serves all phases, which stop at the first failure.
func TestASessionCrossesTheFleet(t *testing.T) {
	noParallel(t)
	c := startCluster(t, fleetSize)
	c.hydrated(t)
	minted, other := c.nodes[0], c.nodes[1]

	jane := newBrowser(t)
	if !t.Run("signs in on one member and is served on the other", func(t *testing.T) {
		signIn(t, minted, jane)
		servedElsewhere(t, other, jane)
		writesAsThePerson(t, other, jane)
	}) {
		return
	}
	if !t.Run("the socket opens on the other member for this deployment only", func(t *testing.T) {
		socketOpens(t, other, jane)
	}) {
		return
	}
	if !t.Run("a browser she is told on is the company's, whichever member kept it", func(t *testing.T) {
		toldOnEither(t, minted, other, jane)
	}) {
		return
	}
	if !t.Run("signing out everywhere reaches the member that minted the session", func(t *testing.T) {
		revokedEverywhere(t, minted, other, jane)
	}) {
		return
	}
	if !t.Run("and ends the browser she was told on", func(t *testing.T) {
		toldNoMore(t, minted, jane)
	}) {
		return
	}
	t.Run("a member whose copy is out of service serves her through another", func(t *testing.T) {
		servedWithoutACopy(t, minted, other, jane)
	})
}

// deploymentURL is where a browser reaches the fleet this suite stands up: one
// address for every member, as behind a load balancer.
//
// HTTPS, because that is every real deployment's shape — the engine behind a
// TLS-terminating proxy — and it is what decides the session cookie's name
// (`__Host-` prefixed) and the Origin every state change must carry. A test on
// plain http would exercise the name no production browser holds.
const deploymentURL = "https://crewlet.example.com"

// withSignIn gives a fleet member the deployment's address and a password
// sign-in, which is what a person needs to become a principal on it.
//
// A SECOND FACTOR IS OPTIONAL HERE, and said out loud. What this suite proves
// is that a session crosses the fleet; a required factor would put an
// enrolment in front of every case and prove nothing more about the crossing,
// and the factor's own flow is internal/api/authapi's subject. A deployment a
// browser reaches at a routable address has to acknowledge that posture to
// serve it, and so does this one, which is what keeps the file a
// configuration `crewlet validate` would accept with a port set.
func withSignIn(boot *config.Bootstrap) {
	boot.API.ExternalURL = deploymentURL
	withPasswordAlone(boot)
	boot.API.Auth.AcceptInsecure = true
}

// withPasswordAlone lets the company drop the second factor, as the golden
// company does ([companyDoc]); a node whose operator requires one refuses that
// document as a write.
func withPasswordAlone(boot *config.Bootstrap) {
	boot.API.Auth.Limits.SecondFactor = iam.SecondFactorOptional
}

// Who signs in, and what they are given.
const (
	janeAddress  = "jane@example.com"
	janeLogin    = "jane.doe"
	janePassword = "a-perfectly-fine-passphrase"

	// janeSeat is the company document's human seat, which the invitation
	// binds her to: a bound person writes AS their seat, which is the
	// attribution the write phase reads back.
	janeSeat = "founder"
)

// janeGrants are what the invitation confers: the tracker, to file work, and
// nothing else — the socket is the overview, which is everybody's — so no
// phase passes on a permission it did not ask for.
var janeGrants = []iam.Grant{iam.GrantWorklet}

// person is somebody this suite signs in: where their invitation is sent, the
// login, name and password they choose when they redeem it, the human seat the
// invitation binds them to, and what it confers.
//
// THE GRANTS ARE THE CASE'S OWN, never a fixture's default: a phase that passes
// on a permission it did not ask for certifies nothing about the one it did.
type person struct {
	address, login, name, password, seat string
	grants                               []iam.Grant
}

// jane is the fleet session case's person, holding [janeGrants].
var jane = person{
	address: janeAddress, login: janeLogin, name: "Jane Doe",
	password: janePassword, seat: janeSeat, grants: janeGrants,
}

// signIn invites Jane under the deployment's Tier A token, redeems the link
// and signs her in with her password, all on one member — which leaves her
// browser holding the session cookie that member minted. See [signInAs].
func signIn(t *testing.T, n *node, b *browser) {
	t.Helper()
	signInAs(t, n, b, jane)
}

// signInAs invites who under the deployment's Tier A token, onto their seat
// with their grants, redeems the link and signs them in with their password,
// all on one member — which leaves b holding the session cookie that member
// minted.
func signInAs(t *testing.T, n *node, b *browser, who person) {
	t.Helper()
	id, secret := invite(t, n, who)
	// A 202 IS DURABLE AND NOT YET HERE: the link opens on this member only
	// once it has applied the invitation, and a redemption before that is
	// refused as a link nobody issued.
	settle(t, "member "+n.id+" to apply the invitation", func() (bool, string) {
		row, err := n.engine.InvitationByID(t.Context(), id)
		return err == nil && row.ID == id, ""
	})
	if err := redeem(n, b, who, id, secret); err != nil {
		t.Fatal(err)
	}
	// WITH THE PASSWORD THEY CHOSE, which replaces the redemption's cookie
	// with one opened by the password route.
	passwordSignIn(t, n, b, who)
	if b.session() == "" {
		t.Fatalf("the sign-in set no %s cookie on a deployment at %s: %v",
			session.CookieName(deploymentURL), deploymentURL, b.cookies)
	}
}

// invite issues who's invitation, as `crewlet iam invite` does: under the
// deployment's own token, since the company has nobody in it who could. It
// answers the two halves of the link.
func invite(t *testing.T, n *node, who person) (id, secret string) {
	t.Helper()
	status, issued := tierA(t, n, http.MethodPost, "/iam/invitations", map[string]any{
		"email": who.address, "grants": who.grants,
		"seat": who.seat, "reason": "the end-to-end suite",
	})
	if status != http.StatusCreated && status != http.StatusAccepted {
		t.Fatalf("POST /iam/invitations answered %d: %v", status, issued)
	}
	link, _ := issued["url"].(string)
	rest, found := strings.CutPrefix(link, deploymentURL+"/dashboard#/invite/")
	id, secret, split := strings.Cut(rest, ".")
	if !found || !split || id == "" || secret == "" {
		t.Fatalf("the invitation's link %q is not the dashboard's invitation "+
			"screen on %s", link, deploymentURL)
	}
	return id, secret
}

// redeem takes who's invitation up, as the dashboard's invitation screen posts
// it: the id in the path, the secret in the body, from the deployment's origin.
//
// SAFE TO ASK AGAIN, though it carries no key: the engine publishes a
// redemption under an operation derived from the invitation, so none enrols
// somebody twice. One that landed and was answered "try again" has spent the
// link, so the next answers 410: after a try, that is left to the sign-in
// behind it, which only a redemption that landed lets through.
func redeem(n *node, b *browser, who person, id, secret string) error {
	b.t.Helper()
	tries := 0
	var status int
	var redeemed map[string]any
	insist(b.t.Context(), func() bool {
		tries++
		status, redeemed = b.send(n, http.MethodPost, auth.AuthInvitePrefix+id, map[string]any{
			"secret": secret, "login": who.login, "name": who.name, "password": who.password,
		})
		return tryAgain(status, redeemed)
	})
	switch {
	case status == http.StatusOK:
		return nil
	case status == http.StatusGone && tries > 1:
		b.t.Logf("redeeming %s's invitation answered %d at try %d: an earlier one may have landed",
			who.login, status, tries)
		return nil
	}
	return fmt.Errorf("redeeming %s's invitation answered %d: %v", who.login, status, redeemed)
}

// passwordSignIn signs who in with their password, each time a session of its
// own.
func passwordSignIn(t *testing.T, n *node, b *browser, who person) {
	t.Helper()
	status, opened := b.insisted(n, http.MethodPost, auth.PathAuthLogin, map[string]any{
		"login": who.login, "password": who.password,
	})
	if status != http.StatusOK || opened["status"] != "signed_in" {
		t.Fatalf("signing %s in answered %d: %v", who.login, status, opened)
	}
	if opened["login"] != who.login || opened["seat"] != who.seat {
		t.Fatalf("the sign-in opened a session for %v at seat %v, want %s at %s",
			opened["login"], opened["seat"], who.login, who.seat)
	}
}

// servedElsewhere presents the cookie to a member that learns the session only
// from the log, and waits for it to answer as Jane.
//
// NEVER 401 ON THE WAY, which is the whole of the behind-node rule: until this
// member applies the session's start record it serves the read on the bearer
// alone or answers 503, and a 401 would have a browser discard a cookie that
// is perfectly good one apply later.
func servedElsewhere(t *testing.T, n *node, b *browser) {
	t.Helper()
	// WHAT THE MEMBER SAID ON THE WAY, logged: whether it was still behind
	// when the cookie first arrived is the network's to decide, and a run
	// that never saw it behind exercised only the caught-up arm.
	var seen []string
	defer func() { t.Logf("member %s answered the cookie: %s", n.id, strings.Join(seen, ", ")) }()
	settle(t, "member "+n.id+" to serve the session as "+janeLogin, func() (bool, string) {
		status, who := b.send(n, http.MethodGet, auth.PathAuthSession, nil)
		if login, _ := who["login"].(string); login != "" {
			seen = append(seen, fmt.Sprintf("%d as %s", status, login))
		} else {
			seen = append(seen, fmt.Sprintf("%d naming nobody", status))
		}
		switch status {
		case http.StatusUnauthorized:
			return false, fmt.Sprintf("GET %s answered 401 on a member that had "+
				"not caught up with the session (%v): a browser reads that as "+
				"signed out and throws a good cookie away", auth.PathAuthSession, who)
		case http.StatusServiceUnavailable:
			return false, ""
		case http.StatusOK:
			// A BEHIND MEMBER SERVES THE BEARER ALONE, with no row to
			// name anybody: that is a read it may serve, and not yet
			// the answer this waits for.
			if who["login"] != janeLogin {
				return false, ""
			}
			if who["seat"] != janeSeat || !grantsAre(who["grants"], janeGrants) {
				return false, fmt.Sprintf("the session reads as %v at seat %v "+
					"holding %v, want %s at %s holding %v", who["login"],
					who["seat"], who["grants"], janeLogin, janeSeat, janeGrants)
			}
			return true, ""
		}
		return false, fmt.Sprintf("GET %s answered %d: %v", auth.PathAuthSession,
			status, who)
	})
}

// writesAsThePerson files a work item through the cookie on the member that did
// not mint it, and reads back who the record says wrote it.
//
// AS THEIR SEAT, OF THE HUMAN KIND, THROUGH THEIR SESSION: a person bound to a
// seat acts as it, the kind is what tells a colleague's edit from an agent's
// and an operator's, and the credential column is what says which sign-in it
// came through. Read back from this member's own rows, because the write's
// answer is a receipt and the record is what every board renders.
func writesAsThePerson(t *testing.T, n *node, b *browser) {
	t.Helper()
	// ONE KEY FOR EVERY ATTEMPT, because a 503 from a member still catching
	// up with the session may be retried and a retry must be the same
	// operation rather than a second item — minted in the engine's grammar,
	// as every client that keys a write mints one, since the surface refuses
	// a key that carries no instant.
	key := statelog.NewOpID(time.Now(), "")
	var filed map[string]any
	settle(t, "member "+n.id+" to take a write through the cookie", func() (bool, string) {
		status, body := b.sendKeyed(n, http.MethodPost, "/worklet/items", key, map[string]any{
			"title": "file the fleet session case", "project": "ENG",
		})
		switch status {
		case http.StatusOK, http.StatusAccepted:
			filed = body
			return true, ""
		case http.StatusServiceUnavailable:
			return false, ""
		}
		return false, fmt.Sprintf("POST /worklet/items through the cookie answered "+
			"%d: %v", status, body)
	})
	item, _ := filed["key"].(string)
	if item == "" {
		t.Fatalf("the write answered no work item key: %v", filed)
	}

	var change worklet.HistoryEntry
	settle(t, "member "+n.id+" to apply "+item, func() (bool, string) {
		detail, err := n.engine.Tracker().Task(t.Context(), item,
			worklet.DetailWants{History: true},
			statelog.Freshness{Level: statelog.ReadSession})
		if err != nil || len(detail.History) == 0 {
			return false, ""
		}
		change = detail.History[len(detail.History)-1]
		return true, ""
	})
	if change.Actor != janeSeat || change.ActorKind != worklet.AuthorHuman ||
		!strings.HasPrefix(change.OperatorID, iam.SessionPrefix) {
		t.Errorf("%s is written as %q (%s) through %q, want Jane's seat %q as a "+
			"human, through her session", item, change.Actor, change.ActorKind,
			change.OperatorID, janeSeat)
	}
}

// socketOpens dials the live socket with the cookie on a member that did not
// mint it, and then the same handshake from another site.
//
// THE HANDSHAKE IS A GET, so the cross-site rule every write meets would pass
// it as a read — and a browser attaches the session cookie to a hostile page's
// handshake exactly as it does to the dashboard's. So the socket judges the
// Origin itself, by the writes' rule, and the second dial is what says it did.
func socketOpens(t *testing.T, n *node, b *browser) {
	t.Helper()
	conn, res, err := b.dial(t, n, deploymentURL)
	if err != nil {
		t.Fatalf("the socket refused the session cookie from %s: %v (%s)",
			deploymentURL, err, answered(res))
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	// The snapshot carries the whole roster and more than the default cap.
	conn.SetReadLimit(8 << 20)
	read, cancel := context.WithTimeout(t.Context(), waitBudget)
	defer cancel()
	for {
		_, raw, err := conn.Read(read)
		if err != nil {
			t.Fatalf("the socket opened and never delivered its snapshot: %v", err)
		}
		var frame struct {
			Kind stream.Kind `json:"kind"`
		}
		if json.Unmarshal(raw, &frame) == nil && frame.Kind == stream.KindSnapshot {
			break
		}
	}

	const elsewhere = "https://elsewhere.example.net"
	foreign, res, err := b.dial(t, n, elsewhere)
	if err == nil {
		_ = foreign.Close(websocket.StatusNormalClosure, "")
		t.Fatalf("a handshake from %s carrying the session cookie opened the "+
			"socket: any page Jane visits could read the company's state as her",
			elsewhere)
	}
	if res == nil || res.StatusCode != http.StatusForbidden ||
		refusalCode(res) != string(httpjson.CodeCSRFOrigin) {
		t.Errorf("a handshake from %s was refused with %s, want 403 %s",
			elsewhere, answered(res), httpjson.CodeCSRFOrigin)
	}
}

// revokedEverywhere signs out everywhere on one member and waits for the cookie
// it ended to be refused on the member that minted it.
//
// THE COOKIE IS A COPY taken before the sign-out, as a browser left open on
// another machine holds it: a revocation is FOR every other copy. The minting
// member learns the revocation epoch only from the log, so until it applies
// the record it serves the copy; the bound is the one every record here has.
//
// AND THE TAB LEFT OPEN THERE CLOSES. A socket is authenticated at its
// handshake, so only the record that ended its session ends it, heard from the
// member's identity applier; the API then closes the socket `4401`.
func revokedEverywhere(t *testing.T, minted, other *node, b *browser) {
	t.Helper()
	elsewhere := b.copy()
	// THE CONTROL: the copy is live on the minting member before the
	// sign-out, so a 401 below is the revocation's and not a cookie that
	// never worked there.
	if status, who := elsewhere.send(minted, http.MethodGet, auth.PathAuthSession, nil); status != http.StatusOK || who["login"] != janeLogin {
		t.Fatalf("before signing out, member %s answered the session %d: %v",
			minted.id, status, who)
	}
	tab := openTab(t, minted, elsewhere)

	status, body := b.send(other, http.MethodPost, "/auth/logout/all", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /auth/logout/all on member %s answered %d: %v",
			other.id, status, body)
	}
	if b.session() != "" {
		t.Errorf("signing out everywhere left the asking browser holding its " +
			"cookie")
	}

	for _, n := range []*node{minted, other} {
		settle(t, "member "+n.id+" to refuse the signed-out cookie", func() (bool, string) {
			status, who := elsewhere.send(n, http.MethodGet, auth.PathAuthSession, nil)
			switch status {
			case http.StatusUnauthorized:
				return true, ""
			case http.StatusOK, http.StatusServiceUnavailable:
				return false, ""
			}
			return false, fmt.Sprintf("the signed-out cookie answered %d: %v",
				status, who)
		})
	}
	if got := <-tab; got != stream.CloseUnauthenticated {
		t.Errorf("the tab left open on member %s closed %d after signing out "+
			"everywhere, want %d", minted.id, got, stream.CloseUnauthenticated)
	}
}

// toldOnEither turns notifications on in Jane's browser through one member and
// lists it on the other.
//
// ONE KEY FOR THE COMPANY: a browser subscribes once, under the key the member it
// loaded from answered, and its push service refuses what any other key signed, so
// members with a key each would tell her of nothing. STATED, NOT PRESSED, on the
// proof her sign-in just gave: a press sends her push service a message, and this
// suite dials nobody.
func toldOnEither(t *testing.T, minted, other *node, b *browser) {
	t.Helper()
	var keys []string
	for _, n := range []*node{minted, other} {
		status, held := asked(t, n, b, http.MethodGet, nil)
		if status != http.StatusOK || held["available"] != true {
			t.Fatalf("GET %s on member %s answered %d: %v", authapi.PathAuthPush, n.id, status, held)
		}
		keys = append(keys, fmt.Sprint(held["server_key"]))
	}
	if keys[0] != keys[1] {
		t.Fatalf("the members answer the push keys %v, and a browser takes messages under one", keys)
	}
	told := webpushtest.NewBrowser(t, "https://push.example.net/jane")
	status, kept := asked(t, other, b, http.MethodPost, map[string]any{
		"endpoint": told.Endpoint, "p256dh": told.P256dh, "auth": told.Auth, "server_key": keys[0],
		"groups": []string{"needs_you"},
	})
	if status != http.StatusOK || kept["on"] != true {
		t.Fatalf("member %s answered her browser %d: %v", other.id, status, kept)
	}
	if told := toldOn(t, minted, b); !slices.Equal(told, []any{kept["id"]}) {
		t.Errorf("member %s lists %v, want the browser member %s kept", minted.id, told, other.id)
	}
}

// toldNoMore signs Jane in again after she signed out everywhere, and finds her
// told on nothing: what ended the session a browser was added from ended it too.
func toldNoMore(t *testing.T, n *node, b *browser) {
	t.Helper()
	signInAgain(t, n, b)
	if told := toldOn(t, n, b); len(told) != 0 {
		t.Errorf("signed out everywhere, she is still told on %v", told)
	}
}

// signInAgain opens one more session of Jane's in b, by her password.
func signInAgain(t *testing.T, n *node, b *browser) {
	t.Helper()
	passwordSignIn(t, n, b, jane)
}

// signOut ends the one session b holds, on n.
func signOut(t *testing.T, n *node, b *browser) {
	t.Helper()
	if status, body := b.send(n, http.MethodPost, auth.PathAuthLogout, nil); status >= 300 {
		t.Fatalf("POST %s on member %s answered %d: %v", auth.PathAuthLogout, n.id, status, body)
	}
}

// servedWithoutACopy takes one member's replicated file away and presents it a
// session signed in on the other: it is served as Jane, never 401 on the way,
// though this member holds no row at all, and signing out on the other member
// ends it here, an open tab included.
//
// TWO SESSIONS, ENDED ONE AFTER THE OTHER, because the member also decides every
// tab once as its copy goes out, which may fall after the first sign-out. The
// first tab's close says that is over, so only the member's clock can close the
// second. Mutation: stop the clock in vouching.observe.
//
// THE FILE BY ITS PATH, since a directory in its place is the one thing the
// member cannot open or repair around. Last, for that reason.
func servedWithoutACopy(t *testing.T, minted, out *node, b *browser) {
	t.Helper()
	files := out.engine.Backends().Store
	path := files.ReplicatedFile()
	if err := files.CloseReplicated(); err != nil {
		t.Fatalf("close member %s's replicated file: %v", out.id, err)
	}
	if err := os.Rename(path, path+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	servedElsewhere(t, out, b)
	second := newBrowser(t)
	signInAgain(t, minted, second)
	servedElsewhere(t, out, second)
	listedOnIt(t, out, second)
	tab, secondTab, left := openTab(t, out, b), openTab(t, out, second), b.copy()

	signOut(t, minted, b)
	settle(t, "member "+out.id+" to refuse the signed-out cookie", func() (bool, string) {
		status, who := left.send(out, http.MethodGet, auth.PathAuthSession, nil)
		switch status {
		case http.StatusUnauthorized:
			return true, ""
		case http.StatusOK, http.StatusServiceUnavailable:
			return false, ""
		}
		return false, fmt.Sprintf("the signed-out cookie answered %d: %v", status, who)
	})
	// Bounded by each tab's own read ([openTab]), which answers -1 for one that
	// was never closed.
	if got := <-tab; got != stream.CloseUnauthenticated {
		t.Fatalf("the tab left open on member %s closed %d, want %d", out.id, got, stream.CloseUnauthenticated)
	}
	signOut(t, minted, second)
	if got := <-secondTab; got != stream.CloseUnauthenticated {
		t.Errorf("the second tab on member %s closed %d, want %d", out.id, got, stream.CloseUnauthenticated)
	}
	signedOutOnIt(t, minted, out)
}

// listedOnIt reads b's session among its person's on the member without a copy:
// it was opened after that copy went, so only another member's rows hold it.
//
// Mutation: read the people pages from this member's own rows, and none lists it.
func listedOnIt(t *testing.T, out *node, b *browser) {
	t.Helper()
	status, who := b.send(out, http.MethodGet, auth.PathAuthSession, nil)
	lineage, _ := who["lineage"].(string)
	if status != http.StatusOK || lineage == "" {
		t.Fatalf("GET %s on member %s answered %d: %v", auth.PathAuthSession, out.id, status, who)
	}
	// ASKED UNTIL IT LISTS HER, not once: this caller's token names no rows the
	// answer must hold ([engine.PeopleRows]), so the member that answers for this
	// one may lack the newest for a moment.
	listed := func(path, field, key, want string) (found map[string]any) {
		var last map[string]any
		defer func() {
			if found == nil {
				t.Logf("member %s last answered GET %s with %v", out.id, path, last)
			}
		}()
		settle(t, fmt.Sprintf("member %s to list %s %s in GET %s", out.id, key, want, path), func() (bool, string) {
			var status int
			switch status, last = tierA(t, out, http.MethodGet, path, nil); status {
			case http.StatusOK:
			case http.StatusServiceUnavailable:
				return false, ""
			default:
				return false, fmt.Sprintf("GET %s answered %d: %v", path, status, last)
			}
			rows, _ := last[field].([]any)
			for _, r := range rows {
				if row, _ := r.(map[string]any); row[key] == want {
					found = row
				}
			}
			return found != nil, ""
		})
		return found
	}
	person, _ := listed("/iam/people", "people", "login", janeLogin)["id"].(string)
	listed("/iam/people/"+person+"/sessions", "sessions", "lineage", lineage)
}

// signedOutOnIt signs out ON the member without a copy, each way there is: of
// the session it is asked with, of one it names, and of everything. Each session
// was opened after that copy went, so this member's own rows can end none of
// them, and each is over on the other member too, whose row it is.
//
// Mutation: write the three through this member's own writer, and none ends.
func signedOutOnIt(t *testing.T, minted, out *node) {
	t.Helper()
	opened := func() (*browser, string) {
		b := newBrowser(t)
		signInAgain(t, minted, b)
		servedElsewhere(t, out, b)
		status, who := b.send(out, http.MethodGet, auth.PathAuthSession, nil)
		lineage, _ := who["lineage"].(string)
		if status != http.StatusOK || lineage == "" {
			t.Fatalf("GET %s on member %s answered %d: %v", auth.PathAuthSession, out.id, status, who)
		}
		return b, lineage
	}
	over := func(what string, b *browser, tab <-chan websocket.StatusCode) {
		t.Helper()
		settle(t, "member "+minted.id+" to refuse a cookie after "+what, func() (bool, string) {
			status, _ := b.copy().send(minted, http.MethodGet, auth.PathAuthSession, nil)
			return status == http.StatusUnauthorized, ""
		})
		if got := <-tab; got != stream.CloseUnauthenticated {
			t.Errorf("after %s the tab on member %s closed %d, want %d", what, out.id, got, stream.CloseUnauthenticated)
		}
	}

	// ASKED UNTIL IT SAYS THE SESSION IS OVER: a member that can't reach the others
	// for a moment ends nothing and says so, with a 503 or in the session's own word.
	// EACH FROM A COPY of the cookie, which an answer clears whatever it says, and
	// which a revocation whose answer was lost has already ended.
	end := func(b *browser, path string) {
		t.Helper()
		repeat := false
		settle(t, "member "+out.id+" to end a session by POST "+path, func() (bool, string) {
			status, said := b.copy().send(out, http.MethodPost, path, nil)
			ended := repeat && status == http.StatusUnauthorized
			repeat = true
			switch {
			case ended:
				return true, ""
			case status == http.StatusOK:
				word, says := said["session"]
				return !says || word == string(authapi.SessionOver), ""
			case status == http.StatusServiceUnavailable:
				return false, ""
			}
			return false, fmt.Sprintf("POST %s on member %s answered %d: %v", path, out.id, status, said)
		})
	}

	leaving, _ := opened()
	tab := openTab(t, out, leaving)
	end(leaving, auth.PathAuthLogout)
	over("a sign-out", leaving, tab)

	staying, _ := opened()
	other, named := opened()
	tab = openTab(t, out, other)
	end(staying, auth.PathAuthLogout+"/"+named)
	over("ending it by name", other, tab)
	servedElsewhere(t, out, staying)

	tab = openTab(t, out, staying)
	end(staying, auth.PathAuthLogout+"/all")
	over("a sign-out everywhere", staying, tab)
}

// toldOn is the id of every browser one member lists as b's person's.
func toldOn(t *testing.T, n *node, b *browser) []any {
	t.Helper()
	status, held := asked(t, n, b, http.MethodGet, nil)
	devices, listed := held["devices"].([]any)
	if status != http.StatusOK || !listed {
		t.Fatalf("GET %s on member %s answered %d: %v", authapi.PathAuthPush, n.id, status, held)
	}
	ids := make([]any, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.(map[string]any)["id"])
	}
	return ids
}

// asked asks one member of b's person's devices until it answers. A member that
// cannot reach the fleet's records for a moment says so with a 503 and asks to be
// asked again, which the page does.
func asked(t *testing.T, n *node, b *browser, method string, body any) (status int, answer map[string]any) {
	t.Helper()
	settle(t, fmt.Sprintf("member %s to answer %s %s", n.id, method, authapi.PathAuthPush), func() (bool, string) {
		status, answer = b.send(n, method, authapi.PathAuthPush, body)
		return status != http.StatusServiceUnavailable, ""
	})
	return status, answer
}

// openTab opens the live socket on one member with this browser's cookie, reads
// its snapshot, and reports how it closes — reading every frame until then,
// as a tab does, for at most the suite's wait budget.
func openTab(t *testing.T, n *node, b *browser) <-chan websocket.StatusCode {
	t.Helper()
	conn, res, err := b.dial(t, n, deploymentURL)
	if err != nil {
		t.Fatalf("the socket refused the session cookie on member %s: %v (%s)",
			n.id, err, answered(res))
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	// The snapshot carries the whole roster and more than the default cap.
	conn.SetReadLimit(8 << 20)
	closed := make(chan websocket.StatusCode, 1)
	go func() {
		read, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), waitBudget)
		defer cancel()
		for {
			if _, _, err := conn.Read(read); err != nil {
				closed <- websocket.CloseStatus(err)
				return
			}
		}
	}()
	return closed
}

// browser is one person's browser, pointed at whichever member of a fleet each
// request is sent to — as a load balancer sends it.
//
// IT ATTACHES WHAT A BROWSER ATTACHES WITHOUT BEING ASKED, and those are the
// two things the engine's cookie rules read: every cookie the deployment set,
// on every request, and the deployment's own Origin on every request that is
// not a read. A cookie jar from net/http would not do: the deployment is
// https, its cookie is Secure, and a jar sends a Secure cookie to no member of
// a fleet served over plain loopback http — which is exactly where the
// TLS-terminating proxy it stands in for would have sent it.
type browser struct {
	t       *testing.T
	cookies map[string]string
}

func newBrowser(t *testing.T) *browser {
	return &browser{t: t, cookies: map[string]string{}}
}

// copy is another browser holding what this one holds now — the same cookie,
// left open somewhere else.
func (b *browser) copy() *browser {
	out := newBrowser(b.t)
	for name, value := range b.cookies {
		out.cookies[name] = value
	}
	return out
}

// session is the session cookie this browser holds, or "".
func (b *browser) session() string {
	return b.cookies[session.CookieName(deploymentURL)]
}

// send makes one request to one member and answers its status and decoded
// body, keeping every cookie the answer set and dropping every one it cleared.
func (b *browser) send(n *node, method, path string, body any) (int, map[string]any) {
	return b.sendKeyed(n, method, path, "", body)
}

// insisted is [browser.send] for a request the case needs served and that is
// safe to make twice, made again while the node asks for that ([insist]).
func (b *browser) insisted(n *node, method, path string, body any) (status int, answer map[string]any) {
	b.t.Helper()
	insist(b.t.Context(), func() bool {
		status, answer = b.send(n, method, path, body)
		return tryAgain(status, answer)
	})
	return status, answer
}

// sendKeyed is [browser.send] under an operation key, which is what makes a
// retried write the same write.
func (b *browser) sendKeyed(n *node, method, path, key string, body any) (int, map[string]any) {
	b.t.Helper()
	status, raw := b.sendRaw(n, method, path, key, body)
	return status, decoded(b.t, bytes.NewReader(raw))
}

// sendRaw is [browser.sendKeyed] answering the body byte for byte, for a case
// that has to hand the engine's own bytes to the dashboard's client.
func (b *browser) sendRaw(n *node, method, path, key string, body any) (int, []byte) {
	b.t.Helper()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			b.t.Fatalf("encode the body for %s %s: %v", method, path, err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(b.t.Context(), method, n.server.URL+path, payload)
	if err != nil {
		b.t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if !auth.IsRead(method) {
		req.Header.Set("Origin", deploymentURL)
	}
	if key != "" {
		req.Header.Set(opkey.Header, key)
	}
	for _, c := range b.jar() {
		req.AddCookie(c)
	}
	res, err := n.server.Client().Do(req)
	if err != nil {
		b.t.Fatalf("%s %s on member %s: %v", method, path, n.id, err)
	}
	defer res.Body.Close()
	b.keep(res.Cookies())
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatalf("%s %s on member %s: read the answer: %v", method, path, n.id, err)
	}
	return res.StatusCode, raw
}

// dial opens the live socket on one member, presenting this browser's cookies
// and the given Origin — the deployment's own, or another site's.
func (b *browser) dial(t *testing.T, n *node, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{"Origin": {origin}}
	for _, c := range b.jar() {
		header.Add("Cookie", c.String())
	}
	target := "ws" + strings.TrimPrefix(n.server.URL, "http") + auth.SocketPath
	return websocket.Dial(t.Context(), target, &websocket.DialOptions{
		HTTPClient: n.server.Client(), HTTPHeader: header,
	})
}

// jar is what this browser attaches, in a stable order.
func (b *browser) jar() []*http.Cookie {
	names := make([]string, 0, len(b.cookies))
	for name := range b.cookies {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]*http.Cookie, 0, len(names))
	for _, name := range names {
		out = append(out, &http.Cookie{Name: name, Value: b.cookies[name]})
	}
	return out
}

// keep applies what an answer said about cookies: a value is set, a deletion
// — an expiry in the past or a negative max-age — removes it.
func (b *browser) keep(set []*http.Cookie) {
	now := time.Now()
	for _, c := range set {
		if c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(now)) {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
	}
}

// tierA makes one request to one member as the deployment's own Tier A token —
// a script, not a browser: no cookie and no Origin.
//
// A WRITE IS INSISTED ON ([insist]), under one key of its own. A read is made
// once: the cases that read this way poll already.
func tierA(t *testing.T, n *node, method, path string, body any) (status int, answer map[string]any) {
	t.Helper()
	if auth.IsRead(method) {
		return tierAUnder(t, n, method, path, "", body)
	}
	key := newOpKey()
	insist(t.Context(), func() bool {
		status, answer = tierAUnder(t, n, method, path, key, body)
		return tryAgain(status, answer)
	})
	return status, answer
}

// tierAUnder is one request of [tierA]'s, under key where it has one.
func tierAUnder(t *testing.T, n *node, method, path, key string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body for %s %s: %v", method, path, err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, n.server.URL+path,
		bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(opkey.Header, key)
	}
	res, err := n.server.Client().Do(present(req))
	if err != nil {
		t.Fatalf("%s %s on member %s: %v", method, path, n.id, err)
	}
	defer res.Body.Close()
	return res.StatusCode, decoded(t, res.Body)
}

// decoded is a JSON answer's body, or an empty one for an answer with none.
func decoded(t *testing.T, r io.Reader) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{"raw": string(raw)}
	}
	return out
}

// refusalCode is the envelope's code on a refused handshake, whose body the
// socket library keeps the first kilobyte of.
func refusalCode(res *http.Response) string {
	if res == nil || res.Body == nil {
		return ""
	}
	var envelope struct {
		Error string `json:"error"`
	}
	raw, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(raw, &envelope)
	return envelope.Error
}

// answered names a handshake's answer for a failure message.
func answered(res *http.Response) string {
	if res == nil {
		return "no answer"
	}
	return res.Status
}

// grantsAre reports whether a decoded grant list holds exactly want.
func grantsAre(decodedGrants any, want []iam.Grant) bool {
	held, _ := decodedGrants.([]any)
	if len(held) != len(want) {
		return false
	}
	for _, g := range held {
		name, _ := g.(string)
		if !slices.Contains(want, iam.Grant(name)) {
			return false
		}
	}
	return true
}

// settle polls until probe says it is done, within the bound a record takes to
// cross this suite's fleet, and fails at once on an answer probe says must
// never be given.
//
// [clusterSettle], because every wait here is a record one member published
// reaching another's rows — a sign-in's session, a write, a revocation — which
// is the path that constant is measured on.
func settle(t *testing.T, what string, probe func() (done bool, never string)) {
	t.Helper()
	deadline := time.Now().Add(clusterSettle)
	for {
		done, never := probe()
		switch {
		case never != "":
			t.Fatal(never)
		case done:
			return
		case time.Now().After(deadline):
			t.Fatalf("timed out after %s waiting for %s", clusterSettle, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
