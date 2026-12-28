package authapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
)

// AN INVITATION HANDED TO THE ISSUER IN A SIGNED REQUEST (ADR-0208), driven end
// to end: the start signs it under the node's request key, the test issuer
// reads the key set the node serves at /auth/oidc/jwks as it reads a client's
// `jwks_uri`, and the return redeems it for the address the issuer folded.

// inviterID is the person holding the seat the invitation was issued as.
const inviterID = "0192f00d-0000-7000-8000-00000000000b"

// inviterAddress is the inviter's own address, sealed on their row.
const inviterAddress = "jane.founder@example.com"

// handedEstate is the estate holding one invitation for dana's address, issued
// as the `founder` seat, which an active person holds.
type handedEstate struct {
	*estate

	// author, expires, redeemed and grants are the invitation's; stage is
	// its inviter's, and unsealable an inviter's address no key opens.
	author     string
	expires    time.Time
	redeemed   time.Time
	grants     []iam.Grant
	stage      iam.Stage
	unsealable bool
	inviter    string
}

// handed is the default: a live invitation to member, issued by an active
// founder.
func handed() handedEstate {
	return handedEstate{author: "founder", expires: clock.Add(time.Hour),
		grants: []iam.Grant{iam.GrantWorklet}, stage: iam.StageActive, inviter: inviterAddress}
}

func (h handedEstate) InvitationByID(context.Context, string) (iamdomain.InvitationRow, error) {
	return iamdomain.InvitationRow{
		ID: invitationID, InvitedBy: h.author, Seat: "eng-lead", Sealed: "sealed-address",
		ExpiresAt: fleettime.StoredDeadline(h.expires), RedeemedAt: h.redeemed, Grants: h.grants,
		Verifier: iamdomain.InvitationVerifier(invitationSecret), Vouched: true,
	}, nil
}

func (h handedEstate) Requester(_ context.Context, seat string) (iamdomain.Requester, bool, error) {
	if seat != "founder" {
		return iamdomain.Requester{}, false, nil
	}
	return iamdomain.Requester{SeatHolder: iamdomain.SeatHolder{Seat: seat, Person: inviterID,
		Stage: h.stage}}, true, nil
}

func (h handedEstate) Person(ctx context.Context, id string) (iamdomain.PersonRow, error) {
	if id != inviterID {
		return h.estate.Person(ctx, id)
	}
	sealed, err := fixtureSealer.Seal(inviterID, iamdomain.FieldEmail, h.inviter)
	if err != nil || h.unsealable {
		sealed = "enc:v1:gone:" + strings.Repeat("A", 40)
	}
	return iamdomain.PersonRow{ID: inviterID, Kind: iam.KindPerson, Stage: h.stage,
		Login: "jane.founder", Seat: "founder", EmailSealed: []byte(sealed)}, nil
}

// founderSeats is the chart naming the founder seat.
var founderSeats = companySeats{"founder": {Handle: "founder", Kind: session.SeatKindHuman,
	Name: "Jane Founder"}}

// ring is a keyring of ids, active the one that seals and signs, each key's
// material derived from its id so two nodes given one ring hold one keyring.
func ring(active string, ids ...string) config.Secrets {
	out := config.Secrets{ActiveKeyID: active}
	for _, id := range ids {
		sum := sha256.Sum256([]byte(id))
		out.Keys = append(out.Keys, config.SecretKey{ID: id,
			Material: base64.StdEncoding.EncodeToString(sum[:])})
	}
	return out
}

// handedNode is a node at issuer holding h, its keyring secrets, inviting
// address; the issuer reads its key set from the node itself.
func handedNode(t *testing.T, issuer *oidctest.Issuer, secrets config.Secrets, h handedEstate,
	address string) *issuerRig {

	t.Helper()
	r := newIssuerRigFor(t, issuer, issuerClient, func(o *authapi.Options) {
		h.estate = o.Directory.(*estate)
		o.Directory, o.Seats = h, founderSeats
		o.Sealer = stubSealer{address: address}
		o.Bootstrap.Secrets = secrets
	})
	r.issuer.RegisterKeys(issuerClient, r.keySet(t))
	return r
}

