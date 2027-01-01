package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/textcut"
)

// THE COMPANY'S OAUTH GRANTS, ONE IMPLEMENTATION FOR EVERY FAMILY (ADR-0075,
// ADR-0178): an MCP server's (mcpoauth.go) and an integration's
// (integrationgrant.go) are each a named grant of a [coord.GrantFamily]. Its
// refresh token is sealed at `<owner>/<name>/refresh` ([fleetsecrets.Estate]);
// its public half is a [coord.OAuthGrant]; its access token lives only in each
// node's memory ([oauthSource]). A renewal holds the family's lease and writes a
// rotated token at the version it read. A sign-in's state is its key and id
// signed under the fleet keyring ([oauthDomain]), all the unauthenticated
// callback trusts; the PKCE verifier stays sealed on its [coord.OAuthSignIn],
// spent once. What differs by family is a [grantKind].

// oauthDomain separates a sign-in's state from every other token the fleet
// keyring signs.
const oauthDomain = "mcp-oauth"

// The bounds of a sign-in and a renewal.
const (
	// SignInTTL is how long a sign-in's state is accepted: a consent page,
	// an account chosen and a second factor.
	SignInTTL = 15 * time.Minute

	// oauthRenewAhead is how long before an access token runs out the engine
	// renews it: a token is checked when a request arrives, so this covers
	// clock skew with the vendor and a request in flight across the expiry.
	oauthRenewAhead = 2 * time.Minute

	// oauthFreshWindow is how long a just-issued token is sent again rather
	// than renewed when refused: so young, it was refused for a reason a
	// renewal does not change (a scope, a revoked grant), and renewing on
	// every refusal would spend the refresh token per request. It bounds
	// renewals to two a minute per node and grant.
	oauthFreshWindow = 30 * time.Second

	// oauthRenewalLeaseTTL bounds the renewal lease: it outlasts one token
	// request ([oauth]'s 15-second budget) and two store writes, and a renewer
	// that dies holding it delays the next renewal at most that long.
	oauthRenewalLeaseTTL = 30 * time.Second

	// oauthRenewalWait is how long a renewal waits for another node's to
	// end before it gives up and the request fails, to be retried.
	oauthRenewalWait = 20 * time.Second

	// oauthStoreBudget bounds the store writes a callback or a sign-out
	// makes after the request that carried it may have ended.
	oauthStoreBudget = 15 * time.Second
)

// grantKind is what one family of grants adds to the shared machinery.
type grantKind interface {
	// family is where its rows, records and leases are filed, and source
	// what its sealed rows are stamped with.
	family() coord.GrantFamily
	source() secrets.Source
	// key is a grant's name across every family: a node's token sources
	// and a sign-in's state carry it. It parses back through [kindOfKey].
	key(name string) string
	// page is where a person signs in again, for a remedy's sentence, and
	// title what a person calls the grant's subject.
	page() string
	// badClient is what a person corrects where the vendor does not know the
	// app they signed in as: what it is called, where it is given, for a
	// sentence, and the connection whose page that is, "" for no page.
	badClient(e *Engine, name string) (what, where, at string)
	title(e *Engine, name string) string
	// usable is why the grant may not be finished, renewed or sent under
	// the running configuration, nil where it may.
	usable(e *Engine, name string, g coord.OAuthGrant) *signInNeeded
	// at reports whether an authorization server that names itself said in
	// its answer is the one a sign-in was started at.
	at(said, issuer string) bool
	// client is the client a grant was made as, the company's own client's
	// secret resolved from the running configuration.
	client(e *Engine, name string, c grantClient) (oauth.Client, error)
	// keepsFixed is whether a grant that nothing renews is kept until it ends
	// ([coord.OAuthGrant.Fixed]), rather than refused.
	keepsFixed() bool
	// revokesReplaced is whether a sign-in that replaces a grant revokes the
	// one it replaces at the vendor, and keepFresh why the one an exchange
	// made and the engine refused is left unrevoked ("" to revoke it).
	revokesReplaced() bool
	keepFresh(ctx context.Context, e *Engine, name string, g sealedGrant) string
	// vendor is whom a person signed in at, for a sentence about ending it.
	vendor(e *Engine, name string) signInVendor
}

// kindOfKey is the kind and name a key ([grantKind.key]) names.
func kindOfKey(key string) (grantKind, string) {
	if name, ok := strings.CutPrefix(key, integrationKeyPrefix); ok {
		return moduleGrants{}, name
	}
	return mcpGrants{}, key
}

// ofIntegration is whether kind is one of the integration family's.
func ofIntegration(kind grantKind) bool { return kind.family() == coord.IntegrationGrantFamily }

// SignInRefusal is why a sign-in could not be started or finished, in words a
// person acts on. It never carries a code, a token or the verifier.
type SignInRefusal struct {
	// Status is the HTTP status the route or the landing answers with.
	Status int
	// Reason is what went wrong, and Remedy what to do about it.
	Reason, Remedy string
	// At is the connection whose settings the remedy is about, "" where it is
	// the sign-in that is made again.
	At string
}

func (r *SignInRefusal) Error() string { return "engine: " + r.Reason + ". " + r.Remedy }

// refusedState is the one answer for a state forged, edited, lapsed, signed
// under a retired key, never minted or already spent: each needs a new
// sign-in, and telling a caller which tells an attacker too.
var refusedState = &SignInRefusal{
	Status: http.StatusBadRequest,
	Reason: "this sign-in link is not one this engine issued, has expired, or was already used",
	Remedy: "Start the sign-in again from its own page",
}

// SignInLanding is what the vendor sent the person's browser back with.
type SignInLanding struct {
	State, Code, Issuer string
	// Error and Description are the vendor's refusal (RFC 6749, 4.1.2.1).
	Error, Description string
}

// SignInLanded is a finished sign-in: what it signed in to.
type SignInLanded struct {
	// Name is the grant's name: an MCP server's or a module's connection's.
	// Title is what a person calls it.
	Name, Title string
	// Integration is whether it is an integration's grant.
	Integration bool
}

// signInSealed is what a sign-in's callback finishes it with, sealed on its
// record ([coord.OAuthSignIn.Sealed]).
type signInSealed struct {
	Verifier  string             `json:"verifier"`
	Client    grantClient        `json:"client"`
	Endpoints mcp.OAuthEndpoints `json:"endpoints"`
	Scopes    []string           `json:"scopes"`
	Redirect  string             `json:"redirect"`
}

// grantClient is the client a grant was made as. The company's own client's
// secret is never kept here but resolved from its `${VAR}` at each use, so a
// rotated secret is the one sent.
type grantClient struct {
	Kind   catalogue.OAuthClient `json:"kind"`
	ID     string                `json:"id"`
	Secret string                `json:"secret,omitempty"`
}

// sealedGrant is a grant as its estate row holds it.
type sealedGrant struct {
	Grant     uuid.UUID          `json:"grant"`
	Refresh   string             `json:"refresh"`
	Client    grantClient        `json:"client"`
	Endpoints mcp.OAuthEndpoints `json:"endpoints"`

	// Access is the access token of a grant that nothing renews, which is all
	// there is of it ([coord.OAuthGrant.Fixed]), and AccessEnds when it runs
	// out, where its vendor said. No other grant's is ever kept.
	Access     string    `json:"access,omitempty"`
	AccessEnds time.Time `json:"access_ends,omitzero"`
}

