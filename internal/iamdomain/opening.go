package iamdomain

import (
	"context"
	"slices"
)

// OPENING A SESSION FOR ANOTHER NODE, beside ending one (ending.go): a node whose
// own identity copy is out of service checks a password or an issuer's word itself,
// on the row a data node answered, and a data node publishes what the sign-in
// writes (internal/estate). JUDGED HERE LIKE THIS NODE'S OWN, in the record's snapshot
// ([Writer.OpenSession], [Writer.SpendSecondFactor]): the asking node says what
// was proved and by whom, never that it still holds.

// OpenSessionBy is [Writer.OpenSession] by another node's author.
func (w *Writer) OpenSessionBy(ctx context.Context, by Author, in SessionStart) (SessionOpened, error) {
	return w.by(by).OpenSession(ctx, in)
}

// SpendSecondFactorBy is [Writer.SpendSecondFactor] by another node's author.
func (w *Writer) SpendSecondFactorBy(ctx context.Context, by Author, in FactorSpend) (FactorSpent, error) {
	return w.by(by).SpendSecondFactor(ctx, in)
}

// signInMethods are the credentials a password sign-in is decided on.
var signInMethods = append([]CredentialMethod{MethodPassword}, SecondFactorMethods...)

// Narrowed is s with only what a sign-in is decided on, as it crosses to another
// node: no grant, no revoked credential, and no machine token's or link's hash.
func (s SignIn) Narrowed() SignIn {
	s.Person = s.Person.narrowedTo(signInMethods)
	return s
}

// Narrowed is [SignIn.Narrowed] for a sign-in the issuer vouched for, which reads no
// password: the second factors alone, and of the grants whether Admin is one.
func (s IssuerSignIn) Narrowed() IssuerSignIn {
	s.Person = s.Person.narrowedTo(SecondFactorMethods)
	return s
}

// narrowedTo is s with no grant and only its live credentials of methods.
func (s Sighting) narrowedTo(methods []CredentialMethod) Sighting {
	s.Grants = nil
	s.Credentials = slices.DeleteFunc(slices.Clone(s.Credentials), func(c Credential) bool {
		return !c.RevokedAt.IsZero() || !slices.Contains(methods, c.Method)
	})
	return s
}
