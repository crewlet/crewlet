package auth

import (
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// NodeAdmin is who a request is made by, and whether that is an administrator: one who presents
// one of b's own tokens that holds admin on this node. FOR A NODE WITH NO ENGINE, where that is
// all anybody can be known by: a person, a session and a machine token are rows of the estate.
func NodeAdmin(b *config.Bootstrap) func(*http.Request) (iam.Principal, bool) {
	g := &Guard{tokens: tokensOf(b), admin: b.API.Auth.Admin}
	return func(r *http.Request) (iam.Principal, bool) {
		entry, held := g.entry(g.Credential(r))
		if !held {
			return iam.Principal{}, false
		}
		p := g.tokenPrincipal(entry)
		return p, slices.Contains(p.Grants, iam.GrantAdmin)
	}
}