// token is what the grant is revoked by, and what kind of token that is.
func (g sealedGrant) token() (text, kind string) {
	if g.Refresh == "" {
		return g.Access, "access_token"
	}
	return g.Refresh, "refresh_token"
}

// grantRow is a grant's estate row: the engine's own name for it.
func grantRow(f coord.GrantFamily, name string) string { return f.Owner + "/" + name + "/refresh" }

// signInAAD binds a sign-in's sealed half to the sign-in and its family, so an
// envelope moved to another record fails to open.
func signInAAD(f coord.GrantFamily, id uuid.UUID) string {
	return secrets.AADForVar(strings.ReplaceAll(f.SignInClass, "_", "-") + "/" + id.String())
}

// oauthSigner is the fleet keyring's signer for sign-in states, on fleet time:
// the callback lands on whichever node the browser reaches (ADR-0203).
func (e *Engine) oauthSigner() (*runtoken.Signer, error) {
	e.oauth.signerOnce.Do(func() {
		e.oauth.signer, e.oauth.signerErr = runtoken.New(runtoken.Options{
			Domain: oauthDomain, Material: e.keys.SignIns(), Clock: e.FleetTime()})
	})
	return e.oauth.signer, e.oauth.signerErr
}

// oauthState is this node's part in the company's grants: the signer, and the
// access token source of each grant, by key.
type oauthState struct {
	signerOnce sync.Once
	signer     *runtoken.Signer
	signerErr  error

	mu sync.Mutex
	// sources are each grant's token source; a new grant is a new source.
	sources map[string]*oauthSource
	// last are each grant as this node last read it, for a read that
	// fails: a store that blinks is not a sign-out.
	last map[string]*coord.OAuthGrant
	// seen are each module's as requests are signed with them for a while
	// ([Engine.seenGrant]).
	seen map[string]seenGrant
}

// fleetReady is the stores a sign-in reads and writes, or why there are none.
func (e *Engine) fleetReady() (*fleetsecrets.Estate, error) {
	if e.backends == nil || e.backends.Fleet == nil || e.cipher == nil {
		return nil, errors.New("engine: this engine holds no fleet store and keyring to keep " +
			"a sign-in in; it was not built by engine.New")
	}
	return fleetsecrets.New(e.backends.Fleet, e.cipher).Estate(), nil
}

// signInStart is what a family's start resolved: where to sign in and as what.
type signInStart struct {
	kind     grantKind
	name     string
	ep       *mcp.OAuthEndpoints
	client   grantClient
	scopes   []string
	redirect string
	// extra are the vendor's own authorization parameters.
	extra url.Values
}

// SignInStarted is a sign-in begun: the address the person's browser is sent
// to, and the record the page polls.
type SignInStarted struct {
	SignIn       coord.OAuthSignIn
	AuthorizeURL string
}

// startSignIn begins the sign-in st resolved, as by: the proof key, the
// sealed record, the signed state and the authorization address.
func (e *Engine) startSignIn(ctx context.Context, st signInStart, by iam.Actor) (SignInStarted, error) {
	if refusal := grantUnkeepable(st); refusal != nil {
		return SignInStarted{}, refusal
	}
	signer, err := e.oauthSigner()
	if err != nil {
		return SignInStarted{}, fmt.Errorf("engine: sign a sign-in's state: %w", err)
	}
	key, err := oauth.NewPKCE()
	if err != nil {
		return SignInStarted{}, err
	}
	fam := st.kind.family()
	// ON THE FLEET'S TIME, as the state is: the callback's node judges both.
	started := e.FleetTime().Started()
	record := coord.OAuthSignIn{
		ID: uuid.New(), Name: st.name, Status: coord.OAuthSignInPending,
		StartedAt: started, ExpiresAt: started.Deadline(SignInTTL),
		By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID, Credential: auth.BegunThrough(ctx, by),
	}
	sealed, err := json.Marshal(signInSealed{Verifier: key.Verifier, Client: st.client,
		Endpoints: *st.ep, Scopes: st.scopes, Redirect: st.redirect})
	if err != nil {
		return SignInStarted{}, fmt.Errorf("engine: encode a sign-in: %w", err)
	}
	if record.Sealed, err = e.cipher.Encrypt(string(sealed), signInAAD(fam, record.ID)); err != nil {
		return SignInStarted{}, fmt.Errorf("engine: seal a sign-in: %w", err)
	}
	if len(record.Sealed) > coord.MaxOAuthSealedBytes {
		// WHAT THE CALLBACK NEEDS rides the sign-in's record, which the
		// fleet holds to a bound: an authorization server whose addresses
		// and lists outgrow it is refused here, before anybody consents.
		return SignInStarted{}, &SignInRefusal{Status: http.StatusConflict,
			Reason: fmt.Sprintf("%s's authorization server (%s) describes itself in more than the "+
				"%d bytes a sign-in keeps for its callback", st.name, redact.URL(st.ep.Issuer),
				coord.MaxOAuthSealedBytes),
			Remedy: "Ask the vendor; nothing was signed in"}
	}
	// THE LINK IS MADE BEFORE THE SIGN-IN IS STORED (under the id the store
	// keeps), so a refused state or authorize URL leaves the earlier sign-in,
	// not a pending one nobody could finish in its place.
	state, err := signer.Mint(st.kind.key(st.name)+stateSep+record.ID.String(), SignInTTL)
	if err != nil {
		return SignInStarted{}, fmt.Errorf("engine: the state of %s's sign-in: %w", st.name, err)
	}
	authorize, err := oauth.AuthorizeURL(st.ep, oauth.Client{Kind: st.client.Kind, ID: st.client.ID},
		st.redirect, state, key.Challenge, st.scopes, st.extra)
	if err != nil {
		return SignInStarted{}, &SignInRefusal{Status: http.StatusConflict,
			Reason: err.Error(), Remedy: "Ask the vendor; nothing was signed in"}
	}
	stored, err := e.replaceSignIn(ctx, fam, record)
	if err != nil {
		return SignInStarted{}, err
	}
	log.InfoContext(ctx, fam.Owner+"_sign_in_started", "grant", st.name, "sign_in", stored.ID.String(),
		"client", string(st.client.Kind), "issuer", redact.URL(st.ep.Issuer), "by", by.Name)
	return SignInStarted{SignIn: stored, AuthorizeURL: authorize}, nil
}

