package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/words"
)

// AN INTEGRATION'S GRANT (ADR-0178): the integration family of the company's
// grants (oauthgrant.go), one for each integration that a person signs in to. It
// is a module's (modulegrant.go), or a consent product's: a Google product that
// refuses service accounts (googleauth.Consent). That one signs in at Google's
// fixed endpoints as the company's own OAuth client, asks for the scopes its
// seats' levels need and keeps the grant only if Google granted exactly those.
// Signing in again never revokes the grant it replaces, and giving one up
// revokes it only where that ends no other live grant of the company's.

// integrationKeyPrefix marks an integration grant's key ([grantKind.key]): no
// MCP server name holds a '/'.
const integrationKeyPrefix = "integration/"

// The refusals of an integration's sign-in.
var (
	// ErrIntegrationSignInNeeded is an integration whose grant nobody holds,
	// or whose vendor refused to renew it.
	ErrIntegrationSignInNeeded = errors.New("engine: the integration needs somebody to sign in with its vendor")
	// ErrNoIntegrationSignIn is an integration nobody signs in to: a kind that
	// is no consent product, a module's that has nobody do so, or none at all.
	ErrNoIntegrationSignIn = errors.New("engine: this integration is not signed in to with a person's consent")
	// ErrIntegrationNotSignedIn is a sign-out of an integration nobody
	// signed in to.
	ErrIntegrationNotSignedIn = errors.New("engine: nobody is signed in to the integration")
)

// integrationKind is a [grantKind] of the integration family.
type integrationKind interface {
	grantKind
	// vendor is whom name's grant is at.
	vendor(e *Engine, name string) signInVendor
	// before is whom name's grant is at, and as what it is revoked there,
	// under a configuration that may be gone.
	before(ctx context.Context, e *Engine, was *config.Company, name string) (signInVendor,
		func(grantClient) (oauth.Client, error))
	// ends reports whether revoking a grant made as clientID at issuer ends
	// other's too.
	ends(clientID, issuer string, other coord.OAuthGrant) bool
}

// integrationKindOf is the kind of the integration of that name.
func integrationKindOf(name string) integrationKind {
	if _, consent := googleauth.ConsentOf(integration.Kind(name)); consent {
		return consentGrants{}
	}
	return moduleGrants{}
}

// signInVendor is whom a person signed in at, as a sentence about ending it
// names them.
type signInVendor struct {
	// Name is what a person calls them, and ByHand how that person ends the
	// access there themselves: a sentence without its full stop, "" where
	// nobody said how.
	Name, ByHand string
}

func (v signInVendor) byHand() string {
	return cmpOr(v.ByHand, "Remove Crewlet in "+v.Name+"'s own settings to end the access there")
}

// integrationGrants is what every kind of the integration family shares.
type integrationGrants struct{}

func (integrationGrants) family() coord.GrantFamily { return coord.IntegrationGrantFamily }
func (integrationGrants) source() secrets.Source    { return secrets.SourceIntegrationSignIn }
func (integrationGrants) key(name string) string    { return integrationKeyPrefix + name }
func (integrationGrants) page() string {
	return "the integration's page in Settings, Integrations"
}

// revokesReplaced is false: a revocation may end every grant that the person
// made to the client, as Google's does for all of the client's project, and so
// the one just sealed. The one before is held nowhere and lapses there.
func (integrationGrants) revokesReplaced() bool { return false }

// keepFresh leaves a refused grant unrevoked where revoking it would end a live
// one too: this integration's own, signed in before, or another's
// ([integrationKind.ends]), as a sign-out does.
func (integrationGrants) keepFresh(ctx context.Context, e *Engine, name string, g sealedGrant) string {
	kind := integrationKindOf(name)
	ending, err := e.alsoEnded(ctx, kind, name, g)
	if err == nil {
		var held bool
		if _, held, err = e.backends.Fleet.OAuthGrant(ctx, coord.IntegrationGrantFamily, name); held {
			ending = append([]string{kind.title(e, name)}, ending...)
		}
	}
	by := kind.vendor(e, name)
	left := "nothing was kept, and nothing was revoked at " + by.Name + ", since "
	switch {
	case err != nil:
		return left + "the other sign-ins could not be read. " + by.byHand()
	case len(ending) > 0:
		return left + "that would also end " + signInsOf(ending) + ". " + by.byHand()
	}
	return ""
}