// keySet reads the node's key set as the issuer reads a client's `jwks_uri`.
func (r *issuerRig) keySet(t *testing.T) func() ([]byte, error) {
	return func() ([]byte, error) {
		rec, _ := send(t, r.handler, http.MethodGet, auth.PathAuthOIDCKeys, "", "")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
			return nil, fmt.Errorf("the key set answered %d %s", rec.Code, rec.Header().Get("Content-Type"))
		}
		return rec.Body.Bytes(), nil
	}
}

// kidsOf are the key ids a node's key set publishes, in order.
func kidsOf(t *testing.T, r *issuerRig) []string {
	t.Helper()
	set, err := r.keySet(t)()
	if err != nil {
		t.Fatal(err)
	}
	if len(set) > oidc.MaxRequestKeySetBytes {
		t.Errorf("the key set is %d bytes, past the issuer's %d", len(set), oidc.MaxRequestKeySetBytes)
	}
	var doc struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(set, &doc); err != nil {
		t.Fatalf("the key set is %s (%v)", set, err)
	}
	kids := make([]string, 0, len(doc.Keys))
	for _, k := range doc.Keys {
		if k["alg"] != "ES256" || k["use"] != "sig" || k["d"] != "" || k["kid"] == "" {
			t.Errorf("the key set publishes %v", k)
		}
		kids = append(kids, k["kid"])
	}
	return kids
}

// readsNoRequestObjects is an issuer's discovery document advertising none.
func readsNoRequestObjects(doc map[string]any) {
	delete(doc, "request_parameter_supported")
	delete(doc, "request_object_signing_alg_values_supported")
}

// handedForm is the invitation's form, its login and name chosen.
const handedForm = `{"invitation":{"id":"` + invitationID + `","secret":"` + invitationSecret +
	`","login":"dana.lee","name":"Dana Lee"}}`

// linkOnly is the invitation's link alone, with no login or name.
const linkOnly = `{"invitation":{"id":"` + invitationID + `","secret":"` + invitationSecret + `"}}`

// startHanded begins an invitation's flight and answers where the issuer is,
// the flight cookie, and the request object's key id: a request object and
// the client id, and no parameter beside them.
func (r *issuerRig) startHanded(t *testing.T, form string) (string, string, string) {
	t.Helper()
	rec := r.post(t, auth.PathAuthOIDCStart, form, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the start answered %d (%s)", rec.Code, rec.Body)
	}
	var started struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	asked, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatalf("the address does not parse: %v", err)
	}
	query := asked.Query()
	if len(query) != 2 || query.Get("client_id") != issuerClient || query.Get("request") == "" {
		t.Fatalf("the request carried %v, want the client id and a request object alone", query)
	}
	flight := cookieOf(rec, flightCookie)
	if flight == nil || flight.Value == "" {
		t.Fatal("the start set no flight cookie")
	}
	header, _, _ := strings.Cut(query.Get("request"), ".")
	raw, _ := base64.RawURLEncoding.DecodeString(header)
	var h map[string]string
	_ = json.Unmarshal(raw, &h)
	return started.AuthorizationURL, flight.Value, h["kid"]
}

