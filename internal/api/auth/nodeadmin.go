package auth

import (
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// NodeAdmins are the administrators of a node with no engine: whoever presents one of its own
// tokens that holds admin there. THAT IS ALL ANYBODY CAN BE KNOWN BY without one: a person, a
// session and a machine token are rows of the estate.
type NodeAdmins struct{ guard *Guard }

// NodeAdminsOf are those of the node b describes.
func NodeAdminsOf(b *config.Bootstrap) NodeAdmins {
	return NodeAdmins{&Guard{tokens: tokensOf(b), admin: b.API.Auth.Admin}}
}

// Caller is who r is made by, and whether that is one of them.
func (n NodeAdmins) Caller(r *http.Request) (iam.Principal, bool) {
	entry, held := n.guard.entry(n.guard.Credential(r))
	if !held {
		return iam.Principal{}, false
	}
	return n.admin(entry)
}

// Any reports whether there is one: a node may hold no token with admin, or serve nobody's.
func (n NodeAdmins) Any() bool {
	for _, entry := range n.guard.tokens {
		if _, admin := n.admin(entry); admin {
			return true
		}
	}
	return false
}

// admin is who entry acts as, and whether that is an administrator.
func (n NodeAdmins) admin(entry config.APIToken) (iam.Principal, bool) {
	p := n.guard.tokenPrincipal(entry)
	return p, slices.Contains(p.Grants, iam.GrantAdmin)
}