// signInsOf is the sign-ins of what titles name, in a sentence.
func signInsOf(titles []string) string {
	said := make([]words.Said, len(titles))
	for i, title := range titles {
		said[i] = words.Said(title)
	}
	return words.And(said) + "'s sign-in"
}

// alsoEnded is every other live integration grant that revoking g, which is
// name's, would end too, by what a person calls each.
func (e *Engine) alsoEnded(ctx context.Context, kind integrationKind, name string, g sealedGrant) ([]string, error) {
	grants, err := e.backends.Fleet.ListOAuthGrants(ctx, coord.IntegrationGrantFamily)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, other := range grants {
		if other.Name != name && !other.Failed() && kind.ends(g.Client.ID, g.Endpoints.Issuer, other) {
			out = append(out, integrationKindOf(other.Name).title(e, other.Name))
		}
	}
	return out, nil
}

// consentGrants is the [integrationKind] of a consent product.
type consentGrants struct{ integrationGrants }

func (consentGrants) keepsFixed() bool { return false }

func (consentGrants) at(said, issuer string) bool { return mcpGrants{}.at(said, issuer) }

func (consentGrants) title(_ *Engine, kind string) string {
	if p, ok := googleauth.ConsentOf(integration.Kind(kind)); ok {
		return p.Name
	}
	return kind
}

func (consentGrants) vendor(*Engine, string) signInVendor {
	return signInVendor{Name: "Google", ByHand: "Remove Crewlet at myaccount.google.com to end the access there"}
}

func (k consentGrants) before(_ context.Context, e *Engine, was *config.Company, kind string) (signInVendor,
	func(grantClient) (oauth.Client, error)) {

	secret := ""
	if p, ok := googleauth.ConsentOf(integration.Kind(kind)); ok && was != nil {
		client, _ := p.Client(was)
		secret = client.Secret
	}
	return k.vendor(e, kind), func(c grantClient) (oauth.Client, error) { return e.consentClient(c.ID, secret) }
}

// ends is for every grant whose client is in the same Cloud project
// ([googleauth.ProjectNumber]).
func (consentGrants) ends(clientID, _ string, other coord.OAuthGrant) bool {
	project, known := googleauth.ProjectNumber(clientID)
	its, itsKnown := googleauth.ProjectNumber(other.ClientID)
	return known && itsKnown && its == project || other.ClientID == clientID
}

// accept keeps the grant only where Google granted exactly the scopes asked.
func (consentGrants) accept(tokens oauth.Tokens, asked []string) ([]string, error) {
	if err := googleauth.CheckConsentScope(asked, tokens.Scopes); err != nil {
		return nil, err
	}
	return slices.Clone(tokens.Scopes), nil
}

// refused adds the Testing-mode reading to an invalid_grant that came about a
// week after the sign-in.
func (consentGrants) refused(g coord.OAuthGrant, said string, now time.Time) string {
	if strings.HasPrefix(said, "invalid_grant") && googleauth.LooksLikeTestingMode(g.At, now) {
		return said + ". " + googleauth.TestingModeHint
	}
	return said
}

// consentConfigured is kind's consent product and the client the running
// configuration names for it, or why there is none.
func (e *Engine) consentConfigured(kind string) (googleauth.Consent, googleauth.ConsentClient, *signInNeeded) {
	needed := func(why string) *signInNeeded {
		return &signInNeeded{server: kind, integration: true, unconfigured: why}
	}
	p, ok := googleauth.ConsentOf(integration.Kind(kind))
	if !ok {
		return googleauth.Consent{}, googleauth.ConsentClient{}, needed("it is not signed in to with a person's consent")
	}
	c := e.Company()
	if c == nil || c.Config == nil {
		return p, googleauth.ConsentClient{}, needed("no configuration is running")
	}
	client, on := p.Client(c.Config)
	switch {
	case !on:
		return p, client, needed("the integration is turned off")
	case client.ID == "" || client.Secret == "":
		return p, client, needed("no Google sign-in client is set; add it on the Google page's Settings tab")
	}
	return p, client, nil
}