// grantUnkeepable refuses a sign-in whose grant the fleet could not record,
// before anybody is sent to consent: a client id, issuer, resource or redirect
// past [coord.MaxGrantAddressBytes], or a scope it would ask for past
// [coord.MaxGrantScopeBytes], each named by where it came from (this engine's
// address, or the authorization server) with the remedy that source takes. Refused after consent, the grant would be
// sealed and unrecorded.
func grantUnkeepable(st signInStart) *SignInRefusal {
	server := fmt.Sprintf("%s's authorization server (%s)", st.name, redact.URL(st.ep.Issuer))
	vendor := func(field string, size, bound int) *SignInRefusal {
		return &SignInRefusal{Status: http.StatusConflict,
			Reason: fmt.Sprintf("%s gives a %s of %d bytes, past the %d the grant a sign-in makes can "+
				"keep", server, field, size, bound),
			Remedy: "Ask the vendor; nothing was signed in"}
	}
	// AN MCP SERVER'S OR A CONSENT PRODUCT'S OWN CLIENT is refused past the
	// bound where it is configured (internal/config), a module's here.
	if size := len(st.client.ID); size > coord.MaxGrantAddressBytes {
		switch st.client.Kind {
		case catalogue.ClientCIMD:
			return &SignInRefusal{Status: http.StatusConflict,
				Reason: fmt.Sprintf("this engine's client metadata address, its client id at %s, is %d "+
					"bytes, past the %d the grant a sign-in makes can keep", st.name, size,
					coord.MaxGrantAddressBytes),
				Remedy: "Set a shorter api.public.external_url (or api.external_url where no public listener is set), or sign in with client: dcr or own"}
		case catalogue.ClientDCR:
			return vendor("client id from its registration", size, coord.MaxGrantAddressBytes)
		default:
			return &SignInRefusal{Status: http.StatusConflict,
				Reason: fmt.Sprintf("the client id that %s signs in as is %d bytes, past the %d the grant a "+
					"sign-in makes can keep", st.name, size, coord.MaxGrantAddressBytes),
				Remedy: "Check it against the app's own page at the vendor"}
		}
	}
	if size := len(st.redirect); size > coord.MaxGrantAddressBytes {
		return &SignInRefusal{Status: http.StatusConflict,
			Reason: fmt.Sprintf("this engine's sign-in callback is %d bytes, past the %d the grant a sign-in "+
				"makes can keep", size, coord.MaxGrantAddressBytes),
			Remedy: "Set a shorter api.public.external_url (or api.external_url where no public listener is set)"}
	}
	for _, f := range []struct {
		field, value string
	}{{"issuer", st.ep.Issuer}, {"resource", st.ep.Resource}} {
		if len(f.value) > coord.MaxGrantAddressBytes {
			return vendor(f.field, len(f.value), coord.MaxGrantAddressBytes)
		}
	}
	for _, scope := range st.scopes {
		if len(scope) > coord.MaxGrantScopeBytes {
			return vendor("scope to ask for", len(scope), coord.MaxGrantScopeBytes)
		}
	}
	return nil
}

// keptScopes is what a grant's record keeps of the scopes its token answer granted: at most
// [coord.MaxGrantScopes], those that were asked for first, each of at most
// [coord.MaxGrantScopeBytes]. The engine asks for no more than that ([grantUnkeepable]), so
// what is left out is what the vendor added unasked, and nothing the engine does relies on
// it: it is logged, rather than failing a consent the person already gave. A scope is never
// cut, since a cut scope is another scope.
func keptScopes(ctx context.Context, name string, asked, granted []string) []string {
	kept := make([]string, 0, min(len(granted), coord.MaxGrantScopes))
	left, longest := 0, 0
	for _, wanted := range []bool{true, false} {
		for _, scope := range granted {
			switch {
			case slices.Contains(asked, scope) != wanted:
			case len(scope) > coord.MaxGrantScopeBytes || len(kept) == coord.MaxGrantScopes:
				left, longest = left+1, max(longest, len(scope))
			default:
				kept = append(kept, scope)
			}
		}
	}
	if left > 0 {
		log.WarnContext(ctx, "oauth_scope_not_recorded", "grant", name, "scopes", left, "longest", longest,
			"detail", fmt.Sprintf("the vendor granted scopes the engine did not ask for, past what a grant's "+
				"record keeps (%d scopes of %d bytes); the grant is recorded without them",
				coord.MaxGrantScopes, coord.MaxGrantScopeBytes))
	}
	return kept
}

// stateSep joins a state's subject fields: no grant key or uuid holds it.
const stateSep = "~"

// cmpOr is the first non-empty of a and b.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// replaceSignIn files record as the grant's one sign-in, replacing whatever
// sign-in it had: a second start is a person who wants to start again.
func (e *Engine) replaceSignIn(ctx context.Context, fam coord.GrantFamily, record coord.OAuthSignIn) (coord.OAuthSignIn, error) {
	fleet := e.backends.Fleet
	for range maxRetryRounds {
		held, found, err := fleet.OAuthSignIn(ctx, fam, record.Name)
		if err != nil {
			return coord.OAuthSignIn{}, fmt.Errorf("engine: read the sign-in: %w", err)
		}
		if found {
			if _, gone := fleet.DeleteOAuthSignIn(ctx, fam, record.Name, held.Version); gone != nil {
				return coord.OAuthSignIn{}, fmt.Errorf("engine: replace the sign-in: %w", gone)
			}
		}
		stored, created, err := fleet.CreateOAuthSignIn(ctx, fam, record)
		if err != nil {
			return coord.OAuthSignIn{}, fmt.Errorf("engine: record the sign-in: %w", err)
		}
		if created {
			return stored, nil
		}
	}
	return coord.OAuthSignIn{}, errors.New("engine: the sign-in kept changing; start it again")
}

// maxRetryRounds bounds a person's gesture's compare-and-set retries: it
// contends only with the few people acting on one grant at once, so eight
// lost rounds is a store not settling.
const maxRetryRounds = 8

// signInByID reads a family's sign-in by id, for the page that polls it.
func (e *Engine) signInByID(ctx context.Context, fam coord.GrantFamily, id uuid.UUID) (coord.OAuthSignIn, error) {
	if _, err := e.fleetReady(); err != nil {
		return coord.OAuthSignIn{}, err
	}
	all, err := e.backends.Fleet.ListOAuthSignIns(ctx, fam)
	if err != nil {
		return coord.OAuthSignIn{}, fmt.Errorf("engine: read the sign-ins: %w", err)
	}
	for _, s := range all {
		if s.ID == id && !s.Lapsed(e.FleetTime()) {
			return s, nil
		}
	}
	return coord.OAuthSignIn{}, ErrNoSignIn
}

// ErrNoSignIn is a sign-in id no record holds, or one that lapsed.
var ErrNoSignIn = errors.New("engine: this sign-in is not known any more; start it again")

