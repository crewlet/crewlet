package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/mcp/catalogue"
	"github.com/crewlet/crewlet/internal/notice"
)

// THE CLIENTS A PERSON REGISTERED, whose redirect URIs only a person changes:
// a Google consent product's client, the app a module's sign-in is made as, and
// an MCP server's `oauth.client: own`.
// A `dcr` client registers the callback anew at each sign-in, a `cimd` one is
// published at the address now, and a service identity has no redirect, so
// none of those is left behind when [Engine.CallbackURL] moves (internal/notice).

// RegisteredClients is every OAuth client a person registered that the running
// configuration signs in as and a grant was made through, with the redirect
// its last grant came back through: one per client of a Google product's or a
// module's, naming everything that shares it, and one per MCP server.
func (e *Engine) RegisteredClients(ctx context.Context) ([]notice.RegisteredClient, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return nil, nil
	}
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, errors.New("engine: this engine holds no fleet store")
	}
	integrations, err := e.backends.Fleet.ListOAuthGrants(ctx, coord.IntegrationGrantFamily)
	if err != nil {
		return nil, fmt.Errorf("engine: read the integrations' grants: %w", err)
	}
	servers, err := e.backends.Fleet.ListOAuthGrants(ctx, coord.MCPGrantFamily)
	if err != nil {
		return nil, fmt.Errorf("engine: read the MCP servers' grants: %w", err)
	}
	held := byName(integrations)
	return slices.Concat(sharedClients(notice.VendorGoogle, googleSignIns(c.Config), held),
		sharedClients(notice.VendorModule, e.moduleSignIns(c.Config), held), mcpClients(c.Config, byName(servers))), nil
}

// byName is grants by their name.
func byName(grants []coord.OAuthGrant) map[string]coord.OAuthGrant {
	out := make(map[string]coord.OAuthGrant, len(grants))
	for _, g := range grants {
		out[g.Name] = g
	}
	return out
}

// clientSignIn is an integration that signs in as a client a person registered.
type clientSignIn struct {
	use notice.ClientUse
	// id is the client's, issuer the server that knows it, and label what a
	// person finds it by.
	id, issuer, label string
}

// googleSignIns is each of cfg's consent products that is on and names a client.
func googleSignIns(cfg *config.Company) []clientSignIn {
	var out []clientSignIn
	for _, p := range googleauth.Consents() {
		if client, on := p.Client(cfg); on && client.ID != "" {
			out = append(out, clientSignIn{use: notice.ClientUse{Name: string(p.Kind), Title: p.Name},
				id: client.ID, label: googleauth.ShortClientID(client.ID)})
		}
	}
	return out
}

// moduleSignIns is each of cfg's connections to a module that somebody can sign
// in to.
func (e *Engine) moduleSignIns(cfg *config.Company) []clientSignIn {
	var out []clientSignIn
	for _, name := range slices.Sorted(maps.Keys(cfg.Integrations.Connections)) {
		c, err := e.connection(name)
		if err != nil {
			continue
		}
		if in, err := c.SignIn(e.LookupSecret); err == nil && in != nil {
			title := moduleGrants{}.title(e, name)
			out = append(out, clientSignIn{use: notice.ClientUse{Name: name, Title: title},
				id: in.ClientID, issuer: addressOrigin(in.Authorize), label: title})
		}
	}
	return out
}

// sharedClients is each client that ins sign in as at a vendor, once however
// many share it, decided by the newest grant made as it, whose integration it
// names first: where a person signs in again.
func sharedClients(vendor string, ins []clientSignIn, grants map[string]coord.OAuthGrant) []notice.RegisteredClient {
	var out []notice.RegisteredClient
	at := map[[2]string]int{}
	for _, in := range ins {
		key := [2]string{in.issuer, in.id}
		i, seen := at[key]
		if !seen {
			i = len(out)
			at[key] = i
			out = append(out, notice.RegisteredClient{Vendor: vendor, ID: in.id, Label: in.label})
		}
		rc := &out[i]
		// A GRANT MADE AS ANOTHER CLIENT says nothing of this one's list. The
		// newest sign-in is judged by its stamp on the signing node's clock,
		// for display only (which redirect the notice lists): two sign-ins
		// within ADR-0203's skew bound may order either way.
		if g, held := grants[in.use.Name]; held && g.ClientID == in.id && g.At.After(rc.At) {
			rc.Redirect, rc.At = g.Redirect, g.At
			rc.Uses = append([]notice.ClientUse{in.use}, rc.Uses...)
			continue
		}
		rc.Uses = append(rc.Uses, in.use)
	}
	// A CLIENT NO GRANT WAS MADE AS proves nothing about its list.
	return slices.DeleteFunc(out, func(c notice.RegisteredClient) bool { return c.At.IsZero() })
}

// mcpClients is each MCP server cfg runs that a person signs in to as the
// company's own client, as its grant made as that client left it.
func mcpClients(cfg *config.Company, grants map[string]coord.OAuthGrant) []notice.RegisteredClient {
	var out []notice.RegisteredClient
	for i := range cfg.MCPServers {
		s := &cfg.MCPServers[i]
		if !s.IsEnabled() || !s.PersonSignIn() || s.OAuth.Client != catalogue.ClientOwn {
			continue
		}
		g, held := grants[s.Name]
		if !held || g.Client != string(catalogue.ClientOwn) || g.ClientID != s.OAuth.ClientID {
			continue
		}
		out = append(out, notice.RegisteredClient{Vendor: notice.VendorMCP, ID: g.ClientID, Label: s.Name,
			Uses: []notice.ClientUse{{Name: s.Name, Title: s.Name}}, Redirect: g.Redirect, At: g.At})
	}
	return out
}