// AN INVITATION A PERSON ISSUED IS HANDED TO THE ISSUER SIGNED: who invited
// (the seat's name in the chart, and the address of the person holding it),
// the role (admin where it grants `admin`, member otherwise), the invited
// address and its end. The issuer verifies it under the key set the node
// serves, signs in only that address, and the return redeems the invitation.
//
// Mutation: hand the seat's handle, the invitation's own address as the
// inviter's, or admin for an apps-only grant, and a case goes red.
func TestAnInvitationAPersonIssuedIsHandedToTheIssuerSigned(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		grants []iam.Grant
		role   string
	}{
		{"a member", []iam.Grant{iam.GrantWorklet}, "member"},
		{"an administrator", []iam.Grant{iam.GrantAdmin}, "admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := handed()
			h.grants = tc.grants
			r := handedNode(t, oidctest.New(t, oidctest.WithClock(func() time.Time { return clock })),
				ring("k1", "k1"), h, "Dana@Example.com")
			where, flight, kid := r.startHanded(t, handedForm)
			if kids := kidsOf(t, r); !slices.Equal(kids, []string{kid}) {
				t.Errorf("signed under %q while publishing %v", kid, kids)
			}
			back, err := r.issuer.Authorize(where, dana)
			if err != nil || back.Code == "" {
				t.Fatalf("the issuer answered %+v (%v)", back, err)
			}
			_, claims := r.issuer.LastRequestObject()
			got, _ := json.Marshal(claims["invitation"])
			want, _ := json.Marshal(map[string]any{
				"inviter": map[string]any{"name": "Jane Founder", "email": inviterAddress},
				"role":    tc.role, "email": "Dana@Example.com", "expires_at": clock.Add(time.Hour).Unix(),
			})
			if string(got) != string(want) {
				t.Errorf("the invitation handed is %s, want %s", got, want)
			}
			if _, has := claims["company"]; has {
				t.Error("the request names a company, which the issuer refuses")
			}
			rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
				t.Fatalf("landed on %q (%q)", screen, outcome)
			}
			r.estate.mu.Lock()
			defer r.estate.mu.Unlock()
			if len(r.estate.redemptions) != 1 || r.estate.redemptions[0].Email != "Dana@Example.com" {
				t.Errorf("redeemed %+v", r.estate.redemptions)
			}
		})
	}
}

// THE ISSUER'S FOLDED ADDRESS IS THE INVITATION'S: the ID token names the
// account's address as the issuer stores it (NFC, then full case folding), and
// the invitation's, however it was typed, is folded the same way before they
// are compared. A sub-address stays another address.
//
// Mutation: compare with strings.EqualFold, which folds no decomposed accent
// and no sharp s, and the first two cases go red.
func TestTheIssuersFoldedAddressIsTheInvitationsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, invited, signedIn string }{
		{"a decomposed accent", "Zoë@example.com", "zoë@example.com"},
		{"a sharp s", "Straße@example.com", "strasse@example.com"},
		{"case alone", "Dana@Example.com", "DANA@example.COM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := handedNode(t, oidctest.New(t, oidctest.WithClock(func() time.Time { return clock })),
				ring("k1", "k1"), handed(), tc.invited)
			where, flight, _ := r.startHanded(t, handedForm)
			back, err := r.issuer.Authorize(where, oidctest.Person{Key: "dana", Email: tc.signedIn})
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
				t.Errorf("landed on %q (%q), want the invitation redeemed", screen, outcome)
			}
		})
	}
	t.Run("a sub-address", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, func(o *authapi.Options) {
			o.Directory = invitedEstate{o.Directory.(*estate)}
			o.Sealer = stubSealer{address: "dana+crewlet@example.com"}
		})
		where, flight := r.start(t, auth.PathAuthOIDCStart, handedForm, "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if _, outcome := landedOn(t, rec); outcome != "issuer_address_mismatch" {
			t.Errorf("named %q, want issuer_address_mismatch", outcome)
		}
	})
}

