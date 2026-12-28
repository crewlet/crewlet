package engine

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/mcp/oauth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A PERSON'S SIGN-IN AT A MODULE'S APP (ADR-0178): one grant of the integration
// family for each connection whose module has somebody sign in
// ([module.SignIn]), by the connection's name. Its file says where that is, as
// which app and for what, and the engine keeps, renews and ends it as it does
// every other grant (oauthgrant.go). It goes out with the module's requests
// ([call.Options.SignIn]), and what became of it is told on the connection's
// page ([connection.Connection.SignIn]).

// moduleGrants is the [integrationKind] of a module's connection.
type moduleGrants struct{ integrationGrants }

// keepsFixed is true: an app may have no other kind of grant, and its page says
// ahead when a person has to sign in again.
func (moduleGrants) keepsFixed() bool { return true }

// at holds an authorization server to its origin: a file has the page a person
// signs in on, and not what the server calls itself.
func (moduleGrants) at(said, issuer string) bool { return addressOrigin(said) == addressOrigin(issuer) }

func (moduleGrants) title(e *Engine, name string) string {
	if company := e.Company(); company != nil {
		return seataccess.KindNameIn(company.Config, integration.Kind(name))
	}
	return name
}

func (moduleGrants) vendor(e *Engine, name string) signInVendor {
	c, err := e.connection(name)
	if err != nil {
		return signInVendor{Name: name}
	}
	return signInVendor{Name: c.Module.Title, ByHand: c.SignedOutByHand()}
}

// before reads the modules of was where nobody did yet: a disconnect has the
// document only decoded.
func (moduleGrants) before(ctx context.Context, e *Engine, was *config.Company, name string) (signInVendor,
	func(grantClient) (oauth.Client, error)) {

	by, secret := signInVendor{Name: name}, ""
	if was != nil {
		if len(was.UnreadModules()) > 0 && e.modules != nil {
			_ = was.AttachModules(ctx, e.modules) // One that can't be read is the next line's to find.
		}
		if c, err := connection.Of(was, name); err == nil {
			by = signInVendor{Name: c.Module.Title, ByHand: c.SignedOutByHand()}
			if in, unfinished := c.SignIn(e.LookupSecret); unfinished == nil && in != nil {
				secret = in.ClientSecret
			}
		}
	}
	return by, func(c grantClient) (oauth.Client, error) {
		return oauth.Client{Kind: catalogue.ClientOwn, ID: c.ID, Secret: secret}, nil
	}
}

// ends is for every grant at the same authorization server: whether it ends one
// app's alone or a person's every grant is the vendor's to know, and what is
// ended can't be brought back.
func (moduleGrants) ends(_, issuer string, other coord.OAuthGrant) bool {
	return addressOrigin(other.Issuer) == addressOrigin(issuer)
}

// accept takes whatever was granted: a person may have left something out, and
// what that keeps from working is told on the connection's page.
func (moduleGrants) accept(tokens oauth.Tokens, asked []string) ([]string, error) {
	return grantedScopes(tokens.Scopes, asked), nil
}

func (moduleGrants) refused(_ coord.OAuthGrant, said string, _ time.Time) string { return said }

// usable holds a grant back once the setup names another app, or its module's
// file another server: what the company was given there is sent to neither.
func (moduleGrants) usable(e *Engine, name string, g coord.OAuthGrant) *signInNeeded {
	needed := &signInNeeded{server: name, integration: true}
	c, err := e.connection(name)
	if err != nil {
		needed.unconfigured, needed.what = "the integration is not connected", "Connect it, then sign in"
		return needed
	}
	in, err := c.SignIn(e.LookupSecret)
	switch {
	case err != nil:
		needed.unconfigured = "the setup of " + c.Module.Title + " is not finished"
		needed.what = cmp.Or(c.BeforeSignIn(err), "Finish it") + ", then sign in"
		return needed
	case in == nil:
		needed.unconfigured, needed.what = c.Module.Title+" has nobody sign in any more", "Nothing to do"
		return needed
	case madeElsewhere(in, g):
		needed.unconfigured, needed.changed = "the app or the address changed since the sign-in; sign in again", true
		return needed
	}
	return nil
}