// CompleteSignIn finishes the sign-in the landing's state names, of whichever
// family: it spends the state, exchanges the code, seals the grant and
// re-activates the revision. Every refusal is a [*SignInRefusal]; none quotes
// the code, a token or the verifier.
func (e *Engine) CompleteSignIn(ctx context.Context, landing SignInLanding) (SignInLanded, error) {
	signer, err := e.oauthSigner()
	if err != nil {
		return SignInLanded{}, refusedState
	}
	kind, name, id, ok := openState(signer, landing.State)
	if !ok {
		return SignInLanded{}, refusedState
	}
	landed := SignInLanded{Name: name, Title: kind.title(e, name), Integration: ofIntegration(kind)}
	estate, err := e.fleetReady()
	if err != nil {
		return landed, err
	}
	fam := kind.family()
	// DETACHED AND BOUNDED: the browser may leave mid-seal, and a grant the
	// vendor issued and the engine dropped is one nobody can use or revoke.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthStoreBudget+2*time.Minute)
	defer cancel()
	session, err := e.spendSignIn(ctx, fam, name, id)
	if err != nil {
		return landed, err
	}
	app, again := landed.Title, "Sign in again from "+kind.page()
	failAt := func(at, reason, remedy string) (SignInLanded, error) {
		reason = strings.TrimRight(reason, ". ") // the vendor's own words may end in one
		e.endSignIn(ctx, fam, session, coord.OAuthSignInFailed, reason)
		log.WarnContext(ctx, fam.Owner+"_sign_in_failed", "grant", name, "sign_in", id.String(), "reason", reason)
		return landed, &SignInRefusal{Status: http.StatusBadGateway, Reason: reason, Remedy: remedy, At: at}
	}
	fail := func(reason, remedy string) (SignInLanded, error) { return failAt("", reason, remedy) }
	if landing.Error != "" {
		said := vendorSaid(landing.Error, landing.Description)
		if landing.Error == "access_denied" {
			return fail(app+" reports that the sign-in was turned down. It said: "+said, again+" if that was not meant")
		}
		return fail(app+" refused the sign-in. It said: "+said, again)
	}
	plain, err := e.cipher.Decrypt(session.Sealed, signInAAD(fam, session.ID))
	if err != nil {
		return fail("the sign-in could not be opened on this node", again)
	}
	var sealed signInSealed
	if json.Unmarshal([]byte(plain), &sealed) != nil {
		return fail("the sign-in could not be read on this node", again)
	}
	ep := &sealed.Endpoints
	// THE ISSUER (RFC 9207): a code another authorization server issued is
	// never sent to this one's endpoint.
	switch {
	case landing.Issuer != "" && !kind.at(landing.Issuer, ep.Issuer):
		return fail("the sign-in came back from another address than the one it was started at", again)
	case landing.Issuer == "" && ep.IssuerInResponse:
		return fail(app+" did not name itself in its answer, which it says that it always does", again)
	case strings.TrimSpace(landing.Code) == "":
		return fail(app+" sent no approval code", again)
	}
	// CHANGED UNDER THE SIGN-IN: exchanged now, it is a grant nothing uses.
	if unusable := kind.usable(e, name, coord.OAuthGrant{ClientID: sealed.Client.ID, Issuer: ep.Issuer,
		Resource: ep.Resource}); unusable != nil {
		return fail(unusable.reason(), unusable.remedy())
	}
	client, err := kind.client(e, name, sealed.Client)
	if err != nil {
		return fail(err.Error(), "Set it in Settings, Secrets, then sign in again")
	}
	tokens, err := oauth.Exchange(ctx, ep, client, landing.Code, sealed.Verifier, sealed.Redirect, e.now())
	fixed := errors.Is(err, oauth.ErrNoRefreshToken) && kind.keepsFixed()
	if err != nil && !fixed {
		if no, ok := errors.AsType[*oauth.Error](err); ok && no.Code == "invalid_client" {
			// SIGNING IN AGAIN SETTLES NOTHING until what proves the app is right.
			what, where, at := kind.badClient(e, name)
			return failAt(at, app+" does not take the "+what+". It said: "+oauthWords(err),
				"Give the right one "+where+", then sign in again")
		}
		return fail(app+" did not finish the sign-in. It said: "+oauthWords(err), again)
	}
	grant, ends := sealedGrant{Grant: uuid.New(), Refresh: tokens.Refresh, Client: sealed.Client, Endpoints: *ep},
		tokens.RefreshExpiry
	if fixed {
		grant.Access, grant.AccessEnds, ends = tokens.Access, tokens.Expiry, tokens.Expiry
	}
	// ASKED AGAIN NOW THAT THERE IS SOMETHING TO KEEP: the vendor answered in its own time.
	if err = e.awaitLanded(ctx, session.Credential); err != nil {
		return fail(err.Error()+e.dropFresh(ctx, kind, name, client, grant), again)
	}
	by := iam.Actor{Name: session.By, Kind: session.ByKind, OperatorID: session.OperatorID}
	replaced, err := e.sealGrant(ctx, estate, kind, name, grant, by, nil)
	if err != nil {
		// NOT KEPT: nobody could end it otherwise.
		return fail("the grant could not be kept: "+err.Error()+e.dropFresh(ctx, kind, name, client, grant), again)
	}
	if replaced != "" && kind.revokesReplaced() {
		// LAST, HOWEVER THE REST ENDS, since the vendor takes its time: a renewal finds nobody
		// signed in while the record names another grant than the one that is sealed, and where
		// it can't be written nobody but this could end the one that was.
		defer e.revokeHeld(ctx, kind, name, replaced, func(c grantClient) (oauth.Client, error) {
			return kind.client(e, name, c)
		})
	}
	record := coord.OAuthGrant{
		Name: name, Grant: grant.Grant, Client: string(sealed.Client.Kind), ClientID: sealed.Client.ID,
		Issuer: ep.Issuer, Redirect: sealed.Redirect, Scopes: keptScopes(ctx, name, sealed.Scopes, grantedScopes(tokens.Scopes, sealed.Scopes)),
		By: session.By, ByKind: session.ByKind, OperatorID: session.OperatorID, At: e.now(),
		Expiry: instantOrNil(ends), Fixed: fixed,
	}
	if fam.Resourced {
		record.Resource = ep.Resource
	}
	if err := e.putGrant(ctx, fam, record); err != nil {
		return fail("the grant is sealed and could not be recorded: "+err.Error(), again)
	}
	e.endSignIn(ctx, fam, session, coord.OAuthSignInApproved, "")
	log.InfoContext(ctx, fam.Owner+"_signed_in", "grant", name, "sign_in", id.String(),
		"issuer", redact.URL(ep.Issuer), "by", session.By, "scopes", strings.Join(record.Scopes, " "))
	e.reloadForGrant(ctx, kind.key(name), "reload: signed in to "+kind.key(name), by)
	return landed, nil
}

// dropFresh disposes of the grant an exchange made and the engine did not
// keep: revoked at the vendor where the kind allows it
// ([grantKind.keepFresh]), else held nowhere, answering what a person reads
// about it: "" ONCE REVOKED ALONE, since nobody here can end it afterwards.
func (e *Engine) dropFresh(ctx context.Context, kind grantKind, name string, client oauth.Client, g sealedGrant) string {
	if kept := kind.keepFresh(ctx, e, name, g); kept != "" {
		return "; " + kept
	}
	out, by := e.revoke(ctx, kind, name, client, g), kind.vendor(e, name)
	switch out.Revocation {
	case RevokedAtVendor:
		return ""
	case RevokeFailed:
		return "; nothing was kept, and " + by.Name + " did not revoke the access (" + out.Said + "). " + by.byHand()
	}
	return "; nothing was kept, and the access may still stand at " + by.Name + ". " + by.byHand()
}

// openState verifies a state's signature and expiry and reads its fields.
func openState(signer *runtoken.Signer, state string) (grantKind, string, uuid.UUID, bool) {
	key, raw, ok := strings.Cut(signer.Validate(strings.TrimSpace(state)), stateSep)
	if !ok || key == "" {
		return nil, "", uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, "", uuid.Nil, false
	}
	kind, name := kindOfKey(key)
	if name == "" {
		return nil, "", uuid.Nil, false
	}
	return kind, name, id, true
}