// AN ENDED INVITATION IS SIGNED TOO, with no login asked, so the issuer shows
// its expired page and the person asks the inviter for a new one. One already
// redeemed is the link's 410, and so is an ended one no person issued: it has
// no inviter to ask.
//
// Mutation: start only live invitations, or ask an ended one for a login, and
// the first case goes red; admit a redeemed one and the second does.
func TestAnEndedInvitationIsSignedSoTheIssuerShowsItsExpiredPage(t *testing.T) {
	t.Parallel()
	issuer := func(t *testing.T) *oidctest.Issuer {
		return oidctest.New(t, oidctest.WithClock(func() time.Time { return clock }))
	}
	t.Run("ended", func(t *testing.T) {
		t.Parallel()
		h := handed()
		h.expires = clock.Add(-time.Hour)
		r := handedNode(t, issuer(t), ring("k1", "k1"), h, "dana@example.com")
		where, _, _ := r.startHanded(t, linkOnly)
		if _, err := r.issuer.Authorize(where, dana); !errors.Is(err, oidctest.ErrInvitationEnded) {
			t.Errorf("the issuer answered %v, want its expired page", err)
		}
		_, claims := r.issuer.LastRequestObject()
		if inv, _ := claims["invitation"].(map[string]any); inv["expires_at"] != float64(h.expires.Unix()) {
			t.Errorf("the request handed %v, want the invitation's end", claims["invitation"])
		}
	})
	for _, tc := range []struct {
		name string
		edit func(*handedEstate)
	}{
		{"redeemed", func(h *handedEstate) { h.redeemed = clock.Add(-time.Minute) }},
		{"ended, issued by a token", func(h *handedEstate) {
			h.expires, h.author = clock.Add(-time.Hour), "token:founder"
		}},
		{"ended, at an issuer that reads no request objects", func(h *handedEstate) {
			h.expires = clock.Add(-time.Hour)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := handed()
			tc.edit(&h)
			at := issuer(t)
			if strings.Contains(tc.name, "reads no") {
				at.Document(readsNoRequestObjects)
			}
			r := handedNode(t, at, ring("k1", "k1"), h, "dana@example.com")
			rec := r.post(t, auth.PathAuthOIDCStart, linkOnly, "")
			if rec.Code != http.StatusGone || cookieOf(rec, flightCookie) != nil {
				t.Errorf("answered %d (%s), want the link's 410 and no flight", rec.Code, rec.Body)
			}
		})
	}
	t.Run("live, with no login", func(t *testing.T) {
		t.Parallel()
		r := handedNode(t, issuer(t), ring("k1", "k1"), handed(), "dana@example.com")
		if rec := r.post(t, auth.PathAuthOIDCStart, linkOnly, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("a live invitation started with no login: %d (%s)", rec.Code, rec.Body)
		}
	})
}

// AN INVITATION NO PERSON HERE ISSUED KEEPS THE PLAIN REQUEST: a token's, a
// seat nobody holds, an inviter suspended or whose address no key opens or no
// request carries names no inviter the issuer could ask for a new one; and an
// issuer that advertises no request objects is sent none. The engine alone
// compares the address that returns, as it does for every redemption.
//
// Mutation: hand such an invitation with an empty inviter, or sign for an
// issuer that reads none, and a case goes red.
func TestAnInvitationNoPersonIssuedKeepsThePlainRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*handedEstate)
	}{
		{"a token's", func(h *handedEstate) { h.author = "token:founder" }},
		{"a seat nobody holds", func(h *handedEstate) { h.author = "eng-lead" }},
		{"a suspended inviter's", func(h *handedEstate) { h.stage = iam.StageSuspended }},
		{"an inviter whose address does not open", func(h *handedEstate) { h.unsealable = true }},
		{"an inviter whose address no request carries", func(h *handedEstate) {
			h.inviter = strings.Repeat("j", 243) + "@example.com"
		}},
		{"a person's, at an issuer that reads no request objects", func(*handedEstate) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := handed()
			tc.edit(&h)
			at := oidctest.New(t, oidctest.WithClock(func() time.Time { return clock }))
			if strings.Contains(tc.name, "reads no") {
				at.Document(readsNoRequestObjects)
			}
			r := handedNode(t, at, ring("k1", "k1"), h, "dana@example.com")
			where, flight := r.start(t, auth.PathAuthOIDCStart, handedForm, "")
			if u, _ := url.Parse(where); u.Query().Has("request") {
				t.Fatalf("handed %s", where)
			}
			back, err := r.issuer.Authorize(where, dana)
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
				t.Errorf("landed on %q (%q)", screen, outcome)
			}
		})
	}
}