// madeElsewhere reports whether g is of another app than in is made as, or at
// another server.
func madeElsewhere(in *connection.SignIn, g coord.OAuthGrant) bool {
	return g.ClientID != in.ClientID || addressOrigin(g.Issuer) != addressOrigin(in.Authorize)
}

func (moduleGrants) client(e *Engine, name string, c grantClient) (oauth.Client, error) {
	of, err := e.connection(name)
	if err != nil {
		return oauth.Client{}, err
	}
	in, err := of.SignIn(e.LookupSecret)
	if err != nil {
		return oauth.Client{}, err
	}
	if in == nil {
		return oauth.Client{}, ErrNoIntegrationSignIn
	}
	return oauth.Client{Kind: catalogue.ClientOwn, ID: c.ID, Secret: in.ClientSecret}, nil
}

// addressOrigin is the scheme and host of an address, and the address itself where
// it has none.
func addressOrigin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return address
	}
	return u.Scheme + "://" + u.Host
}

// endpointsOf is where in has a person sign in, as the engine's own client for
// that reads it.
//
// AN ADDRESS THAT A PERSON OF THE COMPANY'S GAVE may be on their own network,
// as a tool server's is. Any other is somebody else's to choose, so each is
// reached over https and never on a private address
// ([mcp.OAuthEndpoints.Server]).
func endpointsOf(in *connection.SignIn) *mcp.OAuthEndpoints {
	ep := &mcp.OAuthEndpoints{
		Issuer: addressOrigin(in.Authorize), Authorization: in.Authorize, Token: in.Token, Revocation: in.Revoke,
		PKCEMethods: []string{oauth.MethodS256}, TokenAuthMethods: []string{"client_secret_basic"},
		ScopeSeparator: in.Separator,
	}
	if in.InForm {
		ep.TokenAuthMethods = []string{"client_secret_post"}
	}
	if in.Given {
		ep.Server = addressOrigin(in.Token)
	}
	return ep
}

// startModuleSignIn is [Engine.StartIntegrationSignIn] for the connection of
// that name.
func (e *Engine) startModuleSignIn(ctx context.Context, name string, by iam.Actor) (SignInStarted, error) {
	c, err := e.connection(name)
	switch {
	case errors.Is(err, connection.ErrNone):
		return SignInStarted{}, ErrNoIntegrationSignIn
	case err != nil:
		return SignInStarted{}, err
	}
	in, err := c.SignIn(e.LookupSecret)
	if before := c.BeforeSignIn(err); before != "" {
		return SignInStarted{}, &SignInRefusal{Status: http.StatusConflict,
			Reason: "the setup of " + c.Module.Title + " is not finished", Remedy: before + ", then sign in"}
	}
	switch {
	case err != nil:
		return SignInStarted{}, err
	case in == nil:
		return SignInStarted{}, ErrNoIntegrationSignIn
	}
	if _, err = e.fleetReady(); err != nil {
		return SignInStarted{}, err
	}
	redirect := e.CallbackURL()
	if redirect == "" {
		return SignInStarted{}, ErrNoCallbackAddress
	}
	return e.startSignIn(ctx, signInStart{kind: moduleGrants{}, name: name, ep: endpointsOf(in),
		client: grantClient{Kind: catalogue.ClientOwn, ID: in.ClientID}, scopes: in.Scopes,
		redirect: redirect, extra: in.Query}, by)
}

// seenGrant is a connection's grant as this node read it for the revision of,
// at an instant of its own clock.
type seenGrant struct {
	of *Company
	at time.Time
	g  coord.OAuthGrant
}

