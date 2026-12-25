package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// WITH NO ENGINE AN ADMIN IS WHOEVER HOLDS A TOKEN OF THE NODE'S OWN THAT CARRIES ADMIN THERE,
// one the node holds as its digest included: not any token it knows, nor one that carries
// admin on a node that serves nobody's. And whether there can be one is judged by the same.
//
// Mutation: let in every token the node knows, judge its grants without the node's posture,
// name nobody, or have any token stand for an admin.
func TestWithNoEngineAnAdminHoldsATokenOfTheNodesOwn(t *testing.T) {
	t.Parallel()
	const own, digested, reader = "the-nodes-own-admin-token-value-1", "the-nodes-own-admin-token-value-2",
		"the-nodes-own-reader-token-value"
	sum := sha256.Sum256([]byte(digested))
	admin := []iam.Grant{iam.GrantAdmin}
	for posture, serves := range map[iam.AdminPosture]bool{iam.AdminServe: true, iam.AdminRefuse: false} {
		b := config.DefaultBootstrap()
		b.API.Auth.Admin = posture
		b.API.Auth.Tokens = []config.APIToken{{ID: "own", Token: own, Grants: admin},
			{ID: "digested", TokenSHA256: hex.EncodeToString(sum[:]), Grants: admin},
			{ID: "reader", Token: reader, Grants: []iam.Grant{iam.GrantWorklet}}}
		admins := auth.NodeAdminsOf(&b)
		if admins.Any() != serves {
			t.Errorf("api.auth.admin %q: the node says it can have an admin: %t, want %t", posture, !serves, serves)
		}
		readers := b
		readers.API.Auth.Tokens = b.API.Auth.Tokens[2:]
		if auth.NodeAdminsOf(&readers).Any() {
			t.Errorf("api.auth.admin %q: a node whose one token holds no admin says it can have one", posture)
		}
		for bearer, holds := range map[string]bool{own: true, digested: true, reader: false,
			hex.EncodeToString(sum[:]): false, "somebody-elses-token-of-that-length": false, "": false} {
			r := httptest.NewRequest(http.MethodGet, "/agents", nil)
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			who, got := admins.Caller(r)
			if got != (holds && serves) {
				t.Errorf("api.auth.admin %q: the bearer %q is an admin's: %t, want %t", posture, bearer, got, holds && serves)
			}
			if named := who.Login == "token:own" || who.Login == "token:digested"; got && (!named || who.Kind != iam.KindMachine) {
				t.Errorf("the bearer %q acts as %+v, want the token it is", bearer, who)
			}
		}
	}
}