// THE KEY SET PUBLISHES A KEY PER KEYRING ENTRY AND THE ACTIVE ONE SIGNS, so
// the keyring's rotation rotates it with nothing in flight lost: a key added
// to the ring is published before any node signs with it; after the flip, a
// request a node signed before it still verifies against a flipped node's set;
// once the old key leaves the ring it is withdrawn. Every node given one ring
// publishes one set, and a ring of more keys than the issuer reads is refused.
//
// Mutation: publish the active key alone, and the request signed before the
// flip is refused by the flipped node's set; derive a key from the whole ring
// rather than its entry, and every key id moves at the first add.
func TestTheKeySetPublishesAKeyPerKeyringEntryAndTheActiveOneSigns(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t, oidctest.WithClock(func() time.Time { return clock }))
	node := func(secrets config.Secrets) *issuerRig {
		return handedNode(t, issuer, secrets, handed(), "dana@example.com")
	}
	before := node(ring("k1", "k1"))
	_, _, k1 := before.startHanded(t, handedForm)
	if kids := kidsOf(t, before); !slices.Equal(kids, []string{k1}) {
		t.Fatalf("a ring of one publishes %v, signing under %s", kids, k1)
	}

	added := node(ring("k1", "k1", "k2"))
	signedBefore, flight, kid := added.startHanded(t, handedForm)
	kids := kidsOf(t, added)
	if kid != k1 || len(kids) != 2 || kids[0] != k1 {
		t.Fatalf("the added ring signs under %s and publishes %v, want %s signing and both published", kid, kids, k1)
	}
	k2 := kids[1]

	flipped := node(ring("k2", "k1", "k2"))
	if _, _, kid := flipped.startHanded(t, handedForm); kid != k2 {
		t.Errorf("the flipped ring signs under %s, want %s", kid, k2)
	}
	if got := kidsOf(t, flipped); !slices.Equal(got, kids) {
		t.Errorf("the flipped ring publishes %v, want %v", got, kids)
	}
	// THE ISSUER READS THE FLIPPED NODE'S SET for a request signed before.
	issuer.RegisterKeys(issuerClient, flipped.keySet(t))
	back, err := issuer.Authorize(signedBefore, dana)
	if err != nil || back.Code == "" {
		t.Fatalf("a request signed before the flip was answered %+v (%v)", back, err)
	}
	rec := added.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
	if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
		t.Errorf("landed on %q (%q)", screen, outcome)
	}

	dropped := node(ring("k2", "k2"))
	if got := kidsOf(t, dropped); !slices.Equal(got, []string{k2}) {
		t.Errorf("the ring past its drop publishes %v, want %s alone", got, k2)
	}
	issuer.RegisterKeys(issuerClient, dropped.keySet(t))
	if _, err := issuer.Authorize(signedBefore, dana); !errors.Is(err, oidctest.ErrRequestRefused) {
		t.Errorf("a request under a dropped key was answered %v, want refused", err)
	}

	twin := node(ring("k1", "k1", "k2"))
	first, _ := added.keySet(t)()
	second, _ := twin.keySet(t)()
	if string(first) != string(second) {
		t.Error("two nodes given one ring publish two sets")
	}
	if got := kidsOf(t, node(ring("k1", "k1", "k2", "k3", "k4"))); len(got) != oidc.MaxRequestKeys {
		t.Errorf("a ring of four publishes %v", got)
	}

	b := bootstrapFor(t)
	b.Secrets = ring("k1", "k1", "k2", "k3", "k4", "k5")
	b.API.Auth.OIDC = config.APIOIDC{Issuer: issuer.URL, ClientID: issuerClient}
	rp, err := oidc.New(oidc.Settings{Issuer: issuer.URL, ClientID: issuerClient,
		RedirectURL: "https://crewlet.example.com" + config.OIDCCallbackPath, Client: issuer.Client(),
		Fleet: fleettime.New(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = tryBuild(t, b, func(o *authapi.Options) {
		o.Issuer, o.Claims, o.Checks = rp, memory.NewFleet(), &filedChecks{}
	})
	if err == nil || !strings.Contains(err.Error(), "secrets.vault") {
		t.Errorf("a ring of five was answered %v, want refused naming the Vault keyring", err)
	}
}

// EACH ANSWER THE ISSUER REFUSES WITH LANDS ON WHAT THE PERSON CAN DO: an
// invitation's flight back on the invitation's screen (by its id; the secret
// never rides in an address the node answers), a sign-in's on the sign-in.
// `access_denied` is the person cancelling or a full company, a refused request
// object is this deployment's to fix, but only for a flight that sent one (a
// plain sign-in's is a refusal, so a forged return writes no ERROR line), an
// outage is retried, and any other code is a refusal. The test issuer's
// `invalid_request_object` for a request past its lifetime lands the same way.
//
// Mutation: map every code to issuer_cancelled, land an invitation on the
// sign-in, or name a plain flight's invalid_request_object a refused
// invitation, and a case goes red.
func TestEachAnswerTheIssuerRefusesWithLandsOnWhatThePersonCanDo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ code, outcome, plain string }{
		{"access_denied", "issuer_cancelled", "issuer_cancelled"},
		{"invalid_request_object", "issuer_invitation_refused", "issuer_refused"},
		{"temporarily_unavailable", "issuer_unavailable", "issuer_unavailable"},
		{"server_error", "issuer_unavailable", "issuer_unavailable"},
		{"invalid_request", "issuer_refused", "issuer_refused"},
		{"login_required", "issuer_refused", "issuer_refused"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			r := handedNode(t, oidctest.New(t, oidctest.WithClock(func() time.Time { return clock })),
				ring("k1", "k1"), handed(), "dana@example.com")
			where, flight, _ := r.startHanded(t, handedForm)
			back, err := r.issuer.Authorize(where, dana)
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			rec := r.returned(t, url.Values{"error": {tc.code}, "state": {back.State}}, flight, "")
			screen, outcome := landedOn(t, rec)
			if screen != "/dashboard#/invite/"+invitationID || outcome != tc.outcome || !spent(rec) {
				t.Errorf("an invitation's %s landed on %q naming %q (spent %v), want its screen naming %s",
					tc.code, screen, outcome, spent(rec), tc.outcome)
			}
			r.estate.mu.Lock()
			defer r.estate.mu.Unlock()
			if len(r.estate.redemptions) != 0 {
				t.Error("an error answer redeemed the invitation")
			}

			plain := newIssuerRig(t, nil)
			where, flight = plain.start(t, auth.PathAuthOIDCStart, "", "")
			state, _ := url.Parse(where)
			rec = plain.returned(t, url.Values{"error": {tc.code}, "state": {state.Query().Get("state")}},
				flight, "")
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/login" || outcome != tc.plain {
				t.Errorf("a sign-in's %s landed on %q naming %q, want the sign-in naming %s",
					tc.code, screen, outcome, tc.plain)
			}
		})
	}
	t.Run("a request past its lifetime", func(t *testing.T) {
		t.Parallel()
		r := handedNode(t, nil, ring("k1", "k1"), handed(), "dana@example.com")
		where, flight, _ := r.startHanded(t, handedForm)
		r.advance(oidc.RequestLifetime)
		back, err := r.issuer.Authorize(where, dana)
		if err != nil || back.Error != "invalid_request_object" {
			t.Fatalf("the issuer answered %+v (%v)", back, err)
		}
		rec := r.returned(t, url.Values{"error": {back.Error}, "state": {back.State}}, flight, "")
		if screen, outcome := landedOn(t, rec); screen != "/dashboard#/invite/"+invitationID ||
			outcome != "issuer_invitation_refused" {
			t.Errorf("landed on %q naming %q", screen, outcome)
		}
	})
}

// AN INVITATION TO AN ADDRESS NO REQUEST CARRIES IS REFUSED BY NAME, never a
// bare 500: the person cannot mend it, so the answer says to ask for one to a
// plain address, and no flight starts.
//
// Mutation: sign it anyway, and the start answers 500.
func TestAnInvitationToAnAddressNoRequestCarriesIsRefusedByName(t *testing.T) {
	t.Parallel()
	r := handedNode(t, oidctest.New(t, oidctest.WithClock(func() time.Time { return clock })),
		ring("k1", "k1"), handed(), strings.Repeat("d", 243)+"@example.com")
	rec := r.post(t, auth.PathAuthOIDCStart, handedForm, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "plain email address") ||
		cookieOf(rec, flightCookie) != nil {
		t.Errorf("answered %d (%s), want a 409 naming the address and no flight", rec.Code, rec.Body)
	}
}