// spendSignIn moves the pending sign-in id on to completing at the version it
// read: the one way a state is spent, on any node.
//
// ONLY WHILE THE SESSION IT WAS STARTED IN STANDS, which nobody shows here: the page is
// public, and the state is all that a browser brings. Asked before the state is spent, so
// that one which this node can't tell now is approved again.
func (e *Engine) spendSignIn(ctx context.Context, fam coord.GrantFamily, name string, id uuid.UUID) (coord.OAuthSignIn, error) {
	held, found, err := e.backends.Fleet.OAuthSignIn(ctx, fam, name)
	switch {
	case err != nil:
		return coord.OAuthSignIn{}, &SignInRefusal{Status: http.StatusServiceUnavailable,
			Reason: "this engine could not confirm the sign-in was unused",
			Remedy: "Go back and approve it again in a moment"}
	case !found || held.ID != id || held.Status != coord.OAuthSignInPending ||
		held.ExpiresAt.Passed(e.FleetTime()):
		return coord.OAuthSignIn{}, refusedState
	}
	switch err = e.starterStands(ctx, held.Credential); {
	case errors.Is(err, errStarterUnknown):
		log.WarnContext(ctx, fam.Owner+"_sign_in_starter_unknown", "grant", name, "sign_in", id.String(), "error", err)
		return coord.OAuthSignIn{}, &SignInRefusal{Status: http.StatusServiceUnavailable,
			Reason: errStarterUnknown.Error(), Remedy: "Go back and approve it again in a moment"}
	case err != nil:
		over := &SignInRefusal{Status: http.StatusForbidden, Reason: err.Error(), Remedy: "Start it again in Crewlet"}
		e.endSignIn(ctx, fam, held, coord.OAuthSignInFailed, over.Reason)
		return coord.OAuthSignIn{}, over
	}
	held.Status = coord.OAuthSignInCompleting
	spent, ok, err := e.backends.Fleet.UpdateOAuthSignIn(ctx, fam, held)
	if err != nil || !ok {
		return coord.OAuthSignIn{}, refusedState
	}
	return spent, nil
}

// endSignIn records how a sign-in ended, for the page that polls it. The
// sealed half goes with it: nothing needs the verifier after this.
func (e *Engine) endSignIn(ctx context.Context, fam coord.GrantFamily, s coord.OAuthSignIn,
	status coord.OAuthSignInStatus, detail string) {

	s.Status, s.Detail, s.Sealed = status, textcut.Bytes(detail, coord.MaxGrantWords), ""
	if _, ok, err := e.backends.Fleet.UpdateOAuthSignIn(ctx, fam, s); err != nil || !ok {
		log.WarnContext(ctx, fam.Owner+"_sign_in_end_not_recorded", "grant", s.Name,
			"sign_in", s.ID.String(), "status", string(status), "error", err,
			"detail", "the page polling it reads the sign-in as it last stood until it lapses")
	}
}

// errGrantEnded is a renewal of a grant that is its name's no more.
var errGrantEnded = errors.New("somebody signed in again, or out, while it was renewed")

// sealGrant seals grant as name's, over what stands where over admits that, nil for whatever
// it is, and answers what it replaced, "" for none.
//
// A WRITE THAT NOBODY ANSWERED MAY HAVE BEEN MADE, so what stands is looked at again, and it is
// tried anew where that isn't it. Taken for one that failed, the sealed grant would be revoked at
// its vendor, and the one before it left there with nobody to end it.
func (e *Engine) sealGrant(ctx context.Context, estate *fleetsecrets.Estate, kind grantKind, name string,
	grant sealedGrant, by iam.Actor, over func(stands sealedGrant) error) (replaced string, err error) {

	value, err := json.Marshal(grant)
	if err != nil {
		return "", fmt.Errorf("encode the grant: %w", err)
	}
	author := secrets.Author{Name: by.Name, Kind: string(by.Kind), OperatorID: by.OperatorID}
	row := grantRow(kind.family(), name)
	last := errors.New("the grant kept changing")
	for range maxRetryRounds {
		held, found, err := estate.Held(ctx, row)
		if err != nil {
			last = err
			continue
		}
		if held.Value == string(value) {
			return replaced, nil
		}
		if over != nil {
			var stands sealedGrant
			_ = json.Unmarshal([]byte(held.Value), &stands)
			if err = over(stands); err != nil {
				return "", err
			}
		}
		replaced = held.Value
		var wrote bool
		if found {
			wrote, err = estate.Swap(ctx, row, string(value), held.Version, author, kind.source(), e.now())
		} else {
			wrote, err = estate.Create(ctx, row, string(value), author, kind.source(), e.now())
		}
		if wrote {
			return replaced, nil
		}
		if err != nil {
			last = err
		}
	}
	return "", last
}

// putGrant records g as its name's grant, over whatever it had.
func (e *Engine) putGrant(ctx context.Context, fam coord.GrantFamily, g coord.OAuthGrant) error {
	fleet := e.backends.Fleet
	for range maxRetryRounds {
		held, found, err := fleet.OAuthGrant(ctx, fam, g.Name)
		if err != nil {
			return err
		}
		var wrote bool
		if found {
			g.Version = held.Version
			_, wrote, err = fleet.UpdateOAuthGrant(ctx, fam, g)
		} else {
			_, wrote, err = fleet.CreateOAuthGrant(ctx, fam, g)
		}
		if err != nil {
			return err
		}
		if wrote {
			return nil
		}
	}
	return errors.New("the grant kept changing")
}

// grantedScopes is what the token answer granted, else what was asked for
// (RFC 6749 reads silence as the request granted).
func grantedScopes(granted, asked []string) []string {
	if len(granted) > 0 {
		return granted
	}
	return append([]string{}, asked...)
}

// instantOrNil is t, or nil for the zero instant.
func instantOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// vendorSaid is a vendor's error code and description as a page or record may
// hold them: one line, redacted, bounded.
func vendorSaid(code, description string) string {
	said := strings.Join(strings.Fields(code), " ")
	if d := strings.Join(strings.Fields(description), " "); d != "" {
		said += ": " + d
	}
	return redactedOpening(said)
}

// oauthWords is an OAuth error as a record or a page holds it: the vendor's
// own words for a refusal, else the error, redacted and bounded.
func oauthWords(err error) string {
	var refused *oauth.Error
	if errors.As(err, &refused) {
		return vendorSaid(cmpOr(refused.Code, fmt.Sprintf("HTTP %d", refused.Status)), refused.Description)
	}
	return redactedOpening(err.Error())
}

// oauthWordsBytes bounds what a record or a page keeps of an OAuth error: the
// bound the oauth package keeps a vendor's own words to.
const oauthWordsBytes = 512

// redactedOpening is the first [oauthWordsBytes] of said's whole redaction:
// redacted first and cut after, reading one byte past the bound
// ([redact.Prefix]).
func redactedOpening(said string) string {
	opening, _ := redact.Prefix(said, oauthWordsBytes+1)
	return textcut.Bytes(opening, oauthWordsBytes)
}

// reloadForGrant re-activates the revision so every node reads the grant
// afresh, after a sign-in or a sign-out.
func (e *Engine) reloadForGrant(ctx context.Context, key, summary string, by iam.Actor) {
	e.forgetSource(key)
	writer := e.configWriterOrNil()
	if writer == nil {
		log.WarnContext(ctx, "oauth_grant_not_republished", "grant", key,
			"detail", "this node cannot re-activate the revision, so each node takes the new "+
				"grant at its next apply; POST /config/reload")
		return
	}
	if err := writer.Reload(ctx, summary, by); err != nil {
		log.ErrorContext(ctx, "oauth_grant_not_republished", "grant", key, "error", err,
			"detail", "the grant is kept, and each node takes it at its next apply; POST /config/reload")
	}
}

// Revocation is what a vendor was asked when a grant was given up.
type Revocation string