// usable holds a grant back while its integration is off or names no client,
// and one made as another client than the configuration names now: Google
// renews a refresh token only for the client it was issued to.
func (consentGrants) usable(e *Engine, kind string, g coord.OAuthGrant) *signInNeeded {
	_, client, needed := e.consentConfigured(kind)
	if needed != nil {
		return needed
	}
	if g.ClientID != client.ID {
		return &signInNeeded{server: kind, integration: true, changed: true,
			unconfigured: "the integration's OAuth client changed since the sign-in; sign in again"}
	}
	return nil
}

func (consentGrants) client(e *Engine, kind string, c grantClient) (oauth.Client, error) {
	_, configured, needed := e.consentConfigured(kind)
	if needed != nil {
		return oauth.Client{}, needed
	}
	return e.consentClient(c.ID, configured.Secret)
}

// consentClient is the company's own client with its secret resolved now.
func (e *Engine) consentClient(id, secret string) (oauth.Client, error) {
	env := e.resolver()
	if missing := env.Missing(secret); len(missing) > 0 {
		return oauth.Client{}, fmt.Errorf("the OAuth client secret reads %s, which is not set",
			strings.Join(missing, ", "))
	}
	return oauth.Client{Kind: catalogue.ClientOwn, ID: id, Secret: env.Value(secret)}, nil
}

// consentEndpoints are Google's consent endpoints, or a test's fake vendor.
func (e *Engine) consentEndpoints() *mcp.OAuthEndpoints {
	if e.oauth.consentAt != nil {
		ep := *e.oauth.consentAt
		return &ep
	}
	return &mcp.OAuthEndpoints{
		Server: googleauth.ConsentIssuer, Issuer: googleauth.ConsentIssuer,
		Authorization: googleauth.ConsentAuthorizeURL, Token: googleauth.ConsentTokenURL,
		Revocation: googleauth.ConsentRevokeURL, PKCEMethods: []string{oauth.MethodS256},
		TokenAuthMethods: []string{"client_secret_basic", "client_secret_post"},
	}
}

// StartIntegrationSignIn begins kind's sign-in as by. A consent product's is as
// the company's own client at Google's endpoints, for exactly the scopes the
// product's seats need now, and a module's as its file says
// ([Engine.startModuleSignIn]).
func (e *Engine) StartIntegrationSignIn(ctx context.Context, kind integration.Kind, by iam.Actor) (SignInStarted, error) {
	p, client, needed := e.consentConfigured(string(kind))
	switch {
	case p.Kind == "":
		return e.startModuleSignIn(ctx, string(kind), by)
	case needed != nil:
		return SignInStarted{}, &SignInRefusal{Status: http.StatusConflict, Reason: needed.Error(),
			Remedy: needed.remedy()}
	}
	if _, err := e.fleetReady(); err != nil {
		return SignInStarted{}, err
	}
	redirect := e.CallbackURL()
	if redirect == "" {
		return SignInStarted{}, ErrNoCallbackAddress
	}
	if _, err := e.consentClient(client.ID, client.Secret); err != nil {
		return SignInStarted{}, &SignInRefusal{Status: http.StatusConflict, Reason: err.Error(),
			Remedy: "Set it in Settings, Secrets, then sign in"}
	}
	scopes, err := googleauth.ConsentScopes(p, e.Company().Config)
	if err != nil {
		return SignInStarted{}, err
	}
	return e.startSignIn(ctx, signInStart{kind: consentGrants{}, name: string(kind), ep: e.consentEndpoints(),
		client: grantClient{Kind: catalogue.ClientOwn, ID: client.ID}, scopes: scopes,
		redirect: redirect, extra: googleauth.ConsentParams()}, by)
}

// IntegrationSignIn reads an integration's sign-in by id, for the page that
// polls it.
func (e *Engine) IntegrationSignIn(ctx context.Context, id uuid.UUID) (coord.OAuthSignIn, error) {
	return e.signInByID(ctx, coord.IntegrationGrantFamily, id)
}

