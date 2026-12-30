package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/words"
)

// AN INTEGRATION'S GRANT (ADR-0178): the integration family of the company's
// grants (oauthgrant.go), one for each connection to a module that a person
// signs in to (modulegrant.go). Signing in again never revokes the grant it
// replaces, and giving one up revokes it only where that ends no other live
// grant of the company's.

// integrationKeyPrefix marks an integration grant's key ([grantKind.key]): no
// MCP server name holds a '/'.
const integrationKeyPrefix = "integration/"

// The refusals of an integration's sign-in.
var (
	// ErrIntegrationSignInNeeded is an integration whose grant nobody holds,
	// or whose vendor refused to renew it.
	ErrIntegrationSignInNeeded = errors.New("engine: the integration needs somebody to sign in with its vendor")
	// ErrNoIntegrationSignIn is an integration nobody signs in to: a built-in
	// one, a module's that has nobody do so, or none at all.
	ErrNoIntegrationSignIn = errors.New("engine: this integration is not signed in to with a person's consent")
	// ErrIntegrationNotSignedIn is a sign-out of an integration nobody
	// signed in to.
	ErrIntegrationNotSignedIn = errors.New("engine: nobody is signed in to the integration")
)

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

func (moduleGrants) family() coord.GrantFamily { return coord.IntegrationGrantFamily }
func (moduleGrants) source() secrets.Source    { return secrets.SourceIntegrationSignIn }
func (moduleGrants) key(name string) string    { return integrationKeyPrefix + name }
func (moduleGrants) page() string {
	return "the integration's page under " + seataccess.IntegrationsPage
}

// revokesReplaced is false: a revocation may end every grant that the person
// made to the client, as Google's does for all of the client's project, and so
// the one just sealed. The one before is held nowhere and lapses there.
func (moduleGrants) revokesReplaced() bool { return false }

// keepFresh leaves a refused grant unrevoked where revoking it would end a live
// one too: this integration's own, signed in before, or another's
// ([moduleGrants.ends]), as a sign-out does.
func (moduleGrants) keepFresh(ctx context.Context, e *Engine, name string, g sealedGrant) string {
	ending, err := e.alsoEnded(ctx, name, g)
	if err == nil {
		var held bool
		if _, held, err = e.backends.Fleet.OAuthGrant(ctx, coord.IntegrationGrantFamily, name); held {
			ending = append([]string{moduleGrants{}.title(e, name)}, ending...)
		}
	}
	by := moduleGrants{}.vendor(e, name)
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
func (e *Engine) alsoEnded(ctx context.Context, name string, g sealedGrant) ([]string, error) {
	grants, err := e.backends.Fleet.ListOAuthGrants(ctx, coord.IntegrationGrantFamily)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, other := range grants {
		if other.Name != name && !other.Failed() && (moduleGrants{}).ends(g.Endpoints.Issuer, other) {
			out = append(out, moduleGrants{}.title(e, other.Name))
		}
	}
	return out, nil
}

// IntegrationSignIn reads an integration's sign-in by id, for the page that
// polls it.
func (e *Engine) IntegrationSignIn(ctx context.Context, id uuid.UUID) (coord.OAuthSignIn, error) {
	return e.signInByID(ctx, coord.IntegrationGrantFamily, id)
}

// IntegrationSignedIn reports whether somebody is signed in to kind for the
// company, and what they signed in with still stands. A connection whose setup is
// not finished has nobody signed in.
func (e *Engine) IntegrationSignedIn(ctx context.Context, kind integration.Kind) (bool, error) {
	in, err := e.ModuleSignIn(ctx, string(kind))
	if _, unfinished := errors.AsType[*module.Missing](err); unfinished {
		return false, nil
	}
	return in != nil && in.Over == nil, err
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
// ([moduleGrants.ends]).
//
// BEFORE IS THE CONFIGURATION BEFORE a disconnect: the client secret it names
// authenticates the revocation, which the new configuration may not name.
func (e *Engine) RevokeIntegrationGrant(ctx context.Context, before *config.Company, kind integration.Kind) (GrantSignOut, bool, error) {
	by, client := moduleGrants{}.before(ctx, e, before, string(kind))
	out, held, err := e.giveUp(ctx, moduleGrants{}, string(kind), client,
		func(g sealedGrant) *GrantSignOut {
			others, err := e.alsoEnded(ctx, string(kind), g)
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
// person reads about it, and whether there was a grant. A built-in kind has none.
//
// WHAT A CONNECTION'S MODULE RENEWS GOES TOO: a forced disconnect runs no teardown, and no
// operator surface names what would stay ([Engine.dropRenewed]).
func (e *Engine) GiveUpIntegrationGrant(ctx context.Context, before *config.Company, kind string) (string, string, bool, error) {
	if integration.Kind(kind).Valid() {
		return "", "", false, nil
	}
	left := e.dropRenewed(ctx, kind, nil)
	if left != nil {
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