const (
	// RevokedAtVendor is a grant its vendor revoked.
	RevokedAtVendor Revocation = "revoked"
	// RevokeNotOffered is a vendor that publishes no revocation endpoint:
	// the grant is forgotten here and lapses there.
	RevokeNotOffered Revocation = "not_offered"
	// RevokeFailed is a vendor that could not be asked, or refused.
	RevokeFailed Revocation = "failed"
	// RevokeShared is a grant forgotten here and left at its vendor, since
	// revoking it would end another grant too ([GrantSignOut.Shared]).
	RevokeShared Revocation = "shared"
)

// GrantSignOut is what giving up a grant did.
type GrantSignOut struct {
	// Revocation is what the vendor answered; the grant is forgotten here
	// whatever it was.
	Revocation Revocation
	// Said is the vendor's words where the revocation failed.
	Said string
	// Shared is what else a revocation would have signed out, by what a person
	// calls each, where Revocation is [RevokeShared].
	Shared []string
	// By is whom an integration's grant was at, for the sentence about it
	// ([GrantSignOut.Sentence]).
	By signInVendor
}

// giveUp deletes name's sealed row, its public record and any sign-in in
// progress, first revoking the refresh token at the vendor unless keep
// answers what to report instead, with the client client resolves (the configuration before a
// removal, whose secret the new one may no longer name). It reports whether
// there was a grant, and re-activates nothing.
//
// ONLY WHAT WAS THERE WHEN IT BEGAN GOES. The vendor may take its time to
// answer, in which somebody can have signed in under that name again: a renewal
// keeps the grant's id and a sign-in makes another, so the id says which it is.
func (e *Engine) giveUp(ctx context.Context, kind grantKind, name string,
	client func(grantClient) (oauth.Client, error), keep func(sealedGrant) *GrantSignOut) (GrantSignOut, bool, error) {

	estate, err := e.fleetReady()
	if err != nil {
		return GrantSignOut{}, false, err
	}
	fam := kind.family()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthStoreBudget+time.Minute)
	defer cancel()
	fleet := e.backends.Fleet
	out := GrantSignOut{Revocation: RevokeNotOffered}
	row := grantRow(fam, name)
	held, sealedFound, err := estate.Held(ctx, row)
	if err != nil {
		return GrantSignOut{}, false, fmt.Errorf("engine: read the grant: %w", err)
	}
	record, recordFound, err := fleet.OAuthGrant(ctx, fam, name)
	if err != nil {
		return GrantSignOut{}, false, fmt.Errorf("engine: read the grant record: %w", err)
	}
	// FIRST, so that a sign-in under way does not land while the vendor is asked.
	if session, found, unread := fleet.OAuthSignIn(ctx, fam, name); unread == nil && found {
		_, _ = fleet.DeleteOAuthSignIn(ctx, fam, name, session.Version)
	}
	if sealedFound {
		var grant sealedGrant
		_ = json.Unmarshal([]byte(held.Value), &grant)
		kept, revoked := keep(grant), ""
		if kept != nil {
			out = *kept
		}
		// revoke has the vendor end what stands, and what a renewal moves that on to while it
		// is asked: renewing retires the token before, which may end nothing any more.
		revoke := func(stands string) {
			if kept == nil && stands != revoked {
				out, revoked = e.revokeHeld(ctx, kind, name, stands, client), stands
			}
		}
		revoke(held.Value)
		if err = deleteEnded(grant.Grant, func() (uuid.UUID, uint64, bool, error) {
			again, found, unread := estate.Held(ctx, row)
			var now sealedGrant
			_ = json.Unmarshal([]byte(again.Value), &now)
			held = again
			return now.Grant, again.Version, found, unread
		}, func(version uint64) (bool, error) {
			revoke(held.Value)
			return estate.DeleteAt(ctx, row, version)
		}); err != nil {
			return GrantSignOut{}, false, fmt.Errorf("engine: delete the grant: %w", err)
		}
	}
	if recordFound {
		if err = deleteEnded(record.Grant, func() (uuid.UUID, uint64, bool, error) {
			now, found, unread := fleet.OAuthGrant(ctx, fam, name)
			return now.Grant, now.Version, found, unread
		}, func(version uint64) (bool, error) { return fleet.DeleteOAuthGrant(ctx, fam, name, version) }); err != nil {
			return GrantSignOut{}, false, fmt.Errorf("engine: delete the grant record: %w", err)
		}
	}
	e.forgetSource(kind.key(name))
	return out, sealedFound || recordFound, nil
}

// deleteEnded deletes what read answers for as long as it is of the grant ended,
// reading it again where a renewal moved it on between the two.
func deleteEnded(ended uuid.UUID, read func() (uuid.UUID, uint64, bool, error), remove func(version uint64) (bool, error)) error {
	for {
		grant, version, found, err := read()
		if err != nil || !found || grant != ended {
			return err
		}
		if gone, err := remove(version); err != nil || gone {
			return err
		}
	}
}

// revokeHeld revokes a sealed grant at its vendor by the token in it, and says
// what came of it.
func (e *Engine) revokeHeld(ctx context.Context, kind grantKind, name, value string,
	resolve func(grantClient) (oauth.Client, error)) GrantSignOut {

	var grant sealedGrant
	err := json.Unmarshal([]byte(value), &grant)
	if token, _ := grant.token(); err != nil || token == "" {
		return GrantSignOut{Revocation: RevokeFailed, Said: "the kept grant could not be read"}
	}
	client := oauth.Client{Kind: grant.Client.Kind, ID: grant.Client.ID, Secret: grant.Client.Secret}
	if c, unresolved := resolve(grant.Client); unresolved == nil {
		client = c
	}
	return e.revoke(ctx, kind, name, client, grant)
}

// revoke has its vendor revoke g by the token in it, and says what came of it. IN TIME OF ITS
// OWN, which [oauth] bounds: what comes to it last may have none left, and nobody else could
// end the grant afterwards.
func (e *Engine) revoke(ctx context.Context, kind grantKind, name string, client oauth.Client, g sealedGrant) GrantSignOut {
	token, hint := g.token()
	revoked, err := oauth.Revoke(context.WithoutCancel(ctx), &g.Endpoints, client, token, hint)
	switch {
	case err != nil:
		log.WarnContext(ctx, kind.family().Owner+"_grant_not_revoked", "grant", name, "error", oauthWords(err),
			"detail", "the grant is forgotten here; it lapses at the vendor, or is revoked there by hand")
		return GrantSignOut{Revocation: RevokeFailed, Said: oauthWords(err)}
	case !revoked:
		return GrantSignOut{Revocation: RevokeNotOffered}
	}
	return GrantSignOut{Revocation: RevokedAtVendor}
}

// heldGrant reports whether name has a grant: the record every node reads, or
// the sealed row where only that is left.
func (e *Engine) heldGrant(ctx context.Context, fam coord.GrantFamily, name string) (bool, error) {
	estate, err := e.fleetReady()
	if err != nil {
		return false, err
	}
	if _, recorded, readErr := e.backends.Fleet.OAuthGrant(ctx, fam, name); readErr != nil || recorded {
		return recorded, readErr
	}
	_, found, err := estate.Held(ctx, grantRow(fam, name))
	return found, err
}

// signInNeeded is a grant that cannot be sent, in place of a token: nobody
// signed in, its vendor refused to renew it, it ended, or the configuration
// moved.
type signInNeeded struct {
	server string
	// integration is whether the grant is an integration's.
	integration bool
	// failure is the vendor's words for the renewal it refused, "" where none was.
	failure string
	// moved is the address the grant was issued for, where the server is no
	// longer configured.
	moved string
	// ended is that nothing renews the grant, and it ran out.
	ended bool
	// unconfigured is why the configuration no longer takes the grant, ""
	// where it does, changed whether it names another client or address since
	// the sign-in, and what the remedy where the usual one does not fit.
	unconfigured, what string
	changed            bool
}