// IntegrationGrant reads kind's grant, its public half.
func (e *Engine) IntegrationGrant(ctx context.Context, kind integration.Kind) (coord.OAuthGrant, bool, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return coord.OAuthGrant{}, false, errors.New("engine: this engine holds no fleet store")
	}
	return e.backends.Fleet.OAuthGrant(ctx, coord.IntegrationGrantFamily, string(kind))
}

// IntegrationSignedIn reports whether somebody is signed in to kind for the
// company, and what they signed in with still stands.
func (e *Engine) IntegrationSignedIn(ctx context.Context, kind integration.Kind) (bool, error) {
	if _, consent := googleauth.ConsentOf(kind); !consent {
		return e.moduleSignedIn(ctx, string(kind))
	}
	g, found, err := e.IntegrationGrant(ctx, kind)
	return found && !g.Failed(), err
}

// SignInClientSubject is the subject of a consent product's finding that no
// Google sign-in client is set.
const SignInClientSubject = "integrations.google_cloud.sign_in_client"

// IntegrationGrantFinding is what kind's pass reports of its grant: nil while
// it renews, `credential_missing` while no sign-in client is set or nobody has
// signed in, and `credential_rejected` once its vendor refused it for good, in
// the vendor's redacted words. It raises where the store could not be read.
func (e *Engine) IntegrationGrantFinding(ctx context.Context, kind integration.Kind) (*integration.Finding, error) {
	if _, client, _ := e.consentConfigured(string(kind)); client.ID == "" {
		return &integration.Finding{Kind: integration.FindingCredentialMissing, Subject: SignInClientSubject,
			Detail: "No Google sign-in client is set, so nobody can sign in yet.",
			Remedy: "Add the sign-in client on the Google page's Settings tab, then sign in."}, nil
	}
	g, found, err := e.IntegrationGrant(ctx, kind)
	switch {
	case err != nil:
		return nil, err
	case !found:
		return &integration.Finding{Kind: integration.FindingCredentialMissing,
			Detail: "Waiting for a person to sign in with Google and allow access."}, nil
	case g.Failed():
		return &integration.Finding{Kind: integration.FindingCredentialRejected,
			Detail: "Google no longer accepts the sign-in: " + g.Failure}, nil
	}
	return nil, nil
}

// IntegrationCredential is an integration's consent grant as its product sends
// with it: the token, renewed ahead of expiry, and one renewal on a 401.
type IntegrationCredential struct{ source *oauthSource }

// IntegrationCredential is kind's grant to send with, or why there is none
// (an error wrapping [ErrIntegrationSignInNeeded]).
func (e *Engine) IntegrationCredential(ctx context.Context, kind integration.Kind) (IntegrationCredential, error) {
	s, needed := e.grantSource(ctx, consentGrants{}, string(kind))
	if needed != nil {
		return IntegrationCredential{}, needed
	}
	return IntegrationCredential{source: s}, nil
}