// seenGrant is the grant of the connection of that name, read again after
// [seenFor]: a read for the atlas signs thousands of requests with it.
//
// WITHIN ONE REVISION, since each sign-in and sign-out is another, and that
// NOBODY IS SIGNED IN IS READ EACH TIME: somebody waits for that to change.
func (e *Engine) seenGrant(ctx context.Context, name string) (coord.OAuthGrant, bool, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return coord.OAuthGrant{}, false, errors.New("engine: this engine holds no fleet store")
	}
	key, company, now := moduleGrants{}.key(name), e.Company(), e.now()
	e.oauth.mu.Lock()
	held, ok := e.oauth.seen[key]
	e.oauth.mu.Unlock()
	if ok && held.of == company && now.Sub(held.at) < seenFor {
		return held.g, true, nil
	}
	g, found, err := e.lastGrant(ctx, moduleGrants{}, name)
	if err != nil || !found {
		return coord.OAuthGrant{}, false, err
	}
	e.oauth.mu.Lock()
	defer e.oauth.mu.Unlock()
	if e.oauth.seen == nil {
		e.oauth.seen = map[string]seenGrant{}
	}
	e.oauth.seen[key] = seenGrant{of: company, at: now, g: g}
	return g, true, nil
}

// ModuleSignIn is how the company's sign-in stands at the connection of that
// name ([call.Options.SignIn]), nil where nobody signed in, which is so for one
// that isn't there.
func (e *Engine) ModuleSignIn(ctx context.Context, name string) (*call.SignIn, error) {
	c, err := e.connection(name)
	switch {
	case errors.Is(err, connection.ErrNone):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return e.signInAt(ctx, c)
}

// signInAt is [Engine.ModuleSignIn] for c, which may be a change of the
// connection that nobody saved yet: a sign-in that c would hold back says so.
func (e *Engine) signInAt(ctx context.Context, c *connection.Connection) (*call.SignIn, error) {
	if c.Module.SignIn() == nil {
		return nil, nil
	}
	g, found, err := e.seenGrant(ctx, c.Name)
	if err != nil || !found {
		return nil, err
	}
	in, err := c.SignIn(e.LookupSecret)
	if err != nil {
		return nil, err
	}
	now := e.now()
	out := &call.SignIn{ID: g.Grant.String(), Scopes: g.Scopes}
	out.Ends, _ = g.Ends(now)
	switch {
	case madeElsewhere(in, g):
		out.Over = &call.Over{Changed: true}
	case g.Failed():
		out.Over = &call.Over{Says: g.Failure}
	case g.Ended(now):
		out.Over = &call.Over{}
	default:
		source := e.sourceOf(moduleGrants{}, c.Name, g.Grant)
		out.Token = func(ctx context.Context) (string, error) {
			token, err := source.Token(ctx)
			return token, overOf(err)
		}
		if !g.Fixed {
			// WHAT COMES OF IT is said by the next Token.
			out.Refused = func(ctx context.Context, token string) { _, _ = source.Rejected(ctx, token) }
		}
	}
	return out, nil
}

// overOf is why there is no token, as whoever sends with it reads it: a
// [call.Over] where a person has to sign in again, else err.
func overOf(err error) error {
	needed, ok := errors.AsType[*signInNeeded](err)
	switch {
	case !ok:
		return err
	case needed.failure != "":
		return &call.Over{Says: needed.failure}
	case needed.changed:
		return &call.Over{Changed: true}
	case needed.ended:
		return &call.Over{}
	}
	return err
}

// moduleSignedIn is [Engine.IntegrationSignedIn] for a connection. One whose
// setup is not finished has nobody signed in.
func (e *Engine) moduleSignedIn(ctx context.Context, name string) (bool, error) {
	in, err := e.ModuleSignIn(ctx, name)
	if _, unfinished := errors.AsType[*module.Missing](err); unfinished {
		return false, nil
	}
	return in != nil && in.Over == nil, err
}