func (s *signInNeeded) Error() string {
	if s.integration {
		switch {
		case s.unconfigured != "":
			return s.server + "'s sign-in is not used: " + s.unconfigured
		case s.failure != "":
			return fmt.Sprintf("%s's sign-in can no longer be renewed (%s); sign in again from its page",
				s.server, s.failure)
		case s.ended:
			return s.server + "'s sign-in ran out, and nothing renews it; sign in again from its page"
		}
		return s.server + " has no sign-in: nobody has signed in to it; sign in from its page"
	}
	switch {
	case s.unconfigured != "":
		return s.server + " is not started: " + s.unconfigured
	case s.moved != "":
		return fmt.Sprintf("%s is not started: its sign-in was made for %s, which is not the server's "+
			"address now; sign in again from its page", s.server, s.moved)
	case s.failure != "":
		return fmt.Sprintf("%s is not started: its vendor refused to renew the sign-in (%s); sign in "+
			"again from its page", s.server, s.failure)
	}
	return s.server + " is not started: nobody has signed in to it; sign in from its page"
}

func (s *signInNeeded) Unwrap() error {
	if s.integration {
		return ErrIntegrationSignInNeeded
	}
	return mcp.ErrSignInNeeded
}

// reason and remedy are s as a failed sign-in's two sentences.
func (s *signInNeeded) reason() string { return cmpOr(s.unconfigured, s.Error()) }

func (s *signInNeeded) remedy() string {
	switch {
	case s.what != "":
		return s.what
	case s.changed || s.moved != "":
		return "Start the sign-in again"
	case s.integration:
		return "Turn the integration on with its OAuth client, then sign in"
	}
	return "Add the server's oauth block, then sign in"
}

// grantSource is the token source name's grant is sent with, or why it may not
// be ([signInNeeded]).
//
// READ AFRESH at each call, so the pass a sign-in's re-activation runs reads
// the grant it wrote.
func (e *Engine) grantSource(ctx context.Context, kind grantKind, name string) (*oauthSource, *signInNeeded) {
	needed := &signInNeeded{server: name, integration: ofIntegration(kind)}
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, needed
	}
	g, found, err := e.lastGrant(ctx, kind, name)
	switch {
	case err != nil || !found:
	case g.Failed():
		needed.failure = g.Failure
	default:
		if needed = kind.usable(e, name, g); needed == nil {
			return e.sourceOf(kind, name, g.Grant), nil
		}
	}
	e.dropSource(kind.key(name))
	return nil, needed
}

// lastGrant is name's grant and whether it has one, as the fleet's record has
// it now, or as this node last read it where the store does not answer: one
// that blinks is not a sign-out. It fails only where there is nothing to go by.
func (e *Engine) lastGrant(ctx context.Context, kind grantKind, name string) (coord.OAuthGrant, bool, error) {
	key := kind.key(name)
	g, found, err := e.backends.Fleet.OAuthGrant(ctx, kind.family(), name)
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	switch {
	case err != nil:
		last := e.oauth.last[key]
		log.WarnContext(ctx, "oauth_grant_unread", "grant", key, "error", err, "used_last", last != nil,
			"detail", "the grant this node last read is used, where it read one")
		if last == nil {
			return coord.OAuthGrant{}, false, fmt.Errorf("engine: read %s's grant: %w", name, err)
		}
		return *last, true, nil
	case !found:
		delete(e.oauth.last, key)
		return coord.OAuthGrant{}, false, nil
	}
	if e.oauth.last == nil {
		e.oauth.last = map[string]*coord.OAuthGrant{}
	}
	e.oauth.last[key] = &g
	return g, true, nil
}

// sourceOf is this node's token source of the sign-in grant names, which
// another sign-in replaces.
func (e *Engine) sourceOf(kind grantKind, name string, grant uuid.UUID) *oauthSource {
	key := kind.key(name)
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	if s := e.oauth.sources[key]; s != nil && s.grant == grant {
		return s
	}
	if e.oauth.sources == nil {
		e.oauth.sources = map[string]*oauthSource{}
	}
	s := &oauthSource{engine: e, server: name, kind: kind, grant: grant}
	e.oauth.sources[key] = s
	return s
}

// dropSource drops this node's token source for the grant key names, and the
// token it holds.
func (e *Engine) dropSource(key string) {
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	delete(e.oauth.sources, key)
}

// forgetSource is [Engine.dropSource], and forgets what this node read of the
// grant.
func (e *Engine) forgetSource(key string) {
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	delete(e.oauth.sources, key)
	delete(e.oauth.last, key)
	delete(e.oauth.seen, key)
}

// forgetSeen has the grant key names read again at the next look at how it stands
// ([Engine.seenGrant]).
func (e *Engine) forgetSeen(key string) {
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	delete(e.oauth.seen, key)
}

// oauthSource is one grant's access token on this node: the
// [mcp.BearerSource] its requests send with, and the token's only holder.
//
// ONE SOURCE FOR EVERY GRANT, so sending, renewing ahead of expiry and the
// one renewal on a 401 share a path whether the token comes from a company's
// grant of any family ([oauthSource.renewGrant]) or an MCP server's service
// identity ([serviceIdentity.issue]).
type oauthSource struct {
	engine *Engine
	// server is the grant's name (the MCP server's, the integration kind, the
	// module's connection).
	server string
	// kind is the family of the grant the source renews, and grant its
	// sign-in; both unset for a service identity's source.
	kind  grantKind
	grant uuid.UUID
	// service is the service identity the source signs in as, nil for a
	// grant's source (mcpserviceidentity.go).
	service *serviceIdentity

	mu     sync.Mutex
	token  string
	expiry time.Time
	minted time.Time
}

// Token is the access token to send now, renewed first where it is about to
// run out ([oauthRenewAhead]).
func (s *oauthSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.engine.now()
	if s.token != "" && (s.expiry.IsZero() || now.Before(s.expiry.Add(-oauthRenewAhead))) {
		return s.token, nil
	}
	return s.renewLocked(ctx)
}

// Rejected renews the token a vendor refused, once: one already renewed since,
// or issued within [oauthFreshWindow], is answered as it is.
func (s *oauthSource) Rejected(ctx context.Context, refused string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && (refused != s.token || s.engine.now().Sub(s.minted) < oauthFreshWindow) {
		return s.token, nil
	}
	s.token = "" // the vendor takes it no more, so nobody is handed it again if this fails
	return s.renewLocked(ctx)
}

// renewLocked is issued a new access token and holds it. Called with s.mu
// held, which keeps two requests on this node from asking at once.
func (s *oauthSource) renewLocked(ctx context.Context) (string, error) {
	now := s.engine.now()
	issue := s.renewGrant
	if s.service != nil {
		issue = s.service.issue
	}
	tokens, err := issue(ctx)
	if err != nil {
		return "", err
	}
	s.token, s.expiry, s.minted = tokens.Access, tokens.Expiry, now
	return s.token, nil
}