// Do sends one request with the grant's token: send is called with the token,
// and once more with a renewed one where the vendor answered 401 (ADR-0075).
func (c IntegrationCredential) Do(ctx context.Context,
	send func(ctx context.Context, token string) (*http.Response, error)) (*http.Response, error) {

	token, err := c.source.Token(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := send(ctx, token)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	_ = resp.Body.Close()
	renewed, err := c.source.Rejected(ctx, token)
	if err != nil {
		return nil, err
	}
	return send(ctx, renewed)
}

// RecordIntegrationAccounts records the vendor accounts kind's grant reached
// when its product last looked, at the version read.
func (e *Engine) RecordIntegrationAccounts(ctx context.Context, kind integration.Kind, accounts []string) error {
	accounts = slices.Sorted(slices.Values(accounts))
	for range maxRetryRounds {
		g, found, err := e.IntegrationGrant(ctx, kind)
		switch {
		case err != nil:
			return err
		case !found:
			return ErrIntegrationNotSignedIn
		}
		if slices.Equal(g.Accounts, accounts) {
			return nil
		}
		g.Accounts = accounts
		_, wrote, err := e.backends.Fleet.UpdateOAuthGrant(ctx, coord.IntegrationGrantFamily, g)
		if err != nil || wrote {
			return err
		}
	}
	return errors.New("engine: the integration's grant kept changing")
}

// SignOutIntegration gives up kind's grant ([Engine.RevokeIntegrationGrant])
// and re-activates the revision so every node stops sending it;
// [ErrIntegrationNotSignedIn] where there is none.
func (e *Engine) SignOutIntegration(ctx context.Context, kind integration.Kind, by iam.Actor) (GrantSignOut, error) {
	c := e.Company()
	if c == nil {
		return GrantSignOut{}, errors.New("engine: no configuration is running")
	}
	out, held, err := e.RevokeIntegrationGrant(ctx, c.Config, kind)
	if err != nil {
		return GrantSignOut{}, err
	}
	if !held {
		return GrantSignOut{}, ErrIntegrationNotSignedIn
	}
	log.InfoContext(ctx, "integration_signed_out", "grant", string(kind), "by", by.Name,
		"revocation", string(out.Revocation))
	e.reloadForGrant(ctx, integrationKeyPrefix+string(kind), "reload: signed out of integration "+string(kind), by)
	return out, nil
}

// RevokeIntegrationGrant deletes kind's sealed row, record and any sign-in in
// progress, reporting whether there was a grant. It revokes the grant at its
// vendor only where that ends no other live one of the company's
// ([integrationKind.ends]).
//
// BEFORE IS THE CONFIGURATION BEFORE a disconnect: the client secret it names
// authenticates the revocation, which the new configuration may not name.
func (e *Engine) RevokeIntegrationGrant(ctx context.Context, before *config.Company, kind integration.Kind) (GrantSignOut, bool, error) {
	of := integrationKindOf(string(kind))
	by, client := of.before(ctx, e, before, string(kind))
	out, held, err := e.giveUp(ctx, of, string(kind), client,
		func(g sealedGrant) *GrantSignOut {
			others, err := e.alsoEnded(ctx, of, string(kind), g)
			switch {
			case err != nil:
				// NOT KNOWN TO BE ALONE, SO KEPT: a revocation cannot be
				// taken back, and a grant left there lapses unused.
				return &GrantSignOut{Revocation: RevokeFailed,
					Said: "the other sign-ins could not be read, so nothing was asked of it"}
			case len(others) > 0:
				return &GrantSignOut{Revocation: RevokeShared, Shared: others}
			}
			return nil
		})
	out.By = by
	return out, held, err
}

// GiveUpIntegrationGrant is [Engine.RevokeIntegrationGrant] in the plain words
// a disconnect answers (configapi.Grants): the revocation, the sentence a
// person reads about it, and whether there was a grant. A built-in kind that is
// no consent product has none.
//
// WHAT A CONNECTION'S MODULE RENEWS GOES TOO: a forced disconnect runs no teardown, and no
// operator surface names what would stay ([Engine.dropRenewed]).
func (e *Engine) GiveUpIntegrationGrant(ctx context.Context, before *config.Company, kind string) (string, string, bool, error) {
	var left error
	if integration.Kind(kind).Valid() {
		if _, consent := googleauth.ConsentOf(integration.Kind(kind)); !consent {
			return "", "", false, nil
		}
	} else if left = e.dropRenewed(ctx, kind); left != nil {
		left = fmt.Errorf("deleting the tokens it renews: %w", left)
	}
	out, held, err := e.RevokeIntegrationGrant(ctx, before, integration.Kind(kind))
	if err = errors.Join(err, left); err != nil || !held {
		return "", "", held, err
	}
	return string(out.Revocation), out.Sentence(), true, nil
}

// Sentence is what a person reads about an integration's grant given up: what
// its vendor was asked, and where the access may still stand, why and how they
// end it.
func (o GrantSignOut) Sentence() string {
	const deleted = "Crewlet deleted its copy"
	switch o.Revocation {
	case RevokedAtVendor:
		return deleted + " and " + o.By.Name + " revoked the access."
	case RevokeShared:
		return deleted + " and left the access at " + o.By.Name + ", since ending that also ends " +
			signInsOf(o.Shared) + ". " + o.By.byHand() + "."
	case RevokeFailed:
		return deleted + ", and " + o.By.Name + " did not revoke the access (" + o.Said + "). " + o.By.byHand() + "."
	}
	return deleted + ". The access may still stand at " + o.By.Name + ". " + o.By.byHand() + "."
}
