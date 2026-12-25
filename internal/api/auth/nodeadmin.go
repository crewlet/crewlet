package auth

import (
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// NodeAdmin reports whether a request presents one of b's own tokens that holds admin on this
// node. FOR A NODE WITH NO ENGINE, where that is all anybody can be known by: a person, a
// session and a machine token are rows of the estate.
func NodeAdmin(b *config.Bootstrap) func(*http.Request) bool {
	g := &Guard{tokens: tokensOf(b), admin: b.API.Auth.Admin}
	return func(r *http.Request) bool {
		entry, held := g.entry(g.Credential(r))
		return held && slices.Contains(g.admin.Effective(entry.Grants), iam.GrantAdmin)
	}
}