// renewGrant renews the company's grant under the family's renewal lease
// (ADR-0075). Called with s.mu held.
func (s *oauthSource) renewGrant(ctx context.Context) (oauth.Tokens, error) {
	e, kind := s.engine, s.kind
	fam := kind.family()
	needed := func() *signInNeeded { return &signInNeeded{server: s.server, integration: ofIntegration(kind)} }
	estate, err := e.fleetReady()
	if err != nil {
		return oauth.Tokens{}, err
	}
	fleet := e.backends.Fleet
	record, found, err := fleet.OAuthGrant(ctx, fam, s.server)
	switch {
	case err != nil:
		return oauth.Tokens{}, fmt.Errorf("engine: read %s's grant: %w", s.server, err)
	case !found || record.Grant != s.grant:
		return oauth.Tokens{}, needed()
	case record.Failed():
		// REFUSED FOR GOOD ALREADY, on any node: the vendor is not asked again
		// until somebody signs in.
		n := needed()
		n.failure = record.Failure
		return oauth.Tokens{}, n
	}
	if unusable := kind.usable(e, s.server, record); unusable != nil {
		return oauth.Tokens{}, unusable
	}
	release := func() {}
	if !record.Fixed {
		if release, err = e.holdRenewal(ctx, fam, s.server); err != nil {
			return oauth.Tokens{}, err
		}
	}
	defer release()
	row := grantRow(fam, s.server)
	held, found, err := estate.Held(ctx, row)
	if err != nil {
		return oauth.Tokens{}, fmt.Errorf("engine: read %s's grant: %w", s.server, err)
	}
	var grant sealedGrant
	if !found || json.Unmarshal([]byte(held.Value), &grant) != nil || grant.Grant != s.grant {
		return oauth.Tokens{}, needed()
	}
	now := e.now()
	if record.Fixed {
		if record.Ended(now) {
			n := needed()
			n.ended = true
			return oauth.Tokens{}, n
		}
		return oauth.Tokens{Access: grant.Access, Expiry: grant.AccessEnds}, nil
	}
	client, err := kind.client(e, s.server, grant.Client)
	if err != nil {
		return oauth.Tokens{}, fmt.Errorf("engine: renew %s's sign-in: %w", s.server, err)
	}
	// IN TIME OF ITS OWN, as long as the lease holds others off: a vendor that rotates has retired
	// the token before by the time that it answers, whether whoever asked still waits or not.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), oauthRenewalLeaseTTL)
	defer stop()
	tokens, err := oauth.Refresh(ctx, &grant.Endpoints, client, grant.Refresh, now)
	var refused *oauth.Error
	if errors.As(err, &refused) && refused.Definitive() {
		said := oauthWords(err)
		e.recordRenewalRefused(ctx, fam, record, said)
		e.forgetSeen(kind.key(s.server))
		n := needed()
		n.failure = said
		return oauth.Tokens{}, n
	}
	if err != nil {
		log.WarnContext(ctx, fam.Owner+"_oauth_renewal_failed", "grant", s.server, "error", oauthWords(err),
			"detail", "the next request asks again")
		return oauth.Tokens{}, fmt.Errorf("engine: renew %s's sign-in: %s", s.server, oauthWords(err))
	}
	if tokens.Refresh != "" && tokens.Refresh != grant.Refresh {
		renewed := grant
		renewed.Refresh = tokens.Refresh
		// A REKEY MOVES THE ROW AND LEAVES IT THIS GRANT'S, so it is written over all the same.
		_, err := e.sealGrant(ctx, estate, kind, s.server, renewed, iam.Actor{Name: e.selfNode(), Kind: iam.ActorSystem},
			func(stands sealedGrant) error {
				switch {
				case stands.Grant != grant.Grant:
					return errGrantEnded
				case stands.Refresh != grant.Refresh:
					return errors.New("the kept grant was renewed by another node meanwhile")
				}
				return nil
			})
		if errors.Is(err, errGrantEnded) {
			// WHOEVER ENDED IT had the token before revoked, which this renewal had retired: the
			// new one is known here alone.
			if left := e.dropFresh(ctx, kind, s.server, client, renewed); left != "" {
				log.WarnContext(ctx, fam.Owner+"_oauth_renewal_left", "grant", s.server, "detail", strings.TrimPrefix(left, "; "))
			}
			return oauth.Tokens{}, needed()
		}
		if err != nil {
			// THE TOKEN IS STILL GOOD here; only the next renewal is lost.
			log.ErrorContext(ctx, fam.Owner+"_oauth_rotation_not_kept", "grant", s.server, "error", err,
				"detail", "the vendor rotated the refresh token and the new one could not be kept; "+
					"the next renewal asks for a sign-in")
		}
	}
	if expiry := instantOrNil(tokens.RefreshExpiry); expiry != nil {
		e.recordGrantExpiry(ctx, fam, record, *expiry)
	}
	return tokens, nil
}

// holdRenewal takes name's renewal lease in fam, waiting up to
// [oauthRenewalWait] for another node's renewal, and answers its release.
func (e *Engine) holdRenewal(ctx context.Context, fam coord.GrantFamily, name string) (func(), error) {
	release, err := e.holdShortLease(ctx, shortLease{resource: fam.Renewal.Resource(name), on: name,
		ttl: oauthRenewalLeaseTTL, wait: oauthRenewalWait})
	switch {
	case errors.Is(err, errLeaseHeld):
		return nil, fmt.Errorf("engine: another node is renewing %s's sign-in; the next request asks again", name)
	case err != nil:
		return nil, fmt.Errorf("engine: take %s's renewal lease: %w", name, err)
	}
	return release, nil
}

// recordRenewalRefused marks the grant as refused for good, in its vendor's
// words, so no node asks the vendor again until somebody signs in.
func (e *Engine) recordRenewalRefused(ctx context.Context, fam coord.GrantFamily, record coord.OAuthGrant, said string) {
	now := e.now()
	record.Failure, record.FailedAt = textcut.Bytes(said, coord.MaxGrantWords), &now
	if _, ok, err := e.backends.Fleet.UpdateOAuthGrant(ctx, fam, record); err != nil || !ok {
		log.WarnContext(ctx, fam.Owner+"_oauth_refusal_not_recorded", "grant", record.Name, "error", err,
			"detail", "the next renewal on any node asks the vendor again")
	}
	log.ErrorContext(ctx, fam.Owner+"_oauth_renewal_refused", "grant", record.Name, "said", said,
		"detail", "the grant needs somebody to sign in again")
}

// oauthExpiryDrift is by how much a grant's end may differ between two renewals and still
// be the same one: a server says how many whole seconds are left, and [oauth]'s 15-second
// budget bounds how long its answer was under way.
const oauthExpiryDrift = time.Minute

// recordGrantExpiry records when the grant now runs out, where the vendor moved it.
//
// ONE THAT MOVES ON WITH A RENEWAL is no end that anybody has to do something about: a
// grant of seven days that is renewed each hour would be told as about to run out for good
// ([coord.OAuthGrant.Ends]).
func (e *Engine) recordGrantExpiry(ctx context.Context, fam coord.GrantFamily, record coord.OAuthGrant, expiry time.Time) {
	if record.Expiry != nil {
		moved := expiry.Sub(*record.Expiry)
		if moved.Abs() <= oauthExpiryDrift {
			return
		}
		record.Rolls = moved > 0
	}
	record.Expiry = &expiry
	if _, _, err := e.backends.Fleet.UpdateOAuthGrant(ctx, fam, record); err != nil {
		log.WarnContext(ctx, fam.Owner+"_oauth_expiry_not_recorded", "grant", record.Name, "error", err)
	}
}
